package follow

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/auditround"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// DefaultMaxDownloads is how many datasets download at once.
	DefaultMaxDownloads = 4
	// DatasetStallTimeout is how long a dataset download may go without a new
	// verified piece, or without its metadata, before it gives its place to
	// another dataset.
	DatasetStallTimeout = 5 * time.Minute
)

// ErrDatasetStalled means a dataset download made no progress for
// DatasetStallTimeout. The dataset stays wanted.
var ErrDatasetStalled = errors.New("follow: no holder sent anything new")

// HoldOptions makes Run hold a share of the feed's datasets.
type HoldOptions struct {
	ClientID   place.ClientID
	Budget     int64
	Only, Skip []string
	// MaxDownloads is how many datasets download at once. Zero uses
	// DefaultMaxDownloads.
	MaxDownloads int
	// Quarantine is how long a deleted or voided dataset waits before it is
	// erased. Zero uses DefaultQuarantine.
	Quarantine time.Duration
}

// HoldSummary is the client's position after a feed check.
type HoldSummary struct {
	// Held is the number of complete, verified datasets on disk.
	Held int
	// Used is every byte in the data directory.
	Used, Budget int64
	// Waiting is the number of wanted datasets that do not fit until
	// something is evicted.
	Waiting int
	// Estimated is the number of candidates with a holder estimate, and
	// BelowFloor how many of those have too few holders.
	Estimated, BelowFloor int
	// RescuesLater is the number of rescues that this client neither holds nor
	// may join yet, and RescuesNoRoom of those it would join if they fitted.
	RescuesLater, RescuesNoRoom int
	// WorstHeld is the ID of the worst-scoring held dataset, and
	// VerifiedHolders is how many verified holders it has. WorstHeld is empty
	// when nothing is held, or this computer's own addresses are unknown.
	WorstHeld       string
	VerifiedHolders int
	// Audited is false when no audit round for WorstHeld is on record. The
	// count is then zero because nothing is known.
	Audited bool
}

// holder is the hold step: it applies the operator's entries, runs fill,
// downloads what fits, seeds what is complete and audits the other holders. It
// reads held datasets again on the self-check cycle and repairs what is damaged.
// One goroutine owns its fields. Downloads, piece checks and audits run in
// goroutines of their own and report on results. It deletes files only for a
// local drop, in erase at the end of a quarantine, in finishEvictions for an
// eviction, and in releaseReplacement for a replacement it gives up.
type holder struct {
	// feed is the feed address, which names this feed's evictions.
	feed   string
	opts   HoldOptions
	store  *store.Store
	client swarm.FollowerClient
	clock  Clock
	emit   func(Event)

	// state is the root state cache. Nil until the first rescan succeeds.
	state *store.State
	log   heldLog
	// round counts feed checks. tried is the round of each dataset's last
	// failed attempt, so one check tries a dataset once.
	round int
	tried map[string]int
	// tryCounts is set by a completed feed check and cleared by the next try of the
	// replacement that ends. Only a try that finds it set counts as failed. A hold step
	// for a peer's newer index leaves it alone, so frequent publishing hides no try.
	tryCounts bool
	// logChecked is set while log comes from a feed check that completed. After any
	// other check, or before the first, a newer index may have been missed.
	logChecked bool
	// replacementWaits is since when a complete replacement that log does not want is
	// kept, because a newer index may want it. Zero when none is.
	replacementWaits time.Time
	// refused holds datasets that no retry in this process can help: a bad
	// torrent, or a link in the folder. Fill does not see them, so they keep no
	// space from the datasets after them.
	refused map[string]bool
	// damaged holds datasets whose folder failed a piece check. They are not
	// held and not seeded until a repair has verified.
	damaged map[string]bool
	// reported holds problems already reported in this process.
	reported map[string]bool
	// wanted holds the datasets the last fill wanted. An eviction may not take
	// them, so audits put the others first.
	wanted map[string]bool
	// active maps each running download to its size in its add entry.
	active  map[string]int64
	seeding map[string]bool
	// queue holds the datasets already on disk that wait to be opened, one at a
	// time. checking is set until the last one is open.
	queue    []queuedOpen
	checking bool
	// selfChecking is set while a self-check is running.
	selfChecking bool
	// started places datasets without a usable last check in the cycle. It is
	// when this process began, or when the clock was last found set back or far
	// ahead of clockSeen, the time of the last look for a due self-check.
	started, clockSeen time.Time
	// jobs stops the running download, opening or audit round of a dataset.
	jobs map[string]context.CancelFunc
	// takenDown holds the datasets whose running job a delete, a void or the
	// pause of a rescue has ended.
	takenDown map[string]bool
	running   int
	// drops is the local drop list as last read.
	drops map[string]struct{}
	// erased holds what a drop erased for dropAnswerTime, and longer while a
	// waiting command could not be told or the erase fails.
	erased map[string]eraseResult
	// eraseTries counts the failed erases of each dropped dataset, at most one
	// per DropCheckInterval.
	eraseTries map[string]int
	results    chan holdResult
	// saved is when the state file was last written. unsaved is set while the
	// last write failed.
	saved   time.Time
	unsaved bool
	// announced is when each dataset was last announced to the DHT. It is kept
	// in memory only, so a restart announces everything again.
	announced map[string]time.Time
	// announcing and sampling are set while a round of each is running.
	announcing, sampling bool

	// ledger holds this client's audit results. It is loaded with state.
	ledger *audit.Ledger
	// auditsForgotten is set while state still has audit records of datasets that
	// are gone. The next save removes them all at once, because each removal goes
	// through every record.
	auditsForgotten bool
	// auditing is set while the one goroutine that runs an audit round is
	// running. That goroutine alone uses auditor.
	auditing     bool
	auditor      auditround.Runner
	ownAddresses func() ([]netip.Addr, error)

	// victims holds the datasets chosen for the next eviction, so that their
	// holders are audited first.
	victims map[string]bool
	// stopped is the stop-and-check in progress, or nil. Its dataset is not served.
	stopped *stopCheck
	// batch is the eviction batch in progress, or nil.
	batch *evictionBatch
	// evicting holds the victims whose eviction is in the ledger and whose erase is
	// not complete. They are never served.
	evicting map[string]bool
}

type holdKind int

const (
	gotMetadata   holdKind = iota // a download got its torrent metadata
	downloaded                    // a download ended
	opened                        // a dataset already on disk was opened to seed
	selfCheckDone                 // a self-check ended
	announced                     // a round of announces ended
	sampled                       // one holder sample ended
	samplingDone
	audited     // one peer of an audit round has its result
	roundDone   // an audit round ended
	stopChecked // the audits of a stop-and-check ended
)

type queuedOpen struct {
	dataset index.Dataset
	vouched bool
}

type holdResult struct {
	kind     holdKind
	dataset  index.Dataset
	metadata []byte
	// complete means the dataset folder has passed a check of every piece.
	complete bool
	// damaged means the dataset folder failed a piece check.
	damaged bool
	seeding bool
	// verified is the most bytes in verified pieces that a download saw.
	verified int64
	audit    audit.Result
	audits   []audit.Result
	err      error
	// at is when a sample's lookup started, and holders is its count.
	at      time.Time
	holders int
}

func newHolder(feed string, opts HoldOptions, data *store.Store, client swarm.FollowerClient, clock Clock, emit func(Event)) *holder {
	if opts.MaxDownloads <= 0 {
		opts.MaxDownloads = DefaultMaxDownloads
	}
	if opts.Quarantine <= 0 {
		opts.Quarantine = DefaultQuarantine
	}
	return &holder{
		feed: feed, opts: opts, store: data, client: client, clock: clock, emit: emit,
		tried:      make(map[string]int),
		refused:    make(map[string]bool),
		damaged:    make(map[string]bool),
		started:    clock.Now().Round(0),
		clockSeen:  clock.Now().Round(0),
		reported:   make(map[string]bool),
		active:     make(map[string]int64),
		seeding:    make(map[string]bool),
		jobs:       make(map[string]context.CancelFunc),
		takenDown:  make(map[string]bool),
		announced:  make(map[string]time.Time),
		erased:     make(map[string]eraseResult),
		eraseTries: make(map[string]int),
		evicting:   make(map[string]bool),
		results:    make(chan holdResult),

		auditor:      auditround.Runner{Clock: clock},
		ownAddresses: auditround.LocalAddresses,
	}
}

// startHold runs the hold step beside the feed loop, so that a slow check does
// not hold up downloads. notify hands it the held index and the start of the
// feed check that has just completed, or zero; stop ends it and waits for its
// downloads to end.
func (f *Follower) startHold(ctx context.Context, messages *recordMessages) (notify func(checked time.Time, check int64), stop func()) {
	if f.opts.Hold == nil {
		return func(time.Time, int64) {}, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	h := newHolder(f.opts.Address, *f.opts.Hold, f.opts.Store, f.opts.Client.(swarm.FollowerClient), f.clock, func(event Event) {
		// Not through the loop's queue: that one waits for a check to let go
		// of the follower's lock, so that OnEvent may call the follower.
		if f.opts.OnEvent != nil {
			event.Time = f.now()
			f.opts.OnEvent(event)
		}
	})
	logs := make(chan heldLog)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.run(ctx, logs)
	}()
	notify = func(checked time.Time, check int64) {
		held, ok := f.CurrentIndex()
		if !ok {
			return
		}
		log, ok := newHeldLog(held.Log, checked)
		if !ok {
			return
		}
		log.outdated = func() bool { return f.outdated(held, check, messages) }
		log.rekeyed = func() bool {
			current, ok := f.CurrentIndex()
			return !ok || authorizationVersion(current.KeySet) != authorizationVersion(held.KeySet)
		}
		select {
		case logs <- log:
		case <-ctx.Done():
		}
	}
	return notify, func() {
		cancel()
		<-done
	}
}

// outdated reports whether the follower has moved on from held, has started
// another feed check since the one numbered check, or knows of a newer record from
// a peer whose index it could not get yet. Each may mean that a deleted dataset is
// listed again. The later check hands over its own result.
func (f *Follower) outdated(held index.DirectoryVerification, check int64, messages *recordMessages) bool {
	// An index is adopted, and its record settled, under this lock, so nothing
	// can change between the reads.
	f.mu.Lock()
	defer f.mu.Unlock()
	current := f.currentHeld()
	record, _ := messages.newest()
	return current == nil || current.Log.Head != held.Log.Head || authorizationVersion(current.KeySet) != authorizationVersion(held.KeySet) ||
		record != nil || f.checks != check
}

func (h *holder) run(ctx context.Context, logs <-chan heldLog) {
	h.applyDrops(ctx)
	tick := h.clock.After(DropCheckInterval)
	round := h.clock.After(swarmRound)
	for {
		select {
		case <-ctx.Done():
			// Every job ends with ctx. A dataset that finished anyway is
			// recorded, so the next start need not check it again.
			for h.running > 0 {
				h.finish(ctx, <-h.results)
			}
			h.saveAgain()
			return
		case log := <-logs:
			h.check(ctx, log)
			h.swarmUpkeep(ctx)
		case <-round:
			h.saveAgain()
			h.swarmUpkeep(ctx)
			h.startAudits(ctx)
			round = h.clock.After(swarmRound)
		case result := <-h.results:
			h.finish(ctx, result)
		case <-tick:
			h.applyDrops(ctx)
			tick = h.clock.After(DropCheckInterval)
		}
	}
}

// check runs the hold step for a verified log and reports the summary.
func (h *holder) check(ctx context.Context, log heldLog) {
	h.log = log
	h.logChecked = !log.checked.IsZero()
	h.tryCounts = h.tryCounts || h.logChecked
	h.round++
	if h.state == nil {
		state, err := h.store.Rescan(h.clock.Now())
		if err != nil {
			h.problem("", fmt.Errorf("rescan the data directory: %w", err))
			return
		}
		h.state = state
		h.ledger = state.AuditLedger()
		// Before anything is served: a crash may have cut the erase of a victim
		// short, and its eviction is already counted.
		if !h.finishEvictions() {
			h.state = nil
			return
		}
		for _, warning := range state.Report.Warnings {
			h.problem("", errors.New(warning))
		}
	}
	summary, err := h.plan(ctx)
	// The completed check counts for this pass only. By the next one a peer may
	// have named an index that lists a dataset again.
	h.log.checked = time.Time{}
	if err != nil {
		h.problem("", err)
		return
	}
	now := h.clock.Now()
	if held := h.held(); len(held) > 0 && h.updateLedger(now) {
		worst := slices.MinFunc(held, audit.WorstFirst).DatasetID
		count, covered := h.ledger.VerifiedHolders(worst, now)
		summary.WorstHeld, summary.VerifiedHolders, summary.Audited = infoHashText(worst), count.Int(), covered
	}
	h.emit(Event{Kind: EventHoldSummary, Hold: summary})
	h.selfCheck(ctx)
}

// plan applies the operator's entries, runs fill on what is on disk now and
// starts what it selects, up to the download limit. It runs again whenever a
// download changes the disk.
func (h *holder) plan(ctx context.Context) (HoldSummary, error) {
	if len(h.evicting) > 0 {
		h.finishEvictions()
	}
	drops, dropStatus, err := h.store.LoadDrops(h.clock.Now())
	if err == nil {
		h.drops = drops
	}
	// Seeding stops even when the drop list cannot be read.
	ordersErr := h.applyOrders(ctx, err != nil || dropStatus.Blocked)
	if err != nil {
		return HoldSummary{}, fmt.Errorf("read the local drop list: %w", err)
	}
	usage, err := h.store.DiskUsage()
	if err != nil {
		return HoldSummary{}, fmt.Errorf("measure disk use: %w", err)
	}
	h.openHeld(ctx, usage)
	result, waiting := h.fill(usage, drops)
	// Without the drop list or the quarantine list, the plan may want too much.
	if !dropStatus.Blocked && ordersErr == nil && h.releaseReplacement(usage, result) {
		if usage, err = h.store.DiskUsage(); err != nil {
			return HoldSummary{}, fmt.Errorf("measure disk use: %w", err)
		}
		result, waiting = h.fill(usage, drops)
	}
	h.wanted = make(map[string]bool)
	for _, id := range result.WantedIDs {
		h.wanted[id] = true
	}
	for _, warning := range result.Warnings {
		h.problemOnce("", errors.New(warning))
	}

	summary := HoldSummary{Used: usage.Total, Budget: h.opts.Budget, Waiting: len(waiting)}
	fetch, rescued := result.ToFetchNow, make(map[string]rescue)
	free := result.FreeNow
	for _, dataset := range fetch {
		free -= dataset.Size
	}
	for _, r := range h.rescues(usage, result, drops, &summary) {
		fetch = append(fetch, r.dataset)
		rescued[r.dataset.DatasetID] = r
		free -= max(0, r.dataset.Size-usage.Partials[r.dataset.DatasetID])
	}
	if !dropStatus.Blocked && ordersErr == nil {
		waiting = slices.DeleteFunc(waiting, func(dataset index.Dataset) bool {
			_, joins := rescued[dataset.DatasetID]
			return joins
		})
		if replacement, ok := h.evict(ctx, usage, result, waiting, free); ok {
			fetch = append(fetch, replacement)
		}
	}
	// Everything in fetch fits together, so the order decides only who goes
	// first: score order and then the rescues, but a dataset that got nowhere in
	// an earlier check waits behind the rest. Otherwise a few datasets with no
	// holder could keep every place for ever.
	h.leastTriedFirst(fetch)
	// Repairs go before downloads, or new datasets could hold them back for
	// ever. They leave one place, so that they cannot do the same.
	repairs, places := h.repairs(usage, drops), max(1, h.opts.MaxDownloads-1)
	for id := range h.active {
		if h.damaged[id] {
			places--
		}
	}
	queue := slices.Concat(repairs[:min(len(repairs), max(0, places))], fetch)
	for _, dataset := range queue {
		// Without a drop list, a dataset the volunteer dropped could come back.
		// Without the quarantine list, one that is still here would be fetched.
		if dropStatus.Blocked || ordersErr != nil || ctx.Err() != nil || len(h.active) >= h.opts.MaxDownloads {
			break
		}
		if h.tried[dataset.DatasetID] < h.round && h.jobs[dataset.DatasetID] == nil && !h.evicting[dataset.DatasetID] {
			if r, ok := rescued[dataset.DatasetID]; ok {
				h.join(r)
			}
			h.download(ctx, dataset)
		}
	}

	for _, dataset := range h.state.Datasets() {
		if dataset.Complete {
			summary.Held++
		}
	}
	return summary, nil
}

// leastTriedFirst puts the datasets whose last failed attempt is longest ago
// first, and keeps the order of the others.
func (h *holder) leastTriedFirst(datasets []index.Dataset) {
	slices.SortStableFunc(datasets, func(a, b index.Dataset) int {
		return cmp.Compare(h.tried[a.DatasetID], h.tried[b.DatasetID])
	})
}

// repairs returns the damaged datasets that may be repaired now, those that wait
// longest first. A repair is a download into the dataset folder, which fill
// already charges in full.
func (h *holder) repairs(usage store.DiskUsage, drops map[string]struct{}) []index.Dataset {
	if len(h.damaged) == 0 {
		return nil
	}
	var waiting, queue []index.Dataset
	for _, dataset := range h.log.datasets {
		id := dataset.DatasetID
		_, dropped := drops[id]
		if !h.damaged[id] || h.refused[id] || dropped || h.jobs[id] != nil || h.tried[id] == h.round || takenDown(dataset.Status) {
			continue
		}
		if _, exists := usage.Datasets[id]; !exists {
			// The whole folder has gone, so it is an ordinary download again.
			h.forget(id)
			continue
		}
		waiting = append(waiting, dataset)
	}
	h.leastTriedFirst(waiting)
	// Files that are missing or short grow again. That fits, unless the
	// volunteer has lowered the budget below what is on disk.
	room := h.opts.Budget - usage.Total
	for id, size := range h.active {
		if !h.damaged[id] { // a repair does not use a partial download
			size -= usage.Partials[id]
		}
		room -= max(0, size-usage.Datasets[id])
	}
	for _, dataset := range waiting {
		id := dataset.DatasetID
		missing := h.repairedSize(dataset, usage.Datasets[id]) - usage.Datasets[id]
		if missing > 0 && missing > room {
			h.problemOnce(id, errors.New("this copy is damaged, and the budget has no room to repair it"))
			continue
		}
		room -= missing
		queue = append(queue, dataset)
	}
	return queue
}

// repairedSize returns the size of a dataset folder once every file its torrent
// names is whole. Unknown files in it stay and count too. bytes is its size now.
func (h *holder) repairedSize(dataset index.Dataset, bytes int64) int64 {
	atLeast := max(bytes, dataset.Size)
	metadata, err := h.store.LoadDatasetTorrent(dataset.DatasetID)
	if err != nil || checkTorrent(dataset, metadata) != nil {
		return atLeast
	}
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return atLeast
	}
	dir, err := h.store.PlainDatasetDir(dataset.DatasetID)
	if err != nil {
		return atLeast // a repair refuses such a folder
	}
	root, err := auditround.OpenFolder(dir)
	if err != nil {
		return atLeast
	}
	defer root.Close()
	for i, name := range info.Files {
		name = filepath.FromSlash(name)
		file, err := root.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			file, err = root.Stat(name + ".part")
		}
		bytes += info.FileSizes[i]
		if err == nil && file.Mode().IsRegular() {
			bytes -= min(file.Size(), info.FileSizes[i])
		}
	}
	return bytes
}

// fill calls place.Fill with every byte in the data directory charged once: a
// dataset folder at its size on disk, or at its size after a repair when it is
// not complete, and a running download or a staged replacement at its full size. An
// idle partial download costs nothing extra when it is to be fetched now,
// because fill then sets its full size aside; any other is charged at its size
// on disk. waiting holds the wanted datasets that do not fit.
func (h *holder) fill(usage store.DiskUsage, drops map[string]struct{}) (result place.FillResult, waiting []index.Dataset) {
	candidates := slices.DeleteFunc(slices.Clone(h.log.datasets), func(dataset index.Dataset) bool {
		return h.refused[dataset.DatasetID]
	})
	other := usage.Total
	listed := h.byID()
	active := h.downloading(usage, listed)
	var held []place.HeldDataset
	charge := func(id string, bytes int64) { held = append(held, place.HeldDataset{ID: id, Size: bytes}) }
	for id, bytes := range usage.Datasets {
		other -= bytes
		if folder, known := h.state.Dataset(id); known && !folder.Complete && !h.refused[id] {
			bytes = max(h.repairedSize(listed[id], bytes), active[id])
		}
		charge(id, bytes)
	}
	for id, bytes := range active {
		if _, moved := usage.Datasets[id]; !moved {
			charge(id, bytes)
		}
	}
	idle := make(map[string]int64)
	for id, bytes := range usage.Partials {
		other -= bytes
		if _, running := active[id]; !running || h.damaged[id] {
			idle[id] = bytes
		}
	}
	charged := make(map[string]bool)
	for {
		result = place.Fill(place.FillInput{
			ClientID:     h.opts.ClientID,
			Datasets:     candidates,
			Budget:       h.opts.Budget,
			Reserve:      place.ReserveFor(h.opts.Budget),
			Only:         h.opts.Only,
			Skip:         h.opts.Skip,
			Drops:        drops,
			OtherCharges: other,
			Held:         held,
		})
		for _, dataset := range result.ToFetchNow {
			delete(idle, dataset.DatasetID)
		}
		if len(idle) == 0 {
			break
		}
		// Charging these can push out a partial that was to be fetched, so
		// that one is looked at again.
		for id, bytes := range idle {
			charge(id, bytes)
			charged[id] = true
		}
		clear(idle)
		for id, bytes := range usage.Partials {
			if _, running := active[id]; (!running || h.damaged[id]) && !charged[id] {
				idle[id] = bytes
			}
		}
	}
	waiting = slices.Clone(result.WaitingForEviction)
	for _, dataset := range result.Wanted {
		if charged[dataset.DatasetID] {
			waiting = append(waiting, dataset)
		}
	}
	return result, waiting
}

// download starts one dataset's next step: its metadata, and once that is
// checked and saved, its files. The plan between the two charges the metadata
// to the budget before any file is downloaded.
func (h *holder) download(ctx context.Context, dataset index.Dataset) {
	id := dataset.DatasetID
	metadata, err := h.store.LoadDatasetTorrent(id)
	if err == nil {
		err = checkTorrent(dataset, metadata)
	}
	h.active[id] = dataset.Size
	repair := h.damaged[id]
	if repair {
		bytes, err := h.store.DatasetDiskUse(id)
		if err != nil {
			bytes = 0 // the repair cannot use the folder either
		}
		h.active[id] = h.repairedSize(dataset, bytes)
	}
	ctx = h.startJob(ctx, id)
	if err != nil {
		// Missing or bad: it is a cache.
		go func() {
			metadata, err := h.fetchMetadata(ctx, id)
			h.results <- holdResult{kind: gotMetadata, dataset: dataset, metadata: metadata, err: err}
		}()
		return
	}
	if !repair {
		h.emit(datasetEvent(EventDatasetStarted, dataset, nil))
	}
	go func() {
		result := holdResult{kind: downloaded, dataset: dataset}
		if result.verified, result.err = h.fetch(ctx, id, repair); result.err == nil {
			result.complete = true
			result.err = h.seed(ctx, id, metadata, h.client.ResumeSeeding)
			result.seeding = result.err == nil
		}
		h.results <- result
	}()
}

// startJob counts one download, opening or audit round and returns its context,
// which a local drop of the dataset cancels. A dataset has one job at a time.
func (h *holder) startJob(ctx context.Context, id string) context.Context {
	ctx, h.jobs[id] = context.WithCancel(ctx)
	h.running++
	return ctx
}

func (h *holder) endJob(id string) {
	h.jobs[id]()
	delete(h.jobs, id)
	h.running--
}

func (h *holder) fetchMetadata(ctx context.Context, id string) ([]byte, error) {
	ctx, _, stop := h.stallGuard(ctx)
	defer stop()
	torrent, err := h.client.FetchMetadata(ctx, datasetInfoHash(id))
	return torrent.Metadata, stallCause(ctx, err)
}

// fetch downloads a dataset into its partial folder, checks every piece and
// moves it to its dataset folder. Pieces an earlier attempt left are reused. A
// repair does the same in the dataset folder itself, so only bad pieces are
// downloaded and nothing is moved. verified is the most bytes in verified pieces
// that it saw.
func (h *holder) fetch(ctx context.Context, id string, repair bool) (verified int64, err error) {
	prepare := h.store.PreparePartial
	if repair {
		prepare = h.store.PlainDatasetDir
	}
	dir, err := prepare(id)
	if err != nil {
		return 0, err
	}
	infoHash := datasetInfoHash(id)
	verified, err = h.fetchPieces(ctx, infoHash, dir)
	// The swarm client goes on downloading after a cancelled Fetch, so the
	// torrent is always closed: an idle partial must not grow.
	if closeErr := h.client.Release(infoHash, dir); !errors.Is(closeErr, swarm.ErrTorrentNotFound) {
		err = errors.Join(err, closeErr)
	}
	if err != nil {
		return verified, err
	}
	if repair {
		return verified, h.store.SyncDataset(id)
	}
	return verified, h.store.ActivatePartial(id)
}

// fetchPieces downloads a dataset and checks every piece. A file an earlier
// attempt finished is trusted by its name and size, so Fetch alone does not
// prove it. The check marks bad pieces missing, and a second Fetch replaces
// them.
func (h *holder) fetchPieces(ctx context.Context, infoHash [20]byte, dir string) (verified int64, err error) {
	var bad []int
	for range 2 {
		fetchCtx, progress, stop := h.stallGuard(ctx)
		err = stallCause(fetchCtx, h.client.Fetch(fetchCtx, infoHash, dir, nil, func(p swarm.FetchProgress) {
			verified = max(verified, p.BytesCompleted)
			progress(p)
		}))
		stop()
		if err != nil {
			return verified, err
		}
		if bad, err = h.client.Verify(ctx, infoHash); err != nil || len(bad) == 0 {
			return verified, err
		}
		verified = 0 // it counted the bad pieces; the next Fetch reports without them
	}
	return verified, fmt.Errorf("%d pieces failed their check", len(bad))
}

// stallGuard returns a context that ends with ErrDatasetStalled when
// DatasetStallTimeout passes with no new verified byte.
func (h *holder) stallGuard(ctx context.Context) (context.Context, func(swarm.FetchProgress), func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	moved := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-h.clock.After(DatasetStallTimeout):
				cancel(ErrDatasetStalled)
			case <-moved:
				continue
			case <-ctx.Done():
			}
			return
		}
	}()
	var most int64
	progress := func(p swarm.FetchProgress) {
		if err := h.store.CheckPresent(); err != nil {
			cancel(err)
			return
		}
		// Only a new high counts: a piece that keeps failing its hash is not
		// progress.
		if p.BytesCompleted > most {
			most = p.BytesCompleted
			signal(moved)
		}
	}
	return ctx, progress, func() { cancel(nil) }
}

func stallCause(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); err != nil && cause != nil {
		return cause
	}
	return err
}

// byID returns the feed's datasets by ID.
func (h *holder) byID() map[string]index.Dataset {
	log := make(map[string]index.Dataset, len(h.log.datasets))
	for _, dataset := range h.log.datasets {
		log[dataset.DatasetID] = dataset
	}
	return log
}

// selfCheck starts the next check of the self-check cycle if one is due. Only
// one dataset is read at a time, a piece after a piece, and the dataset stays
// seeded meanwhile. A folder that is not seeded is not checked here: openHeld
// checks it first if it may be seeded, and a quarantined one is never opened.
func (h *holder) selfCheck(ctx context.Context) {
	if h.checking || h.selfChecking || ctx.Err() != nil {
		return
	}
	// Round drops the monotonic reading, which would hide a clock set back.
	now := h.clock.Now().Round(0)
	if now.Before(h.clockSeen) || now.Sub(h.clockSeen) > selfCheckGap {
		h.started = now // set back or asleep, so as after a start
	}
	h.clockSeen = now
	var held []selfChecked
	forgot := false
	for _, dataset := range h.state.Datasets() {
		if dataset.LastCheck.After(now) {
			forgot = true
			// From before the clock was set back. Forgotten, or it would look
			// true again once the clock gets there.
			dataset.LastCheck = time.Time{}
			if err := h.state.SetDataset(dataset); err != nil {
				h.problem(dataset.ID, fmt.Errorf("record the dataset: %w", err))
			}
		}
		_, dropped := h.drops[dataset.ID]
		if dataset.Complete && h.seeding[dataset.ID] && h.tried[dataset.ID] != h.round && !dropped && h.jobs[dataset.ID] == nil {
			held = append(held, selfChecked{dataset.ID, dataset.LastCheck})
		}
	}
	if forgot {
		h.saveState()
	}
	id, due := nextSelfCheck(held, h.started, now, SelfCheckCycle)
	if id == "" || due.After(now) {
		return
	}
	dataset, listed := h.byID()[id]
	if !listed {
		dataset.DatasetID = id
	}
	h.selfChecking = true
	ctx = h.startJob(ctx, id)
	go func() { h.results <- h.checkPieces(ctx, dataset) }()
}

// checkPieces reads every piece of a seeded dataset.
func (h *holder) checkPieces(ctx context.Context, dataset index.Dataset) holdResult {
	result := holdResult{kind: selfCheckDone, dataset: dataset}
	bad, err := h.client.Verify(ctx, datasetInfoHash(dataset.DatasetID))
	if err == nil {
		// Without the data directory every piece fails, which proves nothing.
		err = h.store.CheckPresent()
	}
	if err != nil {
		result.err = err
		return result
	}
	result.complete, result.damaged = len(bad) == 0, len(bad) > 0
	return result
}

// openHeld starts seeding the datasets in dataset folders that are listed or
// retired in this feed, one at a time, first those the state cache vouches for, because the others need every
// piece read. A dataset whose folder has gone is forgotten, so that fill may
// fetch it again, and one whose folder came back is checked like a new one.
func (h *holder) openHeld(ctx context.Context, usage store.DiskUsage) {
	if h.checking || h.selfChecking || ctx.Err() != nil {
		return
	}
	onDisk := h.state.Datasets()
	for id := range usage.Datasets {
		if _, recorded := h.state.Dataset(id); !recorded {
			onDisk = append(onDisk, store.DatasetState{ID: id})
		}
	}
	if len(onDisk) == 0 {
		return
	}
	log := h.byID()
	var vouched, unchecked []queuedOpen
	for _, folder := range onDisk {
		if _, there := usage.Datasets[folder.ID]; !there {
			if err := h.stopSeeding(folder.ID); err != nil {
				h.problemOnce(folder.ID, err)
				continue
			}
			h.forget(folder.ID)
			continue
		}
		dataset, known := log[folder.ID]
		_, dropped := h.drops[folder.ID]
		switch {
		case h.evicting[folder.ID] || h.stopped != nil && h.stopped.dataset.DatasetID == folder.ID:
		case h.seeding[folder.ID] || h.refused[folder.ID] || h.tried[folder.ID] == h.round || dropped || h.jobs[folder.ID] != nil:
		case !known:
			h.problemOnce(folder.ID, errors.New("on disk, but not in this feed's index; left alone and not seeded"))
		case h.damaged[folder.ID]: // repairs has it
		case takenDown(dataset.Status):
			// applyOrders has reported why it is still here.
		case folder.Complete:
			vouched = append(vouched, queuedOpen{dataset, true})
		default:
			unchecked = append(unchecked, queuedOpen{dataset, false})
		}
	}
	if len(vouched)+len(unchecked) == 0 {
		return
	}
	h.checking = true
	h.queue = slices.Concat(vouched, unchecked)
	h.openNext(ctx)
}

// openNext opens the next queued dataset, and saves the state after the last.
func (h *holder) openNext(ctx context.Context) {
	for len(h.queue) > 0 && ctx.Err() == nil {
		next := h.queue[0]
		h.queue = h.queue[1:]
		id := next.dataset.DatasetID
		_, dropped := h.drops[id]
		_, deleted := h.log.orders[id]
		// A dataset whose folder went away may have been downloaded meanwhile.
		if dropped || deleted || h.jobs[id] != nil || h.seeding[id] {
			continue
		}
		ctx := h.startJob(ctx, id)
		go func() { h.results <- h.open(ctx, next.dataset, next.vouched) }()
		return
	}
	h.queue = nil
	h.checking = false
	h.saveState()
}

// open seeds one dataset already in its dataset folder. Without the state
// cache's word, every piece is checked first.
func (h *holder) open(ctx context.Context, dataset index.Dataset, vouched bool) holdResult {
	id := dataset.DatasetID
	result := holdResult{kind: opened, dataset: dataset}
	metadata, err := h.store.LoadDatasetTorrent(id)
	if err == nil {
		err = checkTorrent(dataset, metadata)
	}
	if err != nil {
		if metadata, result.err = h.fetchMetadata(ctx, id); result.err != nil {
			return result
		}
		if result.err = checkTorrent(dataset, metadata); result.err != nil {
			return result
		}
		if result.err = h.store.SaveDatasetTorrent(id, metadata); result.err != nil {
			return result
		}
	}
	add := h.client.SeedTorrent
	if vouched {
		add = h.client.ResumeSeeding
	}
	result.err = h.seed(ctx, id, metadata, add)
	if errors.Is(result.err, swarm.ErrPieceMismatch) {
		// Without the data directory every piece fails, which proves nothing.
		if result.err = h.store.CheckPresent(); result.err == nil {
			result.damaged = true
		}
	}
	result.seeding = result.err == nil && !result.damaged
	result.complete = result.seeding && !vouched
	return result
}

func (h *holder) seed(ctx context.Context, id string, metadata []byte, add func(context.Context, []byte, string) (swarm.Torrent, error)) error {
	dir, err := h.store.PlainDatasetDir(id)
	if err != nil {
		return err
	}
	_, err = add(ctx, metadata, dir)
	return err
}

// finish takes one result, records it and, after a download, plans again.
func (h *holder) finish(ctx context.Context, result holdResult) {
	id := result.dataset.DatasetID
	switch result.kind {
	case audited, roundDone:
		h.finishAudit(ctx, result)
		return
	case stopChecked:
		h.finishStopCheck(ctx, result)
		return
	case announced:
		h.announcing = false
		h.running--
		if result.err != nil && ctx.Err() == nil {
			h.emit(Event{Kind: EventUpkeepFailed, Reason: result.err.Error(), Err: result.err})
		}
		return
	case sampled:
		h.recordSample(ctx, result)
		return
	case samplingDone:
		h.sampling = false
		h.running--
		h.saveState()
		return
	}
	h.endJob(id)
	// A drop may have ended this job, and could not erase the dataset before.
	defer h.applyDrops(ctx)
	if result.kind == selfCheckDone {
		h.selfChecking = false
	}
	if result.seeding {
		h.seeding[id] = true
	}
	if (result.complete || result.seeding) && id == h.state.Replacement(h.feed) {
		// The tries until now do not count against a later repair.
		if err := h.state.SetReplacementTries(h.feed, 0, 0); err != nil {
			h.problem(id, fmt.Errorf("record the tries of the replacement: %w", err))
		}
	}
	if result.complete {
		h.record(id, true)
	}
	// What failed because the client is stopping, or because the dataset was
	// dropped or taken down, did not fail.
	_, dropped := h.drops[id]
	stopped := h.takenDown[id]
	delete(h.takenDown, id)
	failed := result.err != nil && ctx.Err() == nil && !dropped && !stopped
	if failed {
		h.tried[id] = h.round
	}
	if result.damaged {
		h.damage(result.dataset)
	}
	if result.kind == selfCheckDone {
		switch {
		case result.complete:
			h.emit(datasetEvent(EventDatasetChecked, result.dataset, nil))
		case failed:
			h.problem(id, fmt.Errorf("the check of its pieces did not finish: %w", result.err))
		}
		// No dataset on disk was opened meanwhile, and damage needs a repair.
		h.replan(ctx)
		h.selfCheck(ctx)
		return
	}
	if failed && !result.complete && id == h.state.Replacement(h.feed) {
		h.countReplacementTry(result.verified)
	}
	if result.kind == opened {
		switch {
		case failed && hopeless(result.err):
			h.refuse(result.dataset, fmt.Errorf("left alone and not seeded: %w", result.err))
		case failed:
			h.problem(id, fmt.Errorf("not seeded yet: %w", result.err))
		}
		h.openNext(ctx)
		// A dataset that was taken down is still here, and one that came back
		// from quarantine waits for the last opening to end.
		if stopped || result.damaged || !h.checking {
			h.replan(ctx)
		}
		h.selfCheck(ctx)
		return
	}

	delete(h.active, id)
	repair := h.damaged[id]
	switch {
	case result.complete:
		kind := EventDatasetCompleted
		if repair {
			kind = EventDatasetRepaired
			delete(h.damaged, id)
		}
		h.emit(datasetEvent(kind, result.dataset, nil))
		if failed {
			h.problem(id, fmt.Errorf("not seeded yet: %w", result.err))
		}
	case failed && hopeless(result.err):
		h.refuse(result.dataset, result.err)
	case failed && repair:
		h.emit(datasetEvent(EventDatasetDamaged, result.dataset,
			fmt.Errorf("this copy is damaged and could not be repaired yet: %w", result.err)))
	case failed:
		h.emit(datasetEvent(EventDatasetStalled, result.dataset, result.err))
	case result.kind == gotMetadata && result.err == nil:
		h.saveMetadata(result.dataset, result.metadata)
	}
	h.replan(ctx)
}

func (h *holder) replan(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if _, err := h.plan(ctx); err != nil {
		h.problem("", err)
	}
}

// damage records that a dataset failed a piece check, so it is not held for any
// purpose. The next plan starts its repair.
func (h *holder) damage(dataset index.Dataset) {
	h.damaged[dataset.DatasetID] = true
	h.outOfService(dataset.DatasetID)
	reason := "this copy failed its piece check; it is not held or seeded until it is repaired"
	h.emit(datasetEvent(EventDatasetDamaged, dataset, errors.New(reason)))
}

// forget removes what is known about the copy in a dataset folder that is gone,
// and the audits of its other holders, as a rescan does.
func (h *holder) forget(id string) bool {
	delete(h.damaged, id)
	audits := h.ledger.Forget(datasetInfoHash(id))
	h.auditsForgotten = h.auditsForgotten || audits
	retry := h.state.RemoveRecord("eviction-retry", id)
	givenUp := h.state.RemoveRecord("eviction-given-up", id)
	return h.state.RemoveRecord("dataset", id) || audits || retry || givenUp
}

// saveMetadata checks and saves the metadata a peer sent, so that the next plan
// can download the files it names.
func (h *holder) saveMetadata(dataset index.Dataset, metadata []byte) {
	if err := checkTorrent(dataset, metadata); err != nil {
		h.refuse(dataset, err)
	} else if err := h.store.SaveDatasetTorrent(dataset.DatasetID, metadata); err != nil {
		h.tried[dataset.DatasetID] = h.round
		if dataset.DatasetID == h.state.Replacement(h.feed) {
			h.countReplacementTry(0)
		}
		h.emit(datasetEvent(EventDatasetStalled, dataset, err))
	}
}

// errBadTorrent means a dataset's torrent is not one the client may hold.
var errBadTorrent = errors.New("bad torrent")

// hopeless reports whether trying again cannot help: the torrent is bad, or a
// link or a file is in the way that only the volunteer may remove.
func hopeless(err error) bool {
	return errors.Is(err, errBadTorrent) || errors.Is(err, store.ErrOutside) || errors.Is(err, store.ErrInvalidPath)
}

// checkTorrent refuses metadata that must not be downloaded for a dataset.
func checkTorrent(listed index.Dataset, metadata []byte) error {
	size, err := store.CheckDatasetTorrent(listed.DatasetID, metadata)
	if err == nil {
		err = swarm.CheckV1Metadata(metadata)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errBadTorrent, err)
	}
	if size > listed.Size {
		return fmt.Errorf("%w: it holds %d bytes, more than the %d in its add entry", errBadTorrent, size, listed.Size)
	}
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return fmt.Errorf("%w: %w", errBadTorrent, err)
	}
	// Empty files cost no bytes, so the budget does not limit them. The file cap
	// does not count manifest and wholes.
	files := 0
	for _, name := range info.Files {
		if name != "manifest" && name != "wholes" {
			files++
		}
	}
	if files > dataset.DefaultFileCap {
		return fmt.Errorf("%w: it holds %d files, over the cap of %d", errBadTorrent, files, dataset.DefaultFileCap)
	}
	return nil
}

// record puts a dataset's piece-check result in the state cache. While many
// datasets are being checked it writes the file at most once a minute: every
// write holds all the records, and a crash costs only the checks since the last.
// A copy that is not complete is written at once: after a crash, the old record
// would vouch for it.
func (h *holder) record(id string, complete bool) {
	record, _ := h.state.Dataset(id)
	record.ID, record.Complete = id, complete
	if complete {
		record.LastCheck = h.clock.Now()
	}
	bytes, err := h.store.DatasetDiskUse(id)
	if err == nil {
		record.Bytes = bytes
	} else if complete {
		h.problem(id, fmt.Errorf("measure the dataset: %w", err))
	}
	// Its size matters less than the result: an old record would vouch for a
	// damaged copy, or have a good one checked again at once.
	if err := h.state.SetDataset(record); err != nil {
		h.problem(id, fmt.Errorf("record the dataset: %w", err))
	}
	if !complete || !h.checking || h.unsaved || h.clock.Now().Sub(h.saved) >= time.Minute {
		h.saveState()
	}
}

func (h *holder) saveState() bool {
	h.saved = h.clock.Now()
	err := h.writeState()
	h.unsaved = err != nil
	if h.unsaved {
		h.problem("", fmt.Errorf("save the state file: %w", err))
	}
	return !h.unsaved
}

// writeState writes the state file, without the audits of forgotten datasets.
func (h *holder) writeState() error {
	if h.auditsForgotten {
		if err := h.state.SetAuditLedger(h.ledger); err != nil {
			return fmt.Errorf("forget the audits: %w", err)
		}
		h.auditsForgotten = false
	}
	return h.store.SaveState(h.state)
}

// saveAgain repeats a save that failed. Until one succeeds, the old state file
// may vouch for a copy that is damaged.
func (h *holder) saveAgain() {
	if h.unsaved {
		h.saveState()
	}
}

func (h *holder) refuse(dataset index.Dataset, err error) {
	h.refused[dataset.DatasetID] = true
	h.problem(dataset.DatasetID, err)
}

func (h *holder) problem(id string, err error) {
	h.emit(Event{Kind: EventHoldProblem, DatasetID: id, Reason: err.Error(), Err: err})
}

func (h *holder) problemOnce(id string, err error) {
	if key := id + " " + err.Error(); !h.reported[key] {
		h.reported[key] = true
		h.problem(id, err)
	}
}

func datasetEvent(kind EventKind, dataset index.Dataset, err error) Event {
	event := Event{Kind: kind, DatasetID: dataset.DatasetID, Name: dataset.Name, Bytes: dataset.Size, Err: err}
	if err != nil {
		event.Reason = err.Error()
	}
	return event
}

// datasetInfoHash returns the info hash that is a valid dataset ID.
func datasetInfoHash(id string) (infoHash [20]byte) {
	_, _ = hex.Decode(infoHash[:], []byte(id))
	return infoHash
}

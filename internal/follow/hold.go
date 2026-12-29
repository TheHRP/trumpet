package follow

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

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
}

// holder is the hold step: it runs fill, downloads what fits and seeds what is
// complete. It reads held datasets again on the self-check cycle and repairs
// what is damaged. One goroutine owns its fields. Downloads and piece checks run
// in goroutines of their own and report on results. It never deletes a file.
type holder struct {
	opts   HoldOptions
	store  *store.Store
	client swarm.FollowerClient
	clock  Clock
	emit   func(Event)

	// state is the root state cache. Nil until the first rescan succeeds.
	state    *store.State
	datasets []index.Dataset
	// round counts feed checks. tried is the round of each dataset's last
	// failed attempt, so one check tries a dataset once.
	round int
	tried map[string]int
	// refused holds datasets that no retry in this process can help: a bad
	// torrent, or a link in the folder. Fill does not see them, so they keep no
	// space from the datasets after them.
	refused map[string]bool
	// damaged holds datasets whose folder failed a piece check. They are not
	// held and not seeded until a repair has verified.
	damaged map[string]bool
	// reported holds problems already reported in this process.
	reported map[string]bool
	// active maps each running download to its size in its add entry.
	active  map[string]int64
	seeding map[string]bool
	// checking is set while the one goroutine that opens datasets already on
	// disk, or the one self-check, is running.
	checking bool
	// started places datasets without a usable last check in the cycle. It is
	// when this process began, or when the clock was last set back before that.
	started time.Time
	running int
	results chan holdResult
	// saved is when the state file was last written.
	saved time.Time
}

type holdKind int

const (
	gotMetadata holdKind = iota // a download got its torrent metadata
	downloaded                  // a download ended
	opened                      // a dataset already on disk was opened to seed
	checkingDone
	selfCheckDone
)

type holdResult struct {
	kind     holdKind
	dataset  index.Dataset
	metadata []byte
	// complete means the dataset folder has passed a check of every piece.
	complete bool
	// damaged means the dataset folder failed a piece check.
	damaged bool
	seeding bool
	err     error
}

func newHolder(opts HoldOptions, data *store.Store, client swarm.FollowerClient, clock Clock, emit func(Event)) *holder {
	if opts.MaxDownloads <= 0 {
		opts.MaxDownloads = DefaultMaxDownloads
	}
	return &holder{
		opts: opts, store: data, client: client, clock: clock, emit: emit,
		tried:    make(map[string]int),
		refused:  make(map[string]bool),
		damaged:  make(map[string]bool),
		started:  clock.Now(),
		reported: make(map[string]bool),
		active:   make(map[string]int64),
		seeding:  make(map[string]bool),
		results:  make(chan holdResult),
	}
}

// startHold runs the hold step beside the feed loop, so that a slow check does
// not hold up downloads. notify hands it the held index; stop ends it and waits
// for its downloads to end.
func (f *Follower) startHold(ctx context.Context) (notify, stop func()) {
	if f.opts.Hold == nil {
		return func() {}, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	h := newHolder(*f.opts.Hold, f.opts.Store, f.opts.Client.(swarm.FollowerClient), f.clock, func(event Event) {
		// Not through the loop's queue: that one waits for a check to let go
		// of the follower's lock, so that OnEvent may call the follower.
		if f.opts.OnEvent != nil {
			event.Time = f.now()
			f.opts.OnEvent(event)
		}
	})
	logs := make(chan []index.Dataset)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.run(ctx, logs)
	}()
	notify = func() {
		held, ok := f.CurrentIndex()
		if !ok {
			return
		}
		select {
		case logs <- index.FoldLog(held.Log).Datasets:
		case <-ctx.Done():
		}
	}
	return notify, func() {
		cancel()
		<-done
	}
}

func (h *holder) run(ctx context.Context, logs <-chan []index.Dataset) {
	for {
		select {
		case <-ctx.Done():
			// Every job ends with ctx. A dataset that finished anyway is
			// recorded, so the next start need not check it again.
			for h.running > 0 {
				h.finish(ctx, <-h.results)
			}
			return
		case datasets := <-logs:
			h.check(ctx, datasets)
		case result := <-h.results:
			h.finish(ctx, result)
		}
	}
}

// check runs the hold step for the datasets of a verified log and reports the
// summary.
func (h *holder) check(ctx context.Context, datasets []index.Dataset) {
	h.datasets = datasets
	h.round++
	if h.state == nil {
		state, err := h.store.Rescan(h.clock.Now())
		if err != nil {
			h.problem("", fmt.Errorf("rescan the data directory: %w", err))
			return
		}
		h.state = state
		for _, warning := range state.Report.Warnings {
			h.problem("", errors.New(warning))
		}
	}
	summary, err := h.plan(ctx)
	if err != nil {
		h.problem("", err)
		return
	}
	h.emit(Event{Kind: EventHoldSummary, Hold: summary})
	h.selfCheck(ctx)
}

// plan runs fill on what is on disk now and starts what it selects, up to the
// download limit. It runs again whenever a download changes the disk.
func (h *holder) plan(ctx context.Context) (HoldSummary, error) {
	drops, dropStatus, err := h.store.LoadDrops(h.clock.Now())
	if err != nil {
		return HoldSummary{}, fmt.Errorf("read the local drop list: %w", err)
	}
	h.openHeld(ctx, drops)
	usage, err := h.store.DiskUsage()
	if err != nil {
		return HoldSummary{}, fmt.Errorf("measure disk use: %w", err)
	}
	result, waiting := h.fill(usage, drops)
	for _, warning := range result.Warnings {
		h.problemOnce("", errors.New(warning))
	}

	// Everything in ToFetchNow fits together, so the order decides only who
	// goes first: score order, but a dataset that got nowhere in an earlier
	// check waits behind the rest. Otherwise a few datasets with no holder
	// could keep every place for ever.
	queue := append(h.repairs(usage, drops), result.ToFetchNow...)
	slices.SortStableFunc(queue, func(a, b index.Dataset) int {
		return cmp.Compare(h.tried[a.DatasetID], h.tried[b.DatasetID])
	})
	for _, dataset := range queue {
		// Without a drop list, a dataset the volunteer dropped could come back.
		if dropStatus.Blocked || ctx.Err() != nil || len(h.active) >= h.opts.MaxDownloads {
			break
		}
		if h.tried[dataset.DatasetID] < h.round {
			h.download(ctx, dataset)
		}
	}

	summary := HoldSummary{Used: usage.Total, Budget: h.opts.Budget, Waiting: waiting}
	for _, dataset := range h.state.Datasets() {
		if dataset.Complete {
			summary.Held++
		}
	}
	return summary, nil
}

// repairs returns the damaged datasets that may be repaired now. A repair is a
// download into the dataset folder, which fill already charges in full.
func (h *holder) repairs(usage store.DiskUsage, drops map[string]struct{}) []index.Dataset {
	if len(h.damaged) == 0 {
		return nil
	}
	// Files that are missing or short grow again. That fits, unless the
	// volunteer has lowered the budget below what is on disk.
	room := h.opts.Budget - usage.Total
	for id, size := range h.active {
		room -= max(0, size-usage.Datasets[id]-usage.Partials[id])
	}
	var queue []index.Dataset
	for _, dataset := range h.datasets {
		id := dataset.DatasetID
		_, dropped := drops[id]
		_, running := h.active[id]
		if !h.damaged[id] || h.refused[id] || dropped || running || dataset.Status != index.StatusListed {
			continue
		}
		onDisk, exists := usage.Datasets[id]
		if !exists {
			// The whole folder has gone, so it is an ordinary download again.
			delete(h.damaged, id)
			h.state.RemoveRecord("dataset", id)
			continue
		}
		missing := max(0, dataset.Size-onDisk)
		if missing > 0 && missing > room {
			h.problemOnce(id, errors.New("this copy is damaged, and the budget has no room to repair it"))
			continue
		}
		room -= missing
		queue = append(queue, dataset)
	}
	return queue
}

// fill calls place.Fill with every byte in the data directory charged once: a
// dataset folder at its size on disk, or at its full size when it is not
// complete, because a repair may fill it, and a running download at its full size. An
// idle partial download costs nothing extra when it is to be fetched now,
// because fill then sets its full size aside; any other is charged at its size
// on disk. waiting counts the wanted datasets that do not fit.
func (h *holder) fill(usage store.DiskUsage, drops map[string]struct{}) (result place.FillResult, waiting int) {
	candidates := slices.DeleteFunc(slices.Clone(h.datasets), func(dataset index.Dataset) bool {
		return h.refused[dataset.DatasetID]
	})
	other := usage.Total
	full := make(map[string]int64, len(candidates))
	for _, dataset := range candidates {
		full[dataset.DatasetID] = dataset.Size
	}
	var held []place.HeldDataset
	charge := func(id string, bytes int64) { held = append(held, place.HeldDataset{ID: id, Size: bytes}) }
	for id, bytes := range usage.Datasets {
		other -= bytes
		if folder, known := h.state.Dataset(id); known && !folder.Complete {
			bytes = max(bytes, full[id])
		}
		charge(id, bytes)
	}
	for id, bytes := range h.active {
		if _, moved := usage.Datasets[id]; !moved {
			charge(id, bytes)
		}
	}
	idle := make(map[string]int64)
	for id, bytes := range usage.Partials {
		other -= bytes
		if _, running := h.active[id]; !running {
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
			if _, running := h.active[id]; !running && !charged[id] {
				idle[id] = bytes
			}
		}
	}
	waiting = len(result.WaitingForEviction)
	for _, id := range result.WantedIDs {
		if charged[id] {
			waiting++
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
	h.running++
	if err != nil {
		// Missing or bad: it is a cache.
		go func() {
			metadata, err := h.fetchMetadata(ctx, id)
			h.results <- holdResult{kind: gotMetadata, dataset: dataset, metadata: metadata, err: err}
		}()
		return
	}
	repair := h.damaged[id]
	if !repair {
		h.emit(datasetEvent(EventDatasetStarted, dataset, nil))
	}
	go func() {
		result := holdResult{kind: downloaded, dataset: dataset}
		if result.err = h.fetch(ctx, id, repair); result.err == nil {
			result.complete = true
			result.err = h.seed(ctx, id, metadata, h.client.ResumeSeeding)
			result.seeding = result.err == nil
		}
		h.results <- result
	}()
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
// downloaded and nothing is moved.
func (h *holder) fetch(ctx context.Context, id string, repair bool) error {
	prepare := h.store.PreparePartial
	if repair {
		prepare = h.store.PlainDatasetDir
	}
	dir, err := prepare(id)
	if err != nil {
		return err
	}
	infoHash := datasetInfoHash(id)
	err = h.fetchPieces(ctx, infoHash, dir)
	// The swarm client goes on downloading after a cancelled Fetch, so the
	// torrent is always closed: an idle partial must not grow.
	if closeErr := h.client.Release(infoHash, dir); !errors.Is(closeErr, swarm.ErrTorrentNotFound) {
		err = errors.Join(err, closeErr)
	}
	if err != nil {
		return err
	}
	if repair {
		return h.store.SyncDataset(id)
	}
	return h.store.ActivatePartial(id)
}

// fetchPieces downloads a dataset and checks every piece. A file an earlier
// attempt finished is trusted by its name and size, so Fetch alone does not
// prove it. The check marks bad pieces missing, and a second Fetch replaces
// them.
func (h *holder) fetchPieces(ctx context.Context, infoHash [20]byte, dir string) error {
	var bad []int
	for range 2 {
		fetchCtx, progress, stop := h.stallGuard(ctx)
		err := stallCause(fetchCtx, h.client.Fetch(fetchCtx, infoHash, dir, nil, progress))
		stop()
		if err != nil {
			return err
		}
		if bad, err = h.client.Verify(ctx, infoHash); err != nil || len(bad) == 0 {
			return err
		}
	}
	return fmt.Errorf("%d pieces failed their check", len(bad))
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

// log returns the feed's datasets by ID.
func (h *holder) log() map[string]index.Dataset {
	log := make(map[string]index.Dataset, len(h.datasets))
	for _, dataset := range h.datasets {
		log[dataset.DatasetID] = dataset
	}
	return log
}

// selfCheck starts the next check of the self-check cycle if one is due. Only
// one dataset is read at a time, a piece after a piece, and the dataset stays
// seeded meanwhile. A folder that is not seeded is not checked here: openHeld
// checks it first if it may be seeded, and a quarantined one is never opened.
func (h *holder) selfCheck(ctx context.Context) {
	if h.checking || ctx.Err() != nil {
		return
	}
	var held []selfChecked
	for _, dataset := range h.state.Datasets() {
		if dataset.Complete && h.seeding[dataset.ID] && h.tried[dataset.ID] != h.round {
			held = append(held, selfChecked{dataset.ID, dataset.LastCheck})
		}
	}
	now := h.clock.Now()
	if now.Before(h.started) {
		h.started = now // the clock was set back, so a new cycle starts here
	}
	id, due := nextSelfCheck(held, h.started, now, SelfCheckCycle)
	if id == "" || due.After(now) {
		return
	}
	dataset, listed := h.log()[id]
	if !listed {
		dataset.DatasetID = id
	}
	h.checking = true
	h.running++
	go func() { h.results <- h.checkPieces(ctx, dataset) }()
}

// checkPieces reads every piece of a seeded dataset. A damaged one is closed at
// once, so that nothing more of it is served.
func (h *holder) checkPieces(ctx context.Context, dataset index.Dataset) holdResult {
	result := holdResult{kind: selfCheckDone, dataset: dataset}
	infoHash := datasetInfoHash(dataset.DatasetID)
	bad, err := h.client.Verify(ctx, infoHash)
	if err == nil {
		// Without the data directory every piece fails, which proves nothing.
		err = h.store.CheckPresent()
	}
	if err != nil {
		result.err = err
		return result
	}
	result.complete, result.damaged = len(bad) == 0, len(bad) > 0
	if result.damaged {
		dir, err := h.store.DatasetDir(dataset.DatasetID)
		if err == nil {
			err = h.client.Release(infoHash, dir)
		}
		result.err = err
	}
	return result
}

// openHeld starts seeding the datasets on disk that this feed lists. One
// goroutine does them all, first those the state cache vouches for, because the
// others need every piece read.
func (h *holder) openHeld(ctx context.Context, drops map[string]struct{}) {
	if h.checking || ctx.Err() != nil {
		return
	}
	onDisk := h.state.Datasets()
	if len(onDisk) == 0 {
		return
	}
	log := h.log()
	var vouched, unchecked []index.Dataset
	for _, folder := range onDisk {
		dataset, known := log[folder.ID]
		_, dropped := drops[folder.ID]
		switch {
		case h.seeding[folder.ID] || h.refused[folder.ID] || h.tried[folder.ID] == h.round || dropped:
		case !known:
			h.problemOnce(folder.ID, errors.New("on disk, but not in this feed's index; left alone and not seeded"))
		case dataset.Status != index.StatusListed:
			h.problemOnce(folder.ID, fmt.Errorf("on disk, but %s in this feed's index; left alone and not seeded", dataset.Status))
		case h.damaged[folder.ID]: // repairs has it
		case folder.Complete:
			vouched = append(vouched, dataset)
		default:
			unchecked = append(unchecked, dataset)
		}
	}
	if len(vouched)+len(unchecked) == 0 {
		return
	}
	h.checking = true
	h.running++
	go func() {
		for i, dataset := range slices.Concat(vouched, unchecked) {
			if ctx.Err() != nil {
				break
			}
			h.results <- h.open(ctx, dataset, i < len(vouched))
		}
		h.results <- holdResult{kind: checkingDone}
	}()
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
	if result.kind == checkingDone {
		h.checking = false
		h.running--
		h.saveState()
		h.selfCheck(ctx)
		return
	}
	if result.kind == selfCheckDone {
		h.checking = false
		h.running--
	}
	if result.seeding {
		h.seeding[id] = true
	}
	if result.complete {
		h.record(id, true)
	}
	// What failed because the client is stopping did not fail.
	failed := result.err != nil && ctx.Err() == nil
	if failed {
		h.tried[id] = h.round
	}
	if result.damaged {
		h.damage(ctx, result)
	}
	if result.kind == selfCheckDone {
		switch {
		case result.complete:
			h.emit(datasetEvent(EventDatasetChecked, result.dataset, nil))
		case failed:
			h.problem(id, fmt.Errorf("the check of its pieces did not finish: %w", result.err))
		}
		h.selfCheck(ctx)
		return
	}
	if result.kind == opened {
		switch {
		case result.damaged:
		case failed && hopeless(result.err):
			h.refuse(result.dataset, fmt.Errorf("left alone and not seeded: %w", result.err))
		case failed:
			h.problem(id, fmt.Errorf("not seeded yet: %w", result.err))
		}
		return
	}

	delete(h.active, id)
	h.running--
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
	if ctx.Err() != nil {
		return
	}
	if _, err := h.plan(ctx); err != nil {
		h.problem("", err)
	}
}

// damage records that a dataset failed a piece check, so it is not held for any
// purpose, and plans its repair.
func (h *holder) damage(ctx context.Context, result holdResult) {
	id := result.dataset.DatasetID
	h.damaged[id] = true
	delete(h.seeding, id)
	h.record(id, false)
	reason := "this copy failed its piece check; it is not held or seeded until it is repaired"
	h.emit(datasetEvent(EventDatasetDamaged, result.dataset, errors.New(reason)))
	if ctx.Err() != nil {
		return
	}
	if _, err := h.plan(ctx); err != nil {
		h.problem("", err)
	}
}

// saveMetadata checks and saves the metadata a peer sent, so that the next plan
// can download the files it names.
func (h *holder) saveMetadata(dataset index.Dataset, metadata []byte) {
	if err := checkTorrent(dataset, metadata); err != nil {
		h.refuse(dataset, err)
	} else if err := h.store.SaveDatasetTorrent(dataset.DatasetID, metadata); err != nil {
		h.tried[dataset.DatasetID] = h.round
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
// Damage is written at once, so that no restart takes the dataset as complete.
func (h *holder) record(id string, complete bool) {
	record, _ := h.state.Dataset(id)
	record.ID, record.Complete = id, complete
	if complete {
		record.LastCheck = h.clock.Now()
	}
	bytes, err := h.store.DatasetDiskUse(id)
	if err == nil {
		record.Bytes = bytes
	}
	// A folder that cannot be measured can still be recorded as damaged.
	if err == nil || !complete {
		err = errors.Join(err, h.state.SetDataset(record))
	}
	if err != nil {
		h.problem(id, fmt.Errorf("record the dataset: %w", err))
	}
	if !complete || !h.checking || h.clock.Now().Sub(h.saved) >= time.Minute {
		h.saveState()
	}
}

func (h *holder) saveState() {
	h.saved = h.clock.Now()
	if err := h.store.SaveState(h.state); err != nil {
		h.problem("", fmt.Errorf("save the state file: %w", err))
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

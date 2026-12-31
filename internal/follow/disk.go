package follow

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/auditround"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// FeedReturnWait is how long after a start nothing is erased for a delete or evicted
// while a feed that was followed before is not followed again. Its volunteer may not
// have given its command yet, and it may list the dataset.
const FeedReturnWait = time.Hour

// DiskOptions configures a Disk.
type DiskOptions struct {
	Client swarm.FollowerClient
	Store  *store.Store
	// Clock is injected. Nil uses RealClock.
	Clock Clock
	// OnEvent receives what belongs to no feed, such as a local drop.
	OnEvent func(Event)
}

// Disk is the hold step of every feed that one process follows on one data
// directory. Each feed plans for itself, with its own budget, in its holder. What
// the feeds share is here: the copies on disk, what runs on them and the state
// cache. One goroutine owns all of it and runs the plans in turn, so two feeds never
// decide about one copy at the same time.
type Disk struct {
	store  *store.Store
	client swarm.FollowerClient
	clock  Clock

	// expected counts the feeds that are being looked up. They may list anything.
	expected atomic.Int32
	// feeds holds the followed feeds, and base does what belongs to none of them.
	feeds []*holder
	base  *holder
	// began is when this hold step was made.
	began time.Time
	// calls runs a function on the goroutine that owns the fields. done is closed
	// when that has ended.
	calls chan func(context.Context)
	done  chan struct{}

	// state is the root state cache. Nil until the first rescan succeeds.
	state *store.State
	// damaged holds datasets whose folder failed a piece check. They are not
	// held and not seeded until a repair has verified.
	damaged map[string]bool
	seeding map[string]bool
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

	// stopped is the stop-and-check in progress, or nil. Its dataset is not served.
	stopped *stopCheck
	// evicting holds the victims whose eviction is in the ledger and whose erase is
	// not complete. They are never served.
	evicting map[string]bool
}

// NewDisk returns the hold step of a data directory, with no feed yet. A Follower
// adds its feed when it runs with Options.Disk.
func NewDisk(opts DiskOptions) *Disk {
	if opts.Clock == nil {
		opts.Clock = RealClock{}
	}
	d := &Disk{
		store: opts.Store, client: opts.Client, clock: opts.Clock, began: opts.Clock.Now(),
		calls:      make(chan func(context.Context)),
		done:       make(chan struct{}),
		damaged:    make(map[string]bool),
		started:    opts.Clock.Now().Round(0),
		clockSeen:  opts.Clock.Now().Round(0),
		seeding:    make(map[string]bool),
		jobs:       make(map[string]context.CancelFunc),
		takenDown:  make(map[string]bool),
		announced:  make(map[string]time.Time),
		erased:     make(map[string]eraseResult),
		eraseTries: make(map[string]int),
		evicting:   make(map[string]bool),
		results:    make(chan holdResult),

		auditor:      auditround.Runner{Clock: opts.Clock},
		ownAddresses: auditround.LocalAddresses,
	}
	d.base = d.newHolder("", HoldOptions{}, func(event Event) {
		if opts.OnEvent != nil {
			event.Time = d.clock.Now()
			opts.OnEvent(event)
		}
	})
	return d
}

func (d *Disk) newHolder(feed string, opts HoldOptions, emit func(Event)) *holder {
	return &holder{
		Disk: d, feed: feed, opts: opts.withDefaults(), emit: emit,
		tried:    make(map[string]int),
		refused:  make(map[string]bool),
		reported: make(map[string]bool),
		active:   make(map[string]int64),
	}
}

func (opts HoldOptions) withDefaults() HoldOptions {
	if opts.MaxDownloads <= 0 {
		opts.MaxDownloads = DefaultMaxDownloads
	}
	if opts.Quarantine <= 0 {
		opts.Quarantine = DefaultQuarantine
	}
	return opts
}

// Start runs the hold step until ctx ends or stop is called. It applies local
// drops from the start, also before it has any feed. stop waits for the downloads
// to end.
func (d *Disk) Start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	go d.run(ctx)
	return func() {
		cancel()
		<-d.done
	}
}

// do has call run on the goroutine that owns the hold step. It returns when that
// has taken it, or will never take it.
func (d *Disk) do(ctx context.Context, call func(context.Context)) {
	select {
	case d.calls <- call:
	case <-ctx.Done():
	case <-d.done:
	}
}

func (d *Disk) run(ctx context.Context) {
	defer close(d.done)
	d.base.applyDrops(ctx)
	tick := d.clock.After(DropCheckInterval)
	round := d.clock.After(swarmRound)
	for {
		select {
		case <-ctx.Done():
			// Every job ends with ctx. A dataset that finished anyway is
			// recorded, so the next start need not check it again.
			for d.running > 0 {
				result := <-d.results
				result.by.finish(ctx, result)
			}
			d.base.saveAgain()
			return
		case call := <-d.calls:
			call(ctx)
		case <-round:
			d.base.saveAgain()
			d.base.swarmUpkeep(ctx)
			d.base.startAudits(ctx)
			round = d.clock.After(swarmRound)
		case result := <-d.results:
			result.by.finish(ctx, result)
		case <-tick:
			d.base.applyDrops(ctx)
			tick = d.clock.After(DropCheckInterval)
		}
	}
}

// report hands the result of a job to the holder that started it.
func (h *holder) report(result holdResult) {
	result.by = h
	h.results <- result
}

// listed reports whether the log of any followed feed has the dataset, also when
// it is deleted there.
func (d *Disk) listed(id string) bool {
	return slices.ContainsFunc(d.feeds, func(feed *holder) bool {
		_, exists := feed.byID()[id]
		return exists
	})
}

// live reports whether a followed feed lists the dataset and has not taken it down.
func (d *Disk) live(id string) bool {
	return slices.ContainsFunc(d.feeds, func(feed *holder) bool {
		dataset, exists := feed.byID()[id]
		return exists && !takenDown(dataset.Status)
	})
}

// awaitsFeeds reports whether a feed is being looked up, or one with a folder in
// feeds/ may still come back after a start. See FeedReturnWait.
func (d *Disk) awaitsFeeds() bool {
	if d.expected.Load() > 0 {
		return true
	}
	if store.ElapsedSince(d.began, d.clock.Now()) >= FeedReturnWait {
		return false
	}
	addresses, err := d.store.FeedAddresses()
	return err != nil || slices.ContainsFunc(addresses, func(address string) bool {
		return !slices.ContainsFunc(d.feeds, func(feed *holder) bool { return feed.feed == address })
	})
}

func (d *Disk) anyChecking() bool {
	return slices.ContainsFunc(d.feeds, func(feed *holder) bool { return feed.checking })
}

// leave takes a feed out of the hold step. What it held stays on disk. As after a
// restart without the feed, what no other feed lists, or only as deleted, is not served
// any more.
func (h *holder) leave() {
	h.feeds = h.others()
	listed := h.byID()
	h.ready, h.log, h.queue = false, heldLog{}, nil
	for id, cancel := range h.jobs {
		_, own := h.active[id]
		if _, exists := listed[id]; own || exists && !h.live(id) {
			h.takenDown[id] = true
			cancel() // finish stops the seeding if the job still began it
		}
	}
	for id := range listed {
		if h.seeding[id] && !h.live(id) {
			if err := h.stopSeeding(id); err != nil {
				h.problem(id, err)
			}
		}
	}
}

// owner returns a feed that lists the dataset, and its entry there. With none it
// returns h and only the ID.
func (h *holder) owner(id string) (*holder, index.Dataset) {
	for _, feed := range append([]*holder{h}, h.others()...) {
		if dataset, exists := feed.byID()[id]; exists {
			return feed, dataset
		}
	}
	return h, index.Dataset{DatasetID: id}
}

func (h *holder) others() []*holder {
	return slices.DeleteFunc(slices.Clone(h.feeds), func(feed *holder) bool { return feed == h })
}

// listedElsewhere reports whether another followed feed still lists the dataset, so
// that its copy must stay. A feed whose index is not known yet may list it.
func (h *holder) listedElsewhere(id string) bool {
	return slices.ContainsFunc(h.others(), func(other *holder) bool {
		dataset, exists := other.byID()[id]
		return !other.ready || exists && !takenDown(dataset.Status)
	})
}

// maybeListedElsewhere is listedElsewhere, but a dataset that is deleted there
// counts too.
func (h *holder) maybeListedElsewhere(id string) bool {
	return slices.ContainsFunc(h.others(), func(other *holder) bool {
		_, exists := other.byID()[id]
		return !other.ready || exists
	})
}

// outdated reports whether this feed may have a newer index than the one it plans
// with. After replacementWait it does not count any more: a record whose index nobody
// serves would otherwise block every eviction.
func (h *holder) outdated() bool {
	return h.log.maybeOutdated != nil && h.log.maybeOutdated() &&
		(h.behind.IsZero() || store.ElapsedSince(h.behind, h.clock.Now()) < replacementWait)
}

// othersOutdated reports whether another followed feed may have a newer index than
// the one it last planned with. What it lists or wants is then not certain enough to
// erase anything.
func (h *holder) othersOutdated() bool {
	return slices.ContainsFunc(h.others(), func(other *holder) bool {
		return !other.ready || other.log.maybeOutdated == nil || other.log.maybeOutdated()
	})
}

// wantedElsewhere reports whether another followed feed wants the dataset, or may
// want it because it has not planned yet.
func (h *holder) wantedElsewhere(id string) bool {
	return slices.ContainsFunc(h.others(), func(other *holder) bool {
		return other.wanted == nil || other.wanted[id]
	})
}

// charges reports whether a dataset counts against this feed's budget: this feed
// lists it, also when it is deleted, or no followed feed does.
func (h *holder) charges(id string) bool {
	_, exists := h.byID()[id]
	return exists || !h.listed(id)
}

// charged returns the part of the disk use that counts against this feed's budget.
// Only what belongs to other followed feeds alone is left out.
func (h *holder) charged(usage store.DiskUsage) store.DiskUsage {
	others := h.others()
	if len(others) == 0 {
		return usage
	}
	mine := func(folders map[string]int64) map[string]int64 {
		folders = maps.Clone(folders)
		maps.DeleteFunc(folders, func(id string, bytes int64) bool {
			if h.charges(id) {
				return false
			}
			usage.Total -= bytes
			return true
		})
		return folders
	}
	usage.Datasets, usage.Partials = mine(usage.Datasets), mine(usage.Partials)
	usage.Quarantined, usage.Metadata = mine(usage.Quarantined), mine(usage.Metadata)
	usage.Feeds = maps.Clone(usage.Feeds)
	for _, other := range others {
		usage.Total -= usage.Feeds[other.feed]
		delete(usage.Feeds, other.feed)
	}
	return usage
}

// downloads maps each running download that counts against this feed's budget to
// its full size: its own, and those of other feeds that it lists too.
func (h *holder) downloads() map[string]int64 {
	sizes := make(map[string]int64)
	for _, other := range h.others() {
		for id, size := range other.active {
			if _, exists := h.byID()[id]; exists {
				sizes[id] = max(sizes[id], size)
			}
		}
	}
	maps.Copy(sizes, h.active)
	return sizes
}

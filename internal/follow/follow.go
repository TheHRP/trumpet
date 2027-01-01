// Package follow bootstraps one feed, keeps one verified index current and
// holds a share of the feed's datasets.
//
// A Follower parses the feed address, loads the per-feed caches, resolves the
// key history, fetches the feed key's DHT record, downloads the index it names
// and verifies it against the address and, when a log is already held, as an
// append-only extension. Only a fully verified candidate becomes current.
// CheckOnce does that once; Run repeats it on the injected clock. The package
// prints nothing: a caller learns what happened from Result and Options.OnEvent.
package follow

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// DefaultCheckInterval is the approved feed-check interval.
	DefaultCheckInterval = 30 * time.Minute
	// RepublishInterval is the least time between two successful puts of one
	// DHT item.
	RepublishInterval = time.Hour
	// DHTTimeout bounds one DHT lookup or put, so a stalled DHT cannot stop
	// the loop.
	DHTTimeout = 60 * time.Second
	// DefaultIndexTimeout bounds one index download.
	// It starts again for each indexProgressStep of new data.
	DefaultIndexTimeout = 5 * time.Minute
	// indexProgressStep is the new data that starts the index timeout again.
	// With the default timeout and size limit it asks for about 14 kB/s and
	// ends the slowest download within 11 hours.
	indexProgressStep = 4 * 1024 * 1024
	// DefaultMaxIndexBytes bounds the index size a follower will download.
	DefaultMaxIndexBytes int64 = 512 * 1024 * 1024
	// MaxIndexFiles bounds the number of files a candidate may name.
	MaxIndexFiles = 250000
	// MaxIndexMetadataBytes bounds the .torrent metadata a candidate may
	// carry before its file count is even considered.
	MaxIndexMetadataBytes = 16 * 1024 * 1024

	// Aliases used by callers and tests.
	FeedCheckInterval   = DefaultCheckInterval
	DefaultMaxIndexSize = DefaultMaxIndexBytes
)

var (
	// ErrNoRecord means the DHT had no acceptable record and no record was
	// held. There is nothing to download yet.
	ErrNoRecord = errors.New("follow: no DHT record")
	// ErrNoVerifiedIndex means a one-shot check finished without a verified
	// index, or the current pointer names a version that is not usable yet.
	ErrNoVerifiedIndex = errors.New("follow: no verified index")
	// ErrIndexTooLarge means the torrent's total size exceeds the configured
	// limit. It is a permanent refusal of that candidate.
	ErrIndexTooLarge = errors.New("follow: index exceeds the configured maximum size")
	// ErrIndexTimeout means an index download did not finish inside the
	// configured timeout. The candidate is retried at a later check.
	ErrIndexTimeout = errors.New("follow: index download timed out")
	// ErrCandidateRejected marks a candidate that was downloaded but failed
	// verification or the append-only extension check. The held index stays
	// current and the candidate is not downloaded again in this process.
	ErrCandidateRejected = errors.New("follow: index candidate rejected")
	// ErrUnverifiedIndex means the current pointer names a version that could
	// not be verified at startup. A different candidate must not replace it
	// until that version is verified or repaired.
	ErrUnverifiedIndex = errors.New("follow: current index is not verified")
	// ErrForkedKeyHistory means a new client found a fork before it had any
	// verified state to preserve. It must not choose a branch.
	ErrForkedKeyHistory = errors.New("follow: key history is forked")
	// errUnsafeIndexMetadata marks a candidate metadata layout that can
	// never be valid, so retrying the same info hash cannot help.
	errUnsafeIndexMetadata = errors.New("follow: unsafe index metadata")
	// ErrHeldIndexDamaged means the held index's files no longer match their
	// verified torrent metadata. It is the only error that clears held state.
	ErrHeldIndexDamaged = errors.New("follow: held index files do not match their torrent")
	// ErrAmbiguousIndex means the current pointer is lost and the versions on
	// disk do not extend one another, so none can be chosen safely.
	ErrAmbiguousIndex = errors.New("follow: several index versions verify and none extends the others")
	// ErrDHTTimeout means one DHT lookup or put did not finish in DHTTimeout.
	ErrDHTTimeout = errors.New("follow: DHT operation timed out")
)

// Clock is the follower's source of time and timers. Index timeouts use it,
// so tests never sleep.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the production clock.
type RealClock struct{}

// Now returns the system time.
func (RealClock) Now() time.Time { return time.Now() }

// After returns a channel that fires after d.
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// ClockFunc adapts two functions to Clock.
type ClockFunc struct {
	NowFunc   func() time.Time
	AfterFunc func(time.Duration) <-chan time.Time
}

// Now calls NowFunc, or returns the zero time when it is nil.
func (c ClockFunc) Now() time.Time {
	if c.NowFunc == nil {
		return time.Time{}
	}
	return c.NowFunc()
}

// After calls AfterFunc, or returns nil when it is nil.
func (c ClockFunc) After(d time.Duration) <-chan time.Time {
	if c.AfterFunc == nil {
		return nil
	}
	return c.AfterFunc(d)
}

// EventKind names a feed event.
type EventKind string

const (
	// EventIndexAdopted means a verified candidate became current.
	EventIndexAdopted EventKind = "index-adopted"
	// EventNewVersion is an alias for EventIndexAdopted.
	EventNewVersion = EventIndexAdopted
	// EventIndexRepaired means the version the current pointer names was
	// damaged on disk and has been rebuilt and verified. Reason says what was
	// wrong with it.
	EventIndexRepaired EventKind = "index-repaired"
	// EventCandidateRejected means a candidate failed verification. It is not
	// downloaded again while the follower runs and key history is unchanged.
	EventCandidateRejected EventKind = "candidate-rejected"
	// EventCheckFailed means a check could not complete. The held index is
	// kept and the next check tries again.
	EventCheckFailed EventKind = "check-failed"
	// EventUpkeepFailed means a re-put or the removal of an old version
	// failed. The next check tries again.
	EventUpkeepFailed EventKind = "upkeep-failed"
	// EventFreezeApplied means a freeze counts from now on, or was already in force
	// when this process loaded its index. Freeze says what it does.
	EventFreezeApplied EventKind = "freeze-applied"
	// EventDatasetStarted means a dataset's files began to download, or went
	// on from an earlier attempt.
	EventDatasetStarted EventKind = "dataset-started"
	// EventDatasetCompleted means a downloaded dataset passed its piece check
	// and is in its dataset folder.
	EventDatasetCompleted EventKind = "dataset-completed"
	// EventDatasetStalled means a download ended early. The dataset stays
	// wanted and is tried again after the next check.
	EventDatasetStalled EventKind = "dataset-stalled"
	// EventDatasetChecked means every piece of a held dataset passed the check
	// of the self-check cycle.
	EventDatasetChecked EventKind = "dataset-checked"
	// EventDatasetDamaged means a dataset on disk failed a piece check, or that
	// a repair of it ended early and is tried again after the next check. It is
	// not held until it is repaired.
	EventDatasetDamaged EventKind = "dataset-damaged"
	// EventDatasetRepaired means a damaged dataset passed its piece check again.
	EventDatasetRepaired EventKind = "dataset-repaired"
	// EventIndexChecked means every piece of the held index passed the check of
	// the self-check cycle.
	EventIndexChecked EventKind = "index-checked"
	// EventDatasetQuarantined means a dataset on disk was deleted or voided.
	// It is no longer seeded, and is erased at the first completed feed check
	// at or after Until. Reason says which entry asked for it.
	EventDatasetQuarantined EventKind = "dataset-quarantined"
	// EventDatasetRestored means a dataset left quarantine because it is listed
	// or retired again. It is seeded once every piece has been checked.
	EventDatasetRestored EventKind = "dataset-restored"
	// EventDatasetErased means a dataset was erased: for a local drop, or, with
	// a Reason, at the end of its quarantine or when it was given up as a
	// replacement. Bytes is what that freed on disk.
	EventDatasetErased EventKind = "dataset-erased"
	// EventRescueJoined means this client starts to download a rescue. Holders
	// is its holder estimate.
	EventRescueJoined EventKind = "rescue-joined"
	// EventEviction means a dataset was evicted. Reason names the replacement,
	// the count of other verified holders and the allowance used.
	EventEviction EventKind = "eviction"
	// EventEvictionWaits means a replacement waits, and nothing is evicted for it
	// yet, or that it is given up because no holder serves it. Reason says why.
	// Each distinct reason of a wait is reported once.
	EventEvictionWaits EventKind = "eviction-waits"
	// EventHoldProblem reports a dataset that is refused or not seeded, or a
	// problem with the whole hold step when DatasetID is empty.
	EventHoldProblem EventKind = "hold-problem"
	// EventHoldSummary carries Hold after each check.
	EventHoldSummary EventKind = "hold-summary"
)

// Event is one callback report. It is data; the caller decides what to print.
// DatasetID, Name and Bytes are set on the dataset events, from the add entry;
// EventDatasetErased has no Name for a local drop.
type Event struct {
	Kind      EventKind
	Time      time.Time
	InfoHash  [20]byte
	Sequence  int64
	DatasetID string
	Name      string
	Bytes     int64
	Until     time.Time
	Holders   float64
	Hold      HoldSummary
	Freeze    FreezeReport
	Reason    string
	Err       error
}

// Result is the outcome of one check or one-shot fetch.
type Result struct {
	Address         keys.FeedAddress
	RootID          string
	RootStatementID string
	FeedID          string
	Now             time.Time
	Root            keys.RootStatement
	KeySet          keys.KeySet
	Record          *feed.Record
	IndexInfoHash   [20]byte
	IndexDir        string
	Verification    *index.DirectoryVerification
	Log             index.Log
	Adopted         bool
	Rejected        bool
	Reason          error

	check int64 // the number of this check, from Follower.checks
	// freezesAsked is Follower.freezesAsked at the end of the check.
	freezesAsked time.Time
	// again is set when the check stopped at a new freeze, so that the hold step
	// comes first. Run then checks again at once.
	again bool
}

// FirstSeenRecorder is the durable first-seen log the one-shot path needs.
// The real implementation is *store.Store. RecordFirstSeenBatch is preferred
// when the recorder provides it, so a large adopted index causes one read and
// one append rather than one per entry.
type FirstSeenRecorder interface {
	RecordEntryFirstSeen(hash string, now time.Time) (time.Time, error)
	RecordKeyStatementFirstSeen(hash string, now time.Time) (time.Time, error)
}

type batchFirstSeenRecorder interface {
	RecordFirstSeenBatch(keys []store.FirstSeenKey, now time.Time) (map[store.FirstSeenKey]time.Time, error)
}

type firstSeenLoader interface {
	LoadFirstSeen(now time.Time) (map[store.FirstSeenKey]time.Time, store.FirstSeenStatus, error)
}

type firstSeenSnapshotLoader interface {
	LoadFirstSeenSnapshot(now time.Time) (map[store.FirstSeenKey]time.Time, store.FirstSeenStatus, error)
}

type firstSeenStatementsLoader interface {
	LoadFirstSeenStatementsSnapshot(now time.Time) (map[store.FirstSeenKey]time.Time, store.FirstSeenStatus, error)
}

type firstSeenReader interface {
	FirstSeen(kind store.FirstSeenKind, hash string, now ...time.Time) (time.Time, bool, error)
}

// Options configures a Follower.
type Options struct {
	// Address is the feed address text. Upper-case and surrounding whitespace
	// are accepted; the canonical lower-case text is used for every store path.
	Address string
	// Client is the swarm client used for DHT and BitTorrent operations.
	Client swarm.Client
	// Store is the open data directory.
	Store *store.Store
	// Clock is injected. Nil uses RealClock.
	Clock Clock
	// CheckInterval is the wait between two checks in Run. Zero or a negative
	// value uses DefaultCheckInterval.
	CheckInterval time.Duration
	// IndexTimeout bounds one index metadata fetch, and the time an index
	// download may go without enough progress. Zero uses DefaultIndexTimeout;
	// a negative value disables the timeout.
	IndexTimeout time.Duration
	// MaxIndexBytes bounds the index torrent size. Zero uses
	// DefaultMaxIndexBytes; a negative value disables the limit.
	MaxIndexBytes int64
	// OnEvent receives every Event when non-nil. This package never prints.
	// With Hold set, Run may call it from two goroutines at once.
	OnEvent func(Event)
	// Hold makes Run download and seed datasets. Nil keeps the index only.
	Hold *HoldOptions
	// Disk is the hold step to share with the other feeds followed on the same
	// data directory. The caller starts and stops it. Nil gives Run one of its own.
	// From New until Run, nothing is erased for a delete or evicted there, because
	// this feed may list it. So a Follower that does not run needs Leave.
	Disk *Disk
	// FirstSeen overrides Store as the first-seen recorder. Nil uses Store.
	// It may implement the batch interface, the single-record interface, or
	// both; the batch form is preferred.
	FirstSeen any
}

// Follower is one feed's check state. Its methods take turns on one lock. Use
// one Follower per feed and data directory: it removes index versions and
// scratch folders that are not its own.
type Follower struct {
	opts         Options
	clock        Clock
	address      keys.FeedAddress
	storeAddress string

	// holdMu guards opts.Hold, holder, the feed's part of the hold step, and expected,
	// which is set while opts.Disk counts this feed as one that is looked up.
	holdMu   sync.Mutex
	holder   *holder
	expected bool

	mu     sync.Mutex
	loaded bool
	// following is set by Run. Until then a fork's entries get no first-seen time.
	following bool
	checks    int64 // the number of feed checks started
	// keyTurns counts the key refreshes, so that no turn of the keys that are
	// not in force is left out.
	keyTurns int64

	eventMu sync.Mutex
	events  []Event

	root         keys.RootStatement
	haveRoot     bool
	rootItem     feed.Item
	haveRootItem bool
	keySet       keys.KeySet
	haveKeySet   bool
	// reportedFreezes has the Statement IDs of the freezes reported by this process.
	reportedFreezes map[string]bool
	// settled is the held log and the keys for which settle last wrote the times.
	settled string
	// freezeAnswers is when each trustee's freeze slot last gave an answer. It is
	// kept in memory only, so after a restart every slot is asked again before
	// anything is erased.
	freezeAnswers map[string]time.Time

	record *feed.Record

	held              *index.DirectoryVerification
	heldDir           string
	heldInfoHash      [20]byte
	hasHeld           bool
	pointerHash       string
	pointerUnverified bool
	seeded            bool
	seededHash        [20]byte
	// heldChecked is when every piece of the held index last passed. It is not
	// saved, because every start checks the index in full. It has no monotonic
	// reading, so time in which the computer slept counts.
	heldChecked time.Time
	// heldCurrent caches currentHeld's entry statuses for the keys named by
	// heldCurrentVersion.
	heldCurrent        *index.DirectoryVerification
	heldCurrentVersion string

	statementItems map[string]feed.StatementItem
	statements     map[string]keys.Statement
	// unsavedStatements has the IDs in statements whose file is not yet
	// written, or lacks a signature line.
	unsavedStatements map[string]bool
	rejected          map[[20]byte]error
	firstSeen         map[store.FirstSeenKey]time.Time
	// lastPut holds the time of each DHT item's last successful put, by the
	// item's signature, which covers its salt, sequence and value.
	lastPut map[[64]byte]time.Time
	// messages is set from PassRecords or the start of Run until Run ends.
	messages *recordMessages
	retiring map[[20]byte]retiringIndex

	oneShotBaseline          *index.DirectoryVerification
	oneShotBaselineHash      [20]byte
	oneShotBaselineMetadata  []byte
	oneShotAnchor            *index.DirectoryVerification
	oneShotPointerUnverified bool
	keyHistoryVersion        string
}

// New validates opts and returns a Follower. It does no network I/O. The
// canonical address text, not the caller's spelling, is used for every store
// path.
func New(opts Options) (*Follower, error) {
	address, err := keys.ParseFeedAddress(opts.Address)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", feed.ErrAddressTyping, err)
	}
	if opts.Client == nil {
		return nil, errors.New("follow: a swarm client is required")
	}
	if _, ok := opts.Client.(swarm.FollowerClient); !ok {
		return nil, errors.New("follow: the swarm client must support index metadata, seeding and release")
	}
	if opts.Store == nil {
		return nil, errors.New("follow: a store is required")
	}
	clock := opts.Clock
	if clock == nil {
		clock = RealClock{}
	}
	if opts.CheckInterval <= 0 {
		opts.CheckInterval = DefaultCheckInterval
	}
	if opts.IndexTimeout == 0 {
		opts.IndexTimeout = DefaultIndexTimeout
	}
	if opts.MaxIndexBytes == 0 {
		opts.MaxIndexBytes = DefaultMaxIndexBytes
	}
	canonical := address.String()
	opts.Address = canonical
	expected := opts.Disk != nil && opts.Hold != nil
	if expected {
		opts.Disk.expected.Add(1)
	}
	return &Follower{
		expected:          expected,
		opts:              opts,
		clock:             clock,
		address:           address,
		storeAddress:      canonical,
		statementItems:    make(map[string]feed.StatementItem),
		statements:        make(map[string]keys.Statement),
		unsavedStatements: make(map[string]bool),
		rejected:          make(map[[20]byte]error),
		firstSeen:         make(map[store.FirstSeenKey]time.Time),
		lastPut:           make(map[[64]byte]time.Time),
		retiring:          make(map[[20]byte]retiringIndex),
		reportedFreezes:   make(map[string]bool),
		freezeAnswers:     make(map[string]time.Time),
	}, nil
}

// NewFollower is an alias for New.
func NewFollower(opts Options) (*Follower, error) { return New(opts) }

// Address returns the parsed feed address.
func (f *Follower) Address() keys.FeedAddress { return f.address }

// RootStatementID returns the feed's storage identity: the root Statement ID
// named by the address, not the replaceable feed-key hint.
func (f *Follower) RootStatementID() string { return f.address.RootStatementID() }

// FeedID is an alias for RootStatementID.
func (f *Follower) FeedID() string { return f.RootStatementID() }

// RootID is an alias for RootStatementID.
func (f *Follower) RootID() string { return f.RootStatementID() }

// StoreAddress returns the canonical feed-address text used for per-feed
// paths in the data directory.
func (f *Follower) StoreAddress() string { return f.storeAddress }

// CurrentIndex returns the verified held index, if any, with its entries
// authorized under the follower's current key set.
func (f *Follower) CurrentIndex() (index.DirectoryVerification, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.currentHeld()
	if held == nil {
		return index.DirectoryVerification{}, false
	}
	return *held, true
}

// LoadHeld verifies and seeds the index an earlier run left, without looking
// the feed up in the DHT, and returns it as CurrentIndex does. It reports false
// when there is none or it does not load; the next check then repairs it or
// gives the reason.
func (f *Follower) LoadHeld(ctx context.Context) (index.DirectoryVerification, bool) {
	f.mu.Lock()
	if !f.loaded {
		_ = f.load(ctx, f.now())
	}
	f.mu.Unlock()
	return f.CurrentIndex()
}

func (f *Follower) now() time.Time {
	if f.clock == nil {
		return time.Now()
	}
	return f.clock.Now()
}

func (f *Follower) firstSeenSource() any {
	if f.opts.FirstSeen != nil {
		return f.opts.FirstSeen
	}
	return f.opts.Store
}

func (f *Follower) recorder() FirstSeenRecorder {
	recorder, _ := f.firstSeenSource().(FirstSeenRecorder)
	return recorder
}

// emit queues an event. The caller flushes after releasing f.mu, so a
// callback may safely call back into the follower.
func (f *Follower) emit(event Event) {
	if f.opts.OnEvent == nil {
		return
	}
	if event.Time.IsZero() {
		event.Time = f.now()
	}
	f.eventMu.Lock()
	f.events = append(f.events, event)
	f.eventMu.Unlock()
}

func (f *Follower) flushEvents() {
	if f.opts.OnEvent == nil {
		return
	}
	f.eventMu.Lock()
	events := append([]Event(nil), f.events...)
	f.events = nil
	f.eventMu.Unlock()
	for _, event := range events {
		f.opts.OnEvent(event)
	}
}

func statementItemKey(item feed.Item) string {
	h := sha1.New()
	_, _ = h.Write(item.Key[:])
	_, _ = h.Write(item.Salt)
	return hex.EncodeToString(h.Sum(nil))
}

func infoHashText(infoHash [20]byte) string { return hex.EncodeToString(infoHash[:]) }

func mustInfoHash(text string) []byte {
	decoded, _ := hex.DecodeString(text)
	return decoded
}

func (f *Follower) maxIndexBytes() int64 {
	if f.opts.MaxIndexBytes < 0 {
		return 0
	}
	if f.opts.MaxIndexBytes == 0 {
		return DefaultMaxIndexBytes
	}
	return f.opts.MaxIndexBytes
}

func (f *Follower) indexTimeout() time.Duration {
	if f.opts.IndexTimeout < 0 {
		return 0
	}
	if f.opts.IndexTimeout == 0 {
		return DefaultIndexTimeout
	}
	return f.opts.IndexTimeout
}

// withIndexTimeout returns a context cancelled with ErrIndexTimeout when the
// injected clock fires. The returned function takes the cancellation cause.
func (f *Follower) withIndexTimeout(ctx context.Context) (context.Context, func(error)) {
	timeout := f.indexTimeout()
	if timeout == 0 {
		plain, cancel := context.WithCancel(ctx)
		return plain, func(error) { cancel() }
	}
	return withTimeout(ctx, f.clock, timeout, ErrIndexTimeout)
}

// withTimeout returns a context cancelled with cause when the injected clock
// passes timeout.
func withTimeout(ctx context.Context, clock Clock, timeout time.Duration, cause error) (context.Context, func(error)) {
	timed, cancel := context.WithCancelCause(ctx)
	timer := clock.After(timeout)
	go func() {
		select {
		case <-timer:
			cancel(cause)
		case <-timed.Done():
		}
	}()
	return timed, cancel
}

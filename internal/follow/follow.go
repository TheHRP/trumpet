// Package follow keeps a followed feed's verified index current.
//
// A Follower checks one feed on the injected clock: it bootstraps or
// refreshes the key set, fetches the DHT record, downloads and verifies a
// changed index, atomically makes that index current, seeds it, and re-puts
// the record, key-statement items and root item. It never prints; events are
// reported through a callback. No unverified index is ever made current.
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
	// DefaultCheckInterval is the approved feed check interval.
	DefaultCheckInterval = 30 * time.Minute
	// DefaultIndexTimeout bounds one index download.
	DefaultIndexTimeout = 5 * time.Minute
	// DefaultMaxIndexBytes bounds the index size a follower will download.
	DefaultMaxIndexBytes int64 = 256 * 1024 * 1024

	// FeedCheckInterval is an alias for DefaultCheckInterval.
	FeedCheckInterval = DefaultCheckInterval
	// DefaultMaxIndexSize is an alias for DefaultMaxIndexBytes.
	DefaultMaxIndexSize = DefaultMaxIndexBytes
)

var (
	// ErrNoRecord means the DHT had no acceptable record and no record was
	// held. There is nothing to download yet.
	ErrNoRecord = errors.New("follow: no DHT record")
	// ErrNoVerifiedIndex means a one-shot check finished without a verified
	// index.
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
	// ErrHeldIndexDamaged means the held index's files no longer match their
	// verified torrent metadata. The next check rebuilds them.
	ErrHeldIndexDamaged = errors.New("follow: held index files do not match their torrent")
)

// Clock is the follower's source of time and timers. Implementations must
// make After fire when the injected clock advances; the loop and the index
// timeout use it, so tests never sleep.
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

// Now calls NowFunc.
func (c ClockFunc) Now() time.Time {
	if c.NowFunc == nil {
		return time.Time{}
	}
	return c.NowFunc()
}

// After calls AfterFunc.
func (c ClockFunc) After(d time.Duration) <-chan time.Time {
	if c.AfterFunc == nil {
		return nil
	}
	return c.AfterFunc(d)
}

// EventKind names a feed-loop event.
type EventKind string

const (
	// EventIndexAdopted means a verified candidate became current.
	EventIndexAdopted EventKind = "index-adopted"
	// EventNewVersion is an alias for EventIndexAdopted.
	EventNewVersion = EventIndexAdopted
	// EventCandidateRejected means a candidate was not adopted. Reason says
	// why. Network failures use the same event but are retried next tick.
	EventCandidateRejected EventKind = "candidate-rejected"
	// EventRecordRepublished means the held record was re-put successfully.
	EventRecordRepublished EventKind = "record-republished"
	// EventCheckFailed means a check could not complete. The held state is
	// unchanged and seeding continues.
	EventCheckFailed EventKind = "check-failed"
	// EventHeldInvalid means the pointer named a directory that did not
	// verify. It is not used as the held index.
	EventHeldInvalid EventKind = "held-invalid"
)

// Event is one callback report. It is data; the caller decides what to
// print.
type Event struct {
	Kind     EventKind
	Time     time.Time
	InfoHash [20]byte
	Sequence int64
	Reason   string
	Err      error
}

// Result is the outcome of one check or one-shot fetch.
type Result struct {
	Address       keys.FeedAddress
	Now           time.Time
	Root          keys.RootStatement
	KeySet        keys.KeySet
	Record        *feed.Record
	IndexInfoHash [20]byte
	IndexDir      string
	Verification  *index.DirectoryVerification
	Log           index.Log
	Adopted       bool
	Rejected      bool
	Reason        error
}

// FirstSeenRecorder is the durable first-seen log the loop needs. The real
// implementation is *store.Store.
type FirstSeenRecorder interface {
	RecordEntryFirstSeen(hash string, now time.Time) (time.Time, error)
	RecordKeyStatementFirstSeen(hash string, now time.Time) (time.Time, error)
}

type firstSeenReader interface {
	FirstSeen(kind store.FirstSeenKind, hash string, now ...time.Time) (time.Time, bool, error)
}

// Options configures a Follower.
type Options struct {
	// Address is the feed address text.
	Address string
	// Client is the swarm client used for DHT and BitTorrent operations.
	Client swarm.Client
	// Store is the open data directory.
	Store *store.Store
	// Clock is injected. Nil uses RealClock.
	Clock Clock
	// CheckInterval defaults to DefaultCheckInterval.
	CheckInterval time.Duration
	// IndexTimeout bounds one index download. Zero uses
	// DefaultIndexTimeout; a negative value disables the timeout.
	IndexTimeout time.Duration
	// MaxIndexBytes bounds the index torrent size. Zero uses
	// DefaultMaxIndexBytes; a negative value disables the limit.
	MaxIndexBytes int64
	// OnEvent receives events. Nil discards them.
	OnEvent func(Event)
	// FirstSeen overrides Store as the first-seen recorder. Nil uses Store.
	FirstSeen FirstSeenRecorder
}

// Follower is one feed's check state. It is safe for one goroutine to call
// CheckOnce and Run on the same Follower; CheckOnce calls are serialized.
type Follower struct {
	opts    Options
	clock   Clock
	address keys.FeedAddress

	mu     sync.Mutex
	loaded bool

	root         keys.RootStatement
	haveRoot     bool
	rootItem     feed.Item
	haveRootItem bool
	keySet       keys.KeySet
	haveKeySet   bool

	record *feed.Record

	held         *index.DirectoryVerification
	heldDir      string
	heldInfoHash [20]byte
	hasHeld      bool
	pointerHash  string
	seeded       bool
	seededHash   [20]byte

	statementItems map[string]feed.StatementItem
	rejected       map[[20]byte]error
}

// New validates opts and returns a Follower. It does no network I/O.
func New(opts Options) (*Follower, error) {
	address, err := keys.ParseFeedAddress(opts.Address)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", feed.ErrAddressTyping, err)
	}
	if opts.Client == nil {
		return nil, errors.New("follow: a swarm client is required")
	}
	if opts.Store == nil {
		return nil, errors.New("follow: a store is required")
	}
	clock := opts.Clock
	if clock == nil {
		clock = RealClock{}
	}
	if opts.CheckInterval == 0 {
		opts.CheckInterval = DefaultCheckInterval
	}
	if opts.IndexTimeout == 0 {
		opts.IndexTimeout = DefaultIndexTimeout
	}
	if opts.MaxIndexBytes == 0 {
		opts.MaxIndexBytes = DefaultMaxIndexBytes
	}
	return &Follower{
		opts:           opts,
		clock:          clock,
		address:        address,
		statementItems: make(map[string]feed.StatementItem),
		rejected:       make(map[[20]byte]error),
	}, nil
}

// NewFollower is an alias for New.
func NewFollower(opts Options) (*Follower, error) { return New(opts) }

// Address returns the parsed feed address.
func (f *Follower) Address() keys.FeedAddress { return f.address }

// CurrentIndex returns the verified held index, if any.
func (f *Follower) CurrentIndex() (index.DirectoryVerification, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.hasHeld || f.held == nil {
		return index.DirectoryVerification{}, false
	}
	return *f.held, true
}

func (f *Follower) now() time.Time {
	if f.clock == nil {
		return time.Now()
	}
	return f.clock.Now()
}

func (f *Follower) recorder() FirstSeenRecorder {
	if f.opts.FirstSeen != nil {
		return f.opts.FirstSeen
	}
	return f.opts.Store
}

func (f *Follower) emit(event Event) {
	if f.opts.OnEvent == nil {
		return
	}
	if event.Time.IsZero() {
		event.Time = f.now()
	}
	f.opts.OnEvent(event)
}

func statementItemKey(item feed.Item) string {
	h := sha1.New()
	_, _ = h.Write(item.Key[:])
	_, _ = h.Write(item.Salt)
	return hex.EncodeToString(h.Sum(nil))
}

func (f *Follower) interval() time.Duration {
	if f.opts.CheckInterval > 0 {
		return f.opts.CheckInterval
	}
	return DefaultCheckInterval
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
	timed, cancel := context.WithCancelCause(ctx)
	timer := f.clock.After(timeout)
	go func() {
		select {
		case <-timer:
			cancel(ErrIndexTimeout)
		case <-timed.Done():
		}
	}()
	return timed, cancel
}

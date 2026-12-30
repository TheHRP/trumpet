// Package survey measures a feed from outside: it crawls the swarms of the
// feed's datasets once and reports what each peer claimed or showed. It follows
// no feed, announces nothing, uploads nothing and stores no dataset. No number
// here may reach a rescue, an eviction or the seed-and-leave report.
package survey

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// DefaultLookupsPerSecond and DefaultConnections are the limits of a crawl.
	DefaultLookupsPerSecond = 2
	DefaultConnections      = 32

	lookupTimeout = 60 * time.Second
	// maxPeers is how many addresses of one dataset are inspected. With more, a
	// partial count would look complete, so the claims stay unknown.
	maxPeers = 64
	// datasetsAtOnce bounds the datasets being measured, so that addresses do
	// not grow old while they wait for a connection.
	datasetsAtOnce = 64
	catalogsAtOnce = 4
	progressEvery  = 10 * time.Second
)

var (
	// ErrUnverifiedFeed means no index could be fetched and verified from the
	// feed address. No dataset has been contacted.
	ErrUnverifiedFeed = errors.New("the feed could not be verified")
	// ErrNoCollection means the feed has no dataset in a collection the caller
	// named.
	ErrNoCollection = errors.New("the feed has no dataset to survey in the collection")
)

// Client is what a survey asks of the swarm.
type Client interface {
	swarm.FollowerClient
	// PeerMetadata downloads a torrent's verified metadata from one peer.
	PeerMetadata(ctx context.Context, infoHash [20]byte, peer string) ([]byte, error)
	// RequestPiece downloads one whole piece from one full-claim peer and
	// checks it against its hash in metadata.
	RequestPiece(ctx context.Context, metadata []byte, peer string, index int) ([]byte, error)
}

// Options controls one survey.
type Options struct {
	// WorkDir is a temporary folder inside the client's data directory. The
	// caller removes it.
	WorkDir string
	// Collections limits the survey when it is not empty.
	Collections []string
	// All also surveys retired and deleted datasets, apart from the others.
	All bool
	// PieceCheck asks each full-claim peer for one whole piece.
	PieceCheck bool
	// LedgerDir is a data directory or an archive's work directory to read
	// verified holders from. It is only read. Empty leaves them out.
	LedgerDir string
	// LookupsPerSecond and Connections replace the defaults when not zero.
	LookupsPerSecond, Connections int
	// Checkpoint names a new file to record the finished datasets in. Resume
	// names one to continue. At most one is set.
	Checkpoint, Resume string
	// Clock is injected. Nil uses follow.RealClock.
	Clock follow.Clock
	// Random supplies the seed of the piece choices. Nil uses crypto/rand.
	Random io.Reader
	// Stderr receives progress and warnings. Nil discards them.
	Stderr io.Writer
}

func (o Options) clock() follow.Clock {
	if o.Clock == nil {
		return follow.RealClock{}
	}
	return o.Clock
}

// OpenFeed fetches and verifies the feed's current index from its address. The
// caller applies the class gate to the result before it calls Crawl. The result
// names the class even with an error, when the root statement did verify.
func OpenFeed(ctx context.Context, client Client, address string, opts Options) (follow.Result, error) {
	// The one-shot check needs a data directory for its scratch files.
	scratch, err := store.Open(filepath.Join(opts.WorkDir, "state"))
	if err != nil {
		return follow.Result{}, fmt.Errorf("open a temporary data directory: %w", err)
	}
	defer scratch.Close()
	feed, err := follow.OneShot(ctx, follow.Options{
		Address: address, Client: client, Store: scratch, Clock: opts.Clock,
	}, filepath.Join(opts.WorkDir, "index"))
	if ctx.Err() != nil {
		return feed, ctx.Err()
	}
	if err != nil {
		return feed, fmt.Errorf("%w: %w", ErrUnverifiedFeed, err)
	}
	return feed, nil
}

type crawl struct {
	client Client
	opts   Options
	clock  follow.Clock
	state  index.LogState
	seed   [32]byte

	// lookups holds the time of the next allowed lookup.
	lookups  chan time.Time
	interval time.Duration
	slots    chan struct{}
	// turns holds one chan struct{} per peer IP, so that no IP gets two
	// connections at once.
	turns sync.Map

	mu       sync.Mutex // guards what follows, and opts.Stderr
	measured map[string]Evidence
	catalogs map[string]catalogSource
}

// catalogSource is what measuring a catalog dataset learnt about fetching it.
type catalogSource struct {
	peers    []netip.AddrPort
	full     bool // peers holds only full-claim peers
	metadata []byte
}

// Crawl measures every dataset in scope once and returns the report. The report
// is complete whatever the numbers are; an error means there is none.
func Crawl(ctx context.Context, client Client, feed follow.Result, opts Options) (*Report, error) {
	if opts.LookupsPerSecond <= 0 {
		opts.LookupsPerSecond = DefaultLookupsPerSecond
	}
	if opts.Connections <= 0 {
		opts.Connections = DefaultConnections
	}
	if opts.Random == nil {
		opts.Random = cryptorand.Reader
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	c := &crawl{
		client: client, opts: opts, clock: opts.clock(), state: feed.Log.State(),
		lookups: make(chan time.Time, 1),
		// Rounded up, so that no second holds one lookup too many.
		interval: (time.Second + time.Duration(opts.LookupsPerSecond) - 1) / time.Duration(opts.LookupsPerSecond),
		slots:    make(chan struct{}, opts.Connections),
		measured: make(map[string]Evidence),
		catalogs: make(map[string]catalogSource),
	}
	c.lookups <- time.Time{}
	if opts.LedgerDir != "" {
		// A wrong folder should stop the survey now, not after the crawl.
		if _, err := readLedger(opts.LedgerDir); err != nil && !errors.Is(err, store.ErrUnreadableLedger) {
			return nil, fmt.Errorf("read the audit ledger: %w", err)
		}
	}

	report, err := newReport(feed, c.state, opts)
	if err != nil {
		return nil, err
	}
	report.Started = c.clock.Now()
	if opts.Resume == "" { // a checkpoint has the seed of its survey
		if _, err := io.ReadFull(opts.Random, c.seed[:]); err != nil {
			return nil, fmt.Errorf("choose a random seed: %w", err)
		}
	}
	check, err := c.openCheckpoint(report)
	if err != nil {
		return nil, err
	}
	defer check.close()

	if err := c.measureAll(ctx, report, check); err != nil {
		return nil, err
	}
	for i := range report.Collections {
		for j := range report.Collections[i].Datasets {
			row := &report.Collections[i].Datasets[j]
			row.Evidence = c.measured[row.ID]
		}
	}
	for i := range report.Inactive {
		report.Inactive[i].Evidence = c.measured[report.Inactive[i].ID]
	}
	if opts.LedgerDir != "" {
		c.addVerifiedHolders(report)
	}
	if err := c.addSplitFiles(ctx, report); err != nil {
		return nil, err
	}
	report.Finished = c.clock.Now()
	return report, nil
}

// measureAll measures the datasets the checkpoint does not have yet.
func (c *crawl) measureAll(ctx context.Context, report *Report, check *checkpoint) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var due []Dataset
	for _, row := range report.rows() {
		if _, done := c.measured[row.ID]; !done {
			due = append(due, row)
		}
	}
	start := c.clock.Now()
	c.say("surveying %d datasets; the DHT lookups alone take at least %s", len(due), rounded(time.Duration(len(due))*c.interval))
	shown, done := start, 0
	eachAtOnce(due, datasetsAtOnce, func(row Dataset) {
		evidence, err := c.measure(ctx, row)
		if ctx.Err() != nil {
			return // an interrupted measurement is not a result
		}
		if err != nil {
			c.say("dataset %s (%s) is unknown: %s", row.Name, row.ID, printable(err.Error()))
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if err := check.record(row.ID, evidence); err != nil {
			cancel(fmt.Errorf("write the checkpoint: %w", err))
			return
		}
		c.measured[row.ID] = evidence
		done++
		if now := c.clock.Now(); now.Sub(shown) >= progressEvery || now.Before(shown) {
			shown = now
			left := time.Duration(float64(now.Sub(start)) / float64(done) * float64(len(due)-done))
			fmt.Fprintf(c.opts.Stderr, "surveyed %d of %d datasets; about %s left\n", done, len(due), rounded(left))
		}
	})
	return context.Cause(ctx)
}

// measure looks a dataset's peers up and inspects each of them. Its error says
// why a number is unknown.
func (c *crawl) measure(ctx context.Context, row Dataset) (Evidence, error) {
	evidence := unknownEvidence()
	if !c.opts.PieceCheck {
		evidence[PieceChecked], evidence[PieceCheckedGroups] = NotMeasured, NotMeasured
	}
	id, err := dataset.ParseDatasetID(row.ID)
	if err != nil {
		return evidence, err
	}
	peers, err := c.findPeers(ctx, id)
	if err != nil {
		return evidence, fmt.Errorf("DHT lookup: %w", err)
	}
	evidence.set(Peers, peers)
	source := catalogSource{peers: peers}
	if len(peers) > maxPeers {
		source.peers = peers[:maxPeers]
		c.keepSource(row, source)
		return evidence, fmt.Errorf("the lookup gave %d peers, and at most %d are inspected", len(peers), maxPeers)
	}

	pieces := pieceCount(row.Size)
	full := c.fullClaims(ctx, id, pieces, peers)
	evidence.set(Full, full)
	source.peers, source.full = full, true
	defer func() { c.keepSource(row, source) }()
	if !c.opts.PieceCheck {
		return evidence, nil
	}
	if len(full) == 0 {
		evidence.set(PieceChecked, nil)
		return evidence, nil
	}
	source.metadata, err = c.metadata(ctx, id, row.Size, full)
	if err != nil {
		return evidence, fmt.Errorf("piece check: %w", err)
	}
	evidence.set(PieceChecked, c.askAll(ctx, full, func(peer netip.AddrPort) bool {
		_, err := c.client.RequestPiece(ctx, source.metadata, peer.String(), c.choosePiece(id, peer.Addr(), pieces))
		return err == nil
	}))
	return evidence, nil
}

func pieceCount(size int64) int {
	return int((size + swarm.DefaultPieceLength - 1) / swarm.DefaultPieceLength)
}

// fullClaims returns the peers that claim every piece now.
func (c *crawl) fullClaims(ctx context.Context, id dataset.DatasetID, pieces int, peers []netip.AddrPort) []netip.AddrPort {
	return c.askAll(ctx, peers, func(peer netip.AddrPort) bool {
		all, err := c.client.ClaimsAll(ctx, id.InfoHash(), peer.String(), pieces)
		return err == nil && all
	})
}

func (c *crawl) keepSource(row Dataset, source catalogSource) {
	if row.Collection != catalog.Collection {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.catalogs[row.ID] = source
}

// choosePiece draws one piece uniformly. The draw depends only on the seed, the
// dataset and the peer, so a resumed crawl needs no other random state.
func (c *crawl) choosePiece(id dataset.DatasetID, peer netip.Addr, pieces int) int {
	address := peer.As16()
	input := slices.Concat(c.seed[:], id[:], address[:])
	return rand.New(rand.NewChaCha8(sha256.Sum256(input))).IntN(pieces)
}

// findPeers makes one DHT lookup when the rate allows it. It returns one address
// per IP, the one with the lowest port, in address order.
func (c *crawl) findPeers(ctx context.Context, id dataset.DatasetID) ([]netip.AddrPort, error) {
	select {
	case next := <-c.lookups:
		var err error
		// A clock that was set back must not stop the crawl.
		if wait := min(next.Sub(c.clock.Now()), c.interval); wait > 0 {
			select {
			case <-c.clock.After(wait):
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		c.lookups <- c.clock.Now().Add(c.interval)
		if err != nil {
			return nil, err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	addresses, err := c.client.FindPeers(ctx, id.InfoHash())
	if err != nil {
		return nil, err
	}
	var peers []netip.AddrPort
	for _, address := range addresses {
		if peer, err := netip.ParseAddrPort(address); err == nil && peer.Port() != 0 {
			peers = append(peers, netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port()))
		}
	}
	slices.SortFunc(peers, netip.AddrPort.Compare)
	return slices.CompactFunc(peers, func(a, b netip.AddrPort) bool { return a.Addr() == b.Addr() }), nil
}

// metadata fetches a dataset's torrent metadata from the first peer that gives
// it. The client checks it against the dataset ID.
func (c *crawl) metadata(ctx context.Context, id dataset.DatasetID, size int64, peers []netip.AddrPort) ([]byte, error) {
	last := errors.New("no peer to ask for the torrent metadata")
	for _, peer := range peers {
		var metadata []byte
		err := c.connect(ctx, peer, func() (err error) {
			metadata, err = c.client.PeerMetadata(ctx, id.InfoHash(), peer.String())
			return err
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			last = err
			continue
		}
		// The ID fixes these bytes, so another peer cannot have better ones.
		if err := checkMetadata(metadata, size); err != nil {
			return nil, err
		}
		return metadata, nil
	}
	return nil, last
}

// checkMetadata accepts the metadata of a version-1 dataset of the size in its
// add entry.
func checkMetadata(metadata []byte, size int64) error {
	if err := swarm.CheckV1Metadata(metadata); err != nil {
		return err
	}
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return err
	}
	var total int64
	for _, length := range info.FileSizes {
		total += length
	}
	if info.PieceLength != swarm.DefaultPieceLength || total != size {
		return fmt.Errorf("the torrent has %d bytes in pieces of %d, not %d in pieces of %d", total, info.PieceLength, size, swarm.DefaultPieceLength)
	}
	return nil
}

// askAll asks every peer over its own connection and returns those that ask
// accepts, in the order given.
func (c *crawl) askAll(ctx context.Context, peers []netip.AddrPort, ask func(netip.AddrPort) bool) []netip.AddrPort {
	accepted := make([]bool, len(peers))
	var wait sync.WaitGroup
	for i, peer := range peers {
		wait.Go(func() {
			_ = c.connect(ctx, peer, func() error {
				accepted[i] = ask(peer)
				return nil
			})
		})
	}
	wait.Wait()
	var result []netip.AddrPort
	for i, peer := range peers {
		if accepted[i] {
			result = append(result, peer)
		}
	}
	return result
}

// connect runs do, which opens one connection to peer, when the connection limit
// allows it and no other connection to the same IP is open.
func (c *crawl) connect(ctx context.Context, peer netip.AddrPort, do func() error) error {
	turn, _ := c.turns.LoadOrStore(peer.Addr(), make(chan struct{}, 1))
	for _, limit := range []chan struct{}{turn.(chan struct{}), c.slots} {
		select {
		case limit <- struct{}{}:
			defer func() { <-limit }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return do()
}

func (c *crawl) say(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.opts.Stderr, format+"\n", args...)
}

func (c *crawl) seedText() string { return hex.EncodeToString(c.seed[:]) }

func rounded(d time.Duration) string { return d.Round(time.Second).String() }

// group returns the network a peer is counted in: its IPv4 /24 or IPv6 /32. Unlike
// audit.Group it takes private and loopback addresses, so a private swarm can be
// measured. These groups are never eviction evidence.
func group(address netip.Addr) netip.Prefix {
	bits := 32
	if address.Is4() {
		bits = 24
	}
	prefix, _ := address.WithZone("").Prefix(bits)
	return prefix
}

// eachAtOnce calls do for every item, at most limit at once, and waits.
func eachAtOnce[T any](items []T, limit int, do func(T)) {
	places := make(chan struct{}, limit)
	var wait sync.WaitGroup
	for _, item := range items {
		places <- struct{}{}
		wait.Go(func() {
			defer func() { <-places }()
			do(item)
		})
	}
	wait.Wait()
}

// printable shows control characters as '?', so text from a feed or a peer
// cannot drive the terminal or forge a line.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, text)
}

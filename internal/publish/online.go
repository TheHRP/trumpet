package publish

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// rootItemFileName is the complete signed root item in the archive work
	// directory. It is public and can be re-put without a private key.
	rootItemFileName = "root.item"
	// recordItemFileName is the current signed DHT record.
	recordItemFileName = "dht-record.item"
	// statementItemSuffix is the version-1 ready-to-put key-statement item
	// file suffix. The archive work directory holds these at its root.
	statementItemSuffix = ".dht-item"

	// DefaultRepublishInterval is the approved DHT item re-put interval.
	DefaultRepublishInterval = time.Hour

	// dhtTimeout bounds one DHT lookup or put, so a stalled DHT cannot stop
	// the re-puts. It is the limit internal/follow uses.
	dhtTimeout = 60 * time.Second
)

// errDHTTimeout means one DHT lookup or put did not finish in dhtTimeout.
var errDHTTimeout = errors.New("publish: DHT operation timed out")

// Ticker is one injected clock's repeating timer.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// Clock is the online half's time source. Tests replace both the current
// time and the repeating timer so no test waits an hour.
type Clock interface {
	Now() time.Time
	NewTicker(d time.Duration) Ticker
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

func (systemClock) NewTicker(d time.Duration) Ticker {
	ticker := time.NewTicker(d)
	return &systemTicker{ticker: ticker}
}

type systemTicker struct{ ticker *time.Ticker }

func (t *systemTicker) C() <-chan time.Time { return t.ticker.C }
func (t *systemTicker) Stop()               { t.ticker.Stop() }

// timedDHT bounds each mutable-item lookup and put on the injected clock.
type timedDHT struct {
	swarm.DHT
	clock Clock
}

func (d timedDHT) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	ctx, cancel := d.withTimeout(ctx)
	defer cancel(nil)
	value, sequence, signature, err := d.DHT.GetMutable(ctx, publicKey, salt)
	return value, sequence, signature, dhtError(ctx, err)
}

func (d timedDHT) PutMutable(ctx context.Context, publicKey [32]byte, salt []byte, sequence int64, value []byte, signature [64]byte) error {
	ctx, cancel := d.withTimeout(ctx)
	defer cancel(nil)
	return dhtError(ctx, d.DHT.PutMutable(ctx, publicKey, salt, sequence, value, signature))
}

func (d timedDHT) withTimeout(ctx context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	ticker := d.clock.NewTicker(dhtTimeout)
	go func() {
		defer ticker.Stop()
		select {
		case <-ticker.C():
			cancel(errDHTTimeout)
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// dhtError reports any failure after the time limit or the caller's own
// cancellation as that cause. A lookup that was cut short must never look
// like a real not-found answer.
func dhtError(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// OnlineOptions are the inputs of the archive's long-lived seeding half.
// WorkDir and FeedKeyPath are required. Client or ClientFactory supplies
// the running swarm client; with neither, a real client is started on the
// work directory and Port.
type OnlineOptions struct {
	WorkDir     string
	FeedKeyPath string
	Port        int

	Client        swarm.Client
	ClientFactory func() (swarm.Client, error)

	Clock             Clock
	RepublishInterval time.Duration
	// LeaveThreshold is how many verified holders every dataset needs before
	// the archive can leave. Zero means DefaultLeaveThreshold. An audit round
	// looks for audit.PriorityTarget, so it cannot be higher.
	LeaveThreshold int
	Stdout         io.Writer
	Stderr         io.Writer

	// AlreadyLocked means the caller holds the work-directory writer lock
	// for the whole lifetime of this online run. It is used by the online
	// append, which seeds the exact new index while its lock is held.
	AlreadyLocked bool
	// SkipSeed means the caller has already reconciled dataset seeding and
	// seeded the current index torrent. The online run still publishes the
	// root item, key-statement items and record.
	SkipSeed bool
	// SeededDatasets maps each dataset ID the caller already seeded to the
	// fingerprint its directory had just before that seed. The next dataset
	// pass verifies every dataset that is not listed or whose files changed
	// since that fingerprint.
	SeededDatasets map[string]string

	// saveItem is a test seam for the atomic item-file write. Nil uses
	// saveWorkItem.
	saveItem func(work *WorkDir, name string, item feed.Item) error
	// ownAddresses is a test seam for this computer's addresses. Nil reads the
	// interfaces.
	ownAddresses func() ([]netip.Addr, error)
}

// Online is one running archive seeding client: dataset and index seeding,
// keyless re-puts of the root and key-statement items, and the signed DHT
// record. It holds no private key except the feed key.
type Online struct {
	options OnlineOptions
	clock   Clock
	stdout  io.Writer
	stderr  io.Writer

	work     *WorkDir
	locked   bool
	client   swarm.Client
	owns     bool
	feedKey  keys.Key
	address  keys.FeedAddress
	root     keys.RootStatement
	verified index.DirectoryVerification
	state    publishState

	indexInfo [20]byte
	indexText string
	port      int

	record     feed.Record
	haveRecord bool
	recordPut  bool
	// putFailed is whether any put in the last republish pass failed.
	putFailed bool
	rootItem  feed.Item
	haveRoot  bool

	seededDatasets     int
	seededIDs          map[string]bool
	seededFingerprints map[string]string
	lastStatus         string
	saveItem           func(work *WorkDir, name string, item feed.Item) error
	closed             bool
	leave              *seedAndLeave
}

// OpenOnline opens the work directory, verifies its index and prepares the
// online half. It does not open a socket until Start or Run.
func OpenOnline(options OnlineOptions) (*Online, error) {
	return OpenOnlineContext(context.Background(), options)
}

// OpenOnlineContext is OpenOnline with a context for the startup repair. A
// cancelled context stops the open before the swarm client starts.
func OpenOnlineContext(ctx context.Context, options OnlineOptions) (*Online, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.WorkDir == "" {
		return nil, errors.New("publish: --work-dir is required")
	}
	if options.FeedKeyPath == "" {
		return nil, errors.New("publish: --feed-key is required")
	}
	if options.LeaveThreshold < 0 || options.LeaveThreshold > audit.PriorityTarget {
		return nil, fmt.Errorf("publish: the seed-and-leave threshold %d is not in 1..%d", options.LeaveThreshold, audit.PriorityTarget)
	}
	clock := options.Clock
	if clock == nil {
		clock = systemClock{}
	}
	stdout := options.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := options.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	// The dataset pass and the re-put ticker can report at the same
	// time, so keep writes to the caller's stream whole.
	stderr = &lockedWriter{w: stderr}
	feedKey, err := keys.Load(options.FeedKeyPath)
	if err != nil {
		return nil, fmt.Errorf("publish: read feed key: %w", err)
	}
	work, err := OpenWorkDir(options.WorkDir, false)
	if err != nil {
		return nil, err
	}
	online := &Online{
		options:            options,
		clock:              clock,
		stdout:             stdout,
		stderr:             stderr,
		work:               work,
		feedKey:            feedKey,
		port:               options.Port,
		saveItem:           options.saveItem,
		seededIDs:          make(map[string]bool),
		seededFingerprints: make(map[string]string),
	}
	if online.saveItem == nil {
		online.saveItem = func(work *WorkDir, name string, item feed.Item) error {
			return saveWorkItem(work, name, item, stderr)
		}
	}
	if !options.AlreadyLocked {
		if err := work.Lock(); err != nil {
			return nil, err
		}
		online.locked = true
	}
	// Finish an interrupted index replacement before reading the index.
	// The caller holds the writer lock, so recovery cannot race a publish.
	if err := recoverInterruptedCommit(work.Root); err != nil {
		_ = online.Close()
		return nil, fmt.Errorf("publish: recover interrupted commit: %w", err)
	}
	if err := ctx.Err(); err != nil {
		_ = online.Close()
		return nil, err
	}
	if err := online.loadIdentity(ctx); err != nil {
		_ = online.Close()
		return nil, err
	}
	return online, nil
}

// loadIdentity reads the work-directory state, verifies the index and loads
// the feed key's current identity. It opens no network connection. A missing
// or malformed publish-state is a cache miss: the index and the durable
// feed-address copy supply the facts needed to rebuild it.
func (o *Online) loadIdentity(ctx context.Context) error {
	root, address, verified, err := readVerifiedIndex(ctx, o.work, o.clock.Now)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !bytes.Equal(verified.KeySet.FeedKey, o.feedKey.PublicKey()) {
		return fmt.Errorf("publish: --feed-key is not the current feed key %s", keys.EncodePublicKey(verified.KeySet.FeedKey))
	}
	// An interrupted commit can leave index.torrent one version behind
	// index/. Rebuild it from the verified directory before seeding, and
	// reload the state the repair wrote. This also recreates a lost or
	// malformed publish-state cache.
	if err := repairWorkIndex(ctx, o.work, root, address, o.feedKey, o.stderr); err != nil {
		return fmt.Errorf("publish: repair index metadata: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state, stateOK, err := readPublishState(o.work)
	if err != nil {
		return fmt.Errorf("publish: read repaired publish state: %w", err)
	}
	if !stateOK {
		return errors.New("publish: repair did not write publish-state")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	metadata, err := readFileIfRegular(o.work.IndexTorrentPath())
	if err != nil {
		return fmt.Errorf("publish: read index torrent: %w", err)
	}
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return fmt.Errorf("publish: read index torrent metadata: %w", err)
	}
	wantName := "trumpet-index-" + root.StatementID()
	if info.Name != wantName || info.PieceLength != index.IndexPieceSize || !info.V1 || info.V2 ||
		info.Private || info.Announce != "" || len(info.AnnounceList) != 0 ||
		len(info.WebSeeds) != 0 || info.Nodes != 0 {
		return errors.New("publish: index torrent has unexpected metainfo fields")
	}
	if err := swarm.VerifyMetadata(metadata, info.InfoHash); err != nil {
		return fmt.Errorf("publish: index torrent: %w", err)
	}
	text := dataset.FormatDatasetID(info.InfoHash)
	if state.IndexInfoHash != "" && state.IndexInfoHash != text {
		fmt.Fprintf(o.stderr, "trumpet publish: publish-state names index %s but index.torrent is %s; using index.torrent\n", state.IndexInfoHash, text)
	}
	state.IndexInfoHash = text
	o.address = address
	o.root = root
	o.verified = verified
	o.state = state
	o.indexInfo = info.InfoHash
	o.indexText = text
	return nil
}

// readVerifiedIndex reads the work directory's feed address and verifies its index.
// It writes nothing.
func readVerifiedIndex(ctx context.Context, work *WorkDir, now func() time.Time) (root keys.RootStatement, address keys.FeedAddress, verified index.DirectoryVerification, err error) {
	if err = ctx.Err(); err != nil {
		return root, address, verified, err
	}
	rootBytes, err := readFileIfRegular(filepath.Join(work.IndexDir(), index.IndexRootFile))
	if err != nil {
		return root, address, verified, fmt.Errorf("publish: read existing root statement: %w", err)
	}
	if root, err = keys.ParseRootStatement(rootBytes); err != nil {
		return root, address, verified, fmt.Errorf("publish: parse existing root statement: %w", err)
	}
	if address, err = requireDurableFeedAddress(work, root.RootHash()); err != nil {
		return root, address, verified, err
	}
	indexInfo, err := os.Lstat(work.IndexDir())
	if err != nil {
		return root, address, verified, fmt.Errorf("publish: inspect existing index: %w", err)
	}
	if !indexInfo.IsDir() || indexInfo.Mode()&os.ModeSymlink != 0 {
		return root, address, verified, fmt.Errorf("publish: %s is not a real directory", work.IndexDir())
	}
	if err = ctx.Err(); err != nil {
		return root, address, verified, err
	}
	if verified, err = index.VerifyDirectory(address, work.IndexDir(), now()); err != nil {
		return root, address, verified, fmt.Errorf("publish: existing index directory does not verify: %w", err)
	}
	return root, address, verified, nil
}

// Start opens the swarm client, seeds every dataset the index lists and the
// current index torrent, then puts the root item, key-statement items and
// DHT record. DHT failures are reported and retried by the run loop; local
// seeding failures stop the start, so no record can point at an index this
// client does not serve.
func (o *Online) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.closed {
		return errors.New("publish: online client is closed")
	}
	if o.client == nil {
		client, err := o.openClient()
		if err != nil {
			return err
		}
		o.client = client
	}
	if o.seededIDs == nil {
		o.seededIDs = make(map[string]bool)
	}
	// The index must be seeded before the record points at it. Dataset
	// seeding follows the first puts so a large archive does not delay
	// the root item, key statements or record past their DHT expiry.
	if !o.options.SkipSeed {
		if err := o.seedIndex(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := o.prepareRootItem(); err != nil {
		// Seeding and the record are independent of the root item. Keep
		// serving and retry the item path on the next run; a missing root
		// only means new clients cannot bootstrap from the address yet.
		fmt.Fprintf(o.stderr, "trumpet publish: root item: %v; seeding continues\n", err)
		o.haveRoot = false
	}
	o.prepareRecord()
	o.republish(ctx)
	// Tell the operator the archive is online before a long dataset
	// pass; the final count is printed when the pass ends.
	o.printStatus()
	if !o.options.SkipSeed {
		// Datasets the caller seeded can skip a re-hash while their
		// files still match the fingerprint it took.
		o.markSeededDatasets(o.options.SeededDatasets)
		seeded := 0
		err := o.withRepublishTicker(ctx, func() error {
			var err error
			seeded, err = o.seedDatasets(ctx)
			return err
		})
		o.seededDatasets = seeded
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintf(o.stderr, "trumpet publish: dataset seeding: %v; will retry\n", err)
		}
		// Cover the end of the pass, including the last dataset, before
		// the long-lived timer starts.
		o.republish(ctx)
	} else {
		o.seededDatasets = o.markSeededDatasets(o.options.SeededDatasets)
	}
	o.printStatus()
	return nil
}

// Run starts the online half and keeps seeding and re-putting items until
// ctx is cancelled. A cancelled run stops cleanly and returns nil.
func (o *Online) Run(ctx context.Context) error {
	defer o.Close()
	if err := o.Start(ctx); err != nil {
		// Only this run's own cancellation is a clean stop. An interrupt must
		// not hide a real failure that happened at the same time, and a
		// client's own cancelled context is a failure.
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	return o.Wait(ctx)
}

// Wait runs the re-put loop after Start, and beside it audits the other holders
// of the datasets for the seed-and-leave report. It returns nil when ctx is done.
func (o *Online) Wait(ctx context.Context) error {
	if err := o.openLeave(); err != nil {
		return err
	}
	look := o.clock.NewTicker(leaveLookInterval)
	defer look.Stop()
	put := o.clock.NewTicker(putWait(o.options.RepublishInterval, o.putFailed))
	defer func() { put.Stop() }()
	o.leaveStep(ctx)
	for {
		select {
		case <-ctx.Done():
			if o.leave.running {
				o.finishRound(ctx, <-o.leave.rounds)
			}
			return nil
		case <-look.C():
			o.leaveStep(ctx)
		case round := <-o.leave.rounds:
			o.finishRound(ctx, round)
		case <-put.C():
			put.Stop()
			o.republish(ctx)
			// Reconciliation can re-hash many restored datasets. Keep
			// the items fresh during that pass too.
			_ = o.withRepublishTicker(ctx, func() error {
				o.checkStopped(ctx)
				o.reconcileDatasets(ctx)
				return nil
			})
			o.republish(ctx)
			o.printStatus()
			put = o.clock.NewTicker(putWait(o.options.RepublishInterval, o.putFailed))
		}
	}
}

// putWait is the time to the next put. After a failure it is half the
// interval, which is the design's 30-minute retry for an hourly re-put: a
// storage node may expire an item after two hours, so a retry an hour after
// a failed hourly re-put would come too late.
func putWait(interval time.Duration, failed bool) time.Duration {
	if interval <= 0 {
		interval = DefaultRepublishInterval
	}
	if failed {
		return max(interval/2, 1) // a ticker panics on a zero interval
	}
	return interval
}

// startPutTicker calls put on the re-put interval, sooner after a failure,
// until ctx ends or the returned stop function is called. put reports
// whether it failed. stop waits for a running put and may be called twice.
func startPutTicker(ctx context.Context, clock Clock, interval time.Duration, failed bool, put func() bool) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			ticker := clock.NewTicker(putWait(interval, failed))
			select {
			case <-ctx.Done():
				ticker.Stop()
				return
			case <-ticker.C():
				ticker.Stop()
				failed = put()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// withRepublishTicker runs fn while re-putting the root item, key-statement
// items and record on the republish interval. A single dataset or a restored
// set can take longer than the DHT item expiry, so the ticker runs
// concurrently with fn rather than between its steps.
func (o *Online) withRepublishTicker(ctx context.Context, fn func() error) error {
	stop := startPutTicker(ctx, o.clock, o.options.RepublishInterval, o.putFailed, func() bool {
		o.republish(ctx)
		return o.putFailed
	})
	defer stop()
	return fn()
}

// reconcileDatasets retries dataset stop and seed reconciliation after an
// error, and picks up a dataset directory that was missing and is back. It
// runs on the re-put tick, so one bad dataset does not stop the archive from
// serving the rest or from putting its record.
func (o *Online) reconcileDatasets(ctx context.Context) {
	seeded, err := o.seedDatasets(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		o.seededDatasets = seeded
		fmt.Fprintf(o.stderr, "trumpet publish: dataset seeding: %v; will retry\n", err)
		return
	}
	o.seededDatasets = seeded
}

// Close stops the swarm client and releases the work-directory lock. It is
// safe to call more than once.
func (o *Online) Close() error {
	if o == nil || o.closed {
		return nil
	}
	o.closed = true
	var first error
	if o.client != nil && o.owns {
		o.client.Close()
	}
	if o.work != nil && o.locked {
		if err := o.work.Unlock(); err != nil {
			first = err
		}
	}
	return first
}

func (o *Online) openClient() (swarm.Client, error) {
	if o.options.Client != nil {
		o.owns = false
		return o.options.Client, nil
	}
	factory := o.options.ClientFactory
	if factory == nil {
		port := o.options.Port
		workDir := o.work.Root
		factory = func() (swarm.Client, error) {
			return swarm.NewClient(swarm.Config{DataDir: workDir, Port: port})
		}
	}
	client, err := factory()
	if err != nil {
		return nil, fmt.Errorf("publish: start swarm client: %w", err)
	}
	if client == nil {
		return nil, errors.New("publish: swarm client factory returned no client")
	}
	o.owns = true
	return client, nil
}

// datasetFingerprint is a cheap change detector for the reconciliation
// pass: relative names, sizes, modes and modification times. It avoids
// re-hashing every dataset hourly while still noticing deleted, added or
// edited files. A full piece verification runs whenever it changes.
func datasetFingerprint(dir string) (string, error) {
	hash := sha256.New()
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%s\x00%d\x00%d\x00%o\n", filepath.ToSlash(relative), info.Size(), info.ModTime().UnixNano(), info.Mode())
		return nil
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// seedDatasets seeds every listed or retired dataset the work directory
// holds. It keeps going after an error, so one bad dataset does not stop
// the others. Missing dataset directories are reported and skipped: the
// archive can only seed what it holds.
func (o *Online) seedDatasets(ctx context.Context) (int, error) {
	if o.seededIDs == nil {
		o.seededIDs = make(map[string]bool)
	}
	stops, resumes := seedReconciliation(o.verified.Log.State(), o.work)
	var firstErr error
	remember := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, stop := range stops {
		id, err := parseDatasetID(stop.DatasetID)
		if err != nil {
			remember(fmt.Errorf("publish: stop dataset ID %q: %w", stop.DatasetID, err))
			continue
		}
		delete(o.seededIDs, stop.DatasetID)
		if err := o.client.StopSeeding(id); err != nil && !errors.Is(err, swarm.ErrTorrentNotFound) && !errors.Is(err, swarm.ErrOffline) {
			remember(fmt.Errorf("publish: stop seeding dataset %s: %w", stop.DatasetID, err))
			continue
		}
	}
	seeded := 0
	for _, resume := range resumes {
		if err := ctx.Err(); err != nil {
			return seeded, err
		}
		if o.stopped(resume.DatasetID) {
			continue
		}
		want, err := parseDatasetID(resume.DatasetID)
		if err != nil {
			remember(fmt.Errorf("publish: dataset ID %q: %w", resume.DatasetID, err))
			continue
		}
		stop := func() {
			if err := o.client.StopSeeding(want); err != nil && !errors.Is(err, swarm.ErrTorrentNotFound) && !errors.Is(err, swarm.ErrOffline) {
				remember(fmt.Errorf("publish: stop seeding dataset %s: %w", resume.DatasetID, err))
			}
			o.seededIDs[resume.DatasetID] = false
			delete(o.seededFingerprints, resume.DatasetID)
		}
		info, err := os.Lstat(resume.Directory)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(o.stderr, "trumpet publish: dataset %s is listed but its files are not in the work directory\n", resume.DatasetID)
			stop()
			continue
		}
		if err != nil {
			remember(fmt.Errorf("publish: inspect dataset %s: %w", resume.DatasetID, err))
			stop()
			continue
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			remember(fmt.Errorf("publish: dataset %s is not a real directory", resume.DatasetID))
			stop()
			continue
		}
		fingerprint, err := datasetFingerprint(resume.Directory)
		if err != nil {
			remember(fmt.Errorf("publish: inspect dataset %s: %w", resume.DatasetID, err))
			stop()
			continue
		}
		if o.seededIDs[resume.DatasetID] && o.seededFingerprints[resume.DatasetID] == fingerprint {
			seeded++
			continue
		}
		if err := seedDataset(ctx, o.client, o.work, o.stderr, resume.DatasetID, resume.Name, resume.Directory, want); err != nil {
			// The torrent under the wanted ID is no longer backed by
			// these files.
			remember(err)
			stop()
			continue
		}
		o.seededIDs[resume.DatasetID] = true
		if o.seededFingerprints == nil {
			o.seededFingerprints = make(map[string]string)
		}
		o.seededFingerprints[resume.DatasetID] = fingerprint
		seeded++
	}
	return seeded, firstErr
}

// seedDataset seeds a dataset from its saved .torrent metadata, so an extra
// file in the directory cannot change its dataset ID. It falls back to
// rebuilding the torrent only when the saved metadata is missing or invalid,
// and gives the client a rebuilt torrent only after its info hash matches:
// a wrong one would announce files the signed index does not list.
func seedDataset(ctx context.Context, client swarm.Client, work *WorkDir, stderr io.Writer, id, name, dir string, want [20]byte) error {
	metadataPath := filepath.Join(work.TorrentsDir(), id+".torrent")
	if metadata, err := readFileIfRegular(metadataPath); err == nil {
		if err := swarm.VerifyMetadata(metadata, want); err == nil {
			if _, err := seedTorrent(ctx, client, metadata, dir); err != nil {
				return fmt.Errorf("publish: seed dataset %s: %w", id, err)
			}
			return nil
		}
		fmt.Fprintf(stderr, "trumpet publish: dataset %s torrent file does not match its ID; rebuilding it\n", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		// A non-regular or unreadable cache is not a reason to stop
		// seeding an intact dataset directory. Rebuild in memory and
		// repair the cache only when it is safe to replace it.
		fmt.Fprintf(stderr, "trumpet publish: dataset %s torrent file cannot be read (%v); rebuilding it\n", id, err)
	}
	torrent, err := client.CreateNamed(ctx, dir, name, swarm.DefaultPieceLength)
	if err != nil {
		return fmt.Errorf("publish: rebuild torrent for dataset %s: %w", id, err)
	}
	if torrent.InfoHash != want {
		return fmt.Errorf("publish: dataset %s files no longer hash to their dataset ID", id)
	}
	if _, err := seedTorrent(ctx, client, torrent.Metadata, dir); err != nil {
		return fmt.Errorf("publish: seed dataset %s: %w", id, err)
	}
	// Repair the metadata cache so the next restart does not re-hash
	// the dataset, and an extra file cannot change its identity.
	if err := os.MkdirAll(work.TorrentsDir(), 0o755); err != nil {
		fmt.Fprintf(stderr, "trumpet publish: save rebuilt metadata for dataset %s: %v\n", id, err)
		return nil
	}
	relative := filepath.Join("torrents", id+".torrent")
	if cacheReplaceable(metadataPath) {
		if err := atomicWriteFile(work, relative, torrent.Metadata, 0o644); err != nil {
			if warn := committedWriteError(stderr, err); warn != nil {
				fmt.Fprintf(stderr, "trumpet publish: save rebuilt metadata for dataset %s: %v\n", id, warn)
			}
		}
	}
	return nil
}

// cacheReplaceable reports whether a metadata cache path may be
// replaced: it must be absent or a regular file. Unknown filesystem
// objects are left alone.
func cacheReplaceable(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// markSeededDatasets records the datasets the caller already seeded, with
// the fingerprints it took before seeding them. A fingerprint taken here
// would vouch for files nobody verified.
func (o *Online) markSeededDatasets(seeded map[string]string) int {
	_, resumes := seedReconciliation(o.verified.Log.State(), o.work)
	count := 0
	for _, resume := range resumes {
		if err := ensureRealDir(resume.Directory, false); err != nil {
			continue
		}
		fingerprint := seeded[resume.DatasetID]
		if fingerprint == "" {
			continue
		}
		o.seededIDs[resume.DatasetID] = true
		o.seededFingerprints[resume.DatasetID] = fingerprint
		count++
	}
	return count
}

// seedIndex seeds the exact index.torrent before any record is put.
func (o *Online) seedIndex(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	metadata, err := readFileIfRegular(o.work.IndexTorrentPath())
	if err != nil {
		return fmt.Errorf("publish: read index torrent: %w", err)
	}
	if err := swarm.VerifyMetadata(metadata, o.indexInfo); err != nil {
		return fmt.Errorf("publish: index torrent: %w", err)
	}
	torrent, err := seedTorrent(ctx, o.client, metadata, o.work.IndexDir())
	if err != nil {
		return fmt.Errorf("publish: seed index: %w", err)
	}
	if torrent.InfoHash != o.indexInfo {
		return fmt.Errorf("publish: seeded index has info hash %s, want %s", dataset.FormatDatasetID(torrent.InfoHash), o.indexText)
	}
	return nil
}

// SeedIndex seeds the exact index metadata at infoHash from workDir's index
// directory. It is the SeedIndex callback the online append needs: the
// record is never put before this returns successfully.
func SeedIndex(ctx context.Context, client swarm.Client, workDir string, metadata []byte, infoHash [20]byte) error {
	if err := swarm.VerifyMetadata(metadata, infoHash); err != nil {
		return err
	}
	work, err := OpenWorkDir(workDir, false)
	if err != nil {
		return err
	}
	torrent, err := seedTorrent(ctx, client, metadata, work.IndexDir())
	if err != nil {
		return fmt.Errorf("publish: seed index: %w", err)
	}
	if torrent.InfoHash != infoHash {
		return fmt.Errorf("publish: seeded index has info hash %s, want %s", dataset.FormatDatasetID(torrent.InfoHash), dataset.FormatDatasetID(infoHash))
	}
	return nil
}

// seedTorrent uses the optional follower operations. The real, fake and
// offline clients implement them; a client that does not cannot seed exact
// torrent metadata.
func seedTorrent(ctx context.Context, client swarm.Client, metadata []byte, dir string) (swarm.Torrent, error) {
	follower, ok := client.(swarm.FollowerClient)
	if !ok {
		return swarm.Torrent{}, errors.New("swarm client cannot seed existing torrent metadata")
	}
	return follower.SeedTorrent(ctx, metadata, dir)
}

func parseDatasetID(text string) ([20]byte, error) {
	var id [20]byte
	if len(text) != 40 {
		return id, fmt.Errorf("invalid dataset ID %q", text)
	}
	for i := 0; i < len(id); i++ {
		hi, ok := hexNibble(text[i*2])
		if !ok {
			return id, fmt.Errorf("invalid dataset ID %q", text)
		}
		lo, ok := hexNibble(text[i*2+1])
		if !ok {
			return id, fmt.Errorf("invalid dataset ID %q", text)
		}
		id[i] = hi<<4 | lo
	}
	return id, nil
}

// prepareRootItem loads the complete root item, creating and saving it when
// this machine holds the address hint's feed key. After a feed-key change the
// saved item is the only way to re-put the root under the old hint.
func (o *Online) prepareRootItem() error {
	path := o.work.Path(rootItemFileName)
	hintHeld := bytes.Equal(o.feedKey.PublicKey(), o.address.FeedKeyHint)
	item, loadErr := feed.LoadItem(path)
	if loadErr == nil {
		if _, err := feed.VerifyRootItem(item, o.address); err == nil {
			o.rootItem = item
			o.haveRoot = true
			return nil
		} else if !hintHeld {
			return fmt.Errorf("publish: %s: %w", rootItemFileName, err)
		}
	} else if !errors.Is(loadErr, os.ErrNotExist) && !hintHeld {
		return fmt.Errorf("publish: read %s: %w", rootItemFileName, loadErr)
	}
	if !hintHeld {
		return fmt.Errorf("publish: %s is missing and --feed-key is not the address's feed key hint; run `trumpet publish --repair-root-item --feed-key <old key>`", rootItemFileName)
	}
	// The root item is a rebuildable cache: a missing or malformed file is
	// signed again when this machine holds the hint key.
	item, err := feed.SignRootItem(o.address, o.root, o.feedKey)
	if err != nil {
		return fmt.Errorf("publish: sign root item: %w", err)
	}
	if err := o.saveItem(o.work, rootItemFileName, item); err != nil {
		return fmt.Errorf("publish: save %s: %w", rootItemFileName, err)
	}
	o.rootItem = item
	o.haveRoot = true
	return nil
}

// prepareRecord loads the last signed record, if any. It does not decide the
// sequence for a new index; republish does that.
func (o *Online) prepareRecord() {
	record, err := feed.LoadRecord(o.work.Path(recordItemFileName))
	if err != nil {
		return
	}
	if !bytes.Equal(record.Item.Key[:], o.feedKey.PublicKey()) ||
		!bytes.Equal(record.Item.Salt, feed.RecordSalt(o.root.RootHash())) {
		return
	}
	o.record = record
	o.haveRecord = true
	o.recordPut = record.IndexInfoHash == o.indexInfo
}

type recordPlan struct {
	record   feed.Record
	sequence int64
	reuse    bool
	// save asks the caller to rewrite the record cache even though the
	// sequence is a re-put. It restores a lost dht-record.item.
	save bool
}

// putRootAndStatements re-puts the root item and every current ready-made
// key-statement item, and reports whether a put failed. It holds no private
// key and writes no record state.
func (o *Online) putRootAndStatements(ctx context.Context) (failed bool) {
	dht := timedDHT{DHT: o.client, clock: o.clock}
	if !o.haveRoot {
		// A transient read or save failure at startup must not disable
		// root-item publication for the life of the process.
		if err := o.prepareRootItem(); err != nil {
			fmt.Fprintf(o.stderr, "trumpet publish: root item: %v; will retry\n", err)
		}
	}
	if o.haveRoot {
		if err := feed.PutRootItem(ctx, dht, o.rootItem); err != nil {
			fmt.Fprintf(o.stderr, "trumpet publish: put root item: %v; will retry\n", err)
			failed = true
		}
	}
	items, err := o.statementItems()
	if err != nil {
		fmt.Fprintf(o.stderr, "trumpet publish: read key-statement items: %v; will retry\n", err)
		failed = true
	}
	for _, item := range items {
		if err := feed.PutStatementItem(ctx, dht, item); err != nil {
			fmt.Fprintf(o.stderr, "trumpet publish: put key-statement item: %v; will retry\n", err)
			failed = true
		}
	}
	return failed
}

// planRecord works out the record for the current index. A re-put of the
// same index keeps its sequence and signature. A new index gets one above
// the last successful put, never below the offline half's reserved floor.
// The highest sequence known from the record file or publish-state wins, so
// a lost cache cannot lower it.
func planRecord(ctx context.Context, dht swarm.DHT, work *WorkDir, state publishState, root keys.RootStatement, feedKey keys.Key, indexInfo [20]byte) (recordPlan, error) {
	var plan recordPlan
	currentText := dataset.FormatDatasetID(indexInfo)
	highest := state.LastRecordSequence
	highestIndex := state.LastRecordIndex

	existing, existingOK, existingErr := loadRecordForFeed(work, root, feedKey)
	if existingErr != nil {
		return plan, fmt.Errorf("publish: read saved dht record: %w", existingErr)
	}
	// conflict means two different indexes are known at the highest
	// sequence. Either may already be in the DHT, so neither may be signed
	// there again. An empty index is unknown, not different.
	conflict := false
	if existingOK {
		existingText := dataset.FormatDatasetID(existing.IndexInfoHash)
		switch {
		case existing.Sequence() > highest || (existing.Sequence() == highest && highestIndex == ""):
			highest = existing.Sequence()
			highestIndex = existingText
		case existing.Sequence() == highest && existingText != highestIndex:
			conflict = true
		}
	}
	savedSequence, savedIndex := highest, highestIndex
	if conflict {
		savedIndex = ""
	}
	// A reservation made before a put for another index may already have
	// been used. Treat it as used so a new index never reuses its sequence.
	reserved := state.NextRecordIndex
	if reserved != "" && reserved != currentText && state.NextRecordSequence > highest {
		highest = state.NextRecordSequence
		highestIndex = reserved
		conflict = false
	}
	// A reservation for this index is retried at the same sequence. If the
	// put succeeded, this is a re-put of the same value; if it failed, it is
	// the retry, with no gap and no lower sequence.
	if reserved == currentText && state.NextRecordSequence > highest {
		highest = state.NextRecordSequence
		highestIndex = currentText
		conflict = false
	}

	// Every signing decision consults the DHT first. A local record can
	// be behind the DHT after a restore or when another copy of the
	// archive holds the same key, and a reservation may have been used by
	// another writer. The lookup is also what makes a same-index re-put
	// safe: a higher DHT sequence is used instead of a losing lower one.
	held, dhtIndex, dhtFound, err := currentDHTRecord(ctx, dht, root, feedKey)
	if err != nil {
		// A same-index re-put needs no new sequence, so a failed lookup
		// must not stop the refresh when the saved record or publish-state
		// already names this index at the last known sequence. A higher
		// reservation for this index, or two indexes at that sequence, does
		// need the lookup: re-putting the old one could move the feed back.
		pending := reserved == currentText && state.NextRecordSequence > savedSequence
		if savedSequence < 1 || savedIndex != currentText || pending {
			return plan, fmt.Errorf("publish: look up current DHT record: %w", err)
		}
		plan.sequence = savedSequence
		plan.reuse = true
		if existingOK && existing.IndexInfoHash == indexInfo && existing.Sequence() == savedSequence {
			plan.record = existing
			return plan, nil
		}
		// The record cache can be lost while publish-state still names the
		// last successful put. Re-sign that same index and sequence.
		record, signErr := feed.SignRecord(root.RootHash(), indexInfo, savedSequence, feedKey)
		if signErr != nil {
			return recordPlan{}, signErr
		}
		plan.record = record
		plan.save = true
		return plan, nil
	}
	dhtSequence := held.Sequence()
	if dhtFound {
		switch {
		case dhtSequence > highest:
			highest = dhtSequence
			highestIndex = dhtIndex
			conflict = false
		case dhtSequence == highest && highestIndex == "":
			highestIndex = dhtIndex
		case dhtSequence == highest && dhtIndex != highestIndex:
			// The same sequence holds a different value. It cannot be
			// replaced; the new index must use the next sequence.
			conflict = true
		}
	}
	if conflict {
		highestIndex = ""
	}
	if highest > 0 && highestIndex == currentText {
		sequence := highest
		if reserved == currentText && sequence < state.NextRecordSequence {
			sequence = state.NextRecordSequence
		}
		if sequence > maxRecordSequence {
			return plan, fmt.Errorf("publish: DHT record sequence %d is the maximum; no valid next sequence exists", sequence)
		}
		plan.sequence = sequence
		// Re-put a record already signed at this sequence exactly as it is.
		// It can carry a field this version does not know, and BEP 44 refuses
		// different bytes at the same sequence.
		if dhtFound && dhtSequence == sequence {
			plan.record = held
			return plan, nil
		}
		if existingOK && existing.Sequence() == sequence {
			plan.record = existing
			return plan, nil
		}
		record, err := feed.SignRecord(root.RootHash(), indexInfo, sequence, feedKey)
		if err != nil {
			return plan, err
		}
		plan.record = record
		return plan, nil
	}

	sequence := state.NextRecordSequence
	if sequence < 1 {
		sequence = 1
	}
	if highest > 0 && highest < maxRecordSequence && highest+1 > sequence {
		sequence = highest + 1
	} else if highest >= maxRecordSequence {
		return plan, fmt.Errorf("publish: DHT record sequence %d is the maximum; no valid next sequence exists", highest)
	}
	if sequence < 1 || sequence > maxRecordSequence {
		return plan, fmt.Errorf("publish: DHT record sequence %d is outside 1..%d", sequence, maxRecordSequence)
	}
	record, err := feed.SignRecord(root.RootHash(), indexInfo, sequence, feedKey)
	if err != nil {
		return plan, err
	}
	plan.record = record
	plan.sequence = sequence
	return plan, nil
}

// currentDHTRecord reads the record target for root and feedKey. found is
// false only for a real not-found answer. A malformed value still reports
// its sequence, with an empty indexText: that sequence is consumed and must
// not be reused.
func currentDHTRecord(ctx context.Context, dht swarm.DHT, root keys.RootStatement, feedKey keys.Key) (record feed.Record, indexText string, found bool, err error) {
	if dht == nil {
		return feed.Record{}, "", false, nil
	}
	public := feedKey.PublicKey()
	if len(public) != keys.PublicKeySize {
		return feed.Record{}, "", false, errors.New("feed key has no public key")
	}
	item := feed.Item{Salt: feed.RecordSalt(root.RootHash())}
	copy(item.Key[:], public)
	item.Value, item.Sequence, item.Signature, err = dht.GetMutable(ctx, item.Key, item.Salt)
	if errors.Is(err, swarm.ErrNotFound) {
		return feed.Record{}, "", false, nil
	}
	if err != nil {
		return feed.Record{}, "", false, err
	}
	if item.Sequence < 1 {
		return feed.Record{}, "", false, fmt.Errorf("DHT record has invalid sequence %d", item.Sequence)
	}
	record, err = feed.ParseRecord(item)
	if err != nil {
		// The sequence is still consumed even when the value cannot be
		// interpreted. Do not reuse it for a different value.
		return feed.Record{Item: item}, "", true, nil
	}
	return record, dataset.FormatDatasetID(record.IndexInfoHash), true, nil
}

const maxRecordSequence = int64(1<<63 - 1)

// followingRecordSequence returns the sequence after a successful put.
// The largest BEP 44 sequence has no successor, so it stays at the maximum;
// planRecord refuses a new index in that state.
func followingRecordSequence(sequence int64) int64 {
	if sequence >= maxRecordSequence {
		return maxRecordSequence
	}
	return sequence + 1
}

// reserveRecordForPut records the sequence the online half is about to
// put for one index. The last-successful fields are not touched. After a
// crash, a retry for the same index uses the same sequence; a new index
// uses one above it because the reserved sequence may already have been
// put.
func reserveRecordForPut(work *WorkDir, stderr io.Writer, state publishState, sequence int64, indexText string) (publishState, error) {
	if sequence < state.NextRecordSequence {
		return state, fmt.Errorf("publish: record sequence %d is below the reserved sequence %d", sequence, state.NextRecordSequence)
	}
	state.NextRecordSequence = sequence
	state.NextRecordIndex = indexText
	if err := writePublishState(work, state); err != nil {
		// The reservation must be durable before the put. A directory
		// sync failure after the rename leaves durability uncertain, so
		// do not put; the next tick retries the same sequence.
		return state, err
	}
	return state, nil
}

func loadRecordForFeed(work *WorkDir, root keys.RootStatement, feedKey keys.Key) (feed.Record, bool, error) {
	record, err := feed.LoadRecord(work.Path(recordItemFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return feed.Record{}, false, nil
		}
		// A damaged cache is not a missing cache. Treating it as
		// missing would let the sequence restart at 1.
		return feed.Record{}, false, err
	}
	if !bytes.Equal(record.Item.Key[:], feedKey.PublicKey()) ||
		!bytes.Equal(record.Item.Salt, feed.RecordSalt(root.RootHash())) {
		return feed.Record{}, false, nil
	}
	return record, true, nil
}

// republish puts the root item, the ready-made key-statement items and the
// record. A failed put is reported on stderr and retried at the next tick;
// seeding continues.
func (o *Online) republish(ctx context.Context) {
	itemsFailed := o.putRootAndStatements(ctx)
	o.putRecord(ctx)
	o.putFailed = itemsFailed || !o.recordPut
}

// putRecord plans, reserves, puts and saves the record, and leaves the
// outcome in recordPut. The sequence is written only after a successful put.
func (o *Online) putRecord(ctx context.Context) {
	dht := timedDHT{DHT: o.client, clock: o.clock}
	plan, err := planRecord(ctx, dht, o.work, o.state, o.root, o.feedKey, o.indexInfo)
	if err != nil {
		if !o.haveRecord {
			candidate := o.state.NextRecordSequence
			if candidate < 1 {
				candidate = 1
			}
			o.record = feed.Record{Item: feed.Item{Sequence: candidate}}
			o.haveRecord = true
		}
		o.recordPut = false
		fmt.Fprintf(o.stderr, "trumpet publish: prepare DHT record: %v; will retry\n", err)
		return
	}
	o.record = plan.record
	o.haveRecord = true
	state := o.state
	if !plan.reuse && plan.sequence >= state.NextRecordSequence {
		// Reserve this sequence for this index before the put. A crash or
		// a save failure after the put cannot make a later run use the same
		// sequence for a different index. The last-successful fields stay
		// untouched until the put succeeds. A same-index re-put below the
		// next-sequence floor needs no reservation: that floor already
		// stops a different index from reusing the sequence.
		reserved, err := reserveRecordForPut(o.work, o.stderr, state, plan.sequence, o.indexText)
		// Keep the reservation in memory even when the write failed:
		// the rename may already have happened, and the next attempt
		// must use the same sequence.
		state = reserved
		o.state = reserved
		if err != nil {
			fmt.Fprintf(o.stderr, "trumpet publish: reserve DHT record sequence: %v; will retry\n", err)
			o.recordPut = false
			return
		}
	}
	if err := feed.PutRecord(ctx, dht, plan.record.Item); err != nil {
		fmt.Fprintf(o.stderr, "trumpet publish: put DHT record: %v; will retry\n", err)
		o.recordPut = false
		return
	}
	if !plan.reuse || plan.save {
		if err := o.saveItem(o.work, recordItemFileName, plan.record.Item); err != nil {
			fmt.Fprintf(o.stderr, "trumpet publish: save DHT record: %v; will retry\n", err)
			o.recordPut = false
			return
		}
	}
	state = o.state
	state.IndexInfoHash = o.indexText
	state.LastRecordSequence = plan.sequence
	state.LastRecordIndex = o.indexText
	reservedIndex := state.NextRecordIndex
	reservedSequence := state.NextRecordSequence
	next := followingRecordSequence(plan.sequence)
	if next < state.NextRecordSequence {
		next = state.NextRecordSequence
	}
	state.NextRecordSequence = next
	if reservedIndex == o.indexText && reservedSequence <= plan.sequence {
		state.NextRecordIndex = ""
	}
	// Keep the successful put in memory even if the state write fails,
	// so the next tick cannot fall back to an older sequence.
	o.state = state
	if err := writePublishState(o.work, state); err != nil {
		if warn := committedWriteError(o.stderr, err); warn != nil {
			fmt.Fprintf(o.stderr, "trumpet publish: write publish state: %v; will retry\n", warn)
			o.recordPut = false
			return
		}
	}
	o.recordPut = true
}

// statementItems returns the ready-made key-statement items of the work
// directory to put again, at most one for each target: the one with the
// greatest transport sequence, but in key history the latest statement goes
// first, whichever order the signer numbered the items in. A freeze, a veto and
// an unknown kind are always put. A statement that takes a place in key history
// is put while it is the newest of its signer and kind that the verified index
// carries, so a superseded item is not. A trustee-signed one that is ahead of
// the index is put too, because its other signatures may still be on their way.
// An error means some item files could not be listed; the items returned with it
// are still valid.
func (o *Online) statementItems() ([]feed.Item, error) {
	held, heldErr := workStatementItems(o.work, o.root, o.verified.KeySet, o.stderr)
	type group struct {
		signer string
		kind   keys.StatementKind
	}
	type newestStatement struct {
		sequence  uint64
		id        string
		ambiguous bool
	}
	// Find the newest statement per signer and kind in the authorized key
	// history first. An older item file must not keep a superseded
	// statement alive after the newer one expires, and an ignored
	// statement must not suppress a valid one.
	newest := make(map[group]newestStatement)
	last := uint64(0)
	for _, statement := range o.authorizedStatements() {
		last = max(last, statement.Sequence)
		if !statement.Kind.Known() {
			continue
		}
		for _, signer := range statement.ValidSigners() {
			key := group{signer: keys.EncodePublicKey(signer), kind: statement.Kind}
			current := newest[key]
			switch {
			case statement.Sequence > current.sequence:
				newest[key] = newestStatement{sequence: statement.Sequence, id: statement.StatementID()}
			case statement.Sequence == current.sequence && current.id != "" && current.id != statement.StatementID():
				current.ambiguous = true
				newest[key] = current
			}
		}
	}
	carried := make(map[string]bool)
	for _, statement := range o.verified.KeyStatements {
		carried[statement.StatementID()] = true
	}
	// follows has the last statements of the history and the held ones that
	// continue it, link by link. Another could never apply, and must not take
	// the slot of one that can.
	follows := make(map[string]uint64)
	for _, statement := range o.authorizedStatements() {
		if statement.Sequence == last && !o.verified.KeySet.Forked {
			follows[statement.StatementID()] = last
		}
	}
	slices.SortStableFunc(held, func(a, b feed.StatementItem) int {
		return cmp.Compare(a.Statement.Sequence, b.Statement.Sequence)
	})
	// Of two rivals for one place neither is put ahead of the index, as neither
	// goes into it. One that would put another feed key in force is not either:
	// this archive still signs its record with the key in force now.
	enough := rivals(joinStatements(held), o.verified.KeySet)
	for _, item := range held {
		id, at := item.Statement.StatementID(), place{item.Statement.Previous, item.Statement.Sequence}
		parent, ok := follows[at.previous]
		if !ok || !item.Kind.Known() || item.Kind.Side() || at.sequence != parent+1 {
			continue
		}
		if ids := enough[at]; len(ids) > 1 || len(ids) == 1 && ids[0] != id || o.leadsToFeedKey(id, at.sequence) {
			continue
		}
		follows[id] = at.sequence
	}
	selected := make(map[string]feed.StatementItem)
	for _, item := range held {
		id := item.Statement.StatementID()
		want := newest[group{signer: keys.EncodePublicKey(item.Signer), kind: item.Kind}]
		switch {
		case item.Kind.Side() || !item.Kind.Known():
		case want.id == id && !want.ambiguous:
		case item.Kind != keys.KindNewFeedKey && !carried[id] && follows[id] > last:
		default:
			continue
		}
		target := string(item.Item.Key[:]) + string(item.Item.Salt)
		current, ok := selected[target]
		later := cmp.Compare(item.Item.Sequence, current.Item.Sequence)
		if item.Kind.Known() && !item.Kind.Side() {
			later = cmp.Or(cmp.Compare(item.Statement.Sequence, current.Statement.Sequence), later)
		}
		if !ok || later > 0 {
			selected[target] = item
		}
	}
	items := make([]feed.Item, 0, len(selected))
	for _, item := range selected {
		items = append(items, item.Item)
	}
	sort.Slice(items, func(i, j int) bool {
		if c := bytes.Compare(items[i].Key[:], items[j].Key[:]); c != 0 {
			return c < 0
		}
		return bytes.Compare(items[i].Salt, items[j].Salt) < 0
	})
	return items, heldErr
}

// leadsToFeedKey reports whether the index already carries a new-feed-key that
// waits, itself or through other statements, only for the one with this ID and
// sequence. One that lacks signatures or has a wrong sequence waits for nothing.
func (o *Online) leadsToFeedKey(id string, sequence uint64) bool {
	carried := make(map[string]keys.Statement, len(o.verified.KeyStatements))
	for _, statement := range o.verified.KeyStatements {
		carried[statement.StatementID()] = statement
	}
	enough := rivals(carried, o.verified.KeySet)
	for reached := []string{id}; len(reached) > 0; {
		var next []string
		for _, id := range reached {
			for _, following := range enough[place{id, sequence + 1}] {
				if carried[following].Kind == keys.KindNewFeedKey {
					return true
				}
				next = append(next, following)
			}
		}
		reached, sequence = next, sequence+1
	}
	return false
}

// authorizedStatements returns the statements the key resolver accepted:
// the feed-key terms, plus the operator and trustee statements whose
// signatures meet the current thresholds. Ignored statements must not
// suppress a valid signer's current item.
func (o *Online) authorizedStatements() []keys.Statement {
	var statements []keys.Statement
	set := o.verified.KeySet
	for _, statement := range set.KeyHistoryStatements {
		if set.Forked && statement.Sequence >= set.ForkSequence {
			// Neither side of a fork is in force.
			continue
		}
		if statement.Feed == o.root.StatementID() {
			statements = append(statements, statement)
		}
	}
	return statements
}

func (o *Online) printStatus() {
	var b strings.Builder
	fmt.Fprintf(&b, "feed address: %s\n", o.address.String())
	fmt.Fprintf(&b, "index info hash: %s\n", o.indexText)
	if o.haveRecord {
		fmt.Fprintf(&b, "record sequence: %d", o.record.Sequence())
		if !o.recordPut {
			b.WriteString(" (DHT put pending)")
		}
		b.WriteByte('\n')
	} else {
		b.WriteString("record sequence: none\n")
	}
	fmt.Fprintf(&b, "listening port: %d\n", o.listeningPort())
	fmt.Fprintf(&b, "datasets seeding: %d\n", o.seededDatasets)
	status := b.String()
	if status == o.lastStatus {
		return
	}
	o.lastStatus = status
	fmt.Fprint(o.stdout, status)
}

func (o *Online) listeningPort() int {
	if reporter, ok := o.client.(interface{ ListeningPort() int }); ok {
		if port := reporter.ListeningPort(); port > 0 {
			return port
		}
	}
	if o.port > 0 {
		return o.port
	}
	return swarm.DefaultPort
}

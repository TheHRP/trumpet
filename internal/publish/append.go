package publish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var (
	// ErrAppendStaleHead means the first entry does not chain from the head
	// the ingest machine holds. The operator must export the head again and
	// sign again; no byte is written.
	ErrAppendStaleHead = errors.New("publish: the index head has moved since the entries were signed; export again and re-sign the entries with a fresh --export-head handoff")
	// ErrAppendOnlinePending means an online append was requested without the
	// archive's long-lived seeding client or without a way to seed the exact
	// new index. The offline append is safe, but a record must not point at an
	// index no seeder serves. Use --no-seed for the offline half until TOOT-38
	// supplies the online client.
	ErrAppendOnlinePending = errors.New("publish: online append needs the archive's seeding client and index seeding; use --no-seed for the offline half")
)

// AppendOptions are the inputs of `trumpet publish --append`.
type AppendOptions struct {
	WorkDir    string
	EntryPaths []string
	// EntryFiles is an alias for EntryPaths.
	EntryFiles []string
	NoSeed     bool

	// Client is the archive's long-lived seeding client. It must be the
	// client that will seed the new index; Append stops and resumes dataset
	// seeding through it and puts the record. Nil with no ClientFactory
	// means an online append returns ErrAppendOnlinePending.
	Client swarm.Client
	// ClientFactory opens that long-lived client after validation. It is
	// not called for --no-seed or when Client is set.
	ClientFactory func() (swarm.Client, error)
	// SeedIndex seeds the exact new index torrent before the record is
	// put. Append passes the ordered metadata and its info hash. Nil means
	// an online append returns ErrAppendOnlinePending; this is the seam
	// TOOT-38 fills with the archive's seeding client.
	SeedIndex func(ctx context.Context, client swarm.Client, metadata []byte, infoHash [20]byte) error
	// FeedKeyPath signs the DHT record when the online half runs. The
	// operator key is never read here.
	FeedKeyPath string

	// AfterOnline, when non-nil, runs after the online append has seeded
	// the new index and put the record, while the work-directory lock is
	// still held and the client is still open. The long-lived CLI uses it
	// to keep seeding and re-put items until interrupted.
	AfterOnline func(ctx context.Context, client swarm.Client, result AppendResult) error

	// Clock and RepublishInterval let a long dataset pass re-put the
	// record before it expires. Nil uses the system clock and the
	// approved one-hour interval.
	Clock             Clock
	RepublishInterval time.Duration

	Now    time.Time
	Stdout io.Writer
	Stderr io.Writer
}

// AppendedEntry describes one operator entry appended by Append.
type AppendedEntry struct {
	Entry       index.Entry
	Position    int
	Kind        index.Kind
	DatasetID   string
	DatasetName string
	Target      string
	TargetKind  index.Kind
}

// DeletedDataset records what Append did about the archive's own copy of a
// dataset named by a delete entry.
type DeletedDataset struct {
	DatasetID      string
	Name           string
	Directory      string
	SeedingStopped bool
	SeedingResumed bool
	// Fingerprint describes the directory's files just before Append seeded
	// them. It is set only with SeedingResumed.
	Fingerprint string
}

// AppendResult is the outcome of one append.
type AppendResult struct {
	Entries         []AppendedEntry
	AppendedEntries []index.Entry
	Deleted         []DeletedDataset
	SeedStops       []DeletedDataset
	SeedResumes     []DeletedDataset
	WorkDirPath     string
	IndexDir        string
	IndexTorrent    string
	IndexInfoHash   [20]byte
	IndexInfoText   string
	NextRecordSeq   int64
	RecordSequence  int64
	RecordPut       bool
	// IndexSeeded reports that the exact new index was seeded. The
	// long-lived online loop may continue from this point even when a
	// later record save or state write failed.
	IndexSeeded bool
	// SeedErrors reports that dataset stop/seed reconciliation had an
	// error. The caller must re-run seeding rather than assume every
	// listed dataset is served.
	SeedErrors bool
	// OnlineError is the error the online step returned, if any, so a
	// long-lived caller can report it while it keeps seeding.
	OnlineError   error
	HeadEntryHash string
	SegmentsAdded int
	OnlinePending bool
}

type appendRun struct {
	ctx     context.Context
	options AppendOptions
	work    *WorkDir
	now     time.Time
	stderr  io.Writer

	verified  index.DirectoryVerification
	staged    index.DirectoryVerification // the new version
	address   keys.FeedAddress
	rootBytes []byte
	feedKey   keys.Key
	client    swarm.Client

	oldSegments [][]index.Entry
	newEntries  []index.Entry
	newSegs     [][]index.Entry
	appended    []AppendedEntry
	deleted     []DeletedDataset
	seedStops   []DeletedDataset
	seedResumes []DeletedDataset
	finalState  index.LogState

	stagingIndex     string
	indexTorrent     swarm.Torrent
	indexOrder       []string
	indexTorrentTemp string
	indexInfoHash    [20]byte
	indexInfoText    string
	nextRecord       int64
	recordSequence   int64
	recordPut        bool
	indexSeeded      bool
	seedErrors       bool
	clock            Clock
	state            publishState
}

// Append verifies offline-signed retire, delete and void entries against the
// work directory's current head and operator key, appends them as a new
// segment, and writes the new index version. Every check finishes before the
// work directory is written. The online half needs the archive's long-lived
// seeding client and a SeedIndex callback that seeds the exact new index
// before the record; without them, an online append returns
// ErrAppendOnlinePending and writes nothing.
func Append(args ...any) (AppendResult, error) {
	ctx := context.Background()
	var options AppendOptions
	for _, arg := range args {
		switch value := arg.(type) {
		case context.Context:
			if value != nil {
				ctx = value
			}
		case AppendOptions:
			options = value
		case *AppendOptions:
			if value != nil {
				options = *value
			}
		case []string:
			options.EntryPaths = append(options.EntryPaths, value...)
		case nil:
		default:
			return AppendResult{}, fmt.Errorf("publish: unsupported Append argument %T", arg)
		}
	}
	run := &appendRun{
		ctx:     ctx,
		options: options,
		now:     options.Now,
		stderr:  options.Stderr,
		clock:   options.Clock,
	}
	if run.now.IsZero() {
		run.now = time.Now().UTC()
	}
	if run.stderr == nil {
		run.stderr = io.Discard
	} else {
		run.stderr = &lockedWriter{w: run.stderr}
	}
	if run.clock == nil {
		run.clock = systemClock{}
	}
	if options.WorkDir == "" {
		return AppendResult{}, errors.New("publish: --work-dir is required")
	}
	entryPaths := append([]string(nil), options.EntryPaths...)
	if len(entryPaths) == 0 {
		entryPaths = append(entryPaths, options.EntryFiles...)
	}
	run.options.EntryPaths = append([]string(nil), entryPaths...)
	if len(entryPaths) == 0 {
		return AppendResult{}, errors.New("publish: --append requires at least one entry file")
	}
	if !options.NoSeed && options.Client == nil && options.ClientFactory == nil {
		return AppendResult{}, ErrAppendOnlinePending
	}
	if !options.NoSeed && options.SeedIndex == nil {
		return AppendResult{}, ErrAppendOnlinePending
	}

	work, verified, err := openVerifiedIndex(options.WorkDir, run.now)
	if err != nil {
		return AppendResult{}, err
	}
	defer work.Unlock()
	defer removeManagedTempDirIfEmpty(work.Root)
	run.work = work
	run.verified = verified
	run.rootBytes, err = readFileIfRegular(filepath.Join(work.IndexDir(), index.IndexRootFile))
	if err != nil {
		return AppendResult{}, fmt.Errorf("publish: read existing root statement: %w", err)
	}
	address, err := requireDurableFeedAddress(work, verified.Root.RootHash())
	if err != nil {
		return AppendResult{}, err
	}
	run.address = address
	if !options.NoSeed && options.FeedKeyPath == "" {
		return AppendResult{}, errors.New("publish: --feed-key is required for an online append; use --no-seed for the offline half")
	}
	if options.FeedKeyPath != "" {
		feedKey, err := keys.Load(options.FeedKeyPath)
		if err != nil {
			return AppendResult{}, fmt.Errorf("publish: read feed key: %w", err)
		}
		// An offline append may be given the old hint key to restore
		// root.item after a rotation, so it is not required to be the
		// current feed key. An online one checks it against the new version.
		run.feedKey = feedKey
	}
	run.oldSegments = make([][]index.Entry, len(verified.Log.Segments))
	for i, segment := range verified.Log.Segments {
		run.oldSegments[i] = append([]index.Entry(nil), segment.Entries...)
	}

	if err := run.readAndVerifyEntries(); err != nil {
		return AppendResult{}, err
	}
	if !options.NoSeed {
		run.client = options.Client
		if run.client == nil && options.ClientFactory != nil {
			opened, err := options.ClientFactory()
			if err != nil {
				return AppendResult{}, fmt.Errorf("publish: start swarm client: %w", err)
			}
			if opened == nil {
				return AppendResult{}, errors.New("publish: the swarm client factory returned no client")
			}
			defer opened.Close()
			run.client = opened
		}
		if run.client == nil {
			return AppendResult{}, errors.New("publish: an online append needs a swarm client; use --no-seed for the offline half")
		}
	}
	if err := run.stage(); err != nil {
		return AppendResult{}, err
	}
	if err := run.commit(); err != nil {
		return AppendResult{}, err
	}

	result := AppendResult{
		Entries:         append([]AppendedEntry(nil), run.appended...),
		AppendedEntries: append([]index.Entry(nil), run.newEntries...),
		Deleted:         append([]DeletedDataset(nil), run.deleted...),
		WorkDirPath:     work.Root,
		IndexDir:        work.IndexDir(),
		IndexTorrent:    work.IndexTorrentPath(),
		IndexInfoHash:   run.indexInfoHash,
		IndexInfoText:   run.indexInfoText,
		NextRecordSeq:   reportNextRecordSequence(work, run.state.FeedKey, run.verified.Root.RootHash(), run.indexInfoText, run.nextRecord),
		HeadEntryHash:   run.newEntries[len(run.newEntries)-1].Hash(),
		SegmentsAdded:   len(run.newSegs),
	}

	online, err := run.online(result.IndexInfoHash)
	result.NextRecordSeq = reportNextRecordSequence(work, run.state.FeedKey, run.verified.Root.RootHash(), run.indexInfoText, run.nextRecord)
	result.RecordSequence = online.sequence
	result.RecordPut = online.put
	result.IndexSeeded = run.indexSeeded
	result.SeedErrors = run.seedErrors
	result.OnlinePending = online.pending
	stopped := make(map[string]bool, len(run.seedStops))
	for _, stop := range run.seedStops {
		if stop.SeedingStopped {
			stopped[stop.DatasetID] = true
		}
	}
	for i := range run.deleted {
		run.deleted[i].SeedingStopped = stopped[run.deleted[i].DatasetID]
	}
	result.Deleted = append([]DeletedDataset(nil), run.deleted...)
	if !options.NoSeed {
		result.SeedStops = append([]DeletedDataset(nil), run.seedStops...)
		result.SeedResumes = append([]DeletedDataset(nil), run.seedResumes...)
	}
	result.OnlineError = err
	if err == nil {
		if !options.NoSeed && options.AfterOnline != nil {
			if err := options.AfterOnline(run.ctx, run.client, result); err != nil {
				return result, err
			}
		}
		return result, nil
	}
	// Once the exact new index is seeded, a later DHT or disk error must
	// not stop the archive from seeding it. Run the long-lived loop so the
	// record is retried, then report the original failure when it stops.
	if !options.NoSeed && options.AfterOnline != nil && run.indexSeeded {
		if onlineErr := options.AfterOnline(run.ctx, run.client, result); onlineErr != nil {
			return result, errors.Join(err, onlineErr)
		}
	}
	return result, err
}

// AppendEntries is an alias for Append.
func AppendEntries(args ...any) (AppendResult, error) {
	return Append(args...)
}

func (r *appendRun) readAndVerifyEntries() error {
	state := r.verified.Log.State()
	datasets := make(map[string]index.Dataset, len(state.Datasets))
	for _, dataset := range append(state.Datasets, index.FrozenDatasets(r.verified.Log)...) {
		datasets[dataset.DatasetID] = dataset
	}
	existing := make(map[string]index.Entry, len(r.verified.Log.Entries))
	for _, entry := range r.verified.Log.Entries {
		hash := entry.Hash()
		if hash != "" {
			existing[hash] = entry
		}
	}
	operator := r.verified.KeySet.OperatorKey
	if len(operator) != keys.PublicKeySize {
		return errors.New("publish: the verified key set has no operator key")
	}

	previousHash := r.verified.Log.Head
	for i, path := range r.options.EntryPaths {
		entry, err := readSignedEntryFile(path)
		if err != nil {
			return fmt.Errorf("publish: append entry %d: %w", i+1, err)
		}
		if entry.Previous != previousHash {
			if i == 0 {
				return fmt.Errorf("%w: the current head is %s", ErrAppendStaleHead, r.verified.Log.Head)
			}
			return fmt.Errorf("publish: append entry %d has previous %s, want %s", i+1, entry.Previous, previousHash)
		}
		appended, err := verifyAppendedEntry(entry, i+1, operator, r.verified.KeySet.TrusteeKeys, datasets, existing)
		if err != nil {
			return err
		}
		appended.Position = len(r.verified.Log.Entries) + i + 1
		r.newEntries = append(r.newEntries, entry)
		r.appended = append(r.appended, appended)
		// A later entry in this batch may void an earlier one. It is
		// already part of the log the batch will write.
		existing[entry.Hash()] = entry
		if entry.Kind == index.KindDelete {
			r.deleted = append(r.deleted, DeletedDataset{
				DatasetID: entry.DatasetID,
				Name:      appended.DatasetName,
				Directory: filepath.Join(r.work.DatasetsDir(), entry.DatasetID),
			})
		}
		previousHash = entry.Hash()
	}
	r.newSegs = chunkEntries(r.newEntries)
	return nil
}

func readSignedEntryFile(path string) (index.Entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return index.Entry{}, err
	}
	entry, err := index.ParseEntry(data)
	if err != nil {
		return index.Entry{}, err
	}
	encoded := entry.Encode()
	if len(encoded) == 0 || !bytes.Equal(encoded, data) {
		return index.Entry{}, errors.New("file is not one complete signed entry")
	}
	if len(entry.Signatures) == 0 {
		return index.Entry{}, errors.New("entry has no signature")
	}
	return entry, nil
}

func verifyAppendedEntry(entry index.Entry, position int, operator ed25519.PublicKey, trustees []ed25519.PublicKey, datasets map[string]index.Dataset, existing map[string]index.Entry) (AppendedEntry, error) {
	result := AppendedEntry{
		Entry:      entry,
		Position:   position,
		Kind:       entry.Kind,
		DatasetID:  entry.DatasetID,
		Target:     entry.Target,
		TargetKind: index.KindUnknown,
	}
	switch entry.Kind {
	case index.KindRetire, index.KindDelete, index.KindVoid:
	default:
		return result, fmt.Errorf("publish: append entry %d has kind %q; only retire, delete and void may be appended", position, entry.RawKind)
	}
	if err := entry.Validate(); err != nil {
		return result, fmt.Errorf("publish: append entry %d is invalid: %w", position, err)
	}
	signers := entry.Signers()
	authorized := len(signers) == 1 && bytes.Equal(signers[0], operator)
	if entry.Kind == index.KindDelete {
		authorized = index.DeleteSignersAuthorized(signers, operator, trustees)
	}
	if !authorized {
		if entry.Kind == index.KindDelete {
			return result, fmt.Errorf("publish: append entry %d is not signed by the current operator key %s or by that operator and at least %d trustees", position, keys.EncodePublicKey(operator), len(trustees)/2+1)
		}
		return result, fmt.Errorf("publish: append entry %d is not signed by the current operator key %s", position, keys.EncodePublicKey(operator))
	}

	switch entry.Kind {
	case index.KindRetire, index.KindDelete:
		row, ok := datasets[entry.DatasetID]
		if !ok {
			return result, fmt.Errorf("publish: append entry %d names unknown dataset %s", position, entry.DatasetID)
		}
		result.DatasetName = row.Name
	case index.KindVoid:
		target := entry.Target
		if target == "" {
			target = entry.TargetHash
		}
		result.Target = target
		targetEntry, ok := existing[target]
		if !ok {
			return result, fmt.Errorf("publish: append entry %d names unknown entry %s", position, target)
		}
		result.TargetKind = targetEntry.Kind
		switch targetEntry.Kind {
		case index.KindAdd, index.KindRetire, index.KindDelete:
			result.DatasetID = targetEntry.DatasetID
			if row, ok := datasets[targetEntry.DatasetID]; ok {
				result.DatasetName = row.Name
			}
		}
	}
	return result, nil
}

func (r *appendRun) stage() error {
	managed, err := r.work.ManagedTempDir()
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(managed, indexStagingPrefix+"*")
	if err != nil {
		return fmt.Errorf("publish: create index staging directory: %w", err)
	}
	r.stagingIndex = stage
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := copyTree(r.work.IndexDir(), stage); err != nil {
		return fmt.Errorf("publish: stage existing index: %w", err)
	}
	statements := append([]keys.Statement(nil), r.verified.KeyStatements...)
	statements = append(statements, heldStatements(r.work, r.verified.Root, statements, r.now, r.stderr)...)
	allSegments := make([][]index.Entry, 0, len(r.oldSegments)+len(r.newSegs))
	allSegments = append(allSegments, r.oldSegments...)
	allSegments = append(allSegments, r.newSegs...)

	written, err := index.WriteDirectoryResult(stage, r.rootBytes, statements, r.verified.Policy, allSegments)
	if err != nil {
		return fmt.Errorf("publish: write new index directory: %w", err)
	}
	if len(written.VersionFiles) == 0 {
		return errors.New("publish: append wrote no new index version")
	}
	staged, err := index.VerifyDirectory(r.address, stage, r.now)
	if err != nil {
		return fmt.Errorf("publish: new index directory does not verify: %w", err)
	}
	if err := index.CheckAppendOnly(r.verified.Log, staged.Log); err != nil {
		return fmt.Errorf("publish: new index is not an append-only extension: %w", err)
	}
	if err := currentFeedKey(staged.KeySet); err != nil {
		return err
	}
	if !r.options.NoSeed && !bytes.Equal(r.feedKey.PublicKey(), staged.KeySet.FeedKey) {
		return errors.New("publish: --feed-key is not the current feed key")
	}
	r.staged = staged
	r.finalState = staged.Log.State()
	for i := range r.newEntries {
		if reason := r.noEffect(len(r.verified.Log.Entries) + i + 1); reason != "" {
			return fmt.Errorf("publish: append entry %d would have no effect: %s", i+1, reason)
		}
	}
	r.seedStops, r.seedResumes = seedReconciliation(staged.Log, r.work)

	// A side statement can arrive after one with a higher sequence, so the
	// recorded order of the earlier versions goes before the implied one.
	order := written.Files
	prior := publishRun{ctx: r.ctx, work: r.work, root: r.verified.Root, address: r.address, stderr: r.stderr}
	if recorded, err := prior.priorIndexOrder(); err != nil {
		fmt.Fprintf(r.stderr, "trumpet publish: warning: %v; the index torrent uses the order its files imply\n", err)
	} else if len(recorded) > 0 {
		order = append(recorded, written.VersionFiles...)
	}
	indexName := "trumpet-index-" + r.verified.Root.StatementID()
	indexTorrent, err := swarm.BuildOrderedTorrent(r.ctx, stage, indexName, index.IndexPieceSize, order)
	if err != nil {
		return fmt.Errorf("publish: create index torrent: %w", err)
	}
	if err := swarm.VerifyMetadata(indexTorrent.Metadata, indexTorrent.InfoHash); err != nil {
		return fmt.Errorf("publish: index torrent metadata: %w", err)
	}
	r.indexInfoHash = indexTorrent.InfoHash
	r.indexInfoText = dataset.FormatDatasetID(indexTorrent.InfoHash)
	r.indexTorrent = indexTorrent
	r.indexOrder = order
	r.indexTorrentTemp, err = writeTempInWork(r.work, indexTorrent.Metadata, 0o644)
	if err != nil {
		return fmt.Errorf("publish: stage index torrent: %w", err)
	}

	addressText, err := r.address.Text()
	if err != nil {
		return fmt.Errorf("publish: encode feed address: %w", err)
	}
	feedKeyText := keys.EncodePublicKey(staged.KeySet.FeedKey)
	r.nextRecord, err = nextRecordSequence(r.work, feedKeyText, r.verified.Root.RootHash(), r.indexInfoText)
	if err != nil {
		return err
	}
	lastSequence, lastIndex, err := lastRecordForFeed(r.work, feedKeyText, r.verified.Root.RootHash())
	if err != nil {
		return fmt.Errorf("publish: read publish state: %w", err)
	}
	nextRecordIndex, err := nextRecordIndex(r.work, feedKeyText, r.verified.Root.RootHash())
	if err != nil {
		return fmt.Errorf("publish: read publish state: %w", err)
	}
	r.state = publishState{
		Address:            addressText,
		FeedKey:            feedKeyText,
		IndexInfoHash:      r.indexInfoText,
		NextRecordSequence: r.nextRecord,
		LastRecordSequence: lastSequence,
		LastRecordIndex:    lastIndex,
		NextRecordIndex:    nextRecordIndex,
	}
	ok = true
	return nil
}

// noEffect says why a freeze takes the effect from the new entry at a 1-based
// position, or "".
func (r *appendRun) noEffect(position int) string {
	log := r.staged.Log
	status := log.EntryInfo[position-1]
	switch {
	case !status.OK():
		return status.Reason
	case log.RestsOnUnplacedFreeze(position):
		return "a freeze of its key has a cutoff that is not in this log"
	case status.Entry.Kind == index.KindVoid:
		for _, target := range log.EntryInfo {
			if target.Hash == status.Entry.Target && target.Frozen && target.Entry.Kind != index.KindAdd {
				return "a freeze already ignores the entry it voids"
			}
		}
	case status.Entry.Kind == index.KindRetire:
		if _, known := r.finalState.Dataset(status.Entry.DatasetID); !known {
			return "a freeze already ignores the add of its dataset"
		}
	}
	// A delete of a dataset that only a frozen key added, or a void of that add, still
	// counts for the clients that have a copy.
	return ""
}

func (r *appendRun) commit() error {
	oldIndexExists := false
	if info, err := os.Lstat(r.work.IndexDir()); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("publish: %s exists and is not a real directory", r.work.IndexDir())
		}
		oldIndexExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("publish: inspect old index: %w", err)
	}

	backup, err := reserveTempPath(r.work, indexBackupPrefix)
	if err != nil {
		return fmt.Errorf("publish: reserve index backup name: %w", err)
	}
	if oldIndexExists {
		if err := os.Rename(r.work.IndexDir(), backup); err != nil {
			return fmt.Errorf("publish: set old index aside: %w", err)
		}
	}
	indexCommitted := false
	defer func() {
		if !indexCommitted {
			_ = os.RemoveAll(r.work.IndexDir())
			if oldIndexExists {
				_ = os.Rename(backup, r.work.IndexDir())
			}
		}
	}()
	if err := os.Rename(r.stagingIndex, r.work.IndexDir()); err != nil {
		return fmt.Errorf("publish: install new index: %w", err)
	}

	oldTorrentBackup := ""
	if _, err := os.Lstat(r.work.IndexTorrentPath()); err == nil {
		oldTorrentBackup, err = reserveTempPath(r.work, indexTorrentBackupPrefix)
		if err != nil {
			return fmt.Errorf("publish: reserve index torrent backup name: %w", err)
		}
		if err := os.Rename(r.work.IndexTorrentPath(), oldTorrentBackup); err != nil {
			return fmt.Errorf("publish: set old index torrent aside: %w", err)
		}
		defer func() {
			if !indexCommitted {
				_ = os.RemoveAll(r.work.IndexTorrentPath())
				_ = os.Rename(oldTorrentBackup, r.work.IndexTorrentPath())
			}
		}()
	}
	if err := os.Rename(r.indexTorrentTemp, r.work.IndexTorrentPath()); err != nil {
		return fmt.Errorf("publish: install index torrent: %w", err)
	}
	addressExisted := fileExists(r.work.FeedAddressPath())
	removeNewAddress := func() {
		if !addressExisted {
			_ = os.Remove(r.work.FeedAddressPath())
		}
	}
	// An append never changes the feed key, so a missing root item, or a
	// valid one that cannot be flushed, must not block a takedown.
	err = writeHintRootItem(r.work, r.stderr, r.verified.Root, r.address, r.feedKey)
	if errors.Is(err, errRootItemNotFlushed) {
		fmt.Fprintf(r.stderr, "trumpet publish: warning: %v; %s is valid but may not survive a power loss\n", err, rootItemFileName)
	} else if err := warnRootItemHintUnavailable(r.stderr, err); err != nil {
		return err
	}
	if err := committedWriteError(r.stderr, repairFeedAddress(r.work, r.state.Address)); err != nil {
		removeNewAddress()
		return fmt.Errorf("publish: write feed address: %w", err)
	}
	if err := committedWriteError(r.stderr, writePublishState(r.work, r.state)); err != nil {
		removeNewAddress()
		return fmt.Errorf("publish: write publish state: %w", err)
	}
	indexCommitted = true
	_ = writeIndexOrder(r.work, r.indexOrder)
	if oldIndexExists {
		_ = os.RemoveAll(backup)
	}
	if oldTorrentBackup != "" {
		_ = os.RemoveAll(oldTorrentBackup)
	}
	_ = retireManagedTempDir(r.work.Root)
	return nil
}

// seedReconciliation lists the seeding actions the final log state calls
// for, not only the changes made by this batch. An offline append may have
// left a takedown or restoration pending, so an online run reconciles the
// whole state: every deleted or voided dataset is stopped, and every listed
// or retired dataset the archive holds is seeded again. One that only a frozen key
// added is treated as clients treat it: retired, or taken down.
func seedReconciliation(log index.Log, work *WorkDir) (stops, resumes []DeletedDataset) {
	for _, dataset := range append(log.State().Datasets, index.FrozenDatasets(log)...) {
		row := DeletedDataset{
			DatasetID: dataset.DatasetID,
			Name:      dataset.Name,
			Directory: filepath.Join(work.DatasetsDir(), dataset.DatasetID),
		}
		switch dataset.Status {
		case index.StatusDeleted, index.StatusVoided:
			stops = append(stops, row)
		case index.StatusListed, index.StatusRetired:
			resumes = append(resumes, row)
		}
	}
	sort.Slice(stops, func(i, j int) bool { return stops[i].DatasetID < stops[j].DatasetID })
	sort.Slice(resumes, func(i, j int) bool { return resumes[i].DatasetID < resumes[j].DatasetID })
	return stops, resumes
}

type onlineResult struct {
	sequence int64
	put      bool
	pending  bool
}

// online applies the final-state seeding transitions and, when a feed key
// and client are available, puts the new DHT record. The offline append is
// already durable when this runs. Seeding errors do not stop the record
// attempt: a takedown must still reach followers.
func (r *appendRun) online(infoHash [20]byte) (onlineResult, error) {
	result := onlineResult{}
	if r.options.NoSeed {
		return result, nil
	}
	client := r.client
	if client == nil {
		result.pending = true
		return result, nil
	}
	var firstErr error
	var datasetErr error
	remember := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	rememberDataset := func(err error) {
		if err != nil && datasetErr == nil {
			datasetErr = err
		}
		remember(err)
	}
	for i := range r.seedStops {
		if err := r.ctx.Err(); err != nil {
			// The rest of the reconciliation did not run. An earlier
			// error stays first: a cancellation must not hide it.
			r.seedErrors = true
			remember(err)
			return result, firstErr
		}
		stop := &r.seedStops[i]
		id, err := dataset.ParseDatasetID(stop.DatasetID)
		if err != nil {
			rememberDataset(fmt.Errorf("publish: delete dataset ID %q: %w", stop.DatasetID, err))
			continue
		}
		err = client.StopSeeding([20]byte(id))
		switch {
		case err == nil:
			stop.SeedingStopped = true
		case errors.Is(err, swarm.ErrTorrentNotFound), errors.Is(err, swarm.ErrOffline):
			// The archive was not seeding it from this client.
		default:
			rememberDataset(fmt.Errorf("publish: stop seeding dataset %s: %w", stop.DatasetID, err))
		}
	}

	// The index and the record come first. A takedown must not wait for a
	// full pass over every dataset before followers can see it.
	indexSeeded := false
	if r.options.SeedIndex == nil {
		result.pending = true
	} else if err := r.options.SeedIndex(r.ctx, client, r.indexTorrent.Metadata, infoHash); err != nil {
		// The caller cannot go on without a seeded index. Report that now
		// instead of after a pass over every dataset, which can take hours.
		r.seedErrors = true
		remember(fmt.Errorf("publish: seed new index: %w", err))
		return result, firstErr
	} else {
		indexSeeded = true
		r.indexSeeded = true
	}
	// The root item and key-statement items go before the record, as in
	// Online.Start: a record alone does not let a new client bootstrap.
	items := r.onlineItems()
	itemsFailed := items.putRootAndStatements(r.ctx)
	if indexSeeded {
		if r.options.FeedKeyPath == "" {
			result.pending = true
		} else if err := r.publishRecord(infoHash); err != nil {
			remember(err)
		}
	}

	if err := r.resumeDatasets(client, infoHash, indexSeeded, items, itemsFailed); err != nil {
		rememberDataset(err)
	}
	r.seedErrors = datasetErr != nil
	result.sequence = r.recordSequence
	result.put = r.recordPut
	return result, firstErr
}

// onlineItems builds the item-only view of the online half used during
// the dataset pass. It puts root and key-statement items but never writes
// publish-state, so it cannot race the record state.
func (r *appendRun) onlineItems() *Online {
	return &Online{
		work:     r.work,
		client:   r.client,
		feedKey:  r.feedKey,
		address:  r.address,
		root:     r.verified.Root,
		verified: r.staged,
		clock:    r.clock,
		stderr:   r.stderr,
		saveItem: func(work *WorkDir, name string, item feed.Item) error {
			return saveWorkItem(work, name, item, r.stderr)
		},
	}
}

// resumeDatasets seeds every listed or retired dataset the archive holds.
// It runs after the record so a slow pass cannot delay a takedown; the
// long-lived online loop retries failures.
func (r *appendRun) resumeDatasets(client swarm.Client, infoHash [20]byte, indexSeeded bool, items *Online, itemsFailed bool) error {
	var firstErr error
	remember := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	putRecord := func() bool {
		if !indexSeeded || r.options.FeedKeyPath == "" {
			return false
		}
		if err := r.publishRecord(infoHash); err != nil {
			fmt.Fprintf(r.stderr, "trumpet publish: re-put DHT record: %v; will retry\n", err)
			return true
		}
		return false
	}

	// A dataset pass can take hours. Keep the root item, key-statement
	// items and record fresh while it runs, not only between datasets.
	stopTicker := startPutTicker(r.ctx, r.clock, r.options.RepublishInterval, itemsFailed || !r.recordPut, func() bool {
		itemsFailed := items.putRootAndStatements(r.ctx)
		return putRecord() || itemsFailed
	})
	defer stopTicker()

	for i := range r.seedResumes {
		if err := r.ctx.Err(); err != nil {
			// remember keeps an earlier dataset error ahead of this one.
			remember(err)
			return firstErr
		}
		resume := &r.seedResumes[i]
		wantID, err := dataset.ParseDatasetID(resume.DatasetID)
		if err != nil {
			remember(fmt.Errorf("publish: resume seeding dataset %s: %w", resume.DatasetID, err))
			continue
		}
		stopWanted := func() {
			if err := client.StopSeeding([20]byte(wantID)); err != nil && !errors.Is(err, swarm.ErrTorrentNotFound) && !errors.Is(err, swarm.ErrOffline) {
				remember(fmt.Errorf("publish: stop seeding dataset %s: %w", resume.DatasetID, err))
			}
		}
		if err := ensureRealDir(resume.Directory, false); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(r.stderr, "trumpet publish: dataset %s is listed but its files are not in the work directory\n", resume.DatasetID)
			} else {
				remember(fmt.Errorf("publish: inspect dataset %s: %w", resume.DatasetID, err))
			}
			// A missing or unusable directory must not leave the old
			// torrent advertised for this dataset.
			stopWanted()
			continue
		}
		// Take the fingerprint before the seed verifies the files, so a
		// later edit always looks changed to the online half.
		fingerprint, err := datasetFingerprint(resume.Directory)
		if err != nil {
			remember(fmt.Errorf("publish: inspect dataset %s: %w", resume.DatasetID, err))
			stopWanted()
			continue
		}
		if err := seedDataset(r.ctx, client, r.work, r.stderr, resume.DatasetID, resume.Name, resume.Directory, [20]byte(wantID)); err != nil {
			remember(err)
			stopWanted()
			continue
		}
		resume.SeedingResumed = true
		resume.Fingerprint = fingerprint
	}
	// The end of a dataset can be the longest step; refresh once more
	// before the long-lived loop takes over. Stop the ticker first so it
	// cannot overlap this final refresh on the same item state.
	stopTicker()
	items.putRootAndStatements(r.ctx)
	putRecord()
	return firstErr
}

// publishRecord plans, reserves and puts the DHT record. It updates the
// run's record sequence and put flag as soon as the put succeeds, so the
// result is accurate even when a later save fails.
func (r *appendRun) publishRecord(infoHash [20]byte) error {
	dht := timedDHT{DHT: r.client, clock: r.clock}
	plan, err := planRecord(r.ctx, dht, r.work, r.state, r.verified.Root, r.feedKey, infoHash)
	if err != nil {
		return fmt.Errorf("publish: prepare DHT record: %w", err)
	}
	r.nextRecord = plan.sequence
	if r.state.NextRecordSequence > r.nextRecord {
		r.nextRecord = r.state.NextRecordSequence
	}
	if !plan.reuse && plan.sequence >= r.state.NextRecordSequence {
		reserved, err := reserveRecordForPut(r.work, r.stderr, r.state, plan.sequence, dataset.FormatDatasetID(infoHash))
		r.state = reserved
		if err != nil {
			return fmt.Errorf("publish: reserve DHT record sequence: %w", err)
		}
	}
	if err := feed.PutRecord(r.ctx, dht, plan.record.Item); err != nil {
		return fmt.Errorf("publish: put DHT record: %w", err)
	}
	r.recordSequence = plan.sequence
	r.recordPut = true
	r.nextRecord = followingRecordSequence(plan.sequence)
	if r.state.NextRecordSequence > r.nextRecord {
		r.nextRecord = r.state.NextRecordSequence
	}
	if !plan.reuse || plan.save {
		if err := saveWorkItem(r.work, recordItemFileName, plan.record.Item, r.stderr); err != nil {
			return fmt.Errorf("publish: save DHT record: %w", err)
		}
	}
	// The last successful sequence and its index are written only after
	// the put. A failed put leaves them untouched, so the retry uses the
	// same sequence and never lowers it.
	r.state.IndexInfoHash = dataset.FormatDatasetID(infoHash)
	r.state.LastRecordSequence = plan.sequence
	r.state.LastRecordIndex = dataset.FormatDatasetID(infoHash)
	reservedIndex := r.state.NextRecordIndex
	reservedSequence := r.state.NextRecordSequence
	r.state.NextRecordSequence = r.nextRecord
	if reservedIndex == dataset.FormatDatasetID(infoHash) && reservedSequence <= plan.sequence {
		r.state.NextRecordIndex = ""
	}
	if err := writePublishState(r.work, r.state); err != nil {
		if warn := committedWriteError(r.stderr, err); warn != nil {
			return fmt.Errorf("publish: write publish state: %w", warn)
		}
	}
	return nil
}

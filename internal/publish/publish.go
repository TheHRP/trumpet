package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// createDatasetTorrentWithTempDir is the dataset writer publish uses. It is
// indirected so tests can verify that every dataset torrent is staged in
// the managed temporary directory.
var createDatasetTorrentWithTempDir = dataset.CreateDatasetTorrentWithTempDir

// Options are the inputs of one offline publish run. File paths are read
// exactly as the command-line flags name them.
type Options struct {
	SourceDir         string
	Collection        string
	Weight            int64
	WorkDir           string
	FeedKeyPath       string
	RootPath          string
	PolicyPath        string
	KeyStatementPaths []string
	Copy              bool
	NoSeed            bool

	// SizeCap and FileCap are test seams. Zero selects the design's
	// production caps.
	SizeCap int64
	FileCap int

	// Client makes dataset and index torrents. Nil uses a network-free
	// offline client.
	Client swarm.Client
	// Now supplies first-seen times and is the only clock reading.
	Now time.Time

	Stdout io.Writer
	Stderr io.Writer

	// AfterStep is called after each numbered step in the ticket (1..6).
	// It lets tests interrupt a run without a subprocess.
	AfterStep func(step int) error
	// CommitHook, when non-nil, is called at the named points of the final
	// index replacement: "datasets-renamed", "index-swapped",
	// "torrent-replaced", "state-written".
	CommitHook func(point string) error
}

// DatasetResult describes one dataset added by a run.
type DatasetResult struct {
	ID         string
	Name       string
	Collection string
	Size       int64
}

// Result is the outcome of one offline publish run.
type Result struct {
	FirstRun       bool
	NothingNew     bool
	Address        keys.FeedAddress
	IndexDir       string
	IndexTorrent   string
	IndexInfoHash  [20]byte
	IndexInfoText  string
	NextRecordSeq  int64
	Datasets       []DatasetResult
	Skipped        []dataset.Entry
	SplitFiles     []string
	Warnings       []dataset.Warning
	NewStatements  int
	SegmentsAdded  int
	CatalogAdded   int
	KeyStatements  []keys.Statement
	Policy         []byte
	FeedKey        keys.Key
	WorkDirPath    string
	HeadEntryHash  string
	SegmentNumbers []int
}

type plannedDataset struct {
	description dataset.DatasetDescription
	id          string
	torrent     swarm.Torrent
	add         index.Entry
	weight      int64
}

type publishRun struct {
	ctx     context.Context
	options Options
	work    *WorkDir
	client  swarm.Client
	now     time.Time
	stderr  io.Writer

	first     bool
	root      keys.RootStatement
	rootBytes []byte
	policy    []byte
	address   keys.FeedAddress
	feedKey   keys.Key

	// adopted is set only by Fork, for the first version of a fork.
	adopted      []index.AdoptedFeed
	existing     *index.DirectoryVerification
	existingSegs [][]index.Entry
	oldHead      string
	oldSegments  int
	supplied     []keys.Statement
	statements   []keys.Statement
	newStmts     []keys.Statement
	nextSeq      map[string]int
	nextRecord   int64

	dataPlans    []plannedDataset
	catalogPlans []plannedDataset
	dataEntries  []index.Entry
	catalogAdds  []index.Entry
	newDataSegs  [][]index.Entry
	newCatSegs   [][]index.Entry
	skipped      []dataset.Entry
	warnings     []dataset.Warning
	splitFiles   []string

	indexTorrent     swarm.Torrent
	indexOrder       []string
	indexTorrentTemp string
	indexInfoText    string
	stagingDatasets  string
	stagingIndex     string
}

// Run performs the offline half of `trumpet publish`. It never opens a
// network connection.
func Run(ctx context.Context, options Options) (Result, error) {
	run := &publishRun{
		ctx:     ctx,
		options: options,
		now:     options.Now,
		stderr:  options.Stderr,
	}
	defer func() {
		if run.work != nil {
			_ = run.work.Unlock()
		}
	}()
	if run.now.IsZero() {
		run.now = time.Now().UTC()
	}
	if run.stderr == nil {
		run.stderr = io.Discard
	}
	if options.Weight < index.MinWeight || options.Weight > index.MaxWeight {
		return Result{}, fmt.Errorf("publish: weight %d is outside %d..%d", options.Weight, index.MinWeight, index.MaxWeight)
	}
	run.options = options
	if options.Client != nil {
		run.client = options.Client
	} else {
		run.client = swarm.NewOfflineClient()
	}

	if err := run.prepare(); err != nil {
		return Result{}, err
	}
	if err := run.loadIdentity(); err != nil {
		return Result{}, err
	}
	if err := run.verifyExisting(); err != nil {
		return Result{}, err
	}
	if err := run.after(1); err != nil {
		return Result{}, err
	}
	if err := run.collectPublished(); err != nil {
		return Result{}, err
	}
	if err := run.after(2); err != nil {
		return Result{}, err
	}
	defer func() {
		if run.stagingDatasets != "" {
			_ = os.RemoveAll(run.stagingDatasets)
		}
		if run.work != nil {
			removeManagedTempDirIfEmpty(run.work.Root)
		}
	}()
	if err := run.packNew(); err != nil {
		return Result{}, err
	}
	if err := run.after(3); err != nil {
		return Result{}, err
	}
	if err := run.appendDataEntries(); err != nil {
		return Result{}, err
	}
	if err := run.after(4); err != nil {
		return Result{}, err
	}
	if err := run.appendCatalogEntries(); err != nil {
		return Result{}, err
	}
	if err := run.after(5); err != nil {
		return Result{}, err
	}
	result, err := run.finish()
	if err != nil {
		return Result{}, err
	}
	if err := run.after(6); err != nil {
		return Result{}, err
	}
	return result, nil
}

func (r *publishRun) after(step int) error {
	if r.options.AfterStep == nil {
		return nil
	}
	if err := r.options.AfterStep(step); err != nil {
		return fmt.Errorf("publish: interrupted after step %d: %w", step, err)
	}
	return nil
}

func (r *publishRun) prepare() error {
	if r.options.SourceDir == "" {
		return errors.New("publish: a collection directory is required")
	}
	if r.options.WorkDir == "" {
		return errors.New("publish: --work-dir is required")
	}
	if r.options.Collection == "" {
		return errors.New("publish: --collection is required")
	}
	if err := catalog.ValidateCollection(r.options.Collection); err != nil {
		return fmt.Errorf("publish: invalid collection: %w", err)
	}
	if r.options.FeedKeyPath == "" {
		return errors.New("publish: --feed-key is required")
	}

	source, err := filepath.Abs(r.options.SourceDir)
	if err != nil {
		return fmt.Errorf("publish: resolve collection root: %w", err)
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return fmt.Errorf("publish: collection root: %w", err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("publish: collection root: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("publish: collection root %s is not a directory", r.options.SourceDir)
	}
	r.options.SourceDir = source

	workPath, err := filepath.Abs(r.options.WorkDir)
	if err != nil {
		return fmt.Errorf("publish: resolve work directory: %w", err)
	}
	workInfo, err := os.Lstat(workPath)
	switch {
	case err == nil && !workInfo.IsDir():
		return fmt.Errorf("publish: work directory %s is not a directory", r.options.WorkDir)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("publish: inspect work directory: %w", err)
	}
	workPath = resolvePathAllowMissing(workPath)
	if pathInside(source, workPath) {
		return fmt.Errorf("publish: work directory %s is inside collection root %s", workPath, source)
	}
	if pathInside(workPath, source) {
		return fmt.Errorf("publish: collection root %s is inside work directory %s", source, workPath)
	}

	first, err := workDirIsFirstMode(workPath, false)
	if err != nil {
		return err
	}
	r.first = first
	if first {
		if r.options.RootPath == "" {
			return errors.New("publish: --root is required on the first publish")
		}
		if r.options.PolicyPath == "" {
			return errors.New("publish: --policy is required on the first publish")
		}
		if len(r.options.KeyStatementPaths) == 0 {
			return errors.New("publish: --key-statement is required on the first publish")
		}
	}
	return nil
}

func resolvePathAllowMissing(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolvePathAllowMissing(parent), filepath.Base(path))
}

func workDirIsFirst(path string) (bool, error) {
	return workDirIsFirstMode(path, true)
}

// workDirIsFirstMode reports whether path is a first publish. With recover
// false it is a read-only pre-lock check: an interrupted commit is reported
// as an existing work directory so the caller reaches the locked recovery
// path instead of racing another writer here.
func workDirIsFirstMode(path string, recover bool) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("publish: work directory %s is not a directory", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		return true, nil
	}
	truncated, err := truncatedWorkMarker(path, entries)
	if err != nil {
		return false, err
	}
	if truncated {
		if recover {
			if err := recoverInterruptedCommit(path); err != nil {
				return false, fmt.Errorf("publish: recover interrupted commit: %w", err)
			}
		}
		return true, nil
	}
	if err := checkMarker(path); err != nil {
		return false, err
	}
	if recover {
		if err := recoverInterruptedCommit(path); err != nil {
			return false, fmt.Errorf("publish: recover interrupted commit: %w", err)
		}
	} else if hasManagedTempDirs(path) {
		// An interrupted commit may have left the index in a managed
		// temporary directory. Treat this as an existing work directory;
		// the locked caller recovers it.
		return false, nil
	}
	indexPath := filepath.Join(path, IndexDirectory)
	indexEntries := 0
	if indexInfo, err := os.Lstat(indexPath); err == nil {
		if !indexInfo.IsDir() || indexInfo.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("publish: %s is not a real directory", indexPath)
		}
		entries, err := os.ReadDir(indexPath)
		if err != nil {
			return false, err
		}
		indexEntries = len(entries)
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if indexEntries == 0 {
		// A publish-state, feed-address or signed record names a feed
		// whose index must exist. Refuse to replace that history with a
		// fresh first run.
		if fileExists(filepath.Join(path, PublishStateFile)) ||
			fileExists(filepath.Join(path, FeedAddressFile)) ||
			fileExists(filepath.Join(path, "dht-record.item")) {
			return false, fmt.Errorf("publish: work directory has publish state or a feed address but no index directory")
		}
		return true, nil
	}
	rootPath := filepath.Join(indexPath, index.IndexRootFile)
	rootInfo, err := os.Lstat(rootPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("publish: index directory is not empty but has no %s", index.IndexRootFile)
	}
	if err != nil {
		return false, err
	}
	if !rootInfo.Mode().IsRegular() {
		return false, fmt.Errorf("publish: %s is not a regular file", rootPath)
	}
	return false, nil
}

func (r *publishRun) loadIdentity() error {
	feedKey, err := keys.Load(r.options.FeedKeyPath)
	if err != nil {
		return fmt.Errorf("publish: read feed key: %w", err)
	}
	r.feedKey = feedKey

	work, err := OpenWorkDir(r.options.WorkDir, true)
	if err != nil {
		return err
	}
	r.work = work
	if err := work.Lock(); err != nil {
		return err
	}
	first, err := workDirIsFirst(work.Root)
	if err != nil {
		return err
	}
	r.first = first
	if first {
		if r.options.RootPath == "" {
			return errors.New("publish: --root is required on the first publish")
		}
		if r.options.PolicyPath == "" {
			return errors.New("publish: --policy is required on the first publish")
		}
		if len(r.options.KeyStatementPaths) == 0 {
			return errors.New("publish: --key-statement is required on the first publish")
		}
	}

	var supplied []keys.Statement
	seenStatements := make(map[string]int)
	for _, path := range r.options.KeyStatementPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("publish: read key statement %q: %w", path, err)
		}
		statement, err := keys.ParseStatement(data)
		if err != nil {
			return fmt.Errorf("publish: parse key statement %q: %w", path, err)
		}
		id := statement.StatementID()
		if id == "" {
			return fmt.Errorf("publish: key statement %q is invalid", path)
		}
		name := index.KeyStatementFileName(statement.Sequence, id)
		if i, seen := seenStatements[name]; seen {
			// Another copy of one statement can have other signature lines.
			for _, line := range statement.Signatures {
				if !slices.ContainsFunc(supplied[i].Signatures, func(have keys.Signature) bool {
					return bytes.Equal(have.Signer, line.Signer) && bytes.Equal(have.Bytes, line.Bytes)
				}) {
					supplied[i].Signatures = append(supplied[i].Signatures, line)
				}
			}
			continue
		}
		seenStatements[name] = len(supplied)
		supplied = append(supplied, statement)
	}

	if r.first {
		rootBytes, err := readFileIfRegular(r.options.RootPath)
		if err != nil {
			return fmt.Errorf("publish: read root statement: %w", err)
		}
		root, err := keys.ParseRootStatement(rootBytes)
		if err != nil {
			return fmt.Errorf("publish: parse root statement: %w", err)
		}
		policy, err := os.ReadFile(r.options.PolicyPath)
		if err != nil {
			return fmt.Errorf("publish: read content policy: %w", err)
		}
		if err := checkPolicy(root, policy); err != nil {
			return err
		}
		r.root = root
		r.rootBytes = append([]byte(nil), rootBytes...)
		r.policy = append([]byte(nil), policy...)
		r.supplied = supplied
		address, err := keys.NewFeedAddress(rootBytes, feedKey.PublicKey())
		if err != nil {
			return fmt.Errorf("publish: build feed address: %w", err)
		}
		if err := checkFirstRootItem(work, address); err != nil {
			return err
		}
		r.address = address
		return nil
	}

	// Later runs take the root and policy from the verified index. The
	// flags may repeat them, but must not change them.
	rootBytes, err := readFileIfRegular(filepath.Join(r.work.IndexDir(), index.IndexRootFile))
	if err != nil {
		return fmt.Errorf("publish: read existing root statement: %w", err)
	}
	if _, err := keys.ParseRootStatement(rootBytes); err != nil {
		return fmt.Errorf("publish: parse existing root statement: %w", err)
	}
	address, err := requireDurableFeedAddress(r.work, sha256.Sum256(rootBytes))
	if err != nil {
		return err
	}
	r.address = address
	r.supplied = supplied
	return nil
}

// checkFirstRootItem refuses a first publish over another address's
// root.item. That file may be the only signed copy left when the work
// directory lost its other files, and only the old hint key can sign it
// again. An interrupted first publish leaves an item that still verifies.
func checkFirstRootItem(work *WorkDir, address keys.FeedAddress) error {
	path := work.Path(rootItemFileName)
	if !fileExists(path) {
		return nil
	}
	item, err := feed.LoadItem(path)
	if err == nil {
		_, err = feed.VerifyRootItem(item, address)
	}
	if err != nil {
		return fmt.Errorf("publish: %s is not the root item of the feed address this first publish would create: %w; restore the old work directory, or move the file away if that feed is no longer needed", path, err)
	}
	return nil
}

func checkPolicy(root keys.RootStatement, policy []byte) error {
	hash := sha256.Sum256(policy)
	if !bytes.Equal(hash[:], root.PolicyHash) {
		return fmt.Errorf("publish: content policy does not hash to the root statement's policy field")
	}
	return nil
}

func (r *publishRun) verifyExisting() error {
	if r.first {
		if r.root.IsFork() {
			return errors.New("publish: the root statement is a fork's; start its work directory with `trumpet publish --fork <old index directory>` first")
		}
		r.oldHead = r.root.StatementID()
		r.nextSeq = map[string]int{r.options.Collection: 1, catalog.Collection: 1}
		return r.resolveKeys(nil)
	}

	indexInfo, err := os.Lstat(r.work.IndexDir())
	if err != nil {
		return fmt.Errorf("publish: inspect existing index: %w", err)
	}
	if !indexInfo.IsDir() || indexInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("publish: %s is not a real directory", r.work.IndexDir())
	}
	verified, err := index.VerifyDirectory(r.address, r.work.IndexDir(), r.now)
	if err != nil {
		return fmt.Errorf("publish: existing index directory does not verify: %w", err)
	}
	r.existing = &verified
	r.root = verified.Root
	r.rootBytes, err = readFileIfRegular(filepath.Join(r.work.IndexDir(), index.IndexRootFile))
	if err != nil {
		return fmt.Errorf("publish: read existing root statement: %w", err)
	}
	if !bytes.Equal(r.rootBytes, verified.Root.Bytes()) {
		return errors.New("publish: existing root statement does not match its parsed form")
	}
	r.policy = append([]byte(nil), verified.Policy...)

	if r.options.RootPath != "" {
		provided, err := readFileIfRegular(r.options.RootPath)
		if err != nil {
			return fmt.Errorf("publish: read root statement: %w", err)
		}
		if !bytes.Equal(provided, r.rootBytes) {
			return errors.New("publish: --root does not match the work directory's root statement")
		}
	}
	if r.options.PolicyPath != "" {
		provided, err := os.ReadFile(r.options.PolicyPath)
		if err != nil {
			return fmt.Errorf("publish: read content policy: %w", err)
		}
		if !bytes.Equal(provided, r.policy) {
			return errors.New("publish: --policy does not match the work directory's content policy")
		}
	}

	r.oldHead = verified.Log.Head
	r.oldSegments = len(verified.Log.Segments)
	r.existingSegs = make([][]index.Entry, len(verified.Log.Segments))
	for i, segment := range verified.Log.Segments {
		r.existingSegs[i] = append([]index.Entry(nil), segment.Entries...)
	}
	r.nextSeq = map[string]int{
		r.options.Collection: nextSequence(verified.Log.Entries, r.options.Collection),
		catalog.Collection:   nextSequence(verified.Log.Entries, catalog.Collection),
	}
	return r.resolveKeys(verified.KeyStatements)
}

func (r *publishRun) resolveStatements() keys.KeySet {
	observed := make([]keys.ObservedStatement, 0, len(r.statements))
	for _, statement := range r.statements {
		observed = append(observed, keys.ObservedStatement{Statement: statement, FirstSeen: r.now})
	}
	return keys.ResolveKeySet(r.root, observed, r.now)
}

func (r *publishRun) resolveKeys(existing []keys.Statement) error {
	existingNames := make(map[string]bool, len(existing))
	for _, statement := range existing {
		name := index.KeyStatementFileName(statement.Sequence, statement.StatementID())
		existingNames[name] = true
	}
	r.statements = append([]keys.Statement(nil), existing...)
	wasForked := r.resolveStatements().Forked
	for _, statement := range r.suppliedStatements() {
		name := index.KeyStatementFileName(statement.Sequence, statement.StatementID())
		if existingNames[name] {
			continue
		}
		existingNames[name] = true
		r.statements = append(r.statements, statement)
		r.newStmts = append(r.newStmts, statement)
		if statement.Kind != keys.KindNewFeedKey {
			// Its bytes cannot change once an index carries it, so signatures
			// that come later would never reach that index.
			if reason := statementWaits(statement, r.root.OperatorKey, r.root.TrusteeKeys); reason != "" {
				return fmt.Errorf("publish: key statement %s cannot go into the index: %s", statement.StatementID(), reason)
			}
		}
	}
	signers := feed.SignersOf(r.root, r.resolveStatements())
	for _, statement := range r.newStmts {
		if _, err := feed.CheckStatement(statement, r.root.RootHash(), signers); err != nil {
			return fmt.Errorf("publish: key statement %s cannot go into the index: %w", statement.StatementID(), err)
		}
		if authorization, err := statement.Authorize(r.root.OperatorKey, r.root.TrusteeKeys); statement.Kind == keys.KindNewFeedKey && err != nil {
			return fmt.Errorf("publish: key statement %s cannot go into the index: %s", statement.StatementID(), authorization.Reason)
		}
	}
	held := heldStatements(r.work, r.root, r.statements, r.now, r.stderr)
	r.statements = append(r.statements, held...)
	r.newStmts = append(r.newStmts, held...)

	set := r.resolveStatements()
	if set.Err != nil {
		return fmt.Errorf("publish: resolve key history: %w", set.Err)
	}
	if set.Forked && !wasForked {
		return fmt.Errorf("publish: two of the key statements have the same place in key history, sequence %d; new clients would stop there", set.ForkSequence)
	}
	// The resolver stops at a gap or an earlier fork, and does not see a rival
	// behind one.
	all := make(map[string]keys.Statement, len(r.statements))
	for _, statement := range r.statements {
		all[statement.StatementID()] = statement
	}
	enough := rivals(all, set)
	for _, statement := range r.newStmts {
		ids := enough[place{statement.Previous, statement.Sequence}]
		if len(ids) > 1 && slices.Contains(ids, statement.StatementID()) {
			return fmt.Errorf("publish: key statements %s have the same place in key history, sequence %d; new clients would stop there", strings.Join(ids, " and "), statement.Sequence)
		}
	}
	if err := currentFeedKey(set); err != nil {
		return err
	}
	if !bytes.Equal(set.FeedKey, r.feedKey.PublicKey()) {
		return fmt.Errorf("publish: key statements name %s as the current feed key, not the --feed-key %s", keys.EncodePublicKey(set.FeedKey), r.feedKey.PublicKeyText())
	}
	for _, statement := range r.newStmts {
		if statement.Kind != keys.KindNewFeedKey {
			continue
		}
		switch {
		case statement.Sequence == 1:
			if statement.After != "" {
				return errors.New("publish: a sequence 1 new-feed-key statement must not have an after anchor")
			}
		case statement.After != r.oldHead:
			return fmt.Errorf("publish: new-feed-key statement sequence %d has after=%s, want the head being extended %s", statement.Sequence, statement.After, r.oldHead)
		}
	}
	return nil
}

// currentFeedKey returns an error when set has no feed key that clients accept an
// index from.
func currentFeedKey(set keys.KeySet) error {
	switch {
	case set.HasFeedKey():
		return nil
	case set.NamesFeedKey():
		return errors.New("publish: the trustees froze the current feed key, so clients refuse every index under it; the operator must first name a new feed key with a new-feed-key statement, given with --key-statement")
	}
	return errors.New("publish: key statements do not name a current feed key")
}

func (r *publishRun) suppliedStatements() []keys.Statement {
	return r.supplied
}

func nextSequence(entries []index.Entry, collection string) int {
	max := 0
	for _, entry := range entries {
		if entry.Kind != index.KindAdd {
			continue
		}
		entryCollection, sequence, err := catalog.SplitTorrentName(entry.Name)
		if err != nil || entryCollection != collection {
			continue
		}
		if sequence > max {
			max = sequence
		}
	}
	return max + 1
}
func (r *publishRun) collectPublished() error {
	if r.first {
		return nil
	}
	if err := ensureRealDir(r.work.DatasetsDir(), false); err != nil {
		return err
	}
	state := r.existing.Log.State()
	for _, row := range state.Listed() {
		if row.Collection != r.options.Collection {
			continue
		}
		if _, err := dataset.ParseDatasetID(row.DatasetID); err != nil {
			return fmt.Errorf("publish: log lists invalid dataset ID %q: %w", row.DatasetID, err)
		}
		datasetDir := filepath.Join(r.work.DatasetsDir(), row.DatasetID)
		if r.root.IsFork() && !fileExists(datasetDir) {
			return fmt.Errorf("publish: collection %s has dataset %s, whose files are not in %s, so publish cannot tell which files are already published; put the dataset's folder there, or publish under another collection name", row.Collection, row.DatasetID, datasetDir)
		}
		if err := ensureRealDir(datasetDir, false); err != nil {
			return fmt.Errorf("publish: dataset %s: %w", row.DatasetID, err)
		}
		manifestPath := filepath.Join(datasetDir, "manifest")
		data, err := readFileIfRegular(manifestPath)
		if err != nil {
			return fmt.Errorf("publish: read manifest for dataset %s: %w", row.DatasetID, err)
		}
		entries, err := dataset.ReadManifest(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("publish: parse manifest for dataset %s: %w", row.DatasetID, err)
		}
		r.skipped = append(r.skipped, entries...)

		// A split file's original path and whole-file hash are recorded in
		// wholes, not in the manifest (which names only the part). The
		// already-published rule needs both, so a later run can skip the
		// whole file without re-splitting it.
		wholesPath := filepath.Join(datasetDir, "wholes")
		wholes, err := readFileIfRegular(wholesPath)
		if err == nil {
			wholeEntries, err := dataset.ReadWholes(bytes.NewReader(wholes))
			if err != nil {
				return fmt.Errorf("publish: parse wholes for dataset %s: %w", row.DatasetID, err)
			}
			r.skipped = append(r.skipped, wholeEntries...)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("publish: read wholes for dataset %s: %w", row.DatasetID, err)
		}
	}
	return nil
}

func (r *publishRun) packNew() error {
	managed, err := r.work.ManagedTempDir()
	if err != nil {
		return err
	}
	staging, err := os.MkdirTemp(managed, datasetStagingPrefix+"*")
	if err != nil {
		return fmt.Errorf("publish: create packing directory: %w", err)
	}
	r.stagingDatasets = staging

	sizeCap := r.options.SizeCap
	if sizeCap == 0 {
		sizeCap = dataset.DefaultSizeCap
	}
	fileCap := r.options.FileCap
	if fileCap == 0 {
		fileCap = dataset.DefaultFileCap
	}
	packed, err := dataset.Pack(r.options.SourceDir, staging, dataset.PackOptions{
		Collection:       r.options.Collection,
		StartSequence:    r.nextSeq[r.options.Collection],
		SizeCap:          sizeCap,
		FileCap:          fileCap,
		Copy:             r.options.Copy,
		AlreadyPublished: r.skipped,
		Warnings:         r.stderr,
	})
	if err != nil {
		return fmt.Errorf("publish: pack: %w", err)
	}
	r.warnings = append(r.warnings, packed.Warnings...)
	r.skipped = append([]dataset.Entry(nil), packed.Skipped...)

	for _, description := range packed.Datasets {
		torrent, err := createDatasetTorrentWithTempDir(r.ctx, r.client, description.Directory, description.Name, r.work.Root, managed)
		if err != nil {
			return fmt.Errorf("publish: create torrent for %s: %w", description.Name, err)
		}
		id := dataset.FormatDatasetID(torrent.InfoHash)
		r.dataPlans = append(r.dataPlans, plannedDataset{
			description: description,
			id:          id,
			torrent:     torrent,
			weight:      r.options.Weight,
		})
	}
	seenSplit := make(map[string]bool)
	for _, plan := range r.dataPlans {
		for _, whole := range plan.description.Wholes {
			if !seenSplit[whole.Path] {
				seenSplit[whole.Path] = true
				r.splitFiles = append(r.splitFiles, whole.Path)
			}
		}
	}
	sort.Strings(r.splitFiles)
	return nil
}

func (r *publishRun) appendDataEntries() error {
	previous := r.oldHead
	for i := range r.dataPlans {
		plan := &r.dataPlans[i]
		entry, err := index.NewAdd(previous, plan.id, plan.description.Name, plan.description.Size, plan.description.Collection, plan.weight, r.feedKey)
		if err != nil {
			return fmt.Errorf("publish: add entry for %s: %w", plan.description.Name, err)
		}
		plan.add = entry
		r.dataEntries = append(r.dataEntries, entry)
		previous = entry.Hash()
	}
	r.newDataSegs = chunkEntries(r.dataEntries)
	return nil
}

func (r *publishRun) appendCatalogEntries() error {
	if len(r.dataEntries) == 0 {
		return nil
	}
	sizeCap := r.options.SizeCap
	if sizeCap == 0 {
		sizeCap = dataset.DefaultSizeCap
	}
	fileCap := r.options.FileCap
	if fileCap == 0 {
		fileCap = dataset.DefaultFileCap
	}

	catalogSequence := r.nextSeq[catalog.Collection]
	managed, err := r.work.ManagedTempDir()
	if err != nil {
		return err
	}
	for chunkIndex, chunk := range r.newDataSegs {
		segmentNumber := r.oldSegments + chunkIndex + 1
		sources := make([]catalog.Dataset, 0, len(chunk))
		chunkWeight := int64(0)
		for _, entry := range chunk {
			plan := r.planByName(entry.Name)
			if plan == nil {
				return fmt.Errorf("publish: internal: no packed dataset for %s", entry.Name)
			}
			sources = append(sources, catalog.Dataset{
				DatasetID:  plan.id,
				Name:       plan.description.Name,
				Collection: plan.description.Collection,
				Manifest:   plan.description.Manifest,
				Wholes:     plan.description.Wholes,
			})
			if entry.Weight > chunkWeight {
				chunkWeight = entry.Weight
			}
		}
		built, err := catalog.Build(r.stagingDatasets, segmentNumber, sources, catalog.BuildOptions{
			SizeCap:       sizeCap,
			FileCap:       fileCap,
			StartSequence: catalogSequence,
			Segment:       segmentNumber,
		})
		if err != nil {
			return fmt.Errorf("publish: build catalog for segment %d: %w", segmentNumber, err)
		}
		catalogSequence += len(built.Datasets)
		for _, description := range built.Datasets {
			torrent, err := createDatasetTorrentWithTempDir(r.ctx, r.client, description.Directory, description.Name, r.work.Root, managed)
			if err != nil {
				return fmt.Errorf("publish: create catalog torrent for %s: %w", description.Name, err)
			}
			plan := plannedDataset{
				description: description,
				id:          dataset.FormatDatasetID(torrent.InfoHash),
				torrent:     torrent,
				weight:      chunkWeight,
			}
			r.catalogPlans = append(r.catalogPlans, plan)
		}
	}

	previous := r.oldHead
	if len(r.dataEntries) > 0 {
		previous = r.dataEntries[len(r.dataEntries)-1].Hash()
	}
	for i := range r.catalogPlans {
		plan := &r.catalogPlans[i]
		entry, err := index.NewAdd(previous, plan.id, plan.description.Name, plan.description.Size, catalog.Collection, plan.weight, r.feedKey)
		if err != nil {
			return fmt.Errorf("publish: catalog add entry for %s: %w", plan.description.Name, err)
		}
		plan.add = entry
		r.catalogAdds = append(r.catalogAdds, entry)
		previous = entry.Hash()
	}
	r.newCatSegs = chunkEntries(r.catalogAdds)
	return nil
}

func (r *publishRun) planByName(name string) *plannedDataset {
	for i := range r.dataPlans {
		if r.dataPlans[i].description.Name == name {
			return &r.dataPlans[i]
		}
	}
	return nil
}

func chunkEntries(entries []index.Entry) [][]index.Entry {
	if len(entries) == 0 {
		return nil
	}
	var chunks [][]index.Entry
	for start := 0; start < len(entries); start += index.MaxSegmentEntries {
		end := start + index.MaxSegmentEntries
		if end > len(entries) {
			end = len(entries)
		}
		chunks = append(chunks, append([]index.Entry(nil), entries[start:end]...))
	}
	return chunks
}

func (r *publishRun) finish() (Result, error) {
	var result Result
	result.FirstRun = r.first
	result.Address = r.address
	result.FeedKey = r.feedKey
	result.Policy = append([]byte(nil), r.policy...)
	result.KeyStatements = append([]keys.Statement(nil), r.statements...)
	result.Warnings = append([]dataset.Warning(nil), r.warnings...)
	result.Skipped = append([]dataset.Entry(nil), r.skipped...)
	result.SplitFiles = append([]string(nil), r.splitFiles...)
	result.WorkDirPath = r.work.Root
	result.IndexDir = r.work.IndexDir()
	result.IndexTorrent = r.work.IndexTorrentPath()

	newVersion := len(r.dataEntries) > 0 || len(r.newStmts) > 0
	if !newVersion {
		return r.noNewResult(result)
	}

	// The existing index torrent records the historical file order, including
	// any order that directory reconstruction cannot infer unambiguously.
	// Preserve that list and append the new version block to it.
	var priorOrder []string
	hasPriorOrder := false
	if !r.first {
		var err error
		priorOrder, err = r.priorIndexOrder()
		if err != nil {
			return result, err
		}
		hasPriorOrder = len(priorOrder) > 0
	}

	allSegments := make([][]index.Entry, 0, len(r.existingSegs)+len(r.newDataSegs)+len(r.newCatSegs))
	allSegments = append(allSegments, r.existingSegs...)
	allSegments = append(allSegments, r.newDataSegs...)
	allSegments = append(allSegments, r.newCatSegs...)

	managed, err := r.work.ManagedTempDir()
	if err != nil {
		return result, err
	}
	stage, err := os.MkdirTemp(managed, indexStagingPrefix+"*")
	if err != nil {
		return result, fmt.Errorf("publish: create index staging directory: %w", err)
	}
	r.stagingIndex = stage
	defer os.RemoveAll(stage)
	if !r.first {
		if err := copyTree(r.work.IndexDir(), stage); err != nil {
			return result, fmt.Errorf("publish: stage existing index: %w", err)
		}
	}

	written, err := index.WriteDirectoryResult(stage, r.rootBytes, r.statements, r.policy, allSegments, r.adopted)
	if err != nil {
		return result, fmt.Errorf("publish: write new index directory: %w", err)
	}
	if len(written.VersionFiles) == 0 {
		return r.noNewResult(result)
	}

	staged, err := index.VerifyDirectory(r.address, stage, r.now)
	if err != nil {
		return result, fmt.Errorf("publish: new index directory does not verify: %w", err)
	}
	if !r.first {
		if err := index.CheckAppendOnly(r.existing.Log, staged.Log); err != nil {
			return result, fmt.Errorf("publish: new index is not an append-only extension: %w", err)
		}
	}

	indexName := "trumpet-index-" + r.root.StatementID()
	// The index torrent's file order is the historical version-block
	// order the directory writer reports, not a lexical sort of the
	// staging directory. Dataset torrents use the ordinary sorted order.
	order := written.Files
	if hasPriorOrder {
		order = append(append([]string(nil), priorOrder...), written.VersionFiles...)
	}
	r.indexOrder = append([]string(nil), order...)
	indexTorrent, err := swarm.BuildOrderedTorrent(r.ctx, stage, indexName, index.IndexPieceSize, order)
	if err != nil {
		return result, fmt.Errorf("publish: create index torrent: %w", err)
	}
	if err := swarm.VerifyMetadata(indexTorrent.Metadata, indexTorrent.InfoHash); err != nil {
		return result, fmt.Errorf("publish: index torrent metadata: %w", err)
	}
	r.indexTorrent = indexTorrent
	r.indexInfoText = dataset.FormatDatasetID(indexTorrent.InfoHash)

	torrentTemp, err := writeTempInWork(r.work, indexTorrent.Metadata, 0o644)
	if err != nil {
		return result, fmt.Errorf("publish: stage index torrent: %w", err)
	}
	r.indexTorrentTemp = torrentTemp

	if err := r.computeNextRecordSequence(); err != nil {
		return result, err
	}

	if err := r.commit(); err != nil {
		return result, err
	}
	if err := r.commitHook("state-written"); err != nil {
		return result, err
	}

	result.NothingNew = false
	result.IndexInfoHash = indexTorrent.InfoHash
	result.IndexInfoText = r.indexInfoText
	result.NextRecordSeq = reportNextRecordSequence(r.work, r.feedKey.PublicKeyText(), r.root.RootHash(), r.indexInfoText, r.nextRecord)
	result.NewStatements = len(r.newStmts)
	result.SegmentsAdded = len(r.newDataSegs) + len(r.newCatSegs)
	result.CatalogAdded = len(r.catalogPlans)
	result.HeadEntryHash = staged.Log.Head
	result.Datasets = make([]DatasetResult, 0, len(r.dataPlans)+len(r.catalogPlans))
	for _, plan := range r.dataPlans {
		result.Datasets = append(result.Datasets, DatasetResult{
			ID:         plan.id,
			Name:       plan.description.Name,
			Collection: plan.description.Collection,
			Size:       plan.description.Size,
		})
		result.SegmentNumbers = append(result.SegmentNumbers, r.oldSegments+segmentForEntry(r.newDataSegs, plan.add))
	}
	for _, plan := range r.catalogPlans {
		result.Datasets = append(result.Datasets, DatasetResult{
			ID:         plan.id,
			Name:       plan.description.Name,
			Collection: catalog.Collection,
			Size:       plan.description.Size,
		})
		result.SegmentNumbers = append(result.SegmentNumbers, r.oldSegments+len(r.newDataSegs)+segmentForEntry(r.newCatSegs, plan.add))
	}
	return result, nil
}

func (r *publishRun) noNewResult(result Result) (Result, error) {
	result.NothingNew = true
	result.HeadEntryHash = r.oldHead
	if err := r.ensureRootItem(); err != nil {
		return result, err
	}
	// Rebuild index.torrent first: the max-sequence check needs the
	// verified current index identity, not a missing or stale cache.
	if err := r.repairMetadata(); err != nil {
		return result, err
	}
	if err := r.computeNextRecordSequence(); err != nil {
		return result, err
	}
	// Write only the sequence; the index torrent was already rebuilt
	// above, so a no-op publish does not hash the index twice.
	if err := r.writeNextRecordSequence(); err != nil {
		return result, err
	}
	result.IndexInfoHash = r.indexTorrent.InfoHash
	result.IndexInfoText = r.indexInfoText
	result.NextRecordSeq = reportNextRecordSequence(r.work, r.feedKey.PublicKeyText(), r.root.RootHash(), r.indexInfoText, r.nextRecord)
	return result, nil
}

// repairWorkIndex rebuilds index.torrent and publish-state from the
// verified index directory after an interrupted commit. It is the same
// repair path a no-op publish uses, exposed for the online half so
// seed-only never serves a stale index.torrent beside a newer index.
func repairWorkIndex(ctx context.Context, work *WorkDir, root keys.RootStatement, address keys.FeedAddress, feedKey keys.Key, stderr io.Writer) error {
	run := &publishRun{
		ctx:     ctx,
		work:    work,
		root:    root,
		address: address,
		feedKey: feedKey,
		stderr:  stderr,
	}
	// The online half does not need a new-sequence floor here. A zero
	// tells repairMetadata to preserve the sequence and reservation
	// already in publish-state, including a max-sequence record that is
	// still current and only needs a keyless re-put.
	return run.repairMetadata()
}

// writeNextRecordSequence updates the sequence in an already repaired
// publish-state without rebuilding the index torrent again.
func (r *publishRun) writeNextRecordSequence() error {
	state, ok, err := readPublishState(r.work)
	if err != nil {
		return err
	}
	if !ok {
		return r.repairMetadata()
	}
	if state.NextRecordSequence == r.nextRecord {
		return nil
	}
	state.NextRecordSequence = r.nextRecord
	if err := writePublishState(r.work, state); err != nil {
		if warn := committedWriteError(r.stderr, err); warn != nil {
			return fmt.Errorf("publish: write publish state: %w", warn)
		}
	}
	return nil
}

// repairMetadata makes the index torrent, feed-address copy and publish-state
// agree with the verified index. It is what makes an interrupted commit or a
// deleted cache harmless on a run that has nothing new to publish: unchanged
// files are left byte-for-byte alone, and a missing or stale one is rewritten.
func (r *publishRun) repairMetadata() error {
	order, err := r.priorIndexOrder()
	if err != nil {
		return err
	}
	if len(order) == 0 {
		return errors.New("publish: index directory has no payload files")
	}
	r.indexOrder = append([]string(nil), order...)
	indexName := "trumpet-index-" + r.root.StatementID()
	torrent, err := swarm.BuildOrderedTorrent(r.ctx, r.work.IndexDir(), indexName, index.IndexPieceSize, order)
	if err != nil {
		return fmt.Errorf("publish: rebuild index torrent: %w", err)
	}
	r.indexTorrent = torrent
	r.indexInfoText = dataset.FormatDatasetID(torrent.InfoHash)

	currentTorrent, _ := readFileIfRegular(r.work.IndexTorrentPath())
	if !bytes.Equal(currentTorrent, torrent.Metadata) {
		if err := atomicWriteFile(r.work, IndexTorrentFile, torrent.Metadata, 0o644); err != nil {
			if warn := committedWriteError(r.stderr, err); warn != nil {
				return fmt.Errorf("publish: repair index torrent: %w", warn)
			}
		}
	}

	// The order log is only a repair cache; the torrent and publish-state
	// remain authoritative. A cache write failure must not fail the run.
	_ = writeIndexOrder(r.work, order)

	addressText, err := r.address.Text()
	if err != nil {
		return fmt.Errorf("publish: encode feed address: %w", err)
	}
	if err := committedWriteError(r.stderr, repairFeedAddress(r.work, addressText)); err != nil {
		return fmt.Errorf("publish: repair feed address: %w", err)
	}
	desired := publishState{
		Address:            addressText,
		FeedKey:            r.feedKey.PublicKeyText(),
		IndexInfoHash:      r.indexInfoText,
		NextRecordSequence: r.nextRecord,
	}
	state, ok, err := readPublishStateForRoot(r.work, r.root.RootHash())
	if err != nil {
		var parseErr *publishStateParseError
		if !errors.As(err, &parseErr) {
			// A missing or malformed cache is rebuilt below, but an
			// unreadable or escaping one must not be replaced: it may
			// still hold the only reservation this run has.
			return fmt.Errorf("publish: read publish state: %w", err)
		}
		ok = false
	}
	if desired.NextRecordSequence < 1 {
		// The online repair path passes zero to preserve the existing
		// sequence and reservation, including a max-sequence record.
		// A replacement feed key has a different target, so the old
		// key's sequence does not carry over.
		desired.NextRecordSequence = 1
		if ok && state.FeedKey == desired.FeedKey && state.NextRecordSequence >= 1 {
			desired.NextRecordSequence = state.NextRecordSequence
		}
	}
	if ok {
		// The offline half never advances the last successfully put
		// sequence; only the online half may do that. A replacement feed
		// key starts a new record target, so the old key's last put does
		// not apply.
		if state.FeedKey == desired.FeedKey {
			desired.LastRecordSequence = state.LastRecordSequence
			desired.LastRecordIndex = state.LastRecordIndex
			desired.NextRecordIndex = state.NextRecordIndex
		}
	}
	reservedSequence := desired.NextRecordSequence
	// The signed record is the durable evidence of the last sequence.
	// Recover it even when the state cache is missing or stale, so a
	// max-sequence record cannot be reused for another index.
	record, recordOK, err := loadRecordForFeed(r.work, r.root, r.feedKey)
	if err != nil {
		return fmt.Errorf("publish: read saved dht record: %w", err)
	}
	// At an equal sequence the record only fills in an unknown index. When
	// the two name different indexes, keep the state's: planRecord then sees
	// the disagreement and moves to the next sequence.
	if recordOK && (record.Sequence() > desired.LastRecordSequence ||
		(record.Sequence() == desired.LastRecordSequence && desired.LastRecordIndex == "")) {
		desired.LastRecordSequence = record.Sequence()
		desired.LastRecordIndex = dataset.FormatDatasetID(record.IndexInfoHash)
	}
	if desired.NextRecordSequence < desired.LastRecordSequence {
		desired.NextRecordSequence = desired.LastRecordSequence
	}
	// A reservation at or below a recovered record is spent: re-putting
	// it would move the feed backwards. Keep only a reservation still
	// above the durable record.
	if desired.NextRecordIndex != "" && reservedSequence <= desired.LastRecordSequence {
		desired.NextRecordIndex = ""
	}
	if !ok || state != desired {
		if err := writePublishState(r.work, desired); err != nil {
			if warn := committedWriteError(r.stderr, err); warn != nil {
				return fmt.Errorf("publish: repair publish state: %w", warn)
			}
		}
	}
	return nil
}

// priorIndexOrder returns the file order of the index already in the work
// directory: the recorded one, or else the one its files imply.
func (r *publishRun) priorIndexOrder() ([]string, error) {
	order, authoritative, err := r.currentIndexOrder()
	if err != nil || authoritative {
		return order, err
	}
	return r.reconstructedIndexOrder()
}

// currentIndexOrder reads the work directory's index torrent and index-order
// log. A complete valid list is authoritative. An earlier version's list is
// also authoritative when it still matches the recorded index identity; the
// files added since are then appended in canonical order. Complete lists
// from either source take precedence over prefixes.
func (r *publishRun) currentIndexOrder() ([]string, bool, error) {
	var sources [][]string
	if order, ok := r.torrentFileOrder(); ok {
		sources = append(sources, order)
	}
	if order, ok, err := readIndexOrder(r.work); err != nil {
		return nil, false, err
	} else if ok {
		sources = append(sources, order)
	}
	// A current order has padding computed from its own version blocks.
	for _, order := range sources {
		if err := index.ValidateDirectoryFileOrderContents(r.work.IndexDir(), order); err == nil {
			return append([]string(nil), order...), true, nil
		}
	}
	if len(sources) == 0 {
		return nil, false, nil
	}
	recorded := r.recordedIndexHashes()
	cache := newOrderMatchCache(recorded)
	if recorded.hasState || recorded.hasRecord {
		// A legacy order can put different statements in a version block
		// than its padding was written for. The recorded info hash commits
		// those padding bytes, so it is the authoritative check.
		for _, order := range sources {
			if index.ValidateDirectoryFileOrderStructure(r.work.IndexDir(), order) != nil {
				continue
			}
			matches, err := cache.matchesOrder(r, order)
			if err != nil {
				return nil, false, err
			}
			if matches {
				return append([]string(nil), order...), true, nil
			}
		}
	}
	canonical, legacy, legacyReconstruction, err := index.DirectoryFileOrderCandidates(r.work.IndexDir())
	if err != nil {
		return nil, false, fmt.Errorf("publish: read index file order: %w", err)
	}
	candidates := [][]string{canonical}
	if !sameStringSlices(canonical, legacy) {
		candidates = append(candidates, legacy)
	}
	if !sameStringSlices(canonical, legacyReconstruction) && !sameStringSlices(legacy, legacyReconstruction) {
		candidates = append(candidates, legacyReconstruction)
	}
	if !recorded.hasState && !recorded.hasRecord {
		// With no recorded identity, an older writer's reorder is still
		// usable when the canonical padding proves the directory intact.
		canonicalPaddingOK := index.ValidateDirectoryFileOrderContents(r.work.IndexDir(), canonical) == nil
		for _, order := range sources {
			if index.ValidateDirectoryFileOrderStructure(r.work.IndexDir(), order) == nil && canonicalPaddingOK {
				return append([]string(nil), order...), true, nil
			}
		}
	}
	for _, order := range sources {
		full, authoritative, err := r.completePrefixOrder(order, candidates, cache)
		if err != nil {
			return nil, false, err
		}
		if authoritative {
			return full, true, nil
		}
	}
	return nil, false, nil
}

// torrentFileOrder reads the index torrent's file list and checks that every
// listed file is present at the recorded size. It may be a prefix of the
// current directory after an interrupted publish.
func (r *publishRun) torrentFileOrder() ([]string, bool) {
	data, err := readFileIfRegular(r.work.IndexTorrentPath())
	if err != nil {
		return nil, false
	}
	info, err := swarm.ReadMetadata(data)
	if err != nil {
		return nil, false
	}
	indexName := "trumpet-index-" + r.root.StatementID()
	if info.Name != indexName || info.PieceLength != index.IndexPieceSize || !info.V1 || info.V2 {
		return nil, false
	}
	if len(info.Files) == 0 || len(info.Files) != len(info.FileSizes) {
		return nil, false
	}
	if _, err := index.DirectoryFileOrderPrefix(r.work.IndexDir(), info.Files); err != nil {
		return nil, false
	}
	for i, name := range info.Files {
		path := filepath.Join(r.work.IndexDir(), filepath.FromSlash(name))
		fileInfo, err := os.Lstat(path)
		if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Size() != info.FileSizes[i] {
			return nil, false
		}
	}
	return append([]string(nil), info.Files...), true
}

// completePrefixOrder tries the candidate full orders that extend the
// recorded prefix. The completed hash decides first; otherwise the prefix
// hash plus a valid appended suffix decides.
func (r *publishRun) completePrefixOrder(prefix []string, candidates [][]string, cache *orderMatchCache) ([]string, bool, error) {
	missing, err := index.DirectoryFileOrderPrefix(r.work.IndexDir(), prefix)
	if err != nil || len(missing) == 0 {
		return nil, false, nil
	}
	missingSet := make(map[string]bool, len(missing))
	for _, name := range missing {
		missingSet[name] = true
	}
	var completions [][]string
	seen := make(map[string]bool)
	for _, candidate := range candidates {
		suffix := make([]string, 0, len(missing))
		for _, name := range candidate {
			if missingSet[name] {
				suffix = append(suffix, name)
			}
		}
		if len(suffix) != len(missing) {
			continue
		}
		full := append(append([]string(nil), prefix...), suffix...)
		if index.ValidateDirectoryFileOrderStructure(r.work.IndexDir(), full) != nil {
			continue
		}
		key := strings.Join(full, "\x00")
		if seen[key] {
			continue
		}
		seen[key] = true
		completions = append(completions, full)
	}
	for _, full := range completions {
		matches, err := cache.matchesOrder(r, full)
		if err != nil {
			return nil, false, err
		}
		if matches {
			return full, true, nil
		}
	}
	matches, err := cache.matchesOrder(r, prefix)
	if err != nil || !matches {
		return nil, false, err
	}
	for _, full := range completions {
		if index.ValidateDirectoryFileOrderSuffix(r.work.IndexDir(), full, len(prefix)) == nil {
			return full, true, nil
		}
	}
	return nil, false, nil
}

type orderMatchCache struct {
	recorded recordedIndexHashes
	tested   map[string]bool
	matches  map[string]bool
}

func newOrderMatchCache(recorded recordedIndexHashes) *orderMatchCache {
	return &orderMatchCache{
		recorded: recorded,
		tested:   make(map[string]bool),
		matches:  make(map[string]bool),
	}
}

func (cache *orderMatchCache) matchesOrder(r *publishRun, order []string) (bool, error) {
	if !cache.recorded.hasState && !cache.recorded.hasRecord {
		return false, nil
	}
	key := strings.Join(order, "\x00")
	if cache.tested[key] {
		return cache.matches[key], nil
	}
	indexName := "trumpet-index-" + r.root.StatementID()
	torrent, err := swarm.BuildOrderedTorrent(r.ctx, r.work.IndexDir(), indexName, index.IndexPieceSize, order)
	if err != nil {
		return false, fmt.Errorf("publish: rebuild index torrent order: %w", err)
	}
	matched := false
	if cache.recorded.hasState {
		matched = torrent.InfoHash == cache.recorded.state
	} else {
		matched = torrent.InfoHash == cache.recorded.record
	}
	cache.tested[key] = true
	cache.matches[key] = matched
	return matched, nil
}

// reconstructedIndexOrder rebuilds the historical order when the index
// torrent is unavailable. The current writer uses key-history sequence
// order, but a work directory written before that fix can hold path-byte
// order inside a version block. When publish-state or the DHT record names
// an old info hash, try the legacy orders too; publish-state wins, and a
// mismatch there is an error rather than a silent identity change.
func (r *publishRun) reconstructedIndexOrder() ([]string, error) {
	dir := r.work.IndexDir()
	candidates, err := index.InspectDirectoryOrderCandidates(dir)
	if err != nil {
		return nil, fmt.Errorf("publish: read index file order: %w", err)
	}
	canonical, legacy, legacyReconstruction, versions := candidates.Canonical, candidates.Legacy, candidates.LegacyReconstruction, candidates.Versions
	if len(canonical) == 0 {
		return nil, nil
	}
	recorded := r.recordedIndexHashes()
	canonicalValid := index.ValidateDirectoryFileOrderContents(dir, canonical) == nil
	if !recorded.hasState && !recorded.hasRecord {
		unambiguous := sameStringSlices(canonical, legacy) && sameStringSlices(canonical, legacyReconstruction) &&
			candidates.KeyStatementVersions() <= 1
		if !unambiguous {
			return nil, errors.New("publish: cannot reconstruct index order without a recorded index identity")
		}
		if canonicalValid {
			return canonical, nil
		}
		return nil, errors.New("publish: index padding does not match its version blocks")
	}
	cache := newOrderMatchCache(recorded)

	orders := [][]string{canonical}
	if !sameStringSlices(canonical, legacy) {
		orders = append(orders, legacy)
	}
	if !sameStringSlices(canonical, legacyReconstruction) && !sameStringSlices(legacy, legacyReconstruction) {
		orders = append(orders, legacyReconstruction)
	}
	for _, order := range orders {
		if index.ValidateDirectoryFileOrderStructure(dir, order) != nil {
			continue
		}
		matches, err := cache.matchesOrder(r, order)
		if err != nil {
			return nil, err
		}
		if matches {
			return order, nil
		}
	}
	for count := versions - 1; count >= 1; count-- {
		prefixCanonical, prefixLegacy, prefixReconstruction, err := candidates.Prefix(count)
		if err != nil {
			return nil, fmt.Errorf("publish: read index order prefix: %w", err)
		}
		prefixOrders := [][]string{prefixCanonical}
		if !sameStringSlices(prefixCanonical, prefixLegacy) {
			prefixOrders = append(prefixOrders, prefixLegacy)
		}
		if !sameStringSlices(prefixCanonical, prefixReconstruction) && !sameStringSlices(prefixLegacy, prefixReconstruction) {
			prefixOrders = append(prefixOrders, prefixReconstruction)
		}
		for _, order := range prefixOrders {
			full, ok, err := r.completePrefixOrder(order, orders, cache)
			if err != nil {
				return nil, err
			}
			if ok {
				return full, nil
			}
		}
	}
	if recorded.hasState {
		return nil, fmt.Errorf("publish: cannot reconstruct index order for recorded index %s", dataset.FormatDatasetID(recorded.state))
	}
	return nil, fmt.Errorf("publish: cannot reconstruct index order for recorded DHT index %s", dataset.FormatDatasetID(recorded.record))
}

type recordedIndexHashes struct {
	state     [20]byte
	hasState  bool
	record    [20]byte
	hasRecord bool
}

// recordedIndexHashes returns the index identities the work directory
// already records. publish-state is the current-index authority; the DHT
// record is only a fallback because it can lag behind the index on disk.
func (r *publishRun) recordedIndexHashes() recordedIndexHashes {
	var recorded recordedIndexHashes
	if state, ok, err := readPublishStateForRoot(r.work, r.address.RootHash); err == nil && ok {
		if id, err := dataset.ParseDatasetID(state.IndexInfoHash); err == nil {
			recorded.state = [20]byte(id)
			recorded.hasState = true
		}
	}
	if record, err := feed.LoadRecord(r.work.Path("dht-record.item")); err == nil &&
		bytes.Equal(record.Item.Salt, feed.RecordSalt(r.address.RootHash)) {
		recorded.record = record.IndexInfoHash
		recorded.hasRecord = true
	}
	return recorded
}

func sameStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (r *publishRun) currentIndexInfo() ([20]byte, string) {
	var zero [20]byte
	data, err := readFileIfRegular(r.work.IndexTorrentPath())
	if err != nil {
		return zero, ""
	}
	hash, err := swarm.MetadataInfoHash(data)
	if err != nil {
		return zero, ""
	}
	return hash, dataset.FormatDatasetID(hash)
}

func (r *publishRun) computeNextRecordSequence() error {
	currentText := r.indexInfoText
	if currentText == "" {
		_, currentText = r.currentIndexInfo()
	}
	next, err := nextRecordSequence(r.work, r.feedKey.PublicKeyText(), r.root.RootHash(), currentText)
	if err != nil {
		return err
	}
	r.nextRecord = next
	return nil
}

// lastRecordForFeed returns the sequence and index the online half last put
// successfully for feedKeyText. A replacement feed key starts its own record
// sequence, so a state file for another feed key contributes neither field.
// A malformed state file is a cache miss, exactly as it is for
// nextRecordSequence.
func lastRecordForFeed(work *WorkDir, feedKeyText string, rootHash [32]byte) (int64, string, error) {
	state, ok, err := readPublishStateForRoot(work, rootHash)
	if err != nil {
		var parseErr *publishStateParseError
		if !errors.As(err, &parseErr) {
			return 0, "", err
		}
		ok = false
	}
	if !ok || state.FeedKey != feedKeyText {
		return 0, "", nil
	}
	return state.LastRecordSequence, state.LastRecordIndex, nil
}

// reportNextRecordSequence is the sequence the online half will use
// for currentIndexText. A reservation for another index is not free:
// that index may already have used its sequence, so the next index uses
// one above it. The state file keeps the reservation itself unchanged.
func reportNextRecordSequence(work *WorkDir, feedKeyText string, rootHash [32]byte, currentIndexText string, next int64) int64 {
	if next < 1 || next == math.MaxInt64 {
		return next
	}
	reservedIndex, err := nextRecordIndex(work, feedKeyText, rootHash)
	if err != nil {
		return next
	}
	if reservedIndex != "" && reservedIndex != currentIndexText {
		return next + 1
	}
	return next
}

// nextRecordIndex returns the reservation the online half made for the
// sequence it was about to put. The offline half preserves it so a new
// index cannot reuse a sequence that may already have been put.
func nextRecordIndex(work *WorkDir, feedKeyText string, rootHash [32]byte) (string, error) {
	state, ok, err := readPublishStateForRoot(work, rootHash)
	if err != nil {
		var parseErr *publishStateParseError
		if !errors.As(err, &parseErr) {
			return "", err
		}
		ok = false
	}
	if !ok || state.FeedKey != feedKeyText {
		return "", nil
	}
	if state.NextRecordIndex == "" {
		return "", nil
	}
	// The signed record is durable evidence that the sequence was put.
	// A reservation at or below it is spent and must not be reused or
	// carried forward as if it were still outstanding.
	if state.NextRecordSequence <= state.LastRecordSequence {
		return "", nil
	}
	feedKey, err := keys.ParsePublicKey(feedKeyText)
	if err != nil {
		return state.NextRecordIndex, nil
	}
	record, err := feed.LoadRecord(work.Path(recordItemFileName))
	if err != nil {
		return state.NextRecordIndex, nil
	}
	if bytes.Equal(record.Item.Key[:], feedKey) &&
		bytes.Equal(record.Item.Salt, feed.RecordSalt(rootHash)) &&
		record.Sequence() >= state.NextRecordSequence {
		return "", nil
	}
	return state.NextRecordIndex, nil
}

// nextRecordSequence returns the sequence the online half must put next under
// feedKeyText. It is derived from the publish-state cache and the signed
// record, so a lost or malformed state file never lowers it.
func nextRecordSequence(work *WorkDir, feedKeyText string, rootHash [32]byte, currentIndexText string) (int64, error) {
	next := int64(1)
	state, ok, err := readPublishStateForRoot(work, rootHash)
	if err != nil {
		var parseErr *publishStateParseError
		if !errors.As(err, &parseErr) {
			// A path escape or an I/O failure is not a cache miss.
			return 0, err
		}
		ok = false
	}
	if ok && state.FeedKey == feedKeyText && state.LastRecordSequence == math.MaxInt64 &&
		(currentIndexText == "" || state.LastRecordIndex != currentIndexText) {
		return 0, fmt.Errorf("publish: DHT record sequence %d is the maximum; no valid next sequence exists", state.LastRecordSequence)
	}
	if ok && state.FeedKey == feedKeyText && state.NextRecordSequence == math.MaxInt64 &&
		state.NextRecordIndex != "" &&
		(currentIndexText == "" || state.NextRecordIndex != currentIndexText) {
		return 0, fmt.Errorf("publish: DHT record sequence %d is the maximum; no valid next sequence exists", state.NextRecordSequence)
	}
	reserved := int64(0)
	if ok && state.FeedKey == feedKeyText && state.NextRecordSequence >= 1 {
		// An online reservation is exact for its index. Keep it as it is:
		// the online half re-puts the same index at that sequence, and a
		// different index uses one above it. Letting the record file
		// raise the floor here would skip a sequence on a restart after
		// a put whose last-successful write did not finish.
		if state.NextRecordIndex != "" {
			reserved = state.NextRecordSequence
		} else {
			next = state.NextRecordSequence
		}
	}
	if ok && state.FeedKey == feedKeyText {
		// The last successful put is durable evidence even when the
		// signed record cache is lost. A new index starts above it, and
		// a reservation at or below it is already spent.
		if state.LastRecordSequence == math.MaxInt64 {
			reserved = 0
			if next < math.MaxInt64 {
				next = math.MaxInt64
			}
		} else if state.LastRecordSequence >= 1 {
			if reserved > 0 && reserved <= state.LastRecordSequence {
				reserved = 0
			}
			if next <= state.LastRecordSequence {
				next = state.LastRecordSequence + 1
			}
		}
	}
	feedKey, keyErr := keys.ParsePublicKey(feedKeyText)
	if keyErr != nil {
		return next, nil
	}
	recordPath := work.Path("dht-record.item")
	if fileExists(recordPath) {
		record, err := feed.LoadRecord(recordPath)
		if err != nil {
			return 0, fmt.Errorf("publish: read existing dht record: %w", err)
		}
		// A replacement feed key starts its own record sequence at 1. A
		// record under another root's salt is another feed's record even when
		// the same feed key signed it, so only this feed's own salt advances
		// the sequence.
		if bytes.Equal(record.Item.Key[:], feedKey) &&
			bytes.Equal(record.Item.Salt, feed.RecordSalt(rootHash)) {
			if record.Sequence() == math.MaxInt64 {
				if currentIndexText == "" || dataset.FormatDatasetID(record.IndexInfoHash) != currentIndexText {
					return 0, fmt.Errorf("publish: DHT record sequence %d is the maximum; no valid next sequence exists", record.Sequence())
				}
				// A record at the maximum spends any lower reservation.
				reserved = 0
				if next < math.MaxInt64 {
					next = math.MaxInt64
				}
			} else if reserved > 0 {
				if record.Sequence() < reserved {
					return reserved, nil
				}
				// The signed record is at or above the reservation.
				// The reservation is spent; advance from the record.
				reserved = 0
			}
			if reserved == 0 && record.Sequence() != math.MaxInt64 && record.Sequence() >= next {
				next = record.Sequence() + 1
			}
		}
	}
	if reserved > 0 {
		return reserved, nil
	}
	return next, nil
}

func (r *publishRun) commitHook(point string) error {
	if r.options.CommitHook == nil {
		return nil
	}
	if err := r.options.CommitHook(point); err != nil {
		return fmt.Errorf("publish: interrupted at %s: %w", point, err)
	}
	return nil
}

// errRootItemHintUnavailable marks a root item that cannot be created
// because the address hint key is not held. Only a run that changes the feed
// key stops on it; every other run warns and continues.
var errRootItemHintUnavailable = errors.New("root item hint key unavailable")

// errRootItemNotFlushed marks a valid root item already in place that could
// not be flushed to disk. Only an append continues past it.
var errRootItemNotFlushed = errors.New("sync root item")

// ensureRootItem writes root.item while the hint key is held. A run that
// changes the feed key is refused without it, because the old key is about
// to be put away. After the change a lost item is only a warning: the old
// key may be gone for good, and that must not block the archive.
func (r *publishRun) ensureRootItem() error {
	err := writeHintRootItem(r.work, r.stderr, r.root, r.address, r.feedKey)
	rotates := r.existing != nil && !bytes.Equal(r.existing.KeySet.FeedKey, r.feedKey.PublicKey())
	if rotates {
		return err
	}
	return warnRootItemHintUnavailable(r.stderr, err)
}

func warnRootItemHintUnavailable(stderr io.Writer, err error) error {
	if !errors.Is(err, errRootItemHintUnavailable) {
		return err
	}
	if stderr != nil {
		fmt.Fprintf(stderr, "trumpet publish: warning: %v; new clients cannot find the feed from its address until then\n", err)
	}
	return nil
}

// writeHintRootItem creates the root item while the offline publisher
// still holds the address hint key. The first offline publish writes it, so
// a later feed-key rotation cannot leave a work directory without the item
// new clients need to bootstrap the original address.
func writeHintRootItem(work *WorkDir, stderr io.Writer, root keys.RootStatement, address keys.FeedAddress, feedKey keys.Key) error {
	path := work.Path(rootItemFileName)
	if item, err := feed.LoadItem(path); err == nil {
		if _, err := feed.VerifyRootItem(item, address); err == nil {
			// A rotation relies on this file surviving power loss.
			// Flush the file and its directory entry before continuing.
			if err := syncFileAndDirectory(path); err != nil {
				return fmt.Errorf("publish: %w: %w", errRootItemNotFlushed, err)
			}
			return nil
		}
	}
	if !bytes.Equal(feedKey.PublicKey(), address.FeedKeyHint) {
		// Only the old hint key can sign this item. Refuse to continue a
		// rotation that would leave new clients without a way to
		// bootstrap the original address.
		return fmt.Errorf("%w: %s is missing or invalid and the address hint key is not held; run `trumpet publish --repair-root-item --feed-key <old key>`", errRootItemHintUnavailable, rootItemFileName)
	}
	item, err := feed.SignRootItem(address, root, feedKey)
	if err != nil {
		return fmt.Errorf("publish: sign root item: %w", err)
	}
	data, err := feed.MarshalItem(item)
	if err != nil {
		return fmt.Errorf("publish: encode root item: %w", err)
	}
	// The root item is not rebuildable once the hint key is gone, so a
	// directory-flush failure is an error, not a warning. An append may
	// still continue past it, because the complete file is in place.
	if err := atomicWriteFile(work, rootItemFileName, data, 0o600); err != nil {
		if errors.Is(err, errDirectorySync) {
			return fmt.Errorf("publish: %w: %w", errRootItemNotFlushed, err)
		}
		return fmt.Errorf("publish: save root item: %w", err)
	}
	return nil
}

// syncOpenFlag is how to open an existing file in order to flush it. Windows
// flushes only through a handle with write access; elsewhere read access is
// enough and also works for a file the operator made read-only.
func syncOpenFlag(goos string) int {
	if goos == "windows" {
		return os.O_RDWR
	}
	return os.O_RDONLY
}

func syncFileAndDirectory(path string) error {
	file, err := os.OpenFile(path, syncOpenFlag(runtime.GOOS), 0)
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func (r *publishRun) commit() error {
	// Dataset directories first. They are content-addressed, so a crash
	// after this point leaves extra files, never a different old index.
	if err := ensureRealDir(r.work.DatasetsDir(), true); err != nil {
		return fmt.Errorf("publish: create datasets directory: %w", err)
	}
	committed := make([]string, 0, len(r.dataPlans)+len(r.catalogPlans))
	rollback := func() {
		for i := len(committed) - 1; i >= 0; i-- {
			_ = os.RemoveAll(committed[i])
		}
	}
	success := false
	defer func() {
		if !success {
			rollback()
		}
	}()
	var stagedAddress string
	if r.first {
		addressText, err := r.address.Text()
		if err != nil {
			return fmt.Errorf("publish: encode feed address: %w", err)
		}
		stagedAddress, err = stageFeedAddress(r.work, addressText)
		if err != nil {
			return fmt.Errorf("publish: stage feed address: %w", err)
		}
		defer func() { _ = os.Remove(stagedAddress) }()
	}
	for _, plan := range append(append([]plannedDataset(nil), r.dataPlans...), r.catalogPlans...) {
		final := filepath.Join(r.work.DatasetsDir(), plan.id)
		same, err := commitDatasetDirectory(plan.description.Directory, final)
		if err != nil {
			rollback()
			return err
		}
		if !same {
			committed = append(committed, final)
		}
	}
	if err := r.commitHook("datasets-renamed"); err != nil {
		rollback()
		return err
	}

	oldIndexExists := false
	if info, err := os.Lstat(r.work.IndexDir()); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			rollback()
			return fmt.Errorf("publish: %s exists and is not a real directory", r.work.IndexDir())
		}
		oldIndexExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		rollback()
		return fmt.Errorf("publish: inspect old index: %w", err)
	}

	backup, err := reserveTempPath(r.work, ".index-old-*")
	if err != nil {
		rollback()
		return fmt.Errorf("publish: reserve index backup name: %w", err)
	}
	if oldIndexExists {
		if err := os.Rename(r.work.IndexDir(), backup); err != nil {
			rollback()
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
	if err := r.commitHook("index-swapped"); err != nil {
		return err
	}

	oldTorrentBackup := ""
	if _, err := os.Lstat(r.work.IndexTorrentPath()); err == nil {
		oldTorrentBackup, err = reserveTempPath(r.work, ".index-torrent-old-*")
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
	if err := r.commitHook("torrent-replaced"); err != nil {
		return err
	}
	_ = writeIndexOrder(r.work, r.indexOrder)

	addressText, err := r.address.Text()
	if err != nil {
		return fmt.Errorf("publish: encode feed address: %w", err)
	}
	feedKeyText := r.feedKey.PublicKeyText()
	lastSequence, lastIndex, err := lastRecordForFeed(r.work, feedKeyText, r.root.RootHash())
	if err != nil {
		return fmt.Errorf("publish: read publish state: %w", err)
	}
	nextRecordIndex, err := nextRecordIndex(r.work, feedKeyText, r.root.RootHash())
	if err != nil {
		return fmt.Errorf("publish: read publish state: %w", err)
	}
	if err := r.ensureRootItem(); err != nil {
		return err
	}
	addressExisted := fileExists(r.work.FeedAddressPath())
	removeNewAddress := func() {
		if !addressExisted {
			_ = os.Remove(r.work.FeedAddressPath())
		}
	}
	if r.first {
		if err := os.Rename(stagedAddress, r.work.FeedAddressPath()); err != nil {
			removeNewAddress()
			return fmt.Errorf("publish: install feed address: %w", err)
		}
	} else if err := committedWriteError(r.stderr, repairFeedAddress(r.work, addressText)); err != nil {
		removeNewAddress()
		return fmt.Errorf("publish: write feed address: %w", err)
	}
	if err := writePublishState(r.work, publishState{
		Address:            addressText,
		FeedKey:            feedKeyText,
		IndexInfoHash:      r.indexInfoText,
		NextRecordSequence: r.nextRecord,
		LastRecordSequence: lastSequence,
		LastRecordIndex:    lastIndex,
		NextRecordIndex:    nextRecordIndex,
	}); err != nil {
		if warn := committedWriteError(r.stderr, err); warn != nil {
			removeNewAddress()
			return fmt.Errorf("publish: write publish state: %w", warn)
		}
	}
	success = true
	indexCommitted = true
	if oldIndexExists {
		_ = os.RemoveAll(backup)
	}
	if oldTorrentBackup != "" {
		_ = os.RemoveAll(oldTorrentBackup)
	}
	_ = os.RemoveAll(r.stagingDatasets)
	_ = retireManagedTempDir(r.work.Root)
	return nil
}

func segmentForEntry(segments [][]index.Entry, wanted index.Entry) int {
	for i, segment := range segments {
		for _, entry := range segment {
			if entry.Hash() == wanted.Hash() {
				return i + 1
			}
		}
	}
	return 0
}

func reserveTempPath(work *WorkDir, pattern string) (string, error) {
	managed, err := work.ManagedTempDir()
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(managed, pattern)
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := os.Remove(name); err != nil {
		return "", err
	}
	return name, nil
}

func writeTempInWork(work *WorkDir, data []byte, mode os.FileMode) (string, error) {
	managed, err := work.ManagedTempDir()
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(managed, ".publish-torrent-*")
	if err != nil {
		return "", err
	}
	name := file.Name()
	ok := false
	defer func() {
		_ = file.Close()
		if !ok {
			_ = os.Remove(name)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		return "", err
	}
	if err := writeAll(file, data); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	ok = true
	return name, nil
}

func (r *publishRun) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "publish %s -> %s", r.options.SourceDir, r.work.Root)
	return b.String()
}

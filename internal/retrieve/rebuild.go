package retrieve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var (
	// ErrNoCollection means the feed has nothing to rebuild in a collection
	// the caller named.
	ErrNoCollection = errors.New("rebuild: the feed has no listed dataset in the collection")
	// ErrSourceOverlap means the source folder and the destination contain
	// one another, so writing the output could change the source.
	ErrSourceOverlap = errors.New("rebuild: the --from folder and the destination overlap")

	errNotInFolder = errors.New("it is not in the --from folder")
)

// RebuildOptions controls one rebuild.
type RebuildOptions struct {
	// From is a folder of datasets already on disk. It is only read.
	From string
	// Offline uses nothing but From, for the index as well as the datasets.
	Offline bool
	// Collections limits the rebuild when it is not empty.
	Collections []string
	// AcceptClass must equal the feed's class when that class is not open and
	// the network is used.
	AcceptClass string
	// Overwrite replaces an existing file that has the wrong hash.
	Overwrite bool
	// WorkDir is a temporary directory inside the destination. The caller
	// removes it when Rebuild returns.
	WorkDir string
	// Stderr receives progress. Nil discards it.
	Stderr io.Writer
	// StallTimeout replaces DefaultStallTimeout when it is not zero.
	StallTimeout time.Duration
}

// RebuildResult describes a rebuild. Restored holds the paths written below
// the destination, as <collection>/<original path>, and Present counts the
// files that were already there with the right hash. Problems has one line for
// every file that is missing or was kept as it was, and for every dataset whose
// files are unknown; the rebuild is complete only when it is empty.
type RebuildResult struct {
	Restored []string
	Present  int
	Problems []string
}

// rebuildSource is one dataset to restore from. dir holds its stored files
// when local is set, and is the temporary download folder otherwise.
type rebuildSource struct {
	id    dataset.DatasetID
	dir   string
	local bool
	sizes map[string]int64
	err   error
}

// rebuildFile is one file to write: an ordinary file, or one part of split.
type rebuildFile struct {
	path   string
	hash   string
	size   int64 // -1 when the dataset that holds it could not be read
	split  *rebuildSplit
	number int
}

// rebuildSplit is one split file. While it is being assembled its parts stand
// beside it under their part names. joined counts the leading parts that the
// first part's file already holds back to back, and offset is their length.
type rebuildSplit struct {
	path    string
	hash    string
	parts   []rebuildFile
	missing []string
	joined  int
	offset  int64
}

type rebuildRun struct {
	client  swarm.FollowerClient
	fetcher Client
	opts    RebuildOptions
	dest    string
	work    string
	root    *os.Root
	sources map[string]*rebuildSource
	claimed map[claimKey][]os.FileInfo
	result  RebuildResult
}

type claimKey struct {
	size     int64
	modified int64
}

// Rebuild restores every file of the feed at address into
// dest/<collection>/<original path>. Within a collection the later add entry
// wins. Retired, deleted and voided datasets are not restored.
//
// Every dataset's manifest is checked against its dataset ID from the verified
// index, and every file against its SHA-256. A failed file or dataset does not
// stop the others. A file that is already present with the right hash is
// skipped, so running it again finishes an earlier rebuild.
//
// ponytail: every manifest is held in memory at once to resolve "later wins",
// as the feed form of retrieve does with catalogs. Resolve one collection at a
// time if a feed outgrows that.
func Rebuild(ctx context.Context, client swarm.FollowerClient, address, dest string, opts RebuildOptions) (RebuildResult, error) {
	switch {
	case opts.Offline && opts.From == "":
		return RebuildResult{}, errors.New("rebuild: an offline rebuild needs a source folder")
	case !opts.Offline && client == nil:
		return RebuildResult{}, errors.New("rebuild: nil swarm client")
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.StallTimeout == 0 {
		opts.StallTimeout = DefaultStallTimeout
	}
	if opts.From != "" {
		if err := CheckSourceFolder(opts.From, dest); err != nil {
			return RebuildResult{}, err
		}
	}
	dest, work, err := prepareFolders(dest, opts.WorkDir)
	if err != nil {
		return RebuildResult{}, err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return RebuildResult{}, fmt.Errorf("rebuild: open destination: %w", err)
	}
	defer root.Close()

	r := &rebuildRun{
		client:  client,
		fetcher: stallClient{Client: client, timeout: opts.StallTimeout},
		opts:    opts,
		dest:    dest,
		work:    work,
		root:    root,
		sources: make(map[string]*rebuildSource),
		claimed: make(map[claimKey][]os.FileInfo),
	}
	var log index.Log
	if opts.Offline {
		log, err = folderLog(address, opts.From)
	} else {
		log, err = fetchFeedLog(ctx, client, address, work, FeedOptions{Options: Options{Stderr: opts.Stderr}, AcceptClass: opts.AcceptClass})
	}
	if err != nil {
		return r.result, err
	}
	state := log.State()
	rows, err := rebuildRows(state, opts.Collections)
	if err != nil || len(rows) == 0 {
		return r.result, err
	}
	files, err := r.resolve(ctx, state, rows)
	if err != nil {
		return r.result, err
	}
	err = r.restore(ctx, rows, files)
	return r.result, err
}

// rebuildRows returns the datasets a rebuild restores, in log order.
func rebuildRows(state index.LogState, collections []string) ([]index.Dataset, error) {
	found := make(map[string]bool)
	var rows []index.Dataset
	for _, row := range state.Datasets {
		if row.Status != index.StatusListed || row.Collection == catalog.Collection {
			continue
		}
		if len(collections) == 0 || slices.Contains(collections, row.Collection) {
			found[row.Collection] = true
			rows = append(rows, row)
		}
	}
	for _, name := range collections {
		if !found[name] {
			return nil, fmt.Errorf("%w %q", ErrNoCollection, name)
		}
	}
	return rows, nil
}

// folderLog verifies an index already in the source folder from the feed
// address. It looks where a client keeps its current index, then for the
// payload folder of a stock BitTorrent client, named index or by its torrent
// name.
func folderLog(address, from string) (index.Log, error) {
	parsed, err := keys.ParseFeedAddress(address)
	if err != nil {
		return index.Log{}, fmt.Errorf("rebuild: feed address: %w", err)
	}
	dirs := []string{filepath.Join(from, "index"), filepath.Join(from, "trumpet-index-"+parsed.RootStatementID())}
	versions := filepath.Join(from, "feeds", parsed.String(), "index")
	if pointer, err := readPointer(filepath.Join(versions, "current")); err == nil {
		// The pointer only says where to look; the index is verified below.
		if lines := strings.Split(string(pointer), "\n"); len(lines) > 1 && dataset.ValidDatasetID(lines[1]) {
			dirs = slices.Insert(dirs, 0, filepath.Join(versions, lines[1]))
		}
	}
	failure := errors.New("the --from folder holds no index of it")
	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		verified, err := index.VerifyDirectory(parsed, dir, time.Now())
		switch {
		case err != nil:
			failure = err
		case verified.KeySet.Forked:
			failure = follow.ErrForkedKeyHistory
		case !verified.KeySet.HasFeedKey():
			failure = feed.ErrNoFeedKeyNamed
		default:
			return verified.Log, nil
		}
	}
	return index.Log{}, fmt.Errorf("%w: %w", ErrUnverifiedFeed, failure)
}

func readPointer(path string) ([]byte, error) {
	file, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, 1024))
}

// resolve reads every dataset's own manifest and returns the winning version
// of every path. The feed's catalogs are read only when a dataset cannot be:
// they then name the files it holds, so those are reported as missing instead
// of an older version being restored in their place.
func (r *rebuildRun) resolve(ctx context.Context, state index.LogState, rows []index.Dataset) ([]catalog.SearchResult, error) {
	var listings []catalog.Catalog
	unread := make(map[string]bool)
	for _, row := range rows {
		source, manifest, wholes := r.open(ctx, row)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.sources[row.DatasetID] = source
		if source.err != nil {
			unread[row.DatasetID] = true
			continue
		}
		hashes := make(map[string]string, len(manifest))
		for _, line := range manifest {
			if hash, exists := hashes[line.Path]; exists && hash != line.Hash {
				// The search below leaves such a path out of this dataset.
				r.problem("%s/%s: dataset %s gives two hashes for it", row.Collection, line.Path, row.DatasetID)
			}
			hashes[line.Path] = line.Hash
		}
		listings = append(listings, ownListing(row, manifest, wholes))
	}
	if len(unread) != 0 {
		catalogs, err := r.catalogs(ctx, state)
		if err != nil {
			return nil, err
		}
		covered := coveredDatasets(catalogs)
		listings = append(listings, onlyDatasets(catalogs, unread)...)
		for _, row := range rows {
			if unread[row.DatasetID] && !covered[row.DatasetID] {
				r.problem("dataset %s (%s) could not be read, so its files are missing and a later version of another file may be too: %v", row.Name, row.DatasetID, r.sources[row.DatasetID].err)
			}
		}
	}
	return catalog.Search(listings, rows, regexp.MustCompile(""))
}

// onlyDatasets drops the catalog copies of every dataset not in ids. A copy
// that is incomplete, because the dataset's wholes file is in a catalog that
// cannot be read, is kept: its part names still show that a newer version
// exists, so an older one is not restored.
func onlyDatasets(catalogs []catalog.Catalog, ids map[string]bool) []catalog.Catalog {
	for i := range catalogs {
		catalogs[i].Datasets = slices.DeleteFunc(catalogs[i].Datasets, func(d catalog.Dataset) bool { return !ids[d.DatasetID] })
	}
	return catalogs
}

// open finds one dataset in the source folder or the swarm and reads its
// manifest and wholes file. The downloaded copies are erased again, so many
// small manifests do not add up on disk.
func (r *rebuildRun) open(ctx context.Context, row index.Dataset) (source *rebuildSource, manifest, wholes []dataset.Entry) {
	source = &rebuildSource{}
	source.id, source.err = dataset.ParseDatasetID(row.DatasetID)
	if source.err != nil {
		return source, nil, nil
	}
	if r.opts.From != "" {
		manifest, wholes = r.openLocal(ctx, source, row.Name)
		if source.err == nil || r.opts.Offline {
			return source, manifest, wholes
		}
		fmt.Fprintf(r.opts.Stderr, "dataset %s (%s) is fetched from the swarm: %s\n", row.Name, source.id, printable(source.err.Error()))
	}
	source.dir = filepath.Join(r.work, "datasets", source.id.String())
	source.sizes, source.err = readSizes(ctx, r.fetcher, source.id)
	if source.err == nil {
		manifest, wholes, source.err = readListing(ctx, r.fetcher, source.id, source.dir, source.sizes)
		r.release(source)
	}
	return source, manifest, wholes
}

// openLocal looks for a dataset folder named by dataset ID, as a client names
// it, or by torrent name, as a stock BitTorrent client does. It rebuilds the
// torrent from the files the manifest names, so a copy counts only when it is
// complete and hashes to the dataset ID. Extra files are ignored.
func (r *rebuildRun) openLocal(ctx context.Context, source *rebuildSource, name string) (manifest, wholes []dataset.Entry) {
	source.err = errNotInFolder
	for _, folder := range []string{r.opts.From, filepath.Join(r.opts.From, "datasets")} {
		for _, base := range []string{source.id.String(), name} {
			dir := filepath.Join(folder, base)
			if _, err := os.Stat(filepath.Join(dir, "manifest")); err != nil {
				continue
			}
			manifest, wholes, source.sizes, source.err = readFolder(ctx, dir, name, source.id)
			if source.err == nil {
				source.dir, source.local = dir, true
				return manifest, wholes
			}
			source.err = fmt.Errorf("the copy in %s cannot be used: %w", dir, source.err)
		}
	}
	return nil, nil
}

func readFolder(ctx context.Context, dir, name string, id dataset.DatasetID) (manifest, wholes []dataset.Entry, sizes map[string]int64, err error) {
	manifest, err = readManifestFile(filepath.Join(dir, "manifest"))
	if err != nil {
		return nil, nil, nil, err
	}
	files := []string{"manifest"}
	hasPart := false
	for _, line := range manifest {
		files = append(files, storedPath(line.Hash))
		hasPart = hasPart || dataset.HasPartSuffix(line.Path)
	}
	// Only a dataset that holds a part has a wholes file. In any other one a
	// file of that name is an extra file.
	if hasPart {
		if wholes, err = readWholesFile(filepath.Join(dir, "wholes")); err != nil {
			return nil, nil, nil, err
		}
		files = append(files, "wholes")
	}
	slices.Sort(files)
	torrent, err := swarm.BuildOrderedTorrent(ctx, dir, name, swarm.DefaultPieceLength, slices.Compact(files))
	if err != nil {
		return nil, nil, nil, err
	}
	sizes, err = storedSizes(torrent.Metadata, id)
	return manifest, wholes, sizes, err
}

// catalogs reads the feed's listed catalogs. One that cannot be read is left
// out.
func (r *rebuildRun) catalogs(ctx context.Context, state index.LogState) ([]catalog.Catalog, error) {
	var catalogs []catalog.Catalog
	for _, row := range state.Datasets {
		if row.Collection != catalog.Collection || row.Status != index.StatusListed {
			continue
		}
		source := &rebuildSource{}
		if source.id, source.err = dataset.ParseDatasetID(row.DatasetID); source.err != nil {
			continue
		}
		var read catalog.Catalog
		err := errNotInFolder
		if r.opts.From != "" {
			r.openLocal(ctx, source, row.Name)
			if err = source.err; err == nil {
				read, err = catalog.Read(source.dir, state)
			}
		}
		if err != nil && !r.opts.Offline {
			run := &feedRun{client: r.fetcher, work: r.work}
			read, err = run.readCatalog(ctx, row.DatasetID, state)
			source.dir, source.local = run.datasetDir(source.id), false
			r.release(source)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			catalogs = append(catalogs, read)
		}
	}
	return catalogs, nil
}

// release drops a downloaded dataset from the client and erases it from the
// work directory.
func (r *rebuildRun) release(source *rebuildSource) {
	if source.local {
		return
	}
	_ = r.client.Release(source.id.InfoHash(), source.dir)
	if rel, err := filepath.Rel(r.dest, source.dir); err == nil {
		_ = r.root.RemoveAll(rel)
	}
}

// restore writes the winning files one dataset at a time, then joins the split
// files whose parts are all present.
func (r *rebuildRun) restore(ctx context.Context, rows []index.Dataset, found []catalog.SearchResult) error {
	files := make(map[string][]rebuildFile)
	var splits []*rebuildSplit
	for _, match := range found {
		if !match.Split {
			files[match.DatasetID] = append(files[match.DatasetID], rebuildFile{
				path: match.FullPath, hash: match.Hash, size: r.size(match.DatasetID, match.Hash),
			})
			continue
		}
		split, err := r.planSplit(ctx, match)
		if err != nil {
			return err
		}
		if split == nil {
			continue
		}
		splits = append(splits, split)
		for i, part := range split.parts {
			if part.number > split.joined {
				id := match.Parts[i].Dataset
				files[id] = append(files[id], part)
			}
		}
	}

	for i, row := range rows {
		if len(files[row.DatasetID]) == 0 {
			continue
		}
		fmt.Fprintf(r.opts.Stderr, "dataset %s (%d of %d): %d file(s)\n", row.Name, i+1, len(rows), len(files[row.DatasetID]))
		if err := r.restoreDataset(ctx, r.sources[row.DatasetID], files[row.DatasetID]); err != nil {
			return err
		}
	}

	for _, split := range splits {
		if len(split.missing) != 0 {
			r.problem("%s: not joined; any part that is present is kept under its part name: %s", split.path, strings.Join(split.missing, "; "))
			continue
		}
		err := r.join(ctx, split)
		if stop := stopError(ctx, err); stop != nil {
			return stop
		}
		if err != nil {
			r.problem("%s: not joined: %v", split.path, err)
			continue
		}
		r.result.Restored = append(r.result.Restored, split.path)
	}
	return nil
}

// restoreDataset writes the files of one dataset that are not there yet. It
// downloads only the stored files it needs, and erases them afterwards.
func (r *rebuildRun) restoreDataset(ctx context.Context, source *rebuildSource, files []rebuildFile) error {
	var needed []rebuildFile
	var stored []string
	for _, file := range files {
		needs, err := r.needs(ctx, file)
		if err != nil {
			return err
		}
		switch {
		case !needs:
		case source.err != nil:
			r.missing(file, sourceError(file.number, file.total(), source.id.String(), source.err))
		case file.size < 0:
			r.missing(file, sourceError(file.number, file.total(), source.id.String(), fmt.Errorf("its torrent has no stored file %s", storedPath(file.hash))))
		default:
			needed = append(needed, file)
			stored = append(stored, storedPath(file.hash))
		}
	}
	if len(needed) == 0 {
		return nil
	}

	var fetchErr error
	if !source.local {
		defer r.release(source)
		slices.Sort(stored)
		fetchErr = r.fetcher.Fetch(ctx, source.id.InfoHash(), source.dir, slices.Compact(stored), nil)
		if stop := stopError(ctx, fetchErr); stop != nil {
			return stop
		}
	}
	for _, file := range needed {
		// After a failed download the files that did arrive are still good:
		// each is checked against its hash.
		final, err := r.output(file.path, file.hash)
		if err == nil {
			final.sources = []string{storedPath(file.hash)}
			err = writeOne(r.root, source.dir, r.work, final, r.opts.Overwrite)
		}
		if stop := stopError(ctx, err); stop != nil {
			return stop
		}
		if err != nil {
			if fetchErr != nil {
				err = fmt.Errorf("fetch files: %w", fetchErr)
			}
			r.missing(file, sourceError(file.number, file.total(), source.id.String(), err))
			continue
		}
		r.claim(final.rel)
		if file.split == nil {
			r.result.Restored = append(r.result.Restored, file.path)
		} else if file.number == 1 {
			file.split.joined, file.split.offset = 1, file.size
		}
	}
	return nil
}

// needs reports whether file has to be written. It counts a file that is
// already there, and records a problem for one that must be left alone. Its
// error stops the rebuild.
func (r *rebuildRun) needs(ctx context.Context, file rebuildFile) (bool, error) {
	final, err := r.output(file.path, file.hash)
	if err != nil {
		r.missing(file, err)
		return false, nil
	}
	info, err := r.root.Lstat(final.rel)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		r.missing(file, err)
		return false, nil
	}
	if r.isClaimed(info) {
		// Two names that this filesystem treats as one, such as A.txt and
		// a.txt. Overwriting would lose the first file.
		r.missing(file, errors.New("this filesystem gives it the same name as another file of the feed"))
		return false, nil
	}
	same := false
	if info.Mode().IsRegular() && (file.size < 0 || file.size == info.Size()) {
		actual, err := r.hashFile(ctx, final.rel)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil {
			r.missing(file, err)
			return false, nil
		}
		same = actual == file.hash
	}
	switch {
	case same:
		r.claim(final.rel)
		if file.split == nil {
			r.result.Present++
		} else if file.number == 1 {
			file.split.joined, file.split.offset = 1, info.Size()
		}
		return false, nil
	case info.IsDir():
		r.missing(file, errors.New("a folder has its name"))
		return false, nil
	case !r.opts.Overwrite:
		r.missing(file, errors.New("the existing file has different content and was kept; --overwrite replaces it"))
		return false, nil
	}
	return true, nil
}

// planSplit returns the work left for one split file, or nil when there is
// none.
func (r *rebuildRun) planSplit(ctx context.Context, match catalog.SearchResult) (*rebuildSplit, error) {
	needs, err := r.needs(ctx, rebuildFile{path: match.FullPath, hash: match.WholeHash, size: -1})
	if err != nil || !needs {
		return nil, err
	}
	split := &rebuildSplit{path: match.FullPath, hash: match.WholeHash}
	if match.Missing {
		split.missing = append(split.missing, missingParts(match.Parts).Error())
	}
	if match.WholeHash == "" {
		split.missing = append(split.missing, "no wholes line gives the hash of the full file")
	}
	for _, part := range match.Parts {
		split.parts = append(split.parts, rebuildFile{
			path:   match.Collection + "/" + part.Path,
			hash:   part.Hash,
			size:   r.size(part.Dataset, part.Hash),
			split:  split,
			number: part.Number,
		})
	}
	return split, r.findJoined(ctx, split)
}

// findJoined looks for a join that an earlier run did not finish: the first
// part's file with later parts already appended to it.
func (r *rebuildRun) findJoined(ctx context.Context, split *rebuildSplit) error {
	if len(split.parts) == 0 || split.parts[0].number != 1 {
		return nil
	}
	final, err := r.output(split.parts[0].path, "")
	if err != nil {
		return nil // reported when the part is restored
	}
	if info, err := r.root.Lstat(final.rel); err != nil || !info.Mode().IsRegular() || r.isClaimed(info) {
		return nil
	}
	file, err := r.root.Open(final.rel)
	if err != nil {
		return nil
	}
	defer file.Close()
	for i, part := range split.parts {
		if part.number != i+1 || part.size < 0 {
			break
		}
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, file}, part.size))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || n != part.size || hex.EncodeToString(hash.Sum(nil)) != part.hash {
			break
		}
		split.joined++
		split.offset += n
	}
	if split.joined != 0 {
		r.claim(final.rel)
	}
	return nil
}

// join turns the parts on disk into the original file. It first checks the
// whole-file hash over the parts and changes nothing when that fails. It then
// appends each part to the first part's file and removes it, so a join needs
// room for one more part rather than for a second copy of the file, and at last
// gives the first part's file the original name. Stopped at any point, it
// leaves files that findJoined recognises.
func (r *rebuildRun) join(ctx context.Context, split *rebuildSplit) error {
	names := make([]string, len(split.parts))
	for i, part := range split.parts {
		final, err := r.output(part.path, part.hash)
		if err != nil {
			return err
		}
		names[i] = final.rel
	}
	final, err := r.output(split.path, split.hash)
	if err != nil {
		return err
	}
	first, err := r.root.OpenFile(names[0], os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer first.Close()

	whole := sha256.New()
	if _, err := io.Copy(whole, contextReader{ctx, io.NewSectionReader(first, 0, split.offset)}); err != nil {
		return err
	}
	for _, name := range names[split.joined:] {
		if _, err := r.copyFile(ctx, whole, name); err != nil {
			return err
		}
	}
	if actual := hex.EncodeToString(whole.Sum(nil)); actual != split.hash {
		return fmt.Errorf("%w: the parts join to %s, want %s; they are kept under their part names", ErrHashMismatch, actual, split.hash)
	}

	// A killed run may have appended bytes that are not on disk yet.
	if err := first.Sync(); err != nil {
		return err
	}
	// A run that was killed between appending a part and removing it leaves
	// that part behind. Remove it only if it is that part.
	for i, name := range names[1:split.joined] {
		if actual, err := r.hashFile(ctx, name); err == nil && actual == split.parts[i+1].hash {
			_ = r.root.Remove(name)
		}
	}
	for i := split.joined; i < len(names); i++ {
		if err := r.appendPart(ctx, first, split.offset, names[i], split.parts[i].hash); err != nil {
			return err
		}
		info, err := first.Stat()
		if err != nil {
			return err
		}
		split.joined, split.offset = i+1, info.Size()
	}
	// Bytes after the last part are what a killed run had appended.
	if err := first.Truncate(split.offset); err != nil {
		return err
	}
	if err := first.Sync(); err != nil {
		return err
	}
	if err := first.Close(); err != nil {
		return err
	}
	info, err := r.root.Lstat(final.rel)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || !r.opts.Overwrite || r.isClaimed(info)) {
		return fmt.Errorf("%w: %s", ErrOutputExists, split.path)
	}
	if err := r.root.Rename(names[0], final.rel); err != nil {
		return err
	}
	r.claim(final.rel)
	return nil
}

// appendPart writes one part at offset of first and removes the part's own
// file once the bytes are on disk. On failure first is cut back to offset.
func (r *rebuildRun) appendPart(ctx context.Context, first *os.File, offset int64, name, want string) (err error) {
	defer func() {
		if err != nil {
			_ = first.Truncate(offset)
		}
	}()
	if err := first.Truncate(offset); err != nil {
		return err
	}
	if _, err := first.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := r.copyFile(ctx, io.MultiWriter(first, hash), name); err != nil {
		return err
	}
	if actual := hex.EncodeToString(hash.Sum(nil)); actual != want {
		return fmt.Errorf("%w: %s: got %s, want %s", ErrHashMismatch, name, actual, want)
	}
	if err := first.Sync(); err != nil {
		return err
	}
	return r.root.Remove(name)
}

func (r *rebuildRun) copyFile(ctx context.Context, target io.Writer, rel string) (int64, error) {
	file, err := r.root.Open(rel)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	return io.Copy(target, contextReader{ctx, file})
}

func (r *rebuildRun) hashFile(ctx context.Context, rel string) (string, error) {
	hash := sha256.New()
	if _, err := r.copyFile(ctx, hash, rel); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// output applies the path safety rules to one output path.
func (r *rebuildRun) output(path, hash string) (finalFile, error) {
	finals, err := planOutputs(r.dest, []plannedFile{{path: path, hash: hash}})
	if err != nil {
		return finalFile{}, err
	}
	return finals[0], nil
}

func (r *rebuildRun) size(id, hash string) int64 {
	if size, ok := r.sources[id].sizes[storedPath(hash)]; ok {
		return size
	}
	return -1
}

func (f rebuildFile) total() int {
	if f.split == nil {
		return 1
	}
	_, _, total, _ := dataset.ParsePartPath(f.path)
	return total
}

// missing records that file is not in place. A split file gets one problem for
// all its parts.
func (r *rebuildRun) missing(file rebuildFile, err error) {
	if file.split != nil {
		file.split.missing = append(file.split.missing, fmt.Sprintf("%s: %v", file.path, err))
		return
	}
	r.problem("%s: %v", file.path, err)
}

func (r *rebuildRun) problem(format string, args ...any) {
	r.result.Problems = append(r.result.Problems, fmt.Sprintf(format, args...))
}

// claim remembers a file this run has put or found in place, so that a second
// path the filesystem maps to the same file is noticed.
func (r *rebuildRun) claim(rel string) {
	if info, err := r.root.Lstat(rel); err == nil {
		key := claimKey{info.Size(), info.ModTime().UnixNano()}
		r.claimed[key] = append(r.claimed[key], info)
	}
}

func (r *rebuildRun) isClaimed(info os.FileInfo) bool {
	return slices.ContainsFunc(r.claimed[claimKey{info.Size(), info.ModTime().UnixNano()}], func(other os.FileInfo) bool {
		return os.SameFile(info, other)
	})
}

// stopError returns the error that ends the whole rebuild: an interrupt, or a
// full disk, after which every other file would fail too.
func stopError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, syscall.ENOSPC) {
		return fmt.Errorf("rebuild: the disk is full; free some space and run the same command again: %w", err)
	}
	return nil
}

// contextReader stops a long local copy when the context ends.
type contextReader struct {
	ctx context.Context
	io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.Reader.Read(p)
}

// CheckSourceFolder refuses a source folder that contains the destination or
// is inside it. It changes nothing, so a caller can run it before it creates
// the destination.
func CheckSourceFolder(from, dest string) error {
	source, err := filepath.Abs(from)
	if err == nil {
		source, err = filepath.EvalSymlinks(source)
	}
	if err != nil {
		return fmt.Errorf("rebuild: --from folder: %w", err)
	}
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		return fmt.Errorf("rebuild: --from %s is not a folder", from)
	}
	target, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("rebuild: destination path: %w", err)
	}
	// Resolve links in the part of the destination that exists.
	rest := ""
	for {
		resolved, err := filepath.EvalSymlinks(target)
		if err == nil {
			target = filepath.Join(resolved, rest)
			break
		}
		if parent := filepath.Dir(target); errors.Is(err, os.ErrNotExist) && parent != target {
			target, rest = parent, filepath.Join(filepath.Base(target), rest)
			continue
		}
		return fmt.Errorf("rebuild: destination path: %w", err)
	}
	if holds(source, target) || holds(target, source) {
		return fmt.Errorf("%w: %s and %s", ErrSourceOverlap, from, dest)
	}
	return nil
}

// holds reports whether path is folder or below it. It compares file identity,
// so another spelling of a name on a case-insensitive filesystem counts.
func holds(folder, path string) bool {
	want, err := os.Stat(folder)
	if err != nil {
		return false
	}
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(info, want) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

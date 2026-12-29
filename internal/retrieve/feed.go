package retrieve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

// DefaultStallTimeout is how long one dataset download may go without
// receiving a byte before that dataset counts as unavailable.
const DefaultStallTimeout = 5 * time.Minute

var (
	// ErrUnverifiedFeed means no index could be fetched and verified from the
	// feed address. No dataset has been contacted.
	ErrUnverifiedFeed = errors.New("retrieve: the feed could not be verified")
	// ErrClassRefused means the feed's class is not open and AcceptClass does
	// not name it. No dataset has been contacted.
	ErrClassRefused = errors.New("retrieve: feed class refused")
	// ErrStalled means no holder sent anything for the stall timeout.
	ErrStalled = errors.New("no holder sent any data in time")
)

// FeedOptions controls one retrieve from a feed. Pattern is matched against
// <collection>/<original path>.
type FeedOptions struct {
	Options
	// Collection limits the search to one collection when it is not empty.
	Collection string
	// AcceptClass must equal the feed's class when that class is not open.
	AcceptClass string
	// StallTimeout replaces DefaultStallTimeout when it is not zero.
	StallTimeout time.Duration
}

// FeedMatch is one matching file. Size is -1 when a dataset that holds it
// could not be reached. Datasets has one ID, or one per part in part order.
type FeedMatch struct {
	Collection string
	Path       string
	Size       int64
	Datasets   []string
}

// FeedResult describes a retrieve from a feed. Written holds the paths written
// below the destination, as <collection>/<original path>. Problems has one
// line for every match that was not written and every dataset that could not
// be searched; the retrieve is complete only when it is empty.
type FeedResult struct {
	Matches  []FeedMatch
	Written  []string
	Problems []string
}

// feedDataset is what this run has learnt about one dataset. A failure is
// remembered, so an unreachable dataset costs one timeout.
type feedDataset struct {
	dir      string
	sizes    map[string]int64
	manifest []dataset.Entry
	lines    map[dataset.Entry]bool
	wholes   []dataset.Entry
	err      error
}

type feedRun struct {
	client   Client
	opts     FeedOptions
	work     string
	datasets map[string]*feedDataset
	result   FeedResult
}

// feedPlan is one output and the dataset behind each of its sources.
type feedPlan struct {
	plannedFile
	datasets []string
}

// RetrieveFeed fetches matching files from anywhere in the feed at address
// into dest/<collection>/<original path>. The client's data directory must
// contain opts.WorkDir, which the caller removes after closing the client.
//
// The catalogs only say where to look. Every dataset is checked against its
// ID from the verified index, every match against that dataset's own manifest
// and wholes file, and every output against its SHA-256.
func RetrieveFeed(ctx context.Context, client swarm.FollowerClient, address, dest string, opts FeedOptions) (FeedResult, error) {
	if client == nil {
		return FeedResult{}, errors.New("retrieve: nil swarm client")
	}
	if opts.Pattern == nil {
		return FeedResult{}, errors.New("retrieve: nil path regular expression")
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.StallTimeout == 0 {
		opts.StallTimeout = DefaultStallTimeout
	}
	dest, work, err := prepareFolders(dest, opts.WorkDir)
	if err != nil {
		return FeedResult{}, err
	}

	log, err := fetchFeedLog(ctx, client, address, work, opts)
	if err != nil {
		return FeedResult{}, err
	}
	run := &feedRun{
		client:   stallClient{Client: client, timeout: opts.StallTimeout},
		opts:     opts,
		work:     work,
		datasets: make(map[string]*feedDataset),
	}
	found, err := run.search(ctx, log.State())
	if err != nil {
		return run.result, err
	}
	if len(found) == 0 {
		if len(run.result.Problems) != 0 {
			// The search was incomplete, so "no match" is not known.
			return run.result, nil
		}
		return run.result, ErrNoMatch
	}
	plans, err := run.plan(ctx, found)
	if err != nil || opts.List || len(plans) == 0 {
		return run.result, err
	}
	return run.result, run.write(ctx, dest, plans)
}

// fetchFeedLog verifies the feed's current index from its address, shows the
// class and content policy, and applies the class gate. The one-shot check
// needs a data directory for its scratch files and first-seen times; it is a
// throwaway one inside the work directory.
func fetchFeedLog(ctx context.Context, client swarm.FollowerClient, address, work string, opts FeedOptions) (index.Log, error) {
	scratch, err := store.Open(filepath.Join(work, "state"))
	if err != nil {
		return index.Log{}, fmt.Errorf("retrieve: open temporary data directory: %w", err)
	}
	defer scratch.Close()
	feed, err := follow.OneShot(ctx, follow.Options{Address: address, Client: client, Store: scratch}, filepath.Join(work, "index"))
	if ctx.Err() != nil {
		return index.Log{}, ctx.Err()
	}
	if err != nil {
		return index.Log{}, fmt.Errorf("%w: %w", ErrUnverifiedFeed, err)
	}
	class := feed.Root.Class
	fmt.Fprintf(opts.Stderr, "feed class: %s\ncontent policy:\n%s\n", class, printable(string(feed.Verification.PolicyText)))
	if class != "open" && opts.AcceptClass != class {
		return index.Log{}, fmt.Errorf("%w: the class is %q, not \"open\"; retrieving makes this machine a peer in the feed's swarms; pass --accept-class %s to accept it", ErrClassRefused, class, class)
	}
	return feed.Log, nil
}

// printable drops control characters, so text from a feed cannot drive the
// terminal it is shown on.
func printable(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text))
}

// search fetches the feed's listed catalogs and returns the matching paths,
// each with the dataset that wins under "later wins". Listed and retired
// datasets are searched: holders keep seeding a retired dataset. Deleted and
// voided ones are not.
func (r *feedRun) search(ctx context.Context, state index.LogState) ([]catalog.SearchResult, error) {
	var usable []index.Dataset
	var catalogs []catalog.Catalog
	for _, row := range state.Datasets {
		if row.Collection == catalog.Collection {
			if row.Status != index.StatusListed {
				continue
			}
			read, err := r.readCatalog(ctx, row.DatasetID, state)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				fmt.Fprintf(r.opts.Stderr, "catalog %s (%s) cannot be used, so its datasets' own manifests are read instead: %s\n", row.Name, row.DatasetID, printable(err.Error()))
				continue
			}
			catalogs = append(catalogs, read)
			continue
		}
		if r.opts.Collection != "" && row.Collection != r.opts.Collection {
			continue
		}
		if row.Status == index.StatusListed || row.Status == index.StatusRetired {
			usable = append(usable, row)
		}
	}
	if len(usable) == 0 {
		// Search treats an empty log order as "no order given" and would
		// return paths from deleted datasets.
		return nil, nil
	}

	covered := coveredDatasets(catalogs)
	for i := range catalogs {
		catalogs[i].Datasets = slices.DeleteFunc(catalogs[i].Datasets, func(d catalog.Dataset) bool { return !covered[d.DatasetID] })
	}
	// Read the manifest of every dataset no catalog covers. `publish` puts
	// catalogs in the same index version as their data, so this handles an
	// add entry signed without one, and a catalog that has been retired,
	// deleted or voided, is damaged, or has no holder.
	for _, row := range usable {
		if covered[row.DatasetID] {
			continue
		}
		read, err := r.dataset(ctx, row.DatasetID, true)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			r.problem("dataset %s (%s) could not be searched, so a match or a later version in it may be missing: %v", row.Name, row.DatasetID, err)
			continue
		}
		catalogs = append(catalogs, ownListing(row, read.manifest, read.wholes))
	}
	return catalog.Search(catalogs, usable, r.opts.Pattern)
}

// ownListing gives a dataset's own manifest and wholes file the form of a
// catalog, so it can be searched.
func ownListing(row index.Dataset, manifest, wholes []dataset.Entry) catalog.Catalog {
	return catalog.Catalog{Segment: row.AddSegment, Datasets: []catalog.Dataset{{
		DatasetID:  row.DatasetID,
		Name:       row.Name,
		Collection: row.Collection,
		Manifest:   manifest,
		Wholes:     wholes,
	}}}
}

// readCatalog fetches one whole catalog and joins it to the log's dataset IDs.
func (r *feedRun) readCatalog(ctx context.Context, idText string, state index.LogState) (catalog.Catalog, error) {
	id, err := dataset.ParseDatasetID(idText)
	if err != nil {
		return catalog.Catalog{}, err
	}
	if _, err := readSizes(ctx, r.client, id); err != nil {
		return catalog.Catalog{}, err
	}
	dir := r.datasetDir(id)
	if err := r.client.Fetch(ctx, id.InfoHash(), dir, nil, nil); err != nil {
		return catalog.Catalog{}, err
	}
	return catalog.Read(dir, state)
}

// coveredDatasets returns the IDs whose manifest is in the catalogs, together
// with the wholes copy when the manifest names a part. The two copies may be
// in different catalogs.
func coveredDatasets(catalogs []catalog.Catalog) map[string]bool {
	covered := make(map[string]bool)
	hasWholes := make(map[string]bool)
	needsWholes := make(map[string]bool)
	for _, read := range catalogs {
		for _, d := range read.Datasets {
			if len(d.Manifest) != 0 {
				covered[d.DatasetID] = true
			}
			if len(d.Wholes) != 0 {
				hasWholes[d.DatasetID] = true
			}
			for _, line := range d.Manifest {
				if _, _, _, isPart := dataset.ParsePartPath(line.Path); isPart {
					needsWholes[d.DatasetID] = true
				}
			}
		}
	}
	for id := range needsWholes {
		if !hasWholes[id] {
			delete(covered, id)
		}
	}
	return covered
}

// plan turns matches into outputs. It asks each dataset for its metadata, and
// unless this is --list for its manifest, so a file with a missing part is
// known before any of its data is downloaded.
func (r *feedRun) plan(ctx context.Context, found []catalog.SearchResult) ([]feedPlan, error) {
	var plans []feedPlan
	for _, match := range found {
		plan, err := r.planOne(ctx, match)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			r.problem("%s: %v", match.FullPath, err)
			plan.size = -1
		} else {
			plans = append(plans, plan)
		}
		r.result.Matches = append(r.result.Matches, FeedMatch{
			Collection: match.Collection,
			Path:       match.Path,
			Size:       plan.size,
			Datasets:   plan.datasets,
		})
	}
	return plans, nil
}

func (r *feedRun) planOne(ctx context.Context, match catalog.SearchResult) (feedPlan, error) {
	plan := feedPlan{plannedFile: plannedFile{path: match.FullPath, hash: match.WholeHash}}
	parts := match.Parts
	if !match.Split {
		parts = []dataset.Part{{Dataset: match.DatasetID, Hash: match.Hash, Path: match.Path}}
	}
	for _, part := range parts {
		plan.datasets = append(plan.datasets, part.Dataset)
	}
	if match.Missing {
		return plan, missingParts(parts)
	}
	for _, part := range parts {
		read, err := r.dataset(ctx, part.Dataset, !r.opts.List)
		if err != nil {
			return plan, sourceError(part.Number, len(parts), part.Dataset, err)
		}
		stored := storedPath(part.Hash)
		size, ok := read.sizes[stored]
		if !ok {
			return plan, sourceError(part.Number, len(parts), part.Dataset, fmt.Errorf("its torrent has no stored file %s", stored))
		}
		if !r.opts.List {
			if !read.lines[dataset.Entry{Hash: part.Hash, Path: part.Path}] {
				return plan, sourceError(part.Number, len(parts), part.Dataset, errors.New("its manifest does not have the line the catalog gave"))
			}
			if match.Split && !slices.Contains(read.wholes, dataset.Entry{Hash: match.WholeHash, Path: match.Path}) {
				return plan, sourceError(part.Number, len(parts), part.Dataset, errors.New("its wholes file does not have the line the catalog gave"))
			}
		}
		plan.size += size
		plan.sources = append(plan.sources, "datasets/"+part.Dataset+"/"+stored)
	}
	return plan, nil
}

// missingParts names the parts that no usable dataset in the feed holds.
func missingParts(have []dataset.Part) error {
	if len(have) == 0 {
		return errors.New("every part is missing: no usable dataset in the feed holds one")
	}
	var missing []string
	for number := 1; number <= have[0].Total; number++ {
		if !slices.ContainsFunc(have, func(p dataset.Part) bool { return p.Number == number }) {
			missing = append(missing, fmt.Sprint(number))
		}
	}
	return fmt.Errorf("part %s of %d is missing: no usable dataset in the feed holds it", strings.Join(missing, ", "), have[0].Total)
}

// sourceError names the dataset, and for a split file the part, that a file
// could not be assembled without.
func sourceError(number, total int, id string, err error) error {
	if number == 0 {
		return fmt.Errorf("dataset %s: %w", id, err)
	}
	return fmt.Errorf("part %d of %d is missing: dataset %s: %w", number, total, id, err)
}

// write downloads the stored files the plans need, grouped by dataset, then
// writes and verifies each output. One failed file does not stop the others.
//
// ponytail: datasets are fetched one after another and stay in the work
// directory until the end, so a retrieve needs about twice its output's size
// on disk. Fetch in parallel and drop used parts if that starts to hurt.
func (r *feedRun) write(ctx context.Context, dest string, plans []feedPlan) error {
	files := make([]plannedFile, len(plans))
	for i, plan := range plans {
		files[i] = plan.plannedFile
	}
	finals, err := planOutputs(dest, files)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("retrieve: open destination: %w", err)
	}
	defer root.Close()
	if err := checkExisting(root, finals, r.opts.Overwrite); err != nil {
		return err
	}

	needed := make(map[string][]string)
	asked := make(map[string]bool)
	var order []string
	for _, plan := range plans {
		for i, id := range plan.datasets {
			stored := strings.TrimPrefix(plan.sources[i], "datasets/"+id+"/")
			if needed[id] == nil {
				order = append(order, id)
			}
			if !asked[plan.sources[i]] {
				asked[plan.sources[i]] = true
				needed[id] = append(needed[id], stored)
			}
		}
	}
	for _, idText := range order {
		id, err := dataset.ParseDatasetID(idText)
		if err != nil {
			return err
		}
		read := r.datasets[idText]
		err = r.client.Fetch(ctx, id.InfoHash(), read.dir, needed[idText], nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			read.err = fmt.Errorf("fetch files: %w", err)
		}
	}

	for i, final := range finals {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.writePlan(root, plans[i], final); err != nil {
			r.problem("%s: %v", final.path, err)
			continue
		}
		r.result.Written = append(r.result.Written, final.path)
	}
	return nil
}

func (r *feedRun) writePlan(root *os.Root, plan feedPlan, final finalFile) error {
	for i, id := range plan.datasets {
		if err := r.datasets[id].err; err != nil {
			number := i + 1
			if len(plan.datasets) == 1 {
				number = 0
			}
			return sourceError(number, len(plan.datasets), id, err)
		}
	}
	return writeOne(root, r.work, r.work, final, r.opts.Overwrite)
}

// dataset returns one dataset's stored-file sizes and, with withManifest, its
// own manifest and wholes file.
func (r *feedRun) dataset(ctx context.Context, idText string, withManifest bool) (*feedDataset, error) {
	read := r.datasets[idText]
	if read == nil {
		read = &feedDataset{}
		r.datasets[idText] = read
	}
	if read.err != nil {
		return nil, read.err
	}
	id, err := dataset.ParseDatasetID(idText)
	if err == nil && read.sizes == nil {
		read.dir = r.datasetDir(id)
		read.sizes, err = readSizes(ctx, r.client, id)
	}
	if err == nil && withManifest && read.lines == nil {
		read.manifest, read.wholes, err = readListing(ctx, r.client, id, read.dir, read.sizes)
		read.lines = make(map[dataset.Entry]bool, len(read.manifest))
		for _, line := range read.manifest {
			read.lines[line] = true
		}
	}
	if err != nil {
		read.err = err
		return nil, err
	}
	return read, nil
}

func (r *feedRun) datasetDir(id dataset.DatasetID) string {
	return filepath.Join(r.work, "datasets", id.String())
}

func (r *feedRun) problem(format string, args ...any) {
	r.result.Problems = append(r.result.Problems, fmt.Sprintf(format, args...))
}

// stallClient gives up on a dataset that sends nothing for timeout. Without
// it one dataset with no holder would block the rest of the feed for ever.
type stallClient struct {
	Client
	timeout time.Duration
}

func (c stallClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.timeout, ErrStalled)
	defer cancel()
	torrent, err := c.Client.FetchMetadata(ctx, infoHash)
	return torrent, stallError(ctx, err)
}

func (c stallClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(c.timeout, func() { cancel(ErrStalled) })
	defer timer.Stop()
	var most int64
	err := c.Client.Fetch(ctx, infoHash, dir, files, func(p swarm.FetchProgress) {
		// Only a new high counts: a peer sending data that keeps failing its
		// piece hash is not progress.
		if p.BytesCompleted > most {
			most = p.BytesCompleted
			timer.Reset(c.timeout)
		}
		if progress != nil {
			progress(p)
		}
	})
	return stallError(ctx, err)
}

func stallError(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), ErrStalled) {
		return ErrStalled
	}
	return err
}

// Package retrieve fetches chosen files of one dataset, or of a whole feed,
// under their original names. It does not follow a feed or keep state.
//
// A retrieve from one dataset downloads only the dataset's torrent metadata,
// then its manifest and wholes file, then the stored files that cover the
// matching paths. Every output is written through a root confined to the destination folder and is
// checked against the SHA-256 recorded in the dataset's manifest or wholes
// file. RetrieveFeed finds the datasets through the feed's verified index and
// catalogs first. Rebuild restores every file of a feed.
package retrieve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var (
	// ErrNoMatch means the regular expression matched no original path.
	ErrNoMatch = errors.New("retrieve: no path matches")
	// ErrHashMismatch means a written file did not have the SHA-256 the
	// dataset records for it. The output file is removed.
	ErrHashMismatch = errors.New("retrieve: SHA-256 mismatch")
	// ErrOutputExists means a destination file exists and --overwrite was
	// not given.
	ErrOutputExists = errors.New("retrieve: output file already exists")
	// ErrWorkDir means the temporary work directory is not inside the
	// destination folder.
	ErrWorkDir = errors.New("retrieve: temporary work directory is outside the destination")
)

// Client is the part of the swarm client that retrieve uses. Both
// swarm.Real and swarm.FakeClient implement it.
type Client interface {
	FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error)
	Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error
}

// Options controls one retrieve.
type Options struct {
	// Pattern is matched against each original path. It is unanchored unless
	// the caller anchors it.
	Pattern *regexp.Regexp
	// List prints the matches and downloads no data file.
	List bool
	// Overwrite allows replacing an existing destination file.
	Overwrite bool
	// WorkDir is a temporary directory inside the destination. Fetch writes
	// transient files there; the caller removes it when retrieve returns.
	WorkDir string
	// Stderr receives a feed's class, content policy and catalog problems.
	// Nil discards them. Retrieve, the dataset ID form, writes nothing to it.
	Stderr io.Writer
}

// Match is one path that would be written and its size in bytes.
type Match struct {
	Path string
	Size int64
}

// Result describes a retrieve. Matches is filled for --list and for a
// normal retrieve; Written lists the paths actually written. NeedsFeed lists
// the split files whose other parts are in other datasets. The paths are as
// the manifest has them, so escape them before showing them.
type Result struct {
	Matches   []Match
	Written   []string
	NeedsFeed []string
}

type plannedFile struct {
	path    string
	hash    string
	sources []string
	size    int64
}

type finalFile struct {
	plannedFile
	rel string
}

// Retrieve fetches the dataset named by id into dest. It creates dest when
// missing and never writes outside it. Temporary files are confined to
// opts.WorkDir, which the caller removes.
func Retrieve(ctx context.Context, client Client, id dataset.DatasetID, dest string, opts Options) (Result, error) {
	var result Result
	if client == nil {
		return result, errors.New("retrieve: nil swarm client")
	}
	if opts.Pattern == nil {
		return result, errors.New("retrieve: nil path regular expression")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	destAbs, workAbs, err := prepareFolders(dest, opts.WorkDir)
	if err != nil {
		return result, err
	}
	sizes, err := readSizes(ctx, client, id)
	if err != nil {
		return result, err
	}
	manifestEntries, wholeEntries, err := readListing(ctx, client, id, workAbs, sizes)
	if err != nil {
		return result, err
	}

	plans, needsFeed, err := planFiles(manifestEntries, wholeEntries, sizes, opts.Pattern)
	if err != nil {
		return result, err
	}
	result.NeedsFeed = needsFeed
	if len(plans) == 0 {
		return result, ErrNoMatch
	}
	for _, plan := range plans {
		result.Matches = append(result.Matches, Match{Path: plan.path, Size: plan.size})
	}
	if opts.List {
		return result, nil
	}

	finals, err := planOutputs(destAbs, plans)
	if err != nil {
		return result, err
	}

	root, err := os.OpenRoot(destAbs)
	if err != nil {
		return result, fmt.Errorf("retrieve: open destination: %w", err)
	}
	defer root.Close()

	if err := checkExisting(root, finals, opts.Overwrite); err != nil {
		return result, err
	}

	needed := make(map[string]bool)
	for _, plan := range plans {
		for _, source := range plan.sources {
			needed[source] = true
		}
	}
	stored := make([]string, 0, len(needed))
	for name := range needed {
		stored = append(stored, name)
	}
	sort.Strings(stored)
	if len(stored) != 0 {
		if err := client.Fetch(ctx, id.InfoHash(), workAbs, stored, nil); err != nil {
			return result, fmt.Errorf("retrieve: fetch files: %w", err)
		}
	}

	for _, final := range finals {
		if err := writeOne(root, workAbs, workAbs, final, opts.Overwrite); err != nil {
			return result, err
		}
		result.Written = append(result.Written, final.path)
	}
	return result, nil
}

// prepareFolders creates the destination and the temporary work directory and
// returns both with symbolic links resolved. The work directory must be inside
// the destination.
func prepareFolders(dest, work string) (string, string, error) {
	if dest == "" {
		return "", "", errors.New("retrieve: empty destination folder")
	}
	if work == "" {
		return "", "", errors.New("retrieve: empty temporary work directory")
	}
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return "", "", fmt.Errorf("retrieve: destination path: %w", err)
	}
	workAbs, err := filepath.Abs(work)
	if err != nil {
		return "", "", fmt.Errorf("retrieve: work path: %w", err)
	}
	if !inside(destAbs, workAbs) {
		return "", "", ErrWorkDir
	}
	if err := os.MkdirAll(destAbs, 0o755); err != nil {
		return "", "", fmt.Errorf("retrieve: create destination: %w", err)
	}
	if err := os.MkdirAll(workAbs, 0o755); err != nil {
		return "", "", fmt.Errorf("retrieve: create temporary work directory: %w", err)
	}
	destAbs, err = filepath.EvalSymlinks(destAbs)
	if err != nil {
		return "", "", fmt.Errorf("retrieve: resolve destination: %w", err)
	}
	workAbs, err = filepath.EvalSymlinks(workAbs)
	if err != nil {
		return "", "", fmt.Errorf("retrieve: resolve temporary work directory: %w", err)
	}
	if !inside(destAbs, workAbs) {
		return "", "", ErrWorkDir
	}
	return destAbs, workAbs, nil
}

func inside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// readSizes fetches one dataset's torrent metadata, checks it against the
// dataset ID and returns the size of every stored file.
func readSizes(ctx context.Context, client Client, id dataset.DatasetID) (map[string]int64, error) {
	metadata, err := client.FetchMetadata(ctx, id.InfoHash())
	if err != nil {
		return nil, fmt.Errorf("retrieve: fetch metadata for dataset %s: %w", id, err)
	}
	return storedSizes(metadata.Metadata, id)
}

// storedSizes checks torrent metadata against the dataset ID and returns the
// size of every stored file.
func storedSizes(metadata []byte, id dataset.DatasetID) (map[string]int64, error) {
	if err := dataset.CheckTorrent(metadata, id); err != nil {
		return nil, fmt.Errorf("retrieve: dataset metadata: %w", err)
	}
	info, err := swarm.ReadMetadata(metadata)
	if err != nil {
		return nil, fmt.Errorf("retrieve: read dataset metadata: %w", err)
	}
	if !info.V1 || info.V2 {
		return nil, errors.New("retrieve: dataset torrent is not a BitTorrent v1 torrent")
	}
	if len(info.Files) != len(info.FileSizes) {
		return nil, errors.New("retrieve: dataset metadata has no size for every file")
	}
	sizes := make(map[string]int64, len(info.Files))
	for i, name := range info.Files {
		sizes[name] = info.FileSizes[i]
	}
	return sizes, nil
}

// readListing fetches only a dataset's manifest and, when it has one, its
// wholes file into dir, and parses both with the path safety rules.
func readListing(ctx context.Context, client Client, id dataset.DatasetID, dir string, sizes map[string]int64) (manifest, wholes []dataset.Entry, err error) {
	if _, ok := sizes["manifest"]; !ok {
		return nil, nil, errors.New("retrieve: dataset has no manifest")
	}
	files := []string{"manifest"}
	_, hasWholes := sizes["wholes"]
	if hasWholes {
		files = append(files, "wholes")
	}
	if err := client.Fetch(ctx, id.InfoHash(), dir, files, nil); err != nil {
		return nil, nil, fmt.Errorf("retrieve: fetch manifest: %w", err)
	}
	manifest, err = readManifestFile(filepath.Join(dir, "manifest"))
	if err != nil {
		return nil, nil, err
	}
	if hasWholes {
		wholes, err = readWholesFile(filepath.Join(dir, "wholes"))
		if err != nil {
			return nil, nil, err
		}
	}
	return manifest, wholes, nil
}

// planOutputs resolves every output path inside the destination and refuses
// two outputs that need the same name.
func planOutputs(dest string, plans []plannedFile) ([]finalFile, error) {
	finals := make([]finalFile, 0, len(plans))
	seen := make(map[string]string, len(plans))
	for _, plan := range plans {
		absolute, err := dataset.SafeJoin(dest, plan.path)
		if err != nil {
			return nil, fmt.Errorf("retrieve: unsafe output path %q: %w", plan.path, err)
		}
		rel, err := filepath.Rel(dest, absolute)
		if err != nil {
			return nil, fmt.Errorf("retrieve: output path %q: %w", plan.path, err)
		}
		if previous, exists := seen[rel]; exists {
			return nil, fmt.Errorf("retrieve: %q and %q both write %q", previous, plan.path, rel)
		}
		seen[rel] = plan.path
		finals = append(finals, finalFile{plannedFile: plan, rel: rel})
	}
	return finals, checkOutputCollisions(finals)
}

// readManifestFile parses manifest with the path safety rules. A refusal
// stops the retrieve before any output file is created.
func readManifestFile(path string) ([]dataset.Entry, error) {
	file, err := openRegular(path)
	if err != nil {
		return nil, fmt.Errorf("retrieve: open manifest: %w", err)
	}
	entries, readErr := dataset.ReadManifest(file)
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("retrieve: read manifest: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("retrieve: close manifest: %w", closeErr)
	}
	return entries, nil
}

// openRegular opens a file that must not be a link, device or FIFO. Reading
// one of those could block or never end.
func openRegular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.Open(path)
}

func readWholesFile(path string) ([]dataset.Entry, error) {
	file, err := openRegular(path)
	if err != nil {
		return nil, fmt.Errorf("retrieve: open wholes file: %w", err)
	}
	entries, readErr := dataset.ReadWholes(file)
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("retrieve: read wholes file: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("retrieve: close wholes file: %w", closeErr)
	}
	return entries, nil
}

// planFiles turns manifest and wholes entries into the outputs to write.
// Ordinary paths are matched directly. A split file is matched by its
// original path before .partNNNNofMMMM; a part path also selects that part.
// When every part of a selected split file is present, the output is the
// joined original file.
func planFiles(manifest, wholes []dataset.Entry, sizes map[string]int64, pattern *regexp.Regexp) ([]plannedFile, []string, error) {
	type partGroupKey struct {
		original string
		total    int
	}
	type partEntry struct {
		number int
		path   string
		hash   string
	}
	type partGroup struct {
		original string
		total    int
		parts    map[int]partEntry
	}

	ordinary := make(map[string]string)
	var ordinaryOrder []string
	groups := make(map[partGroupKey]*partGroup)
	for _, entry := range manifest {
		original, number, total, isPart := dataset.ParsePartPath(entry.Path)
		if !isPart {
			if previous, exists := ordinary[entry.Path]; exists {
				if previous != entry.Hash {
					return nil, nil, fmt.Errorf("retrieve: manifest has two hashes for %q", entry.Path)
				}
				continue
			}
			ordinary[entry.Path] = entry.Hash
			ordinaryOrder = append(ordinaryOrder, entry.Path)
			continue
		}
		key := partGroupKey{original: original, total: total}
		group := groups[key]
		if group == nil {
			group = &partGroup{original: original, total: total, parts: make(map[int]partEntry)}
			groups[key] = group
		}
		if previous, exists := group.parts[number]; exists {
			if previous.hash != entry.Hash || previous.path != entry.Path {
				return nil, nil, fmt.Errorf("retrieve: manifest has two versions of part %d of %q", number, original)
			}
			continue
		}
		group.parts[number] = partEntry{number: number, path: entry.Path, hash: entry.Hash}
	}

	wholeHashes := make(map[string]string, len(wholes))
	for _, entry := range wholes {
		if previous, exists := wholeHashes[entry.Path]; exists && previous != entry.Hash {
			return nil, nil, fmt.Errorf("retrieve: wholes file has two hashes for %q", entry.Path)
		}
		wholeHashes[entry.Path] = entry.Hash
	}

	var plans []plannedFile
	needsFeed := make(map[string]bool)
	for _, path := range ordinaryOrder {
		if !pattern.MatchString(path) {
			continue
		}
		hash := ordinary[path]
		stored := storedPath(hash)
		size, ok := sizes[stored]
		if !ok {
			return nil, nil, fmt.Errorf("retrieve: manifest names %q but its stored file %q is not in the torrent", path, stored)
		}
		plans = append(plans, plannedFile{
			path:    path,
			hash:    hash,
			sources: []string{stored},
			size:    size,
		})
	}

	keys := make([]partGroupKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].original != keys[j].original {
			return keys[i].original < keys[j].original
		}
		return keys[i].total < keys[j].total
	})
	for _, key := range keys {
		group := groups[key]
		matchedOriginal := pattern.MatchString(group.original)
		selected := make(map[int]bool)
		for number, part := range group.parts {
			if matchedOriginal || pattern.MatchString(part.path) {
				selected[number] = true
			}
		}
		if len(selected) == 0 {
			continue
		}
		complete := true
		for number := 1; number <= group.total; number++ {
			if _, ok := group.parts[number]; !ok {
				complete = false
				break
			}
		}
		if !complete {
			needsFeed[group.original] = true
			for number := 1; number <= group.total; number++ {
				if !selected[number] {
					continue
				}
				part := group.parts[number]
				stored := storedPath(part.hash)
				size, ok := sizes[stored]
				if !ok {
					return nil, nil, fmt.Errorf("retrieve: manifest names %q but its stored file %q is not in the torrent", part.path, stored)
				}
				plans = append(plans, plannedFile{
					path:    part.path,
					hash:    part.hash,
					sources: []string{stored},
					size:    size,
				})
			}
			continue
		}

		wholeHash := wholeHashes[group.original]
		if wholeHash == "" {
			return nil, nil, fmt.Errorf("retrieve: split file %q has every part but no wholes line", group.original)
		}
		plan := plannedFile{path: group.original, hash: wholeHash}
		for number := 1; number <= group.total; number++ {
			part := group.parts[number]
			stored := storedPath(part.hash)
			size, ok := sizes[stored]
			if !ok {
				return nil, nil, fmt.Errorf("retrieve: manifest names %q but its stored file %q is not in the torrent", part.path, stored)
			}
			plan.sources = append(plan.sources, stored)
			plan.size += size
		}
		plans = append(plans, plan)
	}

	sort.Slice(plans, func(i, j int) bool { return plans[i].path < plans[j].path })
	neededFeed := make([]string, 0, len(needsFeed))
	for original := range needsFeed {
		neededFeed = append(neededFeed, original)
	}
	sort.Strings(neededFeed)
	return plans, neededFeed, nil
}

// storedPath returns the torrent path of a stored data file for hash, as
// fixed by the dataset layout.
func storedPath(hash string) string {
	return hash[:2] + "/" + hash
}

func checkOutputCollisions(files []finalFile) error {
	byPath := make(map[string]string, len(files))
	for _, file := range files {
		byPath[file.rel] = file.path
	}
	for _, file := range files {
		for parent := filepath.Dir(file.rel); parent != "." && parent != string(filepath.Separator); parent = filepath.Dir(parent) {
			if other, exists := byPath[parent]; exists {
				return fmt.Errorf("retrieve: %q is also a folder needed by %q", other, file.path)
			}
		}
	}
	return nil
}

func checkExisting(root *os.Root, files []finalFile, overwrite bool) error {
	for _, file := range files {
		info, err := root.Lstat(file.rel)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("retrieve: inspect destination %q: %w", file.path, err)
		case info.IsDir():
			return fmt.Errorf("retrieve: destination %q is a directory", file.path)
		case !overwrite:
			return fmt.Errorf("%w: %s", ErrOutputExists, file.path)
		}
	}
	return nil
}

// writeOne stages one output in the work directory, verifies its SHA-256,
// then installs it under its original name. The file's sources are relative to
// sourceDir. A failed verification removes the staged file before any
// destination file is touched.
func writeOne(root *os.Root, sourceDir, workDir string, file finalFile, overwrite bool) error {
	stagedName := filepath.Join(workDir, ".retrieve-out")
	stagedRel, err := filepath.Rel(root.Name(), stagedName)
	if err != nil {
		return fmt.Errorf("retrieve: temporary output path for %q: %w", file.path, err)
	}
	staged, err := root.OpenFile(stagedRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("retrieve: create temporary output for %q: %w", file.path, err)
	}
	keep := false
	defer func() {
		_ = staged.Close()
		if !keep {
			_ = root.Remove(stagedRel)
		}
	}()

	hash := sha256.New()
	writer := io.MultiWriter(staged, hash)
	for i, source := range file.sources {
		sourcePath := filepath.Join(sourceDir, filepath.FromSlash(source))
		input, err := os.Open(sourcePath)
		if err != nil {
			return fmt.Errorf("retrieve: open fetched file for %q: %w", file.path, err)
		}
		part := sha256.New()
		target := writer
		if len(file.sources) > 1 {
			target = io.MultiWriter(writer, part)
		}
		_, copyErr := io.Copy(target, input)
		closeErr := input.Close()
		if copyErr != nil {
			return fmt.Errorf("retrieve: assemble %q: %w", file.path, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("retrieve: close fetched file for %q: %w", file.path, closeErr)
		}
		// A stored file is named by its SHA-256, so a bad part is named here
		// rather than only failing the whole-file check below. That check is
		// enough for a file with one source.
		if actual, want := hex.EncodeToString(part.Sum(nil)), path.Base(source); len(file.sources) > 1 && actual != want {
			return fmt.Errorf("%w: %s: stored file %d of %d: got %s, want %s", ErrHashMismatch, file.path, i+1, len(file.sources), actual, want)
		}
	}
	if err := staged.Close(); err != nil {
		return fmt.Errorf("retrieve: close temporary output for %q: %w", file.path, err)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != file.hash {
		return fmt.Errorf("%w: %s: got %s, want %s", ErrHashMismatch, file.path, actual, file.hash)
	}

	if err := root.MkdirAll(filepath.Dir(file.rel), 0o755); err != nil {
		return fmt.Errorf("retrieve: create output folder for %q: %w", file.path, err)
	}
	if overwrite {
		if _, err := root.Lstat(file.rel); err == nil {
			if err := root.Remove(file.rel); err != nil {
				return fmt.Errorf("retrieve: replace %q: %w", file.path, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("retrieve: inspect destination %q: %w", file.path, err)
		}
		if err := root.Rename(stagedRel, file.rel); err != nil {
			return fmt.Errorf("retrieve: install %q: %w", file.path, err)
		}
		keep = true
		return nil
	}

	// A hard link never replaces a file and needs no second copy of the data.
	if err := root.Link(stagedRel, file.rel); err == nil {
		return nil
	}

	// The filesystem has no hard links, or the file exists. O_EXCL is the
	// no-overwrite guarantee: it also covers a file created after the
	// preflight check.
	output, err := root.OpenFile(file.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrOutputExists, file.path)
		}
		return fmt.Errorf("retrieve: create %q: %w", file.path, err)
	}
	installed := false
	defer func() {
		if !installed {
			_ = output.Close()
			_ = root.Remove(file.rel)
		}
	}()
	check := sha256.New()
	input, err := os.Open(stagedName)
	if err != nil {
		return fmt.Errorf("retrieve: reopen temporary output for %q: %w", file.path, err)
	}
	_, copyErr := io.Copy(io.MultiWriter(output, check), input)
	closeErr := input.Close()
	if copyErr != nil {
		return fmt.Errorf("retrieve: write %q: %w", file.path, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("retrieve: close temporary output for %q: %w", file.path, closeErr)
	}
	if err := output.Close(); err != nil {
		return fmt.Errorf("retrieve: close %q: %w", file.path, err)
	}
	if hex.EncodeToString(check.Sum(nil)) != file.hash {
		return fmt.Errorf("%w: %s", ErrHashMismatch, file.path)
	}
	installed = true
	keep = true
	_ = root.Remove(stagedRel)
	return nil
}

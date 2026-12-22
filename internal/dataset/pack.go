package dataset

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

const (
	// DefaultSizeCap is the design's dataset size cap: 10,000,000,000 bytes.
	DefaultSizeCap int64 = 10_000_000_000
	// DefaultFileCap is the design's dataset file cap: 10,000 distinct
	// stored data files, excluding manifest and wholes.
	DefaultFileCap = 10_000

	maxSequenceNumber = 999999
)

var (
	// ErrFileChanged means a source file changed while it was being read or
	// between hashing and writing. The pack stops rather than record bytes
	// that do not match the manifest.
	ErrFileChanged = errors.New("file changed while being read")
	// ErrUnrepresentable means no dataset can hold a file under the
	// configured size cap, even as parts.
	ErrUnrepresentable = errors.New("file cannot be represented under the size cap")
	// ErrDatasetExists means a destination dataset directory already holds
	// different bytes. Datasets are immutable, so packing never replaces it.
	ErrDatasetExists = errors.New("dataset directory already exists with different content")
	// ErrInvalidPackOptions means a pack option is outside the format.
	ErrInvalidPackOptions = errors.New("invalid pack options")
	// ErrSplitForbidden means a file would need to be split, but the caller
	// requires every source file to stay whole. Catalogs use it because a
	// copied manifest that does not fit must be refused, not split.
	ErrSplitForbidden = errors.New("file would need to be split")
)

// PackOptions controls one deterministic packing run. Zero caps and a zero
// StartSequence select the design's defaults: 10 GB, 10,000 files, and the
// first sequence number.
type PackOptions struct {
	// Collection is the collection name, without its sequence number.
	Collection string
	// StartSequence is the first torrent-name sequence number to assign.
	StartSequence int
	// SizeCap is the dataset size cap in bytes. It counts stored bytes once
	// per hash plus the exact manifest and wholes bytes.
	SizeCap int64
	// FileCap is the maximum number of distinct stored data files in one
	// dataset, excluding manifest and wholes.
	FileCap int
	// Copy copies bytes instead of hard-linking them. Parts are always
	// copied because a part is only a slice of its source file.
	Copy bool
	// AlreadyPublished is the set of (path, hash) pairs already recorded in
	// an active dataset for this collection. A file is skipped only when
	// both match. A new path is packed even when its hash is known.
	AlreadyPublished []Entry
	// Warnings receives one line for every non-regular file that is
	// skipped. Nil discards the lines; the result still lists them.
	Warnings io.Writer

	// allowReservedCollection is for the dataset package's catalog builder.
	// Ordinary Pack calls never set it, so ValidateCollection still refuses
	// the reserved name catalog for callers outside this package.
	allowReservedCollection bool
	// forbidSplit is for catalog packing: a copied manifest that would need
	// to become a part dataset is an error rather than a catalog of parts.
	forbidSplit bool
}

// Warning reports a source entry that publish does not pack.
type Warning struct {
	Path   string
	Reason string
}

func (w Warning) String() string {
	return fmt.Sprintf("%s: %s", w.Path, w.Reason)
}

// FileError reports a problem with one source path.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string {
	return fmt.Sprintf("%s: %v", e.Path, e.Err)
}

func (e *FileError) Unwrap() error { return e.Err }

// DatasetDescription describes one dataset directory written by Pack.
type DatasetDescription struct {
	Collection string
	Name       string
	Directory  string
	// Size is the dataset size under the size cap: distinct stored bytes
	// plus manifest and wholes bytes.
	Size int64
	// FileCount is the dataset's count under the file cap: distinct stored
	// data files, excluding manifest and wholes.
	FileCount int
	Manifest  []Entry
	Wholes    []Entry
}

// PackResult is the deterministic result of one packing run.
type PackResult struct {
	Datasets []DatasetDescription
	Warnings []Warning
	// Skipped lists the already-published (path, hash) pairs that were not
	// packed, in source path order.
	Skipped []Entry
}

// Pack hashes the regular files under sourceDir, groups them into datasets
// and writes one directory per dataset under destinationDir. It never
// writes inside sourceDir.
//
// Files are packed in unescaped path byte order with the deterministic
// greedy rule in ARCHITECTURE.md. A file whose content plus manifest line
// exceeds the size cap is split into parts, and every part gets a dataset of
// its own. Existing destination dataset directories are reused only when
// their bytes are identical, so an interrupted run can be repeated safely.
func Pack(sourceDir, destinationDir string, options PackOptions) (PackResult, error) {
	var result PackResult

	config, err := normalizePackOptions(options)
	if err != nil {
		return result, err
	}

	source, err := collectionRoot(sourceDir)
	if err != nil {
		return result, err
	}
	destination, err := filepath.Abs(destinationDir)
	if err != nil {
		return result, fmt.Errorf("resolve destination: %w", err)
	}
	if destinationDir == "" {
		return result, fmt.Errorf("%w: empty destination", ErrInvalidPackOptions)
	}
	// Resolve an existing symlink so a destination cannot point back
	// into the source tree.
	checkDestination := resolvePathAllowMissing(destination)
	if pathWithin(source, checkDestination) || pathInsideBySameFile(destination, source) {
		return result, fmt.Errorf("%w: destination %s is inside the collection root %s", ErrInvalidPackOptions, destination, source)
	}
	// A previous interrupted run may have left staging directories even
	// when this run has no new files.
	if err := cleanTemporary(destination, source); err != nil {
		return result, err
	}

	published := make(map[Entry]struct{}, len(config.AlreadyPublished))
	for _, entry := range config.AlreadyPublished {
		published[entry] = struct{}{}
	}

	files, warnings, skipped, err := scanFiles(source, config, published)
	result.Warnings = warnings
	result.Skipped = skipped
	for _, warning := range warnings {
		if config.Warnings != nil {
			_, _ = fmt.Fprintf(config.Warnings, "warning: %s\n", warning)
		}
	}
	if err != nil {
		return result, err
	}
	if len(files) == 0 {
		return result, nil
	}

	plans, err := planDatasets(config, files)
	if err != nil {
		return result, err
	}
	if err := writeDatasetPlans(destination, plans, config.Copy, source); err != nil {
		return result, err
	}
	result.Datasets = make([]DatasetDescription, 0, len(plans))
	for _, plan := range plans {
		result.Datasets = append(result.Datasets, plan.description(destination))
	}
	return result, nil
}

// PackDirectory is another name for Pack.
func PackDirectory(sourceDir, destinationDir string, options PackOptions) (PackResult, error) {
	return Pack(sourceDir, destinationDir, options)
}

// ValidateCollection checks the collection-name rules shared by publish
// and rebuild. The reserved name catalog is metadata, not ordinary data.
func ValidateCollection(name string) error {
	switch {
	case name == "":
		return errors.New("collection name is empty")
	case name == "." || name == "..":
		return fmt.Errorf("collection name %q is not a safe path segment", name)
	case name == "catalog":
		return fmt.Errorf("collection name %q is reserved", name)
	case strings.ContainsAny(name, "/\\\x00"):
		return fmt.Errorf("collection name %q is not a safe path segment", name)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("collection name %q contains a control character", name)
		}
	}
	return nil
}

func normalizePackOptions(options PackOptions) (PackOptions, error) {
	if options.Collection == CatalogCollection && options.allowReservedCollection {
		// The catalog builder is the one producer allowed to use the
		// reserved collection. Its own checks are in PackCatalog.
	} else if err := ValidateCollection(options.Collection); err != nil {
		return options, fmt.Errorf("%w: %v", ErrInvalidPackOptions, err)
	}
	if options.StartSequence == 0 {
		options.StartSequence = 1
	}
	if options.StartSequence < 1 || options.StartSequence > maxSequenceNumber {
		return options, fmt.Errorf("%w: sequence number %d is outside 1..%d", ErrInvalidPackOptions, options.StartSequence, maxSequenceNumber)
	}
	if options.SizeCap == 0 {
		options.SizeCap = DefaultSizeCap
	}
	if options.SizeCap < 1 {
		return options, fmt.Errorf("%w: size cap %d is not positive", ErrInvalidPackOptions, options.SizeCap)
	}
	if options.FileCap == 0 {
		options.FileCap = DefaultFileCap
	}
	if options.FileCap < 1 {
		return options, fmt.Errorf("%w: file cap %d is not positive", ErrInvalidPackOptions, options.FileCap)
	}
	return options, nil
}

// resolvePathAllowMissing resolves symbolic links in the longest existing
// prefix of path, so a not-yet-created destination can still be compared
// with the collection root.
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

func collectionRoot(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("collection root is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve collection root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("collection root %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("collection root %s: %w", path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("collection root %s is not a directory", path)
	}
	return resolved, nil
}

// pathWithin reports whether path is parent itself or lies below it. Both
// arguments must be absolute and cleaned.
func pathWithin(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// pathInsideBySameFile is the case-insensitive, symlink-safe form of
// pathWithin. It reports whether path is ancestor itself or lies below it,
// comparing file identity for every existing ancestor of path.
func pathInsideBySameFile(path, ancestor string) bool {
	ancestorInfo, err := os.Stat(ancestor)
	if err != nil {
		return false
	}
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(info, ancestorInfo) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

func pathsOverlap(a, b string) bool {
	return pathWithin(a, b) || pathWithin(b, a) ||
		pathInsideBySameFile(a, b) || pathInsideBySameFile(b, a)
}

type filePlan struct {
	path     string
	source   string
	size     int64
	hash     string
	lineSize int
	info     os.FileInfo
	split    bool
	splitErr error
	parts    []partPlan
}

type partPlan struct {
	entry    Entry
	source   string
	offset   int64
	size     int64
	info     os.FileInfo
	fullSize int64
}

func scanFiles(root string, options PackOptions, published map[Entry]struct{}) ([]filePlan, []Warning, []Entry, error) {
	var files []filePlan
	var warnings []Warning
	var skipped []Entry

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return &FileError{Path: displayPath(root, path), Err: walkErr}
		}
		if path == root {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("relative path for %s: %w", path, err)
		}
		rel = filepath.ToSlash(rel)

		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return &FileError{Path: rel, Err: err}
		}
		if !info.Mode().IsRegular() {
			reason := "not a regular file"
			if info.Mode()&os.ModeSymlink != 0 {
				reason = "symbolic link"
			}
			warnings = append(warnings, Warning{Path: rel, Reason: reason})
			return nil
		}

		if err := validatePackPath(rel); err != nil {
			return &FileError{Path: rel, Err: err}
		}

		plan, err := hashFilePlan(root, rel, options.SizeCap)
		if err != nil {
			return err
		}
		if _, ok := published[Entry{Hash: plan.hash, Path: plan.path}]; ok {
			skipped = append(skipped, Entry{Hash: plan.hash, Path: plan.path})
			return nil
		}
		if plan.split && options.forbidSplit {
			return &FileError{Path: rel, Err: ErrSplitForbidden}
		}
		if plan.splitErr != nil {
			return &FileError{Path: rel, Err: plan.splitErr}
		}
		files = append(files, plan)
		return nil
	})
	if err != nil {
		return nil, warnings, skipped, err
	}

	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	sort.Slice(warnings, func(i, j int) bool {
		if warnings[i].Path != warnings[j].Path {
			return warnings[i].Path < warnings[j].Path
		}
		return warnings[i].Reason < warnings[j].Reason
	})
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].Path < skipped[j].Path })
	return files, warnings, skipped, nil
}

func displayPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

func validatePackPath(path string) error {
	if err := ValidatePath(path); err != nil {
		return err
	}
	if strings.ContainsRune(path, '\r') {
		return fmt.Errorf("%w: carriage return in path", ErrInvalidManifest)
	}
	if HasPartSuffix(path) {
		return errors.New("ordinary file path ends in the reserved part suffix")
	}
	return nil
}

// hashFilePlan hashes the file once. When it must be split, the same pass
// computes every part hash, so a 10 GB file is never held in memory.
func hashFilePlan(root, rel string, sizeCap int64) (filePlan, error) {
	plan := filePlan{path: rel}
	source := filepath.Join(root, filepath.FromSlash(rel))
	plan.source = source

	file, info, err := openSource(source, nil, -1)
	if err != nil {
		return plan, &FileError{Path: rel, Err: err}
	}
	defer file.Close()

	plan.size = info.Size()
	plan.lineSize = manifestLineLength(rel)

	var partSizes []int64
	if plan.size+int64(plan.lineSize) > sizeCap {
		plan.split = true
		var partPaths []string
		partSizes, partPaths, plan.splitErr = splitPlan(rel, plan.size, sizeCap)
		if plan.splitErr != nil {
			// The full hash is still useful: the file may be skipped as
			// already published, in which case the split never happens.
			partSizes = nil
		} else {
			plan.parts = make([]partPlan, len(partSizes))
			for i, partPath := range partPaths {
				plan.parts[i].entry.Path = partPath
			}
		}
	}

	hash, partHashes, err := hashOpenFile(file, info, partSizes)
	if err != nil {
		return plan, &FileError{Path: rel, Err: err}
	}
	plan.hash = hash
	plan.info = info

	if plan.split && plan.splitErr == nil {
		if len(partHashes) != len(plan.parts) {
			return plan, &FileError{Path: rel, Err: io.ErrUnexpectedEOF}
		}
		var offset int64
		for i := range plan.parts {
			plan.parts[i].entry.Hash = partHashes[i]
			plan.parts[i].source = source
			plan.parts[i].offset = offset
			plan.parts[i].size = partSizes[i]
			plan.parts[i].info = info
			plan.parts[i].fullSize = plan.size
			offset += partSizes[i]
		}
	}
	return plan, nil
}

// splitPlan returns part sizes and part paths for a file that must split.
// P is the room left in a part dataset after its manifest and wholes lines.
func splitPlan(path string, size, sizeCap int64) ([]int64, []string, error) {
	if size <= 0 {
		return nil, nil, fmt.Errorf("%w: %s is empty but its manifest line is %d bytes", ErrUnrepresentable, path, manifestLineLength(path))
	}
	placeholder, err := PartPath(path, 1, 1)
	if err != nil {
		return nil, nil, err
	}
	partLine := manifestLineLength(placeholder)
	wholeLine := manifestLineLength(path)
	p := sizeCap - int64(partLine) - int64(wholeLine)
	if p <= 0 {
		return nil, nil, fmt.Errorf("%w: %s leaves %d bytes for a part", ErrUnrepresentable, path, p)
	}

	count := (size + p - 1) / p
	if count > 9999 {
		return nil, nil, fmt.Errorf("%w: %s needs %d parts, more than 9999", ErrUnrepresentable, path, count)
	}
	n := int(count)
	q := (size + int64(n) - 1) / int64(n)

	sizes := make([]int64, n)
	paths := make([]string, n)
	for i := 0; i < n; i++ {
		sizes[i] = q
		if i == n-1 {
			sizes[i] = size - int64(n-1)*q
		}
		if sizes[i] <= 0 {
			return nil, nil, fmt.Errorf("%w: %s has a non-positive part size", ErrUnrepresentable, path)
		}
		partPath, err := PartPath(path, i+1, n)
		if err != nil {
			return nil, nil, err
		}
		paths[i] = partPath
		if sizes[i]+int64(manifestLineLength(partPath))+int64(wholeLine) > sizeCap {
			return nil, nil, fmt.Errorf("%w: part %s exceeds the size cap", ErrUnrepresentable, partPath)
		}
	}
	return sizes, paths, nil
}

// openSource opens a regular file without following a final symbolic link.
// When expected is non-nil, the path must still name the same file and size.
func openSource(path string, expected os.FileInfo, size int64) (*os.File, os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file")
	}
	if expected != nil {
		if !os.SameFile(expected, before) {
			return nil, nil, ErrFileChanged
		}
		if before.Size() != size {
			return nil, nil, ErrFileChanged
		}
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		file.Close()
		return nil, nil, ErrFileChanged
	}
	if expected != nil && opened.Size() != size {
		file.Close()
		return nil, nil, ErrFileChanged
	}
	return file, opened, nil
}

func hashOpenFile(file *os.File, info os.FileInfo, partSizes []int64) (string, []string, error) {
	whole := sha256.New()
	partHashes := make([]string, 0, len(partSizes))

	if len(partSizes) == 0 {
		if _, err := io.Copy(whole, file); err != nil {
			return "", nil, err
		}
	} else {
		tee := io.TeeReader(file, whole)
		for _, size := range partSizes {
			partHash := sha256.New()
			written, err := io.CopyN(partHash, tee, size)
			if err != nil {
				return "", nil, err
			}
			if written != size {
				return "", nil, io.ErrUnexpectedEOF
			}
			partHashes = append(partHashes, fmt.Sprintf("%x", partHash.Sum(nil)))
		}
	}

	after, err := file.Stat()
	if err != nil {
		return "", nil, err
	}
	if !sameReadSnapshot(info, after) {
		return "", nil, ErrFileChanged
	}
	return fmt.Sprintf("%x", whole.Sum(nil)), partHashes, nil
}

func sameReadSnapshot(before, after os.FileInfo) bool {
	return before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

// manifestLineLength is the exact encoded length of a manifest line,
// including its LF. It must match WriteManifest's escaping.
func manifestLineLength(path string) int {
	length := sha256HexLength + 2 + len(path) + 1
	if strings.ContainsAny(path, "\\\n") {
		length++ // the leading escape marker
		for i := 0; i < len(path); i++ {
			if path[i] == '\\' || path[i] == '\n' {
				length++ // the escape's second byte
			}
		}
	}
	return length
}

type plannedEntry struct {
	entry    Entry
	source   string
	offset   int64
	size     int64
	info     os.FileInfo
	fullSize int64
	part     bool
}

type datasetPlan struct {
	collection string
	name       string
	size       int64
	fileCount  int
	entries    []plannedEntry
	stored     map[string]plannedEntry
	manifest   []Entry
	wholes     []Entry
}

func planDatasets(options PackOptions, files []filePlan) ([]*datasetPlan, error) {
	var plans []*datasetPlan
	sequence := options.StartSequence
	current := &datasetPlan{collection: options.Collection, stored: make(map[string]plannedEntry)}

	seal := func(plan *datasetPlan) error {
		if sequence > maxSequenceNumber {
			return fmt.Errorf("%w: more than %d datasets in one collection", ErrInvalidPackOptions, maxSequenceNumber)
		}
		plan.name = fmt.Sprintf("%s-%06d", options.Collection, sequence)
		sequence++
		plans = append(plans, plan)
		return nil
	}
	sealCurrent := func() error {
		if len(current.entries) == 0 {
			return nil
		}
		if err := seal(current); err != nil {
			return err
		}
		current = &datasetPlan{collection: options.Collection, stored: make(map[string]plannedEntry)}
		return nil
	}

	for _, file := range files {
		if file.split {
			if err := sealCurrent(); err != nil {
				return nil, err
			}
			for _, part := range file.parts {
				plan := &datasetPlan{
					collection: options.Collection,
					size:       part.size + int64(manifestLineLength(part.entry.Path)) + int64(manifestLineLength(file.path)),
					fileCount:  1,
					entries:    []plannedEntry{{entry: part.entry, source: part.source, offset: part.offset, size: part.size, info: part.info, fullSize: part.fullSize, part: true}},
					stored:     make(map[string]plannedEntry),
					manifest:   []Entry{part.entry},
					wholes:     []Entry{{Hash: file.hash, Path: file.path}},
				}
				plan.stored[part.entry.Hash] = plan.entries[0]
				if plan.size > options.SizeCap || plan.fileCount > options.FileCap {
					return nil, fmt.Errorf("%w: part %s does not fit the caps", ErrUnrepresentable, part.entry.Path)
				}
				if err := seal(plan); err != nil {
					return nil, err
				}
			}
			continue
		}

		lineSize := int64(file.lineSize)
		if len(current.entries) > 0 {
			_, alreadyStored := current.stored[file.hash]
			cost := lineSize
			addFile := 0
			if !alreadyStored {
				cost += file.size
				addFile = 1
			}
			if current.size+cost > options.SizeCap || current.fileCount+addFile > options.FileCap {
				if err := sealCurrent(); err != nil {
					return nil, err
				}
			}
		}

		entry := Entry{Hash: file.hash, Path: file.path}
		planned := plannedEntry{
			entry:    entry,
			source:   file.source,
			size:     file.size,
			info:     file.info,
			fullSize: file.size,
		}
		current.entries = append(current.entries, planned)
		current.manifest = append(current.manifest, entry)
		if _, alreadyStored := current.stored[file.hash]; !alreadyStored {
			current.stored[file.hash] = planned
			current.size += file.size
			current.fileCount++
		}
		current.size += lineSize
	}
	if err := sealCurrent(); err != nil {
		return nil, err
	}
	return plans, nil
}

func (p *datasetPlan) description(destination string) DatasetDescription {
	manifest := append([]Entry(nil), p.manifest...)
	wholes := append([]Entry(nil), p.wholes...)
	sort.Slice(manifest, func(i, j int) bool {
		if manifest[i].Path != manifest[j].Path {
			return manifest[i].Path < manifest[j].Path
		}
		return manifest[i].Hash < manifest[j].Hash
	})
	sort.Slice(wholes, func(i, j int) bool {
		if wholes[i].Path != wholes[j].Path {
			return wholes[i].Path < wholes[j].Path
		}
		return wholes[i].Hash < wholes[j].Hash
	})
	return DatasetDescription{
		Collection: p.collection,
		Name:       p.name,
		Directory:  filepath.Join(destination, p.name),
		Size:       p.size,
		FileCount:  p.fileCount,
		Manifest:   manifest,
		Wholes:     wholes,
	}
}

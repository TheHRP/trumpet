package catalog

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/dataset"
)

// Read reads one catalog dataset directory. Every file is opened through an
// os.Root, so a symbolic link or a logical path cannot make the reader leave
// the directory. The catalog's own manifest and every copied manifest and
// wholes file pass the dataset path rules from TOOT-31.
//
// Optional arguments supply the log order (from internal/index) used to fill
// DatasetID: an index.LogState, []index.Dataset, []string of IDs in catalog
// order, or a map[string]string. Without one, IDs stay empty because the
// catalog format itself stores none.
func Read(dir string, args ...any) (Catalog, error) {
	catalog := Catalog{Directory: dir}
	if dir == "" {
		return catalog, fmt.Errorf("%w: directory is empty", ErrInvalidCatalog)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return catalog, fmt.Errorf("catalog: open %s: %w", dir, err)
	}
	defer root.Close()

	manifestInfo, err := root.Lstat("manifest")
	if err != nil {
		if os.IsNotExist(err) {
			return catalog, fmt.Errorf("%w: %s", ErrNotCatalog, dir)
		}
		return catalog, fmt.Errorf("catalog: inspect manifest: %w", err)
	}
	if !manifestInfo.Mode().IsRegular() {
		return catalog, fmt.Errorf("%w: manifest is not a regular file", ErrInvalidCatalog)
	}
	if _, err := root.Lstat("wholes"); err == nil {
		return catalog, fmt.Errorf("%w: a catalog has no wholes file of its own", ErrInvalidCatalog)
	} else if !os.IsNotExist(err) {
		return catalog, fmt.Errorf("catalog: inspect wholes: %w", err)
	}

	manifestFile, err := root.Open("manifest")
	if err != nil {
		return catalog, fmt.Errorf("catalog: open manifest: %w", err)
	}
	logical, readErr := dataset.ReadManifest(manifestFile)
	closeErr := manifestFile.Close()
	if readErr != nil {
		return catalog, fmt.Errorf("catalog: read logical manifest: %w", readErr)
	}
	if closeErr != nil {
		return catalog, fmt.Errorf("catalog: close manifest: %w", closeErr)
	}

	if len(logical) == 0 {
		return catalog, nil
	}

	groups := make(map[string]*catalogGroup)
	segment := 0
	seenLogical := make(map[string]bool, len(logical))
	for i, entry := range logical {
		if seenLogical[entry.Path] {
			return catalog, invalidWrap(entry.Path, fmt.Sprintf("duplicate logical path at manifest line %d", i+1), ErrInvalidCatalog)
		}
		seenLogical[entry.Path] = true

		logicalPath, err := parseLogicalPath(entry.Path)
		if err != nil {
			return catalog, &CatalogError{Path: entry.Path, Line: i + 1, Err: err}
		}
		if segment == 0 {
			segment = logicalPath.segment
		} else if logicalPath.segment != segment {
			return catalog, invalidWrap(entry.Path, fmt.Sprintf("catalog covers segments %d and %d", segment, logicalPath.segment), ErrInvalidCatalog)
		}
		group := groups[logicalPath.name]
		if group == nil {
			group = &catalogGroup{
				name:       logicalPath.name,
				collection: logicalPath.collection,
			}
			groups[logicalPath.name] = group
		}
		switch logicalPath.kind {
		case "manifest":
			group.manifestHash = entry.Hash
			group.hasManifest = true
		case "wholes":
			group.wholesHash = entry.Hash
			group.hasWholes = true
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	catalog.Segment = segment
	catalog.Datasets = make([]Dataset, 0, len(names))
	for _, name := range names {
		group := groups[name]
		manifest := []dataset.Entry(nil)
		if group.hasManifest {
			var err error
			manifest, err = readStoredEntries(root, group.manifestHash, "manifest")
			if err != nil {
				return catalog, &CatalogError{Path: name, Err: err}
			}
		}
		record := Dataset{
			Name:       group.name,
			Collection: group.collection,
			Manifest:   manifest,
		}
		if group.hasWholes {
			wholes, err := readStoredEntries(root, group.wholesHash, "wholes")
			if err != nil {
				return catalog, &CatalogError{Path: name, Err: err}
			}
			record.Wholes = wholes
		}
		catalog.Datasets = append(catalog.Datasets, record)
	}

	if err := applyReadIDs(&catalog, args); err != nil {
		return catalog, err
	}
	return catalog, nil
}

// ReadCatalog is another name for Read.
func ReadCatalog(dir string, args ...any) (Catalog, error) { return Read(dir, args...) }

// Load is another name for Read.
func Load(dir string, args ...any) (Catalog, error) { return Read(dir, args...) }

// ReadCatalogDatasets is another name for ReadDatasets.
func ReadCatalogDatasets(dir string, args ...any) ([]Dataset, error) {
	return ReadDatasets(dir, args...)
}

// ReadDatasets returns just the datasets described by one catalog.
func ReadDatasets(dir string, args ...any) ([]Dataset, error) {
	catalog, err := Read(dir, args...)
	if err != nil {
		return nil, err
	}
	return catalog.Datasets, nil
}

// ReadCatalogs reads dir as either one catalog dataset or a directory whose
// immediate children are catalog datasets. A single manifest at dir wins.
func ReadCatalogs(dir string, args ...any) ([]Catalog, error) {
	if _, err := os.Stat(filepath.Join(dir, "manifest")); err == nil {
		catalog, err := Read(dir, args...)
		if err != nil {
			return nil, err
		}
		return []Catalog{catalog}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("catalog: read directory: %w", err)
	}
	catalogs := make([]Catalog, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		catalog, err := Read(filepath.Join(dir, entry.Name()), args...)
		if err != nil {
			return nil, err
		}
		catalogs = append(catalogs, catalog)
	}
	if len(catalogs) == 0 {
		return nil, fmt.Errorf("%w: no catalog directories in %s", ErrNotCatalog, dir)
	}
	return catalogs, nil
}

type catalogGroup struct {
	name         string
	collection   string
	manifestHash string
	wholesHash   string
	hasManifest  bool
	hasWholes    bool
}

type logicalPath struct {
	segment    int
	name       string
	collection string
	kind       string
}

func parseLogicalPath(path string) (logicalPath, error) {
	var parsed logicalPath
	parts := strings.Split(path, "/")
	if len(parts) != 3 {
		return parsed, invalidWrap(path, "catalog path must be <segment>/<torrent name>/<manifest|wholes>", ErrInvalidCatalog)
	}
	segmentText, name, kind := parts[0], parts[1], parts[2]
	if segmentText == "" || (len(segmentText) > 1 && segmentText[0] == '0') {
		return parsed, invalidWrap(path, "segment number has a leading zero", ErrInvalidCatalog)
	}
	for i := 0; i < len(segmentText); i++ {
		if segmentText[i] < '0' || segmentText[i] > '9' {
			return parsed, invalidWrap(path, "segment number is not decimal", ErrInvalidCatalog)
		}
	}
	segment, err := strconv.Atoi(segmentText)
	if err != nil || segment < 1 || segment > 999999 {
		return parsed, invalidWrap(path, "invalid segment number", ErrInvalidCatalog)
	}
	collection, _, err := SplitTorrentName(name)
	if err != nil {
		return parsed, invalidWrap(path, fmt.Sprintf("invalid torrent name: %v", err), ErrInvalidCatalog)
	}
	if collection == Collection {
		return parsed, invalidWrap(path, "a catalog never describes the catalog collection", ErrCatalogRecursion)
	}
	if kind != "manifest" && kind != "wholes" {
		return parsed, invalidWrap(path, fmt.Sprintf("unknown catalog member %q", kind), ErrInvalidCatalog)
	}
	parsed = logicalPath{segment: segment, name: name, collection: collection, kind: kind}
	return parsed, nil
}

func readStoredEntries(root *os.Root, hash, kind string) ([]dataset.Entry, error) {
	if len(hash) != 64 {
		return nil, fmt.Errorf("invalid stored hash %q", hash)
	}
	for i := 0; i < len(hash); i++ {
		if (hash[i] < '0' || hash[i] > '9') && (hash[i] < 'a' || hash[i] > 'f') {
			return nil, fmt.Errorf("invalid stored hash %q", hash)
		}
	}
	name := hash[:2] + "/" + hash
	info, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("stored %s %s: %w", kind, hash, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("stored %s %s is not a regular file", kind, hash)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open stored %s %s: %w", kind, hash, err)
	}
	digest := sha256.New()
	reader := io.TeeReader(file, digest)
	var entries []dataset.Entry
	if kind == "wholes" {
		entries, err = dataset.ReadWholes(reader)
	} else {
		entries, err = dataset.ReadManifest(reader)
	}
	closeErr := file.Close()
	if err != nil {
		return nil, fmt.Errorf("read stored %s %s: %w", kind, hash, err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close stored %s %s: %w", kind, hash, closeErr)
	}
	if actual := fmt.Sprintf("%x", digest.Sum(nil)); actual != hash {
		return nil, fmt.Errorf("stored %s hash is %s, want %s", kind, actual, hash)
	}
	return entries, nil
}

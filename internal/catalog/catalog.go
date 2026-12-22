// Package catalog builds, reads and searches catalog datasets.
//
// A catalog is an ordinary dataset in the reserved collection catalog. Its
// manifest maps stored copies of one index segment's manifests and wholes
// files to logical paths of the form
//
//	<segment>/<torrent name>/manifest
//	<segment>/<torrent name>/wholes
//
// The catalog format holds no dataset IDs. A reader recovers them by joining
// those logical paths to the verified index's add entries, which is why the
// read and search functions accept the log order from internal/index.
//
// Catalogs never describe the reserved catalog collection: Build refuses a
// catalog dataset as input, and Read refuses a catalog logical path whose
// torrent name belongs to collection catalog. This is what keeps a catalog
// from describing itself or another catalog.
package catalog

import (
	"errors"
	"fmt"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
)

const (
	// Collection is the reserved collection name of every catalog dataset.
	Collection = dataset.CatalogCollection
	// ReservedCollection is an alias for Collection.
	ReservedCollection = Collection
	// CatalogCollection is an alias for Collection.
	CatalogCollection = Collection
)

var (
	// ErrInvalidCatalog marks a catalog whose metadata or logical paths do
	// not follow the approved layout.
	ErrInvalidCatalog = errors.New("catalog: invalid catalog")
	// ErrUnsafePath marks a manifest path refused by the dataset path rules.
	ErrUnsafePath = dataset.ErrUnsafePath
	// ErrCatalogRecursion marks an attempt to describe a catalog dataset in
	// another catalog. Catalogs describe ordinary datasets only.
	ErrCatalogRecursion = errors.New("catalog: catalogs never describe catalogs")
	// ErrNotCatalog marks a directory whose manifest is not a catalog
	// manifest.
	ErrNotCatalog = errors.New("catalog: not a catalog dataset directory")
	// ErrDatasetNotInLog marks a catalog dataset that cannot be joined to the
	// supplied log order.
	ErrDatasetNotInLog = errors.New("catalog: dataset is not in the supplied log order")
	// ErrAmbiguousOrder marks log order data that names one catalog dataset
	// with conflicting identities.
	ErrAmbiguousOrder = errors.New("catalog: ambiguous log order")
)

// Dataset is one dataset named by a catalog. The same type is the input to
// Build and the output of Read.
//
// For Build, Name, Collection and one of Manifest/ManifestBytes/ManifestFile
// are required. DatasetID is carried for the caller's convenience but is not
// written into the catalog: the format stores no IDs.
//
// For Read, Manifest and Wholes are the parsed copies, and DatasetID is set
// only when the caller supplied log order or an ID mapping.
type Dataset struct {
	DatasetID string
	// ID is an alias for DatasetID.
	ID string

	Name       string
	Collection string

	Manifest []dataset.Entry
	Wholes   []dataset.Entry

	// ManifestBytes, WholesBytes, ManifestFile and WholesFile are optional
	// Build inputs for an existing manifest or wholes file. At most one
	// manifest source and one wholes source may be set. Raw bytes and files
	// are copied exactly; entry slices are encoded in canonical form.
	ManifestBytes []byte
	WholesBytes   []byte
	ManifestFile  string
	WholesFile    string
}

// Entry is one manifest or wholes line.
type Entry = dataset.Entry

// ManifestEntry is an alias for Entry.
type ManifestEntry = dataset.Entry

// Part is one part of a split file, with the dataset that holds it.
type Part = dataset.Part

// SourceDataset is an alias for Dataset.
type SourceDataset = Dataset

// CatalogDataset is an alias for Dataset.
type CatalogDataset = Dataset

// CatalogEntry is an alias for Dataset.
type CatalogEntry = Dataset

// Record is an alias for Dataset.
type Record = Dataset

// Catalog is the read form of one catalog dataset directory. Segment is the
// index segment it covers. Datasets are ordered by torrent name.
type Catalog struct {
	Directory string
	Segment   int
	Datasets  []Dataset
}

// Entries returns the datasets the catalog describes.
func (c Catalog) Entries() []Dataset { return c.Datasets }

// Records returns the datasets the catalog describes.
func (c Catalog) Records() []Dataset { return c.Datasets }

// BuildOptions controls catalog packing. Zero values select the production
// caps and the first catalog sequence number.
type BuildOptions struct {
	// SizeCap is the dataset size cap in bytes.
	SizeCap int64
	// FileCap is the maximum number of distinct stored data files.
	FileCap int
	// StartSequence is the first catalog-NNNNNN sequence number. Catalog
	// sequence numbers continue across segments and publish runs.
	StartSequence int
	// CatalogStartSequence is an alias for StartSequence.
	CatalogStartSequence int
	// Segment is used by Build when the segment is supplied in options
	// rather than as an argument.
	Segment int
}

// BuildResult is the packing result for one segment's catalog dataset(s).
type BuildResult = dataset.PackResult

// SearchResult is one matching original path. Path is relative to the
// collection root; FullPath is the feed path the regular expression matched.
// For a split file, Path is the original path, Hash and WholeHash are the
// whole-file hash, and Parts lists the available parts in part-number order.
type SearchResult struct {
	Collection string
	Path       string
	FullPath   string

	DatasetID string
	// ID is an alias for DatasetID.
	ID string
	// Dataset is an alias for DatasetID.
	Dataset string
	// Name is the dataset's torrent name.
	Name string

	Hash string
	// WholeHash is the whole-file hash for a split file and an alias for
	// Hash otherwise.
	WholeHash string

	Parts []dataset.Part
	// Split reports that this result is assembled from parts.
	Split bool
	// Missing reports that at least one part is absent or ambiguous.
	Missing bool
	// MissingPart is an alias for Missing for split results.
	MissingPart bool
}

// Match is an alias for SearchResult.
type Match = SearchResult

// Result is an alias for SearchResult.
type Result = SearchResult

// SearchOptions supplies optional search filters and log order.
type SearchOptions struct {
	Collection  string
	Collections []string
	Order       []index.Dataset
	LogOrder    []index.Dataset
}

// CatalogError locates a malformed logical path or stored copy.
type CatalogError struct {
	Path   string
	Line   int
	Reason string
	Err    error
}

func (e *CatalogError) Error() string {
	where := "catalog"
	if e.Path != "" {
		where += fmt.Sprintf(" %q", e.Path)
	}
	if e.Line > 0 {
		where += fmt.Sprintf(" line %d", e.Line)
	}
	if e.Reason != "" {
		where += ": " + e.Reason
	}
	if e.Err != nil {
		where += ": " + e.Err.Error()
	}
	return where
}

func (e *CatalogError) Unwrap() error { return e.Err }

func invalid(path, reason string, err error) error {
	return &CatalogError{Path: path, Reason: reason, Err: err}
}

func invalidf(path, format string, args ...any) error {
	return &CatalogError{Path: path, Reason: fmt.Sprintf(format, args...)}
}

func invalidWrap(path, reason string, err error) error {
	return &CatalogError{Path: path, Reason: reason, Err: err}
}

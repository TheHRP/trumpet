package dataset

import (
	"errors"
	"fmt"
)

const (
	// CatalogCollection is the reserved collection of a catalog dataset.
	CatalogCollection = "catalog"
	// ReservedCatalogCollection is an alias used by callers that name the
	// reserved collection rather than the word catalog.
	ReservedCatalogCollection = CatalogCollection
)

var (
	// ErrCatalogWouldSplit means one copied manifest or wholes file does not
	// fit a catalog dataset by itself. The approved catalog rule refuses this
	// case: catalogs are never split into parts.
	ErrCatalogWouldSplit = errors.New("catalog: a copied manifest or wholes file would need to be split")
	// ErrNotCatalogCollection means a caller tried to pack an ordinary
	// dataset through the catalog entry point.
	ErrNotCatalogCollection = errors.New("catalog: collection is not the reserved catalog collection")
)

// PackCatalog is Pack for the reserved catalog collection. sourceDir must
// already contain the catalog's logical tree, for example
// 1/demo-000001/manifest. It uses the same deterministic packing plan as
// every other dataset, so it is not a second implementation of the dataset
// format.
//
// Two differences are required by the catalog layout:
//
//   - the reserved collection name catalog is allowed;
//   - a source file that would have to be split is refused. A catalog holds
//     whole copies of manifests and wholes files, never parts.
//
// The catalog's own manifest and any metadata are written by Pack exactly as
// for an ordinary dataset. A catalog therefore has no wholes file unless one
// of its source files was a split part, which this function forbids.
func PackCatalog(sourceDir, destinationDir string, options PackOptions) (PackResult, error) {
	if options.Collection == "" {
		options.Collection = CatalogCollection
	}
	if options.Collection != CatalogCollection {
		return PackResult{}, fmt.Errorf("%w: %q", ErrNotCatalogCollection, options.Collection)
	}
	if len(options.AlreadyPublished) != 0 {
		return PackResult{}, fmt.Errorf("%w: AlreadyPublished would omit copies", ErrInvalidPackOptions)
	}

	options.allowReservedCollection = true
	options.forbidSplit = true
	// The logical source tree is temporary. Copy its bytes rather than
	// leaving hard links into it.
	options.Copy = true

	result, err := Pack(sourceDir, destinationDir, options)
	if errors.Is(err, ErrSplitForbidden) {
		return result, fmt.Errorf("%w: %w", ErrCatalogWouldSplit, err)
	}
	return result, err
}

// BuildCatalogDataset is another name for PackCatalog.
func BuildCatalogDataset(sourceDir, destinationDir string, options PackOptions) (PackResult, error) {
	return PackCatalog(sourceDir, destinationDir, options)
}

// PackReservedCatalog is another name for PackCatalog.
func PackReservedCatalog(sourceDir, destinationDir string, options PackOptions) (PackResult, error) {
	return PackCatalog(sourceDir, destinationDir, options)
}

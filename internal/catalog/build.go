package catalog

import (
	"fmt"
	"os"
	"path/filepath"

	archivefs "github.com/TheHRP/trumpet/internal/archive/fs"
	"github.com/TheHRP/trumpet/internal/dataset"
)

// Build writes the catalog dataset(s) for one index segment. It accepts the
// natural typed form
//
//	Build(destinationDir, segment, datasets, options)
//
// and also accepts the segment and options in any order. options may be a
// BuildOptions, a dataset.PackOptions, or omitted. The returned descriptions
// have collection catalog and are produced by dataset.PackCatalog, the same
// packing implementation used for ordinary datasets.
func Build(args ...any) (dataset.PackResult, error) {
	request, err := parseBuildArgs(args)
	if err != nil {
		return dataset.PackResult{}, err
	}
	if request.destination == "" {
		return dataset.PackResult{}, fmt.Errorf("%w: destination directory is empty", ErrInvalidCatalog)
	}
	if request.segment == 0 {
		request.segment = 1
	}
	if request.segment < 1 || request.segment > 999999 {
		return dataset.PackResult{}, fmt.Errorf("%w: segment %d is outside 1..999999", ErrInvalidCatalog, request.segment)
	}
	if len(request.datasets) == 0 {
		// A segment with no ordinary add entries needs no catalog.
		return dataset.PackResult{}, nil
	}

	if err := os.MkdirAll(request.destination, 0o755); err != nil {
		return dataset.PackResult{}, fmt.Errorf("catalog: create destination: %w", err)
	}
	destinationDir, err := archivefs.Open(request.destination)
	if err != nil {
		return dataset.PackResult{}, fmt.Errorf("catalog: open destination: %w", err)
	}
	// Stage the logical tree inside the caller's destination. Nothing is
	// written beside it, and the staging directory is removed on return.
	staging, err := os.MkdirTemp(request.destination, ".catalog-source-*")
	if err != nil {
		return dataset.PackResult{}, fmt.Errorf("catalog: create logical source tree: %w", err)
	}
	defer func() { _ = destinationDir.RemoveAll(filepath.Base(staging)) }()

	seenNames := make(map[string]bool, len(request.datasets))
	for i, source := range request.datasets {
		collection, manifest, wholes, err := describeDataset(source)
		if err != nil {
			return dataset.PackResult{}, fmt.Errorf("catalog: dataset %d: %w", i+1, err)
		}
		if collection == Collection {
			return dataset.PackResult{}, fmt.Errorf("%w: %s", ErrCatalogRecursion, source.Name)
		}
		if seenNames[source.Name] {
			return dataset.PackResult{}, fmt.Errorf("%w: two datasets use torrent name %q", ErrInvalidCatalog, source.Name)
		}
		seenNames[source.Name] = true

		logical := fmt.Sprintf("%d/%s/", request.segment, source.Name)
		if err := writeLogicalFile(staging, logical+"manifest", manifest); err != nil {
			return dataset.PackResult{}, err
		}
		hasWholes := source.WholesFile != "" || source.WholesBytes != nil || len(source.Wholes) != 0
		if hasWholes {
			if err := writeLogicalFile(staging, logical+"wholes", wholes); err != nil {
				return dataset.PackResult{}, err
			}
		}
	}

	options := dataset.PackOptions{
		Collection:    Collection,
		StartSequence: request.options.StartSequence,
		SizeCap:       request.options.SizeCap,
		FileCap:       request.options.FileCap,
		Copy:          true,
	}
	if options.StartSequence == 0 {
		options.StartSequence = request.options.CatalogStartSequence
	}
	result, err := dataset.PackCatalog(staging, request.destination, options)
	if err != nil {
		return result, err
	}
	return result, nil
}

// BuildCatalog is another name for Build.
func BuildCatalog(args ...any) (dataset.PackResult, error) { return Build(args...) }

// WriteCatalog is another name for Build.
func WriteCatalog(args ...any) (dataset.PackResult, error) { return Build(args...) }

// BuildSegment is another name for Build.
func BuildSegment(args ...any) (dataset.PackResult, error) { return Build(args...) }

// PackSegment is another name for Build.
func PackSegment(args ...any) (dataset.PackResult, error) { return Build(args...) }

// BuildCatalogDataset is another name for Build.
func BuildCatalogDataset(args ...any) (dataset.PackResult, error) { return Build(args...) }

type buildRequest struct {
	destination string
	segment     int
	datasets    []Dataset
	options     BuildOptions
}

func parseBuildArgs(args []any) (buildRequest, error) {
	var request buildRequest
	intSeen := 0
	for _, arg := range args {
		switch value := arg.(type) {
		case nil:
			continue
		case string:
			if request.destination != "" {
				return request, fmt.Errorf("%w: more than one destination", ErrInvalidCatalog)
			}
			request.destination = value
		case int:
			switch intSeen {
			case 0:
				request.segment = value
			case 1:
				request.options.SizeCap = int64(value)
			case 2:
				request.options.FileCap = value
			default:
				return request, fmt.Errorf("%w: too many integer arguments", ErrInvalidCatalog)
			}
			intSeen++
		case int64:
			request.options.SizeCap = value
		case []Dataset:
			request.datasets = append(request.datasets, value...)
		case Dataset:
			request.datasets = append(request.datasets, value)
		case BuildOptions:
			mergeBuildOptions(&request, value)
		case dataset.PackOptions:
			mergeBuildOptions(&request, BuildOptions{
				SizeCap:       value.SizeCap,
				FileCap:       value.FileCap,
				StartSequence: value.StartSequence,
			})
		case []dataset.DatasetDescription:
			for _, description := range value {
				request.datasets = append(request.datasets, Dataset{
					Name:       description.Name,
					Collection: description.Collection,
					Manifest:   description.Manifest,
					Wholes:     description.Wholes,
				})
			}
		case dataset.PackResult:
			for _, description := range value.Datasets {
				request.datasets = append(request.datasets, Dataset{
					Name:       description.Name,
					Collection: description.Collection,
					Manifest:   description.Manifest,
					Wholes:     description.Wholes,
				})
			}
		default:
			return request, fmt.Errorf("%w: unsupported Build argument %T", ErrInvalidCatalog, arg)
		}
	}
	if request.options.Segment != 0 {
		if request.segment != 0 && request.segment != request.options.Segment {
			return request, fmt.Errorf("%w: two different segments", ErrInvalidCatalog)
		}
		request.segment = request.options.Segment
	}
	return request, nil
}

func mergeBuildOptions(request *buildRequest, options BuildOptions) {
	if options.SizeCap != 0 {
		request.options.SizeCap = options.SizeCap
	}
	if options.FileCap != 0 {
		request.options.FileCap = options.FileCap
	}
	if options.StartSequence != 0 {
		request.options.StartSequence = options.StartSequence
	}
	if options.CatalogStartSequence != 0 {
		request.options.CatalogStartSequence = options.CatalogStartSequence
	}
	if options.Segment != 0 {
		request.options.Segment = options.Segment
	}
}

func writeLogicalFile(root, name string, data []byte) error {
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("catalog: create logical directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("catalog: create logical file %s: %w", name, err)
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("catalog: write logical file %s: %w", name, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("catalog: close logical file %s: %w", name, closeErr)
	}
	return nil
}

package catalog

import (
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
)

// Search finds paths in catalog data. catalogs may be []Catalog, a Catalog,
// a catalog dataset directory, or []string of catalog dataset directories.
// order is the log order from TOOT-28: an index.LogState, []index.Dataset, or
// nil when the catalogs were already read with IDs. The regular expression is
// matched against the full feed path <collection>/<path>.
//
// Search opens only the catalog directories it is given. It never opens a
// data dataset directory: the manifests and wholes files it searches were
// copied into the catalogs.
func Search(catalogs any, order any, pattern *regexp.Regexp, options ...any) ([]SearchResult, error) {
	if pattern == nil {
		return nil, fmt.Errorf("%w: nil regular expression", ErrInvalidCatalog)
	}
	loaded, err := loadCatalogs(catalogs)
	if err != nil {
		return nil, err
	}
	if len(loaded) == 0 {
		return nil, nil
	}

	filter, extraOrder, err := parseSearchOptions(options)
	if err != nil {
		return nil, err
	}
	orderArgs := []any{order}
	if order == nil && len(extraOrder) != 0 {
		orderArgs = []any{extraOrder}
	}
	rows, ids, idMap, explicit, err := parseOrderArgs(orderArgs)
	if err != nil {
		return nil, err
	}

	// Assign a supplied []string of IDs across the flattened catalog order.
	if explicit && len(ids) != 0 {
		total := 0
		for _, catalog := range loaded {
			total += len(catalog.Datasets)
		}
		if total != len(ids) {
			return nil, fmt.Errorf("%w: %d IDs for %d catalog datasets", ErrDatasetNotInLog, len(ids), total)
		}
		at := 0
		for i := range loaded {
			for j := range loaded[i].Datasets {
				loaded[i].Datasets[j].DatasetID = ids[at]
				loaded[i].Datasets[j].ID = ids[at]
				at++
			}
		}
	}
	if explicit && len(idMap) != 0 {
		for i := range loaded {
			for j := range loaded[i].Datasets {
				id := lookupID(idMap, loaded[i].Segment, loaded[i].Datasets[j])
				if id == "" {
					return nil, fmt.Errorf("%w: %s", ErrDatasetNotInLog, loaded[i].Datasets[j].Name)
				}
				loaded[i].Datasets[j].DatasetID = id
				loaded[i].Datasets[j].ID = id
			}
		}
	}
	if explicit && len(rows) != 0 {
		// A caller may supply only IDs in log order. If that list covers
		// exactly the catalog records, attach IDs positionally; otherwise
		// records that already carry IDs can still be matched below.
		bare := true
		total := 0
		for _, row := range rows {
			if row.Name != "" || row.Collection != "" {
				bare = false
			}
		}
		for _, catalog := range loaded {
			total += len(catalog.Datasets)
		}
		if bare && total == len(rows) {
			at := 0
			for i := range loaded {
				for j := range loaded[i].Datasets {
					id := datasetID(rows[at])
					loaded[i].Datasets[j].DatasetID = id
					loaded[i].Datasets[j].ID = id
					at++
				}
			}
		}
		for i := range loaded {
			for j := range loaded[i].Datasets {
				resolved, err := resolveRecord(loaded[i].Datasets[j], loaded[i].Segment, rows)
				if err != nil {
					if errors.Is(err, ErrDatasetNotInLog) {
						// The order is the set the caller wants searched.
						// A catalog copy outside it is not an error.
						continue
					}
					return nil, err
				}
				loaded[i].Datasets[j].DatasetID = resolved.id
				loaded[i].Datasets[j].ID = resolved.id
			}
		}
	}

	// The approved packing rule can put a dataset's manifest and its
	// wholes copy in different catalog datasets at a boundary. Search the
	// segment's catalog set as one logical catalog, joining by dataset ID.
	loaded = mergeCatalogRecords(loaded)
	for _, catalog := range loaded {
		for _, record := range catalog.Datasets {
			if record.Collection == Collection {
				return nil, fmt.Errorf("%w: %s", ErrCatalogRecursion, record.Name)
			}
		}
	}

	return searchResolved(loaded, rows, pattern, filter)
}

// SearchCatalogs is the strongly typed form of Search.
func SearchCatalogs(catalogs []Catalog, order []index.Dataset, pattern *regexp.Regexp, collection ...string) ([]SearchResult, error) {
	options := make([]any, 0, len(collection))
	for _, name := range collection {
		options = append(options, name)
	}
	return Search(catalogs, order, pattern, options...)
}

// Find is another name for Search.
func Find(catalogs any, order any, pattern *regexp.Regexp, options ...any) ([]SearchResult, error) {
	return Search(catalogs, order, pattern, options...)
}

// SearchPaths is another name for Search.
func SearchPaths(catalogs any, order any, pattern *regexp.Regexp, options ...any) ([]SearchResult, error) {
	return Search(catalogs, order, pattern, options...)
}

// SearchCatalog is another name for Search.
func SearchCatalog(catalogs any, order any, pattern *regexp.Regexp, options ...any) ([]SearchResult, error) {
	return Search(catalogs, order, pattern, options...)
}

// FindPaths is another name for Search.
func FindPaths(catalogs any, order any, pattern *regexp.Regexp, options ...any) ([]SearchResult, error) {
	return Search(catalogs, order, pattern, options...)
}

func mergeCatalogRecords(catalogs []Catalog) []Catalog {
	if len(catalogs) < 2 {
		return catalogs
	}
	type key struct {
		id         string
		collection string
		name       string
	}
	// A dataset's manifest and wholes copy may land on opposite sides of a
	// catalog boundary. Join records within the same index segment; the
	// segment is part of a catalog's identity.
	bySegment := make(map[int]*Catalog)
	positions := make(map[int]map[key]int)
	order := make([]int, 0)
	for _, catalog := range catalogs {
		out := bySegment[catalog.Segment]
		if out == nil {
			out = &Catalog{Directory: catalog.Directory, Segment: catalog.Segment}
			bySegment[catalog.Segment] = out
			positions[catalog.Segment] = make(map[key]int)
			order = append(order, catalog.Segment)
		}
		for _, record := range catalog.Datasets {
			id := firstNonEmpty(record.DatasetID, record.ID)
			k := key{id: id, collection: record.Collection, name: record.Name}
			at, exists := positions[catalog.Segment][k]
			if !exists {
				positions[catalog.Segment][k] = len(out.Datasets)
				out.Datasets = append(out.Datasets, record)
				continue
			}
			out.Datasets[at].Manifest = appendUniqueEntries(out.Datasets[at].Manifest, record.Manifest)
			out.Datasets[at].Wholes = appendUniqueEntries(out.Datasets[at].Wholes, record.Wholes)
		}
	}
	merged := make([]Catalog, 0, len(order))
	for _, segment := range order {
		merged = append(merged, *bySegment[segment])
	}
	return merged
}

func appendUniqueEntries(existing, extra []dataset.Entry) []dataset.Entry {
	seen := make(map[dataset.Entry]bool, len(existing))
	for _, entry := range existing {
		seen[entry] = true
	}
	for _, entry := range extra {
		if !seen[entry] {
			existing = append(existing, entry)
			seen[entry] = true
		}
	}
	return existing
}

// Covered returns the IDs whose manifest is in the catalogs, together
// with the wholes copy when the manifest names a part. The two copies may be
// in different catalogs.
func Covered(catalogs []Catalog) map[string]bool {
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

type collectionFilter struct {
	names map[string]bool
}

func (f collectionFilter) allows(collection string) bool {
	return len(f.names) == 0 || f.names[collection]
}

func parseSearchOptions(options []any) (collectionFilter, []index.Dataset, error) {
	filter := collectionFilter{names: make(map[string]bool)}
	var order []index.Dataset
	for _, option := range options {
		switch value := option.(type) {
		case nil:
			continue
		case string:
			if value != "" {
				filter.names[value] = true
			}
		case []string:
			for _, name := range value {
				if name != "" {
					filter.names[name] = true
				}
			}
		case SearchOptions:
			if value.Collection != "" {
				filter.names[value.Collection] = true
			}
			for _, name := range value.Collections {
				if name != "" {
					filter.names[name] = true
				}
			}
			order = append(order, value.Order...)
			order = append(order, value.LogOrder...)
		default:
			return filter, nil, fmt.Errorf("%w: unsupported search option %T", ErrInvalidCatalog, option)
		}
	}
	return filter, order, nil
}

func loadCatalogs(value any) ([]Catalog, error) {
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case Catalog:
		return []Catalog{typed}, nil
	case []Catalog:
		return append([]Catalog(nil), typed...), nil
	case string:
		catalog, err := Read(typed)
		if err != nil {
			return nil, err
		}
		return []Catalog{catalog}, nil
	case []string:
		catalogs := make([]Catalog, 0, len(typed))
		for _, dir := range typed {
			catalog, err := Read(dir)
			if err != nil {
				return nil, err
			}
			catalogs = append(catalogs, catalog)
		}
		return catalogs, nil
	default:
		return nil, fmt.Errorf("%w: unsupported catalogs %T", ErrInvalidCatalog, value)
	}
}

type winEntry struct {
	collection string
	path       string
	hash       string
	datasetID  string
	name       string
	position   int
	tie        int

	part      bool
	original  string
	number    int
	total     int
	wholeHash string
}

type splitKey struct {
	collection string
	path       string
	total      int
	whole      string
}

type splitGroup struct {
	key      splitKey
	position int
	tie      int
	parts    map[int]winEntry
}

type resultKey struct {
	collection string
	path       string
}

func searchResolved(catalogs []Catalog, rows []index.Dataset, pattern *regexp.Regexp, filter collectionFilter) ([]SearchResult, error) {
	winners := make(map[resultKey]winEntry)
	// A path repeated inside one dataset is a conflict, not a later
	// version: only a later add entry can replace a path.
	seenInDataset := make(map[string]map[string]string)
	blockedInDataset := make(map[string]map[string]bool)

	for catalogIndex, catalog := range catalogs {
		for recordIndex, record := range catalog.Datasets {
			resolved, err := resolveRecord(record, catalog.Segment, rows)
			if err != nil {
				if len(rows) != 0 {
					if errors.Is(err, ErrDatasetNotInLog) {
						continue
					}
					return nil, err
				}
				resolved = resolvedRecord{
					id:         firstNonEmpty(record.DatasetID, record.ID),
					name:       record.Name,
					collection: record.Collection,
					position:   catalogIndex*1_000_000 + recordIndex + 1,
					orderIndex: -1,
				}
			}
			fallbackPosition := catalogIndex*1_000_000 + recordIndex + 1
			if resolved.position == 0 {
				resolved.position = fallbackPosition
			}
			if resolved.collection == "" {
				resolved.collection = record.Collection
			}
			if resolved.name == "" {
				resolved.name = record.Name
			}
			if resolved.collection == Collection {
				return nil, fmt.Errorf("%w: %s", ErrCatalogRecursion, resolved.name)
			}
			if !filter.allows(resolved.collection) {
				continue
			}

			wholes := make(map[string]string, len(record.Wholes))
			for _, whole := range record.Wholes {
				if err := dataset.ValidatePath(whole.Path); err != nil {
					return nil, err
				}
				if previous, exists := wholes[whole.Path]; exists && previous != whole.Hash {
					// A dataset with two different whole-file hashes for one
					// original path is malformed; omit it from split groups
					// rather than choosing one.
					wholes[whole.Path] = ""
					continue
				}
				wholes[whole.Path] = whole.Hash
			}

			datasetKey := resolved.id + "\x00" + resolved.name
			if seenInDataset[datasetKey] == nil {
				seenInDataset[datasetKey] = make(map[string]string)
				blockedInDataset[datasetKey] = make(map[string]bool)
			}
			for entryIndex, entry := range record.Manifest {
				if err := dataset.ValidatePath(entry.Path); err != nil {
					return nil, err
				}
				if blockedInDataset[datasetKey][entry.Path] {
					continue
				}
				if previous, exists := seenInDataset[datasetKey][entry.Path]; exists {
					if previous == entry.Hash {
						continue
					}
					// Two hashes for one path in one dataset cannot be
					// ordered. Suppress the path for this dataset.
					delete(seenInDataset[datasetKey], entry.Path)
					blockedInDataset[datasetKey][entry.Path] = true
					continue
				}
				seenInDataset[datasetKey][entry.Path] = entry.Hash

				candidate := winEntry{
					collection: resolved.collection,
					path:       entry.Path,
					hash:       entry.Hash,
					datasetID:  resolved.id,
					name:       resolved.name,
					position:   resolved.position,
					tie:        ((catalogIndex*1_000_000 + recordIndex) * 1_000_000) + entryIndex,
				}
				original, number, total, isPart := dataset.ParsePartPath(entry.Path)
				if isPart {
					candidate.part = true
					candidate.original = original
					candidate.number = number
					candidate.total = total
					candidate.wholeHash = wholes[original]
				}

				key := resultKey{collection: resolved.collection, path: entry.Path}
				previous, exists := winners[key]
				if !exists || laterCandidate(candidate, previous) {
					winners[key] = candidate
				}
			}
		}
	}

	ordinary := make(map[resultKey]winEntry)
	splits := make(map[resultKey]map[splitKey]*splitGroup)
	for _, candidate := range winners {
		if !candidate.part {
			ordinary[resultKey{collection: candidate.collection, path: candidate.path}] = candidate
			continue
		}
		key := splitKey{
			collection: candidate.collection,
			path:       candidate.original,
			total:      candidate.total,
			whole:      candidate.wholeHash,
		}
		byVersion := splits[resultKey{collection: candidate.collection, path: candidate.original}]
		if byVersion == nil {
			byVersion = make(map[splitKey]*splitGroup)
			splits[resultKey{collection: candidate.collection, path: candidate.original}] = byVersion
		}
		group := byVersion[key]
		if group == nil {
			group = &splitGroup{key: key, parts: make(map[int]winEntry)}
			byVersion[key] = group
		}
		if candidate.position > group.position || (candidate.position == group.position && candidate.tie > group.tie) {
			group.position = candidate.position
			group.tie = candidate.tie
		}
		group.parts[candidate.number] = candidate
	}

	results := make(map[resultKey]SearchResult)
	for key, candidate := range ordinary {
		results[key] = ordinaryResult(candidate)
	}
	for key, versions := range splits {
		best := chooseSplitVersion(versions)
		if best == nil {
			continue
		}
		// A path can be split in one version and ordinary in another. Their
		// manifest paths differ, so the winners above did not compare them:
		// the later add position wins here. One dataset holding both is
		// malformed, and the split version is the deterministic choice.
		if current, exists := ordinary[key]; exists && current.position > best.position {
			continue
		}
		results[key] = splitResult(*best)
	}

	paths := make([]resultKey, 0, len(results))
	for key := range results {
		paths = append(paths, key)
	}
	sort.Slice(paths, func(i, j int) bool {
		if paths[i].collection != paths[j].collection {
			return paths[i].collection < paths[j].collection
		}
		return paths[i].path < paths[j].path
	})

	matches := make([]SearchResult, 0, len(paths))
	for _, key := range paths {
		result := results[key]
		if pattern.MatchString(result.FullPath) {
			matches = append(matches, result)
		}
	}
	return matches, nil
}

func laterCandidate(a, b winEntry) bool {
	if a.position != b.position {
		return a.position > b.position
	}
	if a.datasetID != b.datasetID {
		return a.datasetID > b.datasetID
	}
	if a.hash != b.hash {
		return a.hash > b.hash
	}
	return a.tie > b.tie
}

func ordinaryResult(candidate winEntry) SearchResult {
	return SearchResult{
		Collection: candidate.collection,
		Path:       candidate.path,
		FullPath:   candidate.collection + "/" + candidate.path,
		DatasetID:  candidate.datasetID,
		ID:         candidate.datasetID,
		Dataset:    candidate.datasetID,
		Name:       candidate.name,
		Hash:       candidate.hash,
		WholeHash:  candidate.hash,
	}
}

func chooseSplitVersion(versions map[splitKey]*splitGroup) *splitGroup {
	var best *splitGroup
	for _, group := range versions {
		if best == nil || group.position > best.position ||
			(group.position == best.position && group.tie > best.tie) {
			best = group
		}
	}
	return best
}

func splitResult(group splitGroup) SearchResult {
	result := SearchResult{
		Collection: group.key.collection,
		Path:       group.key.path,
		FullPath:   group.key.collection + "/" + group.key.path,
		Hash:       group.key.whole,
		WholeHash:  group.key.whole,
		Split:      true,
	}
	// The winning dataset is the one that supplies the latest part of this
	// version. Each part still names its own dataset below.
	latest := -1
	for number := 1; number <= group.key.total; number++ {
		candidate, ok := group.parts[number]
		if !ok {
			result.Missing = true
			result.MissingPart = true
			continue
		}
		result.Parts = append(result.Parts, dataset.Part{
			Dataset: candidate.datasetID,
			Hash:    candidate.hash,
			Path:    candidate.path,
			Number:  candidate.number,
			Total:   candidate.total,
		})
		if candidate.position >= latest {
			latest = candidate.position
			result.DatasetID = candidate.datasetID
			result.ID = candidate.datasetID
			result.Dataset = candidate.datasetID
			result.Name = candidate.name
		}
	}
	return result
}

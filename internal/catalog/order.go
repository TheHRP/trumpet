package catalog

import (
	"fmt"

	"github.com/TheHRP/trumpet/internal/index"
)

// Resolve joins the catalog's logical paths to dataset IDs from the verified
// log order. It is the in-memory form of Read's optional log-order argument.
func (c *Catalog) Resolve(order []index.Dataset) error {
	if c == nil {
		return fmt.Errorf("%w: nil catalog", ErrInvalidCatalog)
	}
	return applyReadIDs(c, []any{order})
}

// WithDatasetIDs is Resolve returning a copy.
func (c Catalog) WithDatasetIDs(order []index.Dataset) (Catalog, error) {
	if err := c.Resolve(order); err != nil {
		return c, err
	}
	return c, nil
}

func applyReadIDs(c *Catalog, args []any) error {
	rows, ids, idMap, explicit, err := parseOrderArgs(args)
	if err != nil {
		return err
	}
	if !explicit {
		return nil
	}
	if len(ids) != 0 {
		if len(ids) != len(c.Datasets) {
			return fmt.Errorf("%w: %d IDs for %d catalog datasets", ErrDatasetNotInLog, len(ids), len(c.Datasets))
		}
		for i := range c.Datasets {
			c.Datasets[i].DatasetID = ids[i]
			c.Datasets[i].ID = ids[i]
		}
	}
	if len(idMap) != 0 {
		for i := range c.Datasets {
			id := lookupID(idMap, c.Segment, c.Datasets[i])
			if id == "" {
				return fmt.Errorf("%w: %s", ErrDatasetNotInLog, c.Datasets[i].Name)
			}
			c.Datasets[i].DatasetID = id
			c.Datasets[i].ID = id
		}
	}
	if len(rows) != 0 {
		bare := true
		for _, row := range rows {
			if row.Name != "" || row.Collection != "" {
				bare = false
				break
			}
		}
		if bare && len(rows) == len(c.Datasets) {
			for i := range c.Datasets {
				id := datasetID(rows[i])
				c.Datasets[i].DatasetID = id
				c.Datasets[i].ID = id
			}
		}
		for i := range c.Datasets {
			resolved, err := resolveRecord(c.Datasets[i], c.Segment, rows)
			if err != nil {
				return err
			}
			c.Datasets[i].DatasetID = resolved.id
			c.Datasets[i].ID = resolved.id
			if c.Datasets[i].Collection == "" {
				c.Datasets[i].Collection = resolved.collection
			}
			if c.Datasets[i].Name == "" {
				c.Datasets[i].Name = resolved.name
			}
		}
	}
	return nil
}

type resolvedRecord struct {
	id         string
	name       string
	collection string
	position   int
	orderIndex int
}

func resolveRecord(record Dataset, segment int, rows []index.Dataset) (resolvedRecord, error) {
	id := record.DatasetID
	if id == "" {
		id = record.ID
	}

	if id != "" {
		found := false
		best := resolvedRecord{id: id, name: record.Name, collection: record.Collection, orderIndex: -1}
		for i, row := range rows {
			rowID := datasetID(row)
			if rowID != id {
				continue
			}
			found = true
			if row.Name != "" && record.Name != "" && row.Name != record.Name {
				return best, fmt.Errorf("%w: %s has name %q in the log, not %q", ErrAmbiguousOrder, id, row.Name, record.Name)
			}
			if row.Collection != "" && record.Collection != "" && row.Collection != record.Collection {
				return best, fmt.Errorf("%w: %s has collection %q in the log, not %q", ErrAmbiguousOrder, id, row.Collection, record.Collection)
			}
			candidate := resolvedRecord{
				id:         id,
				name:       firstNonEmpty(row.Name, record.Name),
				collection: firstNonEmpty(row.Collection, record.Collection),
				position:   datasetPosition(row, i),
				orderIndex: i,
			}
			if candidate.position >= best.position {
				best = candidate
			}
		}
		if found {
			return best, nil
		}
		if len(rows) == 0 {
			return resolvedRecord{id: id, name: record.Name, collection: record.Collection, orderIndex: -1}, nil
		}
		return resolvedRecord{}, fmt.Errorf("%w: %s (%s)", ErrDatasetNotInLog, id, record.Name)
	}

	var candidates []resolvedRecord
	for i, row := range rows {
		if row.Name != record.Name || row.Collection != record.Collection {
			continue
		}
		candidates = append(candidates, resolvedRecord{
			id:         datasetID(row),
			name:       row.Name,
			collection: row.Collection,
			position:   datasetPosition(row, i),
			orderIndex: i,
		})
	}
	if len(candidates) == 0 {
		if len(rows) == 0 {
			return resolvedRecord{}, fmt.Errorf("%w: no ID supplied for %s/%s", ErrDatasetNotInLog, record.Collection, record.Name)
		}
		return resolvedRecord{}, fmt.Errorf("%w: %s/%s", ErrDatasetNotInLog, record.Collection, record.Name)
	}

	// A catalog names the add in force in its segment. The current row of a
	// re-added dataset may point at a later segment, so prefer an exact
	// segment match when several rows carry the name.
	best := candidates[0]
	for _, candidate := range candidates[1:] {
		candidateSegment := segmentOf(rows[candidate.orderIndex])
		bestSegment := segmentOf(rows[best.orderIndex])
		better := false
		switch {
		case candidateSegment == segment && bestSegment != segment:
			better = true
		case candidateSegment == segment && bestSegment == segment:
			better = candidate.position > best.position
		case bestSegment == segment:
			better = false
		default:
			better = candidate.position > best.position
		}
		if better {
			best = candidate
		}
	}
	return best, nil
}

func parseOrderArgs(args []any) (rows []index.Dataset, ids []string, idMap map[string]string, explicit bool, err error) {
	for _, arg := range args {
		switch value := arg.(type) {
		case nil:
			continue
		case []index.Dataset:
			rows = append(rows, value...)
			explicit = true
		case index.LogState:
			rows = append(rows, value.Datasets...)
			explicit = true
		case *index.LogState:
			if value != nil {
				rows = append(rows, value.Datasets...)
				explicit = true
			}
		case []string:
			ids = append(ids, value...)
			explicit = true
		case map[string]string:
			if idMap == nil {
				idMap = make(map[string]string)
			}
			for key, id := range value {
				idMap[key] = id
			}
			explicit = true
		case []Dataset:
			for i, record := range value {
				rows = append(rows, index.Dataset{
					DatasetID:   firstNonEmpty(record.DatasetID, record.ID),
					ID:          firstNonEmpty(record.DatasetID, record.ID),
					Name:        record.Name,
					Collection:  record.Collection,
					AddPosition: i + 1,
				})
			}
			explicit = true
		default:
			return nil, nil, nil, false, fmt.Errorf("%w: unsupported log order %T", ErrInvalidCatalog, arg)
		}
	}
	return rows, ids, idMap, explicit, nil
}

func lookupID(ids map[string]string, segment int, record Dataset) string {
	keys := []string{
		record.Name,
		fmt.Sprintf("%d/%s", segment, record.Name),
		record.Collection + "/" + record.Name,
		record.DatasetID,
		record.ID,
	}
	for _, key := range keys {
		if key != "" && ids[key] != "" {
			return ids[key]
		}
	}
	// Also accept a map written as ID -> torrent name.
	for id, name := range ids {
		if name == record.Name {
			return id
		}
	}
	return ""
}

func datasetID(dataset index.Dataset) string {
	if dataset.DatasetID != "" {
		return dataset.DatasetID
	}
	return dataset.ID
}

func datasetPosition(dataset index.Dataset, fallback int) int {
	if dataset.AddPosition != 0 {
		return dataset.AddPosition
	}
	if dataset.AddEntryPosition != 0 {
		return dataset.AddEntryPosition
	}
	if dataset.Position != 0 {
		return dataset.Position
	}
	return fallback + 1
}

func segmentOf(dataset index.Dataset) int {
	if dataset.AddSegment != 0 {
		return dataset.AddSegment
	}
	return dataset.Segment
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

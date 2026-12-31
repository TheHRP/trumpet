package index

import (
	"fmt"
	"sort"
)

// DatasetStatus is a dataset's current status in the log state.
type DatasetStatus string

const (
	StatusListed  DatasetStatus = "listed"
	StatusRetired DatasetStatus = "retired"
	StatusDeleted DatasetStatus = "deleted"
	StatusVoided  DatasetStatus = "voided"

	// Short aliases for the four statuses.
	Listed  = StatusListed
	Retired = StatusRetired
	Deleted = StatusDeleted
	Voided  = StatusVoided

	DatasetListed  = StatusListed
	DatasetRetired = StatusRetired
	DatasetDeleted = StatusDeleted
	DatasetVoided  = StatusVoided

	ListedStatus  = StatusListed
	RetiredStatus = StatusRetired
	DeletedStatus = StatusDeleted
	VoidedStatus  = StatusVoided
)

// String returns the status word used by the design.
func (s DatasetStatus) String() string { return string(s) }

// Valid reports whether s is one of the four defined statuses.
func (s DatasetStatus) Valid() bool {
	switch s {
	case StatusListed, StatusRetired, StatusDeleted, StatusVoided:
		return true
	default:
		return false
	}
}

// Dataset is one dataset's current row in the log state. Positions are
// 1-based entry positions in the verified log. The type deliberately has no
// time field: quarantine and other timers start from the client's own
// first-seen records, not from a signer's clock.
type Dataset struct {
	DatasetID string
	// ID is an alias for DatasetID.
	ID string

	Name       string
	Size       int64
	Collection string
	Weight     int64

	// AddPosition is the position of the effective add entry that supplied
	// this row. Position and AddEntryPosition are aliases for it.
	AddPosition      int
	Position         int
	AddEntryPosition int
	// AddSegment is the segment containing AddPosition, when the verified
	// log supplied segment numbers. Segment is an alias for it.
	AddSegment int
	Segment    int

	Status DatasetStatus

	// DeletePosition is set only when Status is deleted. CoSigned reports
	// that this delete carries the operator and a majority of the trustees.
	DeletePosition      int
	DeleteEntryPosition int
	CoSigned            bool
	CoSignedDelete      bool

	// VoidPosition is set only when Status is voided.
	VoidPosition      int
	VoidEntryPosition int
}

// DatasetState and LogDataset are aliases for Dataset.
type DatasetState = Dataset
type LogDataset = Dataset

// LogIssue reports an operation that had no effect because its target does
// not exist in the verified log. Positions are 1-based.
type LogIssue struct {
	Position      int
	EntryPosition int
	Index         int
	EntryHash     string
	Hash          string
	Kind          Kind
	EntryKind     Kind
	DatasetID     string
	Target        string
	Reason        string
}

// Issue and StateIssue are aliases for LogIssue.
type Issue = LogIssue
type StateIssue = LogIssue

// Status is an alias for DatasetStatus.
type Status = DatasetStatus

func (i LogIssue) String() string {
	if i.Position > 0 {
		return fmt.Sprintf("entry %d: %s", i.Position, i.Reason)
	}
	return i.Reason
}

// Collection is one collection and every dataset of that collection in log
// order. It includes every status; callers choose the statuses they use.
type Collection struct {
	Name       string
	Collection string
	Datasets   []Dataset
}

// CollectionState and CollectionDatasets are aliases for Collection.
type CollectionState = Collection
type CollectionDatasets = Collection

// LogState is the result of folding a verified log. Datasets is in log
// order. Issues reports operations whose target is not in the log. Ignored
// carries the verification marks from TOOT-27; ignored entries never appear
// in Datasets.
//
// The zero value is an empty state.
type LogState struct {
	Datasets []Dataset
	Issues   []LogIssue
	// Reports, Problems and Warnings are aliases for Issues.
	Reports  []LogIssue
	Problems []LogIssue
	Warnings []LogIssue
	Ignored  []IgnoredEntry
}

// State is an alias for LogState.
type State = LogState

type logAddition struct {
	position   int
	segment    int
	name       string
	size       int64
	collection string
	weight     int64
}

type datasetFold struct {
	id      string
	known   bool
	current *logStateNode
	lastAdd *logAddition
}

type logStateNode struct {
	kind           DatasetStatus
	add            *logAddition
	previous       *logStateNode
	deletePosition int
	coSigned       bool
	voidPosition   int

	cancelled    bool
	resolvedVoid *logStateNode
}

type logEntryRecord struct {
	kind    Kind
	dataset *datasetFold
	node    *logStateNode

	voided bool
}

// FoldLog folds a verified log into the current list of datasets. The
// preferred argument is a Log, a *Log, or the []LogEntry statuses returned
// by TOOT-27's verifier. For convenience it also accepts []Entry, treating
// every entry as verified and not ignored. Extra arguments may be
// []IgnoredEntry, []LogEntry, []bool, []int (1-based ignored positions), or
// maps/lists of ignored entry hashes, to supply the marks separately.
//
// FoldLog is pure: it reads no clock, file or network, and does not mutate
// its input. It trusts the verifier's ignored marks rather than deciding
// authorization again.
func FoldLog(inputs ...any) LogState {
	if len(inputs) == 1 {
		if state, ok := inputs[0].(LogState); ok {
			return cloneLogState(state)
		}
	}
	statuses := normalizeLogStateInputs(inputs)
	return foldLogStatuses(statuses)
}

// FoldVerifiedLog is an alias for FoldLog.
func FoldVerifiedLog(inputs ...any) LogState { return FoldLog(inputs...) }

// FoldEntries is an alias for FoldLog.
func FoldEntries(inputs ...any) LogState { return FoldLog(inputs...) }

// Fold is an alias for FoldLog.
func Fold(inputs ...any) LogState { return FoldLog(inputs...) }

// BuildLogState is an alias for FoldLog.
func BuildLogState(inputs ...any) LogState { return FoldLog(inputs...) }

// BuildState is an alias for FoldLog.
func BuildState(inputs ...any) LogState { return FoldLog(inputs...) }

// NewLogState is an alias for FoldLog.
func NewLogState(inputs ...any) LogState { return FoldLog(inputs...) }

// NewState is an alias for FoldLog.
func NewState(inputs ...any) LogState { return FoldLog(inputs...) }

// FoldState is an alias for FoldLog.
func FoldState(inputs ...any) LogState { return FoldLog(inputs...) }

// FoldLogEntries is an alias for FoldLog.
func FoldLogEntries(inputs ...any) LogState { return FoldLog(inputs...) }

// FoldVerifiedEntries is an alias for FoldLog.
func FoldVerifiedEntries(inputs ...any) LogState { return FoldLog(inputs...) }

// LogStateFrom is an alias for FoldLog.
func LogStateFrom(inputs ...any) LogState { return FoldLog(inputs...) }

// LogStateFromEntries is an alias for FoldLog.
func LogStateFromEntries(inputs ...any) LogState { return FoldLog(inputs...) }

// State folds the verified log into its dataset state.
func (l Log) State() LogState { return FoldLog(l) }

// LogState folds the verified log into its dataset state.
func (l Log) LogState() LogState { return FoldLog(l) }

// Fold folds the verified log into its dataset state.
func (l Log) Fold() LogState { return FoldLog(l) }

func cloneLogState(state LogState) LogState {
	clone := state
	clone.Datasets = append([]Dataset(nil), state.Datasets...)
	clone.Issues = append([]LogIssue(nil), state.Issues...)
	clone.Reports = append([]LogIssue(nil), state.Reports...)
	clone.Problems = append([]LogIssue(nil), state.Problems...)
	clone.Warnings = append([]LogIssue(nil), state.Warnings...)
	clone.Ignored = append([]IgnoredEntry(nil), state.Ignored...)
	return clone
}

func normalizeLogStateInputs(inputs []any) []LogEntry {
	if len(inputs) == 0 || inputs[0] == nil {
		return nil
	}

	var statuses []LogEntry
	switch value := inputs[0].(type) {
	case Log:
		statuses = logStatusesForFold(value)
	case *Log:
		if value != nil {
			statuses = logStatusesForFold(*value)
		}
	case []LogEntry:
		statuses = append([]LogEntry(nil), value...)
	case []Entry:
		statuses = make([]LogEntry, len(value))
		for i, entry := range value {
			statuses[i] = LogEntry{Entry: entry}
		}
	default:
		return nil
	}

	for _, extra := range inputs[1:] {
		applyIgnoredMarks(statuses, extra)
	}
	for i := range statuses {
		position := statuses[i].Position
		if position == 0 {
			position = statuses[i].Number
		}
		if position == 0 {
			position = i + 1
		}
		statuses[i].Position = position
		statuses[i].Number = position
		statuses[i].Index = i
		if statuses[i].Hash == "" {
			statuses[i].Hash = statuses[i].Entry.Hash()
		}
		if !statuses[i].Ignored && !statuses[i].Authorized && statuses[i].Reason != "" {
			statuses[i].Ignored = true
		}
	}
	return statuses
}

func logStatusesForFold(log Log) []LogEntry {
	n := len(log.Entries)
	var statuses []LogEntry
	switch {
	case len(log.EntryInfo) > 0 && (n == 0 || len(log.EntryInfo) == n):
		statuses = append([]LogEntry(nil), log.EntryInfo...)
		if n == 0 {
			n = len(statuses)
		}
	default:
		statuses = make([]LogEntry, n)
		for i, entry := range log.Entries {
			statuses[i] = LogEntry{Entry: entry}
		}
		for i := 0; i < len(log.EntryInfo) && i < len(statuses); i++ {
			statuses[i] = log.EntryInfo[i]
		}
	}

	// A Log built by hand may carry entries without EntryInfo. Fill the
	// entry value in that case, and take segment numbers from Segments.
	for i := range statuses {
		if i < len(log.Entries) && statuses[i].Entry.Hash() == "" {
			statuses[i].Entry = log.Entries[i]
		}
	}
	segmentAt := make(map[int]int)
	nextPosition := 1
	for _, segment := range log.Segments {
		first := segment.FirstPosition
		if first == 0 {
			first = nextPosition
		}
		for i := range segment.Entries {
			segmentAt[first+i] = segment.Number
		}
		nextPosition = first + len(segment.Entries)
	}
	for i := range statuses {
		if segment := segmentAt[i+1]; segment != 0 {
			statuses[i].Segment = segment
		}
	}

	// Log.Ignored duplicates EntryInfo's marks. Applying it as well keeps a
	// hand-built Log honest when only the report was supplied.
	for _, ignored := range log.Ignored {
		position := ignored.Position
		if position == 0 {
			position = ignored.Number
		}
		if position == 0 {
			position = ignored.Index + 1
		}
		if position < 1 || position > len(statuses) {
			continue
		}
		statuses[position-1].Ignored = true
		if statuses[position-1].Reason == "" {
			statuses[position-1].Reason = ignored.Reason
		}
	}
	return statuses
}

func applyIgnoredMarks(statuses []LogEntry, extra any) {
	mark := func(index int, reason string) {
		if index < 0 || index >= len(statuses) {
			return
		}
		statuses[index].Ignored = true
		if statuses[index].Reason == "" {
			statuses[index].Reason = reason
		}
	}

	switch value := extra.(type) {
	case []LogEntry:
		for i, status := range value {
			if status.Ignored {
				mark(i, status.Reason)
			}
		}
	case []IgnoredEntry:
		for _, ignored := range value {
			index := ignored.Position
			if index == 0 {
				index = ignored.Number
			}
			if index == 0 {
				index = ignored.Index
			} else {
				index--
			}
			if index < 0 {
				index = -1
			}
			mark(index, ignored.Reason)
		}
	case []bool:
		for i, ignored := range value {
			if ignored {
				mark(i, "ignored")
			}
		}
	case []int:
		for _, position := range value {
			mark(position-1, "ignored")
		}
	case map[int]bool:
		for position, ignored := range value {
			if ignored {
				mark(position-1, "ignored")
			}
		}
	case map[string]bool:
		for i := range statuses {
			hash := statuses[i].Hash
			if hash == "" {
				hash = statuses[i].Entry.Hash()
			}
			if value[hash] {
				mark(i, "ignored")
			}
		}
	case []string:
		ignoredHashes := make(map[string]bool, len(value))
		for _, hash := range value {
			ignoredHashes[hash] = true
		}
		for i := range statuses {
			hash := statuses[i].Hash
			if hash == "" {
				hash = statuses[i].Entry.Hash()
			}
			if ignoredHashes[hash] {
				mark(i, "ignored")
			}
		}
	}
}

// FrozenDatasets returns the datasets that only adds ignored for a freeze list. A
// client can have one on disk from before the freeze. It is no longer listed, so
// it comes back as retired: not wanted, but held until an eviction. A delete or
// void of it that counts still gives its status.
func FrozenDatasets(log Log) []Dataset {
	statuses := logStatusesForFold(log)
	frozen := make(map[string]bool)
	for i := range statuses {
		// The first add is enough to know the dataset. A later one must not undo a
		// delete between them.
		if id := statuses[i].Entry.DatasetID; statuses[i].Frozen && statuses[i].Entry.Kind == KindAdd && !frozen[id] {
			statuses[i].Ignored = false
			frozen[id] = true
		}
	}
	if len(frozen) == 0 {
		return nil
	}
	listed := make(map[string]bool)
	for _, dataset := range FoldLog(log).Datasets {
		listed[dataset.DatasetID] = true
	}
	var datasets []Dataset
	for _, dataset := range foldLogStatuses(statuses).Datasets {
		if listed[dataset.DatasetID] {
			continue
		}
		if dataset.Status == StatusListed {
			dataset.Status = StatusRetired
		}
		datasets = append(datasets, dataset)
	}
	return datasets
}

func foldLogStatuses(statuses []LogEntry) LogState {
	state := LogState{}
	datasets := make(map[string]*datasetFold)
	order := make([]*datasetFold, 0)
	records := make(map[string]*logEntryRecord)

	for i := range statuses {
		status := &statuses[i]
		entry := status.Entry
		position := status.Position
		segment := status.Segment
		hash := status.Hash
		if hash == "" {
			hash = entry.Hash()
		}

		record := &logEntryRecord{kind: entry.Kind}

		if status.Ignored {
			// Ignored entries stay addressable by hash so a later void can
			// name them, but they have no effect on the fold.
			records[hash] = record
			continue
		}

		switch entry.Kind {
		case KindAdd:
			foldAdd(&state, datasets, &order, entry, position, segment, record)

		case KindRetire:
			dataset := datasets[entry.DatasetID]
			if dataset == nil || !dataset.known {
				state.addIssue(position, hash, entry.Kind, entry.DatasetID, "", "retire names an unknown dataset")
				break
			}
			record.dataset = dataset
			if dataset.current == nil {
				break
			}
			switch dataset.current.kind {
			case StatusListed, StatusRetired:
				node := &logStateNode{
					kind:     StatusRetired,
					add:      dataset.lastAdd,
					previous: dataset.current,
				}
				dataset.current = node
				record.node = node
			}

		case KindDelete:
			dataset := datasets[entry.DatasetID]
			if dataset == nil || !dataset.known {
				state.addIssue(position, hash, entry.Kind, entry.DatasetID, "", "delete names an unknown dataset")
				break
			}
			record.dataset = dataset
			node := &logStateNode{
				kind:           StatusDeleted,
				add:            dataset.lastAdd,
				previous:       dataset.current,
				deletePosition: position,
				coSigned:       DeleteCoSigned(entry),
			}
			dataset.current = node
			record.node = node

		case KindVoid:
			targetHash := entry.Target
			if targetHash == "" {
				targetHash = entry.TargetHash
			}
			target := records[targetHash]
			if target == nil {
				state.addIssue(position, hash, entry.Kind, "", targetHash, "void names an entry that does not exist")
				break
			}
			record.dataset = target.dataset
			if target.voided {
				// Repeated voids are idempotent.
				break
			}
			target.voided = true
			if target.kind != KindAdd && target.kind != KindRetire && target.kind != KindDelete {
				state.addIssue(position, hash, entry.Kind, target.datasetID(), targetHash, "void target is not an add, retire or delete")
				break
			}
			if target.node == nil {
				// The entry exists but had no effect of its own, so there is
				// no state to cancel.
				break
			}

			target.node.cancelled = true
			if target.dataset == nil || target.dataset.current != target.node {
				// Cancelling a non-current entry leaves today's status
				// untouched, but it is skipped if a later void restores
				// through it.
				break
			}

			switch target.node.kind {
			case StatusListed:
				voided := &logStateNode{
					kind:         StatusVoided,
					add:          target.node.add,
					voidPosition: position,
				}
				target.node.resolvedVoid = voided
				target.dataset.current = voided
			case StatusRetired, StatusDeleted:
				target.dataset.current = resolveLogStateNode(target.node.previous, position)
			}
		}

		records[hash] = record
	}

	state.Datasets = make([]Dataset, 0, len(order))
	for _, dataset := range order {
		row := Dataset{
			DatasetID: dataset.id,
			ID:        dataset.id,
		}
		add := dataset.lastAdd
		if dataset.current != nil && dataset.current.add != nil {
			add = dataset.current.add
		}
		if add != nil {
			row.Name = add.name
			row.Size = add.size
			row.Collection = add.collection
			row.Weight = add.weight
			row.AddPosition = add.position
			row.Position = add.position
			row.AddEntryPosition = add.position
			row.AddSegment = add.segment
			row.Segment = add.segment
		}
		if dataset.current != nil {
			row.Status = dataset.current.kind
			switch dataset.current.kind {
			case StatusDeleted:
				row.DeletePosition = dataset.current.deletePosition
				row.DeleteEntryPosition = dataset.current.deletePosition
				row.CoSigned = dataset.current.coSigned
				row.CoSignedDelete = dataset.current.coSigned
			case StatusVoided:
				row.VoidPosition = dataset.current.voidPosition
				row.VoidEntryPosition = dataset.current.voidPosition
			}
		}
		state.Datasets = append(state.Datasets, row)
	}

	for _, status := range statuses {
		if !status.Ignored {
			continue
		}
		state.Ignored = append(state.Ignored, IgnoredEntry{
			Entry:           status.Entry,
			Position:        status.Position,
			Number:          status.Position,
			Index:           status.Index,
			Segment:         status.Segment,
			SegmentPosition: status.SegmentPosition,
			Hash:            status.Hash,
			Reason:          status.Reason,
		})
	}
	state.Reports = append([]LogIssue(nil), state.Issues...)
	state.Problems = append([]LogIssue(nil), state.Issues...)
	state.Warnings = append([]LogIssue(nil), state.Issues...)
	return state
}

func (s *LogState) addIssue(position int, hash string, kind Kind, datasetID, target, reason string) {
	issue := LogIssue{
		Position:      position,
		EntryPosition: position,
		Index:         position - 1,
		EntryHash:     hash,
		Hash:          hash,
		Kind:          kind,
		EntryKind:     kind,
		DatasetID:     datasetID,
		Target:        target,
		Reason:        reason,
	}
	s.Issues = append(s.Issues, issue)
}

func (r *logEntryRecord) datasetID() string {
	if r == nil || r.dataset == nil {
		return ""
	}
	return r.dataset.id
}

func foldAdd(state *LogState, datasets map[string]*datasetFold, order *[]*datasetFold, entry Entry, position, segment int, record *logEntryRecord) {
	dataset := datasets[entry.DatasetID]
	if dataset != nil && dataset.known {
		record.dataset = dataset
		if dataset.current != nil && dataset.current.kind == StatusListed {
			// An add for a listed dataset is ignored. It cannot change the
			// name, weight, size, collection or add position.
			return
		}
		if dataset.lastAdd != nil &&
			(dataset.lastAdd.name != entry.Name ||
				dataset.lastAdd.size != entry.Size ||
				dataset.lastAdd.collection != entry.Collection) {
			state.addIssue(position, entry.Hash(), entry.Kind, entry.DatasetID, "", "add after a takedown must repeat the previous name, size and collection")
			return
		}
	} else {
		dataset = &datasetFold{id: entry.DatasetID}
		datasets[entry.DatasetID] = dataset
		*order = append(*order, dataset)
	}

	add := &logAddition{
		position:   position,
		segment:    segment,
		name:       entry.Name,
		size:       entry.Size,
		collection: entry.Collection,
		weight:     entry.Weight,
	}
	dataset.known = true
	dataset.lastAdd = add
	node := &logStateNode{
		kind:     StatusListed,
		add:      add,
		previous: dataset.current,
	}
	dataset.current = node
	record.dataset = dataset
	record.node = node
}

func resolveLogStateNode(node *logStateNode, voidPosition int) *logStateNode {
	if node == nil || !node.cancelled {
		return node
	}
	switch node.kind {
	case StatusVoided:
		return node
	case StatusListed:
		// A state supplied by a voided add is voided, not listed. The
		// reveal is cached because it is the state's first actual voided
		// form; the void that exposes it supplies the position.
		if node.resolvedVoid == nil {
			node.resolvedVoid = &logStateNode{
				kind:         StatusVoided,
				add:          node.add,
				voidPosition: voidPosition,
			}
		}
		return node.resolvedVoid
	case StatusRetired, StatusDeleted:
		return resolveLogStateNode(node.previous, voidPosition)
	default:
		return node
	}
}

// DeleteCoSigned reports whether entry is a delete with more than one distinct
// valid signature. An authorised delete has either the operator's signature
// alone or the emergency-erase shape, the operator and a majority of the
// trustees. It does not decide authorization; that belongs to TOOT-27.
func DeleteCoSigned(entry Entry) bool {
	return entry.Kind == KindDelete && len(entry.Signers()) > 1
}

// IsCoSignedDelete is an alias for DeleteCoSigned.
func IsCoSignedDelete(entry Entry) bool { return DeleteCoSigned(entry) }

// Dataset returns the dataset with id, if the log has an effective add for
// it.
func (s LogState) Dataset(id string) (Dataset, bool) {
	for _, dataset := range s.Datasets {
		if dataset.DatasetID == id {
			return dataset, true
		}
	}
	return Dataset{}, false
}

// DatasetByID is an alias for Dataset.
func (s LogState) DatasetByID(id string) (Dataset, bool) { return s.Dataset(id) }

// Listed returns the datasets whose current status is listed, in log order.
func (s LogState) Listed() []Dataset {
	return s.ByStatus(StatusListed)
}

// ListedDatasets is an alias for Listed.
func (s LogState) ListedDatasets() []Dataset { return s.Listed() }

// ByStatus returns the datasets with status, in log order.
func (s LogState) ByStatus(status DatasetStatus) []Dataset {
	out := make([]Dataset, 0)
	for _, dataset := range s.Datasets {
		if dataset.Status == status {
			out = append(out, dataset)
		}
	}
	return out
}

// DatasetIDs returns every dataset ID in log order.
func (s LogState) DatasetIDs() []string {
	ids := make([]string, 0, len(s.Datasets))
	for _, dataset := range s.Datasets {
		ids = append(ids, dataset.DatasetID)
	}
	return ids
}

// Collections returns every collection with its datasets, ordered by each
// collection's first appearance in the log.
func (s LogState) Collections() []Collection {
	return Collections(s.Datasets)
}

// CollectionNames returns the collection names in first-appearance order.
func (s LogState) CollectionNames() []string {
	collections := s.Collections()
	names := make([]string, 0, len(collections))
	for _, collection := range collections {
		names = append(names, collection.Name)
	}
	return names
}

// CollectionMap returns the datasets of each collection. Use Collections or
// CollectionNames when deterministic order matters.
func (s LogState) CollectionMap() map[string][]Dataset {
	out := make(map[string][]Dataset)
	for _, collection := range s.Collections() {
		out[collection.Name] = append([]Dataset(nil), collection.Datasets...)
	}
	return out
}

// DatasetsInCollection returns the datasets of one collection in log order.
func (s LogState) DatasetsInCollection(name string) []Dataset {
	return DatasetsInCollection(s.Datasets, name)
}

// DatasetsForCollection is an alias for DatasetsInCollection.
func (s LogState) DatasetsForCollection(name string) []Dataset {
	return s.DatasetsInCollection(name)
}

// CollectionDatasets is an alias for DatasetsInCollection.
func (s LogState) CollectionDatasets(name string) []Dataset {
	return s.DatasetsInCollection(name)
}

// DatasetsInSegment returns every dataset whose current add entry is in
// segment, in log order. Catalogs are built when their segment is appended,
// so the add in force at that point is the one the catalog describes.
func (s LogState) DatasetsInSegment(segment int) []Dataset {
	return DatasetsInSegment(s.Datasets, segment)
}

// InSegment is an alias for DatasetsInSegment.
func (s LogState) InSegment(segment int) []Dataset { return s.DatasetsInSegment(segment) }

// DatasetsForSegment is an alias for DatasetsInSegment.
func (s LogState) DatasetsForSegment(segment int) []Dataset {
	return s.DatasetsInSegment(segment)
}

// SegmentDatasets is an alias for DatasetsInSegment.
func (s LogState) SegmentDatasets(segment int) []Dataset {
	return s.DatasetsInSegment(segment)
}

// OrdinaryDatasetsInSegment is DatasetsInSegment without the reserved
// catalog collection. A catalog never describes another catalog.
func (s LogState) OrdinaryDatasetsInSegment(segment int) []Dataset {
	all := s.DatasetsInSegment(segment)
	out := make([]Dataset, 0, len(all))
	for _, dataset := range all {
		if dataset.Collection != "catalog" {
			out = append(out, dataset)
		}
	}
	return out
}

// LaterWinsOrder returns a copy in ascending add-position order. A caller
// resolving the same path in two manifests can apply the rows in this order:
// the later add wins.
func (s LogState) LaterWinsOrder() []Dataset {
	return LaterWinsOrder(s.Datasets)
}

// LaterWins is an alias for LaterWinsOrder.
func (s LogState) LaterWins() []Dataset { return s.LaterWinsOrder() }

// LogOrder is an alias for LaterWinsOrder.
func (s LogState) LogOrder() []Dataset { return s.LaterWinsOrder() }

// LaterOrder is an alias for LaterWinsOrder.
func (s LogState) LaterOrder() []Dataset { return s.LaterWinsOrder() }

// Collections returns every collection in first-appearance order, each with
// its datasets in the order given.
func Collections(datasets []Dataset) []Collection {
	collections := make([]Collection, 0)
	indexByName := make(map[string]int)
	for _, dataset := range datasets {
		index, exists := indexByName[dataset.Collection]
		if !exists {
			index = len(collections)
			indexByName[dataset.Collection] = index
			collections = append(collections, Collection{
				Name:       dataset.Collection,
				Collection: dataset.Collection,
			})
		}
		collections[index].Datasets = append(collections[index].Datasets, dataset)
	}
	return collections
}

// DatasetsInCollection returns the datasets of one collection in the order
// given.
func DatasetsInCollection(datasets []Dataset, name string) []Dataset {
	out := make([]Dataset, 0)
	for _, dataset := range datasets {
		if dataset.Collection == name {
			out = append(out, dataset)
		}
	}
	return out
}

// DatasetsInSegment returns the datasets whose current add position is in
// segment. A LogState method also knows about earlier effective adds; this
// slice form uses the AddSegment/Segment field.
func DatasetsInSegment(datasets []Dataset, segment int) []Dataset {
	out := make([]Dataset, 0)
	for _, dataset := range datasets {
		addSegment := dataset.AddSegment
		if addSegment == 0 {
			addSegment = dataset.Segment
		}
		if addSegment == segment {
			out = append(out, dataset)
		}
	}
	return out
}

// DatasetsForSegment is an alias for DatasetsInSegment.
func DatasetsForSegment(datasets []Dataset, segment int) []Dataset {
	return DatasetsInSegment(datasets, segment)
}

// LaterWinsOrder returns a copy in ascending add-position order. The later
// add is last, so a caller can let each later manifest overwrite an earlier
// one for the same collection and path.
func LaterWinsOrder(datasets []Dataset) []Dataset {
	out := append([]Dataset(nil), datasets...)
	sort.SliceStable(out, func(i, j int) bool {
		return addPosition(out[i]) < addPosition(out[j])
	})
	return out
}

// LogOrder is an alias for LaterWinsOrder.
func LogOrder(datasets []Dataset) []Dataset { return LaterWinsOrder(datasets) }

// CompareLogOrder compares the add positions of a and b. It returns -1 when
// a is earlier, +1 when a is later, and 0 when they have the same position.
func CompareLogOrder(a, b Dataset) int {
	left, right := addPosition(a), addPosition(b)
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}

// LaterDataset returns the dataset whose add is later in the log. When the
// positions are equal it returns b, the later argument.
func LaterDataset(a, b Dataset) Dataset {
	if addPosition(a) > addPosition(b) {
		return a
	}
	return b
}

func addPosition(dataset Dataset) int {
	if dataset.AddPosition != 0 {
		return dataset.AddPosition
	}
	if dataset.AddEntryPosition != 0 {
		return dataset.AddEntryPosition
	}
	return dataset.Position
}

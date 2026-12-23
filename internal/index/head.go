package index

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	// HeadVersion is the only offline head-handoff format version defined.
	HeadVersion = 1
	// HeadMagic is the first line of an offline head handoff.
	HeadMagic = "trumpet-head 1"
	// HeadFileName is the conventional name of the handoff in the design.
	HeadFileName = "trumpet-head.txt"
)

var (
	// ErrHeadFormat marks a malformed offline head handoff.
	ErrHeadFormat = errors.New("index: malformed head handoff")
	// ErrHeadVersion marks an unsupported head-handoff version.
	ErrHeadVersion = fmt.Errorf("%w: unsupported head handoff version", ErrHeadFormat)
)

// HeadDataset is one dataset row in the offline handoff. The row gives an
// offline signer the human-readable name of a dataset it may name.
type HeadDataset struct {
	DatasetID string
	ID        string
	Name      string
	Status    DatasetStatus
}

// HeadEntry is one entry row in the offline handoff. Target is the dataset ID
// for add, retire and delete, the target entry hash for void, and "-" for an
// unknown kind.
type HeadEntry struct {
	Position  int
	Hash      string
	Kind      Kind
	RawKind   string
	DatasetID string
	Target    string
}

// HeadExport is the versioned text handoff from the ingest machine to the
// offline machine that holds the operator key. It is not signed and grants no
// authority: append rechecks every entry against the log and key history it
// actually holds.
type HeadExport struct {
	Version     int
	Feed        string
	Head        string
	Entries     int
	NextSegment int
	Operator    string
	Datasets    []HeadDataset
	EntryList   []HeadEntry
	ExtraFields []Field
}

// HeadHandoff is an alias for HeadExport.
type HeadHandoff = HeadExport

// BuildHeadExport builds the handoff for a verified log and the key set that
// authorized it. Dataset rows are sorted by dataset ID and entry rows by
// log position, as the format requires.
func BuildHeadExport(rootID string, log Log, set keys.KeySet) (HeadExport, error) {
	head := HeadExport{
		Version:     HeadVersion,
		Feed:        rootID,
		Head:        log.Head,
		Entries:     len(log.Entries),
		NextSegment: len(log.Segments) + 1,
		Operator:    keys.EncodePublicKey(set.OperatorKey),
	}
	if head.Feed == "" {
		head.Feed = log.StartingHash
	}
	if head.Head == "" {
		head.Head = head.Feed
	}
	if head.NextSegment < 1 {
		head.NextSegment = 1
	}
	if len(set.OperatorKey) != keys.PublicKeySize {
		return HeadExport{}, fmt.Errorf("%w: the key set has no operator key", ErrHeadFormat)
	}

	for i, entry := range log.Entries {
		hash := entry.Hash()
		if hash == "" {
			return HeadExport{}, fmt.Errorf("%w: entry %d has no entry hash", ErrHeadFormat, i+1)
		}
		row := HeadEntry{
			Position: i + 1,
			Hash:     hash,
			Kind:     entry.Kind,
			RawKind:  entry.RawKind,
		}
		switch entry.Kind {
		case KindAdd, KindRetire, KindDelete:
			row.DatasetID = entry.DatasetID
			if err := validateDatasetID(entry.DatasetID); err == nil {
				row.Target = entry.DatasetID
			} else {
				// An invalid entry is still in the chain. Its row uses
				// the same placeholder as an unknown kind, so the
				// handoff can carry it without inventing a target.
				row.Target = "-"
			}
		case KindVoid:
			target := entry.Target
			if target == "" {
				target = entry.TargetHash
			}
			if err := validateEntryHash(target); err == nil {
				row.Target = target
			} else {
				row.Target = "-"
			}
		default:
			if row.RawKind == "" {
				row.RawKind = entry.RawKind
			}
			if row.RawKind == "" {
				row.RawKind = "-"
			}
			row.Target = "-"
		}
		head.EntryList = append(head.EntryList, row)
	}

	head.Datasets = headDatasetRows(log.State().Datasets)
	return head, head.Validate()
}

func headDatasetRows(datasets []Dataset) []HeadDataset {
	rows := make([]HeadDataset, 0, len(datasets))
	for _, dataset := range datasets {
		if !dataset.Status.Valid() {
			// A fold can leave a row with no current state after a
			// cancellation chain. It has no status an offline command
			// can act on, so it is not a handoff dataset row.
			continue
		}
		rows = append(rows, HeadDataset{
			DatasetID: dataset.DatasetID,
			ID:        dataset.DatasetID,
			Name:      dataset.Name,
			Status:    dataset.Status,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].DatasetID < rows[j].DatasetID })
	return rows
}

// BuildHeadHandoff is an alias for BuildHeadExport.
func BuildHeadHandoff(rootID string, log Log, set keys.KeySet) (HeadExport, error) {
	return BuildHeadExport(rootID, log, set)
}

// HeadExportFromDirectory builds the handoff from a verified index directory.
func HeadExportFromDirectory(verified DirectoryVerification) (HeadExport, error) {
	return BuildHeadExport(verified.Root.StatementID(), verified.Log, verified.KeySet)
}

// Encode returns the canonical text form of the handoff, ending in LF.
func (h HeadExport) Encode() []byte {
	encoded, err := h.EncodeE()
	if err != nil {
		return nil
	}
	return encoded
}

// EncodeE is Encode with the validation error returned.
func (h HeadExport) EncodeE() ([]byte, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString(HeadMagic)
	out.WriteByte('\n')
	out.WriteString("feed=")
	out.WriteString(h.Feed)
	out.WriteString(" head=")
	out.WriteString(h.Head)
	out.WriteString(" entries=")
	out.WriteString(strconv.Itoa(h.Entries))
	out.WriteString(" next-segment=")
	out.WriteString(strconv.Itoa(h.NextSegment))
	out.WriteString(" operator=")
	out.WriteString(h.Operator)
	for _, field := range h.ExtraFields {
		out.WriteByte(' ')
		out.WriteString(field.Name)
		out.WriteByte('=')
		out.WriteString(field.Value)
	}
	out.WriteByte('\n')

	datasets := append([]HeadDataset(nil), h.Datasets...)
	sort.Slice(datasets, func(i, j int) bool { return headDatasetID(datasets[i]) < headDatasetID(datasets[j]) })
	for _, dataset := range datasets {
		fmt.Fprintf(&out, "dataset %s %s %s\n", headDatasetID(dataset), dataset.Name, dataset.Status)
	}
	entries := append([]HeadEntry(nil), h.EntryList...)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Position < entries[j].Position })
	for _, entry := range entries {
		target := h.targetValue(entry)
		if target == "" {
			switch entry.Kind {
			case KindVoid:
				target = entry.Target
			default:
				target = entry.DatasetID
			}
		}
		kind := entry.RawKind
		if kind == "" {
			kind = string(entry.Kind)
		}
		fmt.Fprintf(&out, "entry %d %s %s %s\n", entry.Position, entry.Hash, kind, target)
	}
	return out.Bytes(), nil
}

// Bytes is an alias for Encode.
func (h HeadExport) Bytes() []byte { return h.Encode() }

// Validate checks the handoff's fields and internal row consistency.
func (h HeadExport) Validate() error {
	if h.Version != 0 && h.Version != HeadVersion {
		return fmt.Errorf("%w: %d", ErrHeadVersion, h.Version)
	}
	if err := validateEntryHash(h.Feed); err != nil {
		return fmt.Errorf("%w: feed: %v", ErrHeadFormat, err)
	}
	if err := validateEntryHash(h.Head); err != nil {
		return fmt.Errorf("%w: head: %v", ErrHeadFormat, err)
	}
	if h.Entries < 0 {
		return fmt.Errorf("%w: entries is negative", ErrHeadFormat)
	}
	if h.NextSegment < 1 || h.NextSegment > MaxSegments {
		return fmt.Errorf("%w: next-segment %d is outside 1..%d", ErrHeadFormat, h.NextSegment, MaxSegments)
	}
	if _, err := keys.ParsePublicKey(h.Operator); err != nil {
		return fmt.Errorf("%w: operator: %v", ErrHeadFormat, err)
	}
	known := map[string]bool{"feed": true, "head": true, "entries": true, "next-segment": true, "operator": true}
	seenExtra := make(map[string]bool, len(h.ExtraFields))
	for _, field := range h.ExtraFields {
		if !validFieldName(field.Name) || !validFieldValue(field.Value) {
			return fmt.Errorf("%w: invalid extra field %q", ErrHeadFormat, field.Name)
		}
		if known[field.Name] || seenExtra[field.Name] {
			return fmt.Errorf("%w: repeated field %q", ErrHeadFormat, field.Name)
		}
		seenExtra[field.Name] = true
	}

	seenDatasets := make(map[string]bool, len(h.Datasets))
	for _, dataset := range h.Datasets {
		id := headDatasetID(dataset)
		if err := validateDatasetID(id); err != nil {
			return fmt.Errorf("%w: dataset row: %v", ErrHeadFormat, err)
		}
		if seenDatasets[id] {
			return fmt.Errorf("%w: repeated dataset %s", ErrHeadFormat, id)
		}
		seenDatasets[id] = true
		if !validFieldValue(dataset.Name) {
			return fmt.Errorf("%w: dataset %s has an invalid name", ErrHeadFormat, id)
		}
		if err := validateHandoffDatasetName(dataset.Name); err != nil {
			return fmt.Errorf("%w: dataset %s name: %v", ErrHeadFormat, id, err)
		}
		if !dataset.Status.Valid() {
			return fmt.Errorf("%w: dataset %s has invalid status %q", ErrHeadFormat, id, dataset.Status)
		}
	}

	seenPositions := make(map[int]bool, len(h.EntryList))
	seenEntries := make(map[string]bool, len(h.EntryList))
	for _, entry := range h.EntryList {
		if entry.Position < 1 {
			return fmt.Errorf("%w: entry position %d is not positive", ErrHeadFormat, entry.Position)
		}
		if seenPositions[entry.Position] {
			return fmt.Errorf("%w: repeated entry position %d", ErrHeadFormat, entry.Position)
		}
		seenPositions[entry.Position] = true
		if err := validateEntryHash(entry.Hash); err != nil {
			return fmt.Errorf("%w: entry %d hash: %v", ErrHeadFormat, entry.Position, err)
		}
		if seenEntries[entry.Hash] {
			return fmt.Errorf("%w: repeated entry hash %s", ErrHeadFormat, entry.Hash)
		}
		seenEntries[entry.Hash] = true
		rawKind := entry.RawKind
		if rawKind == "" {
			rawKind = string(entry.Kind)
		}
		if rawKind == "" || rawKind == string(KindUnknown) {
			return fmt.Errorf("%w: entry %d has no kind", ErrHeadFormat, entry.Position)
		}
		if !validFieldValue(rawKind) {
			return fmt.Errorf("%w: entry %d has an invalid kind", ErrHeadFormat, entry.Position)
		}
		kind := Kind(rawKind)
		if entry.Kind != "" && entry.Kind != KindUnknown && entry.Kind != kind {
			return fmt.Errorf("%w: entry %d kind does not match its raw kind", ErrHeadFormat, entry.Position)
		}
		switch kind {
		case KindAdd, KindRetire, KindDelete:
			target := entry.Target
			if target == "" {
				target = entry.DatasetID
			}
			if target == "-" {
				break
			}
			if err := validateDatasetID(target); err != nil {
				return fmt.Errorf("%w: entry %d target: %v", ErrHeadFormat, entry.Position, err)
			}
		case KindVoid:
			if entry.Target == "-" {
				break
			}
			if err := validateEntryHash(entry.Target); err != nil {
				return fmt.Errorf("%w: entry %d target: %v", ErrHeadFormat, entry.Position, err)
			}
		default:
			if entry.Target != "-" {
				return fmt.Errorf("%w: entry %d with unknown kind must use - as target", ErrHeadFormat, entry.Position)
			}
		}
	}
	if len(h.EntryList) != h.Entries {
		return fmt.Errorf("%w: header says %d entries, file has %d entry rows", ErrHeadFormat, h.Entries, len(h.EntryList))
	}
	for position := range seenPositions {
		if position > h.Entries {
			return fmt.Errorf("%w: entry position %d is past the declared %d entries", ErrHeadFormat, position, h.Entries)
		}
	}
	if h.Entries == 0 {
		if h.Head != h.Feed {
			return fmt.Errorf("%w: an empty log must name the feed as head", ErrHeadFormat)
		}
	} else {
		lastFound := false
		for _, entry := range h.EntryList {
			if entry.Position == h.Entries {
				lastFound = true
				if entry.Hash != h.Head {
					return fmt.Errorf("%w: head does not name the last entry", ErrHeadFormat)
				}
			}
		}
		if !lastFound {
			return fmt.Errorf("%w: entry position %d is missing", ErrHeadFormat, h.Entries)
		}
	}
	return nil
}

func validateHandoffDatasetName(name string) error {
	if len(name) < 8 || len(name) > MaxCollectionLength+7 {
		return errors.New("torrent name must be a collection, a hyphen and six digits")
	}
	if name[len(name)-7] != '-' {
		return errors.New("torrent name must end in a hyphen and six digits")
	}
	sequence := name[len(name)-6:]
	for i := 0; i < len(sequence); i++ {
		if sequence[i] < '0' || sequence[i] > '9' {
			return errors.New("torrent name sequence is not six digits")
		}
	}
	if sequence == "000000" {
		return errors.New("torrent name sequence starts at 000001")
	}
	if err := validateCollection(name[:len(name)-7]); err != nil {
		return err
	}
	return nil
}

// Dataset returns the dataset row with id.
func headDatasetID(dataset HeadDataset) string {
	if dataset.DatasetID != "" {
		return dataset.DatasetID
	}
	return dataset.ID
}

// Dataset returns the dataset row with id.
func (h HeadExport) Dataset(id string) (HeadDataset, bool) {
	for _, dataset := range h.Datasets {
		if headDatasetID(dataset) == id {
			return dataset, true
		}
	}
	return HeadDataset{}, false
}

// DatasetByID is an alias for Dataset.
func (h HeadExport) DatasetByID(id string) (HeadDataset, bool) { return h.Dataset(id) }

func (h HeadExport) targetValue(entry HeadEntry) string {
	if entry.Target != "" {
		return entry.Target
	}
	switch entry.Kind {
	case KindAdd, KindRetire, KindDelete:
		return entry.DatasetID
	}
	return entry.Target
}

// Entry returns the entry row with hash.
func (h HeadExport) Entry(hash string) (HeadEntry, bool) {
	for _, entry := range h.EntryList {
		if entry.Hash == hash {
			return entry, true
		}
	}
	return HeadEntry{}, false
}

// EntryByHash is an alias for Entry.
func (h HeadExport) EntryByHash(hash string) (HeadEntry, bool) { return h.Entry(hash) }

// ParseHeadExport parses one complete handoff. Unknown fields after the
// version-1 header fields are preserved; unknown line types are ignored.
func ParseHeadExport(data []byte) (HeadExport, error) {
	if len(data) == 0 {
		return HeadExport{}, fmt.Errorf("%w: empty file", ErrHeadFormat)
	}
	if data[len(data)-1] != '\n' {
		return HeadExport{}, fmt.Errorf("%w: no final LF", ErrHeadFormat)
	}
	for i, b := range data {
		if b == '\n' {
			continue
		}
		if b < 0x20 || b > 0x7e {
			return HeadExport{}, fmt.Errorf("%w: byte %d is not printable ASCII", ErrHeadFormat, i)
		}
	}
	lines := strings.Split(string(data[:len(data)-1]), "\n")
	if len(lines) < 2 {
		return HeadExport{}, fmt.Errorf("%w: a head handoff needs a header line", ErrHeadFormat)
	}
	for i, line := range lines {
		if line == "" {
			return HeadExport{}, fmt.Errorf("%w: blank line %d", ErrHeadFormat, i+1)
		}
		if strings.HasSuffix(line, " ") {
			return HeadExport{}, fmt.Errorf("%w: trailing space on line %d", ErrHeadFormat, i+1)
		}
	}
	if lines[0] != HeadMagic {
		if strings.HasPrefix(lines[0], "trumpet-head ") {
			return HeadExport{}, fmt.Errorf("%w: %q", ErrHeadVersion, lines[0])
		}
		return HeadExport{}, fmt.Errorf("%w: first line is %q", ErrHeadFormat, lines[0])
	}

	head := HeadExport{Version: HeadVersion}
	if err := parseHeadHeader(lines[1], &head); err != nil {
		return HeadExport{}, err
	}
	for _, line := range lines[2:] {
		switch {
		case strings.HasPrefix(line, "dataset "):
			dataset, err := parseHeadDatasetRow(line)
			if err != nil {
				return HeadExport{}, err
			}
			head.Datasets = append(head.Datasets, dataset)
		case strings.HasPrefix(line, "entry "):
			entry, err := parseHeadEntryRow(line)
			if err != nil {
				return HeadExport{}, err
			}
			head.EntryList = append(head.EntryList, entry)
		default:
			// A later version may add row types; readers ignore them.
		}
	}
	sort.SliceStable(head.EntryList, func(i, j int) bool {
		return head.EntryList[i].Position < head.EntryList[j].Position
	})
	if err := head.Validate(); err != nil {
		return HeadExport{}, err
	}
	return head, nil
}

// ParseHeadHandoff is an alias for ParseHeadExport.
func ParseHeadHandoff(data []byte) (HeadExport, error) { return ParseHeadExport(data) }

func parseHeadHeader(line string, head *HeadExport) error {
	parts := strings.Split(line, " ")
	fields := make([]Field, 0, len(parts))
	for i, part := range parts {
		name, value, ok := strings.Cut(part, "=")
		if !ok || !validFieldName(name) || !validFieldValue(value) {
			return fmt.Errorf("%w: header field %d", ErrHeadFormat, i+1)
		}
		fields = append(fields, Field{Name: name, Value: value})
	}
	known := []string{"feed", "head", "entries", "next-segment", "operator"}
	if len(fields) < len(known) {
		return fmt.Errorf("%w: header is missing fields", ErrHeadFormat)
	}
	for i, name := range known {
		if fields[i].Name != name {
			return fmt.Errorf("%w: header field %d is %q, want %s", ErrHeadFormat, i+1, fields[i].Name, name)
		}
	}
	head.Feed = fields[0].Value
	head.Head = fields[1].Value
	entries, err := parseHeadDecimal(fields[2].Value)
	if err != nil {
		return fmt.Errorf("%w: entries: %v", ErrHeadFormat, err)
	}
	head.Entries = entries
	nextSegment, err := parseHeadDecimal(fields[3].Value)
	if err != nil {
		return fmt.Errorf("%w: next-segment: %v", ErrHeadFormat, err)
	}
	head.NextSegment = nextSegment
	head.Operator = fields[4].Value
	head.ExtraFields = append(head.ExtraFields, fields[len(known):]...)
	return nil
}

func parseHeadDatasetRow(line string) (HeadDataset, error) {
	parts := strings.Split(line, " ")
	if len(parts) != 4 {
		return HeadDataset{}, fmt.Errorf("%w: dataset row %q", ErrHeadFormat, line)
	}
	status := DatasetStatus(parts[3])
	if !status.Valid() {
		return HeadDataset{}, fmt.Errorf("%w: dataset row status %q", ErrHeadFormat, parts[3])
	}
	return HeadDataset{
		DatasetID: parts[1],
		ID:        parts[1],
		Name:      parts[2],
		Status:    status,
	}, nil
}

func parseHeadEntryRow(line string) (HeadEntry, error) {
	parts := strings.Split(line, " ")
	if len(parts) != 5 {
		return HeadEntry{}, fmt.Errorf("%w: entry row %q", ErrHeadFormat, line)
	}
	position, err := parseHeadDecimal(parts[1])
	if err != nil || position < 1 {
		return HeadEntry{}, fmt.Errorf("%w: entry position %q", ErrHeadFormat, parts[1])
	}
	rawKind := parts[3]
	kind := Kind(rawKind)
	if !kind.Known() {
		kind = KindUnknown
	}
	entry := HeadEntry{
		Position: position,
		Hash:     parts[2],
		Kind:     kind,
		RawKind:  rawKind,
		Target:   parts[4],
	}
	switch kind {
	case KindAdd, KindRetire, KindDelete:
		if parts[4] != "-" {
			entry.DatasetID = parts[4]
		}
	}
	return entry, nil
}

func parseHeadDecimal(text string) (int, error) {
	if text == "" {
		return 0, errors.New("empty decimal")
	}
	if len(text) > 1 && text[0] == '0' {
		return 0, errors.New("leading zero")
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, errors.New("not decimal")
		}
	}
	value, err := strconv.ParseUint(text, 10, 31)
	if err != nil {
		return 0, err
	}
	return int(value), nil
}

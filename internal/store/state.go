package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const stateHeader = "trumpet-state 1"

// StateStatus says how a state cache was read. A missing, corrupt or
// unreadable cache is never partially trusted.
type StateStatus uint8

const (
	StateOK StateStatus = iota
	StateMissing
	StateCorrupt
	StateUnreadable
)

func (s StateStatus) String() string {
	switch s {
	case StateOK:
		return "ok"
	case StateMissing:
		return "missing"
	case StateCorrupt:
		return "corrupt"
	case StateUnreadable:
		return "unreadable"
	default:
		return "unknown"
	}
}

// StateReport describes the state file a State came from and, after a
// rescan, what the rescan did. Err is diagnostic: corrupt state is still
// returned as an empty State with a nil error from LoadState.
type StateReport struct {
	Status   StateStatus
	Err      error
	Rebuilt  bool
	Changed  bool
	Warnings []string
}

// StateField is one tab-separated name=value field in a state record.
type StateField struct {
	Name  string
	Value string
}

// StateRecord is the common, forward-compatible form of a state record.
// Unknown record types and unknown fields remain available to the writer.
type StateRecord struct {
	Type   string
	Key    string
	Fields []StateField

	raw       string
	rawType   string
	rawKey    string
	rawFields []StateField
}

type recordIdentity struct {
	typeName string
	key      string
}

// State is a parsed state cache. The zero value is an empty, usable state.
// Records are stored by type and optional key, exactly as the file format
// identifies them.
type State struct {
	records map[recordIdentity]StateRecord
	Report  StateReport
}

// NewState returns an empty state cache.
func NewState() *State {
	return &State{records: make(map[recordIdentity]StateRecord)}
}

func (s *State) init() {
	if s.records == nil {
		s.records = make(map[recordIdentity]StateRecord)
	}
}

// Clone returns a deep-enough copy for a caller to modify without changing s.
func (s *State) Clone() *State {
	if s == nil {
		return NewState()
	}
	clone := &State{records: make(map[recordIdentity]StateRecord, len(s.records)), Report: s.Report}
	clone.Report.Warnings = append([]string(nil), s.Report.Warnings...)
	for id, record := range s.records {
		record.Fields = append([]StateField(nil), record.Fields...)
		record.rawFields = append([]StateField(nil), record.rawFields...)
		clone.records[id] = record
	}
	return clone
}

// Records returns every record, sorted by type and key. The returned fields
// are copies and may be modified.
func (s *State) Records() []StateRecord {
	if s == nil {
		return nil
	}
	ids := make([]recordIdentity, 0, len(s.records))
	for id := range s.records {
		ids = append(ids, id)
	}
	sortRecordIdentities(ids)

	out := make([]StateRecord, 0, len(ids))
	for _, id := range ids {
		record := s.records[id]
		record.Fields = append([]StateField(nil), record.Fields...)
		record.rawFields = append([]StateField(nil), record.rawFields...)
		out = append(out, record)
	}
	return out
}

// Record returns a record by type and optional key.
func (s *State) Record(typeName, key string) (StateRecord, bool) {
	if s == nil {
		return StateRecord{}, false
	}
	record, ok := s.records[recordIdentity{typeName: typeName, key: key}]
	if ok {
		record.Fields = append([]StateField(nil), record.Fields...)
		record.rawFields = append([]StateField(nil), record.rawFields...)
	}
	return record, ok
}

// PutRecord adds or replaces a record. Known record types are validated; an
// unknown type is accepted so a newer writer's records can be preserved.
func (s *State) PutRecord(record StateRecord) error {
	if s == nil {
		return errors.New("store: nil state")
	}
	s.init()
	if err := validateRecordSyntax(record.Type, record.Key, record.Fields); err != nil {
		return err
	}
	if err := validateKnownRecord(record); err != nil {
		return err
	}
	// A caller-built record must never smuggle a newline or a second record
	// through the raw field. Only the parser sets raw, and only after checking
	// the complete line.
	if record.raw != "" && (record.rawType != record.Type || record.rawKey != record.Key || !sameFields(record.Fields, record.rawFields)) {
		record.raw = ""
		record.rawFields = nil
	}
	s.records[recordIdentity{typeName: record.Type, key: record.Key}] = record
	return nil
}

// RemoveRecord removes a record. It reports whether the record existed.
func (s *State) RemoveRecord(typeName, key string) bool {
	if s == nil {
		return false
	}
	id := recordIdentity{typeName: typeName, key: key}
	_, ok := s.records[id]
	delete(s.records, id)
	return ok
}

// LoadState reads the root state cache. Missing, corrupt and unreadable files
// all return an empty State and no error: callers can rebuild them by rescan.
// The returned State.Report says what happened. A path-confinement failure is
// still an error.
func (s *Store) LoadState() (*State, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	return s.loadStateFileLocked("state")
}

// ReadState is an alias for LoadState.
func (s *Store) ReadState() (*State, error) { return s.LoadState() }

// LoadFeedState reads a feed's state cache using the same format as the root
// state file.
func (s *Store) LoadFeedState(feedAddress string) (*State, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if !validPathComponent(feedAddress) {
		return nil, fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.loadStateFileLocked(feedStateRelative(feedAddress))
}

func (s *Store) loadStateFileLocked(relative string) (*State, error) {
	path, err := resolvePath(s.root, relative)
	if err != nil {
		return nil, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		state := NewState()
		state.Report.Status = StateMissing
		return state, nil
	}
	if err != nil {
		state := NewState()
		state.Report.Status = StateUnreadable
		state.Report.Err = err
		return state, nil
	}
	state, err := parseState(contents)
	if err != nil {
		state = NewState()
		state.Report.Status = StateCorrupt
		state.Report.Err = err
		return state, nil
	}
	state.Report.Status = StateOK
	return state, nil
}

// SaveState replaces the root state cache atomically. Unknown records and
// fields are written back in their original form.
func (s *Store) SaveState(state *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	return s.saveStateLocked("state", "state.tmp", state)
}

// WriteState is an alias for SaveState.
func (s *Store) WriteState(state *State) error { return s.SaveState(state) }

// SaveFeedState replaces a feed's state cache atomically.
func (s *Store) SaveFeedState(feedAddress string, state *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !validPathComponent(feedAddress) {
		return fmt.Errorf("%w: feed address must be one path component", ErrInvalidPath)
	}
	return s.saveStateLocked(feedStateRelative(feedAddress), feedStateTempRelative(feedAddress), state)
}

func (s *Store) saveStateLocked(relative, tempRelative string, state *State) error {
	if state == nil {
		return errors.New("store: nil state")
	}
	contents, err := marshalState(state)
	if err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	return s.replaceFileLocked(relative, tempRelative, contents)
}

func feedStateRelative(feedAddress string) string {
	return "feeds/" + feedAddress + "/state"
}

func feedStateTempRelative(feedAddress string) string {
	return "feeds/" + feedAddress + "/state.tmp"
}

func (s *Store) ensureParentDirLocked(relative string) error {
	parent := filepath.Dir(filepath.FromSlash(relative))
	if parent == "." {
		return nil
	}
	resolved, err := resolvePath(s.root, parent)
	if err != nil {
		return err
	}
	return s.makeDirLocked(resolved)
}

// MarshalText returns the canonical state-file bytes: the version header,
// records sorted by type and key, and a final newline.
func (s *State) MarshalText() ([]byte, error) {
	return marshalState(s)
}

// UnmarshalText replaces s with the records of a state file's bytes. The archive's
// work directory keeps a file in the same format. An error leaves s unchanged.
func (s *State) UnmarshalText(contents []byte) error {
	state, err := parseState(contents)
	if err == nil {
		*s = *state
	}
	return err
}

func marshalState(state *State) ([]byte, error) {
	if state == nil {
		return nil, errors.New("store: nil state")
	}
	var b strings.Builder
	b.WriteString(stateHeader)
	b.WriteByte('\n')

	ids := make([]recordIdentity, 0, len(state.records))
	for id := range state.records {
		ids = append(ids, id)
	}
	sortRecordIdentities(ids)
	for _, id := range ids {
		record := state.records[id]
		line := ""
		if record.raw != "" && record.rawType == record.Type && record.rawKey == record.Key && sameFields(record.Fields, record.rawFields) {
			line = record.raw
		} else {
			var err error
			line, err = formatRecord(record)
			if err != nil {
				return nil, err
			}
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

func sortRecordIdentities(ids []recordIdentity) {
	sort.Slice(ids, func(i, j int) bool {
		if ids[i].typeName != ids[j].typeName {
			return ids[i].typeName < ids[j].typeName
		}
		return ids[i].key < ids[j].key
	})
}

func parseState(contents []byte) (*State, error) {
	lines := strings.Split(string(contents), "\n")
	if len(lines) == 0 || lines[0] != stateHeader {
		return nil, fmt.Errorf("%w: first line is not %q", ErrStateCorrupt, stateHeader)
	}
	state := NewState()
	for index, line := range lines[1:] {
		if line == "" {
			continue
		}
		record, err := parseRecordLine(line)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrStateCorrupt, index+2, err)
		}
		if err := validateKnownRecord(record); err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrStateCorrupt, index+2, err)
		}
		record.raw = line
		record.rawType = record.Type
		record.rawKey = record.Key
		record.rawFields = append([]StateField(nil), record.Fields...)
		state.records[recordIdentity{typeName: record.Type, key: record.Key}] = record
	}
	return state, nil
}

// ErrStateCorrupt marks a state cache that cannot be trusted at all.
var ErrStateCorrupt = errors.New("store: corrupt state cache")

func parseRecordLine(line string) (StateRecord, error) {
	if strings.ContainsAny(line, "\r\n") {
		return StateRecord{}, errors.New("record contains a line break")
	}
	head := line
	fieldText := ""
	if tab := strings.IndexByte(line, '\t'); tab >= 0 {
		head = line[:tab]
		fieldText = line[tab+1:]
	}
	parts := strings.Split(head, " ")
	if len(parts) == 0 || len(parts) > 2 || parts[0] == "" {
		return StateRecord{}, errors.New("bad record head")
	}
	for _, part := range parts {
		if !isToken(part) {
			return StateRecord{}, errors.New("bad record type or key")
		}
	}
	record := StateRecord{Type: parts[0]}
	if len(parts) == 2 {
		record.Key = parts[1]
	}
	if fieldText == "" {
		return record, nil
	}
	fields, err := parseFields(fieldText)
	if err != nil {
		return StateRecord{}, err
	}
	record.Fields = fields
	return record, nil
}

func parseFields(text string) ([]StateField, error) {
	parts := strings.Split(text, "\t")
	fields := make([]StateField, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		name, value, ok := strings.Cut(part, "=")
		if !ok || !isToken(name) || strings.ContainsAny(value, " \t\r\n") {
			return nil, fmt.Errorf("bad field %q", part)
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate field %q", name)
		}
		seen[name] = true
		fields = append(fields, StateField{Name: name, Value: value})
	}
	return fields, nil
}

func formatRecord(record StateRecord) (string, error) {
	if err := validateRecordSyntax(record.Type, record.Key, record.Fields); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(record.Type)
	if record.Key != "" {
		b.WriteByte(' ')
		b.WriteString(record.Key)
	}
	for _, field := range record.Fields {
		b.WriteByte('\t')
		b.WriteString(field.Name)
		b.WriteByte('=')
		b.WriteString(field.Value)
	}
	return b.String(), nil
}

func validateRecordSyntax(typeName, key string, fields []StateField) error {
	if !isToken(typeName) {
		return errors.New("store: invalid state record type")
	}
	if key != "" && !isToken(key) {
		return errors.New("store: invalid state record key")
	}
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		if !isToken(field.Name) || strings.ContainsAny(field.Value, " \t\r\n") {
			return fmt.Errorf("store: invalid state field %q", field.Name)
		}
		if seen[field.Name] {
			return fmt.Errorf("store: duplicate state field %q", field.Name)
		}
		seen[field.Name] = true
	}
	return nil
}

func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == 0x7f || c == '\t' || c == '\r' || c == '\n' {
			return false
		}
	}
	return true
}

func isLowerHashToken(s string) bool {
	return validLogHash(s)
}

func sameFields(a, b []StateField) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fieldValue(fields []StateField, name string) (string, bool) {
	for _, field := range fields {
		if field.Name == name {
			return field.Value, true
		}
	}
	return "", false
}

func parseDecimal(value string) (int64, error) {
	if value == "" || (len(value) > 1 && value[0] == '0') {
		return 0, errors.New("not canonical decimal")
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, errors.New("not decimal")
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
}

func formatUnix(t time.Time) string {
	if t.IsZero() {
		return "0"
	}
	return strconv.FormatInt(t.Unix(), 10)
}

func timeFromUnix(seconds int64) time.Time {
	return time.Unix(seconds, 0)
}

func replaceKnownFields(fields []StateField, known []StateField) []StateField {
	replacements := make(map[string]string, len(known))
	for _, field := range known {
		replacements[field.Name] = field.Value
	}
	used := make(map[string]bool, len(known))
	out := make([]StateField, 0, len(fields)+len(known))
	for _, field := range fields {
		value, isKnown := replacements[field.Name]
		if !isKnown {
			out = append(out, field)
			continue
		}
		if used[field.Name] {
			continue
		}
		used[field.Name] = true
		out = append(out, StateField{Name: field.Name, Value: value})
	}
	for _, field := range known {
		if !used[field.Name] {
			out = append(out, field)
		}
	}
	return out
}

// StateFile is an alias for State, matching the name used in the design.
type StateFile = State

// DatasetRecord is an alias for DatasetState.
type DatasetRecord = DatasetState

// IndexRecord is an alias for IndexState.
type IndexRecord = IndexState

// FeedRecord is an alias for RecordState.
type FeedRecord = RecordState

// QuarantineRecord is an alias for QuarantineState.
type QuarantineRecord = QuarantineState

// State-status aliases keep call sites readable.
const (
	StateStatusOK         = StateOK
	StateStatusMissing    = StateMissing
	StateStatusCorrupt    = StateCorrupt
	StateStatusUnreadable = StateUnreadable
)

// ErrCorruptState is an alias for ErrStateCorrupt.
var ErrCorruptState = ErrStateCorrupt

// ReadFeedState is an alias for LoadFeedState.
func (s *Store) ReadFeedState(feedAddress string) (*State, error) {
	return s.LoadFeedState(feedAddress)
}

// WriteFeedState is an alias for SaveFeedState.
func (s *Store) WriteFeedState(feedAddress string, state *State) error {
	return s.SaveFeedState(feedAddress, state)
}

// State reads the root state cache. It is an alias for LoadState.
func (s *Store) State() (*State, error) { return s.LoadState() }

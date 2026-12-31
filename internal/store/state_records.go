package store

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DatasetState is the root state-cache record for one active dataset.
type DatasetState struct {
	ID        string
	Bytes     int64
	Complete  bool
	LastCheck time.Time
}

// IndexState is the per-feed state-cache record for the current index.
type IndexState struct {
	InfoHash string
	Sequence uint64
	Checked  time.Time
}

// RecordState is the per-feed state-cache record for a verified DHT record.
type RecordState struct {
	Key      string
	Sequence uint64
	Fetched  time.Time
}

// QuarantineState is the per-feed state-cache record that explains why a
// dataset is in quarantine.
type QuarantineState struct {
	DatasetID string
	EntryHash string
}

func (s *State) SetDataset(dataset DatasetState) error {
	if !ValidDatasetID(dataset.ID) {
		return invalidDatasetIDError(dataset.ID)
	}
	if dataset.Bytes < 0 {
		return errors.New("store: dataset bytes cannot be negative")
	}
	complete := "no"
	if dataset.Complete {
		complete = "yes"
	}
	known := []StateField{
		{Name: "bytes", Value: strconv.FormatInt(dataset.Bytes, 10)},
		{Name: "complete", Value: complete},
		{Name: "last-check", Value: formatUnix(dataset.LastCheck)},
	}
	return s.putKnown("dataset", dataset.ID, known)
}

func (s *State) putKnown(typeName, key string, known []StateField) error {
	if s == nil {
		return errors.New("store: nil state")
	}
	s.init()
	if existing, ok := s.records[recordIdentity{typeName: typeName, key: key}]; ok {
		known = replaceKnownFields(existing.Fields, known)
		existing.Fields = known
		return s.PutRecord(existing)
	}
	return s.PutRecord(StateRecord{Type: typeName, Key: key, Fields: known})
}

// Dataset returns the state record for id.
func (s *State) Dataset(id string) (DatasetState, bool) {
	record, ok := s.Record("dataset", id)
	if !ok {
		return DatasetState{}, false
	}
	dataset, err := parseDatasetRecord(record)
	if err != nil {
		return DatasetState{}, false
	}
	return dataset, true
}

// Datasets returns all active-dataset records sorted by dataset ID.
func (s *State) Datasets() []DatasetState {
	if s == nil {
		return nil
	}
	ids := make([]string, 0)
	for id := range s.records {
		if id.typeName == "dataset" {
			ids = append(ids, id.key)
		}
	}
	sort.Strings(ids)
	datasets := make([]DatasetState, 0, len(ids))
	for _, id := range ids {
		if dataset, ok := s.Dataset(id); ok {
			datasets = append(datasets, dataset)
		}
	}
	return datasets
}

// SetDatasets replaces every dataset record while preserving all other
// records and every unknown field.
func (s *State) SetDatasets(datasets []DatasetState) error {
	if s == nil {
		return errors.New("store: nil state")
	}
	seen := make(map[string]bool, len(datasets))
	for _, dataset := range datasets {
		if seen[dataset.ID] {
			return fmt.Errorf("store: duplicate dataset %s", dataset.ID)
		}
		seen[dataset.ID] = true
		if !ValidDatasetID(dataset.ID) {
			return invalidDatasetIDError(dataset.ID)
		}
		if dataset.Bytes < 0 {
			return errors.New("store: dataset bytes cannot be negative")
		}
	}
	next := s.Clone()
	for _, id := range next.datasetIDs() {
		next.RemoveRecord("dataset", id)
	}
	for _, dataset := range datasets {
		if err := next.SetDataset(dataset); err != nil {
			return err
		}
	}
	s.records = next.records
	return nil
}

func (s *State) datasetIDs() []string {
	if s == nil {
		return nil
	}
	ids := make([]string, 0)
	for id := range s.records {
		if id.typeName == "dataset" {
			ids = append(ids, id.key)
		}
	}
	sort.Strings(ids)
	return ids
}

func (s *State) SetIndex(index IndexState) error {
	if !isLowerHashToken(index.InfoHash) {
		return errors.New("store: invalid index info hash")
	}
	known := []StateField{
		{Name: "sequence", Value: strconv.FormatUint(index.Sequence, 10)},
		{Name: "checked", Value: formatUnix(index.Checked)},
	}
	return s.putKnown("index", index.InfoHash, known)
}

func (s *State) Index(infoHash string) (IndexState, bool) {
	record, ok := s.Record("index", infoHash)
	if !ok {
		return IndexState{}, false
	}
	index, err := parseIndexRecord(record)
	if err != nil {
		return IndexState{}, false
	}
	return index, true
}

func (s *State) Indexes() []IndexState {
	if s == nil {
		return nil
	}
	ids := make([]string, 0)
	for id := range s.records {
		if id.typeName == "index" {
			ids = append(ids, id.key)
		}
	}
	sort.Strings(ids)
	out := make([]IndexState, 0, len(ids))
	for _, id := range ids {
		if index, ok := s.Index(id); ok {
			out = append(out, index)
		}
	}
	return out
}

func (s *State) SetRecord(record RecordState) error {
	if !isLowerHashToken(record.Key) {
		return errors.New("store: invalid feed key")
	}
	known := []StateField{
		{Name: "key", Value: record.Key},
		{Name: "sequence", Value: strconv.FormatUint(record.Sequence, 10)},
		{Name: "fetched", Value: formatUnix(record.Fetched)},
	}
	return s.putKnown("record", record.Key, known)
}

func (s *State) FeedRecord(key string) (RecordState, bool) {
	record, ok := s.Record("record", key)
	if !ok {
		return RecordState{}, false
	}
	parsed, err := parseRecordState(record)
	if err != nil {
		return RecordState{}, false
	}
	return parsed, true
}

func (s *State) FeedRecords() []RecordState {
	if s == nil {
		return nil
	}
	keys := make([]string, 0)
	for id := range s.records {
		if id.typeName == "record" {
			keys = append(keys, id.key)
		}
	}
	sort.Strings(keys)
	out := make([]RecordState, 0, len(keys))
	for _, key := range keys {
		if record, ok := s.FeedRecord(key); ok {
			out = append(out, record)
		}
	}
	return out
}

func (s *State) SetQuarantine(quarantine QuarantineState) error {
	if !ValidDatasetID(quarantine.DatasetID) {
		return invalidDatasetIDError(quarantine.DatasetID)
	}
	if !isLowerHashToken(quarantine.EntryHash) {
		return errors.New("store: invalid entry hash")
	}
	known := []StateField{{Name: "entry", Value: quarantine.EntryHash}}
	return s.putKnown("quarantine", quarantine.DatasetID, known)
}

func (s *State) Quarantine(datasetID string) (QuarantineState, bool) {
	record, ok := s.Record("quarantine", datasetID)
	if !ok {
		return QuarantineState{}, false
	}
	quarantine, err := parseQuarantineRecord(record)
	if err != nil {
		return QuarantineState{}, false
	}
	return quarantine, true
}

func (s *State) Quarantines() []QuarantineState {
	if s == nil {
		return nil
	}
	ids := make([]string, 0)
	for id := range s.records {
		if id.typeName == "quarantine" {
			ids = append(ids, id.key)
		}
	}
	sort.Strings(ids)
	out := make([]QuarantineState, 0, len(ids))
	for _, id := range ids {
		if quarantine, ok := s.Quarantine(id); ok {
			out = append(out, quarantine)
		}
	}
	return out
}

// maxHolderCounts is the seven slots of an estimate and the one in progress.
const maxHolderCounts = 8

// HolderSamples is the root state-cache record of one dataset's holder samples.
// Counts holds one count for each 24-hour slot in a row, from the slot that
// begins at Start. Without counts, the slot at Start had a lookup that gave
// none.
type HolderSamples struct {
	DatasetID string
	Start     time.Time
	Counts    []int
}

// SetHolderSamples adds or replaces a dataset's holder samples.
func (s *State) SetHolderSamples(samples HolderSamples) error {
	counts := make([]string, len(samples.Counts))
	for i, count := range samples.Counts {
		counts[i] = strconv.Itoa(count)
	}
	return s.putKnown("holders", samples.DatasetID, []StateField{
		{Name: "start", Value: formatUnix(samples.Start)},
		{Name: "counts", Value: strings.Join(counts, ",")},
	})
}

// HolderSamples returns a dataset's holder samples, or none.
func (s *State) HolderSamples(datasetID string) HolderSamples {
	if record, ok := s.Record("holders", datasetID); ok {
		if samples, err := parseHolderSamples(record); err == nil {
			return samples
		}
	}
	return HolderSamples{DatasetID: datasetID}
}

// KeepHolderSamples removes the holder samples of every dataset that keep
// refuses.
func (s *State) KeepHolderSamples(keep func(datasetID string) bool) {
	for id := range s.records {
		if id.typeName == "holders" && !keep(id.key) {
			delete(s.records, id)
		}
	}
}

// RescueJoin says how far this client has come with a rescue.
type RescueJoin int

const (
	RescueNotJoined RescueJoin = iota
	// RescueJoining means the download has begun and has to be completed.
	RescueJoining
	// RescueDone means this client held the dataset when its turn came or after
	// it. It does not join the same rescue again.
	RescueDone
)

var rescueJoinNames = []string{"no", "yes", "done"}

// Rescue is the root state-cache record of one dataset's rescue. Start is when
// day 1 began. It is zero when the rescue is over and only the download that it
// began is left.
type Rescue struct {
	DatasetID string
	Start     time.Time
	Joined    RescueJoin
}

// SetRescue adds or replaces a dataset's rescue.
func (s *State) SetRescue(rescue Rescue) error {
	if rescue.Joined < 0 || int(rescue.Joined) >= len(rescueJoinNames) {
		return fmt.Errorf("store: invalid rescue join %d", rescue.Joined)
	}
	return s.putKnown("rescue", rescue.DatasetID, []StateField{
		{Name: "start", Value: formatUnix(rescue.Start)},
		{Name: "joined", Value: rescueJoinNames[rescue.Joined]},
	})
}

// Rescue returns a dataset's rescue. Without one, only DatasetID is set.
func (s *State) Rescue(datasetID string) Rescue {
	if record, ok := s.Record("rescue", datasetID); ok {
		if rescue, err := parseRescue(record); err == nil {
			return rescue
		}
	}
	return Rescue{DatasetID: datasetID}
}

// KeepRescues removes the rescue of every dataset that keep refuses, and
// reports whether there was one.
func (s *State) KeepRescues(keep func(datasetID string) bool) (removed bool) {
	for id := range s.records {
		if id.typeName == "rescue" && !keep(id.key) {
			delete(s.records, id)
			removed = true
		}
	}
	return removed
}

// SetLeaveRetry records the earliest time of the archive's next leaving attempt.
func (s *State) SetLeaveRetry(at time.Time) error {
	return s.putKnown("leave-retry", "", []StateField{{Name: "time", Value: formatUnix(at)}})
}

// LeaveRetry returns the time that SetLeaveRetry recorded, or the zero time.
func (s *State) LeaveRetry() time.Time {
	record, _ := s.Record("leave-retry", "")
	at, _ := auditTime(record, "time")
	return at
}

// EvictionCredit is the root state-cache record of one feed's eviction-credit
// epoch: when it started, the budget credit accrues from, and how many entries of
// the feed the eviction ledger held then.
type EvictionCredit struct {
	Start   time.Time
	Budget  int64
	Entries int
	// Loss is the end of the ledger's block after a loss when the epoch started, or
	// the zero time. Another one now says that the ledger was lost since.
	Loss time.Time
	// Clock is the latest clock reading, at most an hour old. Behind says that the
	// epoch started while the clock was behind that reading.
	Clock  time.Time
	Behind bool
}

// SetEvictionCredit starts a feed's eviction-credit epoch.
func (s *State) SetEvictionCredit(feed string, credit EvictionCredit) error {
	behind := "no"
	if credit.Behind {
		behind = "yes"
	}
	return s.putKnown("eviction-credit", feed, []StateField{
		{Name: "start", Value: formatUnix(credit.Start)},
		{Name: "budget", Value: strconv.FormatInt(credit.Budget, 10)},
		{Name: "entries", Value: strconv.Itoa(credit.Entries)},
		{Name: "loss", Value: formatUnix(credit.Loss)},
		{Name: "clock", Value: formatUnix(credit.Clock)},
		{Name: "behind", Value: behind},
	})
}

// EvictionCredit returns a feed's eviction-credit epoch, if there is one.
func (s *State) EvictionCredit(feed string) (EvictionCredit, bool) {
	record, ok := s.Record("eviction-credit", feed)
	if !ok {
		return EvictionCredit{}, false
	}
	credit, err := parseEvictionCredit(record)
	return credit, err == nil
}

func parseEvictionCredit(record StateRecord) (credit EvictionCredit, err error) {
	if credit.Start, err = auditTime(record, "start"); err != nil {
		return EvictionCredit{}, err
	}
	if credit.Loss, err = auditTime(record, "loss"); err != nil {
		return EvictionCredit{}, err
	}
	if credit.Clock, err = auditTime(record, "clock"); err != nil {
		return EvictionCredit{}, err
	}
	behind, _ := fieldValue(record.Fields, "behind")
	if behind != "yes" && behind != "no" {
		return EvictionCredit{}, fmt.Errorf("invalid eviction credit: behind %q", behind)
	}
	credit.Behind = behind == "yes"
	budget, _ := fieldValue(record.Fields, "budget")
	entries, _ := fieldValue(record.Fields, "entries")
	count, countErr := parseDecimal(entries)
	if credit.Budget, err = parseDecimal(budget); err != nil || countErr != nil || count > math.MaxInt32 || credit.Start.IsZero() {
		return EvictionCredit{}, fmt.Errorf("invalid eviction credit: start %v, budget %q, entries %q", credit.Start, budget, entries)
	}
	credit.Entries = int(count)
	return credit, nil
}

// SetReplacement records the dataset that is staged as the replacement of a
// feed's next eviction, with no failed try yet. An empty ID removes the record.
func (s *State) SetReplacement(feed, datasetID string) error {
	if datasetID == "" {
		s.RemoveRecord("eviction-replacement", feed)
		return nil
	}
	return s.putKnown("eviction-replacement", feed, []StateField{
		{Name: "dataset", Value: datasetID}, {Name: "tries", Value: "0"}, {Name: "bytes", Value: "0"},
	})
}

// Replacement returns the dataset that SetReplacement recorded, or "".
func (s *State) Replacement(feed string) string {
	record, _ := s.Record("eviction-replacement", feed)
	id, _ := fieldValue(record.Fields, "dataset")
	return id
}

// SetReplacementTries records how many tries in a row brought a feed's replacement
// no new verified piece, and the most verified bytes that any try has seen.
func (s *State) SetReplacementTries(feed string, tries, bytes int64) error {
	return s.putKnown("eviction-replacement", feed, []StateField{
		{Name: "tries", Value: strconv.FormatInt(tries, 10)}, {Name: "bytes", Value: strconv.FormatInt(bytes, 10)},
	})
}

// ReplacementTries returns what SetReplacementTries recorded, or zeros.
func (s *State) ReplacementTries(feed string) (tries, bytes int64) {
	record, _ := s.Record("eviction-replacement", feed)
	tries, bytes, _ = parseReplacementTries(record)
	return tries, bytes
}

// parseReplacementTries accepts a record without the fields: an earlier build
// wrote none.
func parseReplacementTries(record StateRecord) (tries, bytes int64, err error) {
	for name, value := range map[string]*int64{"tries": &tries, "bytes": &bytes} {
		if text, ok := fieldValue(record.Fields, name); ok {
			if *value, err = parseDecimal(text); err != nil {
				return 0, 0, fmt.Errorf("invalid replacement %s %q", name, text)
			}
		}
	}
	return tries, bytes, nil
}

// SetReplacementGivenUp records when a dataset was last given up as a replacement.
func (s *State) SetReplacementGivenUp(datasetID string, at time.Time) error {
	return s.putKnown("eviction-given-up", datasetID, []StateField{{Name: "time", Value: formatUnix(at)}})
}

// ReplacementGivenUp returns the time that SetReplacementGivenUp recorded, or the
// zero time.
func (s *State) ReplacementGivenUp(datasetID string) time.Time {
	record, _ := s.Record("eviction-given-up", datasetID)
	at, _ := auditTime(record, "time")
	return at
}

// SetEvictionRetry records the earliest time of the next stop-and-check of a
// dataset that failed one.
func (s *State) SetEvictionRetry(datasetID string, at time.Time) error {
	return s.putKnown("eviction-retry", datasetID, []StateField{{Name: "time", Value: formatUnix(at)}})
}

// EvictionRetry returns the time that SetEvictionRetry recorded, or the zero time.
func (s *State) EvictionRetry(datasetID string) time.Time {
	record, _ := s.Record("eviction-retry", datasetID)
	at, _ := auditTime(record, "time")
	return at
}

// SetFollowChoices records the budget and the collection filters of the last
// follow that passed the class gate. It replaces the earlier filters as a
// whole and keeps unknown fields on every record that stays.
func (s *State) SetFollowChoices(budget int64, only, skip []string) error {
	bytes := []StateField{{Name: "bytes", Value: strconv.FormatInt(budget, 10)}}
	if err := s.putKnown("budget", "", bytes); err != nil {
		return err
	}
	for typeName, names := range map[string][]string{"only": only, "skip": skip} {
		for _, old := range s.Records() {
			if old.Type == typeName && !slices.Contains(names, old.Key) {
				s.RemoveRecord(old.Type, old.Key)
			}
		}
		for _, name := range names {
			if err := s.putKnown(typeName, name, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateKnownRecord(record StateRecord) error {
	switch record.Type {
	case "dataset":
		_, err := parseDatasetRecord(record)
		return err
	case "index":
		_, err := parseIndexRecord(record)
		return err
	case "record":
		_, err := parseRecordState(record)
		return err
	case "quarantine":
		_, err := parseQuarantineRecord(record)
		return err
	case "audit":
		_, _, err := parseAuditTally(record)
		return err
	case "audit-pass":
		_, err := parseAuditPass(record)
		return err
	case "audit-own":
		_, err := parseAuditOwn(record)
		return err
	case "audit-clock", "leave-retry":
		_, err := auditTime(record, "time")
		return err
	case "eviction-retry", "eviction-given-up":
		if !ValidDatasetID(record.Key) {
			return invalidDatasetIDError(record.Key)
		}
		_, err := auditTime(record, "time")
		return err
	case "eviction-credit":
		_, err := parseEvictionCredit(record)
		return err
	case "eviction-replacement":
		if id, _ := fieldValue(record.Fields, "dataset"); !ValidDatasetID(id) {
			return invalidDatasetIDError(id)
		}
		_, _, err := parseReplacementTries(record)
		return err
	case "holders":
		_, err := parseHolderSamples(record)
		return err
	case "rescue":
		_, err := parseRescue(record)
		return err
	default:
		return nil
	}
}

func parseDatasetRecord(record StateRecord) (DatasetState, error) {
	if !ValidDatasetID(record.Key) {
		return DatasetState{}, fmt.Errorf("invalid dataset ID %q", record.Key)
	}
	bytesText, ok := fieldValue(record.Fields, "bytes")
	if !ok {
		return DatasetState{}, errors.New("dataset record lacks bytes")
	}
	bytes, err := parseDecimal(bytesText)
	if err != nil || bytes < 0 {
		return DatasetState{}, fmt.Errorf("invalid dataset bytes %q", bytesText)
	}
	completeText, ok := fieldValue(record.Fields, "complete")
	if !ok || (completeText != "yes" && completeText != "no") {
		return DatasetState{}, fmt.Errorf("invalid complete value %q", completeText)
	}
	lastCheckText, ok := fieldValue(record.Fields, "last-check")
	if !ok {
		return DatasetState{}, errors.New("dataset record lacks last-check")
	}
	lastCheck, err := parseDecimal(lastCheckText)
	if err != nil || lastCheck < 0 {
		return DatasetState{}, fmt.Errorf("invalid last-check %q", lastCheckText)
	}
	return DatasetState{
		ID:        record.Key,
		Bytes:     bytes,
		Complete:  completeText == "yes",
		LastCheck: timeFromUnix(lastCheck),
	}, nil
}

func parseIndexRecord(record StateRecord) (IndexState, error) {
	if !isLowerHashToken(record.Key) {
		return IndexState{}, fmt.Errorf("invalid index info hash %q", record.Key)
	}
	sequenceText, ok := fieldValue(record.Fields, "sequence")
	if !ok {
		return IndexState{}, errors.New("index record lacks sequence")
	}
	sequence, err := strconvParseUint(sequenceText)
	if err != nil {
		return IndexState{}, fmt.Errorf("invalid index sequence %q", sequenceText)
	}
	checkedText, ok := fieldValue(record.Fields, "checked")
	if !ok {
		return IndexState{}, errors.New("index record lacks checked")
	}
	checked, err := parseDecimal(checkedText)
	if err != nil || checked < 0 {
		return IndexState{}, fmt.Errorf("invalid checked time %q", checkedText)
	}
	return IndexState{InfoHash: record.Key, Sequence: sequence, Checked: timeFromUnix(checked)}, nil
}

func parseRecordState(record StateRecord) (RecordState, error) {
	keyText, keyField := fieldValue(record.Fields, "key")
	if !keyField {
		return RecordState{}, errors.New("record lacks key")
	}
	if !isLowerHashToken(keyText) {
		return RecordState{}, fmt.Errorf("invalid feed key %q", keyText)
	}
	if record.Key != "" && record.Key != keyText {
		return RecordState{}, errors.New("record key and key field disagree")
	}
	sequenceText, ok := fieldValue(record.Fields, "sequence")
	if !ok {
		return RecordState{}, errors.New("record lacks sequence")
	}
	sequence, err := strconvParseUint(sequenceText)
	if err != nil {
		return RecordState{}, fmt.Errorf("invalid record sequence %q", sequenceText)
	}
	fetchedText, ok := fieldValue(record.Fields, "fetched")
	if !ok {
		return RecordState{}, errors.New("record lacks fetched")
	}
	fetched, err := parseDecimal(fetchedText)
	if err != nil || fetched < 0 {
		return RecordState{}, fmt.Errorf("invalid fetched time %q", fetchedText)
	}
	return RecordState{Key: keyText, Sequence: sequence, Fetched: timeFromUnix(fetched)}, nil
}

func parseQuarantineRecord(record StateRecord) (QuarantineState, error) {
	if !ValidDatasetID(record.Key) {
		return QuarantineState{}, fmt.Errorf("invalid dataset ID %q", record.Key)
	}
	entryText, ok := fieldValue(record.Fields, "entry")
	if !ok || !isLowerHashToken(entryText) {
		return QuarantineState{}, fmt.Errorf("invalid entry hash %q", entryText)
	}
	return QuarantineState{DatasetID: record.Key, EntryHash: entryText}, nil
}

func parseHolderSamples(record StateRecord) (HolderSamples, error) {
	if !ValidDatasetID(record.Key) {
		return HolderSamples{}, fmt.Errorf("invalid dataset ID %q", record.Key)
	}
	startText, _ := fieldValue(record.Fields, "start")
	start, err := parseDecimal(startText)
	if err != nil {
		return HolderSamples{}, fmt.Errorf("invalid holder sample start %q", startText)
	}
	samples := HolderSamples{DatasetID: record.Key, Start: timeFromUnix(start)}
	countsText, ok := fieldValue(record.Fields, "counts")
	if !ok {
		return HolderSamples{}, errors.New("holders record lacks counts")
	}
	if countsText == "" {
		return samples, nil
	}
	for text := range strings.SplitSeq(countsText, ",") {
		count, err := parseDecimal(text)
		// The limits keep a damaged record from stopping new samples for years,
		// and the sum of its counts inside a 32-bit int.
		if err != nil || len(samples.Counts) == maxHolderCounts || count > math.MaxInt32/maxHolderCounts {
			return HolderSamples{}, fmt.Errorf("invalid holder counts %q", countsText)
		}
		samples.Counts = append(samples.Counts, int(count))
	}
	return samples, nil
}

func parseRescue(record StateRecord) (Rescue, error) {
	if !ValidDatasetID(record.Key) {
		return Rescue{}, fmt.Errorf("invalid dataset ID %q", record.Key)
	}
	startText, _ := fieldValue(record.Fields, "start")
	start, err := parseDecimal(startText)
	if err != nil {
		return Rescue{}, fmt.Errorf("invalid rescue start %q", startText)
	}
	joinedText, _ := fieldValue(record.Fields, "joined")
	joined := slices.Index(rescueJoinNames, joinedText)
	if joined < 0 {
		return Rescue{}, fmt.Errorf("invalid joined value %q", joinedText)
	}
	rescue := Rescue{DatasetID: record.Key, Joined: RescueJoin(joined)}
	if start != 0 {
		rescue.Start = timeFromUnix(start)
	} else if rescue.Joined != RescueJoining {
		return Rescue{}, errors.New("a rescue that is over has no download to complete")
	}
	return rescue, nil
}

func strconvParseUint(value string) (uint64, error) {
	if value == "" || (len(value) > 1 && value[0] == '0') {
		return 0, errors.New("not canonical decimal")
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, errors.New("not decimal")
		}
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// DatasetIDs returns the active dataset IDs in sorted order.
func (s *State) DatasetIDs() []string {
	return s.datasetIDs()
}

// DatasetMap returns the active dataset records keyed by dataset ID.
func (s *State) DatasetMap() map[string]DatasetState {
	out := make(map[string]DatasetState)
	for _, dataset := range s.Datasets() {
		out[dataset.ID] = dataset
	}
	return out
}

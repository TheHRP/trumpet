package index

import (
	"bytes"
	"errors"
	"fmt"
)

var (
	// ErrNotAppendOnly marks a candidate log that does not contain the held
	// log as an exact prefix.
	ErrNotAppendOnly = errors.New("index: candidate log is not an append-only extension")
	// ErrAppendOnly is an alias for ErrNotAppendOnly.
	ErrAppendOnly = ErrNotAppendOnly
	// ErrCandidateNotExtension is an alias for ErrNotAppendOnly.
	ErrCandidateNotExtension = ErrNotAppendOnly
)

// AppendOnlyResult is the entry-for-entry comparison of a held log with a
// candidate log. Segment boundaries are deliberately absent: the comparison
// is over complete entry bytes, including signature lines.
//
// When Accepted is false, LastCommon is the last entry shared by both logs,
// and FirstDiffering is the first entry that differs. If the candidate is
// truncated, FirstDiffering is the held entry the candidate is missing and
// CandidateHasEntry is false. Positions are 1-based; position 0 means there
// is no such entry.
type AppendOnlyResult struct {
	Accepted bool
	OK       bool
	Reason   string

	CommonEntries           int
	LastCommonPosition      int
	LastCommonIndex         int
	LastCommonEntryPosition int
	LastCommon              Entry
	LastCommonEntry         Entry
	LastCommonHash          string
	LastCommonEntryHash     string

	FirstDifferencePosition     int
	FirstDifferingPosition      int
	FirstDifferingEntryPosition int
	FirstDifferenceIndex        int
	FirstDifferingIndex         int
	Index                       int
	Position                    int
	FirstDiffering              Entry
	FirstDifferent              Entry
	FirstDifference             Entry
	FirstDifferingEntry         Entry
	FirstDifferenceEntry        Entry
	FirstDifferingHash          string
	FirstDifferingEntryHash     string
	FirstDifferenceHash         string

	FirstHeldEntry      Entry
	FirstCandidateEntry Entry
	HeldEntry           Entry
	CandidateEntry      Entry
	CandidateHasEntry   bool
}

// Err returns nil when the candidate extends the held log and an
// *AppendOnlyError otherwise.
func (r AppendOnlyResult) Err() error {
	if r.Accepted {
		return nil
	}
	return newAppendOnlyError(r)
}

func newAppendOnlyError(r AppendOnlyResult) *AppendOnlyError {
	return &AppendOnlyError{
		Result:                      r,
		CommonEntries:               r.CommonEntries,
		LastCommonPosition:          r.LastCommonPosition,
		LastCommonIndex:             r.LastCommonIndex,
		LastCommonEntryPosition:     r.LastCommonEntryPosition,
		LastCommon:                  r.LastCommon,
		LastCommonEntry:             r.LastCommonEntry,
		LastCommonHash:              r.LastCommonHash,
		LastCommonEntryHash:         r.LastCommonEntryHash,
		FirstDifferencePosition:     r.FirstDifferencePosition,
		FirstDifferingPosition:      r.FirstDifferingPosition,
		FirstDifferingEntryPosition: r.FirstDifferingEntryPosition,
		FirstDifferenceIndex:        r.FirstDifferenceIndex,
		FirstDifferingIndex:         r.FirstDifferingIndex,
		Index:                       r.Index,
		Position:                    r.Position,
		FirstDiffering:              r.FirstDiffering,
		FirstDifferent:              r.FirstDifferent,
		FirstDifference:             r.FirstDifference,
		FirstDifferingEntry:         r.FirstDifferingEntry,
		FirstDifferenceEntry:        r.FirstDifferenceEntry,
		FirstDifferingHash:          r.FirstDifferingHash,
		FirstDifferingEntryHash:     r.FirstDifferingEntryHash,
		FirstDifferenceHash:         r.FirstDifferenceHash,
		FirstHeldEntry:              r.FirstHeldEntry,
		FirstCandidateEntry:         r.FirstCandidateEntry,
		HeldEntry:                   r.HeldEntry,
		CandidateEntry:              r.CandidateEntry,
		CandidateHasEntry:           r.CandidateHasEntry,
		Reason:                      r.Reason,
	}
}

// AppendOnlyError reports the first place a candidate stops extending the
// held log. It carries both sides of that difference so the caller can warn
// with the last common entry and the first differing entry.
type AppendOnlyError struct {
	Result AppendOnlyResult

	CommonEntries           int
	LastCommonPosition      int
	LastCommonIndex         int
	LastCommonEntryPosition int
	LastCommon              Entry
	LastCommonEntry         Entry
	LastCommonHash          string
	LastCommonEntryHash     string

	FirstDifferencePosition     int
	FirstDifferingPosition      int
	FirstDifferingEntryPosition int
	FirstDifferenceIndex        int
	FirstDifferingIndex         int
	Index                       int
	Position                    int
	FirstDiffering              Entry
	FirstDifferent              Entry
	FirstDifference             Entry
	FirstDifferingEntry         Entry
	FirstDifferenceEntry        Entry
	FirstDifferingHash          string
	FirstDifferingEntryHash     string
	FirstDifferenceHash         string

	FirstHeldEntry      Entry
	FirstCandidateEntry Entry
	HeldEntry           Entry
	CandidateEntry      Entry
	CandidateHasEntry   bool
	Reason              string
}

func (e *AppendOnlyError) Error() string {
	if e == nil {
		return ErrNotAppendOnly.Error()
	}
	reason := e.Reason
	if reason == "" {
		reason = e.Result.Reason
	}
	if reason == "" {
		reason = "held entry bytes are not a prefix of the candidate"
	}
	return ErrNotAppendOnly.Error() + ": " + reason
}

// Unwrap makes errors.Is(err, ErrNotAppendOnly) true.
func (e *AppendOnlyError) Unwrap() error { return ErrNotAppendOnly }

// CompareLogs compares held with candidate entry for entry and byte for byte.
// It does not verify either log; callers pass logs they have already chained
// (and normally authorized). Equal logs and candidates that only append are
// accepted.
func CompareLogs(held, candidate any, starting ...string) AppendOnlyResult {
	result := AppendOnlyResult{}
	heldLog, heldOK := appendOnlyLogValue(held, starting)
	candidateLog, candidateOK := appendOnlyLogValue(candidate, starting)
	if !heldOK || !candidateOK {
		result.Reason = "both arguments must be logs or entry slices"
		return result
	}
	if heldLog.StartingHash != "" && candidateLog.StartingHash != "" && heldLog.StartingHash != candidateLog.StartingHash {
		result.LastCommonHash = heldLog.StartingHash
		result.LastCommonEntryHash = heldLog.StartingHash
		result.LastCommonIndex = -1
		result.FirstDifferencePosition = 1
		result.FirstDifferingPosition = 1
		result.FirstDifferingEntryPosition = 1
		result.FirstDifferenceIndex = 0
		result.FirstDifferingIndex = 0
		result.Index = 0
		result.Position = 1
		result.Reason = fmt.Sprintf("starting hashes differ: held %s, candidate %s", heldLog.StartingHash, candidateLog.StartingHash)
		if len(candidateLog.Entries) > 0 {
			result.CandidateEntry = candidateLog.Entries[0]
			result.CandidateHasEntry = true
			result.FirstDiffering = candidateLog.Entries[0]
			result.FirstDifferent = candidateLog.Entries[0]
			result.FirstDifference = candidateLog.Entries[0]
			result.FirstDifferingEntry = candidateLog.Entries[0]
			result.FirstDifferenceEntry = candidateLog.Entries[0]
			result.FirstDifferingHash = candidateLog.Entries[0].Hash()
			result.FirstDifferingEntryHash = result.FirstDifferingHash
			result.FirstDifferenceHash = result.FirstDifferingHash
		}
		if len(heldLog.Entries) > 0 {
			result.HeldEntry = heldLog.Entries[0]
			result.FirstHeldEntry = heldLog.Entries[0]
		}
		if len(candidateLog.Entries) > 0 {
			result.FirstCandidateEntry = candidateLog.Entries[0]
		}
		return result
	}
	common := 0
	for common < len(heldLog.Entries) && common < len(candidateLog.Entries) {
		if !bytes.Equal(heldLog.Entries[common].Encode(), candidateLog.Entries[common].Encode()) {
			break
		}
		common++
	}

	result.CommonEntries = common
	result.LastCommonPosition = common
	result.LastCommonIndex = common - 1
	result.LastCommonEntryPosition = common
	if common > 0 {
		last := heldLog.Entries[common-1]
		result.LastCommon = last
		result.LastCommonEntry = last
		result.LastCommonHash = last.Hash()
		result.LastCommonEntryHash = result.LastCommonHash
	} else {
		result.LastCommonHash = heldLog.StartingHash
		result.LastCommonEntryHash = heldLog.StartingHash
	}

	if common == len(heldLog.Entries) {
		result.Accepted = true
		result.OK = true
		result.Reason = "candidate extends the held log"
		return result
	}

	position := common + 1
	heldEntry := heldLog.Entries[common]
	result.FirstDifferencePosition = position
	result.FirstDifferingPosition = position
	result.FirstDifferingEntryPosition = position
	result.FirstDifferenceIndex = common
	result.FirstDifferingIndex = common
	result.Index = common
	result.Position = position
	result.HeldEntry = heldEntry
	result.FirstHeldEntry = heldEntry
	result.FirstDiffering = heldEntry
	result.FirstDifferent = heldEntry
	result.FirstDifference = heldEntry
	result.FirstDifferingEntry = heldEntry
	result.FirstDifferenceEntry = heldEntry
	result.FirstDifferingHash = heldEntry.Hash()
	result.FirstDifferingEntryHash = result.FirstDifferingHash
	result.FirstDifferenceHash = result.FirstDifferingHash
	if common < len(candidateLog.Entries) {
		candidateEntry := candidateLog.Entries[common]
		result.CandidateEntry = candidateEntry
		result.CandidateHasEntry = true
		result.FirstCandidateEntry = candidateEntry
		result.FirstDiffering = candidateEntry
		result.FirstDifferent = candidateEntry
		result.FirstDifference = candidateEntry
		result.FirstDifferingEntry = candidateEntry
		result.FirstDifferenceEntry = candidateEntry
		result.FirstDifferingHash = candidateEntry.Hash()
		result.FirstDifferingEntryHash = result.FirstDifferingHash
		result.FirstDifferenceHash = result.FirstDifferingHash
		result.Reason = fmt.Sprintf("entry %d differs: held hash %s, candidate hash %s", position, heldEntry.Hash(), candidateEntry.Hash())
	} else {
		result.CandidateHasEntry = false
		result.Reason = fmt.Sprintf("candidate ends at entry %d: held entry %d (%s) is missing", common, position, heldEntry.Hash())
	}
	return result
}

// CheckAppendOnly rejects candidate unless the held entries are an exact
// prefix of candidate. The returned *AppendOnlyError identifies the last
// common entry and the first difference.
func CheckAppendOnly(held, candidate any, starting ...string) error {
	return CompareLogs(held, candidate, starting...).Err()
}

// CheckAppendOnlyResult is CompareLogs under the Check name.
func CheckAppendOnlyResult(held, candidate any, starting ...string) AppendOnlyResult {
	return CompareLogs(held, candidate, starting...)
}

// CheckExtension is an alias for CheckAppendOnly.
func CheckExtension(held, candidate any, starting ...string) error {
	return CheckAppendOnly(held, candidate, starting...)
}

// VerifyAppendOnly is an alias for CheckAppendOnly.
func VerifyAppendOnly(held, candidate any, starting ...string) error {
	return CheckAppendOnly(held, candidate, starting...)
}

// AppendOnly is an alias for CheckAppendOnly.
func AppendOnly(held, candidate any, starting ...string) error {
	return CheckAppendOnly(held, candidate, starting...)
}

// IsAppendOnly reports whether candidate extends held.
func IsAppendOnly(held, candidate any, starting ...string) bool {
	return CompareLogs(held, candidate, starting...).Accepted
}

// IsExtension is an alias for IsAppendOnly.
func IsExtension(held, candidate any, starting ...string) bool {
	return IsAppendOnly(held, candidate, starting...)
}

// Extends is an alias for IsAppendOnly.
func Extends(held, candidate any, starting ...string) bool {
	return IsAppendOnly(held, candidate, starting...)
}

// AcceptsCandidate is an alias for IsAppendOnly.
func AcceptsCandidate(held, candidate any, starting ...string) bool {
	return IsAppendOnly(held, candidate, starting...)
}

// AppendOnlyCheck is an alias for CheckAppendOnly.
func AppendOnlyCheck(held, candidate any, starting ...string) error {
	return CheckAppendOnly(held, candidate, starting...)
}

// CheckCandidate is an alias for CheckAppendOnly.
func CheckCandidate(held, candidate any, starting ...string) error {
	return CheckAppendOnly(held, candidate, starting...)
}

// CheckEntriesAppendOnly compares two entry slices with an optional shared
// starting hash. It is a convenience for callers that do not have Log values.
func CheckEntriesAppendOnly(held, candidate []Entry, starting ...string) error {
	return CheckAppendOnly(appendOnlyEntriesToLog(held, starting), appendOnlyEntriesToLog(candidate, starting))
}

// CompareEntrySlices is CompareLogs for two entry slices with an optional
// shared starting hash.
func CompareEntrySlices(held, candidate []Entry, starting ...string) AppendOnlyResult {
	return CompareLogs(appendOnlyEntriesToLog(held, starting), appendOnlyEntriesToLog(candidate, starting))
}

// IsEntryExtension reports whether candidate contains held as an exact prefix.
func IsEntryExtension(held, candidate []Entry, starting ...string) bool {
	return CheckEntriesAppendOnly(held, candidate, starting...) == nil
}

func appendOnlyLogValue(value any, starting []string) (Log, bool) {
	switch typed := value.(type) {
	case Log:
		return typed, true
	case *Log:
		if typed != nil {
			return *typed, true
		}
		return Log{}, false
	case []Entry:
		return appendOnlyEntriesToLog(typed, starting), true
	case *[]Entry:
		if typed != nil {
			return appendOnlyEntriesToLog(*typed, starting), true
		}
		return Log{}, false
	default:
		return Log{}, false
	}
}

func appendOnlyEntriesToLog(entries []Entry, starting []string) Log {
	root := ""
	if len(starting) > 0 {
		root = starting[0]
	}
	log := Log{
		RootID:       root,
		StartingHash: root,
		Entries:      append([]Entry(nil), entries...),
	}
	if len(entries) > 0 {
		log.Head = entries[len(entries)-1].Hash()
	} else {
		log.Head = root
	}
	return log
}

// CheckAppend is an alias for CheckAppendOnly.
func CheckAppend(held, candidate any, starting ...string) error {
	return CheckAppendOnly(held, candidate, starting...)
}

// CompareAppendOnly is an alias for CompareLogs.
func CompareAppendOnly(held, candidate any, starting ...string) AppendOnlyResult {
	return CompareLogs(held, candidate, starting...)
}

// CompareEntryLogs is an alias for CompareLogs.
func CompareEntryLogs(held, candidate any, starting ...string) AppendOnlyResult {
	return CompareLogs(held, candidate, starting...)
}

// AcceptCandidate is an alias for IsAppendOnly.
func AcceptCandidate(held, candidate any, starting ...string) bool {
	return IsAppendOnly(held, candidate, starting...)
}

// AcceptExtension is an alias for IsAppendOnly.
func AcceptExtension(held, candidate any, starting ...string) bool {
	return IsAppendOnly(held, candidate, starting...)
}

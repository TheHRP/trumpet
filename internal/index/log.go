package index

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/TheHRP/trumpet/internal/keys"
)

var (
	// ErrInvalidKeyHistory marks key history that cannot authorize this log,
	// for example a new feed-key anchor that is not in the log.
	ErrInvalidKeyHistory = errors.New("index: key history does not fit this log")
	// ErrInvalidKeyAnchor marks a feed-key anchor that is missing or out of
	// order in the log. It also matches ErrInvalidKeyHistory.
	ErrInvalidKeyAnchor = fmt.Errorf("%w: invalid feed-key anchor", ErrInvalidKeyHistory)
	// ErrInvalidStartHash marks an unsupported starting-hash argument.
	ErrInvalidStartHash = errors.New("index: invalid starting hash")

	// ErrKeyHistory is an alias for ErrInvalidKeyHistory.
	ErrKeyHistory = ErrInvalidKeyHistory
)

// KeyHistoryError reports a feed-key term whose anchor cannot be applied to
// the log. Term is 1-based in key-history order.
type KeyHistoryError struct {
	Term        int
	Sequence    uint64
	StatementID string
	Anchor      string
	Position    int
	Reason      string
	Err         error
}

func (e *KeyHistoryError) Error() string {
	where := fmt.Sprintf("index: key history term %d", e.Term)
	if e.Sequence > 0 {
		where += fmt.Sprintf(" (sequence %d)", e.Sequence)
	}
	if e.Anchor != "" {
		where += fmt.Sprintf(" anchor %q", e.Anchor)
	}
	if e.Reason != "" {
		return where + ": " + e.Reason
	}
	if e.Err != nil {
		return where + ": " + e.Err.Error()
	}
	return where
}

func (e *KeyHistoryError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}
	return ErrInvalidKeyHistory
}

// LogEntry is the verification status of one entry. Position is 1-based and
// Index is the same position zero-based. An entry that is well-formed but not
// authorised has Ignored set and a reason; it is still in Log.Entries and
// still chains.
type LogEntry struct {
	Entry           Entry
	Position        int
	Number          int
	Index           int
	Segment         int
	SegmentPosition int
	Hash            string
	Authorized      bool
	Ignored         bool
	Reason          string
	// Frozen is set on an ignored entry that would count without a freeze.
	Frozen bool
	// FrozenBy has the Statement IDs of the freezes that a frozen entry is ignored
	// for, also of one whose cutoff is not in the log.
	FrozenBy []string

	// signer is the feed or operator key whose signature the entry rests on.
	signer ed25519.PublicKey
}

// VerifiedEntry is an alias for LogEntry.
type VerifiedEntry = LogEntry

// EntryStatus is an alias for LogEntry.
type EntryStatus = LogEntry

// IgnoredEntry is one well-formed entry that has no effect because it is
// invalid for its kind or its signature set is not authorised. Position is
// 1-based.
type IgnoredEntry struct {
	Entry           Entry
	Position        int
	Number          int
	Index           int
	Segment         int
	SegmentPosition int
	Hash            string
	Reason          string
}

func (e IgnoredEntry) String() string {
	return fmt.Sprintf("entry %d: %s", e.Position, e.Reason)
}

// OK reports whether this entry was authorised and not ignored.
func (e LogEntry) OK() bool { return e.Authorized && !e.Ignored }

// LogSegment records the entries read from one segment. FirstPosition is the
// 1-based log position of Entries[0].
type LogSegment struct {
	Number        int
	Path          string
	FirstPosition int
	Entries       []Entry
}

type entryLocation struct {
	segment         int
	segmentPosition int
	hash            string
}

// Log is a verified chain of entries read from a directory of segments.
// Entries includes every well-formed entry, including ignored entries, in log
// order. EntryInfo and Ignored are filled when a key set is supplied.
//
// Head is the hash of the last entry, or the starting hash for an empty log.
// Valid is true when the chain, segment sequence and (when requested) key
// history and authorization checks completed. Individual ignored entries do
// not make Valid false.
type Log struct {
	RootID       string
	StartingHash string
	Entries      []Entry
	EntryInfo    []LogEntry
	Ignored      []IgnoredEntry
	Segments     []LogSegment
	Head         string
	Valid        bool
	Err          error
	// UnplacedFreezes holds the freezes whose cutoff is not in this log. The
	// check does not guess a place, so they make no entry ignored: IgnoreNew and
	// RestsOnUnplacedFreeze are for the client that knows what it held before.
	UnplacedFreezes []keys.KeyFreeze

	locations []entryLocation
	// earlier has the entries before this stretch of a fork's log.
	earlier []entryLocation
	// start is the StartingHash of the whole log, in a stretch of a fork's log.
	start string
	// startsAtEntry means StartingHash is an entry of an older stretch of the
	// same log, as after a fork's cutoff, and not a root Statement ID.
	startsAtEntry bool
	// adopted is how many of a fork's entries are the old feed's. VerifyDirectory
	// sets it with their statuses, which the fork's own keys never change.
	adopted int
}

// VerifiedLog is an alias for Log.
type VerifiedLog = Log

// VerificationResult is an alias for Log.
type VerificationResult = Log

// LogVerification is an alias for Log.
type LogVerification = Log

// OK reports whether the log is valid and has no verification error.
func (l Log) OK() bool { return l.Valid && l.Err == nil }

// HeadHash returns the hash of the last entry, or the starting hash when the
// log is empty.
func (l Log) HeadHash() string { return l.Head }

// LastHash is an alias for HeadHash.
func (l Log) LastHash() string { return l.Head }

// EntryAt returns the entry at a 1-based position.
func (l Log) EntryAt(position int) (Entry, bool) {
	if position < 1 || position > len(l.Entries) {
		return Entry{}, false
	}
	return l.Entries[position-1], true
}

// StatusAt returns the verification status of the entry at a 1-based
// position. It is available after verification with a key set.
func (l Log) StatusAt(position int) (LogEntry, bool) {
	if position < 1 || position > len(l.EntryInfo) {
		return LogEntry{}, false
	}
	return l.EntryInfo[position-1], true
}

// Statuses returns one verification status per entry, in log order. It is
// empty unless verification with a key set has run.
func (l Log) Statuses() []LogEntry {
	return append([]LogEntry(nil), l.EntryInfo...)
}

// VerifiedEntries is an alias for Statuses.
func (l Log) VerifiedEntries() []LogEntry {
	return l.Statuses()
}

// IgnoredEntries returns a copy of the ignored-entry report.
func (l Log) IgnoredEntries() []IgnoredEntry {
	return append([]IgnoredEntry(nil), l.Ignored...)
}

// AuthorizedEntries returns the entries that were not ignored, in log order.
// It returns nil unless verification with a key set has run.
func (l Log) AuthorizedEntries() []Entry {
	if len(l.EntryInfo) != len(l.Entries) {
		return nil
	}
	entries := make([]Entry, 0, len(l.Entries))
	for _, status := range l.EntryInfo {
		if status.Authorized && !status.Ignored {
			entries = append(entries, status.Entry)
		}
	}
	return entries
}

// ReadLog reads the segments in dir in numeric order and verifies their chain
// from starting. starting may be a root Statement ID string, a
// keys.RootStatement, or any value with a StatementID() string method. If dir
// has a segments subdirectory, that directory is read; otherwise dir itself
// is treated as the segment directory.
//
// With no key set, ReadLog verifies syntax and the chain. Passing one key set
// also verifies feed-key anchors and every entry's authorization. A key set
// is optional so callers can inspect a log before its key history is
// available; that mode does not claim entries are authorised.
func ReadLog(dir string, args ...any) (Log, error) {
	starting, keySets, err := parseLogReadArgs(args)
	if err != nil {
		return Log{}, err
	}
	if len(keySets) > 1 {
		return Log{}, fmt.Errorf("index: ReadLog accepts at most one key set")
	}
	if starting == nil {
		starting, err = inferLogStartingHash(dir, keySets)
		if err != nil {
			return Log{}, err
		}
	}
	rootID, err := resolveLogStartingHash(starting)
	if err != nil {
		return Log{}, err
	}

	log, err := readLogChainFromDir(dir, rootID)
	if err != nil {
		return log, err
	}
	if len(keySets) == 1 {
		if err := authorizeLogEntries(&log, keySets[0]); err != nil {
			log.Valid = false
			log.Err = err
			return log, err
		}
	}
	return log, nil
}

func parseLogReadArgs(args []any) (starting any, keySets []keys.KeySet, err error) {
	for _, arg := range args {
		switch value := arg.(type) {
		case keys.KeySet:
			keySets = append(keySets, value)
		case *keys.KeySet:
			if value != nil {
				keySets = append(keySets, *value)
			}
		case string:
			starting = value
		case keys.RootStatement:
			starting = value
		case *keys.RootStatement:
			starting = value
		case []byte:
			starting = value
		case interface{ StatementID() string }:
			starting = value
		case interface{ RootStatementID() string }:
			starting = value
		case nil:
			continue
		default:
			return nil, nil, fmt.Errorf("%w: unsupported ReadLog argument %T", ErrInvalidStartHash, arg)
		}
	}
	return starting, keySets, nil
}

func inferLogStartingHash(dir string, keySets []keys.KeySet) (string, error) {
	if len(keySets) == 1 {
		history := keySets[0].FeedKeyHistory
		if len(history) > 0 {
			anchor := history[0].Anchor
			if anchor != "" && (history[0].Sequence == 0 || history[0].Sequence == 1) {
				return anchor, nil
			}
		}
	}
	return discoverLogStartingHash(dir, nil)
}

// VerifyLog reads a log and verifies its chain, key-history anchors and the
// authorization of every entry using set. With no key set it performs the
// same syntax and chain checks as ReadLog.
func VerifyLog(dir string, args ...any) (Log, error) {
	return ReadLog(dir, args...)
}

// VerifyLogWithRoot is VerifyLog using root.StatementID() as the first
// entry's previous hash.
func VerifyLogWithRoot(dir string, root any, set keys.KeySet) (Log, error) {
	return VerifyLog(dir, root, set)
}

// VerifyAuthorization applies set to an already chained log. It does not
// re-read the directory or change which entries are in the chain. In a fork's
// log, set decides only the entries after the cutoff.
func VerifyAuthorization(log *Log, set keys.KeySet) error {
	if log == nil {
		return fmt.Errorf("index: nil log")
	}
	if log.Err != nil {
		return log.Err
	}
	authorize := authorizeLogEntries
	if log.adopted > 0 {
		authorize = (*Log).authorizeAfterCutoff
	}
	if err := authorize(log, set); err != nil {
		log.Valid = false
		log.Err = err
		return err
	}
	log.Valid = true
	return nil
}

func resolveLogStartingHash(starting any) (string, error) {
	switch value := starting.(type) {
	case string:
		if strings.HasPrefix(value, "trumpet1-") {
			address, err := keys.ParseFeedAddress(value)
			if err != nil {
				return "", fmt.Errorf("%w: %v", ErrInvalidStartHash, err)
			}
			return address.RootStatementID(), nil
		}
		return value, nil
	case keys.RootStatement:
		return value.StatementID(), nil
	case *keys.RootStatement:
		if value == nil {
			return "", ErrInvalidStartHash
		}
		return value.StatementID(), nil
	case []byte:
		if len(value) == 32 {
			// A root Statement ID is the base32 of a 32-byte SHA-256.
			// Accept the raw hash as a convenience, as well as the exact
			// root statement bytes.
			return keys.EncodePublicKey(ed25519.PublicKey(value)), nil
		}
		return keys.RootStatementID(value), nil
	case interface{ StatementID() string }:
		return value.StatementID(), nil
	case interface{ RootStatementID() string }:
		return value.RootStatementID(), nil
	default:
		return "", fmt.Errorf("%w: %T", ErrInvalidStartHash, starting)
	}
}

type numberedSegmentFile struct {
	number int
	path   string
}

// resolveLogSegmentDirectory returns the directory that holds the segment files for
// the path a caller gave. An index directory has a segments subdirectory; a
// caller may also pass the segment directory itself.
func resolveLogSegmentDirectory(dir string) string {
	nested := filepath.Join(dir, "segments")
	// A direct segment directory may sit beside unrelated files, including
	// a directory named segments. Prefer its own segment files.
	if dirEntries, err := os.ReadDir(dir); err == nil {
		for _, entry := range dirEntries {
			if entry.IsDir() {
				continue
			}
			if isNumberedSegmentFile(entry.Name()) || segmentNameStartsWithDigit(entry.Name()) {
				return dir
			}
		}
	}
	if info, err := os.Stat(nested); err == nil && info.IsDir() {
		return nested
	}
	if info, err := os.Stat(filepath.Join(dir, "key-statements")); err == nil && info.IsDir() {
		return nested
	}
	for _, name := range []string{"root.txt", "policy.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return nested
		}
	}
	return dir
}

func readLogChainFromDir(dir, startingHash string) (Log, error) {
	log := Log{
		RootID:       startingHash,
		StartingHash: startingHash,
		Head:         startingHash,
		Valid:        false,
	}

	segmentDir := resolveLogSegmentDirectory(dir)

	dirEntries, err := os.ReadDir(segmentDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			log.Valid = true
			return log, nil
		}
		return log, err
	}

	files := make([]numberedSegmentFile, 0, len(dirEntries))
	for _, dirEntry := range dirEntries {
		name := dirEntry.Name()
		if !isNumberedSegmentFile(name) {
			if segmentNameStartsWithDigit(name) {
				position := len(log.Entries) + 1
				return log, &SegmentError{
					Segment:         0,
					Position:        position,
					Index:           position - 1,
					SegmentPosition: 1,
					Path:            filepath.Join(segmentDir, name),
					Err:             fmt.Errorf("%w: invalid segment file name %q", ErrInvalidSegmentNumber, name),
				}
			}
			continue
		}
		if dirEntry.IsDir() {
			number := segmentNumberFromFilePath(name)
			return log, &SegmentError{
				Segment:         number,
				Position:        len(log.Entries) + 1,
				Index:           len(log.Entries),
				SegmentPosition: 1,
				Path:            filepath.Join(segmentDir, name),
				Err:             fmt.Errorf("%w: segment path is a directory", ErrSegmentFormat),
			}
		}
		number := segmentNumberFromFilePath(name)
		if number < 1 {
			return log, &SegmentError{
				Segment:         number,
				Position:        len(log.Entries) + 1,
				Index:           len(log.Entries),
				SegmentPosition: 1,
				Path:            filepath.Join(segmentDir, name),
				Err:             fmt.Errorf("%w: %s", ErrInvalidSegmentNumber, name),
			}
		}
		files = append(files, numberedSegmentFile{number: number, path: filepath.Join(segmentDir, name)})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].number < files[j].number })

	if len(files) == 0 {
		log.Valid = true
		return log, nil
	}

	expected := 1
	for _, file := range files {
		if file.number != expected {
			position := len(log.Entries) + 1
			err := &ChainError{
				Position:        position,
				Index:           position - 1,
				Expected:        log.Head,
				Actual:          "",
				Err:             fmt.Errorf("%w: segment %06d is missing before %06d", ErrSegmentMissing, expected, file.number),
				Segment:         expected,
				SegmentPosition: 1,
			}
			log.Err = err
			return log, err
		}

		entries, segmentErr := ReadSegment(file.path)
		segment := LogSegment{
			Number:        file.number,
			Path:          file.path,
			FirstPosition: len(log.Entries) + 1,
		}
		log.Segments = append(log.Segments, segment)
		segmentIndex := len(log.Segments) - 1

		for i, entry := range entries {
			if err := appendEntryToLog(&log, entry, file.number, i+1); err != nil {
				log.Err = err
				return log, err
			}
			log.Segments[segmentIndex].Entries = append(log.Segments[segmentIndex].Entries, entry)
		}

		if segmentErr != nil {
			var parsed *SegmentError
			if errors.As(segmentErr, &parsed) {
				copied := *parsed
				copied.Segment = file.number
				copied.Path = file.path
				copied.Position = len(log.Entries) + 1
				copied.Index = len(log.Entries)
				if copied.SegmentPosition < 1 {
					copied.SegmentPosition = len(entries) + 1
				}
				segmentErr = &copied
			}
			log.Err = segmentErr
			return log, segmentErr
		}
		expected++
	}

	log.Valid = true
	return log, nil
}

func appendEntryToLog(log *Log, entry Entry, segment, segmentPosition int) error {
	position := len(log.Entries) + 1
	if entry.Previous != log.Head {
		return &ChainError{
			Position:        position,
			Index:           position - 1,
			Expected:        log.Head,
			Actual:          entry.Previous,
			Segment:         segment,
			SegmentPosition: segmentPosition,
		}
	}
	hash := entry.Hash()
	if hash == "" {
		return &ChainError{
			Position:        position,
			Index:           position - 1,
			Expected:        log.Head,
			Actual:          entry.Previous,
			Err:             ErrEntryFormat,
			Segment:         segment,
			SegmentPosition: segmentPosition,
		}
	}
	log.Entries = append(log.Entries, entry)
	log.locations = append(log.locations, entryLocation{
		segment:         segment,
		segmentPosition: segmentPosition,
		hash:            hash,
	})
	log.Head = hash
	return nil
}

type logPositionedFeedKey struct {
	key      ed25519.PublicKey
	position int
	term     keys.FeedKeyTerm
	termAt   int
}

func authorizeLogEntries(log *Log, set keys.KeySet) error {
	log.EntryInfo = nil
	log.Ignored = nil
	log.UnplacedFreezes = nil
	if set.Err != nil {
		return set.Err
	}

	terms, err := positionFeedKeysForLog(log, set)
	if err != nil {
		return err
	}

	freezes := log.placeFreezes(set.Freezes)
	cut := set.CutFeedKeys()
	log.EntryInfo = make([]LogEntry, 0, len(log.Entries))
	log.Ignored = nil
	for i, entry := range log.Entries {
		position := i + 1
		location := entryLocation{}
		if i < len(log.locations) {
			location = log.locations[i]
		}
		status := LogEntry{
			Entry:           entry,
			Position:        position,
			Number:          position,
			Index:           i,
			Segment:         location.segment,
			SegmentPosition: location.segmentPosition,
			Hash:            location.hash,
		}
		if status.Hash == "" {
			status.Hash = entry.Hash()
		}

		reason := entryAuthorizationIgnoredReason(entry, position, terms, set.OperatorKey, set.TrusteeKeys)
		if reason == "" {
			status.Authorized = true
			status.signer = set.OperatorKey
			if entry.Kind == KindAdd {
				status.signer = feedKeyAtLogPosition(terms, position)
			}
			var by []keys.KeyFreeze
			for _, freeze := range freezes {
				if freeze.position < position && status.signedBy(freeze.KeyFreeze) {
					by = append(by, freeze.KeyFreeze)
				}
			}
			if len(by) > 0 {
				for _, freeze := range log.UnplacedFreezes {
					if status.signedBy(freeze) {
						by = append(by, freeze)
					}
				}
				status.freeze(fmt.Sprintf("%s: signed after the cutoff of a freeze of its key", entry.Kind), by)
			}
		} else {
			status.Ignored = true
			status.Reason = reason
			// A freeze of the operator key also takes back the feed keys it named later.
			if signers := entry.Signers(); entry.Kind == KindAdd && len(signers) == 1 {
				for _, named := range cut {
					if publicKeyBytesEqual(signers[0], named.Key) {
						status.Frozen, status.FrozenBy = true, append(status.FrozenBy, named.Freezes...)
					}
				}
			}
		}
		if status.Ignored {
			log.Ignored = append(log.Ignored, status.ignoredEntry())
		}
		log.EntryInfo = append(log.EntryInfo, status)
	}
	log.Valid = true
	log.Err = nil
	return nil
}

func (e LogEntry) ignoredEntry() IgnoredEntry {
	return IgnoredEntry{
		Entry:           e.Entry,
		Position:        e.Position,
		Number:          e.Number,
		Index:           e.Index,
		Segment:         e.Segment,
		SegmentPosition: e.SegmentPosition,
		Hash:            e.Hash,
		Reason:          e.Reason,
	}
}

func (e *LogEntry) freeze(reason string, freezes []keys.KeyFreeze) {
	e.Authorized, e.Ignored, e.Frozen, e.Reason = false, true, true, reason
	e.FrozenBy = nil
	for _, freeze := range freezes {
		e.FrozenBy = append(e.FrozenBy, freeze.StatementID)
	}
}

// signedBy reports whether the entry rests on the key that freeze names.
func (e LogEntry) signedBy(freeze keys.KeyFreeze) bool {
	return freeze.Operator == (e.Entry.Kind != KindAdd) && publicKeyBytesEqual(e.signer, freeze.Key)
}

type placedFreeze struct {
	keys.KeyFreeze
	position int // of the cutoff
}

// placeFreezes finds the cutoff of each freeze, and leaves the freezes without
// one in UnplacedFreezes. A cutoff before this stretch of the log is at 0.
func (l *Log) placeFreezes(freezes []keys.KeyFreeze) []placedFreeze {
	if len(freezes) == 0 {
		return nil
	}
	positions := map[string]int{l.StartingHash: 0, l.start: 0}
	for _, location := range l.earlier {
		positions[location.hash] = 0
	}
	for i, location := range l.locations {
		positions[location.hash] = i + 1
	}
	if len(l.locations) == 0 { // a log built by hand
		for i, entry := range l.Entries {
			positions[entry.Hash()] = i + 1
		}
	}
	var placed []placedFreeze
	for _, freeze := range freezes {
		if position, ok := positions[freeze.After]; ok {
			placed = append(placed, placedFreeze{freeze, position})
		} else {
			l.UnplacedFreezes = append(l.UnplacedFreezes, freeze)
		}
	}
	return placed
}

// unplacedFreezes returns the freezes without a place that name the key the entry
// at a 1-based position rests on. A fork's own freezes do not reach the part of the
// log that it adopted.
func (l Log) unplacedFreezes(position int) []keys.KeyFreeze {
	status, ok := l.StatusAt(position)
	if !ok || !status.OK() || position <= l.adopted {
		return nil
	}
	var found []keys.KeyFreeze
	for _, freeze := range l.UnplacedFreezes {
		if status.signedBy(freeze) {
			found = append(found, freeze)
		}
	}
	return found
}

// RestsOnUnplacedFreeze reports whether the entry at a 1-based position counts
// only as long as nobody knows on which side of a freeze's cutoff it is.
func (l Log) RestsOnUnplacedFreeze(position int) bool {
	return len(l.unplacedFreezes(position)) > 0
}

// HeldBack reports whether the entry at a 1-based position is one that IgnoreNew
// ignored. It can still count, once the log has the cutoff.
func (l Log) HeldBack(position int) bool {
	status, ok := l.StatusAt(position)
	return ok && status.Frozen && position > l.adopted && slices.ContainsFunc(l.UnplacedFreezes, status.signedBy)
}

// IgnoreNew ignores the entries by a key with an unplaced freeze that isNew
// reports as new to this client since that freeze. The others keep their effect.
// It changes l only, not the logs that share its entries.
func (l *Log) IgnoreNew(isNew func(entryHash string, freeze keys.KeyFreeze) bool) {
	if len(l.UnplacedFreezes) == 0 {
		return
	}
	l.EntryInfo = slices.Clone(l.EntryInfo)
	l.Ignored = nil
	for i := range l.EntryInfo {
		status := &l.EntryInfo[i]
		unplaced := l.unplacedFreezes(i + 1)
		if slices.ContainsFunc(unplaced, func(freeze keys.KeyFreeze) bool { return isNew(status.Hash, freeze) }) {
			status.freeze(fmt.Sprintf("%s: new since a freeze of its key whose cutoff is not in this log", status.Entry.Kind), unplaced)
		}
		if status.Ignored {
			l.Ignored = append(l.Ignored, status.ignoredEntry())
		}
	}
}

func positionFeedKeysForLog(log *Log, set keys.KeySet) ([]logPositionedFeedKey, error) {
	terms := append([]keys.FeedKeyTerm(nil), set.FeedKeyHistory...)
	if len(terms) == 0 && len(set.FeedKey) == keys.PublicKeySize {
		// A hand-built KeySet may carry only the current key. Treat it as the
		// key for the whole log. ResolveKeySet always supplies the real terms.
		terms = []keys.FeedKeyTerm{{FeedKey: set.FeedKey, Sequence: 1, Anchor: log.StartingHash}}
	}
	if len(terms) == 0 {
		return nil, nil
	}

	entryPositions := make(map[string]int, len(log.Entries))
	for i, entry := range log.Entries {
		hash := entry.Hash()
		if hash != "" {
			if _, exists := entryPositions[hash]; !exists {
				entryPositions[hash] = i + 1
			}
		}
	}

	positioned := make([]logPositionedFeedKey, 0, len(terms))
	previousPosition := 0
	for i, term := range terms {
		sequence := term.Sequence
		if sequence == 0 {
			sequence = term.Statement.Sequence
		}
		anchor := term.Anchor
		if anchor == "" && sequence >= 2 {
			anchor = term.Statement.After
		}
		feedKey := term.FeedKey
		if len(feedKey) == 0 {
			feedKey = term.Statement.FeedKey
		}
		statementID := term.StatementID
		if statementID == "" {
			statementID = term.Statement.StatementID()
		}
		position := 0

		invalidAnchor := func(reason string) ([]logPositionedFeedKey, error) {
			return nil, &KeyHistoryError{
				Term:        i + 1,
				Sequence:    sequence,
				StatementID: statementID,
				Anchor:      anchor,
				Position:    len(log.Entries),
				Reason:      reason,
				Err:         ErrInvalidKeyAnchor,
			}
		}

		switch {
		case i == 0 && anchor == "" && sequence < 2:
			// Sequence 1 is anchored at the root by definition. A hand-built
			// term with no sequence is treated the same way.
			position = 0
		case i == 0 && sequence == 1 && anchor != log.StartingHash:
			return invalidAnchor("sequence 1 must be anchored at the root Statement ID")
		case anchor == log.StartingHash && (sequence < 2 || log.startsAtEntry):
			position = 0
		case anchor == log.StartingHash:
			return invalidAnchor("a replacement feed key must be anchored at an entry, not the root Statement ID")
		case anchor == "":
			return invalidAnchor("feed-key anchor is missing")
		default:
			var exists bool
			position, exists = entryPositions[anchor]
			if !exists {
				return invalidAnchor("anchor is not an entry in this log")
			}
		}

		if i > 0 && position < previousPosition {
			return nil, &KeyHistoryError{
				Term:        i + 1,
				Sequence:    sequence,
				StatementID: statementID,
				Anchor:      anchor,
				Position:    position,
				Reason:      "anchor is before the previous feed-key anchor",
				Err:         ErrInvalidKeyAnchor,
			}
		}
		positioned = append(positioned, logPositionedFeedKey{
			key:      append(ed25519.PublicKey(nil), feedKey...),
			position: position,
			term:     term,
			termAt:   i + 1,
		})
		previousPosition = position
	}
	return positioned, nil
}

func entryAuthorizationIgnoredReason(entry Entry, position int, terms []logPositionedFeedKey, operator ed25519.PublicKey, trustees []ed25519.PublicKey) string {
	if err := entry.Validate(); err != nil {
		return "invalid entry: " + err.Error()
	}

	signers := entry.Signers()
	switch entry.Kind {
	case KindAdd:
		feedKey := feedKeyAtLogPosition(terms, position)
		if len(feedKey) == 0 {
			return "add: not authorised: no feed key is valid at this position"
		}
		if len(signers) == 1 && publicKeyBytesEqual(signers[0], feedKey) {
			return ""
		}
		return fmt.Sprintf("add: not authorised: requires exactly one signature by the feed key valid at this position, got %d valid signer(s)", len(signers))

	case KindRetire, KindVoid:
		if len(operator) != keys.PublicKeySize {
			return fmt.Sprintf("%s: not authorised: no operator key", entry.Kind)
		}
		if len(signers) == 1 && publicKeyBytesEqual(signers[0], operator) {
			return ""
		}
		return fmt.Sprintf("%s: not authorised: requires exactly one operator signature, got %d valid signer(s)", entry.Kind, len(signers))

	case KindDelete:
		if deleteSignersAuthorizedForLog(signers, operator, trustees) {
			return ""
		}
		return fmt.Sprintf("delete: not authorised: requires one operator signature or that and signatures by at least %d trustees, got %d valid signer(s)", len(trustees)/2+1, len(signers))

	default:
		return fmt.Sprintf("not authorised: unknown entry kind %q", entry.RawKind)
	}
}

func feedKeyAtLogPosition(terms []logPositionedFeedKey, position int) ed25519.PublicKey {
	var selected ed25519.PublicKey
	for _, term := range terms {
		if term.position >= position {
			break
		}
		selected = term.key
	}
	return selected
}

// DeleteSignersAuthorized reports whether signers are the authorized
// ordinary-delete set (the operator alone) or the emergency-erase set (the
// operator and at least a majority of the current trustees). It does not
// decide which entries are otherwise valid.
func DeleteSignersAuthorized(signers []ed25519.PublicKey, operator ed25519.PublicKey, trustees []ed25519.PublicKey) bool {
	return deleteSignersAuthorizedForLog(signers, operator, trustees)
}

func deleteSignersAuthorizedForLog(signers []ed25519.PublicKey, operator ed25519.PublicKey, trustees []ed25519.PublicKey) bool {
	if len(operator) != keys.PublicKeySize {
		return false
	}
	unique := make([]ed25519.PublicKey, 0, len(signers))
	seen := make(map[string]bool, len(signers))
	for _, signer := range signers {
		id := string(signer)
		if seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, signer)
	}
	signers = unique
	if len(signers) == 1 {
		return publicKeyBytesEqual(signers[0], operator)
	}
	allowed := make(map[string]bool, 1+len(trustees))
	allowed[string(operator)] = true
	for _, trustee := range trustees {
		if len(trustee) == keys.PublicKeySize {
			allowed[string(trustee)] = true
		}
	}
	hasOperator := false
	trusteeCount := 0
	for _, signer := range signers {
		if !allowed[string(signer)] {
			return false
		}
		if publicKeyBytesEqual(signer, operator) {
			hasOperator = true
		} else {
			trusteeCount++
		}
	}
	return hasOperator && trusteeCount >= len(trustees)/2+1
}

func publicKeyBytesEqual(a, b ed25519.PublicKey) bool {
	return len(a) == len(b) && bytes.Equal(a, b)
}

// LoadLog is an alias for ReadLog.
func LoadLog(dir string, args ...any) (Log, error) {
	return ReadLog(dir, args...)
}

// ReadLogDir is an alias for ReadLog.
func ReadLogDir(dir string, args ...any) (Log, error) {
	return ReadLog(dir, args...)
}

// CheckLog verifies a log with set. It is an alias for VerifyLog.
func CheckLog(dir string, args ...any) (Log, error) {
	return VerifyLog(dir, args...)
}

// VerifyEntries verifies an in-memory entry list exactly as ReadLog verifies
// segments: chain first, then key-history anchors and entry authorization.
// Segment numbers in the result are zero because there are no files.
func VerifyEntries(entries []Entry, args ...any) (Log, error) {
	starting, keySets, err := parseLogReadArgs(args)
	if err != nil {
		return Log{}, err
	}
	if len(keySets) > 1 {
		return Log{}, fmt.Errorf("index: VerifyEntries accepts at most one key set")
	}
	if starting == nil {
		starting = ""
		if len(keySets) == 1 {
			history := keySets[0].FeedKeyHistory
			if len(history) > 0 && history[0].Anchor != "" &&
				(history[0].Sequence == 0 || history[0].Sequence == 1) {
				starting = history[0].Anchor
			}
		}
		if starting == "" && len(entries) > 0 {
			starting = entries[0].Previous
		}
	}
	rootID, err := resolveLogStartingHash(starting)
	if err != nil {
		return Log{}, err
	}
	log := Log{
		RootID:       rootID,
		StartingHash: rootID,
		Head:         rootID,
	}
	for i, entry := range entries {
		if err := appendEntryToLog(&log, entry, 0, i+1); err != nil {
			log.Err = err
			return log, err
		}
	}
	log.Valid = true
	if len(keySets) == 1 {
		if err := authorizeLogEntries(&log, keySets[0]); err != nil {
			log.Valid = false
			log.Err = err
			return log, err
		}
	}
	return log, nil
}

// VerifyEntryAuthorization is an alias for VerifyEntries.
func VerifyEntryAuthorization(entries []Entry, args ...any) (Log, error) {
	return VerifyEntries(entries, args...)
}

// VerifyLogEntries is an alias for VerifyEntries.
func VerifyLogEntries(entries []Entry, args ...any) (Log, error) {
	return VerifyEntries(entries, args...)
}

// ReadIndex is an alias for ReadLog.
func ReadIndex(dir string, args ...any) (Log, error) {
	return ReadLog(dir, args...)
}

// VerifyIndex is an alias for VerifyLog.
func VerifyIndex(dir string, args ...any) (Log, error) {
	return VerifyLog(dir, args...)
}

// Segment is an alias for LogSegment.
type Segment = LogSegment

// SegmentInfo is an alias for LogSegment.
type SegmentInfo = LogSegment

// Verify is an alias for VerifyLog.
func Verify(dir string, args ...any) (Log, error) {
	return VerifyLog(dir, args...)
}

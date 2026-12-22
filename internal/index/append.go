package index

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/TheHRP/trumpet/internal/keys"
)

// Append adds entries to the log in dir as one new segment, or consecutive
// segments when the batch exceeds MaxSegmentEntries. It first reads and
// verifies the existing chain. If a key set argument is supplied, the key
// history and entry authorization are verified too.
//
// The first new entry must name the current head as its previous hash and the
// whole batch must chain from it. No segment is written when that check fails.
// Empty batches write nothing.
func Append(dir string, args ...any) error {
	starting, entries, keySets, err := parseAppendArguments(args)
	if err != nil {
		return err
	}
	return appendParsedEntries(dir, starting, entries, keySets, 0)
}

func appendParsedEntries(dir string, starting any, entries []Entry, keySets []keys.KeySet, forcedSegment int) error {
	if len(keySets) > 1 {
		return fmt.Errorf("index: Append accepts at most one key set")
	}
	if len(entries) == 0 {
		return nil
	}
	var err error
	if starting == nil {
		starting, err = discoverLogStartingHash(dir, entries)
		if err != nil {
			return err
		}
	}
	rootID, err := resolveLogStartingHash(starting)
	if err != nil {
		return err
	}

	var log Log
	if len(keySets) == 1 {
		log, err = ReadLog(dir, rootID, keySets[0])
	} else {
		log, err = ReadLog(dir, rootID)
	}
	if err != nil {
		return err
	}
	if !log.Valid {
		return fmt.Errorf("index: cannot append to an invalid log")
	}

	if err := CheckChain(entries, log.Head); err != nil {
		if chainErr, ok := err.(*ChainError); ok {
			chainErr.Position += len(log.Entries)
			chainErr.Index += len(log.Entries)
			return chainErr
		}
		return err
	}

	// Encode every batch before creating any file, so a constructed entry
	// with no valid encoding cannot leave a half-written append behind.
	chunkCount := (len(entries) + MaxSegmentEntries - 1) / MaxSegmentEntries
	for start := 0; start < len(entries); start += MaxSegmentEntries {
		end := start + MaxSegmentEntries
		if end > len(entries) {
			end = len(entries)
		}
		if _, err := EncodeSegment(entries[start:end]); err != nil {
			return err
		}
	}

	next := 1
	if len(log.Segments) > 0 {
		next = log.Segments[len(log.Segments)-1].Number + 1
	}
	if forcedSegment != 0 {
		if forcedSegment != next {
			return fmt.Errorf("%w: append would write segment %d, not %d", ErrInvalidSegmentNumber, forcedSegment, next)
		}
		next = forcedSegment
	}
	if next > MaxSegments || chunkCount > MaxSegments-next+1 {
		return fmt.Errorf("%w: append needs segment %d", ErrInvalidSegmentNumber, next)
	}

	segmentDir := resolveLogSegmentDirectory(dir)

	for i := 0; i < chunkCount; i++ {
		// EncodeSegment above is the actual validation; WriteSegment performs
		// the exclusive create and repeats the encoding deterministically.
		start := i * MaxSegmentEntries
		end := start + MaxSegmentEntries
		if end > len(entries) {
			end = len(entries)
		}
		if err := WriteSegment(segmentDir, next+i, entries[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func discoverLogStartingHash(dir string, entries []Entry) (string, error) {
	segmentDir := resolveLogSegmentDirectory(dir)
	dirEntries, err := os.ReadDir(segmentDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if len(entries) > 0 {
				return entries[0].Previous, nil
			}
			return "", nil
		}
		return "", err
	}
	first := ""
	firstNumber := 0
	for _, entry := range dirEntries {
		if !isNumberedSegmentFile(entry.Name()) {
			continue
		}
		number := segmentNumberFromFilePath(entry.Name())
		if first == "" || number < firstNumber {
			first = entry.Name()
			firstNumber = number
		}
	}
	if first == "" {
		if len(entries) > 0 {
			return entries[0].Previous, nil
		}
		return "", nil
	}
	segmentEntries, err := ReadSegment(filepath.Join(segmentDir, first))
	if err != nil {
		return "", err
	}
	if len(segmentEntries) == 0 {
		return "", nil
	}
	return segmentEntries[0].Previous, nil
}

func parseAppendArguments(args []any) (starting any, entries []Entry, keySets []keys.KeySet, err error) {
	for _, arg := range args {
		switch value := arg.(type) {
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
		case []Entry:
			entries = value
		case keys.KeySet:
			keySets = append(keySets, value)
		case *keys.KeySet:
			if value != nil {
				keySets = append(keySets, *value)
			}
		case int:
			// AppendSegment interprets a segment number; Append itself
			// always chooses the next free number.
			continue
		case nil:
			continue
		default:
			return nil, nil, nil, fmt.Errorf("%w: unsupported Append argument %T", ErrInvalidStartHash, arg)
		}
	}
	return starting, entries, keySets, nil
}

// AppendLog is an alias for Append.
func AppendLog(dir string, args ...any) error {
	return AppendSegment(dir, args...)
}

// AppendEntries is Append; argument order does not matter.
func AppendEntries(dir string, args ...any) error {
	return AppendSegment(dir, args...)
}

// AppendSegment is Append with an optional explicit segment number. When the
// number is omitted it is the next free segment. An explicit number must be
// that next free segment, so an append cannot leave a gap.
func AppendSegment(dir string, args ...any) error {
	forced := 0
	hasNumber := false
	rest := make([]any, 0, len(args))
	for _, arg := range args {
		if number, ok := arg.(int); ok {
			if hasNumber {
				return fmt.Errorf("%w: multiple segment numbers", ErrInvalidSegmentNumber)
			}
			forced = number
			hasNumber = true
			continue
		}
		rest = append(rest, arg)
	}
	if !hasNumber {
		return Append(dir, rest...)
	}
	if forced < 1 || forced > MaxSegments {
		return fmt.Errorf("%w: %d", ErrInvalidSegmentNumber, forced)
	}
	starting, entries, keySets, err := parseAppendArguments(rest)
	if err != nil {
		return err
	}
	return appendParsedEntries(dir, starting, entries, keySets, forced)
}

// AppendSegments is an alias for AppendSegment.
func AppendSegments(dir string, args ...any) error {
	return AppendSegment(dir, args...)
}

// AppendToLog appends entries and returns the re-read, verified log. Callers
// that only need the append result can use Append.
func AppendToLog(dir string, args ...any) (Log, error) {
	starting, entries, keySets, err := parseAppendArguments(args)
	if err != nil {
		return Log{}, err
	}
	if err := AppendSegment(dir, args...); err != nil {
		return Log{}, err
	}
	if starting == nil {
		starting, err = discoverLogStartingHash(dir, entries)
		if err != nil {
			return Log{}, err
		}
	}
	if len(keySets) == 1 {
		return ReadLog(dir, starting, keySets[0])
	}
	return ReadLog(dir, starting)
}

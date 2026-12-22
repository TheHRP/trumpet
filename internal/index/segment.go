package index

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SegmentVersion is the only segment format version defined.
	SegmentVersion = 1
	// SegmentHeader is the first line of every segment file.
	SegmentHeader = "trumpet-segment 1"
	// SegmentMagic is an alias for SegmentHeader.
	SegmentMagic = SegmentHeader
	// SegmentHeaderLine is an alias for SegmentHeader.
	SegmentHeaderLine = SegmentHeader
	// MaxSegmentEntries is the largest number of entries in one segment.
	MaxSegmentEntries = 10_000
	// MaxEntriesPerSegment is an alias for MaxSegmentEntries.
	MaxEntriesPerSegment = MaxSegmentEntries
	// MaxSegments is the largest segment number.
	MaxSegments = 999_999
)

var (
	// ErrSegmentFormat marks bytes that are not a syntactically valid segment.
	ErrSegmentFormat = errors.New("index: malformed segment")
	// ErrSegmentVersion marks an unsupported segment format version.
	ErrSegmentVersion = fmt.Errorf("%w: unsupported segment version", ErrSegmentFormat)
	// ErrSegmentTruncated marks a segment whose final entry or header has no LF.
	ErrSegmentTruncated = fmt.Errorf("%w: segment ends in a partial line", ErrSegmentFormat)
	// ErrEmptySegment marks a segment that contains only its header. The format
	// writes no empty segment; an empty log has no segment files.
	ErrEmptySegment = fmt.Errorf("%w: segment has no entries", ErrSegmentFormat)
	// ErrTooManySegmentEntries marks a segment over MaxSegmentEntries.
	ErrTooManySegmentEntries = fmt.Errorf("%w: segment has more than 10000 entries", ErrSegmentFormat)
	// ErrSegmentExists means a writer was asked to replace a segment. Segments
	// are immutable once written.
	ErrSegmentExists = errors.New("index: segment already exists")
	// ErrInvalidSegmentNumber marks a number outside 1 through 999999.
	ErrInvalidSegmentNumber = errors.New("index: invalid segment number")
	// ErrSegmentMissing marks a gap in the segment sequence.
	ErrSegmentMissing = errors.New("index: missing segment")

	// Common aliases for the segment errors.
	ErrSegmentMalformed      = ErrSegmentFormat
	ErrInvalidSegment        = ErrSegmentFormat
	ErrSegmentEmpty          = ErrEmptySegment
	ErrSegmentTooManyEntries = ErrTooManySegmentEntries
	ErrSegmentAlreadyExists  = ErrSegmentExists
	ErrSegmentAlreadyWritten = ErrSegmentExists
	ErrSegmentImmutable      = ErrSegmentExists
	ErrSegmentNumber         = ErrInvalidSegmentNumber
	ErrMissingSegment        = ErrSegmentMissing
	ErrSegmentGap            = ErrSegmentMissing
)

// SegmentError locates a malformed segment. Position and Index are log-wide
// when the error came from ReadLog, and segment-local when it came directly
// from ReadSegment. SegmentPosition is always segment-local. Both positions
// are 1-based; Index is zero-based.
type SegmentError struct {
	Segment         int
	Position        int
	Index           int
	SegmentPosition int
	Path            string
	Err             error
}

func (e *SegmentError) Error() string {
	where := "index: segment"
	if e.Segment > 0 {
		where += fmt.Sprintf(" %d", e.Segment)
	}
	if e.SegmentPosition > 0 {
		where += fmt.Sprintf(", entry %d", e.SegmentPosition)
	}
	if e.Position > 0 && e.Position != e.SegmentPosition {
		where += fmt.Sprintf(" (log entry %d)", e.Position)
	}
	if e.Err != nil {
		return where + ": " + e.Err.Error()
	}
	return where
}

// Unwrap returns the underlying format error.
func (e *SegmentError) Unwrap() error { return e.Err }

// SegmentFileName returns the six-digit file name for a segment number, or ""
// when the number is outside 1 through 999999.
func SegmentFileName(number int) string {
	if number < 1 || number > MaxSegments {
		return ""
	}
	return fmt.Sprintf("%06d", number)
}

// SegmentName is an alias for SegmentFileName.
func SegmentName(number int) string { return SegmentFileName(number) }

// SegmentPath returns the path for a segment number. It prefers an existing
// dir/NNNNNN, then the segments subdirectory of an index root. It returns ""
// for an invalid number.
func SegmentPath(dir string, number int) string {
	name := SegmentFileName(number)
	if name == "" {
		return ""
	}
	return filepath.Join(resolveLogSegmentDirectory(dir), name)
}

// IndexSegmentPath returns root/segments/NNNNNN for a segment number, or ""
// for an invalid number.
func IndexSegmentPath(root string, number int) string {
	return SegmentPath(filepath.Join(root, "segments"), number)
}

// SegmentPathInIndex is an alias for IndexSegmentPath.
func SegmentPathInIndex(root string, number int) string {
	return IndexSegmentPath(root, number)
}

// EncodeSegment returns the complete segment bytes for entries. It refuses an
// empty segment and more than MaxSegmentEntries entries.
func EncodeSegment(entries []Entry) ([]byte, error) {
	if len(entries) == 0 {
		return nil, ErrEmptySegment
	}
	if len(entries) > MaxSegmentEntries {
		return nil, ErrTooManySegmentEntries
	}

	var encoded bytes.Buffer
	encoded.WriteString(SegmentHeader)
	encoded.WriteByte('\n')
	for i, entry := range entries {
		block, err := entry.EncodeE()
		if err != nil {
			return nil, fmt.Errorf("index: segment entry %d: %w", i+1, err)
		}
		if len(block) == 0 {
			return nil, fmt.Errorf("index: segment entry %d: %w", i+1, ErrEntryFormat)
		}
		// A segment must contain complete entry blocks, never a body-line
		// shortcut accepted by ParseEntry.
		if !bytes.HasPrefix(block, []byte(entryMagic+"\n")) {
			return nil, fmt.Errorf("index: segment entry %d: %w", i+1, ErrEntryFormat)
		}
		if block[len(block)-1] != '\n' {
			return nil, fmt.Errorf("index: segment entry %d: %w", i+1, ErrEntryFormat)
		}
		parsed, err := ParseEntry(block)
		if err != nil {
			return nil, fmt.Errorf("index: segment entry %d: %w", i+1, err)
		}
		if reparsed := parsed.Encode(); !bytes.Equal(reparsed, block) {
			return nil, fmt.Errorf("index: segment entry %d: %w", i+1, ErrEntryFormat)
		}
		encoded.Write(block)
	}
	return encoded.Bytes(), nil
}

// WriteSegment writes entries as a segment. It accepts either
//
//	WriteSegment(dir, number, entries)
//	WriteSegment(dir, entries, number)
//	WriteSegment(path, entries)
//
// The one-entry-list form treats an existing directory as a segment
// directory and chooses the next free segment number; otherwise it is the
// exact file path. The file is created with O_EXCL: an existing segment is never opened
// for writing, even when its bytes are identical.
func WriteSegment(destination string, args ...any) error {
	number, entries, exact, err := parseSegmentWriteArgs(destination, args)
	if err != nil {
		return err
	}
	if exact {
		return WriteSegmentFile(destination, entries)
	}
	name := SegmentFileName(number)
	if name == "" {
		return fmt.Errorf("%w: %d", ErrInvalidSegmentNumber, number)
	}
	return WriteSegmentFile(filepath.Join(resolveLogSegmentDirectory(destination), name), entries)
}

func parseSegmentWriteArgs(destination string, args []any) (number int, entries []Entry, exact bool, err error) {
	switch len(args) {
	case 1:
		entries, ok := args[0].([]Entry)
		if !ok {
			return 0, nil, false, fmt.Errorf("%w: expected an entry list", ErrEntryFormat)
		}
		if info, statErr := os.Stat(destination); statErr == nil && info.IsDir() {
			number, err := nextSegmentNumberInDir(resolveLogSegmentDirectory(destination))
			return number, entries, false, err
		}
		return 0, entries, true, nil
	case 2:
		for _, arg := range args {
			switch value := arg.(type) {
			case []Entry:
				entries = value
			case int:
				number = value
			default:
				return 0, nil, false, fmt.Errorf("%w: WriteSegment argument %T", ErrEntryFormat, arg)
			}
		}
		if entries == nil {
			return 0, nil, false, fmt.Errorf("%w: expected an entry list", ErrEntryFormat)
		}
		return number, entries, false, nil
	default:
		return 0, nil, false, fmt.Errorf("%w: WriteSegment takes a destination, a number and entries", ErrEntryFormat)
	}
}

func nextSegmentNumberInDir(dir string) (int, error) {
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 1, nil
		}
		return 0, err
	}
	max := 0
	for _, entry := range dirEntries {
		if !isNumberedSegmentFile(entry.Name()) {
			continue
		}
		number := segmentNumberFromFilePath(entry.Name())
		if number > max {
			max = number
		}
	}
	return max + 1, nil
}

// WriteIndexSegment writes a segment under root/segments, the path used inside
// an index directory. It accepts the same argument forms as WriteSegment.
func WriteIndexSegment(root string, args ...any) error {
	dir := filepath.Join(root, "segments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return WriteSegment(dir, args...)
}

// WriteSegmentFile writes entries to the exact segment path. The parent
// directory is created when needed. The file is created with O_EXCL, so a
// failure can never replace an existing segment. A newly created file is
// left in place if a write fails: deleting it would be a destructive
// operation outside internal/store, and leaving a visibly incomplete file is
// safer than silently erasing evidence of the failed write.
func WriteSegmentFile(path string, entries []Entry) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%w: %w: %s", ErrSegmentExists, os.ErrExist, path)
	}
	encoded, err := EncodeSegment(entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %w", ErrSegmentExists, err)
		}
		return err
	}

	if err := writeSegmentAll(file, encoded); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return nil
}

func writeSegmentAll(file *os.File, data []byte) error {
	for len(data) > 0 {
		n, err := file.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return fmt.Errorf("index: short segment write")
		}
		data = data[n:]
	}
	return nil
}

// ReadSegment reads one complete segment file. On a format error it returns
// the entries that were complete before the bad entry, together with a
// *SegmentError. With a second argument it reads dir/NNNNNN.
func ReadSegment(path string, number ...int) ([]Entry, error) {
	if len(number) > 1 {
		return nil, fmt.Errorf("%w: ReadSegment accepts one segment number", ErrInvalidSegmentNumber)
	}
	if len(number) == 1 {
		name := SegmentFileName(number[0])
		if name == "" {
			return nil, fmt.Errorf("%w: %d", ErrInvalidSegmentNumber, number[0])
		}
		path = resolveSegmentReadPath(path, name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseSegmentBytes(data, segmentNumberFromFilePath(path), path)
}

// ReadSegmentFile is an alias for ReadSegment.
func ReadSegmentFile(path string, number ...int) ([]Entry, error) {
	return ReadSegment(path, number...)
}

// ParseSegment parses the exact bytes of one segment without touching the
// filesystem.
func ParseSegment(data []byte) ([]Entry, error) {
	return parseSegmentBytes(data, 0, "")
}

// ParseSegmentFile is an alias for ParseSegment.
func ParseSegmentFile(data []byte) ([]Entry, error) { return ParseSegment(data) }

// ReadSegmentAt reads dir/NNNNNN.
func ReadSegmentAt(dir string, number int) ([]Entry, error) {
	name := SegmentFileName(number)
	if name == "" {
		return nil, fmt.Errorf("%w: %d", ErrInvalidSegmentNumber, number)
	}
	return ReadSegment(resolveSegmentReadPath(dir, name))
}

// resolveSegmentReadPath prefers a segment file directly in dir, then the segments
// subdirectory used by an index root.
func resolveSegmentReadPath(dir, name string) string {
	return filepath.Join(resolveLogSegmentDirectory(dir), name)
}

// ReadIndexSegment reads segment number from an index root (or directly
// from a segment directory).
func ReadIndexSegment(root string, number int) ([]Entry, error) {
	return ReadSegmentAt(root, number)
}

func segmentNumberFromFilePath(path string) int {
	name := filepath.Base(path)
	if !isNumberedSegmentFile(name) {
		return 0
	}
	var number int
	_, _ = fmt.Sscanf(name, "%06d", &number)
	return number
}

func isNumberedSegmentFile(name string) bool {
	if len(name) != 6 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

func segmentNameStartsWithDigit(name string) bool {
	return name != "" && name[0] >= '0' && name[0] <= '9'
}

func parseSegmentBytes(data []byte, segment int, path string) ([]Entry, error) {
	fail := func(position int, err error) ([]Entry, error) {
		if position < 1 {
			position = 1
		}
		return nil, &SegmentError{
			Segment:         segment,
			Position:        position,
			Index:           position - 1,
			SegmentPosition: position,
			Path:            path,
			Err:             err,
		}
	}

	if len(data) == 0 {
		return fail(1, ErrEmptySegment)
	}
	truncated := data[len(data)-1] != '\n'
	completeEnd := len(data)
	partial := ""
	if truncated {
		lastLF := bytes.LastIndexByte(data, '\n')
		if lastLF < 0 {
			return fail(1, ErrSegmentTruncated)
		}
		completeEnd = lastLF + 1
		partial = string(data[completeEnd:])
	}

	firstLF := bytes.IndexByte(data[:completeEnd], '\n')
	if firstLF < 0 {
		return fail(1, ErrSegmentTruncated)
	}
	header := string(data[:firstLF])
	if header != SegmentHeader {
		if strings.HasPrefix(header, "trumpet-segment ") {
			return fail(1, fmt.Errorf("%w: %q", ErrSegmentVersion, header))
		}
		return fail(1, fmt.Errorf("%w: first line is %q", ErrSegmentFormat, header))
	}
	if firstLF == completeEnd-1 && !truncated {
		return fail(1, ErrEmptySegment)
	}

	// The split below only recognises entry starts after the header. Any
	// other line remains part of the preceding entry block, where ParseEntry
	// rejects it at that entry rather than silently accepting a body line.
	lines := []string(nil)
	if completeEnd > firstLF+1 {
		lines = strings.Split(string(data[firstLF+1:completeEnd-1]), "\n")
	}
	entries, parseErr := parseSegmentEntryLines(lines, segment, path)
	if !truncated {
		return entries, parseErr
	}

	// The final partial line belongs to the entry it interrupts unless it is
	// itself the beginning of a new magic line. Do not expose that entry as a
	// complete prefix of the log.
	starts := 0
	for _, line := range lines {
		if isSegmentEntryStart(line) {
			starts++
		}
	}
	wanted := starts - 1
	position := starts
	if isPartialSegmentEntryStart(partial) {
		wanted = starts
		position = starts + 1
	}
	if wanted < 0 {
		wanted = 0
	}
	if position < 1 {
		position = 1
	}
	if parseErr != nil {
		var segmentErr *SegmentError
		if errors.As(parseErr, &segmentErr) && segmentErr.SegmentPosition <= wanted {
			return entries, parseErr
		}
	}
	if len(entries) > wanted {
		entries = entries[:wanted]
	}
	return entries, &SegmentError{
		Segment:         segment,
		Position:        position,
		Index:           position - 1,
		SegmentPosition: position,
		Path:            path,
		Err:             ErrSegmentTruncated,
	}
}

func parseSegmentEntryLines(lines []string, segment int, path string) ([]Entry, error) {
	entries := make([]Entry, 0, len(lines)/3)
	for start := 0; start < len(lines); {
		end := start + 1
		for end < len(lines) && !isSegmentEntryStart(lines[end]) {
			end++
		}
		position := len(entries) + 1
		blockLines := lines[start:end]
		if len(blockLines) == 0 || blockLines[0] == "" {
			return entries, &SegmentError{
				Segment:         segment,
				Position:        position,
				Index:           position - 1,
				SegmentPosition: position,
				Path:            path,
				Err:             fmt.Errorf("%w: empty entry", ErrEntryFormat),
			}
		}
		first := blockLines[0]
		if first != entryMagic {
			err := fmt.Errorf("%w: first line is %q", ErrEntryFormat, first)
			if strings.HasPrefix(first, entryMagicPrefix) {
				err = fmt.Errorf("%w: %q", ErrEntryVersion, first)
			}
			return entries, &SegmentError{
				Segment:         segment,
				Position:        position,
				Index:           position - 1,
				SegmentPosition: position,
				Path:            path,
				Err:             err,
			}
		}
		block := strings.Join(blockLines, "\n") + "\n"
		entry, err := ParseEntry([]byte(block))
		if err != nil {
			return entries, &SegmentError{
				Segment:         segment,
				Position:        position,
				Index:           position - 1,
				SegmentPosition: position,
				Path:            path,
				Err:             err,
			}
		}
		if len(entries) == MaxSegmentEntries {
			return entries, &SegmentError{
				Segment:         segment,
				Position:        MaxSegmentEntries + 1,
				Index:           MaxSegmentEntries,
				SegmentPosition: MaxSegmentEntries + 1,
				Path:            path,
				Err:             ErrTooManySegmentEntries,
			}
		}
		entries = append(entries, entry)
		start = end
	}
	return entries, nil
}

func isSegmentEntryStart(line string) bool {
	return strings.HasPrefix(line, "trumpet-")
}

func isPartialSegmentEntryStart(partial string) bool {
	if partial == "" {
		return false
	}
	return strings.HasPrefix(entryMagic, partial) || strings.HasPrefix(partial, "trumpet-")
}

// LoadSegment is an alias for ReadSegment.
func LoadSegment(path string, number ...int) ([]Entry, error) {
	return ReadSegment(path, number...)
}

// SegmentEntries is an alias for ReadSegment.
func SegmentEntries(path string, number ...int) ([]Entry, error) {
	return ReadSegment(path, number...)
}

// SaveSegment is an alias for WriteSegment.
func SaveSegment(destination string, args ...any) error {
	return WriteSegment(destination, args...)
}

// MarshalSegment is an alias for EncodeSegment.
func MarshalSegment(entries []Entry) ([]byte, error) {
	return EncodeSegment(entries)
}

// As lets a caller inspect a segment failure as the chain position it
// interrupted. The chain may be the more useful view when a missing or
// reordered segment is detected by its file name.
func (e *SegmentError) As(target any) bool {
	switch wanted := target.(type) {
	case **ChainError:
		*wanted = &ChainError{
			Position:        e.Position,
			Index:           e.Index,
			Err:             e.Err,
			Segment:         e.Segment,
			SegmentPosition: e.SegmentPosition,
		}
		return true
	default:
		return false
	}
}

// ReadSegmentInfo reads a segment and returns it with its number and path.
func ReadSegmentInfo(path string, number ...int) (LogSegment, error) {
	entries, err := ReadSegment(path, number...)
	segmentNumber := 0
	actualPath := path
	if len(number) == 1 {
		segmentNumber = number[0]
		actualPath = resolveSegmentReadPath(path, SegmentFileName(number[0]))
	} else {
		segmentNumber = segmentNumberFromFilePath(path)
	}
	segment := LogSegment{
		Number:        segmentNumber,
		Path:          actualPath,
		FirstPosition: 1,
		Entries:       entries,
	}
	return segment, err
}

// ReadSegmentDetails is an alias for ReadSegmentInfo.
func ReadSegmentDetails(path string, number ...int) (LogSegment, error) {
	return ReadSegmentInfo(path, number...)
}

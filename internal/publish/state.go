package publish

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
)

const publishStateHeader = "trumpet-publish-state 1"

type publishState struct {
	Address            string
	FeedKey            string
	IndexInfoHash      string
	NextRecordSequence int64
	// LastRecordSequence is the sequence of the DHT record most recently
	// put successfully. It is written only after a successful put, so a
	// failed put never advances it. Zero means no put has succeeded.
	LastRecordSequence int64
	// LastRecordIndex is the index info hash of that record. It is written
	// with LastRecordSequence and is empty until the first successful put.
	LastRecordIndex string
	// NextRecordIndex is the index for which NextRecordSequence is reserved
	// by the online half before a put. It is empty until that reservation.
	NextRecordIndex string
}

// publishStateParseError marks a publish-state file whose contents do not
// parse. The file is a cache, so callers may treat this as an absent cache;
// path escapes and I/O failures are not wrapped in it and remain fatal.
type publishStateParseError struct {
	err error
}

func (e *publishStateParseError) Error() string { return e.err.Error() }
func (e *publishStateParseError) Unwrap() error { return e.err }

func readPublishState(work *WorkDir) (publishState, bool, error) {
	var state publishState
	path, err := work.Resolve(PublishStateFile)
	if err != nil {
		return state, false, err
	}
	data, err := readFileIfRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, false, nil
	}
	if err != nil {
		return state, false, fmt.Errorf("publish: read %s: %w", PublishStateFile, err)
	}
	state, err = parsePublishState(data)
	if err != nil {
		return publishState{}, false, &publishStateParseError{
			err: fmt.Errorf("publish: %s: %w", PublishStateFile, err),
		}
	}
	return state, true, nil
}

// readPublishStateForRoot returns publish-state only when its address belongs
// to rootHash. A state copied from another feed is a lost cache for this feed:
// its sequence and index identity must not influence this one.
func readPublishStateForRoot(work *WorkDir, rootHash [keys.RootHashSize]byte) (publishState, bool, error) {
	state, ok, err := readPublishState(work)
	if err != nil || !ok {
		return state, ok, err
	}
	address, err := keys.ParseFeedAddress(state.Address)
	if err != nil {
		return publishState{}, false, &publishStateParseError{
			err: fmt.Errorf("publish: %s: invalid feed address: %w", PublishStateFile, err),
		}
	}
	if address.RootHash != rootHash {
		return publishState{}, false, nil
	}
	return state, true, nil
}

func parsePublishState(data []byte) (publishState, error) {
	var state publishState
	lines := strings.Split(string(data), "\n")
	if len(lines) < 2 || lines[0] != publishStateHeader {
		return state, errors.New("unsupported publish state format")
	}
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return publishState{}, fmt.Errorf("malformed line %q", line)
		}
		switch name {
		case "address":
			state.Address = value
		case "feed-key":
			state.FeedKey = value
		case "index":
			state.IndexInfoHash = value
		case "next-record-sequence":
			sequence, err := strconv.ParseInt(value, 10, 64)
			if err != nil || sequence < 1 {
				return publishState{}, fmt.Errorf("invalid next record sequence %q", value)
			}
			state.NextRecordSequence = sequence
		case "last-record-sequence":
			sequence, err := strconv.ParseInt(value, 10, 64)
			if err != nil || sequence < 0 {
				return publishState{}, fmt.Errorf("invalid last record sequence %q", value)
			}
			state.LastRecordSequence = sequence
		case "last-record-index":
			if value != "" && (len(value) != 40 || strings.ToLower(value) != value) {
				return publishState{}, fmt.Errorf("invalid last record index %q", value)
			}
			if value != "" {
				if _, err := hexDecode(value); err != nil {
					return publishState{}, fmt.Errorf("invalid last record index: %w", err)
				}
			}
			state.LastRecordIndex = value
		case "next-record-index":
			if value != "" && (len(value) != 40 || strings.ToLower(value) != value) {
				return publishState{}, fmt.Errorf("invalid next record index %q", value)
			}
			if value != "" {
				if _, err := hexDecode(value); err != nil {
					return publishState{}, fmt.Errorf("invalid next record index: %w", err)
				}
			}
			state.NextRecordIndex = value
		default:
			// Version 1 readers ignore fields they do not know.
		}
	}
	if state.Address == "" {
		return publishState{}, errors.New("no feed address")
	}
	if _, err := keys.ParseFeedAddress(state.Address); err != nil {
		return publishState{}, fmt.Errorf("invalid feed address: %w", err)
	}
	if state.FeedKey == "" {
		return publishState{}, errors.New("no feed key")
	}
	if _, err := keys.ParsePublicKey(state.FeedKey); err != nil {
		return publishState{}, fmt.Errorf("invalid feed key: %w", err)
	}
	if state.IndexInfoHash != "" {
		if len(state.IndexInfoHash) != 40 || strings.ToLower(state.IndexInfoHash) != state.IndexInfoHash {
			return publishState{}, fmt.Errorf("invalid index info hash %q", state.IndexInfoHash)
		}
		if _, err := hexDecode(state.IndexInfoHash); err != nil {
			return publishState{}, fmt.Errorf("invalid index info hash: %w", err)
		}
	}
	if state.NextRecordSequence < 1 {
		return publishState{}, errors.New("no next record sequence")
	}
	if state.LastRecordSequence > state.NextRecordSequence {
		return publishState{}, errors.New("last record sequence is above the next record sequence")
	}
	if state.LastRecordSequence == 0 && state.LastRecordIndex != "" {
		return publishState{}, errors.New("last record index is present without a last record sequence")
	}
	if state.NextRecordIndex != "" && state.NextRecordSequence < 1 {
		return publishState{}, errors.New("next record index is present without a next record sequence")
	}
	return state, nil
}

func hexDecode(text string) ([]byte, error) {
	out := make([]byte, len(text)/2)
	for i := 0; i < len(out); i++ {
		hi, ok := hexNibble(text[i*2])
		if !ok {
			return nil, fmt.Errorf("invalid hex")
		}
		lo, ok := hexNibble(text[i*2+1])
		if !ok {
			return nil, fmt.Errorf("invalid hex")
		}
		out[i] = hi<<4 | lo
	}
	return out, nil
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

func (s publishState) encode() []byte {
	var buffer bytes.Buffer
	buffer.WriteString(publishStateHeader)
	buffer.WriteByte('\n')
	buffer.WriteString("address=")
	buffer.WriteString(s.Address)
	buffer.WriteByte('\n')
	buffer.WriteString("feed-key=")
	buffer.WriteString(s.FeedKey)
	buffer.WriteByte('\n')
	buffer.WriteString("index=")
	buffer.WriteString(s.IndexInfoHash)
	buffer.WriteByte('\n')
	buffer.WriteString("next-record-sequence=")
	buffer.WriteString(strconv.FormatInt(s.NextRecordSequence, 10))
	buffer.WriteByte('\n')
	buffer.WriteString("last-record-sequence=")
	buffer.WriteString(strconv.FormatInt(s.LastRecordSequence, 10))
	buffer.WriteByte('\n')
	buffer.WriteString("last-record-index=")
	buffer.WriteString(s.LastRecordIndex)
	buffer.WriteByte('\n')
	buffer.WriteString("next-record-index=")
	buffer.WriteString(s.NextRecordIndex)
	buffer.WriteByte('\n')
	return buffer.Bytes()
}

func writePublishState(work *WorkDir, state publishState) error {
	if state.NextRecordSequence < 1 {
		state.NextRecordSequence = 1
	}
	return atomicWriteFile(work, PublishStateFile, state.encode(), 0o644)
}

// atomicWriteFile writes inside the work directory with replace-and-rename.
func atomicWriteFile(work *WorkDir, name string, data []byte, mode os.FileMode) error {
	target, err := work.Resolve(name)
	if err != nil {
		return err
	}
	managed, err := work.ManagedTempDir()
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(managed, ".publish-*")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = os.Remove(temporaryName)
		}
	}()
	if err := temporary.Chmod(mode); err != nil {
		return err
	}
	if err := writeAll(temporary, data); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryName, target); err != nil {
		return err
	}
	committed = true
	return syncDirectory(filepath.Dir(target))
}

// errDirectorySync marks a directory flush that failed after a file was
// already renamed into place. Callers must not roll back the renamed file:
// the write is complete for this process, only its durability is uncertain.
var errDirectorySync = errors.New("publish: directory sync after rename")

// syncDirectory is a test seam for a post-rename directory flush failure.
var syncDirectory = syncPublishDirectory

// syncPublishDirectory flushes the directory entry created by a rename.
// Windows does not support flushing a directory handle; the file itself
// was flushed before the rename and the rename is still atomic.
func syncPublishDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: open directory: %v", errDirectorySync, err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		if runtime.GOOS == "windows" {
			return nil
		}
		return fmt.Errorf("%w: %v", errDirectorySync, err)
	}
	return nil
}

// committedWriteError turns a post-rename directory-sync failure into a
// warning. The caller's file is already in place; returning an error would
// make an index rollback leave publish-state pointing at the new index.
func committedWriteError(stderr io.Writer, err error) error {
	if err == nil || !errors.Is(err, errDirectorySync) {
		return err
	}
	if stderr != nil {
		fmt.Fprintf(stderr, "trumpet publish: warning: %v; the write is in place but its directory entry may not be durable\n", err)
	}
	return nil
}

// saveWorkItem writes a complete signed item atomically inside the work
// directory. The rename replaces a symbolic link rather than following it,
// and leaves either the old complete file or the new one after a crash.
func saveWorkItem(work *WorkDir, name string, item feed.Item, stderr ...io.Writer) error {
	data, err := feed.MarshalItem(item)
	if err != nil {
		return err
	}
	var log io.Writer
	if len(stderr) > 0 {
		log = stderr[0]
	}
	if err := atomicWriteFile(work, name, data, 0o600); err != nil {
		if warn := committedWriteError(log, err); warn != nil {
			return warn
		}
	}
	// The long-lived online path writes items concurrently with dataset
	// metadata. Leave the managed temp directory in place; the offline
	// callers remove it after their run, and startup recovery removes a
	// leftover one. Removing it here would race another writer between
	// ManagedTempDir and CreateTemp.
	return nil
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func readFileIfRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.ReadFile(path)
}

func samePath(a, b string) bool {
	absoluteA, errA := filepath.Abs(a)
	absoluteB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	return filepath.Clean(absoluteA) == filepath.Clean(absoluteB)
}

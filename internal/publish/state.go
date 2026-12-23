package publish

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/keys"
)

const publishStateHeader = "trumpet-publish-state 1"

type publishState struct {
	Address            string
	FeedKey            string
	IndexInfoHash      string
	NextRecordSequence int64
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

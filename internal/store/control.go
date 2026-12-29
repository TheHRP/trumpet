package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A short-lived command hands a local drop to the client that holds the lock
// through two files in control/. Both are a header line, then name=value lines
// in which the value runs to the end of the line. Readers ignore names they do
// not know.
const (
	controlRequestHeader = "trumpet-control-request 1"
	controlAckHeader     = "trumpet-control-ack 1"
	staleControlAge      = time.Hour
)

// DropRequest is one waiting command's drop. It is never an instruction by
// itself: the client erases only what the drop list names.
type DropRequest struct {
	Token     string
	DatasetID string
	// Offset is the size of the drop list just after the drop was in it.
	Offset int64
}

// DropAnswer is what the running client did with a drop.
type DropAnswer struct {
	// Found reports whether any file of the dataset was on disk.
	Found bool
	// Freed is the logical bytes that were erased.
	Freed int64
	// Problem says why the erase failed. Empty means nothing is left on disk.
	Problem string
}

// DropHandoff is a drop that waits for the client running on the same data
// directory. It is used without the lock, so it does only what a short-lived
// command may do then: append to the drop list and use its own files in
// control/.
type DropHandoff struct {
	store *Store
	token string
}

// RequestDrop records a drop in a data directory another process has locked,
// then asks that process to apply it. The drop is durable before the request
// is written. Close must be called.
func RequestDrop(path, datasetID string) (*DropHandoff, error) {
	if !ValidDatasetID(datasetID) {
		return nil, invalidDatasetIDError(datasetID)
	}
	s, err := open(path, false, false)
	if err != nil {
		return nil, err
	}
	h := &DropHandoff{store: s}
	if err := h.request(datasetID); err != nil {
		h.Close()
		return nil, err
	}
	return h, nil
}

func (h *DropHandoff) request(datasetID string) error {
	s := h.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if err := s.refuseIndexLocked(datasetID); err != nil {
		return err
	}
	dropped, valid, _, err := s.readDropsLocked()
	if err != nil {
		return err
	}
	if !valid {
		// Only the lock holder may replace a lost list.
		return errors.New("the local drop list is missing or damaged; stop the running client and drop the dataset again")
	}
	if _, exists := dropped[datasetID]; !exists {
		if err := s.appendLineLocked("drops", "dataset="+datasetID); err != nil {
			return err
		}
	}
	if err := h.askLocked(datasetID); err != nil {
		return fmt.Errorf("the drop is recorded, but the running client could not be asked to erase the dataset now: %w", err)
	}
	return nil
}

func (h *DropHandoff) askLocked(datasetID string) error {
	s := h.store
	offset, err := s.dropsSizeLocked()
	if err != nil {
		return err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(random[:])
	h.token = token
	return s.writeControlLocked(token+".request", fmt.Sprintf("%s\ndataset=%s\noffset=%d\n", controlRequestHeader, datasetID, offset))
}

// Answer returns the running client's answer. ok is false until there is one.
func (h *DropHandoff) Answer() (answer DropAnswer, ok bool, err error) {
	fields, err := h.store.readControl(h.token+".ack", controlAckHeader)
	if errors.Is(err, fs.ErrNotExist) {
		return DropAnswer{}, false, nil
	}
	if err != nil {
		return DropAnswer{}, false, err
	}
	answer = DropAnswer{Found: fields["found"] == "yes", Problem: fields["problem"]}
	if answer.Freed, err = parseDecimal(fields["freed"]); err != nil {
		return DropAnswer{}, false, fmt.Errorf("the running client's answer is damaged: %w", err)
	}
	return answer, true, nil
}

// Close removes the handoff's own files in control/. The drop stays recorded.
func (h *DropHandoff) Close() error {
	var err error
	if h.token != "" {
		err = errors.Join(h.store.removeControl(h.token+".request"), h.store.removeControl(h.token+".ack"))
	}
	return errors.Join(err, h.store.Close())
}

// DropRequests lists the drops that commands are waiting for. It skips a file
// it cannot read as a request, and one naming more of the drop list than is
// there.
func (s *Store) DropRequests() ([]DropRequest, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	dir, err := s.confinedDirectory("control", true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var requests []DropRequest
	for _, entry := range entries {
		token, ok := strings.CutSuffix(entry.Name(), ".request")
		if !ok || !validPathComponent(token) {
			continue
		}
		fields, err := s.readControlLocked(entry.Name(), controlRequestHeader)
		if err != nil || !ValidDatasetID(fields["dataset"]) {
			continue
		}
		offset, err := parseDecimal(fields["offset"])
		if err != nil {
			continue
		}
		if size, err := s.dropsSizeLocked(); err != nil || size < offset {
			continue
		}
		requests = append(requests, DropRequest{Token: token, DatasetID: fields["dataset"], Offset: offset})
	}
	return requests, nil
}

// AnswerDrop answers a request and removes it.
func (s *Store) AnswerDrop(request DropRequest, answer DropAnswer) error {
	if !validPathComponent(request.Token) {
		return fmt.Errorf("%w: invalid control token", ErrInvalidPath)
	}
	found := "no"
	if answer.Found {
		found = "yes"
	}
	text := fmt.Sprintf("%s\noffset=%d\nfound=%s\nfreed=%d\n", controlAckHeader, request.Offset, found, answer.Freed)
	if answer.Problem != "" {
		text += "problem=" + strings.Join(strings.Fields(answer.Problem), " ") + "\n"
	}
	s.mu.Lock()
	err := s.checkOpenLocked()
	if err == nil {
		err = s.writeControlLocked(request.Token+".ack", text)
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.removeControl(request.Token + ".request")
}

func (s *Store) dropsSizeLocked() (int64, error) {
	path, err := s.confinedFile("drops", true)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// writeControlLocked writes a whole file or none, so the other process never
// reads half of one.
func (s *Store) writeControlLocked(name, text string) error {
	relative := filepath.Join("control", name)
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	return s.replaceFileLocked(relative, relative+".tmp", []byte(text))
}

func (s *Store) readControl(name, header string) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	return s.readControlLocked(name, header)
}

func (s *Store) readControlLocked(name, header string) (map[string]string, error) {
	path, err := s.confinedFile(filepath.Join("control", name), true)
	if err != nil {
		return nil, err
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	first, rest, _ := strings.Cut(string(contents), "\n")
	if first != header {
		return nil, errors.New("unknown control file header " + strconv.Quote(first))
	}
	fields := make(map[string]string)
	for line := range strings.Lines(rest) {
		name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		fields[name] = value
	}
	return fields, nil
}

// removeStaleControl removes what commands that crashed left in control/. The
// lock holder calls it when it starts. A command waits far less than
// staleControlAge, and its drop is in the drop list, so nothing is lost. What
// cannot be removed is only a small file, and is left for the next start.
func (s *Store) removeStaleControl() {
	dir, err := s.confinedDirectory("control", true)
	if err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || time.Since(info.ModTime()) < staleControlAge {
			continue
		}
		switch filepath.Ext(entry.Name()) {
		case ".request", ".ack", ".tmp":
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// removeControl removes one file in control/. One that is not there is fine.
func (s *Store) removeControl(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	path, err := s.confinedFile(filepath.Join("control", name), true)
	if err == nil {
		err = os.Remove(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DropStatus reports whether the local drop list is usable. Blocked means
// downloads of not-yet-held datasets must stop; the volunteer clears the
// durable latch only after checking what was restored.
type DropStatus struct {
	Valid   bool
	Lost    bool
	Latch   bool
	Blocked bool
}

// LoadDrops reads the durable local drop list and applies the fail-closed
// loss rule. now is the injected clock reading used if a latch is created.
func (s *Store) LoadDrops(now time.Time) (map[string]struct{}, DropStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, DropStatus{}, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, DropStatus{}, err
	}
	return s.loadDropsLocked(now)
}

func (s *Store) loadDropsLocked(now time.Time) (map[string]struct{}, DropStatus, error) {
	dropped, valid, exists, err := s.readDropsLocked()
	latch := s.dropsLatchExistsLocked()
	if err != nil {
		status := DropStatus{Lost: true, Latch: latch, Blocked: true}
		if !latch {
			if latchErr := s.writeDropsLatchLocked(now); latchErr != nil {
				return map[string]struct{}{}, status, errors.Join(err, latchErr)
			}
			status.Latch = true
		}
		return map[string]struct{}{}, status, nil
	}
	if valid {
		return dropped, DropStatus{Valid: true, Latch: latch, Blocked: latch}, nil
	}

	status := DropStatus{Lost: true, Latch: latch, Blocked: true}
	if !exists {
		// A new data directory is initialised with a valid empty list. A
		// missing list after that is a loss, not a fresh start.
		status.Lost = true
	}
	if !latch {
		if err := s.writeDropsLatchLocked(now); err != nil {
			return map[string]struct{}{}, status, err
		}
		status.Latch = true
	}
	return map[string]struct{}{}, status, nil
}

func (s *Store) readDropsLocked() (map[string]struct{}, bool, bool, error) {
	dropped := make(map[string]struct{})
	path, err := resolvePath(s.root, "drops")
	if err != nil {
		return dropped, false, false, err
	}
	contents, err := os.ReadFile(path)
	// A second process may be appending a drop right now, and a read can catch
	// half of its line. Only a line that stays torn is a loss.
	for try := 0; try < 5 && err == nil && !strings.HasSuffix(string(contents), "\n"); try++ {
		time.Sleep(10 * time.Millisecond)
		contents, err = os.ReadFile(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return dropped, false, false, nil
	}
	if err != nil {
		return dropped, false, true, err
	}
	if !strings.HasSuffix(string(contents), "\n") {
		// Unlike first-seen, a torn drop line is a loss: ignoring it could
		// fetch a dataset the volunteer told the client to drop.
		return dropped, false, true, nil
	}
	lines := strings.Split(string(contents), "\n")
	if len(lines) < 2 || lines[0] != dropsHeader {
		return dropped, false, true, nil
	}
	for _, line := range lines[1 : len(lines)-1] {
		if line == "" {
			return map[string]struct{}{}, false, true, nil
		}
		fields, err := parseFields(line)
		if err != nil {
			return map[string]struct{}{}, false, true, nil
		}
		id, ok := fieldValue(fields, "dataset")
		if !ok || !ValidDatasetID(id) {
			return map[string]struct{}{}, false, true, nil
		}
		dropped[id] = struct{}{}
	}
	return dropped, true, true, nil
}

func (s *Store) dropsLatchExistsLocked() bool {
	path, err := resolvePath(s.root, "drops.blocked")
	if err != nil {
		return false
	}
	_, err = os.Lstat(path)
	return err == nil
}

func (s *Store) writeDropsLatchLocked(now time.Time) error {
	contents := []byte(dropsBlockHeader + "\ncreated=" + fmt.Sprintf("%d", now.Unix()) + "\nreason=drops-missing\n")
	return s.writeFileDirectLocked("drops.blocked", contents, true)
}

// RecordDrop appends a local drop to the durable list. The list is
// append-only; the injected clock is only needed if a loss latch must be
// created. If the list itself was lost, the latch stays in place even though
// the new instruction is recorded.
func (s *Store) RecordDrop(datasetID string, now ...time.Time) error {
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	clock := time.Unix(0, 0)
	if len(now) != 0 {
		clock = now[0]
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if err := s.refuseIndexLocked(datasetID); err != nil {
		return err
	}
	if _, err := s.ensureDurableLocked(clock); err != nil {
		return err
	}
	dropped, status, err := s.loadDropsLocked(clock)
	if err != nil {
		return err
	}
	if status.Valid {
		if _, exists := dropped[datasetID]; exists {
			return nil
		}
		return s.appendLineLocked("drops", "dataset="+datasetID)
	}

	// The old list cannot be used. Preserve the fail-closed latch, then
	// record this explicit volunteer instruction in a fresh list.
	if !status.Latch {
		if err := s.writeDropsLatchLocked(clock); err != nil {
			return err
		}
	}
	contents := dropsHeader + "\ndataset=" + datasetID + "\n"
	return s.writeFileDirectLocked("drops", []byte(contents), false)
}

// AddDrop is an alias for RecordDrop.
func (s *Store) AddDrop(datasetID string, now ...time.Time) error {
	return s.RecordDrop(datasetID, now...)
}

// Dropped reports whether id is in the durable local drop list. It returns
// false when the list is lost; callers must check DropsBlocked before any
// download.
func (s *Store) Dropped(datasetID string, now ...time.Time) (bool, error) {
	if !ValidDatasetID(datasetID) {
		return false, invalidDatasetIDError(datasetID)
	}
	clock := time.Unix(0, 0)
	if len(now) != 0 {
		clock = now[0]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return false, err
	}
	if _, err := s.ensureDurableLocked(clock); err != nil {
		return false, err
	}
	dropped, _, err := s.loadDropsLocked(clock)
	if err != nil {
		return false, err
	}
	_, ok := dropped[datasetID]
	return ok, nil
}

// IsDropped is an alias for Dropped.
func (s *Store) IsDropped(datasetID string, now ...time.Time) (bool, error) {
	return s.Dropped(datasetID, now...)
}

// Drops returns the IDs in the local drop list and its status.
func (s *Store) Drops(now ...time.Time) (map[string]struct{}, DropStatus, error) {
	clock := time.Unix(0, 0)
	if len(now) != 0 {
		clock = now[0]
	}
	return s.LoadDrops(clock)
}

// DropsBlocked reports whether new downloads must stop because the local
// drop list is lost or a volunteer latch is present.
func (s *Store) DropsBlocked(now time.Time) (bool, error) {
	_, status, err := s.LoadDrops(now)
	return status.Blocked, err
}

// RecordLocalDrop is an alias for RecordDrop.
func (s *Store) RecordLocalDrop(datasetID string, now ...time.Time) error {
	return s.RecordDrop(datasetID, now...)
}

// ErrIndexDrop means the ID given to a local drop names a followed feed's
// index, which every follower always holds.
var ErrIndexDrop = errors.New("this is a feed's index, not a dataset; the index cannot be dropped")

func (s *Store) refuseIndexLocked(id string) error {
	feeds, err := os.ReadDir(filepath.Join(s.root, "feeds"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, feed := range feeds {
		if _, err := os.Lstat(filepath.Join(s.root, indexVersionRelative(feed.Name(), id))); err == nil {
			return fmt.Errorf("%s: %w", id, ErrIndexDrop)
		}
	}
	return nil
}

// DroppedOnDisk returns the datasets in drops that still have files here, in
// order: the erase after their drop has not happened yet, or failed. A dataset
// that cannot be looked for counts as here, so that its erase reports why.
func (s *Store) DroppedOnDisk(drops map[string]struct{}) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	var ids []string
	for id := range drops {
		if slices.ContainsFunc(datasetCopies(id), func(folder string) bool {
			_, err := os.Lstat(filepath.Join(s.root, folder))
			return !errors.Is(err, fs.ErrNotExist)
		}) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

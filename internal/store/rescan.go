package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Rescan rebuilds the root state cache from the data directory. It never
// reads every piece: a dataset can stay Complete only when the previous
// state vouched for it and the cached torrent's names and sizes still match.
// With the state missing or damaged, every dataset is present but
// unverified, which is the approved slow, safe rescan behaviour.
func (s *Store) Rescan(now time.Time) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return nil, err
	}
	if _, err := s.ensureDurableLocked(now); err != nil {
		return nil, err
	}
	state, err := s.loadStateFileLocked("state")
	if err != nil {
		return nil, err
	}
	before, err := marshalState(state)
	if err != nil {
		return nil, err
	}

	switch state.Report.Status {
	case StateCorrupt, StateUnreadable:
		state.Report.Rebuilt = true
		detail := "state cache is corrupt"
		if state.Report.Status == StateUnreadable {
			detail = "state cache is unreadable"
		}
		if state.Report.Err != nil {
			detail += ": " + state.Report.Err.Error()
		}
		state.Report.Warnings = append(state.Report.Warnings, detail+"; rebuilding it from the folder")
	case StateMissing:
		state.Report.Rebuilt = true
	}

	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for _, entry := range entries {
		id := entry.Name()
		if !ValidDatasetID(id) {
			continue
		}
		if !entry.IsDir() {
			if entry.Type()&os.ModeSymlink != 0 {
				state.Report.Warnings = append(state.Report.Warnings, "dataset "+id+" is a symbolic link; it is not present for seeding")
			}
			continue
		}
		datasetDir, err := resolvePath(s.root, id)
		if err != nil {
			state.Report.Warnings = append(state.Report.Warnings, "dataset "+id+" is not safely confined; it is not present for seeding")
			continue
		}
		info, err := os.Lstat(filepath.Join(s.root, id))
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			state.Report.Warnings = append(state.Report.Warnings, "dataset "+id+" is not a real folder; it is not present for seeding")
			continue
		}
		seen[id] = true

		existing, hadRecord := state.Dataset(id)
		datasetState := DatasetState{ID: id, Complete: false, LastCheck: existing.LastCheck}
		if hadRecord {
			datasetState.LastCheck = existing.LastCheck
		}

		bytes, bytesErr := treeBytes(datasetDir)
		if bytesErr != nil {
			state.Report.Warnings = append(state.Report.Warnings, fmt.Sprintf("dataset %s cannot be measured: %v", id, bytesErr))
			bytes = 0
		}
		datasetState.Bytes = bytes

		if hadRecord && existing.Complete {
			metadata, present, metadataErr := s.readTorrentMetadataLocked(id)
			switch {
			case metadataErr != nil:
				state.Report.Warnings = append(state.Report.Warnings, fmt.Sprintf("dataset %s torrent metadata is unusable: %v", id, metadataErr))
				datasetState.LastCheck = time.Time{}
			case !present:
				state.Report.Warnings = append(state.Report.Warnings, "dataset "+id+" has no cached torrent metadata; a full piece check is required")
				datasetState.LastCheck = time.Time{}
			case !verifyDatasetFiles(datasetDir, metadata):
				state.Report.Warnings = append(state.Report.Warnings, "dataset "+id+" files or sizes do not match its torrent; a full piece check is required")
				datasetState.LastCheck = time.Time{}
			default:
				datasetState.Complete = true
			}
		}
		if err := state.SetDataset(datasetState); err != nil {
			return nil, err
		}
	}
	for _, id := range state.datasetIDs() {
		if !seen[id] {
			state.RemoveRecord("dataset", id)
		}
	}
	state.removeAuditsExcept(seen)

	after, err := marshalState(state)
	if err != nil {
		return nil, err
	}
	state.Report.Changed = !bytes.Equal(before, after)
	if err := s.saveStateLocked("state", "state.tmp", state); err != nil {
		return state, err
	}
	return state, nil
}

// RebuildState is an alias for Rescan.
func (s *Store) RebuildState(now time.Time) (*State, error) { return s.Rescan(now) }

// Rebuild is an alias for Rescan.
func (s *Store) Rebuild(now time.Time) (*State, error) { return s.Rescan(now) }

func (s *Store) readTorrentMetadataLocked(datasetID string) (torrentMetadata, bool, error) {
	relative := "torrents/" + datasetID + ".torrent"
	path, err := resolvePath(s.root, relative)
	if err != nil {
		return torrentMetadata{}, false, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return torrentMetadata{}, false, nil
	}
	if err != nil {
		return torrentMetadata{}, true, err
	}
	metadata, err := parseTorrentMetadata(contents)
	if err != nil {
		return torrentMetadata{}, true, err
	}
	if metadata.InfoHash != datasetID {
		return torrentMetadata{}, true, fmt.Errorf("info hash is %s, not %s", metadata.InfoHash, datasetID)
	}
	return metadata, true, nil
}

func verifyDatasetFiles(root string, metadata torrentMetadata) bool {
	expected := make(map[string]int64, len(metadata.Files))
	for path, size := range metadata.Files {
		expected[path] = size
	}
	seen := make(map[string]bool, len(expected))
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular dataset file %s", relative)
		}
		size, ok := expected[relative]
		if !ok {
			return fmt.Errorf("unexpected dataset file %s", relative)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() != size {
			return fmt.Errorf("dataset file %s has size %d, want %d", relative, info.Size(), size)
		}
		seen[relative] = true
		return nil
	})
	if err != nil {
		return false
	}
	return len(seen) == len(expected)
}

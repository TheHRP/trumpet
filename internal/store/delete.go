package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// DeleteDataset removes exactly one active dataset folder.
//
// The ID is validated before a path is built. A dataset path that is itself a
// symbolic link is refused, and RemoveAll never follows links inside the
// folder. An eviction uses it.
func (s *Store) DeleteDataset(datasetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	_, _, err := s.deleteFolderLocked(datasetID)
	return err
}

// DiscardPartial removes a dataset's partial download. A partial download is not
// a copy, so this needs no eviction.
func (s *Store) DiscardPartial(datasetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	_, _, err := s.deleteFolderLocked(filepath.Join("partial", datasetID))
	return err
}

// EraseDataset removes every copy of a dataset for a local drop: the active
// dataset, a quarantined copy and a partial download. found reports whether
// there was any, and freed is the logical size of what was removed, also when
// part of it could not be.
func (s *Store) EraseDataset(datasetID string) (freed int64, found bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return 0, false, err
	}
	if !ValidDatasetID(datasetID) {
		return 0, false, invalidDatasetIDError(datasetID)
	}
	for _, folder := range datasetCopies(datasetID) {
		bytes, exists, folderErr := s.deleteFolderLocked(folder)
		freed += bytes
		found = found || exists
		err = errors.Join(err, folderErr)
	}
	return freed, found, err
}

// datasetCopies lists the folders that can hold a dataset's files.
func datasetCopies(datasetID string) []string {
	return []string{datasetID, filepath.Join("quarantine", datasetID), filepath.Join("partial", datasetID)}
}

// deleteFolderLocked is the client's single delete function for dataset files. It
// succeeds only when the folder is gone also after a power loss, because an eviction
// is then recorded as complete.
// relative comes from a validated dataset ID, never from a caller's path.
func (s *Store) deleteFolderLocked(relative string) (freed int64, found bool, err error) {
	lexical := filepath.Join(s.root, relative)
	info, err := os.Lstat(lexical)
	if errors.Is(err, fs.ErrNotExist) {
		// An earlier try may have removed it and then failed to flush.
		if err := syncDirectory(filepath.Dir(lexical)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, false, err
		}
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, true, fmt.Errorf("refusing to delete %s: it is a symbolic link", relative)
	}
	if !info.IsDir() {
		return 0, true, fmt.Errorf("refusing to delete %s: it is not a folder", relative)
	}
	resolved, err := resolvePath(s.root, relative)
	if err != nil {
		return 0, true, err
	}
	// resolvePath followed any symlink. The lexical path is a real directory,
	// so a different resolved path means something unexpected; fail closed.
	if filepath.Clean(resolved) != filepath.Clean(lexical) {
		return 0, true, fmt.Errorf("refusing to delete %s: it resolves elsewhere", relative)
	}
	// The sizes are only for the report, so a folder that cannot be measured
	// is still deleted.
	before, _ := treeBytes(resolved)
	if err := os.RemoveAll(resolved); err != nil {
		left, _ := treeBytes(resolved)
		return max(before-left, 0), true, err
	}
	return before, true, syncDirectory(filepath.Dir(resolved))
}

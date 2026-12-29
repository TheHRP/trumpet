package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// DeleteDataset removes everything the client stores of one dataset: its active
// folder, its quarantine copy and its partial download.
//
// The ID is validated before a path is built. A dataset path that is itself a
// symbolic link is refused, and RemoveAll never follows links inside the
// folder. This is the client's single delete function; quarantine, and later
// local-drop, eviction and emergency-erase work, call the store rather than
// removing files themselves. It does not ask why: the caller has checked that
// the dataset may be erased.
func (s *Store) DeleteDataset(datasetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	var failed error
	for _, parent := range []string{"", "quarantine", "partial"} {
		if err := s.deleteFolderLocked(filepath.Join(parent, datasetID)); err != nil {
			failed = errors.Join(failed, fmt.Errorf("store: delete dataset %s: %w", datasetID, err))
		}
	}
	return failed
}

// deleteFolderLocked removes one dataset folder. A missing one is not an error;
// one that is a link, is not a folder or resolves elsewhere is refused.
func (s *Store) deleteFolderLocked(relative string) error {
	dir, err := s.confinedDirectory(relative, true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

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
// folder. This is the client's single delete function; later quarantine,
// local-drop, eviction and emergency-erase work calls the store rather than
// removing files itself.
func (s *Store) DeleteDataset(datasetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}

	lexical := filepath.Join(s.root, datasetID)
	resolved, err := resolvePath(s.root, datasetID)
	if err != nil {
		return err
	}
	info, err := os.Lstat(lexical)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to delete dataset %s: its folder is a symbolic link", datasetID)
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to delete dataset %s: its path is not a folder", datasetID)
	}
	// resolvePath followed any symlink. The lexical path is a real directory,
	// so a different resolved path means something unexpected; fail closed.
	if filepath.Clean(resolved) != filepath.Clean(lexical) {
		return fmt.Errorf("refusing to delete dataset %s: its folder resolves elsewhere", datasetID)
	}
	return os.RemoveAll(resolved)
}

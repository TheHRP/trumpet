package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// QuarantineDataset moves an active dataset folder to quarantine/<dataset ID>/
// in one rename, so its files stay exactly as they are. The caller has closed
// the torrent. It never replaces an existing quarantine copy. A dataset with no
// active folder is not an error.
func (s *Store) QuarantineDataset(datasetID string) error {
	err := s.moveDataset(datasetID, datasetID, filepath.Join("quarantine", datasetID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// RestoreDataset moves a quarantined dataset back to its active folder. The
// caller must check every piece before seeding it. It never replaces an active
// folder.
func (s *Store) RestoreDataset(datasetID string) error {
	return s.moveDataset(datasetID, filepath.Join("quarantine", datasetID), datasetID)
}

func (s *Store) moveDataset(datasetID, from, to string) error {
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	source, err := s.confinedDirectory(from, true)
	if err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(to); err != nil {
		return err
	}
	// Confinement is checked after the parent exists, so quarantine/ itself
	// cannot be a link.
	target, err := s.confinedDirectory(to, false)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(fmt.Errorf("store: %s already exists", filepath.ToSlash(to)), err)
	}
	if err := os.Rename(source, target); err != nil {
		return err
	}
	// If a crash undoes the rename, the next hold step moves it again.
	_ = syncDirectory(filepath.Dir(target))
	_ = syncDirectory(filepath.Dir(source))
	return nil
}

// ActiveDatasets lists the datasets with an active folder, from the folders
// themselves: the state cache can miss one.
func (s *Store) ActiveDatasets() ([]string, error) { return s.datasetFolders(".") }

// QuarantinedDatasets lists the datasets in quarantine/.
func (s *Store) QuarantinedDatasets() ([]string, error) { return s.datasetFolders("quarantine") }

// PartialDatasets lists the datasets with an in-progress download folder.
func (s *Store) PartialDatasets() ([]string, error) { return s.datasetFolders("partial") }

// datasetFolders also names an entry that is a link or a file. Every use of it is
// refused later, with an error, where leaving it out would hide it.
func (s *Store) datasetFolders(parent string) ([]string, error) {
	dir, err := s.checkedDirectory(parent, true)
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
	var ids []string
	for _, entry := range entries {
		if ValidDatasetID(entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}
	return ids, nil
}

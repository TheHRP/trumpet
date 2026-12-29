package store

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
)

// CheckDatasetTorrent accepts metadata only when its info hash is datasetID and
// its file paths are unique and safe to write. It returns the total size of the
// torrent's files. It does not look at the piece hashes.
func CheckDatasetTorrent(datasetID string, metadata []byte) (int64, error) {
	if !ValidDatasetID(datasetID) {
		return 0, invalidDatasetIDError(datasetID)
	}
	parsed, err := parseTorrentMetadata(metadata)
	if err != nil {
		return 0, err
	}
	if parsed.InfoHash != datasetID {
		return 0, fmt.Errorf("info hash is %s, not %s", parsed.InfoHash, datasetID)
	}
	var total int64
	for _, size := range parsed.Files {
		if total > math.MaxInt64-size {
			return 0, errors.New("torrent size overflows int64")
		}
		total += size
	}
	return total, nil
}

// SaveDatasetTorrent caches a dataset's public torrent metadata. It refuses
// metadata that CheckDatasetTorrent does not accept.
func (s *Store) SaveDatasetTorrent(datasetID string, metadata []byte) error {
	if _, err := CheckDatasetTorrent(datasetID, metadata); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	relative := filepath.Join("torrents", datasetID+".torrent")
	if _, err := s.confinedFile(relative, false); err != nil {
		return err
	}
	if err := s.ensureParentDirLocked(relative); err != nil {
		return err
	}
	return s.replaceFileLocked(relative, relative+".tmp", metadata)
}

// LoadDatasetTorrent reads a dataset's cached torrent metadata. The error is
// fs.ErrNotExist when there is none. Like every rebuildable file, it is not
// trusted until CheckDatasetTorrent accepts it.
func (s *Store) LoadDatasetTorrent(datasetID string) ([]byte, error) {
	if !ValidDatasetID(datasetID) {
		return nil, invalidDatasetIDError(datasetID)
	}
	path, err := s.checkedFile(filepath.Join("torrents", datasetID+".torrent"), true)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// PreparePartial creates partial/<dataset ID>/ if it is missing and returns its
// path. Before a download writes there, it refuses a link anywhere in the
// folder, which would send the writes somewhere else.
func (s *Store) PreparePartial(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return "", err
	}
	dir, err := s.confinedDirectory(filepath.Join("partial", datasetID), false)
	if err != nil {
		return "", err
	}
	if err := s.makeDirLocked(dir); err != nil {
		return "", err
	}
	return dir, checkPlainTree(dir)
}

// PlainDatasetDir returns the path of a dataset folder that may be seeded. It
// refuses a folder that is a link or holds one, because seeding would serve
// what the link points at.
func (s *Store) PlainDatasetDir(datasetID string) (string, error) {
	if !ValidDatasetID(datasetID) {
		return "", invalidDatasetIDError(datasetID)
	}
	dir, err := s.confinedDirectory(datasetID, true)
	if err != nil {
		return "", err
	}
	return dir, checkPlainTree(dir)
}

// checkPlainTree returns ErrOutside unless root holds only folders and regular
// files.
func checkPlainTree(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !entry.Type().IsRegular() {
			err = fmt.Errorf("%w: %s is a link or a special file", ErrOutside, path)
		}
		return err
	})
}

// ActivatePartial moves a finished download from partial/<dataset ID>/ to
// <dataset ID>/ in one rename. The caller has verified every piece and closed
// the torrent. The files are flushed first, because state will vouch for them
// by name and size alone. It never replaces an existing dataset folder.
func (s *Store) ActivatePartial(datasetID string) error {
	if !ValidDatasetID(datasetID) {
		return invalidDatasetIDError(datasetID)
	}
	// A dataset can hold thousands of files, so this does not hold the lock.
	partial, err := s.PartialDir(datasetID)
	if err != nil {
		return err
	}
	if err := syncTree(partial); err != nil {
		return fmt.Errorf("store: flush dataset %s: %w", datasetID, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	from, err := s.confinedDirectory(filepath.Join("partial", datasetID), true)
	if err != nil {
		return err
	}
	to := filepath.Join(s.root, datasetID)
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(fmt.Errorf("store: dataset folder %s already exists", datasetID), err)
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	// The dataset is in place now, so a failed flush is not a failed move. If a
	// crash undoes the rename, the finished files are in partial/ again and the
	// rescan forgets the missing dataset folder.
	_ = syncDirectory(s.root)
	_ = syncDirectory(filepath.Dir(from))
	return nil
}

// syncTree flushes every folder and regular file below root. Windows flushes a
// file only through a handle that can write, which a finished, read-only file
// does not give; there the swarm client's own flush has to do.
func syncTree(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Type().IsRegular() && runtime.GOOS != "windows" {
			return syncDirectory(path) // it opens and flushes a file just as well
		}
		return nil
	})
}

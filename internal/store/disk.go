package store

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// DiskUsage is logical disk use in bytes. Total covers every file in the data
// directory, including metadata, state and unknown files. Datasets has one
// entry per active, validly named dataset folder, and Partials one per
// in-progress download folder. Symbolic links are never followed; a link
// contributes only its own logical size.
type DiskUsage struct {
	Total    int64
	Datasets map[string]int64
	Partials map[string]int64
}

// DiskUsage measures logical file sizes, matching the budget accounting rule.
// It does not count directory entries or follow a symbolic link out of the
// data directory.
func (s *Store) DiskUsage() (DiskUsage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return DiskUsage{}, err
	}
	usage := DiskUsage{Datasets: make(map[string]int64), Partials: make(map[string]int64)}
	total, err := walkBytes(s.root, func(relative string, isDir bool, size int64) {
		folder, rest, below := strings.Cut(filepath.ToSlash(relative), "/")
		folders := usage.Datasets
		if folder == "partial" && below {
			folders = usage.Partials
			folder, _, below = strings.Cut(rest, "/")
		}
		if (isDir || below) && ValidDatasetID(folder) {
			folders[folder] += size
		}
	})
	if err != nil {
		return DiskUsage{}, err
	}
	usage.Total = total
	return usage, nil
}

// DatasetDiskUse returns the logical bytes in one active dataset folder.
func (s *Store) DatasetDiskUse(datasetID string) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.checkOpenLocked(); err != nil {
		return 0, err
	}
	if !ValidDatasetID(datasetID) {
		return 0, invalidDatasetIDError(datasetID)
	}
	lexical := filepath.Join(s.root, datasetID)
	resolved, err := resolvePath(s.root, datasetID)
	if err != nil {
		return 0, err
	}
	info, err := os.Lstat(lexical)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("dataset %s path is not a real folder", datasetID)
	}
	if filepath.Clean(resolved) != filepath.Clean(lexical) {
		return 0, fmt.Errorf("dataset %s folder resolves elsewhere", datasetID)
	}
	return treeBytes(resolved)
}

func treeBytes(root string) (int64, error) {
	return walkBytes(root, func(string, bool, int64) {})
}

// walkBytes sums the logical file sizes below root and shows visit every
// folder, with size 0, and every counted file. A file that disappears during
// the walk is not counted: a running download renames its files as they finish.
func walkBytes(root string, visit func(relative string, isDir bool, size int64)) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path != root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			visit(relative, true, 0)
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		size := info.Size()
		if size < 0 || total > math.MaxInt64-size {
			return fmt.Errorf("disk use overflows int64 at %s", entry.Name())
		}
		total += size
		visit(relative, false, size)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

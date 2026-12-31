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
// entry per active, validly named dataset folder, Partials one per in-progress
// download folder, Quarantined one per folder in quarantine/, Metadata one per
// cached dataset torrent, and Feeds one per folder in feeds/. Symbolic links are never followed; a link
// contributes only its own logical size.
type DiskUsage struct {
	Total       int64
	Datasets    map[string]int64
	Partials    map[string]int64
	Quarantined map[string]int64
	Metadata    map[string]int64
	Feeds       map[string]int64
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
	// A file renamed during the walk can be missed under both names, which
	// would make the total too small. Outside partial/ that is rare, so the
	// walk starts again.
	usage, err := s.walkUsage()
	for try := 1; try < 5 && errors.Is(err, fs.ErrNotExist); try++ {
		usage, err = s.walkUsage()
	}
	return usage, err
}

func (s *Store) walkUsage() (DiskUsage, error) {
	usage := DiskUsage{
		Datasets: make(map[string]int64), Partials: make(map[string]int64), Quarantined: make(map[string]int64),
		Metadata: make(map[string]int64), Feeds: make(map[string]int64),
	}
	total, err := walkBytes(s.root, func(relative string, isDir bool, size int64) {
		folder, rest, below := strings.Cut(filepath.ToSlash(relative), "/")
		folders := usage.Datasets
		if below {
			switch folder {
			case "partial":
				folders = usage.Partials
				folder, _, below = strings.Cut(rest, "/")
			case "quarantine":
				folders = usage.Quarantined
				folder, _, below = strings.Cut(rest, "/")
			case "torrents":
				folders = usage.Metadata
				folder, below = strings.CutSuffix(rest, ".torrent")
			case "feeds":
				feed, _, _ := strings.Cut(rest, "/")
				usage.Feeds[feed] += size
				return
			}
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

// inPartial reports whether path, relative to the data directory, is inside
// partial/.
func inPartial(relative string) bool {
	return strings.HasPrefix(filepath.ToSlash(relative), "partial/")
}

// walkBytes sums the logical file sizes below root and shows visit every
// folder, with size 0, and every counted file. A file that disappears during
// the walk is an error, except inside partial/ below root: a running download
// renames its files all the time, and its caller charges it at its full size.
func walkBytes(root string, visit func(relative string, isDir bool, size int64)) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if err != nil {
			if inPartial(relative) && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if entry.IsDir() {
			visit(relative, true, 0)
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			if inPartial(relative) && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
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

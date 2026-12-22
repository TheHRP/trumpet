// Package publish implements the archive side of `trumpet publish`.
//
// It reads a collection root and the archive's working directory, packs new
// files into immutable datasets, appends signed add entries to the index and
// writes the next index version. It opens no network connection: the online
// half (seeding and the DHT record) is a separate command path.
package publish

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	archivefs "github.com/TheHRP/trumpet/internal/archive/fs"
)

const (
	// WorkMarker is the marker file at the root of an archive work
	// directory. A non-empty directory without it is not Trumpet's.
	WorkMarker = "TRUMPET-WORK"
	// IndexDirectory is the index torrent's payload directory.
	IndexDirectory = "index"
	// IndexTorrentFile is the current index torrent's metainfo, beside the
	// payload directory.
	IndexTorrentFile = "index.torrent"
	// PublishStateFile records the index info hash and the next DHT record
	// sequence number for the online half.
	PublishStateFile = "publish-state"

	workMarkerContents = "trumpet archive work directory\nformat 1\n"
)

var (
	// ErrForeignWorkDir means a non-empty work directory has no valid
	// TRUMPET-WORK marker. Publish must not write into it.
	ErrForeignWorkDir = errors.New("publish: directory was not created by trumpet publish")
	// ErrWorkDirMarker means the marker exists but is not the exact format
	// this version writes.
	ErrWorkDirMarker = errors.New("publish: unsupported archive work directory marker")
)

// WorkDir is the archive's working directory. Every path it hands out is
// confined to Root.
type WorkDir struct {
	Root string
	dir  *archivefs.Dir
}

// OpenWorkDir opens path, creating it and its marker when create is true.
// A non-empty directory without the exact marker is refused and left
// untouched.
func OpenWorkDir(path string, create bool) (*WorkDir, error) {
	if path == "" {
		return nil, errors.New("publish: work directory is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("publish: resolve work directory: %w", err)
	}

	info, err := os.Lstat(absolute)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !create {
			return nil, err
		}
		if err := os.MkdirAll(absolute, 0o755); err != nil {
			return nil, fmt.Errorf("publish: create work directory: %w", err)
		}
		if err := writeNewFile(filepath.Join(absolute, WorkMarker), []byte(workMarkerContents), 0o644); err != nil {
			return nil, fmt.Errorf("publish: create work directory marker: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("publish: inspect work directory: %w", err)
	case !info.IsDir():
		return nil, fmt.Errorf("publish: %s is not a directory", path)
	default:
		entries, err := os.ReadDir(absolute)
		if err != nil {
			return nil, fmt.Errorf("publish: read work directory: %w", err)
		}
		if len(entries) == 0 {
			if !create {
				return nil, fmt.Errorf("publish: work directory %s is empty", path)
			}
			if err := writeNewFile(filepath.Join(absolute, WorkMarker), []byte(workMarkerContents), 0o644); err != nil {
				return nil, fmt.Errorf("publish: create work directory marker: %w", err)
			}
		} else if err := checkMarker(absolute); err != nil {
			return nil, err
		}
	}

	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("publish: resolve work directory: %w", err)
	}
	dir, err := archivefs.Open(resolved)
	if err != nil {
		return nil, fmt.Errorf("publish: open work directory: %w", err)
	}
	return &WorkDir{Root: resolved, dir: dir}, nil
}

func checkMarker(root string) error {
	path := filepath.Join(root, WorkMarker)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s has no %s", ErrForeignWorkDir, root, WorkMarker)
	}
	if err != nil {
		return fmt.Errorf("publish: inspect work directory marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrWorkDirMarker, path)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("publish: read work directory marker: %w", err)
	}
	if string(contents) != workMarkerContents {
		return fmt.Errorf("%w: %s", ErrWorkDirMarker, path)
	}
	return nil
}

// Path returns the absolute path of a layout name inside the work
// directory. Callers must still avoid following symbolic links.
func (w *WorkDir) Path(name string) string {
	return filepath.Join(w.Root, filepath.FromSlash(name))
}

// Resolve returns a confined absolute path for a relative name.
func (w *WorkDir) Resolve(name string) (string, error) {
	return w.dir.Resolve(name)
}

// IndexDir returns the index payload directory.
func (w *WorkDir) IndexDir() string { return w.Path(IndexDirectory) }

// DatasetsDir returns the directory holding dataset directories by ID.
func (w *WorkDir) DatasetsDir() string { return w.Path("datasets") }

// TorrentsDir returns the directory holding dataset .torrent files.
func (w *WorkDir) TorrentsDir() string { return w.Path("torrents") }

// IndexTorrentPath returns the current index torrent's metainfo path.
func (w *WorkDir) IndexTorrentPath() string { return w.Path(IndexTorrentFile) }

// PublishStatePath returns the online-half handoff state path.
func (w *WorkDir) PublishStatePath() string { return w.Path(PublishStateFile) }

func writeNewFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = file.Close()
		if !ok {
			_ = os.Remove(path)
		}
	}()
	if err := writeAll(file, data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func pathInside(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

const (
	indexBackupPrefix        = ".index-old-"
	indexStagingPrefix       = ".index-tmp-"
	indexTorrentBackupPrefix = ".index-torrent-old-"
	datasetStagingPrefix     = ".publish-datasets-"

	// managedTempDirName holds every temporary entry that recovery may
	// remove. The marker makes the directory itself prove ownership: a
	// lookalike without the exact marker is unknown data and is left alone.
	managedTempDirName       = ".publish-tmp"
	managedTempMarkerName    = "TRUMPET-TMP"
	managedTempMarkerContent = "trumpet publish temporary directory\nformat 1\n"
)

func managedTempPath(root string) string {
	return filepath.Join(root, managedTempDirName)
}

// validManagedTempDir reports whether path is a real directory carrying
// the exact ownership marker. Symbolic links and lookalikes are not ours.
func validManagedTempDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	contents, err := readFileIfRegular(filepath.Join(path, managedTempMarkerName))
	return err == nil && string(contents) == managedTempMarkerContent
}

// ensureManagedTempDir returns the work directory's managed temporary
// directory, creating it with its ownership marker when it is missing. An
// existing path that does not carry the marker is unknown data: it is
// refused, never reused or removed.
func ensureManagedTempDir(root string) (string, error) {
	path := managedTempPath(root)
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !validManagedTempDir(path) {
			return "", fmt.Errorf("publish: %s is not a trumpet temporary directory", path)
		}
		return path, nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", err
	}
	if err := writeNewFile(filepath.Join(path, managedTempMarkerName), []byte(managedTempMarkerContent), 0o600); err != nil {
		_ = os.RemoveAll(path)
		return "", err
	}
	return path, nil
}

// ManagedTempDir returns the work directory's managed temporary
// directory, creating it with its ownership marker when needed.
func (w *WorkDir) ManagedTempDir() (string, error) {
	return ensureManagedTempDir(w.Root)
}

// removeManagedTempDirIfEmpty removes the managed temporary directory when
// it holds nothing but its marker. It runs after the staging directories
// have been removed, so a successful run leaves no temporary directory.
func removeManagedTempDirIfEmpty(root string) {
	path := managedTempPath(root)
	if !validManagedTempDir(path) {
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != 1 || entries[0].Name() != managedTempMarkerName {
		return
	}
	if err := os.Remove(filepath.Join(path, managedTempMarkerName)); err != nil {
		return
	}
	_ = os.Remove(path)
}

// recoverInterruptedCommit finishes the part of an index replacement that
// is safe to finish automatically. The index directory is swapped with two
// renames; a crash between them leaves the previous index in a backup
// inside the managed temporary directory, and a crash later leaves that
// backup behind. Recovery restores the backup when the index is missing,
// then removes the whole managed temporary directory. Entries outside it
// are unknown files and are never touched, even when their names look like
// temporary names.
func recoverInterruptedCommit(root string) error {
	managed := managedTempPath(root)
	managedInfo, err := os.Lstat(managed)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !managedInfo.IsDir() || managedInfo.Mode()&os.ModeSymlink != 0 || !validManagedTempDir(managed) {
		// An unknown file or lookalike directory with the managed name.
		return nil
	}

	entries, err := os.ReadDir(managed)
	if err != nil {
		return err
	}
	var backups []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), indexBackupPrefix) {
			backups = append(backups, filepath.Join(managed, entry.Name()))
		}
	}

	indexPath := filepath.Join(root, IndexDirectory)
	indexInfo, err := os.Lstat(indexPath)
	indexExists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if indexExists && (!indexInfo.IsDir() || indexInfo.Mode()&os.ModeSymlink != 0) {
		// The normal open path reports this with a clearer error.
		return nil
	}

	if !indexExists && len(backups) > 0 {
		newest := 0
		var newestTime int64
		for i, backup := range backups {
			info, err := os.Stat(backup)
			if err != nil {
				return err
			}
			if i == 0 || info.ModTime().UnixNano() > newestTime {
				newest = i
				newestTime = info.ModTime().UnixNano()
			}
		}
		if err := os.Rename(backups[newest], indexPath); err != nil {
			return fmt.Errorf("publish: restore interrupted index: %w", err)
		}
	}
	return os.RemoveAll(managed)
}

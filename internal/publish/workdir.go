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
	"github.com/TheHRP/trumpet/internal/index"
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
	// FeedAddressFile is the durable second copy of the feed address. It
	// preserves the feed key hint when publish-state is lost or damaged.
	FeedAddressFile = "feed-address"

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
	lock *archivefs.Lock
}

// OpenWorkDir opens path, creating it and its marker when create is true.
// A non-empty directory without the exact marker is refused and left
// untouched, except for a marker write that a crash interrupted: when the
// directory holds only a TRUMPET-WORK prefix of the current marker, the
// marker is completed.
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
		if err := createWorkMarker(absolute); err != nil {
			return nil, err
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
		switch {
		case len(entries) == 0:
			if !create {
				return nil, fmt.Errorf("publish: work directory %s is empty", path)
			}
			if err := createWorkMarker(absolute); err != nil {
				return nil, err
			}
		case create:
			recovered, err := recoverTruncatedWorkMarker(absolute, entries)
			if err != nil {
				return nil, err
			}
			if !recovered {
				if err := checkMarker(absolute); err != nil {
					return nil, err
				}
			}
		default:
			if err := checkMarker(absolute); err != nil {
				return nil, err
			}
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

func createWorkMarker(root string) error {
	if err := writeNewFile(filepath.Join(root, WorkMarker), []byte(workMarkerContents), 0o644); err != nil {
		return fmt.Errorf("publish: create work directory marker: %w", err)
	}
	return nil
}

// truncatedWorkMarker reports whether root holds nothing but a regular
// TRUMPET-WORK whose contents are a strict prefix of the marker. An empty
// file counts: a crash can happen after the file is created and before any
// byte reaches it. Anything else, including a truncated marker next to an
// unknown file, is not ours to complete.
func truncatedWorkMarker(root string, entries []os.DirEntry) (bool, error) {
	if len(entries) != 1 || entries[0].Name() != WorkMarker {
		return false, nil
	}
	path := filepath.Join(root, WorkMarker)
	info, err := os.Lstat(path)
	if err != nil {
		return false, fmt.Errorf("publish: inspect work directory marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("publish: read work directory marker: %w", err)
	}
	return len(contents) < len(workMarkerContents) && string(contents) == workMarkerContents[:len(contents)], nil
}

// recoverTruncatedWorkMarker completes the interrupted first marker write
// described by truncatedWorkMarker. Removing the prefix first keeps every
// later crash recoverable: the directory is then empty, or holds a new
// prefix, and both are recognized on the next run.
func recoverTruncatedWorkMarker(root string, entries []os.DirEntry) (bool, error) {
	truncated, err := truncatedWorkMarker(root, entries)
	if err != nil || !truncated {
		return false, err
	}
	if err := os.Remove(filepath.Join(root, WorkMarker)); err != nil {
		return false, fmt.Errorf("publish: remove interrupted work directory marker: %w", err)
	}
	if err := createWorkMarker(root); err != nil {
		return false, err
	}
	return true, nil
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

// Lock takes the archive work directory's writer lock. It is held for the
// whole publish, append or export run, so a head check and the index
// replacement cannot interleave with another writer.
func (w *WorkDir) Lock() error {
	if w == nil || w.dir == nil {
		return errors.New("publish: work directory is not open")
	}
	if w.lock != nil {
		return nil
	}
	lock, err := w.dir.Lock()
	if err != nil {
		return fmt.Errorf("publish: lock work directory (another publish, append, export or online seeding is running): %w", err)
	}
	w.lock = lock
	return nil
}

// Unlock releases the work directory's writer lock. It is safe to call more
// than once.
func (w *WorkDir) Unlock() error {
	if w == nil || w.lock == nil {
		return nil
	}
	err := w.lock.Release()
	w.lock = nil
	return err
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

// FeedAddressPath is the durable feed-address copy beside publish-state.
func (w *WorkDir) FeedAddressPath() string { return w.Path(FeedAddressFile) }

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
	managedTempInitPrefix    = ".publish-tmp-init-"
	managedTempRetiredPrefix = ".publish-tmp-old-"

	// stagedFeedAddressName is the first-publish address copy waiting in
	// the managed temporary directory. Recovery installs it only when the
	// index it belongs to is present.
	stagedFeedAddressName = ".feed-address-next"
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
// directory, creating it with its ownership marker when it is missing. The
// marked directory is built under a unique temporary name and renamed into
// place, so a crash can never leave a markerless .publish-tmp behind. An
// existing path that does not carry the marker is unknown data: it is
// refused, never reused or removed.
func ensureManagedTempDir(root string) (string, error) {
	path := managedTempPath(root)
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if err := validateManagedTempDir(path, info); err != nil {
			return "", err
		}
		return path, nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}

	staging, err := os.MkdirTemp(root, managedTempInitPrefix)
	if err != nil {
		return "", err
	}
	if err := writeNewFile(filepath.Join(staging, managedTempMarkerName), []byte(managedTempMarkerContent), 0o600); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	// Flush the marker's directory entry before the rename. Without it a
	// power loss can keep the renamed directory and lose its marker. %v
	// drops errDirectorySync: here a failed flush means nothing was written.
	if err := syncDirectory(staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("publish: flush %s: %v", staging, err)
	}
	if err := validateManagedTempDir(path, nil); err == nil {
		// Another online writer created the shared directory while
		// this one was staging its own. Use it.
		_ = os.RemoveAll(staging)
		return path, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := os.Rename(staging, path); err != nil {
		// On some systems rename over an existing directory fails
		// instead of replacing it. Re-check before reporting a race.
		if validateManagedTempDir(path, nil) == nil {
			_ = os.RemoveAll(staging)
			return path, nil
		}
		_ = os.RemoveAll(staging)
		return "", err
	}
	// The marked directory is in place and the next call reuses it, but the
	// caller's own file is not written yet, so %v here too.
	if err := syncDirectory(root); err != nil {
		return "", fmt.Errorf("publish: flush %s: %v", root, err)
	}
	return path, nil
}

func validateManagedTempDir(path string, info os.FileInfo) error {
	if info == nil {
		var err error
		info, err = os.Lstat(path)
		if err != nil {
			return err
		}
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !validManagedTempDir(path) {
		return fmt.Errorf("publish: %s is not a trumpet temporary directory", path)
	}
	return nil
}

// ManagedTempDir returns the work directory's managed temporary
// directory, creating it with its ownership marker when needed.
func (w *WorkDir) ManagedTempDir() (string, error) {
	return ensureManagedTempDir(w.Root)
}

// reserveManagedTempName returns an unused sibling name with prefix. The
// caller renames the managed directory to it before removing anything.
func reserveManagedTempName(root, prefix string) (string, error) {
	path, err := os.MkdirTemp(root, prefix)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	return path, nil
}

// retireManagedTempDir moves the managed directory aside under a unique
// name and then removes it. The rename is atomic, so a crash leaves either
// the marked .publish-tmp or a marked .publish-tmp-old-* directory, never a
// markerless .publish-tmp that would block the next run.
func retireManagedTempDir(root string) error {
	path := managedTempPath(root)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !validManagedTempDir(path) {
		return nil
	}
	retired, err := reserveManagedTempName(root, managedTempRetiredPrefix)
	if err != nil {
		return err
	}
	if err := os.Rename(path, retired); err != nil {
		return err
	}
	return os.RemoveAll(retired)
}

// removeManagedTempDirIfEmpty retires the managed temporary directory when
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
	_ = retireManagedTempDir(root)
}

// recoverInterruptedCommit finishes the part of an index replacement that
// is safe to finish automatically. The index directory is swapped with two
// renames; a crash between them leaves the previous index in a backup
// inside the managed temporary directory, and a crash later leaves that
// backup behind. Recovery restores the backup when the index is missing,
// then removes the managed temporary directory and any retired or
// never-installed siblings that carry the same ownership marker. Entries
// outside the marked directories are unknown files and are never touched,
// even when their names look like temporary names.
// hasManagedTempDirs reports whether root holds any directory that
// recovery owns: the fixed .publish-tmp or an init/old sibling with the same
// marker. It is read-only, for the pre-lock first-run check.
func hasManagedTempDirs(root string) bool {
	if validManagedTempDir(managedTempPath(root)) {
		return true
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, managedTempInitPrefix) && !strings.HasPrefix(name, managedTempRetiredPrefix) {
			continue
		}
		if validManagedTempDir(filepath.Join(root, name)) {
			return true
		}
	}
	return false
}

func recoverInterruptedCommit(root string) error {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	fixed := managedTempPath(root)
	var tempDirs []string
	if validManagedTempDir(fixed) {
		tempDirs = append(tempDirs, fixed)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, managedTempInitPrefix) && !strings.HasPrefix(name, managedTempRetiredPrefix) {
			continue
		}
		path := filepath.Join(root, name)
		if validManagedTempDir(path) {
			tempDirs = append(tempDirs, path)
		}
	}
	if len(tempDirs) == 0 {
		return nil
	}

	var backups []string
	for _, dir := range tempDirs {
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range dirEntries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), indexBackupPrefix) {
				backups = append(backups, filepath.Join(dir, entry.Name()))
			}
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
		indexExists = true
	}
	if indexExists {
		rootInfo, err := os.Lstat(filepath.Join(indexPath, index.IndexRootFile))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		indexReady := err == nil && rootInfo.Mode().IsRegular()
		if indexReady {
			if err := recoverStagedFeedAddress(root, tempDirs); err != nil {
				return err
			}
		}
	}
	for _, dir := range tempDirs {
		if dir == fixed {
			if err := retireManagedTempDir(root); err != nil {
				return err
			}
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

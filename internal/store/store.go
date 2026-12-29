package store

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// MarkerName is the file that identifies a Trumpet data directory.
	MarkerName = "trumpet-data-dir"
	// MarkerContents is the exact format-1 marker, including its final newline.
	MarkerContents = "trumpet data directory\nformat 1\n"
	// LockName is the file whose kernel lock keeps one client in a data directory.
	LockName = "lock"
)

var (
	// ErrForeignDirectory means a non-empty folder has no valid marker.
	ErrForeignDirectory = errors.New("not a Trumpet data directory")
	// ErrAlreadyInUse means another process holds the data-directory lock.
	ErrAlreadyInUse = errors.New("data directory already in use")
	// ErrUnsafeLocation means the path is root, home or the current directory.
	ErrUnsafeLocation = errors.New("unsafe data directory location")
	// ErrOutside means a relative path would escape the data directory.
	ErrOutside = errors.New("path escapes the data directory")
	// ErrInvalidDatasetID means an ID is not 40 lower-case hex characters.
	ErrInvalidDatasetID = errors.New("invalid dataset ID")
	// ErrInvalidPath means a path component is not safe for the layout.
	ErrInvalidPath = errors.New("invalid data-directory path")
	// ErrClosed means an operation was attempted after Close.
	ErrClosed = errors.New("data directory is closed")
	// ErrDirectoryGone means the folder or its marker is no longer there: it
	// was deleted, moved or replaced, or its disk was unplugged. It is final;
	// the client stops rather than writing a replacement.
	ErrDirectoryGone = errors.New("data directory has disappeared")
)

// Store is an open, locked data directory.
type Store struct {
	root string
	// dir and dirInfo are the folder that was opened, whatever is at root now.
	dir     *os.Root
	dirInfo os.FileInfo
	gone    atomic.Bool

	mu             sync.RWMutex
	lock           *fileLock
	closed         bool
	durableReady   bool
	firstSeenCache firstSeenCacheEntry
}

type fileLock struct {
	file *os.File
}

// Open creates or opens the data directory at path and takes its lock.
//
// A missing or empty folder is initialised with a format-1 marker. An existing
// marked folder is opened without rewriting the marker. A non-empty folder
// without a valid marker is refused before anything is written.
func Open(path string) (*Store, error) {
	return open(path, true, true)
}

// OpenExisting is Open for a command that must not start a new data directory:
// it refuses a folder that is missing or empty.
func OpenExisting(path string) (*Store, error) {
	return open(path, false, true)
}

func open(path string, create, lock bool) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: the path is empty", ErrUnsafeLocation)
	}
	root, err := canonicalLocation(path)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	if err := checkSafeLocation(root); err != nil {
		return nil, err
	}

	s := &Store{root: root}
	if create {
		err = s.ensureDirectory()
	} else if !s.hasValidMarker() {
		err = fmt.Errorf("%w: %s has no valid %s marker", ErrForeignDirectory, root, MarkerName)
	}
	if err != nil {
		return nil, err
	}
	if s.dir, err = os.OpenRoot(root); err != nil {
		return nil, fmt.Errorf("open data directory: %w", err)
	}
	if s.dirInfo, err = s.dir.Stat("."); err != nil {
		s.dir.Close()
		return nil, fmt.Errorf("inspect data directory: %w", err)
	}
	if !lock {
		return s, nil
	}
	if err := s.takeLock(); err != nil {
		s.dir.Close()
		return nil, err
	}
	s.removeStaleControl()
	return s, nil
}

// Root returns the canonical path of the data directory.
func (s *Store) Root() string {
	return s.root
}

// Close releases the lock. It is safe to call Close more than once.
// The kernel also releases the lock if the process exits or dies.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil
	}
	s.closed = true
	s.dir.Close()
	if s.lock == nil {
		return nil
	}
	err := s.lock.release()
	s.lock = nil
	return err
}

func (s *Store) ensureDirectory() error {
	info, err := os.Stat(s.root)
	switch {
	case err == nil:
		if !info.IsDir() {
			return fmt.Errorf("%w: %s is not a directory", ErrForeignDirectory, s.root)
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(s.root, 0o700); err != nil {
			return fmt.Errorf("create data directory: %w", err)
		}
	default:
		return fmt.Errorf("inspect data directory: %w", err)
	}

	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("read data directory: %w", err)
	}
	if len(entries) == 0 {
		return s.claimEmptyDirectory()
	}
	if !s.hasValidMarker() {
		return s.foreignDirectoryError()
	}
	return nil
}

// claimEmptyDirectory creates the marker without ever replacing an existing
// file. If another opener won the race, its complete marker is accepted.
func (s *Store) claimEmptyDirectory() error {
	err := s.writeMarker()
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create data-directory marker: %w", err)
	}
	if s.hasValidMarker() {
		return nil
	}
	return s.foreignDirectoryError()
}

func (s *Store) writeMarker() error {
	path, err := resolvePath(s.root, MarkerName)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, writeErr := io.WriteString(f, MarkerContents)
	if writeErr == nil && n != len(MarkerContents) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// hasValidMarker treats every unreadable, non-regular or unknown-version
// marker as foreign. It never rewrites the marker.
func (s *Store) hasValidMarker() bool {
	lexical := filepath.Join(s.root, MarkerName)
	info, err := os.Lstat(lexical)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	path, err := resolvePath(s.root, MarkerName)
	if err != nil {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	contents, err := io.ReadAll(io.LimitReader(f, int64(len(MarkerContents))+1))
	if err != nil {
		return false
	}
	return string(contents) == MarkerContents
}

func (s *Store) foreignDirectoryError() error {
	return fmt.Errorf("%w: %s is not empty and has no valid %s marker (missing, damaged, or written by a newer Trumpet); choose an empty folder or restore the marker.", ErrForeignDirectory, s.root, MarkerName)
}

func (s *Store) takeLock() error {
	// Lstat first so a lock path that is itself a symbolic link is refused,
	// even when its target happens to be inside the data directory.
	lexical := filepath.Join(s.root, LockName)
	info, err := os.Lstat(lexical)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return fmt.Errorf("open data-directory lock: %s is not a regular file", lexical)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("inspect data-directory lock: %w", err)
	}

	path, err := resolvePath(s.root, LockName)
	if err != nil {
		return fmt.Errorf("open data-directory lock: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open data-directory lock: %w", err)
	}
	locked, err := tryLock(f)
	if err != nil {
		f.Close()
		return fmt.Errorf("lock data directory: %w", err)
	}
	if !locked {
		f.Close()
		return fmt.Errorf("%w: %s; stop the other Trumpet process and try again", ErrAlreadyInUse, s.root)
	}
	s.lock = &fileLock{file: f}
	return nil
}

func (l *fileLock) release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := unlockFile(l.file)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil && closeErr != nil {
		return errors.Join(unlockErr, closeErr)
	}
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}

func canonicalLocation(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return resolveWithMissing(abs)
}

// resolveWithMissing resolves all existing symlinks and appends the part that
// does not exist yet. An existing dangling symlink is an error: silently
// treating it as a plain name would allow a write through it to escape.
func resolveWithMissing(path string) (string, error) {
	path = filepath.Clean(path)
	var missing []string
	current := path
	for {
		_, err := os.Lstat(current)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func checkSafeLocation(root string) error {
	if filepath.Dir(root) == root {
		return fmt.Errorf("%w: %s is a filesystem root; choose a folder inside it", ErrUnsafeLocation, root)
	}

	home := ""
	if h := homeDirectory(); h != "" {
		if resolved, err := canonicalLocation(h); err == nil {
			home = resolved
		}
	}
	cwd := ""
	if wd, err := os.Getwd(); err == nil {
		if resolved, err := canonicalLocation(wd); err == nil {
			cwd = resolved
		}
	}
	return checkLocation(root, home, cwd)
}

func checkLocation(root, home, cwd string) error {
	if home != "" && sameLocation(root, home) {
		return fmt.Errorf("%w: %s is your home folder; choose a child folder instead", ErrUnsafeLocation, root)
	}
	if cwd != "" && sameLocation(root, cwd) {
		return fmt.Errorf("%w: %s is the current folder; choose a child folder instead", ErrUnsafeLocation, root)
	}
	return nil
}

func homeDirectory() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	if current, err := user.Current(); err == nil {
		return current.HomeDir
	}
	return ""
}

func sameLocation(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	aInfo, aErr := os.Stat(a)
	bInfo, bErr := os.Stat(b)
	return aErr == nil && bErr == nil && os.SameFile(aInfo, bInfo)
}

// CheckPresent fails with ErrDirectoryGone when the data directory has
// disappeared since Open. Every Store method checks this itself.
func (s *Store) CheckPresent() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.checkOpenLocked()
}

// checkOpenLocked is the gate every operation passes. The folder at root must
// still be the one Open locked, and must still hold a marker. The marker is not
// read again, so running out of file descriptors cannot make the folder look
// gone. Once gone it stays gone, whatever appears at that path later.
func (s *Store) checkOpenLocked() error {
	if s.closed {
		return ErrClosed
	}
	if !s.gone.Load() {
		if info, err := os.Lstat(s.root); err == nil && os.SameFile(info, s.dirInfo) {
			if marker, err := s.dir.Lstat(MarkerName); err == nil && marker.Mode().IsRegular() {
				return nil
			}
		}
		s.gone.Store(true)
	}
	return fmt.Errorf("%w: %s", ErrDirectoryGone, s.root)
}

// MakeDir creates a folder, and any missing parent, at a path the store gave.
// It works from the open data directory, so it never recreates that directory.
func (s *Store) MakeDir(path string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpenLocked(); err != nil {
		return err
	}
	return s.makeDirLocked(path)
}

func (s *Store) makeDirLocked(path string) error {
	relative, err := filepath.Rel(s.root, path)
	if err != nil {
		return err
	}
	return s.dir.MkdirAll(relative, 0o700)
}

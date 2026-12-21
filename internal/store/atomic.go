package store

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// replaceFileLocked writes data to tempRelative, flushes it, renames it over
// relative, and flushes the containing directory. Both paths are resolved by
// the store's single confinement function. The temporary file must be in the
// same directory so the rename is atomic.
func (s *Store) replaceFileLocked(relative, tempRelative string, data []byte) error {
	target, err := s.safeWritePathLocked(relative)
	if err != nil {
		return err
	}
	temp, err := s.safeTempPathLocked(tempRelative)
	if err != nil {
		return err
	}
	if filepath.Dir(target) != filepath.Dir(temp) {
		return errors.New("store: atomic replacement temporary file is in another directory")
	}

	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		file.Close()
		if !ok {
			_ = os.Remove(temp)
		}
	}()

	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		return err
	}
	ok = true
	return syncDirectory(filepath.Dir(target))
}

// safeWritePathLocked resolves relative and refuses an existing final
// component that is a symbolic link. A state file is replaced, not followed.
func (s *Store) safeWritePathLocked(relative string) (string, error) {
	lexical := filepath.Join(s.root, filepath.FromSlash(relative))
	if info, err := os.Lstat(lexical); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s is a symbolic link", ErrOutside, relative)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return resolvePath(s.root, relative)
}

// safeTempPathLocked accepts an absent temporary path or a regular file.
// A symbolic link, directory or device at the temporary path is refused.
func (s *Store) safeTempPathLocked(relative string) (string, error) {
	lexical := filepath.Join(s.root, filepath.FromSlash(relative))
	if info, err := os.Lstat(lexical); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: temporary path %s is not a regular file", ErrOutside, relative)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return resolvePath(s.root, relative)
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		// Windows does not support flushing a directory handle. The file
		// itself was flushed before the rename; the kernel still guarantees
		// that the rename is atomic. Other targets must flush the directory.
		if runtime.GOOS == "windows" {
			return nil
		}
		return err
	}
	return nil
}

// appendLineLocked appends one complete line in a single flushed write. The
// caller holds s.mu and has already resolved relative through confinement.
func (s *Store) appendLineLocked(relative, line string) error {
	path, err := resolvePath(s.root, relative)
	if err != nil {
		return err
	}
	lexical := filepath.Join(s.root, filepath.FromSlash(relative))
	info, err := os.Lstat(lexical)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("store: %s is not a regular file", relative)
	}
	if filepath.Clean(path) != filepath.Clean(lexical) {
		return fmt.Errorf("%w: %s resolves elsewhere", ErrOutside, relative)
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(file, line+"\n"); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func (s *Store) writeNewFileLocked(relative string, data []byte) error {
	path, err := s.safeWritePathLocked(relative)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		file.Close()
		if !ok {
			_ = os.Remove(path)
		}
	}()
	if _, err := io.Copy(file, strings.NewReader(string(data))); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	ok = true
	return syncDirectory(filepath.Dir(path))
}

func (s *Store) truncateFileLocked(relative string, size int64) error {
	path, err := s.safeWritePathLocked(relative)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := file.Truncate(size); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

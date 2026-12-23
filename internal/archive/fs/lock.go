package archivefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

const (
	// LockName is the archive work directory's writer lock. It is a kernel
	// lock, so a crash releases it; the file may remain.
	LockName = "publish.lock"
)

var (
	// ErrLocked means another publish, append or export holds the work
	// directory's writer lock.
	ErrLocked = errors.New("archive work directory is in use by another publish")
)

// Lock is one held archive work-directory writer lock. The kernel releases it
// when the file closes or the process exits.
type Lock struct {
	file *os.File
}

// Lock takes the work directory's writer lock. The lock file is created
// inside the directory and is never a symbolic link.
func (d *Dir) Lock() (*Lock, error) {
	path, err := d.Resolve(LockName)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("archive work-directory lock %s is not a regular file", path)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	locked, err := tryLockFile(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !locked {
		_ = file.Close()
		return nil, ErrLocked
	}
	return &Lock{file: file}, nil
}

// Release drops the writer lock. It is safe to call more than once.
func (l *Lock) Release() error {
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

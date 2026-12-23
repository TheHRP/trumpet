//go:build linux || darwin || freebsd

package archivefs

import (
	"errors"
	"os"
	"syscall"
)

// tryLockFile uses flock(2), which is available without cgo on every Unix
// target. The lock belongs to the open file description, so a second open in
// this process or another fails immediately. The kernel drops it when the
// last descriptor for that open file is closed or the process dies.
func tryLockFile(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return false, err
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

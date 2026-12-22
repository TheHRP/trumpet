//go:build windows

package store

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// LockFileEx flags and errors, kept here so the Windows implementation needs
// only the standard library. The lock is a kernel byte-range lock tied to the
// file handle: another handle cannot take it, and Windows releases it when the
// handle closes or the process exits or dies. The lock file itself may remain.
const (
	lockfileExclusiveLock   = 0x00000001
	lockfileFailImmediately = 0x00000002
	errorLockViolation      = syscall.Errno(33)
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

func tryLock(f *os.File) (bool, error) {
	overlapped := new(syscall.Overlapped)
	r1, _, errno := syscall.SyscallN(
		procLockFileEx.Addr(),
		uintptr(f.Fd()),
		uintptr(lockfileExclusiveLock|lockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(overlapped)),
	)
	if r1 != 0 {
		return true, nil
	}
	if errno == errorLockViolation {
		return false, nil
	}
	if errno == 0 {
		return false, errors.New("LockFileEx failed without an error code")
	}
	return false, errno
}

func unlockFile(f *os.File) error {
	overlapped := new(syscall.Overlapped)
	r1, _, errno := syscall.SyscallN(
		procUnlockFileEx.Addr(),
		uintptr(f.Fd()),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(overlapped)),
	)
	if r1 != 0 {
		return nil
	}
	if errno == 0 {
		return errors.New("UnlockFileEx failed without an error code")
	}
	return errno
}

//go:build windows

package filelock

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// Flags from winbase.h; the stdlib syscall package does not export them.
const (
	lockfileFailImmediately = 0x00000001
	lockfileExclusiveLock   = 0x00000002
)

// errLockViolation is ERROR_LOCK_VIOLATION (33), returned by a
// non-blocking LockFileEx when another handle holds the range.
const errLockViolation syscall.Errno = 33

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32.NewProc("LockFileEx")
)

// tryLockFile takes a non-blocking exclusive LockFileEx on f. The lock
// belongs to the handle and is dropped when the handle is closed or
// the process exits.
func tryLockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockfileExclusiveLock|lockfileFailImmediately),
		0,
		0xFFFFFFFF,
		0xFFFFFFFF,
		uintptr(unsafe.Pointer(&overlapped)),
	)
	if r1 != 0 {
		return nil
	}
	if errors.Is(err, errLockViolation) {
		return errGuardBusy
	}
	return err
}

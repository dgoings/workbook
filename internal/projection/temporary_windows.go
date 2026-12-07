//go:build windows

package projection

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// errTemporaryLockLost is never returned on Windows, where creating the lock
// and taking it are one call; it exists so the shared code compiles.
var errTemporaryLockLost = errors.New("temporary cache lock removed before it was taken")

// errTemporaryLockUnsupported is never returned on Windows either.
var errTemporaryLockUnsupported = errors.New("file system does not support locking")

// Windows has no flock(2). A file opened with a share mode of zero cannot be
// opened by anyone else, and the kernel drops that claim when the handle
// closes, including when the holder crashes, so the open itself is the lock,
// as in historyvalidation's initialization lock.

func createTemporaryLock(lockPath string) (*os.File, error) {
	handle, err := openExclusive(lockPath, syscall.CREATE_NEW)
	if err != nil {
		if errors.Is(err, syscall.ERROR_FILE_EXISTS) {
			return nil, fs.ErrExist
		}
		return nil, err
	}
	return os.NewFile(uintptr(handle), lockPath), nil
}

func lockAbandonedTemporary(lockPath string) (*os.File, bool) {
	handle, err := openExclusive(lockPath, syscall.OPEN_EXISTING)
	if err != nil {
		return nil, false
	}
	return os.NewFile(uintptr(handle), lockPath), true
}

// releaseTemporaryLock closes the lock first: Windows cannot delete a file
// this process holds open without sharing.
func releaseTemporaryLock(lock *os.File, lockPath string) {
	_ = lock.Close()
	_ = os.Remove(lockPath)
}

func openExclusive(path string, disposition uint32) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(
		name,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, // no sharing: this is the lock
		nil,
		disposition,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

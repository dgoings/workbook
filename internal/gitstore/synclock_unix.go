//go:build !windows

package gitstore

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// trySyncLockFile tries once to take an exclusive flock(2) on path. It
// returns the open file when it took the lock, false when another holder has
// it, and an error when the lock cannot be taken at all, such as on a file
// system that does not support it.
func trySyncLockFile(path string) (*os.File, bool, error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		return lock, true, nil
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EINTR):
		_ = lock.Close()
		return nil, false, nil
	case errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EOPNOTSUPP), errors.Is(err, syscall.ENOLCK),
		errors.Is(err, syscall.ENOSYS):
		_ = lock.Close()
		return nil, false, fmt.Errorf("%w: %v", errSyncLockUnsupported, err)
	default:
		_ = lock.Close()
		return nil, false, err
	}
}

func unlockSyncFile(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

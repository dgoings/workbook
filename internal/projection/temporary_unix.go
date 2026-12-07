//go:build !windows

package projection

import (
	"errors"
	"os"
	"syscall"
)

// errTemporaryLockLost reports that another process removed a lock file in the
// moment between its creation and its locking, so the caller tries a new name.
var errTemporaryLockLost = errors.New("temporary cache lock removed before it was taken")

// errTemporaryLockUnsupported reports a file system that cannot lock files.
var errTemporaryLockUnsupported = errors.New("file system does not support locking")

// createTemporaryLock creates lockPath and takes flock(2) on it.
//
// flock(2) belongs to the open file and is released when the holder exits,
// including by SIGKILL. It is a separate lock from the fcntl(2) locks SQLite
// takes, and it is held on a file SQLite never opens, so closing it cannot
// drop any lock SQLite holds.
func createTemporaryLock(lockPath string) (*os.File, error) {
	lock, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = os.Remove(lockPath)
		_ = lock.Close()
		switch {
		case errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN):
			// A cleanup holds it, having found it unlocked; it is
			// about to remove it.
			return nil, errTemporaryLockLost
		case lockingUnsupported(err):
			return nil, errTemporaryLockUnsupported
		default:
			return nil, &os.PathError{Op: "flock", Path: lockPath, Err: err}
		}
	}
	if !sameOpenFile(lock, lockPath) {
		// A cleanup took and removed it before this process locked it.
		_ = lock.Close()
		return nil, errTemporaryLockLost
	}
	return lock, nil
}

// lockAbandonedTemporary takes the lock at lockPath if no running process
// holds it, which means the rebuild that created it is gone.
func lockAbandonedTemporary(lockPath string) (*os.File, bool) {
	lock, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		return nil, false
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, false
	}
	if !sameOpenFile(lock, lockPath) {
		_ = lock.Close()
		return nil, false
	}
	return lock, true
}

// releaseTemporaryLock removes the lock file while still holding it, then
// closes it.
func releaseTemporaryLock(lock *os.File, lockPath string) {
	_ = os.Remove(lockPath)
	_ = lock.Close()
}

// lockingUnsupported reports the flock(2) errors of a file system that has no
// locking, such as some network and FUSE file systems.
func lockingUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOLCK) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS)
}

func sameOpenFile(file *os.File, path string) bool {
	opened, err := file.Stat()
	if err != nil {
		return false
	}
	named, err := os.Stat(path)
	if err != nil {
		return false
	}
	return os.SameFile(opened, named)
}

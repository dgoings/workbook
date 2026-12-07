//go:build windows

package gitstore

import (
	"context"
	"os"
	"syscall"
	"time"
)

// errSharingViolation is what Windows returns when another handle holds the
// file open with no sharing: somebody else holds the lock.
const errSharingViolation syscall.Errno = 32

// lockSyncFile opens path with a share mode of zero, which no other handle can
// open until this one closes — including when its holder crashes — and polls
// a sharing violation so that a cancelled context ends the wait.
func lockSyncFile(ctx context.Context, path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	for {
		handle, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
			syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			return os.NewFile(uintptr(handle), path), nil
		}
		if err != errSharingViolation {
			return nil, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func unlockSyncFile(lock *os.File) {
	_ = lock.Close()
}

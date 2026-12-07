//go:build windows

package gitstore

import (
	"os"
	"syscall"
)

// errSharingViolation is what Windows returns when another handle holds the
// file open without sharing what this one asks for: somebody else holds the
// lock.
const errSharingViolation syscall.Errno = 32

// trySyncLockFile tries once to open path for writing while sharing only
// reading, which no other writer can do until this handle closes — including
// when its holder crashes. Sharing reading lets a waiter read the holder's
// record.
func trySyncLockFile(path string) (*os.File, bool, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		return os.NewFile(uintptr(handle), path), true, nil
	}
	if err == errSharingViolation {
		return nil, false, nil
	}
	return nil, false, err
}

func unlockSyncFile(lock *os.File) {
	_ = lock.Close()
}

//go:build windows

package testenv

import (
	"syscall"
	"time"
)

func processCPUTime() time.Duration {
	var creation, exit, kernel, user syscall.Filetime
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0
	}
	if err := syscall.GetProcessTimes(process, &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	// A Filetime counts 100-nanosecond intervals.
	ticks := func(at syscall.Filetime) int64 { return int64(at.HighDateTime)<<32 | int64(at.LowDateTime) }
	return time.Duration((ticks(kernel) + ticks(user)) * 100)
}

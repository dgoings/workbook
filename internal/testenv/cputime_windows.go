//go:build windows

package testenv

import (
	"fmt"
	"syscall"
	"time"
)

func processCPUTime() (time.Duration, error) {
	var creation, exit, kernel, user syscall.Filetime
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, fmt.Errorf("GetCurrentProcess: %w", err)
	}
	if err := syscall.GetProcessTimes(process, &creation, &exit, &kernel, &user); err != nil {
		return 0, fmt.Errorf("GetProcessTimes: %w", err)
	}
	// A Filetime counts 100-nanosecond intervals.
	ticks := func(at syscall.Filetime) int64 { return int64(at.HighDateTime)<<32 | int64(at.LowDateTime) }
	return time.Duration((ticks(kernel) + ticks(user)) * 100), nil
}

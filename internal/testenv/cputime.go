package testenv

import (
	"testing"
	"time"
)

// ProcessCPUTime is the processor time this process has used so far, user and
// system together. A test that bounds how long some work takes measures this
// rather than the wall clock: on a loaded machine the work waits for a core,
// and that wait is the machine's, not the work's. Only a test that runs alone
// in its package's process, without t.Parallel, measures its own work this
// way; a parallel test's reading includes its neighbors'.
//
// A reading that fails ends the test. It must not come back as zero: a
// measurement is the difference of two readings, so two zeros would pass any
// upper bound without having measured anything.
func ProcessCPUTime(t testing.TB) time.Duration {
	t.Helper()
	return processCPUTimeFrom(t, processCPUTime)
}

func processCPUTimeFrom(t testing.TB, read func() (time.Duration, error)) time.Duration {
	t.Helper()
	used, err := read()
	if err != nil {
		t.Fatalf("read this process's processor time: %v", err)
	}
	return used
}

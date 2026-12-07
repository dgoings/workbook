package testenv

import "time"

// ProcessCPUTime is the processor time this process has used so far, user and
// system together. A test that bounds how long some work takes measures this
// rather than the wall clock: on a loaded machine the work waits for a core,
// and that wait is the machine's, not the work's. Only a test that runs alone
// in its package's process, without t.Parallel, measures its own work this
// way; a parallel test's reading includes its neighbors'.
func ProcessCPUTime() time.Duration {
	return processCPUTime()
}

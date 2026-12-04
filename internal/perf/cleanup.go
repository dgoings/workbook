package perf

import (
	"os"
	"time"
)

// fixtureRemovalWait is how long removeFixtureTree keeps trying.
const fixtureRemovalWait = 30 * time.Second

// removeFixtureTree removes a fixture tree a measured command ran in.
//
// A synchronizing Workbook command's fetch lets Git run its automatic
// maintenance, which detaches and can still be writing in the tree's .git
// after the command has returned: Git 2.54 repacks a checkout holding 100
// loose objects or more in that process. os.RemoveAll then fails with
// "directory not empty" on a file the process wrote after the removal listed
// the folder. So the removal is tried again, for up to fixtureRemovalWait,
// until it succeeds, which also lets the process finish before the next
// sample starts.
func removeFixtureTree(path string) error {
	deadline := time.Now().Add(fixtureRemovalWait)
	for {
		err := os.RemoveAll(path)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

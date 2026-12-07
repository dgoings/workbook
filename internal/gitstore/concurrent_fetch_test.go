package gitstore

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// Two processes fetching into one repository at once — a board's watcher and
// a `workbook fetch` typed in the same folder, or two commands in one clone —
// both move the same remote-tracking refs. Git checks each ref's old value
// under its lock, so the slower fetch finds a ref the faster one already moved
// and fails with "cannot lock ref ...: is at X but expected Y", though the ref
// already holds what it was fetching. Every one of the fetches must succeed.
//
// Each round moves every task on origin, so every concurrent fetch has the
// same refs to move; several rounds make the collision near-certain without
// the fix rather than a matter of timing.
func TestConcurrentFetchesIntoOneRepositoryAllSucceed(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	const tasks, fetchers, rounds = 12, 4, 4
	ids := make([]string, 0, tasks)
	for index := 0; index < tasks; index++ {
		ids = append(ids, createSyncTask(t, first, config, fmt.Sprintf("Task %d", index)).ID)
	}

	handles := make([]*Repository, fetchers)
	for index := range handles {
		opened, err := Open(context.Background(), second.Root)
		if err != nil {
			t.Fatal(err)
		}
		handles[index] = opened
	}

	for round := 0; round < rounds; round++ {
		for _, id := range ids {
			setSyncTaskDescription(t, first, config, id, fmt.Sprintf("Round %d", round))
		}
		if _, err := first.Push(context.Background(), config); err != nil {
			t.Fatalf("round %d push: %v", round, err)
		}

		var wait sync.WaitGroup
		failures := make([]error, fetchers)
		for index, handle := range handles {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, failures[index] = handle.Fetch(context.Background(), config)
			}()
		}
		wait.Wait()
		for index, err := range failures {
			if err != nil {
				t.Fatalf("round %d fetcher %d: %v", round, index, err)
			}
		}
	}
}

package cli

import (
	"fmt"
	"sync"
	"testing"
)

// Commands that synchronize one clone at the same moment take turns rather
// than failing. A board's watcher runs its opening synchronization in the
// background, and until it lands every save on the board fetches inline in the
// same folder; a `workbook fetch` typed there, or two commands started
// together, do the same. Each round moves every task on origin, so every
// command has the same refs to move, and without the turn-taking the slower
// one failed on Git's ref lock ("cannot lock ref ...: is at X but expected
// Y") or on the canonical compare-and-swap after it.
func TestConcurrentSynchronizationsOfOneCloneAllSucceed(t *testing.T) {
	t.Parallel()
	first, second := cliSyncRepositories(t)
	ids := make([]string, 0, 10)
	for index := 0; index < cap(ids); index++ {
		ids = append(ids, cliCreateTask(t, first, fmt.Sprintf("Task %d", index)).ID)
	}

	commands := [][]string{{"fetch", "--json"}, {"sync", "--json"}, {"fetch", "--json"}, {"sync", "--json"}}
	for round := 0; round < 3; round++ {
		for _, id := range ids {
			if code, _, stderr := run(t, first, "update", id, "--description", fmt.Sprintf("Round %d", round), "--no-sync"); code != 0 {
				t.Fatalf("update %s = %d; stderr = %q", id, code, stderr)
			}
		}
		if code, _, stderr := run(t, first, "push"); code != 0 {
			t.Fatalf("round %d push = %d; stderr = %q", round, code, stderr)
		}

		type outcome struct {
			code           int
			stdout, stderr string
		}
		outcomes := make([]outcome, len(commands))
		var wait sync.WaitGroup
		for index, args := range commands {
			wait.Add(1)
			go func() {
				defer wait.Done()
				code, stdout, stderr := run(t, second, args...)
				outcomes[index] = outcome{code, stdout, stderr}
			}()
		}
		wait.Wait()
		for index, got := range outcomes {
			if got.code != 0 {
				t.Fatalf("round %d: %v = %d; stdout = %q; stderr = %q", round, commands[index], got.code, got.stdout, got.stderr)
			}
		}
	}
}

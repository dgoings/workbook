package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// relicUpdateCost is how many Git processes one relic update with args starts.
func relicUpdateCost(t *testing.T, repository, relicID string, args ...string) int {
	t.Helper()
	trace := filepath.Join(t.TempDir(), "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	cursor := &gitTraceCursor{path: trace}
	code, stdout, stderr := run(t, repository, append([]string{"relic", "update", relicID, "--no-sync", "--json"}, args...)...)
	cost := cursor.next(t)
	os.Unsetenv("GIT_TRACE2_EVENT")
	if code != 0 {
		t.Fatalf("relic update %q = (%d, %q, %q)", args, code, stdout, stderr)
	}
	return cost.processes
}

// pointedLinks is count --link groups to task, each with its own pointer so
// each adds a link.
func pointedLinks(task string, first, count int) []string {
	var args []string
	for index := first; index < first+count; index++ {
		args = append(args, "--link", task, "--rel", "relates-to", "--pointer", `{"at":"`+strconv.Itoa(index)+`"}`)
	}
	return args
}

// One relic update resolves and reads each distinct task it links to once:
// its Git process count grows with the tasks it names, not with its links.
func TestRelicUpdateReadsEachLinkedTaskOnce(t *testing.T) {
	repository := initializedRepository(t)
	tasks := make([]string, 3)
	for index := range tasks {
		tasks[index] = decodeMutationTask(t, mustRun(t, repository, "create", "Linked "+strconv.Itoa(index), "--json"), "create").ID
	}
	relicID := mustCreateRelic(t, repository, "Linked plan", "--type", "paper").Relic.ID
	// Each update measured follows another, so each starts from a relic the
	// update before it changed.
	relicUpdateCost(t, repository, relicID, pointedLinks(tasks[0], 0, 1)...)

	one := relicUpdateCost(t, repository, relicID, pointedLinks(tasks[0], 1, 1)...)
	ten := relicUpdateCost(t, repository, relicID, pointedLinks(tasks[0], 2, 10)...)
	if ten != one {
		t.Errorf("ten links to one task cost %d Git processes, one link %d; want the same", ten, one)
	}
	var two []string
	two = append(two, pointedLinks(tasks[1], 20, 5)...)
	two = append(two, pointedLinks(tasks[2], 30, 5)...)
	twoTasks := relicUpdateCost(t, repository, relicID, two...)
	oneTask := relicUpdateCost(t, repository, relicID, pointedLinks(tasks[1], 40, 10)...)
	var three []string
	for index, task := range tasks {
		three = append(three, pointedLinks(task, 50+10*index, 4)...)
	}
	threeTasks := relicUpdateCost(t, repository, relicID, three...)
	perTask := twoTasks - oneTask
	if perTask <= 0 || threeTasks-twoTasks != perTask {
		t.Errorf("links to one, two and three tasks cost %d, %d and %d Git processes; want the same cost for each task added",
			oneTask, twoTasks, threeTasks)
	}
}

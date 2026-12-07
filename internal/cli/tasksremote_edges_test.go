package cli

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testrepo"
)

// A board hands a save to a watcher without asking the remote anything, so a
// save made after the tasks moved and before this checkout has fetched the
// mark is answered with no warning. What bounds that: the edit is kept, the
// round the save itself starts is refused and publishes nothing to the old
// place, and the next save carries the warning.
func TestTasksRemoteBoardSaveBeforeTheMarkIsFetchedWarnsFromTheNextSave(t *testing.T) {
	t.Parallel()
	project := codeProject(t, testrepo.FormatSHA1)
	stale := cloneCode(t, project)
	if code, stdout, stderr := run(t, stale, "setup"); code != 0 {
		t.Fatalf("stale setup = (%d, %q, %q)", code, stdout, stderr)
	}
	// An hour between rounds: only a handed-over save starts one.
	watcher := startCLIWatcher(t, stale, "1h")
	address, output, stop := startServeCapturing(t, stale)
	defer stop()
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(output.String(), "external sync watcher") {
		if time.Now().After(deadline) {
			t.Fatalf("board never deferred to the external watcher; wrote %q", output.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	base := "http://" + address

	project.moveTasks(t)
	afterMove := repositoryState(t, project.code)

	first := boardSave(t, http.MethodPost, base+"/api/tasks", `{"title":"Saved before the mark was fetched"}`)
	if len(first.Warnings) != 0 {
		t.Fatalf("first save warnings = %+v, want none: it is handed over before this checkout has the mark", first.Warnings)
	}
	deadline = time.Now().Add(30 * time.Second)
	for !strings.Contains(watcher.String(), project.tasks) {
		if time.Now().After(deadline) {
			t.Fatalf("the watcher never reported the move; it wrote:\n%s", watcher.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	second := boardSave(t, http.MethodPost, base+"/api/tasks", `{"title":"Saved after the mark was fetched"}`)
	if len(second.Warnings) != 1 || second.Warnings[0].Code != core.WarningTasksMoved ||
		!strings.Contains(second.Warnings[0].Message, project.tasks) {
		t.Fatalf("second save warnings = %+v, want the moved refusal naming %s", second.Warnings, project.tasks)
	}
	for _, saved := range []core.Task{first.Task, second.Task} {
		if localTaskRef(t, stale, saved.ID) == "" {
			t.Fatalf("save %s was not recorded", saved.ID)
		}
	}
	if after := repositoryState(t, project.code); after != afterMove {
		t.Fatalf("something was published to the marked old place:\nbefore %s\nafter  %s", afterMove, after)
	}
}

// After a round trip, a second change of tasks-remote committed before its
// move has run cannot be told from a checkout left on the first change's
// settings: the markers show the tasks have been to that remote. It is told to
// pull and run setup, and that whoever changed the settings runs move-tasks
// first, never to run move-tasks itself, which from stale settings would undo a
// finished move. Setup repeats the refusal and changes nothing, and move-tasks
// finishes it.
func TestTasksRemoteSecondUnfinishedMoveAfterARoundTripMentionsMoveTasks(t *testing.T) {
	t.Parallel()
	project := codeProject(t, testrepo.FormatSHA1)
	teammate := cloneCode(t, project)
	project.moveTasks(t)
	change := func(message string, args ...string) {
		t.Helper()
		if code, stdout, stderr := run(t, project.seed, args...); code != 0 {
			t.Fatalf("%v = (%d, %q, %q)", args, code, stdout, stderr)
		}
		cliGit(t, project.seed, "add", ".workbook/config.json")
		cliGit(t, project.seed, "commit", "--quiet", "-m", message)
		cliGit(t, project.seed, "push", "--quiet", "origin", "main")
	}
	change("Move the tasks back", "config", "unset", "tasks-remote")
	if code, stdout, stderr := run(t, project.seed, "move-tasks"); code != 0 {
		t.Fatalf("move-tasks back = (%d, %q, %q)", code, stdout, stderr)
	}
	// The second move, committed and not run.
	change("Move the tasks out again", "config", "set", "tasks-remote", "tasks", "--url", project.tasks)
	cliGit(t, teammate, "pull", "--quiet", "--ff-only", "origin", "main")
	codeBefore, tasksBefore := repositoryState(t, project.code), repositoryState(t, project.tasks)

	for range 2 {
		code, _, stderr := run(t, teammate, "setup", "--json")
		requireToldToSetUp(t, "teammate on the second change", code, stderr, "tasks", project.code)
	}
	code, _, stderr := run(t, teammate, "update", project.ids[0], "--title", "Edited before the move ran")
	if code != 3 || !strings.Contains(stderr, "whoever changed it runs workbook move-tasks first") {
		t.Fatalf("update = (%d, %q), want the refusal to say who runs workbook move-tasks", code, stderr)
	}
	if got := repositoryState(t, project.code); got != codeBefore {
		t.Fatalf("origin changed before the move ran:\nbefore %s\nafter  %s", codeBefore, got)
	}
	if got := repositoryState(t, project.tasks); got != tasksBefore {
		t.Fatalf("tasks changed before the move ran:\nbefore %s\nafter  %s", tasksBefore, got)
	}

	if code, stdout, stderr := run(t, project.seed, "move-tasks"); code != 0 {
		t.Fatalf("move-tasks = (%d, %q, %q)", code, stdout, stderr)
	}
	if code, stdout, stderr := run(t, teammate, "setup"); code != 0 {
		t.Fatalf("setup after the move = (%d, %q, %q)", code, stdout, stderr)
	}
}

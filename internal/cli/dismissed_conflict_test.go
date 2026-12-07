package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/webui"
)

// boardSetAsideConflict sets up the situation the board meets in the field:
// this clone has an unpublished description edit, a teammate publishes a
// different one, and the board's own sync loop, which is this checkout's sync
// watcher, parks this clone's edit and holds the conflict for the next
// command. It returns the checkout, the board's address, the task, and the
// set-aside edit the board shows.
//
// It returns only once the watcher's round that recorded the conflict has
// finished and published a successful synchronization. The conflict is
// announced, and the board shows the parked edit, while that round is still
// running — pruning, expiring and refreshing the projection — and until it
// publishes, a watcher that has never finished a round is not one a command
// trusts. A command run in that window takes the inline path, which by design
// neither reads nor acknowledges what the watcher holds, so the watcher kept
// the conflict until its next round. On macOS CI, where that tail is slow,
// the dismissal test read the watcher in that window and found the conflict
// still held.
func boardSetAsideConflict(t *testing.T) (string, string, string, core.SetAsideEdit) {
	t.Helper()
	first, second := cliSyncRepositories(t)
	task := cliCreateTask(t, first, "Throwaway task")
	cliUpdateDescription(t, first, task.ID, "Base text")
	if code, _, stderr := run(t, first, "push"); code != 0 {
		t.Fatalf("push = code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := run(t, second, "sync"); code != 0 {
		t.Fatalf("sync = code %d, stderr %q", code, stderr)
	}
	cliUpdateDescription(t, second, task.ID, "Our text")
	if code, _, stderr := run(t, first, "update", task.ID, "--description", "Their text"); code != 0 {
		t.Fatalf("teammate update = code %d, stderr %q", code, stderr)
	}

	address, output, stop := startServeCapturing(t, second)
	t.Cleanup(stop)
	deadline := time.Now().Add(30 * time.Second)
	for {
		// The parked ref is written before the loop records the conflict,
		// which it announces once it holds it, so both are waited for.
		edits := boardSetAsideEdits(t, address, task.ID)
		if len(edits) > 0 && strings.Contains(output.String(), "conflict on "+task.ID) && watcherHoldsAfterASync(t, second, task.ID) {
			return second, address, task.ID, edits[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the board never showed a set-aside edit and held its conflict; wrote %q", output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// watcherHoldsAfterASync reports whether the watcher's last synchronization
// succeeded and it holds a conflict on taskID: the state in which a command
// hands its synchronization to the watcher and reads what it holds.
func watcherHoldsAfterASync(t *testing.T, repository, taskID string) bool {
	t.Helper()
	status := watcherStatus(t, repository)
	if !status.Running || !status.LastSyncOK {
		return false
	}
	for _, conflict := range status.Conflicts {
		if conflict.TaskID == taskID {
			return true
		}
	}
	return false
}

func boardSetAsideEdits(t *testing.T, address, taskID string) []core.SetAsideEdit {
	t.Helper()
	body := fetchBoardTasks(t, address)
	if body == "" {
		return nil
	}
	var document webui.TasksDocument
	if err := json.Unmarshal([]byte(body), &document); err != nil {
		t.Fatalf("decode board tasks: %v; body %s", err, body)
	}
	for _, view := range document.Presentation {
		if view.TaskID == taskID {
			return view.SetAside
		}
	}
	return nil
}

// A conflict the person already dealt with on the board is not reported to
// them a second time by the CLI: dismissing the set-aside edit clears what the
// watcher was holding for the task, and the next edit goes through.
func TestCLIEditProceedsAfterTheSetAsideEditIsDismissedOnTheBoard(t *testing.T) {
	t.Parallel()
	repository, address, taskID, edit := boardSetAsideConflict(t)

	request, err := http.NewRequest(http.MethodDelete, "http://"+address+"/api/tasks/"+taskID+"/set-aside",
		strings.NewReader(`{"parkedRef":`+strconv.Quote(edit.ParkedRef)+`,"parked":`+strconv.Quote(edit.Parked)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", response.StatusCode, body)
	}

	code, stdout, stderr := run(t, repository, "update", taskID, "--description", "After the dismissal", "--json")
	if code != 0 {
		t.Fatalf("update after the dismissal = code %d, stdout %q, stderr %q, want it to proceed", code, stdout, stderr)
	}
	if status := watcherStatus(t, repository); len(status.Conflicts) != 0 {
		t.Fatalf("the watcher still holds %#v after the dismissal; update wrote %s", status.Conflicts, stdout)
	}
}

// A conflict nobody has dismissed is still reported once, saying the edit was
// set aside, where to see it, and that the same command proceeds when run
// again; and it does.
func TestCLIEditReportsAnUndismissedSetAsideEditOnce(t *testing.T) {
	t.Parallel()
	repository, _, taskID, edit := boardSetAsideConflict(t)

	args := []string{"update", taskID, "--description", "Second attempt"}
	code, stdout, stderr := run(t, repository, args...)
	if code != 8 {
		t.Fatalf("first update = code %d, stdout %q, stderr %q, want the conflict once", code, stdout, stderr)
	}
	for _, want := range []string{"set aside", edit.ParkedRef, "workbook serve", "run the command again"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("refusal %q does not say %q", stderr, want)
		}
	}
	code, stdout, stderr = run(t, repository, args...)
	if code != 0 {
		t.Fatalf("identical retry = code %d, stdout %q, stderr %q, want it to proceed", code, stdout, stderr)
	}
}

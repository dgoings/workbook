package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/syncloop"
)

// When one person edits a comment while another removes it on a different
// clone, the removal stands and the edit is dropped. The person whose edit was
// dropped is told so by the command that discovers it, as a report that
// refuses and fails nothing, and the text stays recoverable on their clone and
// out of shared history.

// syncCommentClone runs `sync --json`, requires exit 0, and decodes what a
// person would read about dropped edits: the conflict list and the per-task
// fetch detail.
func syncCommentClone(t *testing.T, repository string) ([]core.Conflict, map[string]string) {
	t.Helper()
	code, stdout, stderr := run(t, repository, "sync", "--json")
	if code != 0 {
		t.Fatalf("sync code = %d, want 0; stderr = %q", code, stderr)
	}
	var envelope struct {
		Conflict []core.Conflict `json:"conflict"`
		Data     struct {
			Fetch gitstore.SyncResult `json:"fetch"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("decode sync output: %v\n%s", err, stdout)
	}
	details := make(map[string]string)
	for _, task := range envelope.Data.Fetch.Tasks {
		details[task.TaskID] = task.Detail
	}
	return envelope.Conflict, details
}

// watcherTrusted reports whether a watcher on repository has finished a round
// a command would defer to.
func watcherTrusted(repository string) bool {
	client, err := syncloop.Dial(filepath.Join(repository, ".git"), watcherProbeDeadline)
	if err != nil {
		return false
	}
	defer client.Close()
	status, err := client.Status()
	return err == nil && status.Trustworthy(time.Now())
}

func openCommentRepository(t *testing.T, repository string) (*gitstore.Repository, core.ProjectConfig) {
	t.Helper()
	opened, err := gitstore.Open(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	config, err := opened.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return opened, config
}

func setAsideOn(t *testing.T, repository, taskID string) []core.SetAsideEdit {
	t.Helper()
	ctx := context.Background()
	opened, config := openCommentRepository(t, repository)
	head, found, err := opened.InspectTaskHead(ctx, config, taskID)
	if err != nil || !found {
		t.Fatalf("InspectTaskHead(%s) = %v, %v", taskID, found, err)
	}
	report, err := opened.SetAsideEdits(ctx, config, map[string]string{taskID: head.ObjectID})
	if err != nil {
		t.Fatalf("SetAsideEdits() error = %v", err)
	}
	return report.Edits[taskID]
}

// setAsideBodies is the comment text the set-aside edits of a task carry.
func setAsideBodies(edits []core.SetAsideEdit) []string {
	var bodies []string
	for _, edit := range edits {
		for _, operation := range edit.Operations {
			if operation.Type == core.OperationCommentEdit {
				bodies = append(bodies, operation.Body)
			}
		}
	}
	return bodies
}

// sharedHistory is everything a task's shared history says, as the other clone
// reads it: commit messages and every blob of every commit.
func sharedHistory(t *testing.T, repository, taskID string) string {
	t.Helper()
	return cliGitOutput(t, repository, "log", "-p", "--format=%B", "refs/workbook/tasks/"+taskID) +
		cliGitOutput(t, repository, "log", "--format=%H", "refs/workbook/tasks/"+taskID)
}

// historyHolds reports whether any operation.json on the task's shared history
// carries text.
func historyHolds(t *testing.T, repository, taskID, text string) bool {
	t.Helper()
	commits := strings.Fields(cliGitOutput(t, repository, "log", "--format=%H", "refs/workbook/tasks/"+taskID))
	for _, commit := range commits {
		if strings.Contains(cliGitOutput(t, repository, "show", commit+":operation.json"), text) {
			return true
		}
	}
	return false
}

func parkedRefsOf(t *testing.T, repository, taskID string) []string {
	t.Helper()
	return strings.Fields(cliGitOutput(t, repository, "for-each-ref", "--format=%(refname)", "refs/workbook/reconciled/"+taskID+"/"))
}

// raceCommentRemoval sets up two clones on one commented task, then runs edit
// on the first clone as bob and removes the comment on the second as alice,
// publishing the removal first.
func raceCommentRemoval(t *testing.T, edit func(first string, task core.Task, comment string)) (string, string, core.Task, string) {
	t.Helper()
	first, second := cliSyncRepositories(t)
	task, ids := commentedTask(t, first, "contested words")
	syncClone(t, first)
	syncClone(t, second)
	edit(first, task, ids[0])
	mustRunAs(t, second, commentAlice, "update", task.ID, "--remove-comment", ids[0])
	if conflicts, _ := syncCommentClone(t, second); len(conflicts) != 0 {
		t.Fatalf("the remover's sync reported %#v; want a plain publish", conflicts)
	}
	return first, second, task, ids[0]
}

// Both delivery orders on two clones. When the removal reaches origin first,
// the editor's sync drops the edit and says so, in JSON, exiting 0: the report
// names the task, the comment, the text and where it is kept, and the edit
// stays on the set-aside list. When the edit reaches origin first nothing is
// dropped: the edit is shared history and the removal follows it.
func TestADroppedCommentEditIsReportedInBothDeliveryOrders(t *testing.T) {
	t.Parallel()
	t.Run("removal first", func(t *testing.T) {
		t.Parallel()
		first, second, task, comment := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
			mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", comment, "--comment", "bob's revision")
		})
		conflicts, details := syncCommentClone(t, first)
		if len(conflicts) != 1 || conflicts[0].TaskID != task.ID || conflicts[0].Type != core.ConflictCommentRemoved {
			t.Fatalf("conflicts = %#v, want one comment-removed report on %s", conflicts, task.ID)
		}
		dropped := conflicts[0].CommentRemoved
		if dropped == nil || len(dropped.Edits) != 1 || dropped.Edits[0].CommentID != comment ||
			dropped.Edits[0].Body != "bob's revision" ||
			!strings.HasPrefix(dropped.ParkedRef, "refs/workbook/reconciled/"+task.ID+"/") {
			t.Fatalf("commentRemoved = %#v, want bob's text, the comment and the parked ref", dropped)
		}
		if parked := cliGitOutput(t, first, "rev-parse", dropped.ParkedRef); parked == "" {
			t.Fatal("the parked ref named in the report does not exist")
		}
		if !strings.Contains(cliGitOutput(t, first, "show", dropped.Edits[0].Commit+":operation.json"), "bob's revision") {
			t.Fatalf("commit %s named in the report does not hold the dropped text", dropped.Edits[0].Commit)
		}
		if detail := details[task.ID]; !strings.Contains(detail, "1 comment edit(s) dropped") ||
			strings.Contains(detail, "1 already applied upstream") {
			t.Fatalf("fetch detail = %q, want the drop named and not counted as already applied", detail)
		}
		if bodies := setAsideBodies(setAsideOn(t, first, task.ID)); len(bodies) != 1 || bodies[0] != "bob's revision" {
			t.Fatalf("set-aside comment edits = %q, want bob's dropped edit", bodies)
		}

		// Converged, the text is in nobody's shared history, and the next
		// sync has nothing more to say.
		if conflicts, _ := syncCommentClone(t, first); len(conflicts) != 0 {
			t.Fatalf("a second sync = %#v; want the report made once", conflicts)
		}
		syncClone(t, second)
		if one, two := threadAs(t, first, commentBob, task.ID), threadAs(t, second, commentBob, task.ID); one.Head != two.Head || len(one.Comments) != 0 {
			t.Fatalf("clones = %#v / %#v, want the same head with the comment removed", one, two)
		}
		if historyHolds(t, second, task.ID, "bob's revision") {
			t.Fatal("the dropped text reached shared history")
		}

		// Copying the text back into a new comment settles it.
		mustRunAs(t, first, commentBob, "update", task.ID, "--comment", "bob's revision")
		if aside := setAsideOn(t, first, task.ID); len(aside) != 0 {
			t.Fatalf("set-aside edits after copying the text back = %#v, want none", aside)
		}
	})
	t.Run("edit first", func(t *testing.T) {
		t.Parallel()
		first, second := cliSyncRepositories(t)
		task, ids := commentedTask(t, first, "contested words")
		syncClone(t, first)
		syncClone(t, second)
		mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", ids[0], "--comment", "bob's revision")
		mustRunAs(t, second, commentAlice, "update", task.ID, "--remove-comment", ids[0])
		for _, clone := range []string{first, second, first} {
			if conflicts, _ := syncCommentClone(t, clone); len(conflicts) != 0 {
				t.Fatalf("sync conflicts = %#v; nothing was dropped", conflicts)
			}
		}
		if !historyHolds(t, second, task.ID, "bob's revision") {
			t.Fatalf("the published edit is not in shared history:\n%s", sharedHistory(t, second, task.ID))
		}
		thread := threadAs(t, first, commentBob, task.ID)
		if len(thread.Comments) != 0 || len(thread.Removed) != 1 || thread.Removed[0].RemovedBy != commentAlice {
			t.Fatalf("thread = %#v, want the edited comment removed by alice", thread)
		}
		if aside := setAsideOn(t, first, task.ID); len(aside) != 0 {
			t.Fatalf("set-aside edits = %#v, want none", aside)
		}
	})
}

// A command that edited the comment and changed something else: the other
// change replays and is published, the edit's text is not, and the edit is
// reported, shown as set aside, and kept however many parked refs the task
// gathers afterwards.
func TestADroppedEditInAMixedPackStaysOutOfSharedHistory(t *testing.T) {
	t.Parallel()
	first, second, task, _ := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
		mustRunAs(t, first, commentBob, "update", task.ID,
			"--edit-comment", comment, "--comment", "private revision", "--title", "new title")
	})
	conflicts, _ := syncCommentClone(t, first)
	if len(conflicts) != 1 || conflicts[0].CommentRemoved == nil || conflicts[0].CommentRemoved.Edits[0].Body != "private revision" {
		t.Fatalf("conflicts = %#v, want the dropped edit reported", conflicts)
	}
	dropped := conflicts[0].CommentRemoved.ParkedRef
	syncClone(t, second)
	if detail := showDetailAs(t, second, commentAlice, task.ID); detail.Title != "new title" {
		t.Fatalf("title on the other clone = %q, want the replayed change", detail.Title)
	}
	if historyHolds(t, second, task.ID, "private revision") {
		t.Fatalf("the dropped text reached shared history:\n%s", sharedHistory(t, second, task.ID))
	}
	if bodies := setAsideBodies(setAsideOn(t, first, task.ID)); len(bodies) != 1 || bodies[0] != "private revision" {
		t.Fatalf("set-aside comment edits = %q, want the dropped edit", bodies)
	}

	// Four more reconciliations park four more settled tips: past the bound
	// of three, so pruning retires settled ones and keeps the dropped edit.
	for round := range 4 {
		mustRunAs(t, first, commentBob, "update", task.ID, "--label", fmt.Sprintf("here-%d", round))
		mustRunAs(t, second, commentAlice, "update", task.ID, "--label", fmt.Sprintf("there-%d", round))
		syncClone(t, second)
		syncClone(t, first)
		syncClone(t, second)
	}
	if parked := parkedRefsOf(t, first, task.ID); len(parked) < 5 {
		t.Fatalf("parked refs = %q, want the fixture to have gathered at least five", parked)
	}
	opened, config := openCommentRepository(t, first)
	if _, err := opened.PruneParkedRefs(context.Background(), config); err != nil {
		t.Fatalf("PruneParkedRefs() error = %v", err)
	}
	parked := parkedRefsOf(t, first, task.ID)
	kept := false
	for _, name := range parked {
		kept = kept || name == dropped
	}
	if !kept || len(parked) != 4 {
		t.Fatalf("parked refs after pruning = %q, want %s and the three newest settled ones", parked, dropped)
	}
	if bodies := setAsideBodies(setAsideOn(t, first, task.ID)); len(bodies) != 1 || bodies[0] != "private revision" {
		t.Fatalf("set-aside comment edits after pruning = %q, want the dropped edit", bodies)
	}
}

// Several edits of the removed comment are each reported, none reaches shared
// history, and each is set aside.
func TestAChainOfDroppedEditsIsReportedWhole(t *testing.T) {
	t.Parallel()
	first, second, task, comment := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
		for _, body := range []string{"draft one", "draft two", "draft three"} {
			mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", comment, "--comment", body)
		}
	})
	conflicts, details := syncCommentClone(t, first)
	if len(conflicts) != 1 || conflicts[0].CommentRemoved == nil || len(conflicts[0].CommentRemoved.Edits) != 3 {
		t.Fatalf("conflicts = %#v, want one report of three edits", conflicts)
	}
	for index, body := range []string{"draft one", "draft two", "draft three"} {
		if edit := conflicts[0].CommentRemoved.Edits[index]; edit.Body != body || edit.CommentID != comment {
			t.Fatalf("edit %d = %#v, want %q", index, edit, body)
		}
	}
	if !strings.Contains(details[task.ID], "3 comment edit(s) dropped") {
		t.Fatalf("fetch detail = %q", details[task.ID])
	}
	if detail := core.ConflictDetail(conflicts[0]); !strings.Contains(detail, "3 local edit(s)") {
		t.Fatalf("detail = %q", detail)
	}
	syncClone(t, second)
	if historyHolds(t, second, task.ID, "draft ") {
		t.Fatal("a dropped text reached shared history")
	}
	if bodies := setAsideBodies(setAsideOn(t, first, task.ID)); len(bodies) != 3 {
		t.Fatalf("set-aside comment edits = %q, want all three", bodies)
	}
}

// An edit whose own clone then removed the comment too is not reported as
// dropped when the removal on origin arrives first, and leaves nothing set
// aside: nobody still wanted that text.
func TestAnEditTheEditorThenRemovedIsNotReported(t *testing.T) {
	t.Parallel()
	first, _, task, _ := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
		mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", comment, "--comment", "second thoughts")
		mustRunAs(t, first, commentBob, "update", task.ID, "--remove-comment", comment)
	})
	if conflicts, _ := syncCommentClone(t, first); len(conflicts) != 0 {
		t.Fatalf("conflicts = %#v, want nothing reported", conflicts)
	}
	if aside := setAsideOn(t, first, task.ID); len(aside) != 0 {
		t.Fatalf("set-aside edits = %#v, want none", aside)
	}
}

// The text form of `sync` names the task, the comment, the dropped text and the
// parked ref, and exits 0.
func TestADroppedCommentEditIsReportedInText(t *testing.T) {
	t.Parallel()
	first, _, task, comment := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
		mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", comment, "--comment", "bob's revision")
	})
	code, stdout, stderr := run(t, first, "sync")
	if code != 0 || stderr != "" {
		t.Fatalf("sync code = %d; stdout %q; stderr %q", code, stdout, stderr)
	}
	for _, want := range []string{
		"Dropped edit:\t" + task.ID + "\tcomment-removed\torigin removed comment " + comment +
			", so the local edit of it was dropped; its text is kept in refs/workbook/reconciled/" + task.ID + "/",
		"\tdropped:\t" + comment + "\t",
		"\tbob's revision\n",
		"\tkept in:\trefs/workbook/reconciled/" + task.ID + "/",
		"comment edit(s) dropped because origin removed the comment",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("sync output lacks %q:\n%s", want, stdout)
		}
	}
}

// A mutation whose own fetch discovers the drop records and publishes its
// change and reports the drop: in the JSON conflict list, exiting 0, and on
// standard error in text mode.
func TestAMutationThatDiscoversADroppedEditProceedsAndReportsIt(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"json", "text"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			first, _, task, comment := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
				mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", comment, "--comment", "bob's revision")
			})
			args := []string{"update", task.ID, "--status", "ready"}
			if mode == "json" {
				args = append(args, "--json")
			}
			code, stdout, stderr := runAs(t, first, commentBob, args...)
			if code != 0 {
				t.Fatalf("update = code %d, stdout %q, stderr %q; want it to proceed", code, stdout, stderr)
			}
			if mode == "json" {
				var envelope struct {
					Data     core.Task       `json:"data"`
					Conflict []core.Conflict `json:"conflict"`
				}
				if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
					t.Fatalf("decode: %v\n%s", err, stdout)
				}
				if envelope.Data.Status != "ready" || len(envelope.Conflict) != 1 ||
					envelope.Conflict[0].Type != core.ConflictCommentRemoved ||
					envelope.Conflict[0].CommentRemoved.Edits[0].Body != "bob's revision" {
					t.Fatalf("envelope = %s, want the change recorded and the drop reported", stdout)
				}
			} else {
				if !strings.Contains(stderr, "Dropped edit:\t"+task.ID+"\tcomment-removed\torigin removed comment "+comment) ||
					!strings.Contains(stderr, "\tbob's revision\n") || strings.Contains(stdout, "Dropped edit:") {
					t.Fatalf("stdout %q, stderr %q; want the drop on standard error", stdout, stderr)
				}
			}
			if local, remote := localTaskRef(t, first, task.ID), remoteTaskRefValue(t, first, task.ID); local != remote {
				t.Fatalf("origin holds %q, local %q; want the change published", remote, local)
			}
			if detail := showDetailAs(t, first, commentBob, task.ID); detail.Status != "ready" {
				t.Fatalf("status = %q, want ready", detail.Status)
			}
		})
	}
}

// A watcher that discovers the drop announces it on its terminal and delivers
// it to the next command on the task, which proceeds; the command after that
// hears nothing more.
func TestABackgroundSyncReportsADroppedCommentEditToTheNextCommand(t *testing.T) {
	t.Parallel()
	first, _, task, comment := raceCommentRemoval(t, func(first string, task core.Task, comment string) {
		mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", comment, "--comment", "bob's revision")
	})

	output := &watcherOutput{}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan int, 1)
	go func() {
		finished <- Run(ctx, []string{"sync", "--watch", "--interval", "1h"}, first, nil, output, output)
	}()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(20 * time.Second):
			t.Error("watcher did not stop")
		}
	}()
	waitForWatcherReady(t, output)
	announced := "workbook: comment edit dropped on " + task.ID + ": origin removed comment " + comment
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(output.String(), announced) || !watcherTrusted(first) {
		if time.Now().After(deadline) {
			t.Fatalf("the watcher never announced the dropped edit; wrote %q", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// An unrelated command does not take the task's report.
	other := mustRunAs(t, first, commentBob, "create", "Unrelated")
	code, stdout, stderr := runAs(t, first, commentBob, "update", other.ID, "--status", "ready", "--json")
	if code != 0 || strings.Contains(stdout, "comment-removed") {
		t.Fatalf("unrelated update = code %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	code, stdout, stderr = runAs(t, first, commentBob, "update", task.ID, "--status", "ready", "--json")
	if code != 0 {
		t.Fatalf("the next command = code %d, stdout %q, stderr %q; want it to proceed", code, stdout, stderr)
	}
	var envelope struct {
		Data     core.Task       `json:"data"`
		Conflict []core.Conflict `json:"conflict"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout)
	}
	if envelope.Data.Status != "ready" || len(envelope.Conflict) != 1 || envelope.Conflict[0].Type != core.ConflictCommentRemoved ||
		envelope.Conflict[0].CommentRemoved == nil || envelope.Conflict[0].CommentRemoved.Edits[0].Body != "bob's revision" {
		t.Fatalf("envelope = %s, want the change recorded and the drop reported", stdout)
	}

	code, stdout, stderr = runAs(t, first, commentBob, "update", task.ID, "--priority", "high", "--json")
	if code != 0 || strings.Contains(stdout, "comment-removed") {
		t.Fatalf("the command after = code %d, stdout %q, stderr %q; want no second report", code, stdout, stderr)
	}
}

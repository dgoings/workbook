package cli

import (
	"context"
	"encoding/json"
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
// dropped is told so by the command that discovers it, and the text stays
// recoverable on their clone.

// syncCommentClone runs `sync --json` and decodes what a person would read
// about dropped edits: the exit code, the conflict list and the per-task
// fetch detail.
func syncCommentClone(t *testing.T, repository string) (int, []core.Conflict, map[string]string) {
	t.Helper()
	code, stdout, stderr := run(t, repository, "sync", "--json")
	if code != 0 && code != 8 {
		t.Fatalf("sync code = %d; stderr = %q", code, stderr)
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
	return code, envelope.Conflict, details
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

func setAsideOn(t *testing.T, repository, taskID string) []core.SetAsideEdit {
	t.Helper()
	ctx := context.Background()
	opened, err := gitstore.Open(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	config, err := opened.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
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

// Both delivery orders on two clones. When the removal reaches origin first,
// the editor's sync is the one that drops the edit, and it says so in JSON and
// in text, naming the task, the comment and where the text is kept; the edit
// stays on the board's set-aside list rather than being counted as settled.
// When the edit reaches origin first nothing is dropped: the edit is shared
// history and the removal follows it, so nobody is told an edit was lost.
func TestADroppedCommentEditIsReportedInBothDeliveryOrders(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"removal first", "edit first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			first, second := cliSyncRepositories(t)
			task, ids := commentedTask(t, first, "contested words")
			syncClone(t, first)
			syncClone(t, second)

			mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", ids[0], "--comment", "bob's revision")
			mustRunAs(t, second, commentAlice, "update", task.ID, "--remove-comment", ids[0])

			if order == "edit first" {
				for _, clone := range []string{first, second, first} {
					code, conflicts, _ := syncCommentClone(t, clone)
					if code != 0 || len(conflicts) != 0 {
						t.Fatalf("sync code = %d, conflicts = %#v; nothing was dropped", code, conflicts)
					}
				}
				history := cliGitOutput(t, first, "log", "--format=%H", "refs/workbook/tasks/"+task.ID)
				if !strings.Contains(cliGitOutput(t, second, "log", "-p", "refs/workbook/tasks/"+task.ID), "bob's revision") {
					t.Fatalf("the published edit is not in shared history:\n%s", history)
				}
				return
			}

			if code, conflicts, _ := syncCommentClone(t, second); code != 0 || len(conflicts) != 0 {
				t.Fatalf("the remover's sync = %d, %#v; want a plain publish", code, conflicts)
			}
			code, conflicts, details := syncCommentClone(t, first)
			if code != 8 {
				t.Fatalf("the editor's sync code = %d, want 8", code)
			}
			if len(conflicts) != 1 || conflicts[0].TaskID != task.ID || conflicts[0].Type != core.ConflictCommentRemoved {
				t.Fatalf("conflicts = %#v, want one comment-removed conflict on %s", conflicts, task.ID)
			}
			dropped := conflicts[0].CommentRemoved
			if dropped == nil || len(dropped.Edits) != 1 || dropped.Edits[0].CommentID != ids[0] ||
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

			// The text survives as a set-aside edit, which the retention bound
			// never retires.
			aside := setAsideOn(t, first, task.ID)
			if len(aside) != 1 || len(aside[0].Operations) != 1 || aside[0].Operations[0].Body != "bob's revision" {
				t.Fatalf("set-aside edits = %#v, want bob's dropped edit", aside)
			}

			// Converged, and the next sync has nothing more to say.
			if code, conflicts, _ := syncCommentClone(t, first); code != 0 || len(conflicts) != 0 {
				t.Fatalf("a second sync = %d, %#v; want the report made once", code, conflicts)
			}
			if one, two := threadAs(t, first, commentBob, task.ID), threadAs(t, second, commentBob, task.ID); one.Head != two.Head || len(one.Comments) != 0 {
				t.Fatalf("clones = %#v / %#v, want the same head with the comment removed", one, two)
			}

			// Copying the text back into a new comment settles it.
			mustRunAs(t, first, commentBob, "update", task.ID, "--comment", "bob's revision")
			if aside := setAsideOn(t, first, task.ID); len(aside) != 0 {
				t.Fatalf("set-aside edits after copying the text back = %#v, want none", aside)
			}
		})
	}
}

// The text form names the task, the comment, the dropped text and the parked
// ref, on the run that discovers it.
func TestADroppedCommentEditIsReportedInText(t *testing.T) {
	t.Parallel()
	first, second := cliSyncRepositories(t)
	task, ids := commentedTask(t, first, "contested words")
	syncClone(t, first)
	syncClone(t, second)
	mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", ids[0], "--comment", "bob's revision")
	mustRunAs(t, second, commentAlice, "update", task.ID, "--remove-comment", ids[0])
	syncClone(t, second)

	code, stdout, stderr := run(t, first, "sync")
	if code != 8 {
		t.Fatalf("sync code = %d; stdout %q; stderr %q", code, stdout, stderr)
	}
	for _, want := range []string{
		"Conflict:\t" + task.ID + "\tcomment-removed\torigin removed comment " + ids[0] +
			", so the local edit of it was dropped; its text is kept in refs/workbook/reconciled/" + task.ID + "/",
		"\tdropped:\t" + ids[0] + "\t",
		"\tbob's revision\n",
		"\tkept in:\trefs/workbook/reconciled/" + task.ID + "/",
		"comment edit(s) dropped because origin removed the comment",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("sync output lacks %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stderr, "task "+task.ID+": origin removed comment "+ids[0]) {
		t.Fatalf("sync error = %q, want it to name the task and the comment", stderr)
	}
}

// A watcher that discovers the drop announces it on its terminal, and the next
// command on the task reports it as a conflict once; the retry proceeds.
func TestABackgroundSyncReportsADroppedCommentEditToTheNextCommand(t *testing.T) {
	t.Parallel()
	first, second := cliSyncRepositories(t)
	task, ids := commentedTask(t, first, "contested words")
	syncClone(t, first)
	syncClone(t, second)
	mustRunAs(t, first, commentBob, "update", task.ID, "--edit-comment", ids[0], "--comment", "bob's revision")
	mustRunAs(t, second, commentAlice, "update", task.ID, "--remove-comment", ids[0])
	syncClone(t, second)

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
	announced := "workbook: conflict on " + task.ID + ": origin removed comment " + ids[0]
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(output.String(), announced) || !watcherTrusted(first) {
		if time.Now().After(deadline) {
			t.Fatalf("the watcher never announced the dropped edit; wrote %q", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	code, stdout, stderr := runAs(t, first, commentBob, "update", task.ID, "--status", "ready", "--json")
	if code != 8 {
		t.Fatalf("the next command = code %d, stdout %q, stderr %q; want the dropped edit reported", code, stdout, stderr)
	}
	var envelope struct {
		Conflict []core.Conflict `json:"conflict"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout)
	}
	if len(envelope.Conflict) != 1 || envelope.Conflict[0].Type != core.ConflictCommentRemoved ||
		envelope.Conflict[0].CommentRemoved == nil || envelope.Conflict[0].CommentRemoved.Edits[0].Body != "bob's revision" {
		t.Fatalf("conflicts = %#v, want the dropped edit", envelope.Conflict)
	}

	code, _, stderr = runAs(t, first, commentBob, "update", task.ID, "--status", "ready", "--json")
	if code != 0 {
		t.Fatalf("the retry = code %d, stderr %q; want it to proceed", code, stderr)
	}
}

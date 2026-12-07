package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/gitstore"
)

// A parked ref the board cannot read is named in the server's log the first
// time a listing meets it, with its reason, and not again on every poll, nor
// when its task's tip moves and the reason names the new tip. A ref that
// comes back holding another commit is named again.
func TestUnreadableParkedRefIsLoggedOncePerCommit(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	log := &unreadableParkedLog{out: &out}
	heads := map[string]string{"WB-1": "t1", "WB-2": "t2"}
	bad := gitstore.UnreadableParkedRef{
		TaskID: "WB-1", Ref: "refs/workbook/reconciled/WB-1/0", Commit: "abc", Reason: "its commit abc is not in this clone",
	}
	other := gitstore.UnreadableParkedRef{
		TaskID: "WB-2", Ref: "refs/workbook/reconciled/WB-2/1", Commit: "def", Reason: "the task's tip t2 cannot be read",
	}
	log.note(heads, []gitstore.UnreadableParkedRef{bad, other})
	log.note(heads, []gitstore.UnreadableParkedRef{bad, other})
	movedTip := other
	movedTip.Reason = "the task's tip t3 cannot be read"
	log.note(map[string]string{"WB-1": "t1", "WB-2": "t3"}, []gitstore.UnreadableParkedRef{bad, movedTip})
	moved := bad
	moved.Commit, moved.Reason = "fed", "it points at a tree, not a commit"
	log.note(heads, []gitstore.UnreadableParkedRef{moved, other})

	want := []string{
		"workbook serve: skipped parked ref refs/workbook/reconciled/WB-1/0 (commit abc) of WB-1, which cannot be shown as set-aside edits: its commit abc is not in this clone",
		"workbook serve: skipped parked ref refs/workbook/reconciled/WB-2/1 (commit def) of WB-2, which cannot be shown as set-aside edits: the task's tip t2 cannot be read",
		"workbook serve: skipped parked ref refs/workbook/reconciled/WB-1/0 (commit fed) of WB-1, which cannot be shown as set-aside edits: it points at a tree, not a commit",
	}
	if got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("log =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The record of what was logged holds only parked refs that are unreadable
// now. A listing that names a task and no longer reports one of its parked
// refs, because it was dismissed, removed or became readable, forgets it; a
// listing of other tasks forgets nothing of this one. A ref forgotten and met
// unreadable again is named again.
func TestUnreadableParkedLogForgetsRefsNoLongerReported(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	log := &unreadableParkedLog{out: &out}
	bad := gitstore.UnreadableParkedRef{
		TaskID: "WB-1", Ref: "refs/workbook/reconciled/WB-1/0", Commit: "abc", Reason: "its commit abc is not in this clone",
	}
	other := gitstore.UnreadableParkedRef{
		TaskID: "WB-2", Ref: "refs/workbook/reconciled/WB-2/0", Commit: "def", Reason: "its commit def is not in this clone",
	}
	log.note(map[string]string{"WB-1": "t1", "WB-2": "t2"}, []gitstore.UnreadableParkedRef{bad, other})
	log.note(map[string]string{"WB-2": "t2"}, []gitstore.UnreadableParkedRef{other})
	if got := len(log.logged); got != 2 {
		t.Fatalf("logged = %v, want both refs while a listing of WB-2 alone says nothing of WB-1", log.logged)
	}
	log.note(map[string]string{"WB-1": "t1", "WB-2": "t2"}, []gitstore.UnreadableParkedRef{other})
	if _, kept := log.logged[bad.Ref]; kept || len(log.logged) != 1 {
		t.Fatalf("logged = %v, want only %s", log.logged, other.Ref)
	}
	log.note(map[string]string{"WB-1": "t1"}, []gitstore.UnreadableParkedRef{bad})
	if got := strings.Count(out.String(), bad.Ref); got != 2 {
		t.Fatalf("log names %s %d times, want twice:\n%s", bad.Ref, got, out.String())
	}
}

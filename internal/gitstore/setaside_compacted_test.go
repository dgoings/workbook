package gitstore

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// overrideOnLocalCheckpoint compacts the shared task on first, edits its
// description there to ours, and has second edit the older copy's description
// to theirs and publish it, so first's next synchronization replays origin's
// text over its own (replayOntoLocalCheckpoint). before runs on first after
// the compaction and before the local description edit. It returns the local
// edit's commit.
func overrideOnLocalCheckpoint(
	t *testing.T,
	first, second *Repository,
	config core.ProjectConfig,
	taskID, ours, theirs string,
	before func(),
) core.MutationResult {
	t.Helper()
	ctx := context.Background()
	setSyncTaskDescription(t, first, config, taskID, "Base text")
	if result, err := first.Sync(ctx, config); err != nil {
		t.Fatalf("first Sync() error = %v; result = %#v", err, result)
	}
	if result, err := second.Sync(ctx, config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	compactLocally(t, first, config, taskID)
	if before != nil {
		before()
	}
	edit := describeSyncTask(t, first, config, "alice@client.example", taskID, ours)
	setSyncTaskDescription(t, second, config, taskID, theirs)
	if result, err := second.Sync(ctx, config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	result, err := first.Sync(ctx, config)
	if core.CategoryOf(err) != core.CategoryConflict || len(result.Fetch.Conflicts) != 1 {
		t.Fatalf("first Sync() = %v, %#v; want the one description conflict", err, result.Fetch.Conflicts)
	}
	if got := currentSnapshot(t, first, config, taskID).State.Task.Description; got != theirs {
		t.Fatalf("description = %q, want origin's %q", got, theirs)
	}
	return edit
}

// A description edit this clone made on a checkpoint it had not published,
// overridden by origin's edit to the older copy, stays in the task's history
// beneath origin's text, but origin never saw it. It is reported as set aside,
// as an ordinary reconcile reports the edit it leaves out, until the text is
// copied back or somebody dismisses it, and while it is reported it is never
// retired automatically, however many parked tips the task has.
func TestSetAsideEditsReportsADescriptionOverriddenOnALocalCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Contested after compaction")
	edit := overrideOnLocalCheckpoint(t, first, second, config, task.ID, "Our text", "Their text", nil)

	parked := reconciledRefPrefix + task.ID + "/0"
	reopened := openSyncCloneAt(t, first.Root)
	edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened))
	if err != nil {
		t.Fatal(err)
	}
	if len(edits) != 1 || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits = %#v, want one, on %s", edits, task.ID)
	}
	got := edits[task.ID][0]
	if got.ParkedRef != parked || got.Parked != refValue(t, first, parked) || got.Commit != edit.Task.Head ||
		got.Actor != "alice@client.example" {
		t.Fatalf("set-aside edit = %#v, want alice's commit %s at %s", got, edit.Task.Head, parked)
	}
	if len(got.Operations) != 1 || got.Operations[0].Field != "description" || got.Operations[0].Value != "Our text" {
		t.Fatalf("set-aside operations = %#v, want the overridden description", got.Operations)
	}

	// The next synchronization changes nothing about it.
	if result, err := reopened.Sync(ctx, config); err != nil {
		t.Fatalf("Sync() error = %v; result = %#v", err, result)
	}
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits after another Sync() = %#v, %v; want the overridden description", edits, err)
	}

	// Copying the text back carries it.
	describeSyncTask(t, reopened, config, "alice@client.example", task.ID, "Our text")
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits after the text was copied back = %#v, %v; want none", edits, err)
	}
	describeSyncTask(t, reopened, config, "alice@client.example", task.ID, "Their text")
	edits, err = setAsideEditsOf(reopened, config, taskHeads(t, reopened))
	if err != nil || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits once the text changed again = %#v, %v; want the overridden description", edits, err)
	}

	// More settled parked tips than the bound do not retire this one. The
	// checkpoint itself stands in for them: it holds no edit of its own.
	checkpoint := syncGit(t, first.Root, "rev-parse", edit.Task.Head+"^")
	for index := 1; index <= maxParkedRefsPerTask+1; index++ {
		syncGit(t, first.Root, "update-ref", fmt.Sprintf("%s%s/%d", reconciledRefPrefix, task.ID, index), checkpoint)
	}
	if _, err := reopened.PruneParkedRefs(ctx, config); err != nil {
		t.Fatal(err)
	}
	if names := parkedRefNames(t, first, task.ID); len(names) != maxParkedRefsPerTask+1 || !slices.Contains(names, parked) {
		t.Fatalf("parked refs after pruning = %v, want the oldest settled one retired and %s kept", names, parked)
	}
	edits, err = setAsideEditsOf(reopened, config, taskHeads(t, reopened))
	if err != nil || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits after pruning = %#v, %v; want the overridden description", edits, err)
	}

	// Dismissing it is the way it goes.
	shown := edits[task.ID][0]
	if err := reopened.DismissSetAside(ctx, config, task.ID, shown.ParkedRef, shown.Parked); err != nil {
		t.Fatal(err)
	}
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits after dismissal = %#v, %v; want none", edits, err)
	}
}

// Every other edit the parked tip holds was carried by the replay with nothing
// overriding it, and stays settled: here a title this clone set on the
// checkpoint before the overridden description. A parked tip whose replay
// overrode nothing this clone wrote reports nothing at all.
func TestSetAsideEditsSettlesWhatTheReplayCarriedOntoALocalCheckpoint(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Partly contested")
	overrideOnLocalCheckpoint(t, first, second, config, task.ID, "Our text", "Their text", func() {
		updateSyncTask(t, first, config, task.ID, "Our title")
	})
	if got := currentSnapshot(t, first, config, task.ID).State.Task.Title; got != "Our title" {
		t.Fatalf("title = %q, want this clone's, which nothing overrode", got)
	}
	edits, err := setAsideEditsOf(first, config, taskHeads(t, first))
	if err != nil {
		t.Fatal(err)
	}
	if len(edits[task.ID]) != 1 || edits[task.ID][0].Operations[0].Field != "description" {
		t.Fatalf("set-aside edits = %#v, want the description alone", edits)
	}

	// The same shape with the description left alone on this clone: origin's
	// text is applied with no conflict, and the parked tip settles.
	other := sharedSyncTask(t, first, second, config, "Uncontested")
	compactLocally(t, first, config, other.ID)
	updateSyncTask(t, first, config, other.ID, "Our other title")
	setSyncTaskDescription(t, second, config, other.ID, "Their other text")
	if result, err := second.Sync(context.Background(), config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	if result, err := first.Sync(context.Background(), config); err != nil {
		t.Fatalf("first Sync() error = %v; result = %#v", err, result)
	}
	// A clean replay parks nothing; park the pre-sync tip by hand, as an
	// override would have, to check the verdict alone.
	history := currentSnapshot(t, first, config, other.ID)
	syncGit(t, first.Root, "update-ref", reconciledRefPrefix+other.ID+"/0", history.Head+"^")
	edits, err = setAsideEditsOf(first, config, taskHeads(t, first))
	if err != nil {
		t.Fatal(err)
	}
	if len(edits[other.ID]) != 0 {
		t.Fatalf("set-aside edits = %#v, want none on %s", edits, other.ID)
	}
}

// A dependency origin added to the older copy, replayed onto this clone's
// checkpoint, that closes a cycle with a dependency this clone added to another
// task, is applied as origin's description is: origin wins, the pre-sync tip
// is parked, and the conflict is reported. But it overrides nothing of this
// task: the path it closes runs through the other task's dependency, which is
// kept, and this task's own edits are all in its history with nothing written
// over them. So nothing is set aside, as nothing is when an ordinary sync
// publishes the same two dependencies.
func TestSetAsideEditsReportsNothingForADependencyCycleOnALocalCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Compacted")
	other := sharedSyncTask(t, first, second, config, "Other")
	compactLocally(t, first, config, task.ID)
	updateSyncTask(t, first, config, task.ID, "Our title")
	dependSyncTask(t, first, config, other.ID, task.ID)
	dependSyncTask(t, second, config, task.ID, other.ID)
	if result, err := second.Sync(ctx, config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	result, err := first.Sync(ctx, config)
	if core.CategoryOf(err) != core.CategoryConflict || len(result.Fetch.Conflicts) != 1 ||
		result.Fetch.Conflicts[0].Type != core.ConflictDependencyCycle {
		t.Fatalf("first Sync() = %v, %#v; want the one dependency cycle", err, result.Fetch.Conflicts)
	}
	if names := parkedRefNames(t, first, task.ID); len(names) != 1 {
		t.Fatalf("parked refs = %v, want the pre-sync tip", names)
	}
	snapshot := currentSnapshot(t, first, config, task.ID)
	if snapshot.State.Task.Title != "Our title" || !slices.Equal(snapshot.State.Task.Dependencies, []string{other.ID}) {
		t.Fatalf("task = %q %v, want this clone's title and origin's dependency", snapshot.State.Task.Title, snapshot.State.Task.Dependencies)
	}
	if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits = %#v, %v; want none", edits, err)
	}
}

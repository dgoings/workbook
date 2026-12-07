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
// as an ordinary reconcile reports the edit it leaves out, and the replay
// records where it overrode it beside the parked ref. A later edit of the
// description does not settle it, and while it is reported it is never
// retired automatically, however many parked tips the task has. Copying the
// text back settles it for good: the set-aside point is known, so a change
// after the copy does not bring it back.
func TestSetAsideEditsReportsADescriptionOverriddenOnALocalCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Contested after compaction")
	edit := overrideOnLocalCheckpoint(t, first, second, config, task.ID, "Our text", "Their text", nil)

	parked := reconciledRefPrefix + task.ID + "/0"
	overriding := refValue(t, first, overriddenRefName(parked))
	if parent := syncGit(t, first.Root, "rev-parse", overriding+"^"); parent != edit.Task.Head {
		t.Fatalf("the override is recorded at %s, whose parent is %s, want the commit on alice's edit %s", overriding, parent, edit.Task.Head)
	}
	if got := currentSnapshotAt(t, first, config, task.ID, overriding).State.Task.Description; got != "Their text" {
		t.Fatalf("the recorded override holds %q, want origin's text", got)
	}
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

	// The next synchronization, and a later edit of the description by
	// anybody, change nothing about it.
	if result, err := reopened.Sync(ctx, config); err != nil {
		t.Fatalf("Sync() error = %v; result = %#v", err, result)
	}
	describeSyncTask(t, reopened, config, "sam@client.example", task.ID, "A third text")
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits[task.ID]) != 1 ||
		edits[task.ID][0].Operations[0].Value != "Our text" {
		t.Fatalf("set-aside edits after another Sync() and edit = %#v, %v; want the overridden description", edits, err)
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
	names := parkedRefNames(t, first, task.ID)
	if !slices.Contains(names, parked) || !slices.Contains(names, overriddenRefName(parked)) ||
		slices.Contains(names, reconciledRefPrefix+task.ID+"/1") {
		t.Fatalf("parked refs after pruning = %v, want the oldest settled one retired and %s kept with its record", names, parked)
	}
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits after pruning = %#v, %v; want the overridden description", edits, err)
	}

	// Copying the text back settles it, and changing it again afterwards
	// does not bring it back. The settled tip is then retired with its
	// record, being past the bound.
	describeSyncTask(t, reopened, config, "alice@client.example", task.ID, "Our text")
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits after the text was copied back = %#v, %v; want none", edits, err)
	}
	describeSyncTask(t, reopened, config, "sam@client.example", task.ID, "Their text")
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits once the text changed again = %#v, %v; want none", edits, err)
	}
	if names := parkedRefNames(t, first, task.ID); slices.Contains(names, parked) || slices.Contains(names, overriddenRefName(parked)) {
		t.Fatalf("parked refs once it settled = %v, want %s and its record retired", names, parked)
	}
}

// A description edited here and compacted before it was published is held by
// the checkpoint alone. Origin's text overriding it is reported the same way,
// as the description the checkpoint holds, whether or not anything was edited
// after the checkpoint, and dismissing it removes the parked ref and its
// record together.
func TestSetAsideEditsReportsADescriptionCompactedBeforeOriginOverrodeIt(t *testing.T) {
	t.Parallel()
	for _, laterTitle := range []bool{false, true} {
		t.Run(fmt.Sprintf("later title %v", laterTitle), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			first, second, config := syncRepositories(t)
			task := sharedSyncTask(t, first, second, config, "Compacted with an edit")
			setSyncTaskDescription(t, first, config, task.ID, "Base text")
			if result, err := first.Sync(ctx, config); err != nil {
				t.Fatalf("first Sync() error = %v; result = %#v", err, result)
			}
			if result, err := second.Sync(ctx, config); err != nil {
				t.Fatalf("second Sync() error = %v; result = %#v", err, result)
			}
			setSyncTaskDescription(t, first, config, task.ID, "Our text")
			compacted := compactLocally(t, first, config, task.ID)
			if laterTitle {
				updateSyncTask(t, first, config, task.ID, "Our title")
			}
			setSyncTaskDescription(t, second, config, task.ID, "Their text")
			if result, err := second.Sync(ctx, config); err != nil {
				t.Fatalf("second Sync() error = %v; result = %#v", err, result)
			}
			result, err := first.Sync(ctx, config)
			if core.CategoryOf(err) != core.CategoryConflict || len(result.Fetch.Conflicts) != 1 {
				t.Fatalf("first Sync() = %v, %#v; want the one description conflict", err, result.Fetch.Conflicts)
			}
			snapshot := currentSnapshot(t, first, config, task.ID)
			if snapshot.State.Task.Description != "Their text" {
				t.Fatalf("description = %q, want origin's", snapshot.State.Task.Description)
			}
			if laterTitle && snapshot.State.Task.Title != "Our title" {
				t.Fatalf("title = %q, want this clone's", snapshot.State.Task.Title)
			}

			edits, err := setAsideEditsOf(first, config, taskHeads(t, first))
			if err != nil {
				t.Fatal(err)
			}
			if len(edits) != 1 || len(edits[task.ID]) != 1 {
				t.Fatalf("set-aside edits = %#v, want one, on %s", edits, task.ID)
			}
			got := edits[task.ID][0]
			if got.Commit != compacted.checkpoint.Head || len(got.Operations) != 1 ||
				got.Operations[0].Type != core.OperationFieldSet || got.Operations[0].Field != "description" ||
				got.Operations[0].Value != "Our text" {
				t.Fatalf("set-aside edit = %#v, want the checkpoint %s's description", got, compacted.checkpoint.Head)
			}

			if err := first.DismissSetAside(ctx, config, task.ID, got.ParkedRef, got.Parked); err != nil {
				t.Fatal(err)
			}
			if names := parkedRefNames(t, first, task.ID); len(names) != 0 {
				t.Fatalf("refs after dismissal = %v, want none", names)
			}
			if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits) != 0 {
				t.Fatalf("set-aside edits after dismissal = %#v, %v; want none", edits, err)
			}
		})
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
	setSyncTaskDescription(t, first, config, task.ID, "Mine, carried")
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
		t.Fatalf("parked refs = %v, want the pre-sync tip and no record of an override", names)
	}
	snapshot := currentSnapshot(t, first, config, task.ID)
	if snapshot.State.Task.Title != "Our title" || snapshot.State.Task.Description != "Mine, carried" ||
		!slices.Equal(snapshot.State.Task.Dependencies, []string{other.ID}) {
		t.Fatalf("task = %q %q %v, want this clone's title and description and origin's dependency",
			snapshot.State.Task.Title, snapshot.State.Task.Description, snapshot.State.Task.Dependencies)
	}
	if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits = %#v, %v; want none", edits, err)
	}

	// The description the replay carried stays settled when the same person
	// edits it again on purpose.
	setSyncTaskDescription(t, first, config, task.ID, "Mine, revised")
	if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits after a later edit = %#v, %v; want none", edits, err)
	}
}

// A later compaction drops every parked ref of the task, an overridden
// edit's included, and the record of the override goes with it.
func TestCompactionDropsTheRecordOfAnOverride(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Compacted again")
	overrideOnLocalCheckpoint(t, first, second, config, task.ID, "Our text", "Their text", nil)
	if names := parkedRefNames(t, first, task.ID); len(names) != 2 {
		t.Fatalf("parked refs = %v, want the parked tip and its record", names)
	}
	compactLocally(t, first, config, task.ID)
	if names := parkedRefNames(t, first, task.ID); len(names) != 0 {
		t.Fatalf("parked refs after compaction = %v, want none", names)
	}
}

// The record of an override sits under the parked namespace, and every reader
// added for parked refs treats it on purpose: the conflict the sync reports,
// which a watcher holds, names the parked ref and never the record, and it
// stops holding once the edit is dismissed; reset names only the parked ref as
// set-aside work, though it bundles and deletes both; and a record left
// without its parked ref keeps a new parked ref from reusing its name.
func TestTheRecordOfAnOverrideIsNeverTakenForAParkedEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Recorded")
	setSyncTaskDescription(t, first, config, task.ID, "Base text")
	if result, err := first.Sync(ctx, config); err != nil {
		t.Fatalf("first Sync() error = %v; result = %#v", err, result)
	}
	if result, err := second.Sync(ctx, config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	compactLocally(t, first, config, task.ID)
	setSyncTaskDescription(t, first, config, task.ID, "Our text")
	local := refValue(t, first, taskRefPrefix+task.ID)
	setSyncTaskDescription(t, second, config, task.ID, "Their text")
	if result, err := second.Sync(ctx, config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	result, err := first.Sync(ctx, config)
	if core.CategoryOf(err) != core.CategoryConflict || len(result.Fetch.Conflicts) != 1 {
		t.Fatalf("first Sync() = %v, %#v; want the one description conflict", err, result.Fetch.Conflicts)
	}
	parked := reconciledRefPrefix + task.ID + "/0"
	conflict := result.Fetch.Conflicts[0]
	if conflict.ParkedRef != parked || conflict.Parked != local {
		t.Fatalf("conflict names %s at %s, want %s at the pre-sync tip %s", conflict.ParkedRef, conflict.Parked, parked, local)
	}
	if holds, err := first.ParkedRefHolds(ctx, config, task.ID, conflict.ParkedRef, conflict.Parked); err != nil || !holds {
		t.Fatalf("ParkedRefHolds(the conflict's ref) = %v, %v; want true", holds, err)
	}
	record := overriddenRefName(parked)
	if holds, err := first.ParkedRefHolds(ctx, config, task.ID, record, refValue(t, first, record)); err != nil || holds {
		t.Fatalf("ParkedRefHolds(the record) = %v, %v; want false, it is no parked ref", holds, err)
	}

	plan, err := first.PlanLocalReset(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(plan.SetAside, parked) || slices.Contains(plan.SetAside, record) {
		t.Fatalf("reset's set-aside work = %v, want %s and not its record", plan.SetAside, parked)
	}
	bundled := false
	for _, ref := range plan.Refs {
		bundled = bundled || ref.Ref == record
	}
	if !bundled {
		t.Fatalf("reset's refs = %#v, want the record among those it bundles and deletes", plan.Refs)
	}

	if err := first.DismissSetAside(ctx, config, task.ID, parked, local); err != nil {
		t.Fatal(err)
	}
	if names := parkedRefNames(t, first, task.ID); len(names) != 0 {
		t.Fatalf("refs after dismissal = %v, want %s and %s both gone", names, parked, record)
	}
	if holds, err := first.ParkedRefHolds(ctx, config, task.ID, conflict.ParkedRef, conflict.Parked); err != nil || holds {
		t.Fatalf("ParkedRefHolds after dismissal = %v, %v; want false", holds, err)
	}

	// A record whose parked ref went by hand still takes its index.
	syncGit(t, first.Root, "update-ref", reconciledRefPrefix+task.ID+"/3"+overriddenRefSuffix, local)
	next, err := first.nextParkedRefIndexes(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if next[task.ID] != 4 {
		t.Fatalf("next parked index = %d, want 4, past the orphaned record", next[task.ID])
	}
	if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits with an orphaned record = %#v, %v; want none", edits, err)
	}
}

// Origin compacting the task again, and this clone adopting that compaction,
// moves the task off the history the override is on and lists the overridden
// operation among those it compacted. That settles nothing: the parked ref and
// its record stay, and the overridden text stays shown, until somebody copies
// it back or dismisses it.
func TestAnOverriddenEditOutlivesAdoptingOriginsLaterCompaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := sharedSyncTask(t, first, second, config, "Compacted twice")
	edit := overrideOnLocalCheckpoint(t, first, second, config, task.ID, "Our text", "Their text", nil)
	parked := reconciledRefPrefix + task.ID + "/0"
	if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits = %#v, %v; want the overridden description", edits, err)
	}
	if result, err := first.Sync(ctx, config); err != nil {
		t.Fatalf("first Sync() error = %v; result = %#v", err, result)
	}
	if result, err := second.Sync(ctx, config); err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, result)
	}
	publishCheckpoint(t, second, config, compactLocally(t, second, config, task.ID))

	result, err := first.Sync(ctx, config)
	if err != nil {
		t.Fatalf("first Sync() error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result.Fetch, task.ID, SyncAdopted)
	snapshot := currentSnapshot(t, first, config, task.ID)
	if snapshot.State.Task.Description != "Their text" {
		t.Fatalf("description = %q, want origin's", snapshot.State.Task.Description)
	}
	if _, isCheckpoint := snapshot.Operation.Checkpoint(); !isCheckpoint {
		t.Fatalf("task tip %s is not origin's checkpoint", snapshot.Head)
	}
	if names := parkedRefNames(t, first, task.ID); !slices.Equal(names, []string{parked, overriddenRefName(parked)}) {
		t.Fatalf("parked refs after adopting = %v, want %s and its record kept", names, parked)
	}

	reopened := openSyncCloneAt(t, first.Root)
	edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened))
	if err != nil {
		t.Fatal(err)
	}
	if len(edits[task.ID]) != 1 || edits[task.ID][0].Commit != edit.Task.Head || edits[task.ID][0].Operations[0].Value != "Our text" {
		t.Fatalf("set-aside edits after adopting = %#v, want alice's overridden description", edits)
	}
	// The handle that judged it on the old history answers the same.
	if edits, err := setAsideEditsOf(first, config, taskHeads(t, first)); err != nil || len(edits[task.ID]) != 1 {
		t.Fatalf("set-aside edits from the first handle = %#v, %v; want the overridden description", edits, err)
	}

	// Copying it back onto the new checkpoint settles it.
	describeSyncTask(t, reopened, config, "alice@client.example", task.ID, "Our text")
	if edits, err := setAsideEditsOf(reopened, config, taskHeads(t, reopened)); err != nil || len(edits) != 0 {
		t.Fatalf("set-aside edits after the text was copied back = %#v, %v; want none", edits, err)
	}
}

package gitstore

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testenv"
	"github.com/dgoings/workbook/internal/testrepo"
)

func TestFetchDiscoversAndFastForwardsTasksWithoutOverwritingLocalWork(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Shared task")

	publishTaskRefs(t, first)
	fetched, err := second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(new task) error = %v; result = %#v", err, fetched)
	}
	assertSyncOutcome(t, fetched, task.ID, SyncCreated)
	remoteTip := refValue(t, first, taskRefPrefix+task.ID)
	if got := refValue(t, second, taskRefPrefix+task.ID); got != remoteTip {
		t.Fatalf("created local tip = %q, want remote %q", got, remoteTip)
	}

	updateSyncTask(t, first, config, task.ID, "Remote update")
	publishTaskRefs(t, first)
	fetched, err = second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(update) error = %v; result = %#v", err, fetched)
	}
	assertSyncOutcome(t, fetched, task.ID, SyncFastForwarded)

	updateSyncTask(t, second, config, task.ID, "Local update")
	localTip := refValue(t, second, taskRefPrefix+task.ID)
	fetched, err = second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(local ahead) error = %v; result = %#v", err, fetched)
	}
	assertSyncOutcome(t, fetched, task.ID, SyncLocalAhead)
	if got := refValue(t, second, taskRefPrefix+task.ID); got != localTip {
		t.Fatalf("local-ahead fetch changed tip from %q to %q", localTip, got)
	}
}

func TestFetchReplaysDivergentLocalHistory(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Divergent task")
	publishTaskRefs(t, first)
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	updateSyncTask(t, first, config, task.ID, "Remote branch")
	setSyncTaskPriority(t, second, config, task.ID, core.PriorityHigh)
	publishTaskRefs(t, first)
	localTip := refValue(t, second, taskRefPrefix+task.ID)
	remoteTip := refValue(t, first, taskRefPrefix+task.ID)

	result, err := second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(diverged) error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result, task.ID, SyncReconciled)
	if len(result.Conflicts) != 0 {
		t.Fatalf("Fetch(diverged) conflicts = %#v, want none", result.Conflicts)
	}

	reconciled := refValue(t, second, taskRefPrefix+task.ID)
	if reconciled == localTip || reconciled == remoteTip {
		t.Fatalf("reconciled tip = %q, want a replayed commit distinct from %q and %q", reconciled, localTip, remoteTip)
	}
	if !mergeBaseIsAncestor(t, second.Root, remoteTip, reconciled) {
		t.Fatalf("reconciled tip %q is not a descendant of the fetched tip %q", reconciled, remoteTip)
	}
	if got := parentCount(t, second, reconciled); got != 1 {
		t.Fatalf("reconciled tip parent count = %d, want 1", got)
	}

	snapshot, err := second.ReadTaskHead(context.Background(), config, TaskHead{TaskID: task.ID, ObjectID: reconciled})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := snapshot.State.Task.Title, "Remote branch"; got != want {
		t.Fatalf("reconciled title = %q, want the fetched %q", got, want)
	}
	if got, want := snapshot.State.Task.Priority, core.PriorityHigh; got != want {
		t.Fatalf("reconciled priority = %q, want the replayed %q", got, want)
	}

	parked := reconciledRefPrefix + task.ID + "/0"
	if !refExists(t, second, parked) {
		t.Fatalf("fetch did not park the orphaned local tip at %s", parked)
	}
	if got := refValue(t, second, parked); got != localTip {
		t.Fatalf("parked ref = %q, want the orphaned local tip %q", got, localTip)
	}
	if got, want := refValue(t, second, remoteTaskRefPrefix+task.ID), remoteTip; got != want {
		t.Fatalf("tracking tip = %q, want remote tip %q", got, want)
	}
}

func TestFetchReportsDescriptionConflictAndStopsAtTheFetchedTip(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Described task")
	setSyncTaskDescription(t, first, config, task.ID, "Base text")
	publishTaskRefs(t, first)
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	setSyncTaskDescription(t, first, config, task.ID, "Their text")
	setSyncTaskDescription(t, second, config, task.ID, "Our text")
	publishTaskRefs(t, first)
	remoteTip := refValue(t, first, taskRefPrefix+task.ID)

	result, err := second.Fetch(context.Background(), config)
	if core.CategoryOf(err) != core.CategoryConflict {
		t.Fatalf("Fetch(description conflict) error = %v, want a conflict; result = %#v", err, result)
	}
	if core.ExitCode(err) != 8 {
		t.Fatalf("conflict exit code = %d, want 8", core.ExitCode(err))
	}
	assertSyncOutcome(t, result, task.ID, SyncConflicted)
	if len(result.Conflicts) != 1 {
		t.Fatalf("conflicts = %#v, want exactly one", result.Conflicts)
	}
	conflict := result.Conflicts[0]
	if conflict.TaskID != task.ID || conflict.Type != core.ConflictDescription || conflict.Description == nil {
		t.Fatalf("conflict = %#v, want a description conflict for %s", conflict, task.ID)
	}
	want := core.DescriptionConflict{Base: "Base text", Ours: "Our text", Theirs: "Their text"}
	if *conflict.Description != want {
		t.Fatalf("description conflict = %#v, want %#v", *conflict.Description, want)
	}
	if got := refValue(t, second, taskRefPrefix+task.ID); got != remoteTip {
		t.Fatalf("conflicted tip = %q, want the fetched tip %q", got, remoteTip)
	}
}

func TestFetchKeepsInvalidRemoteTipIsolated(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Corrupt task")
	publishTaskRefs(t, first)
	badTree := syncGit(t, first.Root, "mktree")
	badCommit := syncGit(t, first.Root, "commit-tree", badTree, "-m", "invalid Workbook task")
	syncGit(t, first.Root, "push", "--force", "origin", badCommit+":"+taskRefPrefix+task.ID)

	result, err := second.Fetch(context.Background(), config)
	if err == nil {
		t.Fatalf("Fetch(invalid) error = nil; result = %#v", result)
	}
	assertSyncOutcome(t, result, task.ID, SyncInvalid)
	if refExists(t, second, taskRefPrefix+task.ID) {
		t.Fatalf("invalid remote task reached canonical ref %s", taskRefPrefix+task.ID)
	}
	if !refExists(t, second, remoteTaskRefPrefix+task.ID) {
		t.Fatalf("invalid remote task was not retained in isolated tracking ref")
	}
}

// Anyone with push access can write an arbitrary name under origin's task
// namespace, deliberately or by accident. One stray ref there must not deny
// fetch, push, and sync to every clone, so it is skipped and reported by the
// name it holds on origin, which is where a user would act on it.
//
// A second project's key is unrecognized for the same reason and is not junk at
// all, so every phase reports it as a name another Workbook could own.
func TestSyncToleratesUnrecognizedRefUnderOriginTaskNamespace(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	shared := createSyncTask(t, first, config, "Shared task")
	publishTaskRefs(t, first)
	syncGit(t, first.Root, "push", "origin", "HEAD:"+taskRefPrefix+"EVIL")
	syncGit(t, first.Root, "push", "origin", "HEAD:"+taskRefPrefix+"team/EVIL")
	syncGit(t, first.Root, "push", "origin", "HEAD:"+taskRefPrefix+foreignTaskID)
	wantIgnored := map[string]bool{
		taskRefPrefix + "EVIL":        false,
		taskRefPrefix + "team/EVIL":   false,
		taskRefPrefix + foreignTaskID: true,
	}

	local := createSyncTask(t, second, config, "Local task")
	result, err := second.Sync(context.Background(), config)
	if err != nil {
		t.Fatalf("Sync(foreign ref) error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result.Fetch, shared.ID, SyncCreated)
	assertSyncOutcome(t, result.Push, local.ID, SyncPublished)
	assertIgnoredRefs(t, result.Fetch, wantIgnored)
	if refExists(t, second, taskRefPrefix+"EVIL") {
		t.Fatalf("foreign ref reached canonical ref %s", taskRefPrefix+"EVIL")
	}
	if got, want := refValue(t, second, taskRefPrefix+shared.ID), refValue(t, first, taskRefPrefix+shared.ID); got != want {
		t.Fatalf("shared canonical tip = %q, want %q", got, want)
	}
	if got, want := remoteRefValue(t, second, taskRefPrefix+local.ID), refValue(t, second, taskRefPrefix+local.ID); got != want {
		t.Fatalf("published local tip = %q, want %q", got, want)
	}

	fetched, err := second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(foreign ref) error = %v; result = %#v", err, fetched)
	}
	assertIgnoredRefs(t, fetched, wantIgnored)

	// Push reads origin's namespace directly rather than the mirror, so it
	// needs the same tolerance to publish anything at all.
	pushed, err := second.Push(context.Background(), config)
	if err != nil {
		t.Fatalf("Push(foreign ref) error = %v; result = %#v", err, pushed)
	}
	assertIgnoredRefs(t, pushed, wantIgnored)

	// Removing the refs on origin clears both the report and the local mirror.
	syncGit(t, second.Root, "push", "origin", "--delete",
		taskRefPrefix+"EVIL", taskRefPrefix+"team/EVIL", taskRefPrefix+foreignTaskID)
	cleaned, err := second.Sync(context.Background(), config)
	if err != nil {
		t.Fatalf("Sync(pruned) error = %v; result = %#v", err, cleaned)
	}
	if len(cleaned.Fetch.Ignored) != 0 {
		t.Fatalf("ignored refs after pruning = %#v, want none", cleaned.Fetch.Ignored)
	}
	if refExists(t, second, remoteTaskRefPrefix+"EVIL") {
		t.Fatalf("pruned foreign ref survived in the tracking namespace")
	}
}

// assertIgnoredRefs requires exactly the named refs, each reported under the
// namespace it occupies on origin, each carrying a reason a user can act on,
// and each classified by whether another Workbook could own the name.
func assertIgnoredRefs(t *testing.T, result SyncResult, want map[string]bool) {
	t.Helper()
	got := make(map[string]bool, len(result.Ignored))
	for _, ignored := range result.Ignored {
		if !strings.HasPrefix(ignored.Ref, taskRefPrefix) {
			t.Fatalf("ignored ref = %q, want it named under %q as origin holds it", ignored.Ref, taskRefPrefix)
		}
		if strings.TrimSpace(ignored.Reason) == "" {
			t.Fatalf("ignored ref %q has no reason", ignored.Ref)
		}
		got[ignored.Ref] = ignored.PlausibleTask
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ignored refs = %#v, want %#v", got, want)
	}
}

// A ref whose name is recognized but whose object is malformed is already
// isolated per task. The sync it belongs to must still publish every canonical
// tip that validated, for the same reason a stray name must not stop one.
func TestSyncPublishesValidTasksWhenAnotherTrackingTipIsInvalid(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	valid := createSyncTask(t, first, config, "Valid task")
	invalid := createSyncTask(t, first, config, "Invalid task")
	publishTaskRefs(t, first)
	badTree := syncGit(t, first.Root, "mktree")
	badCommit := syncGit(t, first.Root, "commit-tree", badTree, "-m", "invalid Workbook task")
	syncGit(t, first.Root, "push", "--force", "origin", badCommit+":"+taskRefPrefix+invalid.ID)

	local := createSyncTask(t, second, config, "Local task")
	result, err := second.Sync(context.Background(), config)
	if got, want := core.CategoryOf(err), core.CategoryCorruptData; got != want {
		t.Fatalf("Sync(invalid tracking tip) category = %q, want %q; result = %#v; error = %v", got, want, result, err)
	}
	assertSyncOutcome(t, result.Fetch, invalid.ID, SyncInvalid)
	assertSyncOutcome(t, result.Fetch, valid.ID, SyncCreated)
	if result.Push.Status != SyncPhaseCompleted {
		t.Fatalf("push status = %q, want %q; result = %#v", result.Push.Status, SyncPhaseCompleted, result)
	}
	assertSyncOutcome(t, result.Push, local.ID, SyncPublished)
	if got, want := remoteRefValue(t, second, taskRefPrefix+local.ID), refValue(t, second, taskRefPrefix+local.ID); got != want {
		t.Fatalf("published local tip = %q, want %q", got, want)
	}
}

func TestFetchReconcilesValidRemoteTipWhenAnotherTrackingTipIsInvalid(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	valid := createSyncTask(t, first, config, "Valid task")
	invalid := createSyncTask(t, first, config, "Invalid task")
	publishTaskRefs(t, first)

	badTree := syncGit(t, first.Root, "mktree")
	badCommit := syncGit(t, first.Root, "commit-tree", badTree, "-m", "invalid Workbook task")
	syncGit(t, first.Root, "push", "--force", "origin", badCommit+":"+taskRefPrefix+invalid.ID)

	result, err := second.Fetch(context.Background(), config)
	if err == nil {
		t.Fatalf("Fetch(mixed validity) error = nil; result = %#v", result)
	}
	assertSyncOutcome(t, result, invalid.ID, SyncInvalid)
	assertSyncOutcome(t, result, valid.ID, SyncCreated)
	if got, want := refValue(t, second, taskRefPrefix+valid.ID), refValue(t, first, taskRefPrefix+valid.ID); got != want {
		t.Fatalf("valid canonical tip = %q, want %q", got, want)
	}
	if refExists(t, second, taskRefPrefix+invalid.ID) {
		t.Fatalf("invalid remote task reached canonical ref %s", taskRefPrefix+invalid.ID)
	}
}

func TestFetchReconcilesValidRemoteTipWhenAnotherCanonicalTipIsInvalid(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	invalidLocal := createSyncTask(t, second, config, "Invalid local task")
	invalidHead := refValue(t, second, taskRefPrefix+invalidLocal.ID)
	blob := syncGitInput(t, second.Root, []byte("not a task commit"), "hash-object", "-w", "--stdin")
	syncGit(t, second.Root, "update-ref", taskRefPrefix+invalidLocal.ID, blob, invalidHead)

	validRemote := createSyncTask(t, first, config, "Valid remote task")
	publishTaskRefs(t, first)
	result, err := second.Fetch(context.Background(), config)
	if got, want := core.CategoryOf(err), core.CategoryCorruptData; got != want {
		t.Fatalf("Fetch(mixed local validity) category = %q, want %q; result = %#v; error = %v", got, want, result, err)
	}
	assertSyncOutcome(t, result, invalidLocal.ID, SyncInvalid)
	assertSyncOutcome(t, result, validRemote.ID, SyncCreated)
	if got, want := refValue(t, second, taskRefPrefix+validRemote.ID), refValue(t, first, taskRefPrefix+validRemote.ID); got != want {
		t.Fatalf("valid canonical tip = %q, want %q", got, want)
	}
	if got := refValue(t, second, taskRefPrefix+invalidLocal.ID); got != blob {
		t.Fatalf("invalid canonical tip = %q, want unchanged %q", got, blob)
	}
}

func TestFetchIsolatesGenerationMismatchAndReconcilesUnrelatedRemoteTip(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	generationTask := createSyncTask(t, first, config, "Original generation")
	publishTaskRefs(t, first)
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	localHead := refValue(t, second, taskRefPrefix+generationTask.ID)

	updateSyncTask(t, first, config, generationTask.ID, "Changed generation")
	updated, err := first.Get(context.Background(), config, generationTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	pack := updated.Operation
	state := updated.State
	pack.HistoryGeneration = "01K0M6B8A4FTT8C39MXXYTW7D9"
	state.History.Generation = pack.HistoryGeneration
	tree := syncGitInput(
		t,
		first.Root,
		[]byte(
			"100644 blob "+writeDocumentBlob(t, first, pack)+"\toperation.json\n"+
				"100644 blob "+writeDocumentBlob(t, first, state)+"\tstate.json\n",
		),
		"mktree",
	)
	parent := syncGit(t, first.Root, "rev-parse", updated.Head+"^")
	mismatched := syncGit(t, first.Root, "commit-tree", tree, "-p", parent, "-m", "change generation")
	syncGit(t, first.Root, "update-ref", taskRefPrefix+generationTask.ID, mismatched, updated.Head)

	validRemote := createSyncTask(t, first, config, "Unrelated valid task")
	publishTaskRefs(t, first)
	result, err := second.Fetch(context.Background(), config)
	if got, want := core.CategoryOf(err), core.CategoryCorruptData; got != want {
		t.Fatalf("Fetch(generation mismatch) category = %q, want %q; result = %#v; error = %v", got, want, result, err)
	}
	assertSyncOutcome(t, result, generationTask.ID, SyncInvalid)
	assertSyncOutcome(t, result, validRemote.ID, SyncCreated)
	if got := refValue(t, second, taskRefPrefix+generationTask.ID); got != localHead {
		t.Fatalf("generation-mismatched canonical tip = %q, want unchanged %q", got, localHead)
	}
	if got, want := refValue(t, second, taskRefPrefix+validRemote.ID), refValue(t, first, taskRefPrefix+validRemote.ID); got != want {
		t.Fatalf("unrelated canonical tip = %q, want %q", got, want)
	}
}

func TestFetchFreshCheckoutUsesCompleteTwentyOperationTip(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Revision 01")
	for revision := 2; revision <= 20; revision++ {
		updateSyncTask(t, first, config, task.ID, fmt.Sprintf("Revision %02d", revision))
	}
	want, err := first.Get(context.Background(), config, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want.State.LogicalClock != 20 {
		t.Fatalf("source logical clock = %d, want 20", want.State.LogicalClock)
	}
	publishTaskRefs(t, first)

	result, err := second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(fresh 20-operation tip) error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result, task.ID, SyncCreated)
	got, err := second.Get(context.Background(), config, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.State.LogicalClock != 20 || got.State.Task.Title != "Revision 20" {
		t.Fatalf("fresh fetched tip = %#v, want head %q at revision 20", got, want.Head)
	}
}

func TestFetchLeavesCanonicalRefsUnchangedWhenTransactionLosesCASRace(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Shared task")
	publishTaskRefs(t, first)
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	updateSyncTask(t, first, config, task.ID, "Remote update")
	publishTaskRefs(t, first)
	advanced := false
	second.commandObserver = func(args []string) {
		if advanced || !commandHasPrefix(args, "update-ref", "--no-deref", "--create-reflog", "-m", "workbook: fetch origin", "--stdin") {
			return
		}
		advanced = true
		updateSyncTask(t, second, config, task.ID, "Concurrent local update")
	}

	result, err := second.Fetch(context.Background(), config)
	if got, want := core.CategoryOf(err), core.CategoryStaleWrite; got != want {
		t.Fatalf("Fetch(CAS race) category = %q, want %q; result = %#v; error = %v", got, want, result, err)
	}
	if result.Status != SyncPhaseFailed {
		t.Fatalf("Fetch(CAS race) status = %q, want failed", result.Status)
	}
	if !advanced {
		t.Fatal("Fetch() did not attempt the canonical transaction")
	}
	for _, outcome := range result.Tasks {
		if outcome.TaskID == task.ID &&
			(outcome.Status == SyncCreated || outcome.Status == SyncFastForwarded) {
			t.Fatalf("Fetch(CAS race) reported unapplied success outcome %#v", outcome)
		}
	}
	if got := refValue(t, second, taskRefPrefix+task.ID); got == refValue(t, first, taskRefPrefix+task.ID) {
		t.Fatalf("CAS-raced canonical ref adopted remote tip %q", got)
	}
}

func TestFetchAcceptsUpdateWhoseCheckpointDoesNotMatchItsOperation(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Original title")
	publishTaskRefs(t, first)
	updateSyncTask(t, first, config, task.ID, "Operation title")

	valid, err := first.Get(context.Background(), config, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	parent := syncGit(t, first.Root, "rev-parse", valid.Head+"^")
	state := valid.State
	state.Task.Title = "Mismatched state title"
	operationBlob := syncGit(t, first.Root, "rev-parse", valid.Head+":operation.json")
	stateBlob := writeDocumentBlob(t, first, state)
	tree := syncGitInput(
		t,
		first.Root,
		[]byte("100644 blob "+operationBlob+"\toperation.json\n100644 blob "+stateBlob+"\tstate.json\n"),
		"mktree",
	)
	invalid := syncGit(t, first.Root, "commit-tree", tree, "-p", parent, "-m", "mismatched checkpoint")
	syncGit(t, first.Root, "push", "--force", "origin", invalid+":"+taskRefPrefix+task.ID)

	result, err := second.Fetch(context.Background(), config)
	if err != nil {
		t.Fatalf("Fetch(mismatched checkpoint) error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result, task.ID, SyncCreated)
	got, err := second.Get(context.Background(), config, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != invalid || got.State.Task.Title != state.Task.Title {
		t.Fatalf("Fetch() snapshot = %#v, want mismatched tip %q", got, invalid)
	}
}

// A fetch that delivers a ledger update and a task minted under the key that
// update introduces has to accept the task. The configuration ref is fetched
// and applied before task refs are classified, and the classification uses the
// key set as of that update — so one `workbook fetch` is enough, and a clone
// never has to fetch twice to see a teammate's new subproject.
func TestFetchAcceptsTasksUnderAKeyTheSameFetchIntroduces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)

	writeConfig(t, first, config,
		core.ConfigOperation{Type: core.ConfigKeyAdd, Key: "NEW"},
		core.ConfigOperation{Type: core.ConfigKeyCurrent, Key: "NEW"})
	keys, err := first.LoadVocabularyState(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	service := syncService(first, config)
	service.Keys = keys.Keys
	created, err := service.CreateMutation(ctx, core.CreateInput{Title: "Second key task"})
	if err != nil {
		t.Fatalf("CreateMutation() error = %v", err)
	}
	if !strings.HasPrefix(created.Task.ID, "NEW-") {
		t.Fatalf("task ID = %q, want the current key NEW", created.Task.ID)
	}

	// One publication carries the ledger and the task ref together, which is
	// the arrangement this test exists to hold: Push publishes the
	// configuration before the task refs whose keys it explains.
	if _, err := first.Push(ctx, config); err != nil {
		t.Fatalf("Push() error = %v", err)
	}

	// The clone does its own work before fetching, which is not scene-setting:
	// writing a task reads this clone's key set, so by the time the fetch runs,
	// the set the clone opened with is memoized. That is the state every
	// inline-synchronizing mutation reaches the fetch in, and the state the
	// fetch has to reload out of before it classifies a single ref.
	local := createSyncTask(t, second, config, "Local task")
	if !strings.HasPrefix(local.ID, config.Key+"-") {
		t.Fatalf("local task ID = %q, want the founding key %s", local.ID, config.Key)
	}

	fetched, err := second.Fetch(ctx, config)
	if err != nil {
		t.Fatalf("Fetch() error = %v; result = %#v", err, fetched)
	}
	assertSyncOutcome(t, fetched, created.Task.ID, SyncCreated)
	if len(fetched.Ignored) != 0 {
		t.Fatalf("Fetch() ignored = %#v, want none: the key arrived in the same fetch", fetched.Ignored)
	}
	if !refExists(t, second, taskRefPrefix+created.Task.ID) {
		t.Fatalf("%s was not created locally", taskRefPrefix+created.Task.ID)
	}
}

// The ledger can also move without the handle that classifies refs against it
// ever hearing: another handle on the same repository — a second command, or
// the watcher beside an ordinary one — fetches it, and the next fetch through
// the first handle finds the local ledger already equal to origin's. The
// configuration stage then has nothing to do and drops nothing, so a long-lived
// handle would classify a teammate's new key against the set it opened with for
// as long as it lived. This is the case the explicit reload exists for, and the
// only one no other code path covers.
func TestFetchReloadsTheKeySetWhenTheLedgerMovedOutOfBand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)

	writeConfig(t, first, config,
		core.ConfigOperation{Type: core.ConfigKeyAdd, Key: "NEW"},
		core.ConfigOperation{Type: core.ConfigKeyCurrent, Key: "NEW"})
	if _, err := first.Push(ctx, config); err != nil {
		t.Fatalf("Push(ledger) error = %v", err)
	}

	// The handle under test warms its key set on the way past, which is what
	// any handle that has written or listed anything has done.
	local := createSyncTask(t, second, config, "Local task")
	if !strings.HasPrefix(local.ID, config.Key+"-") {
		t.Fatalf("local task ID = %q, want the founding key %s", local.ID, config.Key)
	}

	// A second handle on the same repository moves the local ledger. Nothing
	// tells the first handle: its memo is another object's field.
	other, err := Open(ctx, second.Root)
	if err != nil {
		t.Fatal(err)
	}
	if adopted, err := other.Fetch(ctx, config); err != nil {
		t.Fatalf("Fetch(second handle) error = %v; result = %#v", err, adopted)
	}

	keys, err := first.LoadVocabularyState(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	service := syncService(first, config)
	service.Keys = keys.Keys
	created, err := service.CreateMutation(ctx, core.CreateInput{Title: "Second key task"})
	if err != nil {
		t.Fatalf("CreateMutation() error = %v", err)
	}
	if !strings.HasPrefix(created.Task.ID, "NEW-") {
		t.Fatalf("task ID = %q, want the current key NEW", created.Task.ID)
	}
	if _, err := first.Push(ctx, config); err != nil {
		t.Fatalf("Push(task) error = %v", err)
	}

	fetched, err := second.Fetch(ctx, config)
	if err != nil {
		t.Fatalf("Fetch() error = %v; result = %#v", err, fetched)
	}
	if fetched.Config != nil && fetched.Config.Moved {
		t.Fatalf("Fetch() config = %#v, want a stage that moved nothing: a stage that moves the ledger "+
			"drops the memo by itself, which is not the case under test", fetched.Config)
	}
	assertSyncOutcome(t, fetched, created.Task.ID, SyncCreated)
	if len(fetched.Ignored) != 0 {
		t.Fatalf("Fetch() ignored = %#v, want none: this handle's key set is stale, not wrong", fetched.Ignored)
	}
	if !refExists(t, second, taskRefPrefix+created.Task.ID) {
		t.Fatalf("%s was not created locally", taskRefPrefix+created.Task.ID)
	}
}

// And the negative, which is what keeps the reload above from being an
// indiscriminate welcome: a ref under a key origin's ledger never added is
// still ignored, still flagged as possibly another Workbook's history, and
// reported with the key this project does not have.
//
// What it is not reported with is advice to add that key. Every reachable case
// of such a ref is a ref from another project identity, and its documents name
// that project — which the tip check refuses whatever this project's key set
// says — so `workbook key add` would not make it readable.
func TestFetchReportsTheKeyAnIgnoredRefCarries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Adoptable")
	head := refValue(t, first, taskRefPrefix+task.ID)
	foreign := "OTHER-" + strings.TrimPrefix(task.ID, config.Key+"-")
	syncGit(t, first.Root, "update-ref", taskRefPrefix+foreign, head)
	publishTaskRefs(t, first)

	fetched, err := second.Fetch(ctx, config)
	if err != nil {
		t.Fatalf("Fetch() error = %v; result = %#v", err, fetched)
	}
	for _, ignored := range fetched.Ignored {
		if ignored.Ref != taskRefPrefix+foreign {
			continue
		}
		if !ignored.PlausibleTask {
			t.Errorf("plausibleTask = false, want true")
		}
		if !strings.Contains(ignored.Reason, `project key "OTHER", which this project does not have`) {
			t.Errorf("reason = %q, want it to name the key this project does not have", ignored.Reason)
		}
		return
	}
	t.Fatalf("Fetch() ignored = %#v, want an entry for %s", fetched.Ignored, foreign)
}

// A ref under a key this project *does* have, whose documents name another
// project, is the other half of the same situation — and it is not this
// project's corruption. Somebody added the key a stranger's tasks are minted
// under, by mistake or hoping to adopt them, and from then on every fetch met a
// tracking tip whose documents name a project this clone is not.
//
// Reporting that as a failed validation made the mistake permanent: the fetch
// exited nonzero on every synchronization forever, and `key retire` did not
// undo it, because a retired key is still one of this project's keys and its
// refs are still read. Classifying it here, at the boundary where a fetched
// name enters, is what makes the retirement a real inverse of the addition.
//
// The local canonical namespace is not given the same treatment, and must not
// be: only this tool writes it, so documents naming another project there are
// corruption rather than somebody else's history.
func TestFetchIgnoresAFetchedRefWhoseDocumentsNameAnotherProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)

	// The mistaken addition: this project takes QQ as one of its own keys, so
	// the listing below recognizes the stranger's ref as a name to read.
	writeConfig(t, second, config, core.ConfigOperation{Type: core.ConfigKeyAdd, Key: "QQ"})
	foreignID := publishForeignProjectTask(t, first, "QQ")

	// A task of this project's own, so the run has real work beside the ref it
	// has to step over.
	own := createSyncTask(t, first, config, "Our own task")
	publishTaskRefs(t, first)

	fetched, err := second.Fetch(ctx, config)
	if err != nil {
		t.Fatalf("Fetch() error = %v; result = %#v", err, fetched)
	}
	assertSyncOutcome(t, fetched, own.ID, SyncCreated)
	assertForeignProjectIgnored(t, fetched, foreignID, config.ProjectID)
	if refExists(t, second, taskRefPrefix+foreignID) {
		t.Fatalf("another project's ref reached the canonical namespace at %s", taskRefPrefix+foreignID)
	}
	for _, outcome := range fetched.Tasks {
		if outcome.TaskID == foreignID {
			t.Fatalf("Fetch() reported %s as a task outcome (%s): it is an ignored ref, not a task of this project's",
				foreignID, outcome.Status)
		}
	}

	// And retiring the key that let the ref in leaves the fetch exactly as
	// tolerant, which is the whole point: a retired key is still this
	// project's, so its refs are still read, and the classification cannot
	// depend on the key's state.
	writeConfig(t, second, config, core.ConfigOperation{Type: core.ConfigKeyRetire, Key: "QQ"})
	retired, err := second.Fetch(ctx, config)
	if err != nil {
		t.Fatalf("Fetch() after key.retire error = %v; result = %#v", err, retired)
	}
	assertForeignProjectIgnored(t, retired, foreignID, config.ProjectID)

	// The asymmetry, asserted rather than assumed: the same tip in the local
	// canonical namespace is still a refusal. Nothing but this tool writes
	// there, so documents naming another project are not a stranger's push but
	// a repository somebody has to repair.
	syncGit(t, second.Root, "update-ref", taskRefPrefix+foreignID,
		refValue(t, second, remoteTaskRefPrefix+foreignID))
	planted, err := second.Fetch(ctx, config)
	if err == nil {
		t.Fatalf("Fetch() with another project's documents at a canonical ref error = nil; result = %#v", planted)
	}
	assertSyncOutcome(t, planted, foreignID, SyncInvalid)
}

// And the boundary of that tolerance: a tip whose two documents name two
// different projects is not another project's ref, because no project writes
// that pair. One document names this project and the other does not, so any
// report saying "the ref belongs to project X" would be false of one of them.
// It stays a fetched ref that failed validation, which is what it was before
// the foreign-project classification existed.
func TestFetchKeepsATipWhoseDocumentsDisagreeAboutTheProjectInvalid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Documents that disagree")
	head := refValue(t, first, taskRefPrefix+task.ID)

	// The state document is rewritten to name another project; the operation
	// beside it still names this one.
	snapshot, err := first.ReadTaskHead(ctx, config, TaskHead{TaskID: task.ID, ObjectID: head})
	if err != nil {
		t.Fatalf("ReadTaskHead() error = %v", err)
	}
	const otherProjectID = "01K0M6B8A4FTT8C39MXXYTW7C1"
	if config.ProjectID == otherProjectID {
		t.Fatalf("fixture project ID collided with the literal this test rewrites to")
	}
	state := snapshot.State
	state.ProjectID = otherProjectID
	encoded, err := core.EncodeDocument(state)
	if err != nil {
		t.Fatalf("EncodeDocument() error = %v", err)
	}
	stateBlob := syncGitInput(t, first.Root, encoded, "hash-object", "-w", "--stdin")
	operationBlob := syncGit(t, first.Root, "rev-parse", head+":operation.json")
	tree := syncGitInput(t, first.Root, []byte(
		"100644 blob "+operationBlob+"\toperation.json\n"+
			"100644 blob "+stateBlob+"\tstate.json\n"), "mktree")
	// No parent, matching the root pack the operation document carries, so the
	// tip fails on its documents rather than on its topology.
	mixed := syncGitInput(t, first.Root, []byte("workbook: documents that disagree about the project"),
		"commit-tree", tree)
	syncGit(t, first.Root, "update-ref", taskRefPrefix+task.ID, mixed, head)
	syncGit(t, first.Root, "push", "--force", "origin", taskRefPrefix+task.ID+":"+taskRefPrefix+task.ID)

	result, err := second.Fetch(ctx, config)
	if err == nil {
		t.Fatalf("Fetch() error = nil, want the tracking ref refused; result = %#v", result)
	}
	if got := core.CategoryOf(err); got != core.CategoryCorruptData {
		t.Fatalf("Fetch() category = %q, want %q; error = %v", got, core.CategoryCorruptData, err)
	}
	assertSyncOutcome(t, result, task.ID, SyncInvalid)
	for _, ignored := range result.Ignored {
		if ignored.Ref == taskRefPrefix+task.ID {
			t.Fatalf("a tip whose documents disagree was reported as another project's ref: %#v", ignored)
		}
	}
	if refExists(t, second, taskRefPrefix+task.ID) {
		t.Fatalf("the refused tip reached the canonical namespace at %s", taskRefPrefix+task.ID)
	}
}

// publishForeignProjectTask builds a whole second Workbook project and pushes
// one of its task refs into the origin the named repository shares.
//
// A second project rather than edited bytes, because the case is about
// documents that name another project ID, and nothing short of another project
// writes those: a hand-built tree would prove the check fires without proving
// it fires on what a stranger's push actually delivers.
func publishForeignProjectTask(t *testing.T, beside *Repository, key string) string {
	t.Helper()
	ctx := context.Background()
	path := testrepo.New(t)
	syncGit(t, path, "branch", "-M", "main")
	stranger, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	strangerConfig, _, err := stranger.Init(ctx, key, core.CryptoULIDSource{})
	if err != nil {
		t.Fatal(err)
	}
	task := createSyncTask(t, stranger, strangerConfig, "Another project's task")
	origin := syncGit(t, beside.Root, "config", "remote.origin.url")
	syncGit(t, path, "push", "--quiet", origin, taskRefPrefix+task.ID+":"+taskRefPrefix+task.ID)
	return task.ID
}

// assertForeignProjectIgnored requires one ignored-ref entry for the named task
// whose reason says what is actually wrong with it — the project ID its
// documents carry, beside this project's — and which keeps the flag that stands
// between it and advice to delete real history.
func assertForeignProjectIgnored(t *testing.T, result SyncResult, taskID, projectID string) {
	t.Helper()
	for _, ignored := range result.Ignored {
		if ignored.Ref != taskRefPrefix+taskID {
			continue
		}
		if !ignored.PlausibleTask {
			t.Errorf("plausibleTask = false for %s, want true: it is another project's task ref", taskID)
		}
		for _, want := range []string{taskID, projectID} {
			if !strings.Contains(ignored.Reason, want) {
				t.Errorf("reason = %q, want it to name %q", ignored.Reason, want)
			}
		}
		if !strings.Contains(ignored.Reason, "project ID") {
			t.Errorf("reason = %q, want it to name the project-ID mismatch", ignored.Reason)
		}
		return
	}
	t.Fatalf("Fetch() ignored = %#v, want an entry for %s", result.Ignored, taskID)
}

func TestPushPublishesAllTaskRefsAndReportsUpToDate(t *testing.T) {
	t.Parallel()
	first, _, config := syncRepositories(t)
	firstTask := createSyncTask(t, first, config, "First task")
	secondTask := createSyncTask(t, first, config, "Second task")

	result, err := first.Push(context.Background(), config)
	if err != nil {
		t.Fatalf("Push() error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result, firstTask.ID, SyncPublished)
	assertSyncOutcome(t, result, secondTask.ID, SyncPublished)

	result, err = first.Push(context.Background(), config)
	if err != nil {
		t.Fatalf("Push(up-to-date) error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result, firstTask.ID, SyncUpToDate)
	assertSyncOutcome(t, result, secondTask.ID, SyncUpToDate)
}

func TestPushUsesOneBoundedPublication(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	for i := 0; i < 25; i++ {
		createSyncTask(t, repository, config, fmt.Sprintf("Task %02d", i))
	}

	var commands [][]string
	repository.commandObserver = func(args []string) {
		commands = append(commands, append([]string(nil), args...))
	}
	result, err := repository.Push(context.Background(), config)
	if err != nil {
		t.Fatalf("Push() error = %v; result = %#v", err, result)
	}
	if got := countCommand(commands, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", taskRefPrefix); got != 2 {
		t.Fatalf("canonical ref enumerations = %d, want planning plus final snapshot; commands = %v", got, commands)
	}
	// One batch reads the tips, and one reads the histories being published,
	// whatever their number, to refuse one that records an operation twice
	// (duplicatedOperations).
	if got := countCommand(commands, "cat-file", "--batch"); got != 2 {
		t.Fatalf("object batches = %d, want the tips and the published histories; commands = %v", got, commands)
	}
	// One listing answers all three questions Push has to ask origin: which
	// task tips it already holds, which project it is, and whether it has this
	// project's configuration ledger.
	if got := countCommand(commands, "ls-remote", "--refs", "origin", taskRefPrefix+"*", relicRefPrefix+"*", identityRef, configRef); got != 1 {
		t.Fatalf("wildcard remote probes = %d, want 1; commands = %v", got, commands)
	}
	// The only other listing is the one after the push: origin's identity ref
	// alone, which is how an edit accepted just as origin was marked as moved
	// is reported (strandedPublication). It is one listing however many tasks
	// the push carried.
	for _, command := range commands {
		if len(command) == 0 || command[0] != "ls-remote" {
			continue
		}
		wildcard := len(command) == 7 && command[3] == taskRefPrefix+"*" && command[4] == relicRefPrefix+"*" &&
			command[5] == identityRef && command[6] == configRef
		identityOnly := len(command) == 4 && command[3] == identityRef
		if !wildcard && !identityOnly {
			t.Fatalf("Push() ran a per-task remote probe: %v", command)
		}
	}
	if got := countCommand(commands, "ls-remote", "--refs", "origin", identityRef); got != 1 {
		t.Fatalf("identity listings after the push = %d, want 1; commands = %v", got, commands)
	}
	// Push learns origin's ledger head from that listing and its own from one
	// local enumeration. A project with no ledger publishes nothing, so this is
	// the whole cost the configuration stage adds to a push.
	if got := countCommand(commands, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", configRef, remoteConfigRef); got != 1 {
		t.Fatalf("configuration ref enumerations = %d, want 1; commands = %v", got, commands)
	}
	if got := countPushesTargeting(commands, ":"+configRef); got != 0 {
		t.Fatalf("configuration push commands = %d, want none when the project has no ledger; commands = %v", got, commands)
	}
	if got := countTaskPushes(commands); got != 1 {
		t.Fatalf("task push commands = %d, want 1; commands = %v", got, commands)
	}
	// Origin has no identity ref in this fixture, so publication establishes one
	// before writing any task ref. That is a project's one-time migration, and it
	// is one publication however many tasks the push carries.
	if got := countIdentityPushes(commands); got != 1 {
		t.Fatalf("identity push commands = %d, want the one-time publication; commands = %v", got, commands)
	}
	for _, command := range commands {
		if len(command) == 0 || command[0] != "push" {
			continue
		}
		if strings.Contains(strings.Join(command, " "), "--atomic") || strings.Contains(strings.Join(command, " "), "--force") {
			t.Fatalf("Push() command must be non-atomic and non-force: %v", command)
		}
		if strings.Contains(strings.Join(command, " "), ":"+identityRef) {
			continue
		}
		if len(command) != 3+25 {
			t.Fatalf("Push() args = %v, want 25 explicit destinations", command)
		}
		for _, refspec := range command[3:] {
			if !strings.Contains(refspec, ":"+taskRefPrefix) || strings.Contains(refspec, "*") {
				t.Fatalf("Push() refspec = %q, want one explicit task destination", refspec)
			}
		}
	}
}

func TestPushRejectsNonFastForwardButPublishesUnrelatedTasks(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	conflicting := createSyncTask(t, first, config, "Conflicting task")
	unrelated := createSyncTask(t, first, config, "Unrelated task")
	if _, err := first.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	updateSyncTask(t, second, config, conflicting.ID, "Remote winner")
	if _, err := second.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	remoteConflict := refValue(t, second, taskRefPrefix+conflicting.ID)

	updateSyncTask(t, first, config, conflicting.ID, "Rejected local branch")
	updateSyncTask(t, first, config, unrelated.ID, "Published local update")
	localUnrelated := refValue(t, first, taskRefPrefix+unrelated.ID)

	result, err := first.Push(context.Background(), config)
	if err == nil {
		t.Fatalf("Push(partial rejection) error = nil; result = %#v", result)
	}
	assertSyncOutcome(t, result, conflicting.ID, SyncRejected)
	assertSyncOutcome(t, result, unrelated.ID, SyncPublished)

	if got := remoteRefValue(t, first, taskRefPrefix+conflicting.ID); got != remoteConflict {
		t.Fatalf("rejected remote ref = %q, want unchanged %q", got, remoteConflict)
	}
	if got := remoteRefValue(t, first, taskRefPrefix+unrelated.ID); got != localUnrelated {
		t.Fatalf("unrelated remote ref = %q, want published %q", got, localUnrelated)
	}
}

func TestPushBypassesManagedHookRecursion(t *testing.T) {
	first, _, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Hook recursion task")
	if _, err := first.InstallHooks(context.Background()); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "unexpected-hook-call")
	fakeWorkbook := filepath.Join(bin, "workbook")
	script := "#!/bin/sh\nprintf called > \"$WORKBOOK_TEST_LOG\"\nexit 19\n"
	testenv.WriteExecutable(t, fakeWorkbook, []byte(script))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WORKBOOK_TEST_LOG", logPath)

	result, err := first.Push(context.Background(), config)
	if err != nil {
		t.Fatalf("Push() error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result, task.ID, SyncPublished)
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("managed hook recursively invoked workbook; stat error = %v", err)
	}
}

func TestPushRejectsLocallyCorruptHistoryBeforePublishing(t *testing.T) {
	t.Parallel()
	first, _, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Valid root")
	if _, err := first.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	remoteRoot := remoteRefValue(t, first, taskRefPrefix+task.ID)

	valid := refValue(t, first, taskRefPrefix+task.ID)
	invalid := syncGitInput(t, first.Root, []byte("not a task commit"), "hash-object", "-w", "--stdin")
	syncGit(t, first.Root, "update-ref", taskRefPrefix+task.ID, invalid, valid)

	result, err := first.Push(context.Background(), config)
	if err == nil {
		t.Fatalf("Push(corrupt local history) error = nil; result = %#v", result)
	}
	assertSyncOutcome(t, result, task.ID, SyncInvalid)
	if got := remoteRefValue(t, first, taskRefPrefix+task.ID); got != remoteRoot {
		t.Fatalf("corrupt history changed remote from %q to %q", remoteRoot, got)
	}
}

func TestPushOmitsInvalidTaskButPublishesIndependentValidTask(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	invalid := createSyncTask(t, repository, config, "Invalid task")
	valid := createSyncTask(t, repository, config, "Valid task")
	invalidHead := refValue(t, repository, taskRefPrefix+invalid.ID)
	blob := syncGitInput(t, repository.Root, []byte("not a task commit"), "hash-object", "-w", "--stdin")
	syncGit(t, repository.Root, "update-ref", taskRefPrefix+invalid.ID, blob, invalidHead)

	result, err := repository.Push(context.Background(), config)
	if err == nil {
		t.Fatalf("Push() error = nil; result = %#v", result)
	}
	assertSyncOutcome(t, result, invalid.ID, SyncInvalid)
	assertSyncOutcome(t, result, valid.ID, SyncPublished)
	if got, want := remoteRefValue(t, repository, taskRefPrefix+valid.ID), refValue(t, repository, taskRefPrefix+valid.ID); got != want {
		t.Fatalf("valid remote head = %q, want %q", got, want)
	}
}

func TestPushLocalCorruptionPrecedesRemoteTransportFailure(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	task := createSyncTask(t, repository, config, "Invalid before transport")
	validHead := refValue(t, repository, taskRefPrefix+task.ID)
	blob := syncGitInput(t, repository.Root, []byte("not a task commit"), "hash-object", "-w", "--stdin")
	syncGit(t, repository.Root, "update-ref", taskRefPrefix+task.ID, blob, validHead)
	syncGit(t, repository.Root, "remote", "remove", "origin")

	result, err := repository.Push(context.Background(), config)
	if got, want := core.CategoryOf(err), core.CategoryCorruptData; got != want {
		t.Fatalf("Push() category = %q, want %q; result = %#v; error = %v", got, want, result, err)
	}
	if result.Status != SyncPhaseFailed {
		t.Fatalf("Push() status = %q, want %q", result.Status, SyncPhaseFailed)
	}
	assertSyncOutcome(t, result, task.ID, SyncInvalid)
}

func TestPushReportsLocalChangedWhenHeadAdvancesDuringPublication(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	task := createSyncTask(t, repository, config, "Race task")
	advanced := false
	repository.commandObserver = func(args []string) {
		if advanced || len(args) == 0 || args[0] != "push" {
			return
		}
		advanced = true
		updateSyncTask(t, repository, config, task.ID, "Advanced during push")
	}

	result, err := repository.Push(context.Background(), config)
	if got, want := core.CategoryOf(err), core.CategoryStaleWrite; got != want {
		t.Fatalf("Push() category = %q, want %q; result = %#v; error = %v", got, want, result, err)
	}
	assertSyncOutcome(t, result, task.ID, SyncLocalChanged)
}

func TestSyncReusesFetchedTipsWithoutRepeatedInspection(t *testing.T) {
	t.Parallel()
	commandCount := 0
	synchronizedCommandCount := 0
	for _, fixture := range []struct {
		tasks      int
		operations int
	}{{tasks: 10, operations: 4}, {tasks: 25, operations: 7}} {
		t.Run(fmt.Sprintf("%d tasks x %d operations", fixture.tasks, fixture.operations), func(t *testing.T) {
			repository, _, config := syncRepositories(t)
			for i := 0; i < fixture.tasks; i++ {
				task := createSyncTask(t, repository, config, fmt.Sprintf("Task %02d", i))
				for operation := 1; operation < fixture.operations; operation++ {
					updateSyncTask(t, repository, config, task.ID, fmt.Sprintf("Task %02d revision %02d", i, operation))
				}
			}

			var commands [][]string
			repository.commandObserver = func(args []string) {
				commands = append(commands, append([]string(nil), args...))
			}
			result, err := repository.Sync(context.Background(), config)
			if err != nil {
				t.Fatalf("Sync() error = %v; result = %#v", err, result)
			}
			// One fetch carries all four namespaces. Both singleton refs and
			// the relics ride the refspec list rather than adding a round trip
			// of their own.
			if got := countCommand(commands, "fetch", "--no-tags", "--prune", "origin",
				"+"+taskRefPrefix+"*:"+remoteTaskRefPrefix+"*", identityFetchRefspec, configFetchRefspec,
				relicFetchRefspecFor("origin")); got != 1 {
				t.Fatalf("fetch commands = %d, want 1; commands = %v", got, commands)
			}
			if got := countCommandPrefix(commands, "fetch"); got != 1 {
				t.Fatalf("fetch invocations = %d, want exactly one for all four namespaces; commands = %v", got, commands)
			}
			// The configuration stage enumerates both of its refs once, and the
			// push phase reuses that observation rather than asking again.
			if got := countCommand(commands, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", configRef, remoteConfigRef); got != 1 {
				t.Fatalf("configuration ref enumerations = %d, want 1; commands = %v", got, commands)
			}
			// One batch reads the fetched tips, reused by the push phase, and
			// one reads the histories being published, to refuse one that
			// records an operation twice (duplicatedOperations).
			if got := countCommand(commands, "cat-file", "--batch"); got != 2 {
				t.Fatalf("object batches = %d, want the tips and the published histories; commands = %v", got, commands)
			}
			// Fetch planning lists both task namespaces in one process, and
			// the push phase takes one final snapshot of the canonical one.
			if got := countCommand(commands, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", taskRefPrefix, remoteTaskRefPrefix); got != 1 {
				t.Fatalf("canonical and tracking ref enumerations = %d, want 1 for fetch planning; commands = %v", got, commands)
			}
			if got := countCommand(commands, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", taskRefPrefix); got != 1 {
				t.Fatalf("canonical ref enumerations = %d, want the final snapshot; commands = %v", got, commands)
			}
			if got := countCommand(commands, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", remoteTaskRefPrefix); got != 0 {
				t.Fatalf("tracking-only ref enumerations = %d, want none beside the combined listing; commands = %v", got, commands)
			}
			if got := countCommand(commands, "ls-remote", "--refs", "origin", taskRefPrefix+"*"); got != 0 {
				t.Fatalf("ls-remote commands = %d, want none when Sync reuses fetched tracking heads; commands = %v", got, commands)
			}
			if got := countCommand(commands, "merge-base", "--is-ancestor"); got != 0 {
				t.Fatalf("merge-base commands = %d, want none; commands = %v", got, commands)
			}
			if got := countTaskPushes(commands); got != 1 {
				t.Fatalf("task push commands = %d, want one; commands = %v", got, commands)
			}
			// The identity ref is published once in a project's life. This is
			// that run, so it costs exactly one publication here and none in
			// the synchronized run below.
			if got := countIdentityPushes(commands); got != 1 {
				t.Fatalf("identity push commands = %d, want the one-time publication; commands = %v", got, commands)
			}
			if got := countCommand(commands, "rev-list", "--parents", "--stdin"); got > 1 {
				t.Fatalf("graph classifications = %d, want at most 1; commands = %v", got, commands)
			}
			if got := countCommandPrefix(commands, "update-ref", "--no-deref", "--create-reflog", "-m", "workbook: fetch origin", "--stdin"); got > 1 {
				t.Fatalf("canonical transactions = %d, want at most 1; commands = %v", got, commands)
			}
			if commandCount == 0 {
				commandCount = len(commands)
			} else if len(commands) != commandCount {
				t.Fatalf("initial sync command count = %d, want invariant %d; commands = %v", len(commands), commandCount, commands)
			}

			commands = nil
			result, err = repository.Sync(context.Background(), config)
			if err != nil {
				t.Fatalf("Sync(already synchronized) error = %v; result = %#v", err, result)
			}
			if result.Push.Status != SyncPhaseCompleted {
				t.Fatalf("synchronized Push status = %q, want completed; result = %#v", result.Push.Status, result)
			}
			if got := countCommandPrefix(commands, "push", "--porcelain", "origin"); got != 0 {
				t.Fatalf("synchronized push commands = %d, want none; commands = %v", got, commands)
			}
			if result.Identity != nil {
				t.Fatalf("synchronized Sync reported identity work %#v, want nothing new", result.Identity)
			}
			// A project with no configuration ledger reports nothing at all,
			// which is what keeps a steady-state run's JSON exactly what it was
			// before the configuration stage existed.
			if result.Config != nil {
				t.Fatalf("synchronized Sync reported configuration work %#v, want nothing new", result.Config)
			}
			for _, command := range commands {
				if commandHasPrefix(command, "merge-base", "--is-ancestor") ||
					commandHasPrefix(command, "rev-list", "--reverse") ||
					commandHasPrefix(command, "cat-file", "-t") ||
					(len(command) > 0 && command[0] == "show") {
					t.Fatalf("synchronized Sync used per-task inspection command %v", command)
				}
				if len(command) > 0 && command[0] == "update-ref" &&
					!commandHasPrefix(command, "update-ref", "--no-deref", "--create-reflog", "-m", "workbook: fetch origin", "--stdin") {
					t.Fatalf("synchronized Sync used per-task update command %v", command)
				}
			}
			if synchronizedCommandCount == 0 {
				synchronizedCommandCount = len(commands)
			} else if len(commands) != synchronizedCommandCount {
				t.Fatalf("synchronized command count = %d, want invariant %d; commands = %v", len(commands), synchronizedCommandCount, commands)
			}
			for _, task := range result.Push.Tasks {
				if task.Status != SyncUpToDate {
					t.Fatalf("synchronized task outcome = %#v, want up-to-date", task)
				}
			}
		})
	}
}

// countIdentityPushes and countTaskPushes separate the two publications a run
// can make, so an assertion about one never silently accepts the other.
func countIdentityPushes(commands [][]string) int {
	return countPushesTargeting(commands, ":"+identityRef)
}

func countTaskPushes(commands [][]string) int {
	return countPushesTargeting(commands, ":"+taskRefPrefix)
}

func countPushesTargeting(commands [][]string, suffix string) int {
	count := 0
	for _, command := range commands {
		if !commandHasPrefix(command, "push") {
			continue
		}
		for _, argument := range command {
			if strings.Contains(argument, suffix) {
				count++
				break
			}
		}
	}
	return count
}

func countCommandPrefix(commands [][]string, want ...string) int {
	count := 0
	for _, got := range commands {
		if len(got) < len(want) {
			continue
		}
		matched := true
		for index := range want {
			if got[index] != want[index] {
				matched = false
				break
			}
		}
		if matched {
			count++
		}
	}
	return count
}

func commandHasPrefix(got []string, want ...string) bool {
	if len(got) < len(want) {
		return false
	}
	for index := range want {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

func TestSyncFetchesThenPushesWorkbookTaskRefs(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	firstTask := createSyncTask(t, first, config, "First shared task")

	firstResult, err := first.Sync(context.Background(), config)
	if err != nil {
		t.Fatalf("Sync(first) error = %v; result = %#v", err, firstResult)
	}
	assertSyncOutcome(t, firstResult.Push, firstTask.ID, SyncPublished)

	secondTask := createSyncTask(t, second, config, "Second shared task")
	secondResult, err := second.Sync(context.Background(), config)
	if err != nil {
		t.Fatalf("Sync(second) error = %v; result = %#v", err, secondResult)
	}
	assertSyncOutcome(t, secondResult.Fetch, firstTask.ID, SyncCreated)
	assertSyncOutcome(t, secondResult.Push, firstTask.ID, SyncUpToDate)
	assertSyncOutcome(t, secondResult.Push, secondTask.ID, SyncPublished)
	if got, want := remoteRefValue(t, second, taskRefPrefix+secondTask.ID), refValue(t, second, taskRefPrefix+secondTask.ID); got != want {
		t.Fatalf("second task remote tip = %q, want local tip %q", got, want)
	}
}

func TestSyncRepublishesCanonicalTaskAfterRemoteRefDeletion(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Restore remotely deleted task ref")
	if _, err := first.Sync(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	refName := taskRefPrefix + task.ID
	syncGit(t, second.Root, "push", "origin", ":"+refName)
	if remoteRefExists(t, second, refName) {
		t.Fatalf("remote task ref %s still exists after deletion", refName)
	}

	result, err := second.Sync(context.Background(), config)
	if err != nil {
		t.Fatalf("Sync() error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result.Push, task.ID, SyncPublished)
	if got, want := remoteRefValue(t, second, refName), refValue(t, second, refName); got != want {
		t.Fatalf("republished remote head = %q, want canonical %q", got, want)
	}
}

func TestSyncReplaysDivergentHistoryAndPublishesIt(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	divergent := createSyncTask(t, first, config, "Divergent task")
	if _, err := first.Sync(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	updateSyncTask(t, first, config, divergent.ID, "Remote branch")
	if _, err := first.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	setSyncTaskPriority(t, second, config, divergent.ID, core.PriorityHigh)
	unrelated := createSyncTask(t, second, config, "Unrelated local task")

	result, err := second.Sync(context.Background(), config)
	if err != nil {
		t.Fatalf("Sync(diverged) error = %v; result = %#v", err, result)
	}
	assertSyncOutcome(t, result.Fetch, divergent.ID, SyncReconciled)
	assertSyncOutcome(t, result.Push, divergent.ID, SyncPublished)
	assertSyncOutcome(t, result.Push, unrelated.ID, SyncPublished)
	if got, want := remoteRefValue(t, second, taskRefPrefix+divergent.ID), refValue(t, second, taskRefPrefix+divergent.ID); got != want {
		t.Fatalf("published divergent tip = %q, want the reconciled local tip %q", got, want)
	}
}

// A partial replay is ordinary history the clone already holds, so sync
// publishes exactly what push would. Stopping at the conflict decides how far
// the ref advances; it does not decide whether that advance is shareable.
func TestSyncPublishesEveryReplayedOperationBeforeAConflict(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	conflicting := createSyncTask(t, first, config, "Conflicting task")
	setSyncTaskDescription(t, first, config, conflicting.ID, "Base text")
	if _, err := first.Sync(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	// Origin gains one operation this clone has not seen.
	setSyncTaskDescription(t, first, config, conflicting.ID, "Their text")
	if _, err := first.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	fetchedTip := refValue(t, first, taskRefPrefix+conflicting.ID)

	// Locally, a status change replays cleanly and the description change after
	// it does not.
	setSyncTaskStatus(t, second, config, conflicting.ID, core.StatusReady)
	setSyncTaskDescription(t, second, config, conflicting.ID, "Our text")
	unrelated := createSyncTask(t, second, config, "Unrelated local task")

	result, err := second.Sync(context.Background(), config)
	if core.CategoryOf(err) != core.CategoryConflict {
		t.Fatalf("Sync(conflict) error = %v, want a conflict; result = %#v", err, result)
	}
	assertSyncOutcome(t, result.Fetch, conflicting.ID, SyncConflicted)
	if len(result.Fetch.Conflicts) != 1 {
		t.Fatalf("conflicts = %#v, want exactly one", result.Fetch.Conflicts)
	}
	assertSyncOutcome(t, result.Push, conflicting.ID, SyncPublished)
	assertSyncOutcome(t, result.Push, unrelated.ID, SyncPublished)

	canonical := refValue(t, second, taskRefPrefix+conflicting.ID)
	if canonical == fetchedTip {
		t.Fatalf("conflicted tip = %q, want the replayed status change on top of %q", canonical, fetchedTip)
	}
	if !mergeBaseIsAncestor(t, second.Root, fetchedTip, canonical) {
		t.Fatalf("conflicted tip %q is not a descendant of the fetched tip %q", canonical, fetchedTip)
	}
	if got := remoteRefValue(t, second, taskRefPrefix+conflicting.ID); got != canonical {
		t.Fatalf("published tip = %q, want the partially replayed local tip %q", got, canonical)
	}

	snapshot, err := second.Get(context.Background(), config, conflicting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := snapshot.State.Task.Status, core.StatusReady; got != want {
		t.Fatalf("replayed status = %q, want %q", got, want)
	}
	if got, want := snapshot.State.Task.Description, "Their text"; got != want {
		t.Fatalf("description = %q, want the fetched %q with the conflicting local edit dropped", got, want)
	}
	if !remoteRefExists(t, second, taskRefPrefix+unrelated.ID) {
		t.Fatalf("sync did not publish unrelated task %s alongside a conflict", unrelated.ID)
	}
}

// Sync and push must agree about the same refs, so a partial replay that sync
// publishes is already up to date when push runs next.
func TestPushAgreesWithSyncAfterAPartialReplay(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Contested task")
	setSyncTaskDescription(t, first, config, task.ID, "Base text")
	if _, err := first.Sync(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}

	setSyncTaskDescription(t, first, config, task.ID, "Their text")
	if _, err := first.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	setSyncTaskStatus(t, second, config, task.ID, core.StatusReady)
	setSyncTaskDescription(t, second, config, task.ID, "Our text")

	if _, err := second.Sync(context.Background(), config); core.CategoryOf(err) != core.CategoryConflict {
		t.Fatalf("Sync(conflict) error = %v, want a conflict", err)
	}
	pushed, err := second.Push(context.Background(), config)
	if err != nil {
		t.Fatalf("Push() after a conflicted sync error = %v; result = %#v", err, pushed)
	}
	assertSyncOutcome(t, pushed, task.ID, SyncUpToDate)
}

func TestSyncReportsFailedFetchAndSkipsPushWhenOriginIsMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := testrepo.New(t)
	repo, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	config, _, err := repo.Init(ctx, "WB", core.CryptoULIDSource{})
	if err != nil {
		t.Fatal(err)
	}

	result, err := repo.Sync(ctx, config)
	if err == nil {
		t.Fatalf("Sync(missing origin) error = nil; result = %#v", result)
	}
	if result.Fetch.Status != SyncPhaseFailed {
		t.Fatalf("missing-origin fetch status = %q, want %q", result.Fetch.Status, SyncPhaseFailed)
	}
	if !strings.Contains(result.Fetch.Detail, "fetch failed before completion") {
		t.Fatalf("missing-origin fetch detail = %q, want failed detail", result.Fetch.Detail)
	}
	if result.Push.Status != SyncPhaseSkipped {
		t.Fatalf("missing-origin push status = %q, want %q", result.Push.Status, SyncPhaseSkipped)
	}
	if len(result.Push.Tasks) != 0 {
		t.Fatalf("missing-origin push tasks = %#v, want none", result.Push.Tasks)
	}
}

func TestTaskOperationCommitsStayOutsideCheckedOutBranchHistory(t *testing.T) {
	t.Parallel()
	first, _, config := syncRepositories(t)
	mainBefore := refValue(t, first, "HEAD")
	task := createSyncTask(t, first, config, "Branch-independent task")
	updateSyncTask(t, first, config, task.ID, "Still branch-independent")
	taskHead := refValue(t, first, taskRefPrefix+task.ID)
	mainAfter := refValue(t, first, "HEAD")

	if mainAfter != mainBefore {
		t.Fatalf("code branch HEAD moved from %q to %q", mainBefore, mainAfter)
	}
	if mergeBaseIsAncestor(t, first.Root, taskHead, mainAfter) {
		t.Fatalf("task commit %s is reachable from checked-out branch HEAD %s", taskHead, mainAfter)
	}
	if mergeBaseIsAncestor(t, first.Root, mainAfter, taskHead) {
		t.Fatalf("checked-out branch HEAD %s is reachable from task history %s", mainAfter, taskHead)
	}
}

// syncRepositories hands a test the two-clones-and-a-bare-origin fixture as a
// copy of the package's template rather than a fresh mint: 14 git processes
// instead of 37, across 97 call sites, and no `git init`, `git clone` or
// `git push` among them.
//
// The copy is a private one, so a test still pushes to, deletes from and plants
// junk refs on an origin nothing else can see. What it does not get is a
// project identity of its own — every copy carries the one project the template
// minted. A test that needs two projects to differ builds the second one
// itself, with core.CryptoULIDSource, which cannot collide with the template's;
// a test whose subject is the minting calls mintedSyncRepositories.
func syncRepositories(t *testing.T) (*Repository, *Repository, core.ProjectConfig) {
	t.Helper()
	template, err := syncTemplate()
	if err != nil {
		t.Fatalf("sync template: %v", err)
	}
	root := t.TempDir()
	copied := syncTrees{
		bare:   filepath.Join(root, "origin.git"),
		first:  filepath.Join(root, "first"),
		second: filepath.Join(root, "second"),
		config: template.config,
	}
	for _, pair := range [][2]string{
		{template.bare, copied.bare},
		{template.first, copied.first},
		{template.second, copied.second},
	} {
		if err := os.MkdirAll(pair[1], 0o755); err != nil {
			t.Fatalf("create %s: %v", pair[1], err)
		}
		if err := testrepo.CopyTree(pair[0], pair[1]); err != nil {
			t.Fatalf("copy %s to %s: %v", pair[0], pair[1], err)
		}
	}

	for _, clone := range []string{copied.first, copied.second} {
		// remote.origin.url still names the template's origin by absolute
		// path, and it is the only absolute path in a clone that anything
		// reads. The three reflogs that also carry the old path carry it in
		// their "clone: from" messages, and no test in this package reads
		// them: every reflog assertion here is on a task ref the test body
		// created.
		syncGit(t, clone, "config", "remote.origin.url", copied.bare)
	}
	return openSyncFixture(t, copied)
}

// mintedSyncRepositories builds the fixture from nothing, for a test whose
// subject is the minting itself or that needs a project identity no other test
// shares. Every test the fixture audit flagged as needing a distinct project
// turned out to build its second project itself, so the only caller is the
// test that pins the copy and the mint against each other.
func mintedSyncRepositories(t *testing.T) (*Repository, *Repository, core.ProjectConfig) {
	t.Helper()
	return syncRepositoriesWithObjectFormat(t, testrepo.FormatSHA1)
}

// syncRepositoriesWithObjectFormat mints the fixture in the named Git object
// format. SHA-256 has no template — a template minted in TestMain could not
// report a missing capability against the test that needed it — so these
// callers pay the mint.
func syncRepositoriesWithObjectFormat(t *testing.T, objectFormat string) (*Repository, *Repository, core.ProjectConfig) {
	t.Helper()
	testrepo.RequireObjectFormat(t, objectFormat)
	trees, err := mintSyncRepositories(context.Background(), t.TempDir(), objectFormat)
	if err != nil {
		t.Fatal(err)
	}
	return openSyncFixture(t, trees)
}

// openSyncFixture opens the fixture's two clones and requires each to load the
// project the origin carries.
//
// LoadConfig is where a clone publishes the project's identity ref into itself,
// from the configuration the seed committed — the one-time migration every
// pre-v0.5.0 clone performs, which the handle remembers and a test's first Sync
// then reports. That is per-handle state 97 tests inherit from this fixture, so
// a copied clone has to perform the publication itself rather than receive the
// ref in the copy: the template is handed over as `git clone` left it, and both
// the mint and the copy come through here.
func openSyncFixture(t *testing.T, trees syncTrees) (*Repository, *Repository, core.ProjectConfig) {
	t.Helper()
	opened := make([]*Repository, 0, 2)
	for _, clone := range []string{trees.first, trees.second} {
		repo, err := Open(context.Background(), clone)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := repo.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if loaded != trees.config {
			t.Fatalf("clone config = %#v, want %#v", loaded, trees.config)
		}
		opened = append(opened, repo)
	}
	return opened[0], opened[1], trees.config
}

// A test that asks for the sync fixture gets a copy of the template rather than
// a mint of its own, and 97 tests treat the two as the same fixture. This pins
// that they are, across all three trees: the same refs, HEAD and local settings
// on the bare origin and on each clone, an origin that is the copy's own rather
// than the template's, and a tracked configuration whose bytes match the mint's.
//
// Object IDs cannot be compared between the copy and the mint: the project ID
// comes from core.CryptoULIDSource, so a mint names a different project and
// commits a different document. Where object identity matters — that the copied
// origin holds exactly what the copied clones track, and that every object the
// origin's history names is present — the copy is compared against itself.
// Keeping both halves in one test is also what keeps mintedSyncRepositories, and
// so the minting path, executed on every run.
func TestTemplateCopyAndMintedSyncRepositoriesAgree(t *testing.T) {
	t.Parallel()
	mintedFirst, mintedSecond, mintedConfig := mintedSyncRepositories(t)
	copiedFirst, copiedSecond, copiedConfig := syncRepositories(t)

	if mintedConfig.Key != copiedConfig.Key {
		t.Fatalf("project key: mint %q, copy %q", mintedConfig.Key, copiedConfig.Key)
	}
	if mintedConfig.ProjectID == copiedConfig.ProjectID {
		t.Fatalf("mint and template share project ID %q; each mint must name its own project", copiedConfig.ProjectID)
	}
	pairs := [][2]*Repository{{mintedFirst, copiedFirst}, {mintedSecond, copiedSecond}}
	for index, pair := range pairs {
		minted, copied := pair[0], pair[1]
		assertRepositoriesAgree(t, fmt.Sprintf("clone %d", index), copied.Root, minted.Root)
		// The copy's origin has to be the one beside it, not the template's:
		// remote.origin.url is the whole of what a copied clone rewrites.
		// Both paths are resolved, because Repository.Root comes back with
		// symlinks resolved and the temporary directory on macOS is one.
		origin := resolved(t, gitOutput(t, copied, "config", "remote.origin.url"))
		if want := filepath.Join(resolved(t, filepath.Dir(copied.Root)), "origin.git"); origin != want {
			t.Fatalf("clone %d origin = %q, want the copy's own origin %q", index, origin, want)
		}
		// The tracked configuration byte for byte, with the one field that
		// legitimately differs substituted: the documents cannot be equal
		// because the mint invented its own project, but nothing else about
		// their shape — key order, formatting, which fields exist — may drift.
		tracked := readTrackedConfig(t, copied.Root)
		want := strings.ReplaceAll(readTrackedConfig(t, minted.Root), mintedConfig.ProjectID, copiedConfig.ProjectID)
		if tracked != want {
			t.Fatalf("clone %d tracked configuration\ncopy: %q\nmint, project ID substituted: %q", index, tracked, want)
		}
	}

	// The bare origin, which the clones push to and fetch from. A copy that
	// lost its HEAD, its packed-refs or a loose object would leave both clones
	// intact and only fail later, in whichever test first pushed or fetched.
	copiedBare := gitOutput(t, copiedFirst, "config", "remote.origin.url")
	mintedBare := gitOutput(t, mintedFirst, "config", "remote.origin.url")
	assertRepositoriesAgree(t, "origin", copiedBare, mintedBare)
	if got, want := syncGit(t, copiedBare, "rev-parse", "refs/heads/main"),
		refValue(t, copiedFirst, "refs/remotes/origin/main"); got != want {
		t.Fatalf("copied origin main = %q, want what the copied clone tracks, %q", got, want)
	}
	// rev-list walks every object the origin's refs name, so it fails outright
	// on one the copy dropped; the count then pins that none was added either.
	if got, want := reachableObjects(t, copiedBare), reachableObjects(t, mintedBare); got != want {
		t.Fatalf("copied origin reachable objects = %d, want the mint's %d", got, want)
	}

	// The two clones' origins are the same repository, which is what makes one
	// clone's push the other's fetch.
	if got, want := gitOutput(t, copiedSecond, "config", "remote.origin.url"), copiedBare; got != want {
		t.Fatalf("second clone origin = %q, want the first's %q", got, want)
	}
}

// assertRepositoriesAgree requires two repositories to hold the same refs by
// name, the same HEAD, and the same settings of their own. Object IDs are left
// to the caller, which knows whether the two were minted as the same project.
func assertRepositoriesAgree(t *testing.T, subject, copied, minted string) {
	t.Helper()
	for _, check := range []struct {
		name string
		of   func(*testing.T, string) string
	}{
		{"refs", refNames},
		{"HEAD", headRef},
		{"local configuration", localSettings},
	} {
		if got, want := check.of(t, copied), check.of(t, minted); got != want {
			t.Fatalf("%s %s\ncopy: %q\nmint: %q", subject, check.name, got, want)
		}
	}
}

// resolved is path with its symlinks resolved, so that a path git reported and
// a path Go built can be compared on a platform whose temporary directory is
// itself a symlink.
func resolved(t *testing.T, path string) string {
	t.Helper()
	actual, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	return actual
}

// refNames lists a repository's refs by name, sorted, so a comparison is about
// which refs exist rather than what they point at.
func refNames(t *testing.T, directory string) string {
	t.Helper()
	names := strings.Split(syncGit(t, directory, "for-each-ref", "--format=%(refname)"), "\n")
	sort.Strings(names)
	return strings.Join(names, "\n")
}

// headRef is the branch a repository's HEAD names, which is what a bare origin
// hands a fresh clone as its default branch.
func headRef(t *testing.T, directory string) string {
	t.Helper()
	return syncGit(t, directory, "symbolic-ref", "HEAD")
}

// localSettings lists a repository's own git settings, sorted, minus
// remote.origin.url, which is the one setting a copy has to rewrite.
func localSettings(t *testing.T, directory string) string {
	t.Helper()
	kept := []string{}
	for _, setting := range strings.Split(syncGit(t, directory, "config", "--list", "--local"), "\n") {
		if strings.HasPrefix(setting, "remote.origin.url=") {
			continue
		}
		kept = append(kept, setting)
	}
	sort.Strings(kept)
	return strings.Join(kept, "\n")
}

// reachableObjects counts the objects a repository's refs reach, and fails the
// test if any of them is missing.
func reachableObjects(t *testing.T, directory string) int {
	t.Helper()
	return len(strings.Split(syncGit(t, directory, "rev-list", "--objects", "--all"), "\n"))
}

// readTrackedConfig reads the Workbook configuration a repository has committed.
func readTrackedConfig(t *testing.T, directory string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(directory, ".workbook", "config.json"))
	if err != nil {
		t.Fatalf("read tracked configuration under %s: %v", directory, err)
	}
	return string(contents)
}

// syncTrees is the sync fixture: a bare origin and the two clones of it a test
// drives, carrying the project all three agree on. The seed that pushed the
// project into the origin is not part of it; nothing reads the seed after the
// push.
type syncTrees struct {
	bare   string
	first  string
	second string
	config core.ProjectConfig
}

// mintSyncRepositories builds the fixture under root in the named object
// format, leaving the two clones exactly as `git clone` left them: Workbook
// has not been opened on either, so neither has published the project's
// identity ref. openSyncFixture is the other half, and the half that a copy of
// these trees performs for itself.
//
// The origin has to be created in the same format as the seed, because Git
// will not clone across object formats.
//
// This is the one definition of the fixture: TestMain calls it once to build
// the SHA-1 template every copy comes from, and syncRepositoriesWithObjectFormat
// calls it per test for the formats and the tests a copy cannot serve. It takes
// no *testing.T and returns an error so that the template mint, which happens
// before m.Run where there is no test to fail, runs the same code the per-test
// mint does rather than a second copy of it that could drift.
func mintSyncRepositories(ctx context.Context, root, objectFormat string) (syncTrees, error) {
	trees := syncTrees{
		bare:   filepath.Join(root, "origin.git"),
		first:  filepath.Join(root, "first"),
		second: filepath.Join(root, "second"),
	}
	bareArgs := []string{"init", "--bare", "--quiet"}
	if objectFormat != testrepo.FormatSHA1 {
		bareArgs = append(bareArgs, "--object-format="+objectFormat)
	}
	if _, err := plainGit(root, append(bareArgs, trees.bare)...); err != nil {
		return trees, err
	}
	// Background auto-gc spawned by receive-pack can outlive the test and race
	// t.TempDir cleanup with "directory not empty" on slow runners.
	for _, args := range [][]string{
		{"config", "receive.autogc", "false"},
		{"config", "gc.auto", "0"},
		{"config", "maintenance.auto", "false"},
	} {
		if _, err := plainGit(trees.bare, args...); err != nil {
			return trees, err
		}
	}

	seedPath := filepath.Join(root, "seed")
	if err := os.MkdirAll(seedPath, 0o755); err != nil {
		return trees, fmt.Errorf("create seed directory: %w", err)
	}
	if err := testrepo.InitAtWithObjectFormat(seedPath, objectFormat); err != nil {
		return trees, err
	}
	if _, err := plainGit(seedPath, "branch", "-M", "main"); err != nil {
		return trees, err
	}
	seed, err := Open(ctx, seedPath)
	if err != nil {
		return trees, err
	}
	config, _, err := seed.Init(ctx, "WB", core.CryptoULIDSource{})
	if err != nil {
		return trees, err
	}
	trees.config = config
	for _, args := range [][]string{
		{"add", ".workbook/config.json"},
		{"commit", "--quiet", "-m", "Initialize Workbook"},
		{"remote", "add", "origin", trees.bare},
		{"push", "--quiet", "-u", "origin", "main"},
	} {
		if _, err := plainGit(seedPath, args...); err != nil {
			return trees, err
		}
	}
	if _, err := plainGit(trees.bare, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		return trees, err
	}

	for _, clone := range []string{trees.first, trees.second} {
		if _, err := plainGit(root, "clone", "--quiet", trees.bare, clone); err != nil {
			return trees, err
		}
		if err := testrepo.ConfigureIdentity(clone); err != nil {
			return trees, err
		}
	}
	return trees, nil
}

// plainGit runs git in a directory and returns its trimmed output, for the
// fixture mint TestMain performs before there is any test to fail. syncGit is
// this plus a *testing.T to fail, so there is one wrapper rather than two that
// could drift.
func plainGit(directory string, args ...string) (string, error) {
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v in %s: %w\n%s", args, directory, err, output)
	}
	return stringTrimLine(output), nil
}

func openSyncClone(t *testing.T, bare string) *Repository {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clone")
	syncGit(t, t.TempDir(), "clone", "--quiet", bare, path)
	syncGit(t, path, "config", "user.name", "Workbook Test")
	syncGit(t, path, "config", "user.email", "workbook@example.test")
	repo, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func publishTaskRefs(t *testing.T, repo *Repository) {
	t.Helper()
	syncGit(t, repo.Root, "push", "origin", taskRefPrefix+"*:"+taskRefPrefix+"*")
}

func createSyncTask(t *testing.T, repo *Repository, config core.ProjectConfig, title string) core.Task {
	t.Helper()
	service := syncService(repo, config)
	result, err := service.CreateMutation(context.Background(), core.CreateInput{Title: title})
	if err != nil {
		t.Fatal(err)
	}
	return result.Task
}

func updateSyncTask(t *testing.T, repo *Repository, config core.ProjectConfig, taskID, title string) {
	t.Helper()
	service := syncService(repo, config)
	if _, err := service.UpdateMutation(context.Background(), taskID, core.UpdateInput{Title: &title}); err != nil {
		t.Fatal(err)
	}
}

func setSyncTaskDescription(t *testing.T, repo *Repository, config core.ProjectConfig, taskID, description string) {
	t.Helper()
	service := syncService(repo, config)
	if _, err := service.UpdateMutation(context.Background(), taskID, core.UpdateInput{Description: &description}); err != nil {
		t.Fatal(err)
	}
}

func setSyncTaskPriority(t *testing.T, repo *Repository, config core.ProjectConfig, taskID string, priority core.Priority) {
	t.Helper()
	service := syncService(repo, config)
	if _, err := service.UpdateMutation(context.Background(), taskID, core.UpdateInput{Priority: &priority}); err != nil {
		t.Fatal(err)
	}
}

func parentCount(t *testing.T, repo *Repository, objectID string) int {
	t.Helper()
	output := syncGit(t, repo.Root, "rev-list", "--parents", "-n", "1", objectID)
	return len(strings.Fields(output)) - 1
}

func syncService(repo *Repository, config core.ProjectConfig) core.Service {
	return core.Service{
		Config: config,
		Reader: repo,
		Writer: repo,
		IDs:    core.CryptoULIDSource{},
		Now:    time.Now,
		Actor:  "workbook@example.test",
	}
}

func assertSyncOutcome(t *testing.T, result SyncResult, taskID string, want SyncStatus) {
	t.Helper()
	for _, item := range result.Tasks {
		if item.TaskID == taskID {
			if item.Status != want {
				t.Fatalf("task %s status = %q, want %q; result = %#v", taskID, item.Status, want, result)
			}
			return
		}
	}
	t.Fatalf("result has no task %s: %#v", taskID, result)
}

func refValue(t *testing.T, repo *Repository, ref string) string {
	t.Helper()
	return syncGit(t, repo.Root, "rev-parse", "--verify", ref)
}

func refExists(t *testing.T, repo *Repository, ref string) bool {
	t.Helper()
	command := exec.Command("git", "-C", repo.Root, "show-ref", "--verify", "--quiet", ref)
	err := command.Run()
	if err == nil {
		return true
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false
	}
	t.Fatalf("git show-ref %s: %v", ref, err)
	return false
}

func remoteRefValue(t *testing.T, repo *Repository, ref string) string {
	t.Helper()
	output := syncGit(t, repo.Root, "ls-remote", "--refs", "origin", ref)
	fields := strings.Fields(output)
	if len(fields) != 2 || fields[1] != ref {
		t.Fatalf("git ls-remote %s output = %q", ref, output)
	}
	return fields[0]
}

func remoteRefExists(t *testing.T, repo *Repository, ref string) bool {
	t.Helper()
	output := syncGit(t, repo.Root, "ls-remote", "--refs", "origin", ref)
	return strings.TrimSpace(output) != ""
}

func mergeBaseIsAncestor(t *testing.T, directory, ancestor, descendant string) bool {
	t.Helper()
	command := exec.Command("git", "-C", directory, "merge-base", "--is-ancestor", ancestor, descendant)
	err := command.Run()
	if err == nil {
		return true
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false
	}
	t.Fatalf("git merge-base --is-ancestor %s %s: %v", ancestor, descendant, err)
	return false
}

func syncGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	output, err := plainGit(directory, args...)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return output
}

func syncGitInput(t *testing.T, directory string, input []byte, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	command.Stdin = strings.NewReader(string(input))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return stringTrimLine(output)
}

func stringTrimLine(output []byte) string {
	result := string(output)
	for len(result) > 0 && (result[len(result)-1] == '\n' || result[len(result)-1] == '\r') {
		result = result[:len(result)-1]
	}
	return result
}

func TestPushTaskPublishesOnlyTheNamedRef(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	target := createSyncTask(t, repository, config, "Targeted task")
	untouched := createSyncTask(t, repository, config, "Untouched task")

	result, err := repository.PushTask(context.Background(), config, target.ID)
	if err != nil {
		t.Fatalf("PushTask() error = %v; result = %#v", err, result)
	}
	if result.Status != SyncPublished {
		t.Fatalf("status = %q, want %q", result.Status, SyncPublished)
	}
	if got, want := remoteRefValue(t, repository, taskRefPrefix+target.ID), refValue(t, repository, taskRefPrefix+target.ID); got != want {
		t.Fatalf("published remote head = %q, want %q", got, want)
	}
	if remoteRefExists(t, repository, taskRefPrefix+untouched.ID) {
		t.Fatal("unrelated remote ref exists, want absent")
	}
}

func TestPushTaskReportsUpToDateWhenRemoteAlreadyMatches(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	task := createSyncTask(t, repository, config, "Repeated task")
	if _, err := repository.PushTask(context.Background(), config, task.ID); err != nil {
		t.Fatal(err)
	}

	result, err := repository.PushTask(context.Background(), config, task.ID)
	if err != nil {
		t.Fatalf("PushTask(up-to-date) error = %v; result = %#v", err, result)
	}
	if result.Status != SyncUpToDate {
		t.Fatalf("status = %q, want %q", result.Status, SyncUpToDate)
	}
}

func TestPushTaskReportsRejectionWhenRemoteAdvanced(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Contested task")
	if _, err := first.PushTask(context.Background(), config, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	updateSyncTask(t, second, config, task.ID, "Remote winner")
	if _, err := second.PushTask(context.Background(), config, task.ID); err != nil {
		t.Fatal(err)
	}
	remoteHead := refValue(t, second, taskRefPrefix+task.ID)

	updateSyncTask(t, first, config, task.ID, "Local loser")
	result, err := first.PushTask(context.Background(), config, task.ID)
	if err == nil {
		t.Fatalf("PushTask(rejected) error = nil; result = %#v", result)
	}
	if result.Status != SyncRejected {
		t.Fatalf("status = %q, want %q", result.Status, SyncRejected)
	}
	if got := remoteRefValue(t, first, taskRefPrefix+task.ID); got != remoteHead {
		t.Fatalf("remote head = %q, want unchanged %q", got, remoteHead)
	}
}

// PushTask stays constant in the number of tasks a project holds: it names no
// task but its own, and asks origin nothing per task. What it does ask is
// origin's identity ref, twice on every publication: once before the push, so
// a remote marked as the place the tasks moved away from is refused before
// anything reaches it, and once after an accepted push, so a mark that landed
// in between is reported (strandedPublication). Neither is remembered from an
// earlier publication on the same handle: a long-lived process such as
// `workbook serve` holds one handle for hours, and what it remembered is what
// let it publish to a marked remote. Only PushTaskAfterFetch, used by a command
// whose own fetch compared the identity refs moments earlier, skips the first.
func TestPushTaskListsNoPerTaskRemoteRefsAndPublishesOnce(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	task := createSyncTask(t, repository, config, "Bounded task")
	for i := 0; i < 10; i++ {
		createSyncTask(t, repository, config, fmt.Sprintf("Unrelated %02d", i))
	}

	var commands [][]string
	repository.commandObserver = func(args []string) {
		commands = append(commands, append([]string(nil), args...))
	}
	if _, err := repository.PushTask(context.Background(), config, task.ID); err != nil {
		t.Fatal(err)
	}
	for _, command := range commands {
		if len(command) > 0 && command[0] == "ls-remote" && (len(command) != 4 || command[3] != identityRef) {
			t.Fatalf("PushTask() ran a remote probe beyond the identity check: %v", command)
		}
	}
	if got := countCommandPrefix(commands, "ls-remote"); got != 2 {
		t.Fatalf("ls-remote invocations = %d, want the identity check before and after the push; commands = %v", got, commands)
	}
	if got := countTaskPushes(commands); got != 1 {
		t.Fatalf("task push invocations = %d, want 1; commands = %v", got, commands)
	}

	// A second publication on the same handle asks again, and publishes
	// nothing but the task: the identity is not pushed twice.
	second := createSyncTask(t, repository, config, "Second bounded task")
	commands = nil
	if _, err := repository.PushTask(context.Background(), config, second.ID); err != nil {
		t.Fatal(err)
	}
	if got := countCommandPrefix(commands, "ls-remote"); got != 2 {
		t.Fatalf("ls-remote invocations = %d, want the identity check before and after the push; commands = %v", got, commands)
	}
	if got := countIdentityPushes(commands); got != 0 {
		t.Fatalf("identity push invocations = %d, want none once origin is known; commands = %v", got, commands)
	}
	if got := countTaskPushes(commands); got != 1 {
		t.Fatalf("task push invocations = %d, want 1; commands = %v", got, commands)
	}

	// After a fetch in the same command, only the check after the push runs.
	third := createSyncTask(t, repository, config, "Third bounded task")
	if _, err := repository.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	commands = nil
	if _, err := repository.PushTaskAfterFetch(context.Background(), config, third.ID); err != nil {
		t.Fatal(err)
	}
	if got := countCommandPrefix(commands, "ls-remote"); got != 1 {
		t.Fatalf("ls-remote invocations after a fetch = %d, want only the check after the push; commands = %v", got, commands)
	}
	if got := countTaskPushes(commands); got != 1 {
		t.Fatalf("task push invocations = %d, want 1; commands = %v", got, commands)
	}
}

func TestPushTaskIgnoresUnrelatedMalformedLocalRef(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	target := createSyncTask(t, repository, config, "Valid target")
	broken := createSyncTask(t, repository, config, "Malformed neighbour")
	brokenHead := refValue(t, repository, taskRefPrefix+broken.ID)
	blob := syncGitInput(t, repository.Root, []byte("not a task commit"), "hash-object", "-w", "--stdin")
	syncGit(t, repository.Root, "update-ref", taskRefPrefix+broken.ID, blob, brokenHead)

	result, err := repository.PushTask(context.Background(), config, target.ID)
	if err != nil {
		t.Fatalf("PushTask() error = %v; result = %#v", err, result)
	}
	if result.Status != SyncPublished {
		t.Fatalf("status = %q, want %q", result.Status, SyncPublished)
	}
}

func TestPushTaskRejectsMalformedTargetBeforePublishing(t *testing.T) {
	t.Parallel()
	repository, _, config := syncRepositories(t)
	task := createSyncTask(t, repository, config, "Malformed target")
	head := refValue(t, repository, taskRefPrefix+task.ID)
	blob := syncGitInput(t, repository.Root, []byte("not a task commit"), "hash-object", "-w", "--stdin")
	syncGit(t, repository.Root, "update-ref", taskRefPrefix+task.ID, blob, head)

	result, err := repository.PushTask(context.Background(), config, task.ID)
	if err == nil {
		t.Fatalf("PushTask(malformed) error = nil; result = %#v", result)
	}
	if result.Status != SyncInvalid {
		t.Fatalf("status = %q, want %q", result.Status, SyncInvalid)
	}
	if remoteRefExists(t, repository, taskRefPrefix+task.ID) {
		t.Fatal("remote ref exists, want absent after refusing to publish a malformed tip")
	}
}

// A push that Git refuses outright prints no porcelain at all, and the error
// it is reported under carries Git's own words rather than a count of the
// outcomes it did not print. Origin's push address is one the push cannot
// use, so the listing reaches origin and only the push fails. A credential in
// that address is still removed from the words.
func TestPushReportsGitsOwnErrorWhenThePushPrintsNoOutcome(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing.git")
	for _, test := range []struct{ name, pushURL, want string }{
		{name: "missing folder", pushURL: missing, want: "does not appear to be a git repository"},
		{name: "credential in the address", pushURL: "http://deploy-bot:s3cr3t-token@127.0.0.1:1/team/repo.git", want: "127.0.0.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			repository, _, config := syncRepositories(t)
			createSyncTask(t, repository, config, "Unpublishable")
			syncGit(t, repository.Root, "config", "remote.origin.pushurl", test.pushURL)

			result, err := repository.Push(context.Background(), config)
			if err == nil {
				t.Fatalf("Push() error = nil; result = %#v", result)
			}
			if strings.Contains(err.Error(), "push outcomes") {
				t.Fatalf("Push() error = %q, want Git's error rather than a count of outcomes", err)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Push() error = %q, want Git's own words containing %q", err, test.want)
			}
			if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "deploy-bot") {
				t.Fatalf("Push() error = %q, which still carries the credential", err)
			}
			if got := core.CategoryOf(err); got != core.CategoryOperational {
				t.Fatalf("Push() category = %q, want %q", got, core.CategoryOperational)
			}
		})
	}
}

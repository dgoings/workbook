package projection

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

// The projection is the read model a mutation resolves its parent through, so a
// snapshot served from here has to carry every assignment the checkpoint did —
// principal, label, creator and creation time alike.
//
// The hazard this guards is not a missing column in a report. A parent snapshot
// that had silently lost its assignments would fold into a checkpoint with
// everybody's assignments dropped, and that checkpoint would be published: the
// Git compare-and-swap would see nothing wrong, because the head did not move.
func TestProjectionRoundTripsAssignments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := testConfig()
	created := time.Date(2026, time.August, 13, 9, 30, 0, 0, time.UTC)
	assigned := testSnapshot("WB-01K0M6B8A4FTT8C39MXXYTW7D1", "head-assigned", "Assigned")
	assigned.State.Task.Assignments = []core.Assignment{
		{Principal: "dylan@example.com", Label: "impl-1", Creator: "sam@example.com", CreatedAt: created},
		{Principal: "sam@example.com", Creator: "sam@example.com", CreatedAt: created.Add(time.Minute)},
	}
	assigned.State.MinReader = 1
	unassigned := testSnapshot("WB-01K0M6B8A4FTT8C39MXXYTW7D2", "head-plain", "Plain")

	source := &staticHeadSource{
		heads: []gitstore.TaskHead{
			{TaskID: assigned.State.TaskID, ObjectID: assigned.Head},
			{TaskID: unassigned.State.TaskID, ObjectID: unassigned.Head},
		},
		snapshots: map[string]core.Snapshot{
			assigned.Head:   assigned,
			unassigned.Head: unassigned,
		},
	}
	store, err := openStoreForTest(t, ctx, source, config, filepath.Join(t.TempDir(), "cache.sqlite"))
	if err != nil {
		t.Fatalf("openStore() error = %v", err)
	}
	if _, err := store.Rebuild(ctx); err != nil {
		t.Fatalf("Rebuild() error = %v", err)
	}

	// The single-task path.
	got, err := store.Get(ctx, config, assigned.State.TaskID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	assertSameAssignments(t, "Get", got.State.Task.Assignments, assigned.State.Task.Assignments)

	// The whole-project path, which reads collections in bulk and joins them.
	snapshots, err := store.List(ctx, config)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	byID := make(map[string]core.Snapshot, len(snapshots))
	for _, snapshot := range snapshots {
		byID[snapshot.State.TaskID] = snapshot
	}
	assertSameAssignments(t, "List", byID[assigned.State.TaskID].State.Task.Assignments, assigned.State.Task.Assignments)

	// A task nobody assigned reads back as nil rather than as an empty slice.
	// Nil is the canonical empty list — the member is omitted from a stored
	// checkpoint — so a snapshot that spelled it differently would not compare
	// equal to the state a fold computes from the same history.
	for name, snapshot := range map[string]core.Snapshot{
		"Get":  mustGet(t, store, config, unassigned.State.TaskID),
		"List": byID[unassigned.State.TaskID],
	} {
		if snapshot.State.Task.Assignments != nil {
			t.Fatalf("%s assignments = %#v, want nil for a task nobody assigned", name, snapshot.State.Task.Assignments)
		}
	}
}

// The schema version has to move whenever the projected shape does, and this
// is what makes a revert of the constant fail rather than pass quietly.
//
// The table probe in requiredSchemaExists already catches a real cache written
// by an older build, because that cache has no task_assignments table — which
// is exactly why the constant needs its own test. Left to the probe alone, the
// constant could be reverted to "3" and nothing would notice, and the next
// change that alters a *column* rather than adding a table would ship with a
// stale stamp and no probe to save it.
//
// So this stamps the previous version onto an otherwise-current cache and
// requires it to be discarded. With the constant at "18" the stamp mismatches
// and the cache is rebuilt; revert it to "17" and the stamp matches, the cache
// survives, and this fails.
//
// The versions each release moved it for: "4" was assignments, "5" the comment
// thread, the attachment list, and the operation payload that records them,
// "6" the drop compaction records on an attachment it did not keep, "7" the
// compactedFrom a checkpoint leaves on every later state, "8" the due
// date, "9" the relic tables, "10" the relic links, "11" relic
// conformance, "12" links to relics with their seen versions and
// pointers, "13" a relic's compaction and the dates of its dropped parts,
// "14" relic judgments that cover links and the built-in schemas, "15"
// the merge a description.merge operation row records, "16" the record of
// a relic history Git cut short, "17" the pack version on each relic
// operation row, and "18" the record of damaged tasks.
func TestACacheStampedWithThePreviousSchemaVersionIsDiscarded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := testConfig()
	// Belt and braces: the behavioural half below is what actually pins the
	// stamp, and this says out loud which version it is pinned against.
	if schemaVersion != "18" {
		t.Fatalf("schemaVersion = %q, want \"18\"; recording damaged tasks moved it there", schemaVersion)
	}
	snapshot := testSnapshot("WB-01K0M6B8A4FTT8C39MXXYTW7D1", "head-stamped", "Stamped")
	snapshot.State.Task.Assignments = []core.Assignment{
		{Principal: "dylan@example.com", Creator: "dylan@example.com", CreatedAt: time.Now().UTC()},
	}
	source := &staticHeadSource{
		heads:     []gitstore.TaskHead{{TaskID: snapshot.State.TaskID, ObjectID: snapshot.Head}},
		snapshots: map[string]core.Snapshot{snapshot.Head: snapshot},
	}
	cachePath := filepath.Join(t.TempDir(), "cache.sqlite")
	store, err := openStoreForTest(t, ctx, source, config, cachePath)
	if err != nil {
		t.Fatalf("openStore() error = %v", err)
	}
	if _, err := store.Rebuild(ctx); err != nil {
		t.Fatalf("Rebuild() error = %v", err)
	}

	// Age the stamp without touching the tables, which is the one thing the
	// probe cannot see.
	if _, err := store.db.ExecContext(ctx,
		`UPDATE projection_meta SET value = '17' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("age the schema stamp: %v", err)
	}
	// A row the source no longer serves, so a rebuild is observable.
	if _, err := store.db.ExecContext(ctx,
		`UPDATE tasks SET title = 'Stale title' WHERE task_id = ?`, snapshot.State.TaskID); err != nil {
		t.Fatalf("dirty the cached row: %v", err)
	}

	reopened, err := openStoreForTest(t, ctx, source, config, cachePath)
	if err != nil {
		t.Fatalf("openStore(reopened) error = %v", err)
	}
	got, err := reopened.Get(ctx, config, snapshot.State.TaskID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.State.Task.Title != snapshot.State.Task.Title {
		t.Fatalf("title = %q, want the rebuilt %q; a cache stamped with an older schema version must be discarded",
			got.State.Task.Title, snapshot.State.Task.Title)
	}
}

func mustGet(t *testing.T, store *Store, config core.ProjectConfig, taskID string) core.Snapshot {
	t.Helper()
	snapshot, err := store.Get(context.Background(), config, taskID)
	if err != nil {
		t.Fatalf("Get(%s) error = %v", taskID, err)
	}
	return snapshot
}

func assertSameAssignments(t *testing.T, path string, got, want []core.Assignment) {
	t.Helper()
	if !core.SameAssignments(got, want) {
		t.Fatalf("%s assignments = %#v, want %#v", path, got, want)
	}
	// Equality by value is not enough: the ordering has to be the checkpoint's,
	// because two clones comparing checkpoints compare bytes.
	values := make([]string, len(got))
	for index, assignment := range got {
		values[index] = assignment.Value()
	}
	wanted := make([]string, len(want))
	for index, assignment := range want {
		wanted[index] = assignment.Value()
	}
	if !reflect.DeepEqual(values, wanted) {
		t.Fatalf("%s assignment order = %#v, want %#v", path, values, wanted)
	}
}

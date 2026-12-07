package gitstore

import (
	"context"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// A conflict names the parked ref its reconciliation wrote and the commit it
// wrote there, and ParkedRefHolds answers for that pair: true while the ref
// holds the commit, false once it is dismissed, and still false when a later
// reconciliation reuses the name for a different edit.
func TestConflictNamesTheParkedTipThatParkedRefHoldsAnswersFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const alice, contributor = "alice@client.example", "sam@client.example"
	board, cli, config := syncRepositories(t)
	task := createSyncTask(t, board, config, "Contested")
	if _, err := board.Sync(ctx, config); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Fetch(ctx, config); err != nil {
		t.Fatal(err)
	}
	describeSyncTask(t, cli, config, contributor, task.ID, "The contributor's text")
	if _, err := cli.Push(ctx, config); err != nil {
		t.Fatal(err)
	}
	describeSyncTask(t, board, config, alice, task.ID, "Alice's text")
	result, err := board.Sync(ctx, config)
	if core.CategoryOf(err) != core.CategoryConflict {
		t.Fatalf("Sync() error = %v, want the conflict", err)
	}
	conflicts := append(append([]core.Conflict{}, result.Fetch.Conflicts...), result.Push.Conflicts...)
	if len(conflicts) != 1 {
		t.Fatalf("conflicts = %#v, want one", conflicts)
	}
	conflict := conflicts[0]
	if conflict.ParkedRef != reconciledRefPrefix+task.ID+"/0" || conflict.Parked == "" {
		t.Fatalf("conflict names parked tip %q at %q, want %s0 and its commit", conflict.ParkedRef, conflict.Parked, reconciledRefPrefix+task.ID+"/")
	}
	if got := refValue(t, board, conflict.ParkedRef); got != conflict.Parked {
		t.Fatalf("%s = %s, want the conflict's %s", conflict.ParkedRef, got, conflict.Parked)
	}

	holds := func() bool {
		t.Helper()
		held, err := board.ParkedRefHolds(ctx, config, task.ID, conflict.ParkedRef, conflict.Parked)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if !holds() {
		t.Fatal("ParkedRefHolds() = false for the tip the conflict parked")
	}
	if err := board.DismissSetAside(ctx, config, task.ID, conflict.ParkedRef, conflict.Parked); err != nil {
		t.Fatal(err)
	}
	if holds() {
		t.Fatal("ParkedRefHolds() = true after the dismissal")
	}

	// The name is reused for another edit, as the next park on the task does.
	syncGit(t, board.Root, "update-ref", conflict.ParkedRef, conflict.Parked+"^")
	if holds() {
		t.Fatal("ParkedRefHolds() = true for a reused name holding a different edit")
	}
	if held, err := board.ParkedRefHolds(ctx, config, task.ID, conflict.ParkedRef, ""); err != nil || !held {
		t.Fatalf("ParkedRefHolds() by name alone = %v, %v, want true", held, err)
	}
	if held, err := board.ParkedRefHolds(ctx, config, task.ID, taskRefPrefix+task.ID, ""); err != nil || held {
		t.Fatalf("ParkedRefHolds() outside the parked namespace = %v, %v, want false", held, err)
	}
}

package gitstore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
)

// openSecondHandle opens another handle on repo's checkout, as a second
// process in the same folder would: a board's background fetch beside a fetch
// command.
func openSecondHandle(t *testing.T, repo *Repository, config core.ProjectConfig) *Repository {
	t.Helper()
	other, err := Open(context.Background(), repo.Root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded, err := other.LoadConfig(); err != nil || loaded != config {
		t.Fatalf("second handle config = (%#v, %v), want %#v", loaded, err, config)
	}
	return other
}

// raceFetchBefore makes repo's next ref transaction whose arguments contain
// marker run only after another handle on the same checkout has fetched in
// full, so the other fetch moves every ref first. It reports whether the
// other fetch ran.
func raceFetchBefore(t *testing.T, repo *Repository, config core.ProjectConfig, marker string) *bool {
	t.Helper()
	other := openSecondHandle(t, repo, config)
	// repo holds the clone's synchronization lock while its transaction
	// waits here, so the other fetch would wait out the lock's full patience
	// (30 seconds) before going ahead. It goes ahead at once instead: this is
	// the fetch the ref-move retry is for, one that runs without the lock.
	other.syncLock.notice = time.Hour
	other.syncLock.patience = time.Millisecond
	raced := false
	repo.commandObserver = func(args []string) {
		if raced || len(args) == 0 || args[0] != "update-ref" || !strings.Contains(strings.Join(args, " "), marker) {
			return
		}
		raced = true
		if result, err := other.Fetch(context.Background(), config); err != nil {
			t.Errorf("the other fetch failed: %v; result = %+v", err, result)
		}
	}
	return &raced
}

// Two fetches in one folder plan the same creates and fast-forwards. The one
// that commits second finds every ref already where it was going to put it,
// and succeeds rather than failing with "canonical task refs changed during
// fetch": that is what a fetch command run beside `workbook serve` met.
func TestFetchSucceedsWhenAnotherFetchInTheFolderMovedTheTaskRefsFirst(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	shared := createSyncTask(t, first, config, "Fetched by both")
	publishTaskRefs(t, first)
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	updateSyncTask(t, first, config, shared.ID, "Moved on origin")
	created := createSyncTask(t, first, config, "New on origin")
	publishTaskRefs(t, first)

	raced := raceFetchBefore(t, second, config, "workbook: fetch origin")
	result, err := second.Fetch(context.Background(), config)
	second.commandObserver = nil
	if !*raced {
		t.Fatal("the task transaction never ran")
	}
	if err != nil {
		t.Fatalf("Fetch() after the other fetch error = %v; result = %+v", err, result)
	}
	assertSyncOutcome(t, result, shared.ID, SyncFastForwarded)
	assertSyncOutcome(t, result, created.ID, SyncCreated)
	for _, id := range []string{shared.ID, created.ID} {
		if got, want := refValue(t, second, taskRefPrefix+id), refValue(t, first, taskRefPrefix+id); got != want {
			t.Fatalf("task %s ref = %s, want origin's %s", id, got, want)
		}
	}
}

// The same holds for relic refs, which a fetch moves in a transaction of its
// own after the task refs.
func TestFetchSucceedsWhenAnotherFetchInTheFolderMovedTheRelicRefsFirst(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	shared := sharedRelic(t, first, second, config, 1)
	edited := writeRelicChild(t, first, config, shared, nil, relicTitleSet(700001, "Changed on origin"))
	created := writeRelicRootNumbered(t, first, config, 2)
	publishRelicRefs(t, first)

	raced := raceFetchBefore(t, second, config, relicFetchReflogMessage)
	result, err := second.Fetch(context.Background(), config)
	second.commandObserver = nil
	if !*raced {
		t.Fatal("the relic transaction never ran")
	}
	if err != nil {
		t.Fatalf("Fetch() after the other fetch error = %v; result = %+v", err, result)
	}
	assertRelicSyncOutcome(t, result, shared.Operation.RelicID, SyncFastForwarded)
	assertRelicSyncOutcome(t, result, created.Operation.RelicID, SyncCreated)
	if got := relicRefHead(t, second, shared.Operation.RelicID); got != edited.Head {
		t.Fatalf("shared relic ref = %s, want origin's %s", got, edited.Head)
	}
	if got := relicRefHead(t, second, created.Operation.RelicID); got != created.Head {
		t.Fatalf("created relic ref = %s, want origin's %s", got, created.Head)
	}
}

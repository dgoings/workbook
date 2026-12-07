package projection

import (
	"context"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

// A task whose tip cannot be read is recorded as damaged, with the reason,
// by a rebuild and by a refresh alike, and every other task is held beside
// it. A full ID resolves; a prefix the damaged task matches is refused naming
// it; a read of the damaged task itself is refused naming it.
func TestTheIndexHoldsTheHealthyTasksBesideADamagedOne(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"rebuild", "refresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			repository, config := initializeWorkbook(t)
			healthy := createTaskWithIDs(t, repository, config, "Healthy",
				"01K0M6B8A4FTT8C39MXXYTW7A1", "01K0M6B8A4FTT8C39MXXYTW7A2", "01K0M6B8A4FTT8C39MXXYTW7A3")
			damaged := createTaskWithIDs(t, repository, config, "Damaged",
				"01K0M6B8A4FTT8C39MXXYTW7B1", "01K0M6B8A4FTT8C39MXXYTW7B2", "01K0M6B8A4FTT8C39MXXYTW7B3")
			store, err := openForTest(t, ctx, repository, config)
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			if mode == "refresh" {
				if _, err := store.Rebuild(ctx); err != nil {
					t.Fatalf("Rebuild() before the damage error = %v", err)
				}
			}
			blob := relicIndexGit(t, repository, []byte("not a commit\n"), "hash-object", "-w", "--stdin")
			relicIndexGit(t, repository, nil, "update-ref", "refs/workbook/tasks/"+damaged.ID, blob)
			if mode == "rebuild" {
				count, err := store.Rebuild(ctx)
				if err != nil || count != 1 {
					t.Fatalf("Rebuild() = %d, %v; want 1 task", count, err)
				}
			}

			listed, err := store.List(ctx, config)
			if err != nil || len(listed) != 1 || listed[0].State.TaskID != healthy.ID {
				t.Fatalf("List() = %d tasks, %v; want only %s", len(listed), err, healthy.ID)
			}
			recorded, err := store.DamagedTasks(ctx, config)
			if err != nil || len(recorded) != 1 || recorded[0].TaskID != damaged.ID || recorded[0].Head != blob || recorded[0].Reason == "" {
				t.Fatalf("DamagedTasks() = %+v, %v; want %s at %s with a reason", recorded, err, damaged.ID, blob)
			}
			if warning := DamagedTaskWarning(recorded[0]); warning.Code != core.WarningDamagedTask ||
				!strings.Contains(warning.Message, damaged.ID) {
				t.Fatalf("DamagedTaskWarning() = %+v", warning)
			}

			for _, typed := range []string{healthy.ID, strings.ToLower(healthy.ID)} {
				if got, err := store.Resolve(ctx, config, typed); err != nil || got != healthy.ID {
					t.Fatalf("Resolve(%q) = %q, %v; want %s", typed, got, err, healthy.ID)
				}
			}
			if _, err := store.Resolve(ctx, config, "wb-01"); core.CategoryOf(err) != core.CategoryCorruptData ||
				!strings.Contains(err.Error(), damaged.ID) {
				t.Fatalf("Resolve(wb-01) error = %v; want corrupt-data naming %s", err, damaged.ID)
			}
			if _, err := store.Get(ctx, config, healthy.ID); err != nil {
				t.Fatalf("Get(healthy) error = %v", err)
			}
			if _, err := store.Get(ctx, config, damaged.ID); core.CategoryOf(err) != core.CategoryCorruptData ||
				!strings.Contains(err.Error(), damaged.ID) || !strings.Contains(err.Error(), "workbook validate") {
				t.Fatalf("Get(damaged) error = %v; want corrupt-data naming it", err)
			}

			// Damaged again at another head: the record follows the ref.
			other := relicIndexGit(t, repository, []byte("still not a commit\n"), "hash-object", "-w", "--stdin")
			relicIndexGit(t, repository, nil, "update-ref", "refs/workbook/tasks/"+damaged.ID, other)
			if recorded, err := store.DamagedTasks(ctx, config); err != nil || len(recorded) != 1 || recorded[0].Head != other {
				t.Fatalf("DamagedTasks() after the ref moved = %+v, %v; want %s at %s", recorded, err, damaged.ID, other)
			}
		})
	}
}

// A full task ID is resolved from its own ref: no task tip is read.
func TestResolvingAFullIDReadsNoTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repository, config := initializeWorkbook(t)
	task := createTaskWithIDs(t, repository, config, "Named",
		"01K0M6B8A4FTT8C39MXXYTW7A1", "01K0M6B8A4FTT8C39MXXYTW7A2", "01K0M6B8A4FTT8C39MXXYTW7A3")
	source := &tipCountingSource{repositorySource: repositorySource{repository: repository}}
	store, err := openStoreForTest(t, ctx, source, config, t.TempDir()+"/cache.sqlite")
	if err != nil {
		t.Fatalf("openStore() error = %v", err)
	}
	if _, err := store.Rebuild(ctx); err != nil {
		t.Fatalf("Rebuild() error = %v", err)
	}
	source.reads = 0
	if got, err := store.Resolve(ctx, config, task.ID); err != nil || got != task.ID {
		t.Fatalf("Resolve() = %q, %v", got, err)
	}
	if source.reads != 0 {
		t.Fatalf("Resolve(full ID) read %d tip batches, want none", source.reads)
	}
}

type tipCountingSource struct {
	repositorySource
	reads int
}

func (s *tipCountingSource) ReadTaskHeads(ctx context.Context, config core.ProjectConfig, heads []gitstore.TaskHead) ([]core.Snapshot, error) {
	s.reads++
	return s.repositorySource.ReadTaskHeads(ctx, config, heads)
}

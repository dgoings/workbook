package projection

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
)

// OpenForReading uses the shared cache when its folder can be written. When it
// cannot, it builds a cache of its own in a temporary folder, writes nothing
// to the shared one, answers from the task refs, and its Close removes the
// temporary folder.
func TestOpenForReadingBuildsAPrivateCacheWhenTheFolderIsReadOnly(t *testing.T) {
	t.Parallel()
	repository, config := initializeWorkbook(t)
	ctx := context.Background()
	task := createTask(t, repository, config, "Readable")

	shared, unwritable, err := OpenForReading(ctx, repository, config)
	if err != nil {
		t.Fatal(err)
	}
	if unwritable != "" || shared.CachePath() != filepath.Join(repository.CommonGitDir, "workbook", cacheFilename) {
		t.Fatalf("writable folder: cache %s, unwritable %q", shared.CachePath(), unwritable)
	}
	want, err := shared.Get(ctx, config, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := shared.Close(); err != nil {
		t.Fatal(err)
	}

	folder := filepath.Join(repository.CommonGitDir, "workbook")
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(folder, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(folder, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
	if probe, err := os.CreateTemp(folder, "probe"); err == nil {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		testenv.MissingCapability(t, "a read-only directory is writable here (running as root?)")
	}

	store, unwritable, err := OpenForReading(ctx, repository, config)
	if err != nil {
		t.Fatal(err)
	}
	if unwritable != folder {
		t.Fatalf("unwritable = %q, want %q", unwritable, folder)
	}
	private := filepath.Dir(store.CachePath())
	got, err := store.Get(ctx, config, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.State.Task.Title != want.State.Task.Title {
		t.Fatalf("Get() from the private cache = %+v, want %+v", got, want)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatalf("the temporary cache folder %s is still there after Close: %v", private, err)
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 0 {
		t.Fatalf("the read-only folder holds %v (%v), want nothing", entries, err)
	}
}

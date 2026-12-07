package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// holdSyncLock takes second's synchronization lock through a handle of its
// own, as another process would, and returns the release.
func holdSyncLock(t *testing.T, root string) func() {
	t.Helper()
	holder, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	_, release, err := holder.acquireSyncLock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			release()
		}
	})
	return func() {
		if !released {
			released = true
			release()
		}
	}
}

// A synchronization that finds the lock held waits, says after the notice
// delay whom it is waiting for, and once the holder lets go runs under the
// lock with no warning.
func TestSyncLockWaitsForItsHolderAndSaysWhom(t *testing.T) {
	t.Parallel()
	_, second, config := syncRepositories(t)
	release := holdSyncLock(t, second.Root)
	var notices bytes.Buffer
	second.SyncNotices = &notices
	second.syncLock.notice = 50 * time.Millisecond
	second.syncLock.patience = time.Minute

	done := make(chan error, 1)
	go func() {
		_, err := second.Fetch(context.Background(), config)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("fetch returned %v while the lock was held", err)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fetch after the holder let go: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("fetch did not finish after the holder let go")
	}
	want := fmt.Sprintf("workbook: waiting for process %d (workbook", os.Getpid())
	if got := notices.String(); !strings.HasPrefix(got, want) || strings.Count(got, "\n") != 1 ||
		!strings.Contains(got, "going ahead without it after 1m0s") || strings.Contains(got, "warning") {
		t.Fatalf("notices = %q, want one line starting %q", got, want)
	}
}

// A holder that never lets go — a fetch hung on an unreachable host — costs a
// synchronization the patience and no more: it then goes on without the lock,
// as every synchronization did before the lock existed, and succeeds.
func TestSyncLockGoesOnWithoutAHolderThatNeverLetsGo(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	task := createSyncTask(t, first, config, "Published while the lock is held")
	if _, err := first.Push(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	holdSyncLock(t, second.Root)
	var notices bytes.Buffer
	second.SyncNotices = &notices
	second.syncLock.notice = 50 * time.Millisecond
	second.syncLock.patience = 400 * time.Millisecond

	started := time.Now()
	if _, err := second.Sync(context.Background(), config); err != nil {
		t.Fatalf("sync past a stuck holder: %v", err)
	}
	if waited := time.Since(started); waited < 400*time.Millisecond {
		t.Fatalf("sync took %v, want it to wait out the patience first", waited)
	}
	if _, found, err := second.taskRef(context.Background(), task.ID); err != nil || !found {
		t.Fatalf("the sync did not fetch %s: found %v, %v", task.ID, found, err)
	}
	lines := strings.Split(strings.TrimSuffix(notices.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "workbook: waiting for process ") ||
		!strings.HasPrefix(lines[1], "workbook: warning: process ") ||
		!strings.Contains(lines[1], "for over 400ms; going ahead without waiting") {
		t.Fatalf("notices = %q, want the wait and then the warning", notices.String())
	}
}

// Ctrl-C ends the wait: the synchronization stops with an error and runs
// nothing.
func TestSyncLockWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	_, second, config := syncRepositories(t)
	holdSyncLock(t, second.Root)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	result, err := second.Fetch(ctx, config)
	if !errors.Is(err, context.DeadlineExceeded) || result.Status != SyncPhaseFailed {
		t.Fatalf("fetch = %+v, %v; want a failed phase ending with the context", result, err)
	}
}

// A file system that cannot lock files is no reason to stop synchronizing:
// each synchronization goes on without the lock, and the handle says so once.
func TestSyncLockUnsupportedGoesOnWithOneWarning(t *testing.T) {
	t.Parallel()
	_, second, config := syncRepositories(t)
	var notices bytes.Buffer
	second.SyncNotices = &notices
	second.syncLock.try = func(string) (*os.File, bool, error) {
		return nil, false, fmt.Errorf("%w: operation not supported", errSyncLockUnsupported)
	}
	for round := 0; round < 2; round++ {
		if _, err := second.Sync(context.Background(), config); err != nil {
			t.Fatalf("sync %d without locking: %v", round, err)
		}
	}
	if got := notices.String(); strings.Count(got, "\n") != 1 ||
		!strings.Contains(got, "workbook: warning: cannot lock ") ||
		!strings.Contains(got, "synchronizing without taking turns") {
		t.Fatalf("notices = %q, want one warning", got)
	}
}

// reset leaves the lock file, which another process may hold, and removes
// every other cache.
func TestResetCachesLeaveTheSyncLock(t *testing.T) {
	t.Parallel()
	_, second, config := syncRepositories(t)
	if _, err := second.Fetch(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(second.CommonGitDir, "workbook")
	if err := os.WriteFile(filepath.Join(directory, "other.cache"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, _, err := second.removeCaches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range removed {
		if filepath.Base(path) == syncLockFilename {
			t.Fatalf("reset removed %s", path)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != syncLockFilename {
		t.Fatalf("left in %s: %v, want only %s", directory, entries, syncLockFilename)
	}
}

// A status change's publication takes turns with the clone's other
// synchronizations. A board publishes a status change inline while its own
// watcher may be synchronizing the same clone, and both push the
// configuration ref: without the lock the slower push found origin already at
// the head it was sending and was refused, and the board warned that a change
// origin already held had not been published.
func TestPushConfigTakesTurnsWithOtherSynchronizations(t *testing.T) {
	t.Parallel()
	first, _, config := syncRepositories(t)
	written := writeConfig(t, first, config, configOperations(renameOperation("ready", "todo"))...)
	release := holdSyncLock(t, first.Root)
	first.SyncNotices = io.Discard
	first.syncLock.patience = time.Minute

	type outcome struct {
		result *SyncConfigResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := first.PushConfig(context.Background(), config)
		done <- outcome{result, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("PushConfig() = %#v, %v while another synchronization held the lock", got.result, got.err)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	select {
	case got := <-done:
		if got.err != nil || got.result == nil || got.result.Status != SyncConfigPublished || got.result.Head != written.Head {
			t.Fatalf("PushConfig() after the holder let go = %#v, %v; want the ledger published", got.result, got.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("PushConfig() did not finish after the holder let go")
	}
}

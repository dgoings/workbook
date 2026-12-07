package gitstore

import (
	"context"
	"os"
	"path/filepath"

	"github.com/dgoings/workbook/internal/core"
)

// syncLockFilename names the file whose lock one synchronization of a
// repository holds at a time. It lives with Workbook's other caches under the
// common Git directory, so every worktree of a clone shares it, and `workbook
// reset` removes it with them; the next synchronization creates it again.
const syncLockFilename = "sync.lock"

// syncLockHeld marks a context whose caller already holds the repository's
// synchronization lock, so a synchronization that runs another inside it does
// not wait on itself.
type syncLockHeld struct{ commonGitDir string }

// acquireSyncLock waits for and takes the exclusive lock that serializes
// Fetch, Push and Sync on one repository across processes and handles.
//
// Two synchronizations of one clone at once — a board's watcher and a
// `workbook fetch` typed in the same folder, or two commands started together —
// both move the same remote-tracking and canonical refs. Git checks each ref's
// old value under its lock, so the slower one finds a ref the faster one has
// already moved and fails ("cannot lock ref ...: is at X but expected Y"), and
// the canonical compare-and-swap that follows fails the same way, though the
// refs already hold what both were fetching. Taking turns costs the second one
// a wait and nothing else: it then finds the work done.
//
// The lock is advisory and released when its file closes, so a crashed holder
// never wedges the next run. It binds only Workbook's own synchronizations; a
// mutation's compare-and-swap is unaffected, and a hand-run `git fetch` is not
// excluded.
func (r *Repository) acquireSyncLock(ctx context.Context) (context.Context, func(), error) {
	held := syncLockHeld{commonGitDir: r.CommonGitDir}
	if ctx.Value(held) != nil {
		return ctx, func() {}, nil
	}
	directory := filepath.Join(r.CommonGitDir, "workbook")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return ctx, nil, core.Wrap(core.CategoryOperational, "cannot create Workbook's cache directory", err)
	}
	lock, err := lockSyncFile(ctx, filepath.Join(directory, syncLockFilename))
	if err != nil {
		return ctx, nil, core.Wrap(core.CategoryOperational, "cannot wait for this repository's other synchronization", err)
	}
	return context.WithValue(ctx, held, true), func() { unlockSyncFile(lock) }, nil
}

package gitstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dgoings/workbook/internal/core"
)

// syncLockFilename names the file whose lock one synchronization of a
// repository holds at a time. It lives with Workbook's other caches under the
// common Git directory, so every worktree of a clone shares it. `workbook
// reset` leaves it there (see localResetCaches).
const syncLockFilename = "sync.lock"

const (
	// defaultSyncLockNotice is how long a synchronization waits in silence. A
	// fetch and push of a clone take well under a second on a reachable
	// remote, so a wait past this is one a person would otherwise read as a
	// hang.
	defaultSyncLockNotice = time.Second
	// defaultSyncLockPatience bounds the wait. It is many times a normal
	// round, so a slow but working synchronization is still waited for, and it
	// is short enough that a holder stuck on an unreachable host or an unseen
	// credential prompt costs a command half a minute rather than forever.
	// Past it the synchronization goes on without the lock, which is how every
	// synchronization ran before the lock existed: it may fail on a ref the
	// holder is also moving, and it can never be wedged.
	defaultSyncLockPatience = 30 * time.Second
	syncLockPoll            = 10 * time.Millisecond
)

// syncLockState is a Repository's lock configuration. The zero value is the
// production behavior; tests in this package shorten the waits and replace
// the platform lock.
type syncLockState struct {
	notice   time.Duration
	patience time.Duration
	// try, when set, replaces trySyncLockFile.
	try func(path string) (*os.File, bool, error)

	warnOnce sync.Once
}

// syncLockHolder is what a holder writes into the lock file, so a waiter can
// say who it is waiting for.
type syncLockHolder struct {
	PID     int       `json:"pid"`
	Command string    `json:"command,omitempty"`
	Since   time.Time `json:"since"`
}

// syncLockHeld marks a context whose caller already holds the repository's
// synchronization lock, or decided to go on without it, so a synchronization
// that runs another inside it does not wait on itself.
type syncLockHeld struct{ commonGitDir string }

// acquireSyncLock waits for and takes the exclusive lock that serializes
// Fetch, FetchTasks, Push, PushTask(s), PushRelic and Sync on one repository
// across processes and handles.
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
// The lock never makes a synchronization worse off than it was without one.
// After a second of waiting it says on SyncNotices who it is waiting for, and
// after defaultSyncLockPatience it goes on without the lock, saying so. A file
// system that cannot lock, or a lock file that cannot be opened, is warned
// about once per handle and synchronized without the lock. Only a cancelled
// context ends the wait with an error.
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
	marked := context.WithValue(ctx, held, true)
	notices := r.SyncNotices
	if notices == nil {
		notices = io.Discard
	}
	notice, patience := r.syncLock.notice, r.syncLock.patience
	if notice <= 0 {
		notice = defaultSyncLockNotice
	}
	if patience <= 0 {
		patience = defaultSyncLockPatience
	}
	try := r.syncLock.try
	if try == nil {
		try = trySyncLockFile
	}

	directory := filepath.Join(r.CommonGitDir, "workbook")
	path := filepath.Join(directory, syncLockFilename)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		r.warnSyncUnlocked(notices, path, err)
		return marked, func() {}, nil
	}
	started := time.Now()
	noticed := false
	for {
		lock, acquired, err := try(path)
		if err != nil {
			r.warnSyncUnlocked(notices, path, err)
			return marked, func() {}, nil
		}
		if acquired {
			recordSyncLockHolder(lock)
			return marked, func() { unlockSyncFile(lock) }, nil
		}
		waited := time.Since(started)
		if waited >= patience {
			fmt.Fprintf(notices, "workbook: warning: %s has held this repository's synchronization for over %s; "+
				"going ahead without waiting, so this run may fail on a ref it is also moving\n",
				describeSyncLockHolder(path), patience)
			return marked, func() {}, nil
		}
		if !noticed && waited >= notice {
			noticed = true
			fmt.Fprintf(notices, "workbook: waiting for %s to finish synchronizing this repository; "+
				"going ahead without it after %s\n", describeSyncLockHolder(path), patience)
		}
		timer := time.NewTimer(syncLockPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx, nil, core.Wrap(core.CategoryOperational,
				"stopped waiting for this repository's other synchronization", ctx.Err())
		case <-timer.C:
		}
	}
}

// warnSyncUnlocked says once per handle that synchronizations go on without
// the lock, which is how they ran before it existed. A watcher would otherwise
// repeat it every round.
func (r *Repository) warnSyncUnlocked(notices io.Writer, path string, err error) {
	r.syncLock.warnOnce.Do(func() {
		fmt.Fprintf(notices, "workbook: warning: cannot lock %s (%v); "+
			"synchronizing without taking turns with other Workbook processes\n", path, err)
	})
}

// recordSyncLockHolder writes who holds the lock into the lock file. It is
// best-effort: a waiter that cannot read it says "another Workbook process".
func recordSyncLockHolder(lock *os.File) {
	command := "workbook"
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		// Only the subcommand: later arguments can carry an address with a
		// credential in it.
		command += " " + os.Args[1]
	}
	document, err := json.Marshal(syncLockHolder{PID: os.Getpid(), Command: command, Since: time.Now().UTC()})
	if err != nil {
		return
	}
	if err := lock.Truncate(0); err != nil {
		return
	}
	_, _ = lock.WriteAt(append(document, '\n'), 0)
}

// describeSyncLockHolder names the process holding the lock at path, as far as
// its record says.
func describeSyncLockHolder(path string) string {
	contents, err := os.ReadFile(path)
	if err != nil {
		return "another Workbook process"
	}
	var holder syncLockHolder
	if json.Unmarshal(contents, &holder) != nil || holder.PID <= 0 {
		return "another Workbook process"
	}
	description := fmt.Sprintf("process %d", holder.PID)
	if holder.Command != "" {
		description += " (" + holder.Command
		if !holder.Since.IsZero() {
			description += ", since " + holder.Since.Local().Format(time.TimeOnly)
		}
		description += ")"
	}
	return description
}

// errSyncLockUnsupported reports a file system that cannot lock files.
var errSyncLockUnsupported = errors.New("file locking is not supported here")

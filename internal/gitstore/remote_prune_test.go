package gitstore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
)

// A shared bare remote can be left with a task ref naming a commit it does
// not hold. Workbook cannot cause that: receive-pack checks that every object
// a ref update needs is present before it accepts the push, and refuses the
// push otherwise. What can cause it is the remote's own Git deleting objects
// in the moment between a push storing them and the push moving its ref: at
// that moment the new commit is in the object store but nothing reaches it
// yet, so a prune that runs then sees an unreachable object.
//
// Git's default grace period (gc.pruneExpire, two weeks) keeps such a fresh
// object, so a gc in that window is harmless. A prune with no grace period --
// gc.pruneExpire=now, `git gc --prune=now`, `git prune` -- deletes it, and the
// ref lands on a missing commit. After that every clone's fetch of the task
// namespace fails with "upload-pack: not our ref", so `workbook sync` fails
// everywhere until the remote is repaired.
//
// The race is made deterministic here with a reference-transaction hook on the
// bare remote: Git runs it with the ref locked and the pushed objects already
// moved out of quarantine, which is exactly that window, so the hook runs the
// maintenance command there every time rather than by luck. The test pins
// what docs/hosting.md says: the default grace period survives the window, a
// zero grace period does not unless the remote keeps every push as a pack
// (receive.unpackLimit=1), and the documented repair -- delete
// the broken ref at the remote, then sync from a clone that holds the commit
// -- republishes the task.
func TestRemotePruneDuringPushLeavesTaskRefOnMissingCommit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		maintenance string
		// unpackLimit, when set, is the remote's receive.unpackLimit.
		unpackLimit string
		survives    bool
	}{
		{name: "default grace period", maintenance: "git gc --quiet", survives: true},
		{name: "zero grace period", maintenance: "git -c gc.pruneExpire=now gc --quiet", survives: false},
		{name: "zero grace period with git prune", maintenance: "git prune --expire=now", survives: false},
		// Git keeps a push it stores as a pack, rather than as loose
		// objects, with a .keep file until the push has moved its refs,
		// and no repack or prune removes a kept pack. A Workbook push is a
		// few objects, far under the default limit of 100, so it arrives
		// loose unless the remote sets the limit to 1.
		{name: "zero grace period with every push kept as a pack", maintenance: "git -c gc.pruneExpire=now gc --quiet", unpackLimit: "1", survives: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			first, second, config := syncRepositories(t)
			origin := syncGit(t, first.Root, "config", "remote.origin.url")
			if tc.unpackLimit != "" {
				syncGit(t, origin, "config", "receive.unpackLimit", tc.unpackLimit)
			}
			task := createSyncTask(t, first, config, "Pushed while the remote prunes")
			ref := taskRefPrefix + task.ID
			head := refValue(t, first, ref)

			marker := filepath.Join(t.TempDir(), "maintenance-ran")
			hook := "#!/bin/sh\n" +
				"[ \"$1\" = prepared ] || exit 0\n" +
				"grep -q '" + ref + "' || exit 0\n" +
				"unset GIT_DIR GIT_QUARANTINE_PATH GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES\n" +
				"cd '" + origin + "' || exit 0\n" +
				tc.maintenance + " >/dev/null 2>&1\n" +
				"echo ran > '" + marker + "'\n" +
				"exit 0\n"
			hookPath := filepath.Join(origin, "hooks", "reference-transaction")
			testenv.WriteExecutable(t, hookPath, []byte(hook))

			if _, err := first.Push(ctx, config); err != nil {
				t.Fatalf("Push() error = %v", err)
			}
			if err := os.Remove(hookPath); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("the remote's maintenance did not run inside the push: %v", err)
			}
			if got := syncGit(t, origin, "rev-parse", "--verify", ref); got != head {
				t.Fatalf("remote %s = %s, want the pushed tip %s", ref, got, head)
			}

			present := exec.Command("git", "-C", origin, "cat-file", "-e", head+"^{commit}").Run() == nil
			if present != tc.survives {
				t.Fatalf("remote holds pushed commit %s = %t, want %t", head, present, tc.survives)
			}
			if tc.survives {
				if _, err := second.Sync(ctx, config); err != nil {
					t.Fatalf("second Sync() error = %v", err)
				}
				if got := refValue(t, second, ref); got != head {
					t.Fatalf("second %s = %s, want %s", ref, got, head)
				}
				return
			}

			_, err := second.Sync(ctx, config)
			if err == nil || !strings.Contains(err.Error(), "not our ref") {
				t.Fatalf("second Sync() against the broken remote error = %v, want the fetch to fail with \"not our ref\"", err)
			}

			// The repair docs/hosting.md gives: delete the broken ref at the
			// remote, then sync from a clone that still holds the commit.
			syncGit(t, first.Root, "push", "origin", "--delete", ref)
			if _, err := first.Sync(ctx, config); err != nil {
				t.Fatalf("first Sync() after deleting the broken ref error = %v", err)
			}
			if err := exec.Command("git", "-C", origin, "cat-file", "-e", head+"^{commit}").Run(); err != nil {
				t.Fatalf("remote still lacks %s after the repair: %v", head, err)
			}
			if _, err := second.Sync(ctx, config); err != nil {
				t.Fatalf("second Sync() after the repair error = %v", err)
			}
			if got := refValue(t, second, ref); got != head {
				t.Fatalf("second %s after the repair = %s, want %s", ref, got, head)
			}
		})
	}
}

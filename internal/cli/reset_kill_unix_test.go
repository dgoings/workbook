//go:build !windows

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/testenv"
)

// A reset killed while `git bundle create` is writing, the command and Git
// together as a closed terminal or the out-of-memory killer would take them,
// removes nothing, and the same command run again finishes it with a bundle
// that verifies.
//
// The `git bundle create` that is killed is the real one. Only the
// pack-objects child it starts to write the pack is replaced, by one that
// writes a few bytes and stops, so the kill lands with Git holding its lock on
// a half-written bundle and what it leaves behind is what Git itself leaves.
// Git looks for that child in GIT_EXEC_PATH first, which is what puts the
// replacement in its way.
func TestResetKilledDuringGitBundleCreateIsFinishedByRunningItAgain(t *testing.T) {
	t.Parallel()
	binary := buildWorkbookBinary(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		testenv.MissingCapability(t, "git is not installed: %v", err)
	}
	shim := t.TempDir()
	testenv.WriteExecutable(t, filepath.Join(shim, "git"), []byte(`#!/bin/sh
case " $* " in
" pack-objects "*) printf PACK; exec sleep 600 ;;
*" bundle create "*) GIT_EXEC_PATH='`+shim+`' exec '`+realGit+`' "$@" ;;
*) exec '`+realGit+`' "$@" ;;
esac
`))

	for _, place := range []string{"--backup file", "default place"} {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			repository := initializedRepository(t)
			code, stdout, stderr := run(t, repository, "create", "Kept in the bundle", "--no-sync", "--json")
			if code != 0 {
				t.Fatalf("create = (%d, %q, %q)", code, stdout, stderr)
			}
			task := decodeMutationTask(t, stdout, "create")
			before := cliGitOutput(t, repository, "for-each-ref", "--format=%(refname) %(objectname)", "refs/workbook/")

			args := []string{"reset", "--json"}
			directory := filepath.Join(repository, ".git", "workbook-archive")
			if place == "--backup file" {
				directory = t.TempDir()
				args = append(args, "--backup", filepath.Join(directory, "kept.bundle"))
			}

			killed := exec.Command(binary, args...)
			killed.Dir = repository
			killed.Env = append(os.Environ(), "PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"))
			killed.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := killed.Start(); err != nil {
				t.Fatalf("start reset: %v", err)
			}
			group := killed.Process.Pid
			t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
			// The replacement's few bytes in Git's lock file say the bundle
			// is being written.
			deadline := time.Now().Add(60 * time.Second)
			for {
				locks, err := filepath.Glob(filepath.Join(directory, "*.lock"))
				if err != nil {
					t.Fatal(err)
				}
				if len(locks) == 1 {
					if contents, err := os.ReadFile(locks[0]); err == nil && strings.HasSuffix(string(contents), "PACK") {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatal("git bundle create never started writing")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := syscall.Kill(-group, syscall.SIGKILL); err != nil {
				t.Fatalf("kill reset: %v", err)
			}
			var exit *exec.ExitError
			if err := killed.Wait(); !errors.As(err, &exit) {
				t.Fatalf("the killed reset exited with %v, want a signal", err)
			}
			if bundles, _ := filepath.Glob(filepath.Join(directory, "*.bundle")); len(bundles) != 0 {
				t.Fatalf("the killed reset published %v", bundles)
			}
			if got := cliGitOutput(t, repository, "rev-parse", "refs/workbook/tasks/"+task.ID); got != task.Head {
				t.Fatalf("the killed reset moved the task ref to %q", got)
			}

			code, stdout, stderr = run(t, repository, args...)
			if code != 0 {
				t.Fatalf("reset after the kill = (%d, %q, %q)", code, stdout, stderr)
			}
			var summary struct {
				Bundle string `json:"bundle"`
			}
			if err := json.Unmarshal(assertJSONResult(t, stdout, "reset").Data, &summary); err != nil {
				t.Fatal(err)
			}
			cliGit(t, repository, "bundle", "verify", summary.Bundle)
			heads := cliGitOutput(t, repository, "bundle", "list-heads", summary.Bundle)
			for _, line := range strings.Split(before, "\n") {
				name, objectID, _ := strings.Cut(line, " ")
				if name != "" && !strings.Contains(heads, objectID+" "+name) {
					t.Fatalf("the bundle lacks %s at %s:\n%s", name, objectID, heads)
				}
			}
			if left := cliGitOutput(t, repository, "for-each-ref", "refs/workbook/"); left != "" {
				t.Fatalf("refs left after the reset: %s", left)
			}
		})
	}
}

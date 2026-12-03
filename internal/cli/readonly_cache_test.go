package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
)

// A checkout whose cache folder cannot be written, a read-only mount or a
// folder another user owns, still reads its tasks: list and show answer from
// Git exactly as a writable checkout does, and say once on stderr that the
// cache is not in use. A command that has to write the cache still fails, and
// says why.
func TestTaskReadsAnswerFromGitWhenTheCacheFolderIsReadOnly(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	var taskID string
	for _, title := range []string{"First", "Second"} {
		code, stdout, stderr := run(t, repository, "create", title, "--no-sync", "--json")
		if code != 0 {
			t.Fatalf("create %s = (%d, %q, %q)", title, code, stdout, stderr)
		}
		taskID = decodeMutationTask(t, stdout, "create").ID
	}
	compactRun(t, repository, "update", taskID, "--status", "in-progress", "--no-sync")

	reads := [][]string{
		{"list", "--json"},
		{"list"},
		{"show", taskID, "--json"},
		{"show", taskID, "--history", "--json"},
	}
	want := make([]string, len(reads))
	for index, args := range reads {
		code, stdout, stderr := run(t, repository, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v with a writable cache = (%d, %q, %q)", args, code, stdout, stderr)
		}
		want[index] = stdout
	}

	cache := filepath.Join(repository, ".git", "workbook")
	entries, err := os.ReadDir(cache)
	if err != nil {
		t.Fatalf("read the cache folder: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "cache.sqlite") {
			if err := os.Remove(filepath.Join(cache, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Chmod(cache, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cache, 0o755) })
	if probe, err := os.CreateTemp(cache, "probe"); err == nil {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		testenv.MissingCapability(t, "a read-only directory is writable here (running as root?)")
	}

	for index, args := range reads {
		code, stdout, stderr := run(t, repository, args...)
		if code != 0 {
			t.Fatalf("%v with a read-only cache folder = (%d, %q, %q)", args, code, stdout, stderr)
		}
		if stdout != want[index] {
			t.Errorf("%v with a read-only cache folder printed\n%s\nwant\n%s", args, stdout, want[index])
		}
		if count := strings.Count(stderr, "not in use"); count != 1 {
			t.Errorf("%v stderr = %q, want the cache notice once", args, stderr)
		}
	}

	head := gitOutput(t, repository, "rev-parse", "refs/workbook/tasks/"+taskID)
	for _, args := range [][]string{
		{"update", taskID, "--status", "done", "--no-sync"},
		{"rebuild", "--json"},
	} {
		code, stdout, stderr := run(t, repository, args...)
		if code == 0 {
			t.Fatalf("%v with a read-only cache folder = (%d, %q, %q), want a failure", args, code, stdout, stderr)
		}
		if !strings.Contains(stderr, "cannot be written") || !strings.Contains(stderr, cache) {
			t.Errorf("%v stderr = %q, want it to say the cache folder cannot be written", args, stderr)
		}
	}
	if got := gitOutput(t, repository, "rev-parse", "refs/workbook/tasks/"+taskID); got != head {
		t.Errorf("the refused update moved the task from %s to %s", head, got)
	}
	if leftovers, err := os.ReadDir(cache); err != nil {
		t.Fatal(err)
	} else {
		for _, entry := range leftovers {
			if strings.HasPrefix(entry.Name(), "cache.sqlite") || strings.HasPrefix(entry.Name(), ".cache.sqlite") {
				t.Errorf("the read-only cache folder holds %s", entry.Name())
			}
		}
	}
}

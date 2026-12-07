package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// damageTaskRef points a task's ref at a blob, as somebody rewriting the ref
// with Git by hand might.
func damageTaskRef(t *testing.T, repository, taskID string) {
	t.Helper()
	blob := cliGitOutputInput(t, repository, "not a commit\n", "hash-object", "-w", "--stdin")
	cliGit(t, repository, "update-ref", "refs/workbook/tasks/"+taskID, blob)
}

// commonTaskPrefix is the longest prefix two task IDs share.
func commonTaskPrefix(a, b string) string {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return a[:n]
}

type warnedEnvelope struct {
	Data     json.RawMessage `json:"data"`
	Warnings []core.Warning  `json:"warnings"`
}

func decodeWarned(t *testing.T, command, stdout string) warnedEnvelope {
	t.Helper()
	var envelope warnedEnvelope
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("%s --json: %v\n%s", command, err, stdout)
	}
	return envelope
}

func requireDamageWarning(t *testing.T, command string, warnings []core.Warning, taskID string) {
	t.Helper()
	for _, warning := range warnings {
		if warning.Code == core.WarningDamagedTask && strings.Contains(warning.Message, taskID) &&
			strings.Contains(warning.Message, "workbook validate") {
			return
		}
	}
	t.Fatalf("%s warnings = %+v, want a %s warning naming %s", command, warnings, core.WarningDamagedTask, taskID)
}

// One damaged task does not stop the reads of the others. list lists the
// healthy tasks and warns; show of a healthy task's full ID answers and warns;
// relic list --linked-to and relic update --link answer for a healthy task.
// A prefix that the damaged task's ID matches is refused, naming it, and
// validate still fails. This holds for a cache built before the damage, which
// a refresh brings up to it, and for one built after.
func TestReadsAnswerBesideADamagedTask(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"refreshed", "rebuilt"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			repository, task, relicID, partID := linkedRelicRepository(t)
			mustUpdateRelic(t, repository, relicID, "--link", task.ID, "--from", partID, "--rel", "implemented-by")
			damaged := cliCreateTask(t, repository, "Damaged task")
			if code, _, stderr := run(t, repository, "list", "--json"); code != 0 {
				t.Fatalf("list before the damage = %d, %q", code, stderr)
			}
			damageTaskRef(t, repository, damaged.ID)
			if mode == "rebuilt" {
				if err := os.Remove(relicCachePath(t, repository)); err != nil {
					t.Fatal(err)
				}
			}

			code, stdout, stderr := run(t, repository, "list", "--json")
			if code != 0 {
				t.Fatalf("list --json = %d, stderr %q", code, stderr)
			}
			listed := decodeWarned(t, "list", stdout)
			var tasks []core.Task
			if err := json.Unmarshal(listed.Data, &tasks); err != nil {
				t.Fatal(err)
			}
			if len(tasks) != 1 || tasks[0].ID != task.ID {
				t.Fatalf("list --json data = %+v, want only %s", tasks, task.ID)
			}
			requireDamageWarning(t, "list --json", listed.Warnings, damaged.ID)

			code, stdout, stderr = run(t, repository, "list")
			if code != 0 || !strings.Contains(stdout, task.ID) || strings.Contains(stdout, damaged.ID) {
				t.Fatalf("list = %d, stdout %q", code, stdout)
			}
			if !strings.Contains(stderr, "warning: task "+damaged.ID+" is damaged") {
				t.Fatalf("list stderr = %q, want the damaged task named", stderr)
			}

			for _, typed := range []string{task.ID, strings.ToLower(task.ID)} {
				code, stdout, stderr = run(t, repository, "show", typed, "--json")
				if code != 0 {
					t.Fatalf("show %s --json = %d, stderr %q", typed, code, stderr)
				}
				shown := decodeWarned(t, "show", stdout)
				if !strings.Contains(string(shown.Data), task.ID) {
					t.Fatalf("show %s data = %s", typed, shown.Data)
				}
				requireDamageWarning(t, "show --json", shown.Warnings, damaged.ID)
			}

			for _, command := range [][]string{
				{"next", "--no-sync", "--json"},
				{"next", "--limit", "5", "--no-sync", "--json"},
				{"rebuild", "--json"},
			} {
				code, stdout, stderr = run(t, repository, command...)
				if code != 0 {
					t.Fatalf("%s = %d, stderr %q", strings.Join(command, " "), code, stderr)
				}
				answered := decodeWarned(t, command[0], stdout)
				requireDamageWarning(t, strings.Join(command, " "), answered.Warnings, damaged.ID)
			}

			code, _, stderr = run(t, repository, "show", damaged.ID)
			if code != core.ExitCode(core.Errorf(core.CategoryCorruptData, "")) ||
				!strings.Contains(stderr, damaged.ID) || !strings.Contains(stderr, "workbook validate") {
				t.Fatalf("show of the damaged task = %d, stderr %q", code, stderr)
			}

			prefix := commonTaskPrefix(task.ID, damaged.ID)
			corrupt := core.ExitCode(core.Errorf(core.CategoryCorruptData, ""))
			for _, command := range [][]string{
				{"show", prefix},
				{"relic", "list", "--linked-to", prefix},
				{"relic", "update", relicID, "--link", prefix, "--rel", "relates-to"},
			} {
				head := relicHeadOf(t, repository, relicID)
				code, _, stderr := run(t, repository, command...)
				if code != corrupt || !strings.Contains(stderr, damaged.ID) || !strings.Contains(stderr, "is damaged") {
					t.Fatalf("%s = %d, stderr %q; want it refused naming %s", strings.Join(command, " "), code, stderr, damaged.ID)
				}
				if after := relicHeadOf(t, repository, relicID); after != head {
					t.Fatalf("%s moved the relic", strings.Join(command, " "))
				}
			}

			code, stdout, stderr = run(t, repository, "relic", "list", "--linked-to", task.ID, "--json")
			if code != 0 || !strings.Contains(stdout, relicID) {
				t.Fatalf("relic list --linked-to = %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			requireDamageWarning(t, "relic list --linked-to", decodeWarned(t, "relic list", stdout).Warnings, damaged.ID)

			head := relicHeadOf(t, repository, relicID)
			code, _, stderr = run(t, repository, "relic", "update", relicID, "--link", task.ID, "--rel", "relates-to", "--no-sync")
			if code != 0 {
				t.Fatalf("relic update --link = %d, stderr %q", code, stderr)
			}
			if after := relicHeadOf(t, repository, relicID); after == head {
				t.Fatal("relic update --link did not move the relic")
			}

			for _, command := range [][]string{{"compact", "--dry-run"}, {"compact"}} {
				code, _, stderr := run(t, repository, command...)
				if code != corrupt || !strings.Contains(stderr, "compact needs every task") || !strings.Contains(stderr, damaged.ID) {
					t.Fatalf("%s = %d, stderr %q; want it refused naming %s", strings.Join(command, " "), code, stderr, damaged.ID)
				}
			}

			if code, _, _ := run(t, repository, "validate"); code == 0 {
				t.Fatal("validate succeeded with a damaged task")
			}
		})
	}
}

// Once the damaged task's ref is put back, the next read projects it again
// and the warning goes.
func TestARepairedTaskIsListedAgain(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	healthy := cliCreateTask(t, repository, "Healthy task")
	damaged := cliCreateTask(t, repository, "Damaged task")
	tip := gitOutput(t, repository, "rev-parse", "refs/workbook/tasks/"+damaged.ID)
	damageTaskRef(t, repository, damaged.ID)
	code, stdout, stderr := run(t, repository, "list", "--json")
	if code != 0 {
		t.Fatalf("list = %d, %q", code, stderr)
	}
	requireDamageWarning(t, "list", decodeWarned(t, "list", stdout).Warnings, damaged.ID)

	cliGit(t, repository, "update-ref", "refs/workbook/tasks/"+damaged.ID, tip)
	code, stdout, stderr = run(t, repository, "list", "--json")
	if code != 0 {
		t.Fatalf("list after repair = %d, %q", code, stderr)
	}
	listed := decodeWarned(t, "list", stdout)
	if len(listed.Warnings) != 0 || !strings.Contains(string(listed.Data), damaged.ID) || !strings.Contains(string(listed.Data), healthy.ID) {
		t.Fatalf("list after repair = %s, warnings %+v", listed.Data, listed.Warnings)
	}
}

// looseObjectPath is where a loose object is stored, failing the test when
// the object is not loose.
func looseObjectPath(t *testing.T, repository, objectID string) string {
	t.Helper()
	objects := gitOutput(t, repository, "rev-parse", "--git-path", "objects")
	if !filepath.IsAbs(objects) {
		objects = filepath.Join(repository, objects)
	}
	path := filepath.Join(objects, objectID[:2], objectID[2:])
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("object %s is not loose: %v", objectID, err)
	}
	return path
}

// A task whose tip is missing an object is damaged; once the object is put
// back, at the same tip, the next list and next return it with no warning
// and no rebuild. The damage is recorded when the tip is read: by workbook
// rebuild, and by the rebuild a deleted cache gets.
func TestATaskWhoseMissingObjectReturnsIsListedAgain(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"rebuild", "cache deleted"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			repository := initializedRepository(t)
			healthy := cliCreateTaskWithStatus(t, repository, "Healthy task", "ready")
			damaged := cliCreateTaskWithStatus(t, repository, "Damaged task", "ready")
			if code, _, stderr := run(t, repository, "list"); code != 0 {
				t.Fatalf("list = %d, %q", code, stderr)
			}
			state := gitOutput(t, repository, "rev-parse", "refs/workbook/tasks/"+damaged.ID+":state.json")
			path := looseObjectPath(t, repository, state)
			aside := filepath.Join(t.TempDir(), "object")
			if err := os.Rename(path, aside); err != nil {
				t.Fatal(err)
			}
			if mode == "rebuild" {
				if code, _, stderr := run(t, repository, "rebuild"); code != 0 {
					t.Fatalf("rebuild = %d, %q", code, stderr)
				}
			} else if err := os.Remove(relicCachePath(t, repository)); err != nil {
				t.Fatal(err)
			}
			for _, command := range [][]string{{"list", "--json"}, {"next", "--limit", "5", "--no-sync", "--json"}} {
				code, stdout, stderr := run(t, repository, command...)
				if code != 0 {
					t.Fatalf("%s = %d, %q", strings.Join(command, " "), code, stderr)
				}
				answered := decodeWarned(t, command[0], stdout)
				if strings.Contains(string(answered.Data), damaged.ID) || !strings.Contains(string(answered.Data), healthy.ID) {
					t.Fatalf("%s with the object missing = %s", strings.Join(command, " "), answered.Data)
				}
				requireDamageWarning(t, strings.Join(command, " "), answered.Warnings, damaged.ID)
			}

			if err := os.Rename(aside, path); err != nil {
				t.Fatal(err)
			}
			for _, command := range [][]string{{"list", "--json"}, {"next", "--limit", "5", "--no-sync", "--json"}} {
				code, stdout, stderr := run(t, repository, command...)
				if code != 0 {
					t.Fatalf("%s after the object returned = %d, %q", strings.Join(command, " "), code, stderr)
				}
				answered := decodeWarned(t, command[0], stdout)
				if len(answered.Warnings) != 0 || !strings.Contains(string(answered.Data), damaged.ID) ||
					!strings.Contains(string(answered.Data), healthy.ID) {
					t.Fatalf("%s after the object returned = %s, warnings %+v; want both tasks and no warning",
						strings.Join(command, " "), answered.Data, answered.Warnings)
				}
			}
		})
	}
}

// next --claim with a damaged task present claims a healthy task and warns.
func TestNextClaimBesideADamagedTask(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	healthy := cliCreateTaskWithStatus(t, repository, "Healthy task", "ready")
	damaged := cliCreateTaskWithStatus(t, repository, "Damaged task", "ready")
	damageTaskRef(t, repository, damaged.ID)
	code, stdout, stderr := run(t, repository, "next", "--claim", "--no-sync", "--json")
	if code != 0 {
		t.Fatalf("next --claim = %d, %q", code, stderr)
	}
	var result struct {
		Data     core.Task      `json:"data"`
		Warnings []core.Warning `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("next --claim --json: %v\n%s", err, stdout)
	}
	if result.Data.ID != healthy.ID || len(result.Data.Assignments) == 0 {
		t.Fatalf("next --claim = %s, want %s assigned", stdout, healthy.ID)
	}
	requireDamageWarning(t, "next --claim", result.Warnings, damaged.ID)
}

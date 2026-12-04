package gitstore

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testenv"
)

// fetchCommands returns the Git commands among commands that run a fetch,
// with or without configuration given before the subcommand.
func fetchCommands(commands [][]string) [][]string {
	var fetches [][]string
	for _, command := range commands {
		index := 0
		for index+1 < len(command) && command[index] == "-c" {
			index += 2
		}
		if index < len(command) && command[index] == "fetch" {
			fetches = append(fetches, command)
		}
	}
	return fetches
}

// observeFetches runs step with repo's Git commands observed and returns the
// fetches among them.
func observeFetches(t *testing.T, repo *Repository, step func() error) [][]string {
	t.Helper()
	var commands [][]string
	repo.commandObserver = func(args []string) { commands = append(commands, args) }
	err := step()
	repo.commandObserver = nil
	if err != nil {
		t.Fatalf("observed step error = %v", err)
	}
	return fetchCommands(commands)
}

// The fetch a task command's synchronization runs lets Git check for
// automatic maintenance, and hides the relic namespaces from the
// connectivity check with configuration given to that one Git process. It is
// the only fetch the synchronization runs.
func TestTaskSynchronizationFetchHidesRelicRefsAndLetsGitMaintain(t *testing.T) {
	t.Parallel()
	_, second, config := syncRepositories(t)
	writeRelicRootNumbered(t, second, config, 1)

	fetches := observeFetches(t, second, func() error {
		_, err := second.FetchTasks(context.Background(), config)
		return err
	})
	want := []string{
		"-c", "fetch.hideRefs=refs/workbook/relics",
		"-c", "fetch.hideRefs=refs/workbook/reconciled-relics",
		"-c", "fetch.hideRefs=refs/workbook/remotes/origin/relics",
		"fetch", "--no-tags", "--prune", "origin",
		"+" + taskRefPrefix + "*:" + remoteTaskRefPrefix + "*", identityFetchRefspec, configFetchRefspec,
	}
	if len(fetches) != 1 || !slices.Equal(fetches[0], want) {
		t.Fatalf("fetches = %q, want exactly %q", fetches, want)
	}
	// The setting is never written to the person's configuration.
	if output, err := plainGit(second.Root, "config", "--get-all", "fetch.hideRefs"); err == nil {
		t.Fatalf("fetch.hideRefs is configured in the checkout: %q", output)
	}
}

// A fetch that carries relics hides none of them, and also lets Git check for
// automatic maintenance.
func TestRelicFetchesHideNothingAndLetGitMaintain(t *testing.T) {
	t.Parallel()
	_, second, config := syncRepositories(t)
	writeRelicRootNumbered(t, second, config, 1)
	for name, step := range map[string]func() error{
		"fetch": func() error { _, err := second.Fetch(context.Background(), config); return err },
		"sync":  func() error { _, err := second.Sync(context.Background(), config); return err },
	} {
		fetches := observeFetches(t, second, step)
		want := []string{
			"fetch", "--no-tags", "--prune", "origin",
			"+" + taskRefPrefix + "*:" + remoteTaskRefPrefix + "*", identityFetchRefspec, configFetchRefspec,
			relicFetchRefspecFor("origin"),
		}
		if len(fetches) != 1 || !slices.Equal(fetches[0], want) {
			t.Fatalf("%s fetches = %q, want exactly %q", name, fetches, want)
		}
	}
}

// The fetch that hides the relic namespaces still brings in a teammate's task
// commits, through Git's connectivity check, whether this checkout's relic
// refs, its parked relic tips and its relic tracking refs are loose or packed.
// After it, the hidden refs are where they were.
func TestFetchTasksHidingRelicRefsFetchesTasks(t *testing.T) {
	t.Parallel()
	for _, packed := range []bool{false, true} {
		name := "relic refs loose"
		if packed {
			name = "relic refs packed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, second, config := syncRepositories(t)
			ctx := context.Background()
			for n := 1; n <= 3; n++ {
				writeRelicRootNumbered(t, first, config, n)
			}
			publishRelicRefs(t, first)
			if _, err := second.Fetch(ctx, config); err != nil {
				t.Fatalf("second Fetch() error = %v", err)
			}
			writeRelicRootNumbered(t, second, config, 4)
			parked := relicParkedRefPrefix + "parked-tip"
			syncGit(t, second.Root, "update-ref", parked, relicRefHead(t, second, relicRootID(t, second)))
			if packed {
				syncGit(t, second.Root, "pack-refs", "--all")
			}
			before := relicLinesOf(syncGit(t, second.Root, "for-each-ref", "--format=%(refname) %(objectname)"))

			// A small change, a task second already holds edited and a new
			// one, which Git unpacks as loose objects and then checks: a
			// fetch that receives a pack holding everything it needs skips
			// the check.
			shared := createSyncTask(t, first, config, "A shared task")
			if _, err := first.Sync(ctx, config); err != nil {
				t.Fatalf("first Sync() error = %v", err)
			}
			if _, err := second.FetchTasks(ctx, config); err != nil {
				t.Fatalf("first FetchTasks() error = %v", err)
			}
			updateSyncTask(t, first, config, shared.ID, "Edited by a teammate")
			created := createSyncTask(t, first, config, "A teammate's task")
			if _, err := first.Sync(ctx, config); err != nil {
				t.Fatalf("first Sync() error = %v", err)
			}

			trace := filepath.Join(t.TempDir(), "trace2.json")
			second.gitPath = tracingGit(t, trace)
			if _, err := second.FetchTasks(ctx, config); err != nil {
				t.Fatalf("FetchTasks() error = %v", err)
			}
			for _, task := range []core.Task{shared, created} {
				want := refValue(t, first, taskRefPrefix+task.ID)
				if got := refValue(t, second, taskRefPrefix+task.ID); got != want {
					t.Fatalf("second's %s = %s, want %s", task.ID, got, want)
				}
			}
			requireConnectivityCheck(t, trace)
			if after := relicLinesOf(syncGit(t, second.Root, "for-each-ref", "--format=%(refname) %(objectname)")); after != before {
				t.Fatalf("FetchTasks moved relic refs:\nbefore %s\nafter %s", before, after)
			}
			if output, err := plainGit(second.Root, "fsck", "--connectivity-only", "--no-dangling"); err != nil {
				t.Fatalf("git fsck after FetchTasks: %v\n%s", err, output)
			}
		})
	}
}

// tracingGit returns a Git that writes Trace2 events, its own and those of
// every Git process it starts, to trace, with the fetch.hideRefs values each
// process reads.
func tracingGit(t *testing.T, trace string) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "git")
	testenv.WriteExecutable(t, path, []byte("#!/bin/sh\n"+
		"GIT_TRACE2_EVENT='"+trace+"'\nGIT_TRACE2_CONFIG_PARAMS=fetch.hideRefs\n"+
		"export GIT_TRACE2_EVENT GIT_TRACE2_CONFIG_PARAMS\nexec '"+real+"' \"$@\"\n"))
	return path
}

// requireConnectivityCheck requires trace to show the connectivity check a
// fetch runs on what it received, run with the three relic namespaces hidden.
func requireConnectivityCheck(t *testing.T, trace string) {
	t.Helper()
	events, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	type event struct {
		Event string          `json:"event"`
		SID   string          `json:"sid"`
		Argv  []string        `json:"argv"`
		Param string          `json:"param"`
		Value json.RawMessage `json:"value"`
	}
	var parsed []event
	check := ""
	for _, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
		var current event
		if err := json.Unmarshal([]byte(line), &current); err != nil {
			t.Fatalf("Trace2 event %q: %v", line, err)
		}
		parsed = append(parsed, current)
		if current.Event == "start" && slices.Contains(current.Argv, "rev-list") && slices.Contains(current.Argv, "--objects") &&
			slices.Contains(current.Argv, "--stdin") {
			check = current.SID
		}
	}
	if check == "" {
		t.Fatalf("the fetch ran no connectivity check:\n%s", events)
	}
	var hidden []string
	for _, current := range parsed {
		if current.SID == check && current.Event == "def_param" && strings.EqualFold(current.Param, "fetch.hideRefs") {
			var value string
			if err := json.Unmarshal(current.Value, &value); err != nil {
				t.Fatalf("fetch.hideRefs value %s: %v", current.Value, err)
			}
			hidden = append(hidden, value)
		}
	}
	want := []string{"refs/workbook/relics", "refs/workbook/reconciled-relics", "refs/workbook/remotes/origin/relics"}
	if !slices.Equal(hidden, want) {
		t.Fatalf("the connectivity check read fetch.hideRefs %q, want %q", hidden, want)
	}
}

// relicRootID returns the ID of one relic repo holds.
func relicRootID(t *testing.T, repo *Repository) string {
	t.Helper()
	refs := strings.Fields(syncGit(t, repo.Root, "for-each-ref", "--count=1", "--format=%(refname)", relicRefPrefix))
	if len(refs) != 1 {
		t.Fatalf("repo has no relic ref")
	}
	return strings.TrimPrefix(refs[0], relicRefPrefix)
}

// The configuration hides exactly the relic namespaces from the check Git
// runs: every relic tip, parked relic tip and relic tracking tip is left out
// of the refs `rev-list --exclude-hidden=fetch --all` lists, and every task
// ref stays in.
func TestRelicHidingFetchConfigHidesOnlyRelicRefs(t *testing.T) {
	t.Parallel()
	requireGitVersion(t, 2, 41, "fetch.hideRefs")
	first, second, config := syncRepositories(t)
	ctx := context.Background()
	writeRelicRootNumbered(t, first, config, 1)
	publishRelicRefs(t, first)
	if _, err := second.Fetch(ctx, config); err != nil {
		t.Fatalf("second Fetch() error = %v", err)
	}
	// A relic of its own whose tip no other ref reaches, parked as well.
	own := writeRelicRootNumbered(t, second, config, 2)
	syncGit(t, second.Root, "update-ref", relicParkedRefPrefix+"parked-tip", own.Head)
	task := createSyncTask(t, second, config, "A task beside the relics")

	args := append(relicHidingFetchConfig("origin"), "rev-list", "--exclude-hidden=fetch", "--all", "--no-walk")
	listed := syncGit(t, second.Root, args...)
	if strings.Contains(listed, own.Head) {
		t.Fatalf("the relic tip %s is listed:\n%s", own.Head, listed)
	}
	for _, ref := range strings.Fields(syncGit(t, second.Root, "for-each-ref", "--format=%(refname)", "refs/workbook/")) {
		head := refValue(t, second, ref)
		hidden := strings.HasPrefix(ref, relicRefPrefix) || strings.HasPrefix(ref, relicParkedRefPrefix) ||
			strings.HasPrefix(ref, relicTrackingRefPrefixFor("origin"))
		if hidden && strings.Contains(listed, head) {
			t.Fatalf("%s at %s is listed:\n%s", ref, head, listed)
		}
	}
	if head := refValue(t, second, taskRefPrefix+task.ID); !strings.Contains(listed, head) {
		t.Fatalf("the task ref %s at %s is hidden:\n%s", task.ID, head, listed)
	}
}

// A Git older than 2.41 does not know fetch.hideRefs and ignores it. A Git
// that drops the setting before running stands in for one, and the fetch
// does what it does with the setting: it brings in the teammate's task.
func TestFetchTasksWithAGitThatIgnoresHideRefs(t *testing.T) {
	t.Parallel()
	first, second, config := syncRepositories(t)
	ctx := context.Background()
	writeRelicRootNumbered(t, second, config, 1)
	task := createSyncTask(t, first, config, "A teammate's task")
	if _, err := first.Sync(ctx, config); err != nil {
		t.Fatalf("first Sync() error = %v", err)
	}

	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	dropped := filepath.Join(directory, "dropped")
	path := filepath.Join(directory, "git")
	testenv.WriteExecutable(t, path, []byte(`#!/bin/sh
reset=yes
pending=
for arg do
  if [ $reset = yes ]; then set --; reset=no; fi
  if [ -n "$pending" ]; then
    pending=
    case "$arg" in
      fetch.hideRefs=*) echo "$arg" >> '`+dropped+`'; continue ;;
    esac
    set -- "$@" -c
  fi
  if [ "$arg" = -c ]; then pending=yes; continue; fi
  set -- "$@" "$arg"
done
exec '`+real+`' "$@"
`))
	second.gitPath = path

	if _, err := second.FetchTasks(ctx, config); err != nil {
		t.Fatalf("FetchTasks() error = %v", err)
	}
	if got, want := refValue(t, second, taskRefPrefix+task.ID), refValue(t, first, taskRefPrefix+task.ID); got != want {
		t.Fatalf("second's %s = %s, want %s", task.ID, got, want)
	}
	lines, err := os.ReadFile(dropped)
	if err != nil || strings.Count(string(lines), "fetch.hideRefs=") != 3 {
		t.Fatalf("the stand-in dropped %q (%v), want the three settings", lines, err)
	}
}

var gitVersionPattern = regexp.MustCompile(`git version (\d+)\.(\d+)`)

// requireGitVersion reports a missing capability when the installed Git is
// older than major.minor, which is when what names arrived.
func requireGitVersion(t *testing.T, major, minor int, what string) {
	t.Helper()
	if !gitAtLeast(t, major, minor) {
		testenv.MissingCapability(t, "%s needs Git %d.%d or later", what, major, minor)
	}
}

// gitAtLeast reports whether the installed Git is major.minor or later.
func gitAtLeast(t *testing.T, major, minor int) bool {
	t.Helper()
	output, err := plainGit("", "version")
	if err != nil {
		t.Fatalf("git version: %v", err)
	}
	match := gitVersionPattern.FindStringSubmatch(output)
	if match == nil {
		t.Fatalf("git version = %q, want a version", output)
	}
	gotMajor, _ := strconv.Atoi(match[1])
	gotMinor, _ := strconv.Atoi(match[2])
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}

package cli

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testrepo"
)

// parkedRelic is one relic whose late change a move has to set aside.
type parkedRelic struct {
	id string
	// value is what the teammate set the relic's owner property to, and
	// commit is the commit that records it, which only the teammate and the
	// old place hold before the move reads it.
	value, commit string
}

// stragglingRelics is a moved project with three relics. Two of them the seed
// deleted at the new place, after which a teammate's earlier change to each
// reached the old place: a deleted relic stops the replay, so the new place
// cannot take either change. Nobody touched the third.
func stragglingRelics(t *testing.T) (tasksRemoteProject, []parkedRelic) {
	t.Helper()
	project := codeProject(t, testrepo.FormatSHA1)
	var parked []parkedRelic
	for _, value := range []string{"teammate-first", "teammate-second"} {
		id := mustCreateRelic(t, project.seed, "Plan for "+value, "--type", "paper").Relic.ID
		parked = append(parked, parkedRelic{id: id, value: value})
	}
	mustCreateRelic(t, project.seed, "Left alone", "--type", "paper")

	teammate := cloneCode(t, project)
	for _, command := range []string{"setup", "fetch"} {
		if code, stdout, stderr := run(t, teammate, command); code != 0 {
			t.Fatalf("teammate %s = (%d, %q, %q)", command, code, stdout, stderr)
		}
	}
	for index := range parked {
		mustUpdateRelic(t, teammate, parked[index].id, "--set", "owner="+parked[index].value, "--no-sync")
		parked[index].commit = relicHeadOf(t, teammate, parked[index].id)
	}
	project.moveTasks(t)
	for _, relic := range parked {
		mustRelic(t, project.seed, nil, "delete", relic.id)
		cliGit(t, teammate, "push", "--quiet", "--no-verify", "origin", relicRef(relic.id)+":"+relicRef(relic.id))
	}
	return project, parked
}

// requireParkedRelicsRecoverable checks that each change the move set aside is
// where docs/reference.md says a relic conflict keeps it, a parked ref of this
// checkout that is never pushed, and that the documented recovery, restoring
// the relic and making the change again, brings it back.
func requireParkedRelicsRecoverable(t *testing.T, project tasksRemoteProject, parked []parkedRelic) {
	t.Helper()
	for _, relic := range parked {
		prefix := "refs/workbook/reconciled-relics/" + relic.id + "/"
		refs := strings.Fields(cliGitOutput(t, project.seed, "for-each-ref", "--format=%(refname)", prefix))
		if len(refs) == 0 {
			t.Fatalf("%s: nothing is parked under %s", relic.id, prefix)
		}
		for _, ref := range refs {
			if history := cliGitOutput(t, project.seed, "rev-list", ref); !slices.Contains(strings.Fields(history), relic.commit) {
				t.Fatalf("%s does not reach the teammate's commit %s:\n%s", ref, relic.commit, history)
			}
		}
		if operation := cliGitOutput(t, project.seed, "cat-file", "blob", relic.commit+":operation.json"); !strings.Contains(operation, relic.value) {
			t.Fatalf("%s: the parked commit's operation does not hold %q: %s", relic.id, relic.value, operation)
		}
		// The new place never took the change.
		if there := cliGitOutput(t, project.tasks, "log", "--format=%H", relicRef(relic.id)); slices.Contains(strings.Fields(there), relic.commit) {
			t.Fatalf("%s: the new place holds the change the move set aside", relic.id)
		}
	}
	for _, bare := range []string{project.code, project.tasks} {
		if pushed := refsUnder(t, bare, "refs/workbook/reconciled-relics/"); pushed != "" {
			t.Fatalf("a parked ref was pushed to %s:\n%s", bare, pushed)
		}
	}
	for _, relic := range parked {
		mustRelic(t, project.seed, nil, "restore", relic.id)
		mustUpdateRelic(t, project.seed, relic.id, "--set", "owner="+relic.value)
		if got := string(shownRelic(t, project.seed, relic.id).Properties["owner"]); got != `"`+relic.value+`"` {
			t.Fatalf("%s: owner after the recovery = %s, want %s", relic.id, got, relic.value)
		}
	}
}

// A move that has to set relic changes aside is not verified, counts the
// relics in relicsAside, exits 8 saying which relics and where their changes
// are kept, and cleans nothing up.
func TestMoveTasksReportsRelicChangesItSetsAside(t *testing.T) {
	t.Parallel()

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		project, parked := stragglingRelics(t)
		oldPlace := refsUnder(t, project.code, "refs/workbook/")

		type report struct {
			Verified        *bool           `json:"verified"`
			Relics          int             `json:"relics"`
			RelicsIdentical int             `json:"relicsIdentical"`
			RelicsCarried   int             `json:"relicsCarried"`
			RelicsAside     int             `json:"relicsAside"`
			Aside           int             `json:"aside"`
			CleanUp         json.RawMessage `json:"cleanUp"`
			CleanUpNext     string          `json:"cleanUpNext"`
		}
		requireCounts := func(data json.RawMessage) report {
			t.Helper()
			var moved report
			if err := json.Unmarshal(data, &moved); err != nil {
				t.Fatal(err)
			}
			if moved.Verified == nil || *moved.Verified || moved.Relics != 3 || moved.RelicsIdentical != 1 ||
				moved.RelicsCarried != 2 || moved.RelicsAside != len(parked) || moved.Aside != 0 {
				t.Fatalf("move-tasks data = %s, want verified false and %d of 3 relics aside", data, len(parked))
			}
			return moved
		}

		code, stdout, stderr := run(t, project.seed, "move-tasks", "--clean-up", "--json")
		if code != 8 {
			t.Fatalf("move-tasks = (%d, %q, %q), want exit 8", code, stdout, stderr)
		}
		assertJSONError(t, stderr, core.CategoryConflict, "")
		envelope := assertJSONResult(t, stdout, "move-tasks")
		moved := requireCounts(envelope.Data)
		var carried ResultEnvelope
		if err := json.Unmarshal([]byte(stdout), &carried); err != nil {
			t.Fatal(err)
		}
		if moved.CleanUp != nil || moved.CleanUpNext != "workbook move-tasks --clean-up" {
			t.Fatalf("cleanUp = %s, cleanUpNext = %q, want nothing cleaned up and the command named", moved.CleanUp, moved.CleanUpNext)
		}
		named := map[string]bool{}
		for _, conflict := range carried.RelicConflict {
			prefix := "refs/workbook/reconciled-relics/" + conflict.RelicID + "/"
			if conflict.Type != core.RelicConflictTombstone || conflict.Remote != "tasks" ||
				!strings.HasPrefix(conflict.ParkedRef, prefix) {
				t.Fatalf("relicConflict entry = %+v, want a tombstone conflict with tasks parked under %s", conflict, prefix)
			}
			named[conflict.RelicID] = true
		}
		want := map[string]bool{parked[0].id: true, parked[1].id: true}
		if !maps.Equal(named, want) {
			t.Fatalf("relicConflict names %v, want %v; stdout = %q", named, want, stdout)
		}
		if got := refsUnder(t, project.code, "refs/workbook/"); got != oldPlace {
			t.Fatalf("the old place changed:\n%s\nwant\n%s", got, oldPlace)
		}

		// A later run still counts what is only parked here.
		_, stdout, _ = run(t, project.seed, "move-tasks", "--json")
		requireCounts(assertJSONResult(t, stdout, "move-tasks").Data)

		requireParkedRelicsRecoverable(t, project, parked)
	})

	t.Run("text", func(t *testing.T) {
		t.Parallel()
		project, parked := stragglingRelics(t)
		oldPlace := refsUnder(t, project.code, "refs/workbook/")

		code, stdout, stderr := run(t, project.seed, "move-tasks", "--clean-up")
		if code != 8 {
			t.Fatalf("move-tasks = (%d, %q, %q), want exit 8", code, stdout, stderr)
		}
		for _, want := range []string{
			"Relics:\t3\t(1 at the same commit, 2 holding every operation under other commits or parked in this checkout, " +
				"2 of them lacking the changes parked here)\n",
			"Cleaned up:\tnothing, because edits were set aside\t(once they are dealt with, run workbook move-tasks --clean-up)\n",
		} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("stdout = %q, want it to contain %q", stdout, want)
			}
		}
		for _, relic := range parked {
			line := "Relic conflict:\t" + relic.id + "\ttombstone\t"
			kept := "the local changes are kept at refs/workbook/reconciled-relics/" + relic.id + "/"
			if !slices.ContainsFunc(strings.Split(stdout, "\n"), func(got string) bool {
				return strings.HasPrefix(got, line) && strings.Contains(got, kept)
			}) {
				t.Fatalf("stdout = %q, want a line starting %q that says %q", stdout, line, kept)
			}
		}
		if !strings.HasPrefix(stderr, "workbook: 2 relics have ") {
			t.Fatalf("stderr = %q, want the conflict summary", stderr)
		}
		if got := refsUnder(t, project.code, "refs/workbook/"); got != oldPlace {
			t.Fatalf("the old place changed:\n%s\nwant\n%s", got, oldPlace)
		}

		requireParkedRelicsRecoverable(t, project, parked)
	})
}

// A relic change a move set aside is parked and reported once: by the run that
// meets it, under one parked ref. A later run in the checkout reads the old
// place again and finds the change parked here already, so it parks nothing
// more, reports no conflict and exits 0, still counting the relic in
// relicsAside. The documented recovery, restoring the relic and making the
// change again, then leaves nothing for a run to stop on.
func TestMoveTasksReportsAParkedRelicConflictOnce(t *testing.T) {
	t.Parallel()
	project, parked := stragglingRelics(t)

	parkedRefs := func(relicID string) []string {
		t.Helper()
		return strings.Fields(cliGitOutput(t, project.seed, "for-each-ref", "--format=%(refname)",
			"refs/workbook/reconciled-relics/"+relicID+"/"))
	}
	type report struct {
		Verified    *bool `json:"verified"`
		RelicsAside int   `json:"relicsAside"`
	}
	moveTasks := func(wantCode int) (report, []core.RelicConflict) {
		t.Helper()
		code, stdout, stderr := run(t, project.seed, "move-tasks", "--json")
		if code != wantCode {
			t.Fatalf("move-tasks = (%d, %q, %q), want exit %d", code, stdout, stderr, wantCode)
		}
		envelope := assertJSONResult(t, stdout, "move-tasks")
		var moved report
		if err := json.Unmarshal(envelope.Data, &moved); err != nil {
			t.Fatal(err)
		}
		if moved.Verified == nil || *moved.Verified || moved.RelicsAside != len(parked) {
			t.Fatalf("move-tasks data = %s, want verified false and %d relics aside", envelope.Data, len(parked))
		}
		var carried ResultEnvelope
		if err := json.Unmarshal([]byte(stdout), &carried); err != nil {
			t.Fatal(err)
		}
		if wantCode == 0 && stderr != "" {
			t.Fatalf("move-tasks wrote %q to standard error on a run that exits 0", stderr)
		}
		return moved, carried.RelicConflict
	}

	_, conflicts := moveTasks(8)
	if len(conflicts) != len(parked) {
		t.Fatalf("the first run reports %d relic conflicts, want one for each of the %d relics: %+v",
			len(conflicts), len(parked), conflicts)
	}
	tips := map[string]string{}
	for index, relic := range parked {
		if refs := parkedRefs(relic.id); len(refs) != 1 || conflicts[index].ParkedRef != refs[0] {
			t.Fatalf("%s: parked refs = %v and the conflict names %q, want one ref and the conflict naming it",
				relic.id, refs, conflicts[index].ParkedRef)
		}
		tips[relic.id] = relicHeadOf(t, project.seed, relic.id)
	}

	for later := 2; later <= 3; later++ {
		if _, conflicts := moveTasks(0); len(conflicts) != 0 {
			t.Fatalf("run %d reports the parked conflicts again: %+v", later, conflicts)
		}
		for _, relic := range parked {
			if refs := parkedRefs(relic.id); len(refs) != 1 {
				t.Fatalf("%s: run %d left parked refs %v, want the one the first run made", relic.id, later, refs)
			}
			if tip := relicHeadOf(t, project.seed, relic.id); tip != tips[relic.id] {
				t.Fatalf("%s: run %d moved the relic from %s to %s", relic.id, later, tips[relic.id], tip)
			}
		}
	}

	requireParkedRelicsRecoverable(t, project, parked)
	if _, conflicts := moveTasks(0); len(conflicts) != 0 {
		t.Fatalf("the run after the recovery reports relic conflicts: %+v", conflicts)
	}
	for _, relic := range parked {
		if refs := parkedRefs(relic.id); len(refs) != 1 {
			t.Fatalf("%s: the run after the recovery left parked refs %v, want the one the first run made", relic.id, refs)
		}
		if got := string(shownRelic(t, project.seed, relic.id).Properties["owner"]); got != `"`+relic.value+`"` {
			t.Fatalf("%s: owner after the run that follows the recovery = %s, want %s", relic.id, got, relic.value)
		}
		if there, here := strings.TrimSpace(cliGitOutput(t, project.tasks, "rev-parse", relicRef(relic.id))),
			relicHeadOf(t, project.seed, relic.id); there != here {
			t.Fatalf("%s: the new place is at %s and this checkout at %s, want them equal", relic.id, there, here)
		}
	}
}

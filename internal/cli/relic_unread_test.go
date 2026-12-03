package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// forgeRelicWithoutState moves relic tip's ref to a commit on top of it whose
// state.json names a blob Git does not have, as a lost object leaves it.
func (f relicFixture) forgeRelicWithoutState(t *testing.T, tip core.RelicSnapshot) string {
	t.Helper()
	missing := gitInput(t, f.path, []byte("a state this repository never stored\n"), "hash-object", "--stdin")
	entries := "100644 blob " + gitOutput(t, f.path, "rev-parse", tip.Head+":operation.json") + "\toperation.json\n" +
		"100644 blob " + missing + "\tstate.json\n" +
		"100644 blob " + gitOutput(t, f.path, "rev-parse", tip.Head+":links.json") + "\tlinks.json\n"
	tree := gitInput(t, f.path, []byte(entries), "mktree", "--missing")
	forged := gitInput(t, f.path, nil, "commit-tree", tree, "-p", tip.Head, "-m", "relic commit with a lost state")
	gitInput(t, f.path, nil, "update-ref", relicRef(tip.Operation.RelicID), forged, tip.Head)
	return forged
}

// One relic that cannot be read leaves relic list, and relic list --type, to
// list the others, with a warning that names it, whether the index is warm or
// missing. The list exits 0.
func TestRelicListWarnsAboutARelicItCannotRead(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	fixture := openRelicFixture(t, repository)
	first := fixture.createRelic(t, 1, []byte("one\n"))
	damaged := fixture.createRelic(t, 2, []byte("two\n"))
	third := fixture.threeCommitRelic(t, 3)
	mustRun(t, repository, "relic", "list")
	fixture.forgeRelicWithoutState(t, damaged)
	damagedID := damaged.Operation.RelicID
	want := fmt.Sprintf("relic %s was not listed: it cannot be read; run `workbook validate` for details", damagedID)

	for _, cache := range []string{"warm", "missing"} {
		if cache == "missing" {
			if err := os.Remove(relicCachePath(t, repository)); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"relic", "list"}, {"relic", "list", "--all"}, {"relic", "list", "--type", "spec"}} {
			label := cache + ": " + strings.Join(args, " ")
			code, stdout, stderr := run(t, repository, args...)
			if code != 0 {
				t.Fatalf("%s = (%d, %q, %q), want exit 0", label, code, stdout, stderr)
			}
			if !strings.Contains(stdout, first.Operation.RelicID) || !strings.Contains(stdout, third.Operation.RelicID) ||
				strings.Contains(stdout, damagedID) {
				t.Fatalf("%s printed %q, want the two healthy relics only", label, stdout)
			}
			if stderr != "workbook: warning: "+want+"\n" {
				t.Fatalf("%s warned %q, want %q", label, stderr, want)
			}

			code, stdout, stderr = run(t, repository, append(args, "--json")...)
			if code != 0 || stderr != "" {
				t.Fatalf("%s --json = (%d, %q, %q)", label, code, stdout, stderr)
			}
			result := assertJSONResult(t, stdout, "relic list")
			var listed []core.RelicSummary
			if err := json.Unmarshal(result.Data, &listed); err != nil {
				t.Fatal(err)
			}
			if len(listed) != 2 || listed[0].ID != first.Operation.RelicID || listed[1].ID != third.Operation.RelicID {
				t.Fatalf("%s --json listed %+v, want the two healthy relics", label, listed)
			}
			wantWarnings := []core.Warning{{Code: core.WarningRelicUnread, Message: want}}
			if fmt.Sprint(result.Warnings) != fmt.Sprint(wantWarnings) {
				t.Fatalf("%s --json warnings = %+v, want %+v", label, result.Warnings, wantWarnings)
			}
		}
	}
}

// Many relics that cannot be read give one short warning: the first few by
// ID and how many there are. The healthy relics are never named or counted.
func TestRelicListKeepsTheUnreadWarningShort(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	fixture := openRelicFixture(t, repository)
	healthy := fixture.createRelic(t, 1, []byte("healthy\n"))
	var damaged []string
	for n := 2; n <= 6; n++ {
		tip := fixture.createRelic(t, n, []byte("damaged\n"))
		fixture.forgeRelicWithoutState(t, tip)
		damaged = append(damaged, tip.Operation.RelicID)
	}
	fixture.createRelic(t, 7, []byte("healthy\n"))

	code, stdout, stderr := run(t, repository, "relic", "list")
	if code != 0 || strings.Count(stdout, "\n") != 2 || !strings.Contains(stdout, healthy.Operation.RelicID) {
		t.Fatalf("relic list = (%d, %q, %q), want the two healthy relics and exit 0", code, stdout, stderr)
	}
	want := fmt.Sprintf("workbook: warning: 5 relics, including %s, were not listed: they cannot be read; "+
		"run `workbook validate` for details\n", strings.Join(damaged[:3], ", "))
	if stderr != want {
		t.Fatalf("relic list warned %q, want %q", stderr, want)
	}
}

// forgeRelicWithMissingParent moves tip's relic ref to a copy of tip whose
// parent is a commit Git does not have, as a lost object leaves it.
func (f relicFixture) forgeRelicWithMissingParent(t *testing.T, tip core.RelicSnapshot) string {
	t.Helper()
	parent := tip.Record.State.RelicID // any text: only its hash is used
	missing := gitInput(t, f.path, []byte(parent+" parent this repository never stored\n"), "hash-object", "--stdin")
	lines := strings.Split(gitOutput(t, f.path, "cat-file", "commit", tip.Head), "\n")
	replaced := false
	for index, line := range lines {
		if strings.HasPrefix(line, "parent ") {
			lines[index], replaced = "parent "+missing, true
		}
	}
	if !replaced {
		t.Fatalf("relic commit %s has no parent to replace", tip.Head)
	}
	forged := gitInput(t, f.path, []byte(strings.Join(lines, "\n")+"\n"), "hash-object", "-t", "commit", "-w", "--stdin")
	gitInput(t, f.path, nil, "update-ref", relicRef(tip.Operation.RelicID), forged, tip.Head)
	return forged
}

// A rebuild that cannot index a relic says how many it left out, which, and
// why, in text and in JSON.
func TestRebuildReportsTheRelicsItCouldNotIndex(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	if code, _, stderr := run(t, repository, "create", "A task", "--no-sync"); code != 0 {
		t.Fatalf("create = %d; stderr = %q", code, stderr)
	}
	fixture := openRelicFixture(t, repository)
	fixture.createRelic(t, 1, []byte("one\n"))
	newer := fixture.createRelic(t, 2, []byte("two\n"))
	fixture.forgeNewerRelicCommit(t, newer, 700001)
	orphan := fixture.threeCommitRelic(t, 3)
	fixture.forgeRelicWithMissingParent(t, orphan)
	fixture.createRelic(t, 4, []byte("four\n"))
	newerID, orphanID := newer.Operation.RelicID, orphan.Operation.RelicID

	code, stdout, stderr := run(t, repository, "rebuild", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("rebuild --json = (%d, %q, %q)", code, stdout, stderr)
	}
	var rebuilt rebuildResult
	if err := json.Unmarshal(assertJSONResult(t, stdout, "rebuild").Data, &rebuilt); err != nil {
		t.Fatal(err)
	}
	if rebuilt.TaskCount != 1 || rebuilt.RelicCount != 2 || len(rebuilt.UnindexedRelics) != 2 {
		t.Fatalf("rebuild --json = %+v, want 1 task, 2 relics and 2 relics not indexed", rebuilt)
	}
	left := rebuilt.UnindexedRelics
	if left[0].ID != newerID || left[0].Category != core.CategoryNewerWriter || !strings.Contains(left[0].Reason, "newer") ||
		left[1].ID != orphanID || left[1].Category != core.CategoryCorruptData || left[1].Reason == "" {
		t.Fatalf("rebuild --json unindexedRelics = %+v, want %s as newer-writer and %s as corrupt-data", left, newerID, orphanID)
	}
	for _, relic := range left {
		if strings.HasPrefix(relic.Reason, "relic ") || strings.Contains(relic.Reason, "\n") {
			t.Fatalf("reason %q repeats the relic or spans lines", relic.Reason)
		}
	}

	code, stdout, stderr = run(t, repository, "rebuild")
	if code != 0 || stderr != "" {
		t.Fatalf("rebuild = (%d, %q, %q)", code, stdout, stderr)
	}
	want := fmt.Sprintf("Rebuilt 1 task(s) and 2 relic(s) at %s.\n", rebuilt.CachePath) +
		"2 relic(s) were not indexed and are read from Git instead:\n" +
		"\t" + newerID + "\t" + left[0].Reason + "\n" +
		"\t" + orphanID + "\t" + left[1].Reason + "\n"
	if stdout != want {
		t.Fatalf("rebuild printed\n%s\nwant\n%s", stdout, want)
	}
}

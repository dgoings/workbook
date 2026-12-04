package gitstore

import (
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testrepo"
)

// These tests hold the rule that a relic replay goes on past a body or dropped
// conflict: every local pack is written, the fold ignores what the conflict
// set aside, and the rest applies.

// relicBodyVersionAtTip is the version of part's body at commit.
func relicBodyVersionAtTip(t *testing.T, repo *Repository, config core.ProjectConfig, relicID, commit, part string) string {
	t.Helper()
	found, _ := relicCommitAt(t, repo, config, relicID, commit).Record.State.Relic.Part(part)
	if found.Body == nil {
		t.Fatalf("part %s has no body at %s", part, commit)
	}
	return found.Body.Version
}

// TestReplaySetsAsideLaterSavesOfAConflictingPart saves part p here, where the
// remote saved it too, then sets a field on p and saves part q, then saves p
// again. The field and q's body apply; the second save of p is set aside with
// the first, raises no second conflict, and is the text the conflict parks.
func TestReplaySetsAsideLaterSavesOfAConflictingPart(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
		q := relicTestPartNumbered(2).withBody("md", []byte("q text\n"))
		root := writeRelicRoot(t, repo, config, p, q)
		relicID := root.Record.State.RelicID
		theirs := []byte("saved there\n")
		remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, theirs)).withBody(p.id, theirs))

		ours, qText, again := []byte("saved here\n"), []byte("q saved here\n"), []byte("saved here, then again\n")
		later := relicBodySet(104, p.id, relicTestID(101), again)
		first := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(101, p.id, p.id, ours)).withBody(p.id, ours))
		second := relicHistoryFrom(t, repo, config, first,
			relicOps(relicFieldSet(102, p.id, "heading", "Kept"), relicBodySet(103, q.id, q.id, qText)).withBody(q.id, qText))
		local := relicHistoryFrom(t, repo, config, second, relicOps(later).withBody(p.id, again))

		outcome := replayDivergedSnapshots(t, repo, config, local, remote)
		requireReplayed(t, outcome)
		if len(outcome.Conflicts) != 1 || outcome.Replayed != 3 || outcome.ParkedHead != local.Head {
			t.Fatalf("outcome = %+v, want one conflict, three packs written and the local tip parked", outcome)
		}
		conflict := outcome.Conflicts[0]
		if conflict.Type != core.RelicConflictBody || conflict.Part != p.id || conflict.Unreplayed != 0 {
			t.Fatalf("conflict = %+v, want a body conflict on %s with nothing unreplayed", conflict, p.id)
		}
		requireUnapplied(t, outcome, unappliedAt(later, local))
		bodyPath := ":parts/" + p.id + "/body"
		if conflict.Body.Ours.Version != later.ID || conflict.Body.Ours.Object != gitOutput(t, repo, "rev-parse", local.Head+bodyPath) {
			t.Fatalf("ours = %+v, want the later save %s at the parked tip", conflict.Body.Ours, later.ID)
		}
		if conflict.Body.Theirs.Version != relicTestID(201) || conflict.Body.Base == nil || conflict.Body.Base.Version != p.id {
			t.Fatalf("body conflict = %+v, want theirs %s and base %s", conflict.Body, relicTestID(201), p.id)
		}

		if got := relicBodyVersionAtTip(t, repo, config, relicID, outcome.Next, p.id); got != relicTestID(201) {
			t.Fatalf("p's body at the next tip = %s, want the remote's", got)
		}
		if got := relicBodyVersionAtTip(t, repo, config, relicID, outcome.Next, q.id); got != relicTestID(103) {
			t.Fatalf("q's body at the next tip = %s, want the local save", got)
		}
		if got := string(relicBlob(t, repo, outcome.Next+":parts/"+q.id+"/body")); got != string(qText) {
			t.Fatalf("q's body = %q, want %q", got, qText)
		}
		assertRelicFieldValue(t, relicFieldsAt(t, repo, outcome.Next, p.id), "heading", "Kept")
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)

		conflict.ParkedRef = relicParkedRefPrefix + relicID + "/1"
		detail := core.RelicConflictDetail(conflict)
		for _, want := range []string{
			"this checkout's other local changes to the relic were applied",
			"1 later save(s) of this part's body were not applied either, and the text saved here holds them: part.body.set " + later.ID,
		} {
			if !strings.Contains(detail, want) {
				t.Fatalf("detail %q does not say %q", detail, want)
			}
		}
		if strings.Contains(detail, "make them again") {
			t.Fatalf("detail %q still says to make the changes again", detail)
		}
	})
}

// TestReplayReportsAConflictOnEachPart has two parts saved on both sides, in
// one local command and in two. Each part is a conflict of its own, and both
// are written and not applied.
func TestReplayReportsAConflictOnEachPart(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("p text\n"))
	q := relicTestPartNumbered(2).withBody("md", []byte("q text\n"))
	root := writeRelicRoot(t, repo, config, p, q)
	relicID := root.Record.State.RelicID
	pThere, qThere := []byte("p saved there\n"), []byte("q saved there\n")
	remote := relicHistoryFrom(t, repo, config, root,
		relicOps(relicBodySet(201, p.id, p.id, pThere), relicBodySet(202, q.id, q.id, qThere)).withBody(p.id, pThere).withBody(q.id, qThere))
	pHere, qHere := []byte("p saved here\n"), []byte("q saved here\n")

	check := func(t *testing.T, local core.RelicSnapshot, outcome relicReconcileOutcome, title string) {
		t.Helper()
		requireReplayed(t, outcome)
		if len(outcome.Conflicts) != 2 || outcome.ParkedHead != local.Head {
			t.Fatalf("outcome = %+v, want two conflicts and the local tip parked", outcome)
		}
		for index, part := range []string{p.id, q.id} {
			conflict := outcome.Conflicts[index]
			if conflict.Type != core.RelicConflictBody || conflict.Part != part || conflict.Unreplayed != 0 || len(conflict.Unapplied) != 0 {
				t.Fatalf("conflict %d = %+v, want a body conflict on %s", index, conflict, part)
			}
			if conflict.Body.Theirs.Version != relicTestID(201+index) {
				t.Fatalf("conflict %d theirs = %+v, want the remote's version", index, conflict.Body.Theirs)
			}
			if got := relicBodyVersionAtTip(t, repo, config, relicID, outcome.Next, part); got != relicTestID(201+index) {
				t.Fatalf("part %s's body = %s, want the remote's", part, got)
			}
		}
		if got := relicCommitAt(t, repo, config, relicID, outcome.Next).Record.State.Relic.Title; got != title {
			t.Fatalf("title = %q, want %q", got, title)
		}
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)
		if err := core.RelicConflictError(outcome.Conflicts); !strings.Contains(err.Error(), "relic "+relicID+" has 2 conflicts") {
			t.Fatalf("RelicConflictError() = %v, want it to count two conflicts on the relic", err)
		}
	}

	t.Run("in one command", func(t *testing.T) {
		local := relicHistoryFrom(t, repo, config, root,
			relicOps(relicBodySet(101, p.id, p.id, pHere), relicBodySet(102, q.id, q.id, qHere), relicTitleSet(103, "One command")).
				withBody(p.id, pHere).withBody(q.id, qHere))
		check(t, local, replayDivergedSnapshots(t, repo, config, local, remote), "One command")
	})

	t.Run("in two commands", func(t *testing.T) {
		first := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(111, p.id, p.id, pHere)).withBody(p.id, pHere))
		local := relicHistoryFrom(t, repo, config, first,
			relicOps(relicBodySet(112, q.id, q.id, qHere), relicTitleSet(113, "Two commands")).withBody(q.id, qHere))
		check(t, local, replayDivergedSnapshots(t, repo, config, local, remote), "Two commands")
	})
}

// TestReplayMergesOnePartAndSetsAsideAnother saves two parts in one local
// command. One part's edit merges with the remote's; the other's overlaps.
// The pack is written with the merge, and only the overlapping part is a
// conflict.
func TestReplayMergesOnePartAndSetsAsideAnother(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		p := relicTestPartNumbered(1).withBody("md", []byte(mergeText()))
		q := relicTestPartNumbered(2).withBody("md", []byte("q text\n"))
		root := writeRelicRoot(t, repo, config, p, q)
		relicID := root.Record.State.RelicID
		pThere, qThere := []byte(mergeText(2)), []byte("q saved there\n")
		remote := relicHistoryFrom(t, repo, config, root,
			relicOps(relicBodySet(201, p.id, p.id, pThere), relicBodySet(202, q.id, q.id, qThere)).withBody(p.id, pThere).withBody(q.id, qThere))
		pHere, qHere := []byte(mergeText(5)), []byte("q saved here\n")
		local := relicHistoryFrom(t, repo, config, root,
			relicOps(relicBodySet(101, p.id, p.id, pHere), relicBodySet(102, q.id, q.id, qHere)).withBody(p.id, pHere).withBody(q.id, qHere))

		outcome := replayDivergedSnapshots(t, repo, config, local, remote)
		requireReplayed(t, outcome)
		if len(outcome.Conflicts) != 1 || outcome.Replayed != 1 {
			t.Fatalf("outcome = %+v, want one conflict and the pack written", outcome)
		}
		conflict := outcome.Conflicts[0]
		if conflict.Type != core.RelicConflictBody || conflict.Part != q.id || conflict.Body.Reason != core.RelicMergeOverlap {
			t.Fatalf("conflict = %+v, want an overlap on part %s", conflict, q.id)
		}
		if len(outcome.Warnings) != 1 || outcome.Warnings[0].Code != core.WarningRelicBodyMerged ||
			!strings.Contains(outcome.Warnings[0].Message, "part "+p.id) {
			t.Fatalf("warnings = %+v, want part %s merged", outcome.Warnings, p.id)
		}
		if got := string(relicBlob(t, repo, outcome.Next+":parts/"+p.id+"/body")); got != mergeText(2, 5) {
			t.Fatalf("p's body = %q, want both edits", got)
		}
		if got := relicBodyVersionAtTip(t, repo, config, relicID, outcome.Next, q.id); got != relicTestID(202) {
			t.Fatalf("q's body = %s, want the remote's", got)
		}
		if merges := relicMergesOf(t, repo, outcome.Next); len(merges) != 1 || merges[0].Part != p.id {
			t.Fatalf("merges = %+v, want one for part %s", merges, p.id)
		}
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)
	})
}

// TestReplayingASetAsideSaveAgainIsNoConflict replays a conflict's result
// onto a remote that moved on, as the sync after a refused push does: the save
// the first replay set aside is ignored on both sides, so nothing conflicts
// and nothing is parked, and the change made since applies.
func TestReplayingASetAsideSaveAgainIsNoConflict(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	relicID := root.Record.State.RelicID
	theirs, ours := []byte("saved there\n"), []byte("saved here\n")
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, theirs)).withBody(p.id, theirs))
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicBodySet(101, p.id, p.id, ours), relicPropertySet(102, "owner", "here")).withBody(p.id, ours))

	first := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, first)
	if len(first.Conflicts) != 1 {
		t.Fatalf("first replay = %+v, want one conflict", first)
	}
	movedOn := relicHistoryFrom(t, repo, config, remote, relicOps(relicTitleSet(202, "Moved on")))

	again := replayDiverged(t, repo, config, relicID, first.Next, movedOn.Head)
	requireReplayed(t, again)
	if len(again.Conflicts) != 0 || again.ParkedHead != "" || again.Replayed != 1 {
		t.Fatalf("second replay = %+v, want the pack written with no conflict and nothing parked", again)
	}
	next := relicCommitAt(t, repo, config, relicID, again.Next)
	relic := next.Record.State.Relic
	if relic.Title != "Moved on" || string(relic.Properties["owner"]) != `"here"` {
		t.Fatalf("relic = %+v, want the remote's title and the local property", relic)
	}
	if got := relicBodyVersionAtTip(t, repo, config, relicID, again.Next, p.id); got != relicTestID(201) {
		t.Fatalf("p's body = %s, want the remote's", got)
	}
	if ids := next.Operation.Operations; len(ids) != 2 || ids[0].ID != relicTestID(101) {
		t.Fatalf("written pack = %+v, want the set-aside save kept in it", next.Operation)
	}
	assertReplayedHistory(t, repo, config, relicID, again.Next)
}

// TestReplayStillStopsOnADeletedRelicAfterAnEdit has the local side save a
// body and set a title on a relic the remote deleted. The replay stops on the
// first change, as before, and lists the other as unapplied.
func TestReplayStillStopsOnADeletedRelicAfterAnEdit(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	ours := []byte("saved here\n")
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicBodySet(101, p.id, p.id, ours)).withBody(p.id, ours),
		relicOps(relicTitleSet(102, "Lost title")))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicTombstone(201)))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if len(outcome.Conflicts) != 1 || outcome.Conflicts[0].Type != core.RelicConflictTombstone ||
		outcome.Conflicts[0].Unreplayed != 2 || outcome.Next != remote.Head || outcome.Replayed != 0 {
		t.Fatalf("outcome = %+v, want the replay stopped on the deletion with both packs unreplayed", outcome)
	}
	requireUnapplied(t, outcome, unappliedAt(relicTitleSet(102, "Lost title"), local))
}

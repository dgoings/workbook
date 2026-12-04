package gitstore

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testrepo"
)

// relicStep is one pack a test history records: its operations and the
// content that goes beside them. The fields of an existing part the pack
// edits are filled in from the history it is written on.
type relicStep struct {
	content    map[string]core.RelicPartContent
	operations []core.RelicOperation
}

func relicOps(operations ...core.RelicOperation) relicStep {
	return relicStep{operations: operations}
}

func (step relicStep) withBody(partID string, body []byte) relicStep {
	content := make(map[string]core.RelicPartContent, len(step.content)+1)
	for id, stored := range step.content {
		content[id] = stored
	}
	content[partID] = core.RelicPartContent{Body: body, HasBody: true}
	step.content = content
	return step
}

// relicHistoryFrom writes steps one after another on top of from and returns
// the last commit. The relic's ref is left at that commit.
func relicHistoryFrom(
	t *testing.T,
	repo *Repository,
	config core.ProjectConfig,
	from core.RelicSnapshot,
	steps ...relicStep,
) core.RelicSnapshot {
	t.Helper()
	pointRelicRef(t, repo, from.Record.State.RelicID, from.Head)
	tip := from
	for _, step := range steps {
		content := make(map[string]core.RelicPartContent, len(step.content))
		for id, stored := range step.content {
			content[id] = stored
		}
		for partID := range relicPartsWithFieldOperations(core.RelicOperationPack{Operations: step.operations}, tip.Record.State.Relic) {
			if _, existed := tip.Record.State.Relic.Part(partID); !existed {
				continue
			}
			stored := content[partID]
			stored.Fields = relicFieldsAfter(t, repo, config, tip, partID, step.operations...)
			content[partID] = stored
		}
		tip = writeRelicChild(t, repo, config, tip, content, step.operations...)
	}
	return tip
}

// firstConflict is the first conflict the replay met, or nil.
func (outcome relicReconcileOutcome) firstConflict() *core.RelicConflict {
	if len(outcome.Conflicts) == 0 {
		return nil
	}
	return &outcome.Conflicts[0]
}

func relicTombstone(operationNumber int) core.RelicOperation {
	return core.RelicOperation{ID: relicTestID(operationNumber), Type: core.RelicOperationTombstone}
}

func relicBodySetWithFormat(operationNumber int, partID, base, format string, body []byte) core.RelicOperation {
	operation := relicBodySet(operationNumber, partID, base, body)
	operation.Body.Format = format
	return operation
}

// replayDiverged classifies the two tips, which must have diverged, replays
// the local one onto the remote one, and checks that no ref moved.
func replayDiverged(t *testing.T, repo *Repository, config core.ProjectConfig, relicID, local, remote string) relicReconcileOutcome {
	t.Helper()
	ctx := context.Background()
	pointRelicRef(t, repo, relicID, local)
	request := relicReconcileRequest{RelicID: relicID, Local: local, Remote: remote}
	ahead, behind, diverged, graph, err := repo.classifyRelicHeads(ctx, []relicReconcileRequest{request})
	if err != nil {
		t.Fatalf("classifyRelicHeads() error = %v", err)
	}
	if len(ahead) != 0 || len(behind) != 0 || len(diverged) != 1 || diverged[0] != request {
		t.Fatalf("classifyRelicHeads() = ahead %v, behind %v, diverged %v; want the request diverged", ahead, behind, diverged)
	}
	outcomes := repo.reconcileDivergentRelics(ctx, config, diverged, graph)
	if len(outcomes) != 1 || outcomes[0].RelicID != relicID {
		t.Fatalf("reconcileDivergentRelics() = %+v, want one outcome for %s", outcomes, relicID)
	}
	if got := gitOutput(t, repo, "rev-parse", relicRef(relicID)); got != local {
		t.Fatalf("the relic ref moved to %s during the replay, want %s", got, local)
	}
	return outcomes[0]
}

func replayDivergedSnapshots(t *testing.T, repo *Repository, config core.ProjectConfig, local, remote core.RelicSnapshot) relicReconcileOutcome {
	t.Helper()
	return replayDiverged(t, repo, config, local.Record.State.RelicID, local.Head, remote.Head)
}

func requireReplayed(t *testing.T, outcome relicReconcileOutcome) {
	t.Helper()
	if outcome.Err != nil {
		t.Fatalf("replay error = %v", outcome.Err)
	}
	if outcome.Next == "" {
		t.Fatalf("replay returned no next tip: %+v", outcome)
	}
}

// assertReplayedHistory asserts that next is a valid relic history in which
// no operation ID appears in two commits of its first-parent chain.
func assertReplayedHistory(t *testing.T, repo *Repository, config core.ProjectConfig, relicID, next string) {
	t.Helper()
	commits := strings.Fields(gitOutput(t, repo, "rev-list", "--first-parent", next))
	assertRelicHistoryValid(t, repo, config, relicID, next, len(commits))
	usedIn := map[string]string{}
	for _, commit := range commits {
		pack, err := core.DecodeRelicOperationPack(relicBlob(t, repo, commit+":operation.json"))
		if err != nil {
			t.Fatalf("DecodeRelicOperationPack(%s) error = %v", commit, err)
		}
		for _, operation := range pack.Operations {
			if first, used := usedIn[operation.ID]; used {
				t.Fatalf("operation %s is recorded in commit %s and again in commit %s", operation.ID, first, commit)
			}
			usedIn[operation.ID] = commit
		}
	}
}

func relicCommitAt(t *testing.T, repo *Repository, config core.ProjectConfig, relicID, commit string) RelicCommit {
	t.Helper()
	read, err := repo.ReadRelicCommit(context.Background(), config, relicID, commit)
	if err != nil {
		t.Fatalf("ReadRelicCommit(%s) error = %v", commit, err)
	}
	return read
}

func relicFieldsAt(t *testing.T, repo *Repository, commit, partID string) map[string]json.RawMessage {
	t.Helper()
	document, err := core.DecodeRelicFieldsDocument(relicBlob(t, repo, commit+":parts/"+partID+"/fields.json"))
	if err != nil {
		t.Fatalf("DecodeRelicFieldsDocument(%s, %s) error = %v", commit, partID, err)
	}
	return document.Fields
}

func assertRelicFieldValue(t *testing.T, fields map[string]json.RawMessage, name, want string) {
	t.Helper()
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := fields[name]; !ok || string(got) != string(encoded) {
		t.Fatalf("field %q = %s (present %v), want %s", name, got, ok, encoded)
	}
}

// replayedHistoryScenario has the local side add a part with a body and set
// field a on part p, and the remote side set field b on p and then save part
// q's body.
type replayedHistoryScenario struct {
	root, local, remote core.RelicSnapshot
	p, q, added         string
}

func writeReplayedHistoryScenario(t *testing.T, repo *Repository, config core.ProjectConfig) replayedHistoryScenario {
	t.Helper()
	p := relicTestPartNumbered(1).withField("heading", "Goals")
	q := relicTestPartNumbered(2).withBody("md", []byte("first notes\n"))
	root := writeRelicRoot(t, repo, config, p, q)
	added := relicTestID(3)
	addedBody := []byte("a part added here\n")
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicPartAdd(added, "3/1", addedBody), relicFieldSet(101, p.id, "a", "from here")).withBody(added, addedBody))
	second := []byte("second notes\n")
	remote := relicHistoryFrom(t, repo, config, root,
		relicOps(relicFieldSet(201, p.id, "b", "from there")),
		relicOps(relicBodySet(202, q.id, q.id, second)).withBody(q.id, second))
	return replayedHistoryScenario{root: root, local: local, remote: remote, p: p.id, q: q.id, added: added}
}

func TestReplayedRelicHistoryIsValid(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		scenario := writeReplayedHistoryScenario(t, repo, config)
		relicID := scenario.root.Record.State.RelicID
		outcome := replayDivergedSnapshots(t, repo, config, scenario.local, scenario.remote)
		requireReplayed(t, outcome)
		if outcome.firstConflict() != nil || outcome.Replayed != 1 || outcome.Skipped != 0 || outcome.ParkedHead != "" {
			t.Fatalf("outcome = %+v, want one pack replayed and nothing parked", outcome)
		}
		if parents := relicParents(t, repo, outcome.Next); len(parents) != 1 || parents[0] != scenario.remote.Head {
			t.Fatalf("next tip's parents = %v, want the remote tip %s", parents, scenario.remote.Head)
		}
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)

		fields := relicFieldsAt(t, repo, outcome.Next, scenario.p)
		assertRelicFieldValue(t, fields, "heading", "Goals")
		assertRelicFieldValue(t, fields, "a", "from here")
		assertRelicFieldValue(t, fields, "b", "from there")
		bodyPath := ":parts/" + scenario.added + "/body"
		if got, want := gitOutput(t, repo, "rev-parse", outcome.Next+bodyPath), gitOutput(t, repo, "rev-parse", scenario.local.Head+bodyPath); got != want {
			t.Fatalf("the added part's body is blob %s, want the local commit's %s", got, want)
		}
		qBody := ":parts/" + scenario.q + "/body"
		if got, want := gitOutput(t, repo, "rev-parse", outcome.Next+qBody), gitOutput(t, repo, "rev-parse", scenario.remote.Head+qBody); got != want {
			t.Fatalf("part q's body is blob %s, want the remote's %s", got, want)
		}

		replayed, err := core.DecodeRelicOperationPack(relicBlob(t, repo, outcome.Next+":operation.json"))
		if err != nil {
			t.Fatalf("DecodeRelicOperationPack() error = %v", err)
		}
		if replayed.LogicalClock != scenario.remote.Record.State.LogicalClock+1 {
			t.Fatalf("replayed logical clock = %d, want %d", replayed.LogicalClock, scenario.remote.Record.State.LogicalClock+1)
		}
		original := scenario.local.Operation
		replayed.LogicalClock, original.LogicalClock = 0, 0
		gotJSON, _ := json.Marshal(replayed)
		wantJSON, _ := json.Marshal(original)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("replayed pack = %s, want the local pack %s", gotJSON, wantJSON)
		}
	})
}

func TestReplayReadsNoBodyText(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	scenario := writeReplayedHistoryScenario(t, repo, config)
	relicID := scenario.root.Record.State.RelicID

	requests := observeRelicObjects(repo)
	outcome := replayDivergedSnapshots(t, repo, config, scenario.local, scenario.remote)
	repo.relicObjectObserver = nil
	requireReplayed(t, outcome)

	bodies := map[string]bool{}
	for _, commit := range []string{scenario.root.Head, scenario.local.Head, scenario.remote.Head, outcome.Next} {
		for _, line := range relicLines(gitOutput(t, repo, "ls-tree", "-r", commit, "parts/")) {
			meta, path, _ := strings.Cut(line, "\t")
			if strings.HasSuffix(path, "/body") {
				bodies[strings.Fields(meta)[2]] = true
			}
		}
	}
	if len(bodies) < 3 {
		t.Fatalf("found %d body blobs, want the scenario's three", len(bodies))
	}
	if len(*requests) == 0 {
		t.Fatalf("the replay asked for no relic object")
	}
	for _, request := range *requests {
		if bodies[request] || strings.HasSuffix(request, "/body") {
			t.Fatalf("replaying relic %s asked for body %q; all requests: %q", relicID, request, *requests)
		}
	}
}

// TestReplayKeepsBothTextsOfTheSameBody has both sides save one part's body
// from the same version. The local save is written onto the remote tip and
// not applied, the remote's text stands, and the conflict holds all three.
func TestReplayKeepsBothTextsOfTheSameBody(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
		root := writeRelicRoot(t, repo, config, p)
		ours, theirs := []byte("the text saved here\n"), []byte("the text saved there, longer\n")
		local := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(101, p.id, p.id, ours)).withBody(p.id, ours))
		remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, theirs)).withBody(p.id, theirs))

		outcome := replayDivergedSnapshots(t, repo, config, local, remote)
		requireReplayed(t, outcome)
		conflict := outcome.firstConflict()
		if conflict == nil || conflict.Type != core.RelicConflictBody || conflict.Part != p.id || conflict.Body == nil || conflict.Body.Base == nil {
			t.Fatalf("conflict = %+v, want a body conflict on part %s with three versions", conflict, p.id)
		}
		bodyPath := ":parts/" + p.id + "/body"
		for _, check := range []struct {
			name    string
			got     core.RelicBodyVersion
			commit  string
			version string
			bytes   int
		}{
			{"base", *conflict.Body.Base, root.Head, p.id, len("shared text\n")},
			{"ours", conflict.Body.Ours, local.Head, relicTestID(101), len(ours)},
			{"theirs", conflict.Body.Theirs, remote.Head, relicTestID(201), len(theirs)},
		} {
			want := core.RelicBodyVersion{
				Version: check.version, Format: "md", Bytes: int64(check.bytes),
				Object: gitOutput(t, repo, "rev-parse", check.commit+bodyPath),
			}
			if check.got.Version != want.Version || check.got.Format != want.Format || check.got.Bytes != want.Bytes ||
				check.got.Object != want.Object || check.got.Text != nil || check.got.Base64 != nil {
				t.Fatalf("%s = %+v, want %+v", check.name, check.got, want)
			}
		}
		if conflict.Unreplayed != 0 || len(conflict.Unapplied) != 0 || outcome.Replayed != 1 || len(outcome.Conflicts) != 1 {
			t.Fatalf("outcome = %+v, want the one pack written, nothing unreplayed or unapplied, and one conflict", outcome)
		}
		if parents := relicParents(t, repo, outcome.Next); len(parents) != 1 || parents[0] != remote.Head || outcome.ParkedHead != local.Head {
			t.Fatalf("next's parents = %v, parked = %s; want the remote tip %s and the local tip %s",
				parents, outcome.ParkedHead, remote.Head, local.Head)
		}
		// The save is in the history, as a save the fold did not apply.
		written := relicCommitAt(t, repo, config, root.Record.State.RelicID, outcome.Next)
		if len(written.Operation.Operations) != 1 || written.Operation.Operations[0].ID != relicTestID(101) {
			t.Fatalf("written pack = %+v, want the local save", written.Operation)
		}
		assertReplayedHistory(t, repo, config, root.Record.State.RelicID, outcome.Next)
		if got, want := gitOutput(t, repo, "rev-parse", outcome.Next+bodyPath), gitOutput(t, repo, "rev-parse", remote.Head+bodyPath); got != want {
			t.Fatalf("the body at the next tip is %s, want the remote's %s", got, want)
		}
	})
}

func TestReplayTreatsIdenticalBodiesAsAgreement(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	same := []byte("the same new text\n")
	local := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(101, p.id, p.id, same)).withBody(p.id, same))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, same)).withBody(p.id, same))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	// The local save changes nothing once the two sides agree, so no commit
	// records it.
	if outcome.firstConflict() != nil || outcome.ParkedHead != "" || outcome.Skipped != 1 || outcome.Next != remote.Head {
		t.Fatalf("outcome = %+v, want no conflict and the pack skipped", outcome)
	}
	part, _ := relicCommitAt(t, repo, config, root.Record.State.RelicID, outcome.Next).Record.State.Relic.Part(p.id)
	if part.Body == nil || part.Body.Version != relicTestID(201) {
		t.Fatalf("body at the next tip = %+v, want the remote's version %s", part.Body, relicTestID(201))
	}
	assertReplayedHistory(t, repo, config, root.Record.State.RelicID, outcome.Next)
}

// TestASaveOnAnIdenticalSaveReplaysAsAnOrdinarySave has both sides save the
// same text to one part, and the local side save again on top of its own
// save before it synchronizes. The second save started from the text that
// stands, so it replays as an ordinary save rebased onto origin's version: no
// conflict and no merge.
func TestASaveOnAnIdenticalSaveReplaysAsAnOrdinarySave(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	relicID := root.Record.State.RelicID
	same, after := []byte("the same new text\n"), []byte("the same new text\nand a line saved after it\n")
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicBodySet(101, p.id, p.id, same)).withBody(p.id, same),
		relicOps(relicBodySet(102, p.id, relicTestID(101), after)).withBody(p.id, after))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, same)).withBody(p.id, same))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.firstConflict() != nil || outcome.ParkedHead != "" || outcome.Skipped != 1 || outcome.Replayed != 1 || len(outcome.Warnings) != 0 {
		t.Fatalf("outcome = %+v, want no conflict, the identical save skipped, the second save replayed and no warning", outcome)
	}
	next := relicCommitAt(t, repo, config, relicID, outcome.Next)
	if len(next.Operation.Operations) != 1 {
		t.Fatalf("replayed pack = %+v, want the second save alone and no merge", next.Operation)
	}
	save := next.Operation.Operations[0]
	if save.ID != relicTestID(102) || save.Type != core.RelicOperationPartBodySet || save.Body.Base != relicTestID(201) {
		t.Fatalf("replayed save = %+v, want %s rebased onto origin's version %s", save, relicTestID(102), relicTestID(201))
	}
	part, _ := next.Record.State.Relic.Part(p.id)
	if part.Body == nil || part.Body.Version != relicTestID(102) {
		t.Fatalf("body at the next tip = %+v, want the second save's version %s", part.Body, relicTestID(102))
	}
	if got := string(relicBlob(t, repo, outcome.Next+":parts/"+p.id+"/body")); got != string(after) {
		t.Fatalf("body at the next tip = %q, want %q", got, after)
	}
	assertReplayedHistory(t, repo, config, relicID, outcome.Next)
}

// TestReplayGoesOnPastABodyConflict replays a title, a conflicting body save
// and a property: the title and the property apply around the save, which is
// written and not applied.
func TestReplayGoesOnPastABodyConflict(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	relicID := root.Record.State.RelicID
	ours, theirs := []byte("saved here\n"), []byte("saved there\n")
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicTitleSet(101, "The title from here")),
		relicOps(relicBodySet(102, p.id, p.id, ours)).withBody(p.id, ours),
		relicOps(relicPropertySet(103, "owner", "here")))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, theirs)).withBody(p.id, theirs))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.firstConflict() == nil || outcome.firstConflict().Type != core.RelicConflictBody || outcome.firstConflict().Unreplayed != 0 {
		t.Fatalf("conflict = %+v, want a body conflict with nothing unreplayed", outcome.firstConflict())
	}
	if outcome.Replayed != 3 || outcome.ParkedHead != local.Head {
		t.Fatalf("replayed = %d, parked = %s; want 3 and the local tip %s", outcome.Replayed, outcome.ParkedHead, local.Head)
	}
	chain := strings.Fields(gitOutput(t, repo, "rev-list", "--first-parent", outcome.Next))
	if len(chain) < 4 || chain[3] != remote.Head {
		t.Fatalf("next tip's history = %v, want three commits on the remote tip %s", chain, remote.Head)
	}
	next := relicCommitAt(t, repo, config, relicID, outcome.Next)
	if next.Record.State.Relic.Title != "The title from here" {
		t.Fatalf("title at the next tip = %q, want the local one", next.Record.State.Relic.Title)
	}
	if got := string(next.Record.State.Relic.Properties["owner"]); got != `"here"` {
		t.Fatalf("the property after the conflict = %s, want it applied", got)
	}
	if part, _ := next.Record.State.Relic.Part(p.id); part.Body == nil || part.Body.Version != relicTestID(201) {
		t.Fatalf("body at the next tip = %+v, want the remote's version", part.Body)
	}
	if conflict := outcome.firstConflict().Body; conflict == nil || conflict.Ours.Version != relicTestID(102) || conflict.Theirs.Version != relicTestID(201) {
		t.Fatalf("body conflict = %+v, want ours %s and theirs %s", conflict, relicTestID(102), relicTestID(201))
	}
	assertReplayedHistory(t, repo, config, relicID, outcome.Next)
}

func TestReplayOntoADeletedRelicIsATombstoneConflict(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root := writeRelicRoot(t, repo, config)
	local := relicHistoryFrom(t, repo, config, root, relicOps(relicTitleSet(101, "The title from here")))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicTombstone(201)))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	conflict := outcome.firstConflict()
	if conflict == nil || conflict.Type != core.RelicConflictTombstone || conflict.Tombstone == nil ||
		conflict.Tombstone.OperationID != relicTestID(101) || conflict.Tombstone.Operation != core.RelicOperationTitleSet {
		t.Fatalf("conflict = %+v, want a tombstone conflict naming title.set %s", conflict, relicTestID(101))
	}
	if conflict.Unreplayed != 1 || outcome.Next != remote.Head || outcome.ParkedHead != local.Head {
		t.Fatalf("outcome = %+v, want one pack unreplayed, the remote tip next and the local tip parked", outcome)
	}
}

// requireUnapplied asserts the first conflict's list of the other local
// operations the replay did not apply.
func requireUnapplied(t *testing.T, outcome relicReconcileOutcome, want ...core.RelicUnappliedOperation) {
	t.Helper()
	if outcome.firstConflict() == nil {
		t.Fatalf("outcome = %+v, want a conflict", outcome)
	}
	got := outcome.firstConflict().Unapplied
	if len(got) != len(want) {
		t.Fatalf("unapplied = %+v, want %+v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("unapplied = %+v, want %+v", got, want)
		}
	}
}

func unappliedAt(operation core.RelicOperation, commit core.RelicSnapshot) core.RelicUnappliedOperation {
	return core.RelicUnappliedOperation{OperationID: operation.ID, Operation: operation.Type, Commit: commit.Head}
}

// TestABodyConflictAppliesTheOtherLocalChanges has the other local changes
// beside a conflicting save, in its command or a later one, applied and none
// of them listed as unapplied.
func TestABodyConflictAppliesTheOtherLocalChanges(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	relicID := root.Record.State.RelicID
	ours, theirs := []byte("saved here\n"), []byte("saved there\n")
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, p.id, p.id, theirs)).withBody(p.id, theirs))
	applied := func(t *testing.T, outcome relicReconcileOutcome, title string, owner bool) {
		t.Helper()
		requireReplayed(t, outcome)
		if len(outcome.Conflicts) != 1 || outcome.Conflicts[0].Type != core.RelicConflictBody || outcome.Conflicts[0].Unreplayed != 0 {
			t.Fatalf("conflicts = %+v, want one body conflict with nothing unreplayed", outcome.Conflicts)
		}
		requireUnapplied(t, outcome)
		relic := relicCommitAt(t, repo, config, relicID, outcome.Next).Record.State.Relic
		if relic.Title != title {
			t.Fatalf("title = %q, want %q", relic.Title, title)
		}
		if _, set := relic.Properties["owner"]; set != owner {
			t.Fatalf("properties = %v, want owner set %v", relic.Properties, owner)
		}
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)
	}

	t.Run("in the same command", func(t *testing.T) {
		body, property, title := relicBodySet(101, p.id, p.id, ours), relicPropertySet(102, "owner", "here"), relicTitleSet(103, "Kept title")
		local := relicHistoryFrom(t, repo, config, root, relicOps(body, property, title).withBody(p.id, ours))
		applied(t, replayDivergedSnapshots(t, repo, config, local, remote), "Kept title", true)
	})

	t.Run("in a later command", func(t *testing.T) {
		body, title := relicBodySet(111, p.id, p.id, ours), relicTitleSet(112, "Kept title")
		first := relicHistoryFrom(t, repo, config, root, relicOps(body).withBody(p.id, ours))
		local := relicHistoryFrom(t, repo, config, first, relicOps(title))
		applied(t, replayDivergedSnapshots(t, repo, config, local, remote), "Kept title", false)
	})

	t.Run("beside one the remote already holds", func(t *testing.T) {
		body, title, property := relicBodySet(121, p.id, p.id, ours), relicTitleSet(122, "Kept title"), relicPropertySet(123, "owner", "here")
		first := relicHistoryFrom(t, repo, config, root, relicOps(body, title).withBody(p.id, ours))
		local := relicHistoryFrom(t, repo, config, first, relicOps(property))
		holding := relicHistoryFrom(t, repo, config, remote, relicOps(property))
		outcome := replayDivergedSnapshots(t, repo, config, local, holding)
		applied(t, outcome, "Kept title", true)
		if outcome.Skipped != 1 {
			t.Fatalf("skipped = %d, want the held pack skipped", outcome.Skipped)
		}
	})
}

func TestATombstoneConflictNamesTheOtherLocalChanges(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root := writeRelicRoot(t, repo, config)
	title, owner, reviewer := relicTitleSet(101, "Lost title"), relicPropertySet(102, "owner", "here"), relicPropertySet(103, "reviewer", "here")
	first := relicHistoryFrom(t, repo, config, root, relicOps(title, owner))
	local := relicHistoryFrom(t, repo, config, first, relicOps(reviewer))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicTombstone(201)))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	conflict := outcome.firstConflict()
	if conflict == nil || conflict.Type != core.RelicConflictTombstone || conflict.Tombstone == nil ||
		conflict.Tombstone.OperationID != title.ID || conflict.Unreplayed != 2 {
		t.Fatalf("conflict = %+v, want a tombstone conflict naming %s with two packs unreplayed", conflict, title.ID)
	}
	requireUnapplied(t, outcome, unappliedAt(owner, first), unappliedAt(reviewer, local))
}

func TestReplayingADeletionOverAnEditDeletes(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root := writeRelicRoot(t, repo, config)
	relicID := root.Record.State.RelicID
	local := relicHistoryFrom(t, repo, config, root, relicOps(relicTombstone(101)))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicTitleSet(201, "The title from there")))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.firstConflict() != nil || outcome.Replayed != 1 || outcome.ParkedHead != "" {
		t.Fatalf("outcome = %+v, want the deletion replayed", outcome)
	}
	relic := relicCommitAt(t, repo, config, relicID, outcome.Next).Record.State.Relic
	if !relic.Deleted || relic.Title != "The title from there" {
		t.Fatalf("relic at the next tip = deleted %v, title %q; want deleted holding the remote's title", relic.Deleted, relic.Title)
	}
	assertReplayedHistory(t, repo, config, relicID, outcome.Next)
}

func TestReplayCombinedFieldsOverTheTotalApplyAndWarn(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		p := relicTestPartNumbered(1)
		root := writeRelicRoot(t, repo, config, p)
		relicID := root.Record.State.RelicID
		here, there := strings.Repeat("h", 9*1024), strings.Repeat("t", 9*1024)
		local := relicHistoryFrom(t, repo, config, root, relicOps(relicFieldSet(101, p.id, "here", here)))
		remote := relicHistoryFrom(t, repo, config, root, relicOps(relicFieldSet(201, p.id, "there", there)))

		outcome := replayDivergedSnapshots(t, repo, config, local, remote)
		requireReplayed(t, outcome)
		if outcome.firstConflict() != nil || outcome.Replayed != 1 {
			t.Fatalf("outcome = %+v, want the field replayed without a conflict", outcome)
		}
		fields := relicFieldsAt(t, repo, outcome.Next, p.id)
		assertRelicFieldValue(t, fields, "here", here)
		assertRelicFieldValue(t, fields, "there", there)
		size := relicObjectSize(t, repo, outcome.Next+":parts/"+p.id+"/fields.json")
		if size <= core.MaxRelicPartFieldsBytes {
			t.Fatalf("combined fields are %d bytes, want them over %d", size, core.MaxRelicPartFieldsBytes)
		}
		if len(outcome.Warnings) != 1 {
			t.Fatalf("warnings = %+v, want one", outcome.Warnings)
		}
		warning := outcome.Warnings[0]
		for _, want := range []string{"relic " + relicID + ":", "part " + p.id, strconv.FormatInt(size, 10), "16384"} {
			if warning.Code != core.WarningRelicOverLimit || !strings.Contains(warning.Message, want) {
				t.Fatalf("warning = %+v, want code %s naming %q", warning, core.WarningRelicOverLimit, want)
			}
		}
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)
	})
}

// A replay that grows a part whose fields were already over the total warns
// as one that takes them over it does: the part only grew further.
func TestReplayGrowingFieldsAlreadyOverTheTotalWarns(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1)
	root := writeRelicRoot(t, repo, config, p)
	relicID := root.Record.State.RelicID
	// Two clones' 9 KiB fields, already combined on the remote's side.
	there := strings.Repeat("t", 9*1024)
	local := relicHistoryFrom(t, repo, config, root, relicOps(relicFieldSet(101, p.id, "here", "more")))
	remote := relicHistoryFrom(t, repo, config, root, relicOps(
		relicFieldSet(201, p.id, "there", there), relicFieldSet(202, p.id, "also", there)))
	if size := relicObjectSize(t, repo, remote.Head+":parts/"+p.id+"/fields.json"); size <= core.MaxRelicPartFieldsBytes {
		t.Fatalf("the remote's fields are %d bytes, want them over %d already", size, core.MaxRelicPartFieldsBytes)
	}

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.firstConflict() != nil || outcome.Replayed != 1 {
		t.Fatalf("outcome = %+v, want the field replayed without a conflict", outcome)
	}
	if len(outcome.Warnings) != 1 || outcome.Warnings[0].Code != core.WarningRelicOverLimit ||
		!strings.Contains(outcome.Warnings[0].Message, "part "+p.id) {
		t.Fatalf("warnings = %+v, want one %s naming part %s", outcome.Warnings, core.WarningRelicOverLimit, p.id)
	}
	assertReplayedHistory(t, repo, config, relicID, outcome.Next)
}

func TestReplayNeverRecordsAnOperationTwice(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root := writeRelicRoot(t, repo, config)
	relicID := root.Record.State.RelicID
	// The remote already holds the first local pack, under a commit of its own.
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicTitleSet(101, "The shared title")),
		relicOps(relicPropertySet(102, "owner", "here")))
	remote := relicHistoryFrom(t, repo, config, root,
		relicOps(relicPropertySet(201, "reviewer", "there")),
		relicOps(relicTitleSet(101, "The shared title")))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.firstConflict() != nil || outcome.Skipped != 1 || outcome.Replayed != 1 {
		t.Fatalf("outcome = %+v, want one pack skipped and one replayed", outcome)
	}
	assertReplayedHistory(t, repo, config, relicID, outcome.Next)

	// The same local commits met again, as a retry would meet them, are all
	// held already, and nothing is written.
	again := replayDiverged(t, repo, config, relicID, local.Head, outcome.Next)
	requireReplayed(t, again)
	if again.Next != outcome.Next || again.Skipped != 2 || again.Replayed != 0 || again.firstConflict() != nil {
		t.Fatalf("retry outcome = %+v, want both packs skipped and the same tip %s", again, outcome.Next)
	}
}

func TestReplayKeepsTheStoredBodyFormatWhenComparing(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	p := relicTestPartNumbered(1).withBody("txt", []byte("shared text\n"))
	root := writeRelicRoot(t, repo, config, p)
	same := []byte("the same new text\n")
	// The local save inherits the stored label, which the service writes into
	// the operation; the remote one asked for md.
	local := relicHistoryFrom(t, repo, config, root,
		relicOps(relicBodySetWithFormat(101, p.id, p.id, "txt", same)).withBody(p.id, same))
	remote := relicHistoryFrom(t, repo, config, root,
		relicOps(relicBodySetWithFormat(201, p.id, p.id, "md", same)).withBody(p.id, same))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.firstConflict() == nil || outcome.firstConflict().Type != core.RelicConflictBody || outcome.firstConflict().Part != p.id {
		t.Fatalf("conflict = %+v, want a body conflict on part %s", outcome.firstConflict(), p.id)
	}
	if body := outcome.firstConflict().Body; body.Ours.Object != body.Theirs.Object || body.Ours.Format != "txt" || body.Theirs.Format != "md" {
		t.Fatalf("body conflict = %+v, want the same blob under txt and md", body)
	}
}

func TestReplayKeepsARemovedPartRemovedAndWarns(t *testing.T) {
	t.Parallel()
	for _, direction := range []struct {
		name          string
		local, remote core.RelicOperation
		field, value  string
	}{
		{
			name:  "removed there and edited here",
			local: relicFieldSet(101, relicTestID(1), "status", "edited here"), remote: relicPartChange(201, core.RelicOperationPartRemove, relicTestID(1)),
			field: "status", value: "edited here",
		},
		{
			name:  "edited there and removed here",
			local: relicPartChange(101, core.RelicOperationPartRemove, relicTestID(1)), remote: relicFieldSet(201, relicTestID(1), "status", "edited there"),
			field: "status", value: "edited there",
		},
	} {
		t.Run(direction.name, func(t *testing.T) {
			t.Parallel()
			repo, config := relicRepository(t, testrepo.FormatSHA1)
			p := relicTestPartNumbered(1).withField("heading", "Goals")
			root := writeRelicRoot(t, repo, config, p)
			relicID := root.Record.State.RelicID
			local := relicHistoryFrom(t, repo, config, root, relicOps(direction.local))
			remote := relicHistoryFrom(t, repo, config, root, relicOps(direction.remote))

			outcome := replayDivergedSnapshots(t, repo, config, local, remote)
			requireReplayed(t, outcome)
			if outcome.firstConflict() != nil || outcome.Replayed != 1 {
				t.Fatalf("outcome = %+v, want the local pack replayed", outcome)
			}
			part, _ := relicCommitAt(t, repo, config, relicID, outcome.Next).Record.State.Relic.Part(p.id)
			if !part.Removed {
				t.Fatalf("part %s at the next tip = %+v, want it removed", p.id, part)
			}
			assertRelicFieldValue(t, relicFieldsAt(t, repo, outcome.Next, p.id), direction.field, direction.value)
			if len(outcome.Warnings) != 1 || outcome.Warnings[0].Code != core.WarningRelicEditOnRemovedPart ||
				!strings.Contains(outcome.Warnings[0].Message, "part "+p.id) {
				t.Fatalf("warnings = %+v, want one %s naming part %s", outcome.Warnings, core.WarningRelicEditOnRemovedPart, p.id)
			}
			assertReplayedHistory(t, repo, config, relicID, outcome.Next)
		})
	}
}

func TestReplaySkipsOperationsTheOtherSideAlreadyHolds(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root := writeRelicRoot(t, repo, config)
	operations := []core.RelicOperation{relicTitleSet(101, "The shared title"), relicPropertySet(102, "owner", "here")}
	local := relicHistoryFrom(t, repo, config, root, relicOps(operations...))
	remote := relicHistoryFrom(t, repo, config, root,
		relicOps(relicPropertySet(201, "reviewer", "there")),
		relicOps(operations...))

	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	requireReplayed(t, outcome)
	if outcome.Skipped != 1 || outcome.Replayed != 0 || outcome.Next != remote.Head || outcome.ParkedHead != "" || outcome.firstConflict() != nil {
		t.Fatalf("outcome = %+v, want the pack skipped and the remote tip %s next", outcome, remote.Head)
	}
}

func TestAReplayThatCannotFoldMovesNothing(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root := writeRelicRoot(t, repo, config)
	relicID := root.Record.State.RelicID
	// No writer restores a live relic in the same pack as an edit. The state
	// beside the forged pack is the edit's alone.
	title := relicTitleSet(101, "A forged title")
	forged := relicChildPack(root, core.RelicOperation{ID: relicTestID(102), Type: core.RelicOperationRestore}, title)
	record := foldRelic(t, &root, relicChildPack(root, title))
	local := forgeRelicCommit(t, repo, root.Head, encodedRelicDocument(t, forged), encodedRelicDocument(t, record.State), nil)
	remote := relicHistoryFrom(t, repo, config, root, relicOps(relicPropertySet(201, "reviewer", "there")))

	outcome := replayDiverged(t, repo, config, relicID, local, remote.Head)
	if outcome.Err == nil || !strings.HasPrefix(outcome.Err.Error(), "relic "+relicID) {
		t.Fatalf("outcome = %+v, want an error naming relic %s", outcome, relicID)
	}
	if outcome.Next != "" || outcome.ParkedHead != "" || outcome.firstConflict() != nil {
		t.Fatalf("outcome = %+v, want nothing to move", outcome)
	}
}

func TestClassifyRelicHeadsSortsEachPair(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	ctx := context.Background()
	var pairs []relicReconcileRequest
	for number := 1; number <= 4; number++ {
		root := writeRelicRootNumbered(t, repo, config, number)
		relicID := root.Record.State.RelicID
		older := relicHistoryFrom(t, repo, config, root, relicOps(relicTitleSet(100+number, "older")))
		switch number {
		case 1: // equal
			pairs = append(pairs, relicReconcileRequest{RelicID: relicID, Local: older.Head, Remote: older.Head})
		case 2: // local ahead
			newer := relicHistoryFrom(t, repo, config, older, relicOps(relicTitleSet(200+number, "newer")))
			pairs = append(pairs, relicReconcileRequest{RelicID: relicID, Local: newer.Head, Remote: older.Head})
		case 3: // remote ahead
			newer := relicHistoryFrom(t, repo, config, older, relicOps(relicTitleSet(200+number, "newer")))
			pairs = append(pairs, relicReconcileRequest{RelicID: relicID, Local: older.Head, Remote: newer.Head})
		case 4: // diverged
			other := relicHistoryFrom(t, repo, config, root, relicOps(relicTitleSet(300+number, "other")))
			pairs = append(pairs, relicReconcileRequest{RelicID: relicID, Local: older.Head, Remote: other.Head})
		}
	}
	commands := observeCommands(repo)
	ahead, behind, diverged, graph, err := repo.classifyRelicHeads(ctx, pairs)
	ran := *commands
	repo.commandObserver = nil
	if err != nil {
		t.Fatalf("classifyRelicHeads() error = %v", err)
	}
	if len(ahead) != 1 || ahead[0] != pairs[1] || len(behind) != 1 || behind[0] != pairs[2] || len(diverged) != 1 || diverged[0] != pairs[3] {
		t.Fatalf("classifyRelicHeads() = ahead %v, behind %v, diverged %v", ahead, behind, diverged)
	}
	if countCommand(ran, "rev-list", "--parents", "--stdin") != 1 {
		t.Fatalf("classifyRelicHeads() ran %q, want one rev-list --parents --stdin", ran)
	}
	if _, found := graph[pairs[3].Local]; !found {
		t.Fatalf("the graph lacks the diverged local tip")
	}
}

// writeMergeScenario has both sides save part p's six-line body from its
// first version, the local side changing line 5 and the remote line 2.
func writeMergeScenario(t *testing.T, repo *Repository, config core.ProjectConfig) (root, local, remote core.RelicSnapshot, p string) {
	t.Helper()
	part := relicTestPartNumbered(1).withBody("md", []byte("one\ntwo\nthree\nfour\nfive\nsix\n"))
	root = writeRelicRoot(t, repo, config, part)
	ours, theirs := []byte("one\ntwo\nthree\nfour\nFIVE\nsix\n"), []byte("one\nTWO\nthree\nfour\nfive\nsix\n")
	local = relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(101, part.id, part.id, ours)).withBody(part.id, ours))
	remote = relicHistoryFrom(t, repo, config, root, relicOps(relicBodySet(201, part.id, part.id, theirs)).withBody(part.id, theirs))
	return root, local, remote, part.id
}

func TestReplayMergesAStaleSaveDeterministically(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		root, local, remote, p := writeMergeScenario(t, repo, config)
		relicID := root.Record.State.RelicID
		outcome := replayDivergedSnapshots(t, repo, config, local, remote)
		requireReplayed(t, outcome)
		if outcome.firstConflict() != nil || outcome.Replayed != 1 || len(outcome.Warnings) != 1 ||
			outcome.Warnings[0].Code != core.WarningRelicBodyMerged {
			t.Fatalf("outcome = %+v, want one merged pack and its warning", outcome)
		}
		assertReplayedHistory(t, repo, config, relicID, outcome.Next)
		if got := string(relicBlob(t, repo, outcome.Next+":parts/"+p+"/body")); got != "one\nTWO\nthree\nfour\nFIVE\nsix\n" {
			t.Fatalf("merged body = %q", got)
		}
		next := relicCommitAt(t, repo, config, relicID, outcome.Next)
		if next.Operation.MinReader != core.RelicMergeMinReader || len(next.Operation.Operations) != 2 {
			t.Fatalf("replayed pack = %+v, want the save and the merge at %d", next.Operation, core.RelicMergeMinReader)
		}
		merge := next.Operation.Operations[1]
		wantID := core.RelicMergeOperationID(relicID, p, relicTestID(101), relicTestID(201), core.RelicLineMergeMethod, local.Operation.WallTime)
		if merge.ID != wantID || merge.Type != core.RelicOperationPartBodyMerge {
			t.Fatalf("merge = %+v, want ID %s", merge, wantID)
		}
		if got, want := gitOutput(t, repo, "rev-parse", outcome.Next+":merges/"+merge.ID),
			gitOutput(t, repo, "rev-parse", local.Head+":parts/"+p+"/body"); got != want {
			t.Fatalf("merges/%s = %s, want the local commit's body blob %s", merge.ID, got, want)
		}
		again := replayDivergedSnapshots(t, repo, config, local, remote)
		if got, want := gitOutput(t, repo, "rev-parse", again.Next+"^{tree}"), gitOutput(t, repo, "rev-parse", outcome.Next+"^{tree}"); got != want {
			t.Fatalf("a second replay wrote tree %s, the first %s", got, want)
		}
	})
}

func TestReplayReadsBodiesOnlyForAMerge(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	root, local, remote, p := writeMergeScenario(t, repo, config)
	requests := observeRelicObjects(repo)
	outcome := replayDivergedSnapshots(t, repo, config, local, remote)
	repo.relicObjectObserver = nil
	requireReplayed(t, outcome)
	if outcome.firstConflict() != nil {
		t.Fatalf("conflict = %+v", outcome.firstConflict())
	}
	bodies := map[string]bool{}
	for _, commit := range []string{root.Head, local.Head, remote.Head} {
		bodies[gitOutput(t, repo, "rev-parse", commit+":parts/"+p+"/body")] = true
	}
	read := map[string]int{}
	for _, request := range *requests {
		if strings.HasSuffix(request, "/body") {
			t.Fatalf("the replay asked for %q by path", request)
		}
		if bodies[request] {
			read[request]++
		}
	}
	if len(read) != 3 {
		t.Fatalf("the replay read bodies %v, want the three texts once each; requests %q", read, *requests)
	}
	for blob, count := range read {
		if count != 1 {
			t.Fatalf("the replay read body %s %d times", blob, count)
		}
	}
}

func TestSaveFromACompactedVersionIsBaseDropped(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		ctx := context.Background()
		retired := relicToCompact(t, repo, config, 1, false)
		relicID := retired.Record.State.RelicID
		p := relicTestID(1)
		version := bodyBaseOf(retired, p)
		ours := []byte("the decision we kept\nand a line saved here\n")
		local := relicHistoryFrom(t, repo, config, retired, relicOps(relicBodySet(101, p, version, ours)).withBody(p, ours))
		pointRelicRef(t, repo, relicID, retired.Head)
		checkpoint := writeRelicCheckpoint(t, repo, config, retired, core.RelicBoundaryRetired)
		if bodyBaseOf(checkpoint, p) != version {
			t.Fatalf("the checkpoint holds body version %s, want %s kept", bodyBaseOf(checkpoint, p), version)
		}
		theirs := []byte("a line saved there\nthe decision we kept\n")
		remote := relicHistoryFrom(t, repo, config, checkpoint, relicOps(relicBodySet(201, p, version, theirs)).withBody(p, theirs))
		summary, _ := checkpoint.Operation.Checkpoint()

		requests := observeRelicObjects(repo)
		objects := repo.newRelicReplayObjects()
		defer objects.close()
		outcome := repo.replayAcrossGenerations(ctx, objects, config, relicReconcileRequest{RelicID: relicID, Local: local.Head, Remote: remote.Head},
			[]string{retired.Head, local.Head}, []core.RelicOperationPack{checkpoint.Operation, remote.Operation}, summary.CompactedOperations, false)
		repo.relicObjectObserver = nil
		if outcome.Err != nil || outcome.firstConflict() == nil || outcome.firstConflict().Type != core.RelicConflictBody ||
			outcome.firstConflict().Body == nil || outcome.firstConflict().Body.Reason != core.RelicMergeBaseDropped {
			t.Fatalf("outcome = %+v, want a base-dropped body conflict", outcome)
		}
		if outcome.ParkedHead != local.Head || outcome.Replayed != 1 {
			t.Fatalf("parked %s, replayed %d; want %s and the save written", outcome.ParkedHead, outcome.Replayed, local.Head)
		}
		for _, request := range *requests {
			if strings.HasSuffix(request, "/body") {
				t.Fatalf("a base-dropped replay read body %q", request)
			}
		}
		// The objects are written once the pass flushes; the save is on
		// origin's tip and not applied.
		if err := objects.flush(ctx); err != nil {
			t.Fatalf("flush() error = %v", err)
		}
		requireWrittenOnto(t, repo, outcome.Next, remote.Head)
		if got := relicBodyVersionAtTip(t, repo, config, relicID, outcome.Next, p); got != relicTestID(201) {
			t.Fatalf("body version = %s, want origin's", got)
		}
	})
}

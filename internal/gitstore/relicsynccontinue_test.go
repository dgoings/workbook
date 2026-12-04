package gitstore

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// requireWrittenOnto requires head to be one commit on parent.
func requireWrittenOnto(t *testing.T, repo *Repository, head, parent string) {
	t.Helper()
	if parents := relicParents(t, repo, head); len(parents) != 1 || parents[0] != parent {
		t.Fatalf("%s has parents %v, want %s", head, parents, parent)
	}
}

// parkedRelicRefs lists the parked tips this clone holds for relicID.
func parkedRelicRefs(t *testing.T, repo *Repository, relicID string) []string {
	t.Helper()
	return relicLines(gitOutput(t, repo, "for-each-ref", "--format=%(refname)", relicParkedRefPrefix+relicID+"/"))
}

// TestSyncAfterAConflictPublishesTheOtherChanges has second save a body that
// first saved too, and then set a title. The fetch reports the conflict and
// applies the title. First moves on before second publishes, as when second's
// push is refused, so second's next sync replays again: it meets no new
// conflict and parks nothing new. First then folds second's history to the
// same relic second holds.
func TestSyncAfterAConflictPublishesTheOtherChanges(t *testing.T) {
	t.Parallel()
	forBothSyncFormats(t, func(t *testing.T, first, second *Repository, config core.ProjectConfig) {
		ctx := context.Background()
		p := relicTestPartNumbered(1).withBody("md", []byte("shared text\n"))
		root := sharedRelic(t, first, second, config, 1, p)
		relicID := root.Operation.RelicID

		theirs := []byte("saved there\n")
		writeRelicChild(t, first, config, root, map[string]core.RelicPartContent{p.id: {Body: theirs, HasBody: true}},
			relicBodySet(730001, p.id, p.id, theirs))
		publishRelicRefs(t, first)
		ours := []byte("saved here\n")
		saved := writeRelicChild(t, second, config, root, map[string]core.RelicPartContent{p.id: {Body: ours, HasBody: true}},
			relicBodySet(730101, p.id, p.id, ours))
		local := writeRelicChild(t, second, config, saved, nil, relicTitleSet(730102, "Kept title"))

		fetched, err := second.Fetch(ctx, config)
		if core.CategoryOf(err) != core.CategoryConflict {
			t.Fatalf("Fetch() error = %v, want a conflict; result = %+v", err, fetched)
		}
		assertRelicSyncOutcome(t, fetched, relicID, SyncConflicted)
		if len(fetched.RelicConflicts) != 1 || fetched.RelicConflicts[0].Unreplayed != 0 ||
			!strings.Contains(core.RelicConflictDetail(fetched.RelicConflicts[0]), "other local changes to the relic were applied") {
			t.Fatalf("conflicts = %+v, want one that says the other changes were applied", fetched.RelicConflicts)
		}
		if got := refValue(t, second, fetched.RelicConflicts[0].ParkedRef); got != local.Head {
			t.Fatalf("parked tip = %s, want the local tip %s", got, local.Head)
		}
		if title := readRelicTip(t, second, config, relicID).Record.State.Relic.Title; title != "Kept title" {
			t.Fatalf("title after the fetch = %q, want the local one", title)
		}

		// First moves on before second publishes.
		fetchRelics(t, first, config)
		writeRelicChild(t, first, config, readRelicTip(t, first, config, relicID), nil, relicPropertySet(730002, "owner", "first"))
		publishRelicRefs(t, first)

		synced := syncClean(t, second, config)
		assertRelicSyncOutcome(t, synced.Fetch, relicID, SyncReconciled)
		assertRelicSyncOutcome(t, synced.Push, relicID, SyncPublished)
		if len(synced.Fetch.RelicConflicts) != 0 {
			t.Fatalf("the second sync met conflicts %+v, want none", synced.Fetch.RelicConflicts)
		}
		if parked := parkedRelicRefs(t, second, relicID); len(parked) != 1 {
			t.Fatalf("parked tips = %q, want only the first", parked)
		}

		assertRelicSyncOutcome(t, fetchRelics(t, first, config), relicID, SyncFastForwarded)
		ours1, theirs1 := readRelicTip(t, second, config, relicID), readRelicTip(t, first, config, relicID)
		if ours1.Head != theirs1.Head || !reflect.DeepEqual(ours1.Record, theirs1.Record) {
			t.Fatalf("first holds %s, second %s; want the same relic", theirs1.Head, ours1.Head)
		}
		relic := theirs1.Record.State.Relic
		part, _ := relic.Part(p.id)
		if relic.Title != "Kept title" || string(relic.Properties["owner"]) != `"first"` ||
			part.Body == nil || part.Body.Version != relicTestID(730001) {
			t.Fatalf("relic = %+v, body %+v; want second's title, first's property and first's text", relic, part.Body)
		}
		assertRelicHistoryValid(t, first, config, relicID, theirs1.Head,
			len(strings.Fields(gitOutput(t, first, "rev-list", "--first-parent", theirs1.Head))))
	})
}

// TestASaveAboveADroppedCheckpointThatOverlapsGoesOn is
// TestASaveAboveADroppedCheckpointMerges with edits to the same line and a
// title set after the save: the checkpoint gives way to origin's history, the
// save is a conflict set aside, and the title still applies.
func TestASaveAboveADroppedCheckpointThatOverlapsGoesOn(t *testing.T) {
	t.Parallel()
	forBothSyncFormats(t, func(t *testing.T, first, second *Repository, config core.ProjectConfig) {
		ctx := context.Background()
		p := relicTestID(1)
		six := []byte(mergeText())
		tip := relicToCompact(t, first, config, 1, false)
		tip = writeRelicChild(t, first, config, tip, map[string]core.RelicPartContent{p: {Body: six, HasBody: true}},
			relicBodySet(730001, p, bodyBaseOf(tip, p), six))
		relicID := tip.Record.State.RelicID
		publishRelicRefs(t, first)
		assertRelicSyncOutcome(t, fetchRelics(t, second, config), relicID, SyncCreated)
		fetchRelics(t, first, config)

		checkpoint := writeRelicCheckpoint(t, first, config, tip, core.RelicBoundaryRetired)
		theirs := []byte(mergeText(2))
		writeRelicChild(t, second, config, tip, map[string]core.RelicPartContent{p: {Body: theirs, HasBody: true}},
			relicBodySet(730101, p, bodyBaseOf(tip, p), theirs))
		if result, err := second.Push(ctx, config); err != nil {
			t.Fatalf("second Push() error = %v; result = %+v", err, result)
		}
		if _, err := first.Push(ctx, config); core.CategoryOf(err) != core.CategoryOperational {
			t.Fatalf("first Push() error = %v, want the lease refused", err)
		}
		ours := []byte("one\nTwo, here\nthree\nfour\nfive\nsix\n")
		saved := writeRelicChild(t, first, config, checkpoint, map[string]core.RelicPartContent{p: {Body: ours, HasBody: true}},
			relicBodySet(730002, p, bodyBaseOf(checkpoint, p), ours))
		local := writeRelicChild(t, first, config, saved, nil, relicTitleSet(730003, "Kept above the checkpoint"))

		fetched, err := first.Fetch(ctx, config)
		if core.CategoryOf(err) != core.CategoryConflict {
			t.Fatalf("Fetch() error = %v, want a conflict; result = %+v", err, fetched)
		}
		assertRelicSyncOutcome(t, fetched, relicID, SyncConflicted)
		if len(fetched.RelicConflicts) != 1 || fetched.RelicConflicts[0].Type != core.RelicConflictBody ||
			fetched.RelicConflicts[0].Body.Reason != core.RelicMergeOverlap || fetched.RelicConflicts[0].Unreplayed != 0 {
			t.Fatalf("conflicts = %+v, want one overlapping body conflict the replay went on past", fetched.RelicConflicts)
		}
		if got := refValue(t, first, fetched.RelicConflicts[0].ParkedRef); got != local.Head {
			t.Fatalf("parked tip = %s, want the local tip %s", got, local.Head)
		}
		head := readRelicTip(t, first, config, relicID)
		if head.Record.State.Relic.Title != "Kept above the checkpoint" || head.Record.State.Relic.Compacted != nil {
			t.Fatalf("relic = %+v, want the title applied on origin's history", head.Record.State.Relic)
		}
		if got := string(relicBlob(t, first, head.Head+":parts/"+p+"/body")); got != string(theirs) {
			t.Fatalf("body = %q, want origin's text", got)
		}
		assertRelicHistoryValid(t, first, config, relicID, head.Head,
			len(strings.Fields(gitOutput(t, first, "rev-list", "--first-parent", head.Head))))

		synced := syncClean(t, first, config)
		assertRelicSyncOutcome(t, synced.Push, relicID, SyncPublished)
		assertRelicSyncOutcome(t, fetchRelics(t, second, config), relicID, SyncFastForwarded)
		if got := relicRefHead(t, second, relicID); got != head.Head {
			t.Fatalf("second's relic = %s, want %s", got, head.Head)
		}
	})
}

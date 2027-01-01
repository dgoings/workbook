package cli

import (
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// relicDeletedHere is a relic two clones share, which the second deleted and
// then changed again without synchronizing, while the first published an edit
// of its own. again is the second clone's relic commands after its delete, in
// order: each is a verb and the arguments that follow the relic's ID, and is
// run with --no-sync.
func relicDeletedHere(t *testing.T, again ...[]string) (first, second, relicID string) {
	t.Helper()
	first, second = cliSyncRepositories(t)
	relicID = mustCreateRelic(t, first, "Shared", "--type", "paper").Relic.ID
	if code, stdout, stderr := run(t, second, "fetch"); code != 0 {
		t.Fatalf("fetch = (%d, %q, %q)", code, stdout, stderr)
	}
	runRelicJSON(t, second, 0, "delete", relicID, "--no-sync")
	for _, command := range again {
		args := append([]string{command[0], relicID}, command[1:]...)
		runRelicJSON(t, second, 0, append(args, "--no-sync")...)
	}
	requirePublishedRelic(t, runRelicJSON(t, first, 0, "update", relicID, "--set", "elsewhere=a"), relicID)
	return first, second, relicID
}

// requireRelicAt reads the relic in the clone and requires it live or deleted,
// with each of the properties named.
func requireRelicAt(t *testing.T, clone, relicID string, deleted bool, properties ...string) {
	t.Helper()
	var listed []core.RelicSummary
	mustRelic(t, clone, &listed, "list", "--all")
	if len(listed) != 1 || listed[0].ID != relicID || listed[0].Deleted != deleted {
		t.Fatalf("list --all in %s = %+v, want %s with deleted %t", clone, listed, relicID, deleted)
	}
	var shown struct {
		Properties map[string]any `json:"properties"`
	}
	mustRelic(t, clone, &shown, "show", relicID)
	for _, property := range properties {
		if _, ok := shown.Properties[property]; !ok {
			t.Fatalf("relic show in %s holds properties %v, want %s among them", clone, shown.Properties, property)
		}
	}
}

// A clone that deletes a relic and restores it before it synchronizes asked
// for a live relic. Its sync replays the delete and then the restore onto the
// other clone's edit, so nobody is told the remote deleted the relic and no
// delete is published.
func TestSyncKeepsARelicThisCloneDeletedAndRestored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		again [][]string
		want  []string
	}{
		{"restored", [][]string{{"restore"}}, []string{"elsewhere"}},
		{"restored and edited", [][]string{{"restore"}, {"update", "--set", "here=b"}}, []string{"elsewhere", "here"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			first, second, relicID := relicDeletedHere(t, test.again...)

			code, stdout, stderr := run(t, second, "sync", "--json")
			if code != 0 {
				t.Fatalf("second sync = (%d, %q, %q), want exit 0", code, stdout, stderr)
			}
			if envelope := decodeRelicSyncEnvelope(t, stdout, "sync"); len(envelope.RelicConflict) != 0 {
				t.Fatalf("relicConflict = %+v, want none", envelope.RelicConflict)
			}
			if strings.Contains(stdout+stderr, "deleted this relic") {
				t.Fatalf("the sync says the remote deleted the relic, which nobody did:\n%s\n%s", stdout, stderr)
			}
			requireRelicAt(t, second, relicID, false, test.want...)

			if code, stdout, stderr := run(t, first, "fetch"); code != 0 {
				t.Fatalf("first fetch = (%d, %q, %q)", code, stdout, stderr)
			}
			requireRelicAt(t, first, relicID, false, test.want...)
		})
	}
}

// A clone that deletes a relic and leaves it deleted still deletes it for
// everyone: the fix for a delete that was taken back does not take back one
// that was not.
func TestSyncPublishesARelicThisCloneDeleted(t *testing.T) {
	t.Parallel()
	first, second, relicID := relicDeletedHere(t)

	if code, stdout, stderr := run(t, second, "sync", "--json"); code != 0 {
		t.Fatalf("second sync = (%d, %q, %q), want exit 0", code, stdout, stderr)
	}
	requireRelicAt(t, second, relicID, true, "elsewhere")
	if code, stdout, stderr := run(t, first, "fetch"); code != 0 {
		t.Fatalf("first fetch = (%d, %q, %q)", code, stdout, stderr)
	}
	requireRelicAt(t, first, relicID, true, "elsewhere")
}

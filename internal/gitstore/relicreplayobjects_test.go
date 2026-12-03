package gitstore

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// Mutation witness: a tree written in name order rather than Git's, a subtree
// mode Git does not write, or a commit message without its final newline
// would each give an object ID that `git mktree` or `git commit-tree` does
// not, and the replayed history would differ from the one Git writes.
func TestReplayObjectsAreTheOnesGitWrites(t *testing.T) {
	t.Parallel()
	forBothRelicFormats(t, func(t *testing.T, repo *Repository, config core.ProjectConfig) {
		ctx := context.Background()
		if err := repo.ensureGitObjectIDWidth(ctx); err != nil {
			t.Fatal(err)
		}
		objects := repo.newRelicReplayObjects()
		blobs, err := objects.blobs(ctx, [][]byte{[]byte("fields\n"), []byte("a body\n")})
		if err != nil {
			t.Fatal(err)
		}
		subtree := []relicTreeEntry{
			{mode: regularBlobMode, kind: "blob", objectID: blobs[0], name: relicFieldsPath},
			{mode: regularBlobMode, kind: "blob", objectID: blobs[1], name: relicBodyPath},
		}
		inner, err := objects.trees(ctx, [][]relicTreeEntry{subtree})
		if err != nil {
			t.Fatal(err)
		}
		// "a" as a subtree sorts after "a.json", as if it were "a/".
		top := []relicTreeEntry{
			{mode: mktreeSubtreeMode, kind: "tree", objectID: inner[0], name: "a"},
			{mode: regularBlobMode, kind: "blob", objectID: blobs[0], name: "a.json"},
			{mode: mktreeSubtreeMode, kind: "tree", objectID: inner[0], name: "parts"},
			{mode: regularBlobMode, kind: "blob", objectID: blobs[1], name: "b"},
		}
		trees, err := objects.trees(ctx, [][]relicTreeEntry{top})
		if err != nil {
			t.Fatal(err)
		}
		root, err := objects.commit(ctx, trees[0], "", "replay relic WB-R-1", "", "")
		if err != nil {
			t.Fatal(err)
		}
		child, err := objects.commit(ctx, inner[0], root, "replay relic WB-R-1", "", "")
		if err != nil {
			t.Fatal(err)
		}
		// Before the flush a read is answered from memory.
		read, err := objects.read(ctx, []string{blobs[1]}, core.MaxRelicBodyBytes, "test")
		if err != nil || string(read[0].contents) != "a body\n" || read[0].kind != "blob" {
			t.Fatalf("read before flush = %+v, %v", read, err)
		}
		if _, err := repo.Git(ctx, nil, "cat-file", "-e", root); err == nil {
			t.Fatalf("commit %s is stored before the flush", root)
		}
		if err := objects.flush(ctx); err != nil {
			t.Fatal(err)
		}

		want, err := repo.writeRelicTrees(ctx, [][]relicTreeEntry{subtree, top})
		if err != nil {
			t.Fatal(err)
		}
		if want[0] != inner[0] || want[1] != trees[0] {
			t.Fatalf("trees = %s %s, git mktree writes %s %s", inner[0], trees[0], want[0], want[1])
		}
		for _, commit := range []struct{ id, tree, parent string }{{root, trees[0], ""}, {child, inner[0], root}} {
			if got := commitTreeOf(t, repo, commit.id, commit.tree, commit.parent); got != commit.id {
				t.Fatalf("commit = %s, git commit-tree writes %s", commit.id, got)
			}
		}
	})
}

// commitTreeOf writes with git commit-tree the commit of tree and parent under
// the author and committer, dates included, that commit records.
func commitTreeOf(t *testing.T, repo *Repository, commit, tree, parent string) string {
	t.Helper()
	header, _, _ := strings.Cut(gitOutput(t, repo, "cat-file", "commit", commit), "\n\n")
	var environment []string
	for _, line := range strings.Split(header, "\n") {
		role, ident, _ := strings.Cut(line, " ")
		if role != "author" && role != "committer" {
			continue
		}
		name, rest, _ := strings.Cut(ident, " <")
		email, date, _ := strings.Cut(rest, "> ")
		prefix := "GIT_" + strings.ToUpper(role) + "_"
		environment = append(environment, prefix+"NAME="+name, prefix+"EMAIL="+email, prefix+"DATE="+date)
	}
	args := []string{"commit-tree", tree}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	output, err := repo.gitWithEnv(context.Background(), environment, nil, append(args, "-m", "replay relic WB-R-1")...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

// Mutation witness: writing a replayed relic's objects with processes of its
// own, or reading its bodies with a batch of its own, makes the sync of four
// replayed relics start more Git processes than the sync of one.
func TestReplaySyncCommandsDoNotGrowWithReplayedRelics(t *testing.T) {
	t.Parallel()
	forBothSyncFormats(t, func(t *testing.T, first, second *Repository, config core.ProjectConfig) {
		c := newRelicClones(first, second, config)
		counts := map[int]map[string]int{}
		for _, relics := range []int{1, 4} {
			type shared struct{ relicID, part, version string }
			var made []shared
			for index := range relics {
				relicID, part, version := c.shareMergeRelic(t, fmt.Sprintf("Relic %d of %d", index, relics))
				made = append(made, shared{relicID, part, version})
			}
			for _, relic := range made {
				c.update(t, c.a, relic.relicID, saveBody(relic.part, relic.version, mergeText(2)))
			}
			syncClean(t, first, config)
			for _, relic := range made {
				c.update(t, c.b, relic.relicID, saveBody(relic.part, relic.version, mergeText(5)))
			}
			commands := observeCommands(second)
			result := syncClean(t, second, config)
			second.commandObserver = nil
			for _, relic := range made {
				assertRelicSyncOutcome(t, result.Fetch, relic.relicID, SyncReconciled)
				assertShownBody(t, c.b, relic.relicID, relic.part, mergeText(2, 5))
			}
			counts[relics] = map[string]int{}
			for _, command := range *commands {
				counts[relics][command[0]]++
			}
		}
		if !reflect.DeepEqual(counts[1], counts[4]) {
			t.Fatalf("Git commands by name: one replayed relic %v, four %v", counts[1], counts[4])
		}
	})
}

// A relic with two local saves replays both: the second merges onto the
// commit the first wrote, whose body the pass reads before it is flushed.
func TestReplayMergesOntoACommitTheSamePassWrote(t *testing.T) {
	t.Parallel()
	forBothSyncFormats(t, func(t *testing.T, first, second *Repository, config core.ProjectConfig) {
		c := newRelicClones(first, second, config)
		relicID, p, version := c.shareMergeRelic(t, "Two saves")
		c.update(t, c.a, relicID, saveBody(p, version, mergeText(2)))
		syncClean(t, first, config)
		c.update(t, c.b, relicID, saveBody(p, version, mergeText(5)))
		next := shownPart(t, shownRelic(t, c.b, relicID), p).Body.Version
		c.update(t, c.b, relicID, saveBody(p, next, mergeText(5, 6)))

		result := syncClean(t, second, config)
		assertRelicSyncOutcome(t, result.Fetch, relicID, SyncReconciled)
		assertShownBody(t, c.b, relicID, p, mergeText(2, 5, 6))
		syncClean(t, first, config)
		c.assertConverged(t, relicID)
	})
}

package gitstore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testenv"
	"github.com/dgoings/workbook/internal/testrepo"
)

// countListedCommits routes repo's Git through a wrapper that records how
// many lines each rev-list prints, and returns a function totalling them.
func countListedCommits(t *testing.T, repo *Repository) func() int {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	directory := t.TempDir()
	log := filepath.Join(directory, "listed.log")
	wrapper := filepath.Join(directory, "git")
	testenv.WriteExecutable(t, wrapper, []byte("#!/bin/sh\n"+
		"for argument do\n"+
		"\tif [ \"$argument\" = rev-list ]; then\n"+
		"\t\toutput=$(mktemp) || exit 1\n"+
		"\t\t'"+git+"' \"$@\" >\"$output\"\n"+
		"\t\tstatus=$?\n"+
		"\t\tgrep -c . \"$output\" >>'"+log+"'\n"+
		"\t\tcat \"$output\"\n"+
		"\t\trm -f \"$output\"\n"+
		"\t\texit $status\n"+
		"\tfi\n"+
		"done\n"+
		"exec '"+git+"' \"$@\"\n"))
	repo.gitPath = wrapper
	return func() int {
		t.Helper()
		contents, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatalf("read listed log: %v", err)
		}
		total := 0
		for _, line := range strings.Fields(string(contents)) {
			count, err := strconv.Atoi(line)
			if err != nil {
				t.Fatalf("listed log line %q: %v", line, err)
			}
			total += count
		}
		return total
	}
}

// writeRelicChain writes a relic of count commits, a root and its title
// changes, and returns them oldest first.
func writeRelicChain(t *testing.T, repo *Repository, config core.ProjectConfig, count int) []core.RelicSnapshot {
	t.Helper()
	chain := []core.RelicSnapshot{writeRelicRoot(t, repo, config, relicTestPartNumbered(1).withField("status", "open"))}
	for index := 1; index < count; index++ {
		chain = append(chain, writeRelicChild(t, repo, config, chain[index-1], nil,
			relicTitleSet(710000+index, "Title "+strconv.Itoa(index))))
	}
	return chain
}

// A change to a long relic lists only the commits above the last indexed
// one, whatever the length of the history.
func TestReadRelicOperationsListsOnlyTheCommitsAboveStopAt(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	chain := writeRelicChain(t, repo, config, 30)
	listed := countListedCommits(t, repo)

	results, err := repo.ReadRelicOperations(context.Background(), config, []RelicHistoryRequest{historyRequest(chain[29], chain[27].Head)})
	if err != nil {
		t.Fatalf("ReadRelicOperations() error = %v", err)
	}
	if !results[0].BoundaryReached || results[0].Truncated != nil {
		t.Fatalf("result = %+v, want the boundary reached", results[0])
	}
	assertOperationCommits(t, results[0].Commits, chain[28], chain[29])
	if got := listed(); got != 2 {
		t.Fatalf("Git listed %d commits, want the 2 above the last indexed one", got)
	}
}

// A compacted relic's checkpoint does not descend from the last indexed
// commit, so it is read in full, as it is when that commit is no longer in
// the repository.
func TestReadRelicOperationsReadsACompactedRelicInFull(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	chain := writeRelicChain(t, repo, config, 4)
	checkpoint := gitOutput(t, repo, "commit-tree", chain[3].Head+"^{tree}", "-m", "checkpoint")
	checkpointSnapshot := core.RelicSnapshot{Head: checkpoint, Operation: chain[3].Operation}
	request := RelicHistoryRequest{Head: core.RelicHead{RelicID: chain[0].Operation.RelicID, ObjectID: checkpoint}, StopAt: chain[3].Head}

	results, err := repo.ReadRelicOperations(context.Background(), config, []RelicHistoryRequest{request})
	if err != nil {
		t.Fatalf("ReadRelicOperations() error = %v", err)
	}
	if results[0].BoundaryReached || results[0].Truncated != nil {
		t.Fatalf("result = %+v, want the boundary missed", results[0])
	}
	assertOperationCommits(t, results[0].Commits, checkpointSnapshot)

	loseRelicObject(t, repo, chain[3].Head)
	results, err = repo.ReadRelicOperations(context.Background(), config, []RelicHistoryRequest{request})
	if err != nil {
		t.Fatalf("ReadRelicOperations() with the old tip gone error = %v", err)
	}
	if results[0].BoundaryReached || results[0].Truncated != nil {
		t.Fatalf("result with the old tip gone = %+v, want the boundary missed", results[0])
	}
	assertOperationCommits(t, results[0].Commits, checkpointSnapshot)
}

// A reconciliation has several parents. Its first parents are the chain the
// index reads, whether or not they lead back to the last indexed commit.
func TestReadRelicOperationsFollowsTheFirstParentOfAMerge(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	chain := writeRelicChain(t, repo, config, 3)
	relicID := chain[0].Operation.RelicID
	sibling := gitOutput(t, repo, "commit-tree", chain[2].Head+"^{tree}", "-p", chain[1].Head, "-m", "replayed")
	siblingSnapshot := core.RelicSnapshot{Head: sibling, Operation: chain[2].Operation}
	away := gitOutput(t, repo, "commit-tree", chain[2].Head+"^{tree}", "-p", sibling, "-p", chain[2].Head, "-m", "merge")
	onto := gitOutput(t, repo, "commit-tree", chain[2].Head+"^{tree}", "-p", chain[2].Head, "-p", sibling, "-m", "merge")

	results, err := repo.ReadRelicOperations(context.Background(), config, []RelicHistoryRequest{
		{Head: core.RelicHead{RelicID: relicID, ObjectID: away}, StopAt: chain[2].Head},
	})
	if err != nil {
		t.Fatalf("ReadRelicOperations() error = %v", err)
	}
	if results[0].BoundaryReached || results[0].Truncated != nil {
		t.Fatalf("merge away from the indexed commit = %+v, want the boundary missed", results[0])
	}
	assertOperationCommits(t, results[0].Commits, chain[0], chain[1], siblingSnapshot,
		core.RelicSnapshot{Head: away, Operation: chain[2].Operation})

	results, err = repo.ReadRelicOperations(context.Background(), config, []RelicHistoryRequest{
		{Head: core.RelicHead{RelicID: relicID, ObjectID: onto}, StopAt: chain[2].Head},
	})
	if err != nil {
		t.Fatalf("ReadRelicOperations() error = %v", err)
	}
	if !results[0].BoundaryReached || results[0].Truncated != nil {
		t.Fatalf("merge onto the indexed commit = %+v, want the boundary reached", results[0])
	}
	assertOperationCommits(t, results[0].Commits, core.RelicSnapshot{Head: onto, Operation: chain[2].Operation})
}

// A change to a long task lists only the commits above the last indexed one.
func TestReadTaskOperationsListsOnlyTheCommitsAboveStopAt(t *testing.T) {
	t.Parallel()
	repository, config := writeRepository(t)
	history := writeHistoryForTask(t, repository, config, 3700, 30)
	listed := countListedCommits(t, repository)

	results, err := repository.ReadTaskOperations(context.Background(), config, []TaskHistoryRequest{{
		Head:   TaskHead{TaskID: history[29].Operation.TaskID, ObjectID: history[29].Head},
		StopAt: history[27].Head,
	}})
	if err != nil {
		t.Fatalf("ReadTaskOperations() error = %v", err)
	}
	if !results[0].BoundaryReached {
		t.Fatal("BoundaryReached = false, want true")
	}
	if got, want := strings.Join(commitIDsOf(results[0]), ","), history[28].Head+","+history[29].Head; got != want {
		t.Fatalf("commits = %s, want %s", got, want)
	}
	if got := listed(); got != 2 {
		t.Fatalf("Git listed %d commits, want the 2 above the last indexed one", got)
	}
}

// A replayed task shares history below the last indexed commit without
// descending from it, and a compacted one shares none; both are read in full,
// as a task is when the last indexed commit is no longer in the repository.
func TestReadTaskOperationsReadsAReplayedOrCompactedTaskInFull(t *testing.T) {
	t.Parallel()
	repository, config := writeRepository(t)
	history := writeHistoryForTask(t, repository, config, 3800, 3)
	taskID := history[0].Operation.TaskID
	replayed := gitOutput(t, repository, "commit-tree", history[2].Head+"^{tree}", "-p", history[1].Head, "-m", "replayed")
	compacted := gitOutput(t, repository, "commit-tree", history[2].Head+"^{tree}", "-m", "checkpoint")

	read := func(head string) TaskOperationsResult {
		t.Helper()
		results, err := repository.ReadTaskOperations(context.Background(), config, []TaskHistoryRequest{{
			Head: TaskHead{TaskID: taskID, ObjectID: head}, StopAt: history[2].Head,
		}})
		if err != nil {
			t.Fatalf("ReadTaskOperations(%s) error = %v", head, err)
		}
		if results[0].BoundaryReached || results[0].Truncated != nil {
			t.Fatalf("result = %+v, want the whole chain and the boundary missed", results[0])
		}
		return results[0]
	}
	if got, want := strings.Join(commitIDsOf(read(replayed)), ","), strings.Join([]string{history[0].Head, history[1].Head, replayed}, ","); got != want {
		t.Fatalf("replayed commits = %s, want %s", got, want)
	}
	if got := strings.Join(commitIDsOf(read(compacted)), ","); got != compacted {
		t.Fatalf("compacted commits = %s, want %s", got, compacted)
	}
	loseRelicObject(t, repository, history[2].Head)
	if got := strings.Join(commitIDsOf(read(compacted)), ","); got != compacted {
		t.Fatalf("compacted commits with the old tip gone = %s, want %s", got, compacted)
	}
}

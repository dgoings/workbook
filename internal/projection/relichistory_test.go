package projection

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/testrepo"
)

func (s *countingRelicSource) RelicChain(ctx context.Context, config core.ProjectConfig, head core.RelicHead) (core.RelicChain, error) {
	s.mu.Lock()
	s.chainCalls++
	s.mu.Unlock()
	return s.repositorySource.RelicChain(ctx, config, head)
}

func (s *countingRelicSource) chains() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chainCalls
}

// assertIndexChainsEqualGit requires a fresh reader on store to answer every
// relic's chain exactly as the repository does, and returns how many chains
// the reader read from Git once its pass had run. With fromIndex set, it
// requires that to be none.
func assertIndexChainsEqualGit(
	t *testing.T,
	label string,
	store *Store,
	source *countingRelicSource,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	fromIndex bool,
) int {
	t.Helper()
	ctx := context.Background()
	heads, err := repository.ListRelicHeads(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) == 0 {
		t.Fatalf("%s: no relics", label)
	}
	reader := store.RelicReader()
	if _, err := reader.ListRelicHeads(ctx, config); err != nil {
		t.Fatalf("%s: ListRelicHeads() error = %v", label, err)
	}
	source.reset()
	chainsBefore := source.chains()
	for _, head := range heads {
		got, err := reader.RelicChain(ctx, config, head)
		if err != nil {
			t.Fatalf("%s: index RelicChain(%s) error = %v", label, head.RelicID, err)
		}
		want, err := repository.RelicChain(ctx, config, head)
		if err != nil {
			t.Fatalf("%s: Git RelicChain(%s) error = %v", label, head.RelicID, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: index chain of %s =\n%+v\nwant Git's\n%+v", label, head.RelicID, got, want)
		}
	}
	fromGit := source.chains() - chainsBefore
	if fromIndex && (source.operationCalls != 0 || fromGit != 0) {
		t.Fatalf("%s: the chains were read from Git (%d operation reads, %d chain reads), want the index",
			label, source.operationCalls, fromGit)
	}
	return fromGit
}

func TestRelicChainFromIndexEqualsGit(t *testing.T) {
	t.Parallel()
	forBothRelicIndexFormats(t, func(t *testing.T, repository *gitstore.Repository, config core.ProjectConfig) {
		ctx := context.Background()
		service := relicServiceForIndex(repository, config, 1000)
		first := createIndexRelic(t, service, "First", 3)
		second := createIndexRelic(t, service, "Second", 2)
		source := newCountingRelicSource(repository)
		cachePath := filepath.Join(t.TempDir(), "cache.sqlite")
		store := openRelicStore(t, source, config, cachePath)
		assertIndexChainsEqualGit(t, "created", store, source, repository, config, true)

		updateIndexRelicTitle(t, service, first, "First, <again> & again")
		if _, err := service.Update(ctx, second, []core.RelicEdit{{
			Kind: core.RelicEditSetProperty, Name: "note", Value: json.RawMessage(`"<a&b>"`),
		}}); err != nil {
			t.Fatal(err)
		}
		updateIndexRelicTitle(t, service, first, "First, a third time")
		assertIndexChainsEqualGit(t, "extended", store, source, repository, config, true)
		if got := countRows(t, store, `SELECT COUNT(DISTINCT chain_index) FROM relic_operations WHERE relic_id = ?`, first); got != 3 {
			t.Fatalf("the index holds %d commits of %s, want 3", got, first)
		}

		// A replay moves the head to a sibling of the old one, and the rows
		// are replaced.
		head := relicIndexGit(t, repository, nil, "rev-parse", relicRefOf(first))
		sibling := relicIndexGit(t, repository, nil, "commit-tree", head+"^{tree}", "-p", head+"^", "-m", "replayed")
		relicIndexGit(t, repository, nil, "update-ref", relicRefOf(first), sibling)
		assertIndexChainsEqualGit(t, "replayed", store, source, repository, config, true)
		if got := countRows(t, store, `SELECT COUNT(*) FROM relic_operations WHERE commit_id = ?`, head); got != 0 {
			t.Fatalf("%d rows still name the replaced head", got)
		}

		rebuilt := newCountingRelicSource(repository)
		fresh := openRelicStore(t, rebuilt, config, filepath.Join(t.TempDir(), "cache.sqlite"))
		if _, err := fresh.RebuildWithRelics(ctx); err != nil {
			t.Fatal(err)
		}
		assertIndexChainsEqualGit(t, "rebuilt", fresh, rebuilt, repository, config, true)
	})
}

// A warm chain read is the reader's pass and one query.
func TestRelicChainIsOneQuery(t *testing.T) {
	t.Parallel()
	repository, config := initializeRelicWorkbook(t, testrepo.FormatSHA1)
	service := relicServiceForIndex(repository, config, 1000)
	relicID := createIndexRelic(t, service, "Counted", 3)
	updateIndexRelicTitle(t, service, relicID, "Counted again")
	source := newCountingRelicSource(repository)
	store := openRelicStore(t, source, config, filepath.Join(t.TempDir(), "cache.sqlite"))
	runRelicPass(t, store)
	queries := countingQueries(t, store)

	queries.Store(0)
	runRelicPass(t, store)
	pass := queries.Load()
	queries.Store(0)
	if err := store.withActiveDatabase(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	check := queries.Load()

	head := relicIndexGit(t, repository, nil, "rev-parse", relicRefOf(relicID))
	source.reset()
	chainsBefore := source.chains()
	queries.Store(0)
	chain, err := store.RelicReader().RelicChain(context.Background(), config, core.RelicHead{RelicID: relicID, ObjectID: head})
	if err != nil {
		t.Fatal(err)
	}
	if len(chain.Commits) != 2 {
		t.Fatalf("chain has %d commits, want 2", len(chain.Commits))
	}
	if got := queries.Load(); got != pass+check+1 {
		t.Fatalf("a warm RelicChain ran %d queries; its pass runs %d and a cache check %d, so want %d", got, pass, check, pass+check+1)
	}
	if fromGit := source.chains() - chainsBefore; source.operationCalls != 0 || fromGit != 0 {
		t.Fatalf("a warm RelicChain read Git: %d operation reads, %d chain reads", source.operationCalls, fromGit)
	}
}

func TestRelicChainAnswersFromGitWhenRowsAreIncomplete(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		damage func(t *testing.T, repository *gitstore.Repository, config core.ProjectConfig, store *Store, relicID string)
	}{
		{"every row deleted", func(t *testing.T, _ *gitstore.Repository, _ core.ProjectConfig, store *Store, relicID string) {
			runRelicPass(t, store)
			execCache(t, store, `DELETE FROM relic_operations WHERE relic_id = ?`, relicID)
		}},
		{"the middle commit's rows deleted", func(t *testing.T, _ *gitstore.Repository, _ core.ProjectConfig, store *Store, relicID string) {
			runRelicPass(t, store)
			execCache(t, store, `DELETE FROM relic_operations WHERE relic_id = ? AND chain_index = 1`, relicID)
		}},
		{"one operation of a commit deleted", func(t *testing.T, _ *gitstore.Repository, _ core.ProjectConfig, store *Store, relicID string) {
			runRelicPass(t, store)
			execCache(t, store, `DELETE FROM relic_operations WHERE relic_id = ? AND chain_index = 0 AND pack_index = 1`, relicID)
		}},
		{"a damaged relic", func(t *testing.T, repository *gitstore.Repository, _ core.ProjectConfig, _ *Store, relicID string) {
			damageRelic(t, repository, relicID)
		}},
		{"an index that cannot be built", func(t *testing.T, repository *gitstore.Repository, config core.ProjectConfig, _ *Store, _ string) {
			damageTaskTip(t, repository, config)
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			repository, config := initializeRelicWorkbook(t, testrepo.FormatSHA1)
			service := relicServiceForIndex(repository, config, 1000)
			relicID := createIndexRelic(t, service, "Incomplete", 3)
			updateIndexRelicTitle(t, service, relicID, "Incomplete, two")
			updateIndexRelicTitle(t, service, relicID, "Incomplete, three")
			source := newCountingRelicSource(repository)
			store := openRelicStore(t, source, config, filepath.Join(t.TempDir(), "cache.sqlite"))
			test.damage(t, repository, config, store, relicID)

			if fromGit := assertIndexChainsEqualGit(t, test.name, store, source, repository, config, false); fromGit != 1 {
				t.Fatalf("%d chain reads from Git, want 1", fromGit)
			}
		})
	}
}

// loseCommit removes a loose commit object from the repository, as a partial
// copy of a history would lack it.
func loseCommit(t *testing.T, repository *gitstore.Repository, objectID string) {
	t.Helper()
	gitDir := relicIndexGit(t, repository, nil, "rev-parse", "--absolute-git-dir")
	if err := os.Remove(filepath.Join(gitDir, "objects", objectID[:2], objectID[2:])); err != nil {
		t.Fatalf("remove commit %s: %v", objectID, err)
	}
}

// A relic whose history Git cannot follow is marked in the index as cut short,
// and its chain is answered from the index as Git answers it: the truncation
// and nothing below it, with no read of Git.
func TestRelicIndexMarksAHistoryCutShortByAMissingCommit(t *testing.T) {
	t.Parallel()
	forBothRelicIndexFormats(t, func(t *testing.T, repository *gitstore.Repository, config core.ProjectConfig) {
		service := relicServiceForIndex(repository, config, 1000)
		sound := createIndexRelic(t, service, "Sound", 1)
		cut := createIndexRelic(t, service, "Cut short", 1)
		updateIndexRelicTitle(t, service, cut, "Cut short, two")
		updateIndexRelicTitle(t, service, cut, "Cut short, three")
		loseCommit(t, repository, relicIndexGit(t, repository, nil, "rev-list", "--max-parents=0", relicRefOf(cut)))

		source := newCountingRelicSource(repository)
		store := openRelicStore(t, source, config, filepath.Join(t.TempDir(), "cache.sqlite"))
		runRelicPass(t, store)
		var mark sql.NullString
		if err := store.db.QueryRow(`SELECT history_truncation FROM relics WHERE relic_id = ?`, cut).Scan(&mark); err != nil {
			t.Fatal(err)
		}
		var truncation core.HistoryTruncation
		if !mark.Valid || json.Unmarshal([]byte(mark.String), &truncation) != nil || truncation.Commit == "" || truncation.Message == "" {
			t.Fatalf("history_truncation of the relic cut short = %+v, want the truncation", mark)
		}
		if got := countRows(t, store, `SELECT COUNT(*) FROM relics WHERE relic_id = ? AND history_truncation IS NULL`, sound); got != 1 {
			t.Fatal("the sound relic is marked as cut short")
		}
		assertIndexChainsEqualGit(t, "cut short", store, source, repository, config, true)

		// A change above the gap keeps the mark: the history still cannot
		// be followed.
		updateIndexRelicTitle(t, service, cut, "Cut short, four")
		assertIndexChainsEqualGit(t, "changed", store, source, repository, config, false)
		if got := countRows(t, store, `SELECT COUNT(*) FROM relics WHERE relic_id = ? AND history_truncation IS NOT NULL`, cut); got != 1 {
			t.Fatal("the mark was lost when the relic changed")
		}
	})
}

// A chain rebuilt from the rows carries each pack's version as Git stored it,
// not the version this build writes, so a later pack version that a build can
// still read rebuilds as Git gives it.
func TestRelicChainFromIndexKeepsThePackVersion(t *testing.T) {
	t.Parallel()
	repository, config := initializeRelicWorkbook(t, testrepo.FormatSHA1)
	service := relicServiceForIndex(repository, config, 1000)
	relicID := createIndexRelic(t, service, "Versioned", 2)
	updateIndexRelicTitle(t, service, relicID, "Versioned, two")
	store := openRelicStore(t, newCountingRelicSource(repository), config, filepath.Join(t.TempDir(), "cache.sqlite"))
	runRelicPass(t, store)
	if got := countRows(t, store, `SELECT COUNT(*) FROM relic_operations WHERE relic_id = ? AND pack_version = 1`, relicID); got == 0 {
		t.Fatal("no operation row records its pack's version")
	}

	head := core.RelicHead{RelicID: relicID, ObjectID: relicIndexGit(t, repository, nil, "rev-parse", relicRefOf(relicID))}
	query := func() (core.RelicChain, bool) {
		t.Helper()
		var chain core.RelicChain
		var complete bool
		if err := store.withActiveDatabase(context.Background(), func(ctx context.Context) error {
			var err error
			chain, complete, err = store.queryRelicChain(ctx, head)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return chain, complete
	}
	// What a later build that reads version 2 would have stored for the head.
	execCache(t, store, `UPDATE relic_operations SET pack_version = 2 WHERE relic_id = ? AND commit_id = ?`, relicID, head.ObjectID)
	chain, complete := query()
	if !complete || len(chain.Commits) != 2 || chain.Commits[0].Operation.Version != 1 || chain.Commits[1].Operation.Version != 2 {
		t.Fatalf("rebuilt chain = %+v (complete %t), want the root at version 1 and the head at version 2", chain, complete)
	}

	// Rows of one commit that disagree about its pack are not a chain.
	execCache(t, store, `UPDATE relic_operations SET pack_version = 3 WHERE relic_id = ? AND chain_index = 0 AND pack_index = 1`, relicID)
	if _, complete := query(); complete {
		t.Fatal("rows that disagree about a pack's version rebuilt a chain")
	}
}

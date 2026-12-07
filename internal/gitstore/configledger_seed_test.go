package gitstore

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// configListings counts the enumerations of the local configuration ref alone,
// which is the listing LoadVocabularyState makes.
func configListings(commands [][]string) int {
	return countCommand(commands, "for-each-ref", "--format="+taskRefFormat, configRef)
}

// A command opens by reading the ledger, and its first ref listing then needs
// the project's keys from that same ledger. The read seeds the key memo, so the
// listing classifies its refs without enumerating the ledger a second time.
func TestLoadVocabularyStateSeedsTheKeySetForTheListingsAfterIt(t *testing.T) {
	t.Parallel()
	repo, config := writeRepository(t)
	ctx := context.Background()
	writeRoot(t, repo, config)
	writeConfig(t, repo, config, core.ConfigOperation{Type: core.ConfigKeyAdd, Key: "NEW"})
	repo.forgetKeySet()

	commands := observeCommands(repo)
	state, err := repo.LoadVocabularyState(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ListTaskHeads(ctx, config); err != nil {
		t.Fatal(err)
	}
	repo.commandObserver = nil
	if got := configListings(*commands); got != 1 {
		t.Fatalf("configuration enumerations = %d, want the one read; commands = %v", got, *commands)
	}
	keys, err := repo.keySet(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(keys.Keys(), state.Keys.Keys()) || len(keys.Keys()) != 2 {
		t.Fatalf("memoized keys = %v, want the read's %v", keys.Keys(), state.Keys.Keys())
	}
}

// A read that was running when this process dropped the key memo may describe
// the ledger before the move that dropped it, so it answers its caller and
// does not seed the key memo.
func TestALedgerReadThatRacedADropSeedsNothing(t *testing.T) {
	t.Parallel()
	repo, config := writeRepository(t)
	ctx := context.Background()
	writeConfig(t, repo, config, core.ConfigOperation{Type: core.ConfigKeyAdd, Key: "NEW"})
	repo.forgetKeySet()

	// The drop lands while the read's enumeration runs, as another request's
	// write or fetch would on a board.
	repo.commandObserver = func(args []string) {
		if slices.Equal(args, []string{"for-each-ref", "--format=" + taskRefFormat, configRef}) {
			repo.forgetKeySet()
		}
	}
	if _, err := repo.LoadVocabularyState(ctx, config); err != nil {
		t.Fatal(err)
	}
	repo.commandObserver = nil
	if keySetMemoized(repo) {
		t.Fatal("a read that raced a drop installed the key memo")
	}
}

// ForgetKeySetUnlessAt counts as a drop even when the memo is empty, so a
// slower request that read an older tip before a faster one saw a newer one
// cannot install it afterwards.
func TestForgetKeySetUnlessAtStopsAnOlderReadFromSeedingAnEmptyMemo(t *testing.T) {
	t.Parallel()
	repo, config := writeRepository(t)
	ctx := context.Background()
	writeConfig(t, repo, config, core.ConfigOperation{Type: core.ConfigKeyAdd, Key: "NEW"})
	repo.forgetKeySet()

	repo.commandObserver = func(args []string) {
		if slices.Equal(args, []string{"for-each-ref", "--format=" + taskRefFormat, configRef}) {
			repo.ForgetKeySetUnlessAt("a head another request read")
		}
	}
	if _, err := repo.LoadVocabularyState(ctx, config); err != nil {
		t.Fatal(err)
	}
	repo.commandObserver = nil
	if keySetMemoized(repo) {
		t.Fatal("a read overtaken by ForgetKeySetUnlessAt installed the key memo")
	}
}

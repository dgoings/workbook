package gitstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testrepo"
)

// writeRelicFieldChain writes relic relicNumber as count commits: a root with
// one part, then one field edit of that part in each commit after it, so that
// every commit past the root has a fields.json rule R7 has to read.
func writeRelicFieldChain(
	t *testing.T,
	repo *Repository,
	config core.ProjectConfig,
	relicNumber, count int,
) core.RelicSnapshot {
	t.Helper()
	part := relicTestPartNumbered(relicNumber*1000).withField("status", "0")
	tip := writeRelicRootNumbered(t, repo, config, relicNumber, part)
	fields := part.fields
	for index := 1; index < count; index++ {
		edit := relicFieldSet(relicNumber*100000+index, part.id, "status", strconv.Itoa(index))
		fields = core.ApplyRelicFields(fields, part.id, []core.RelicOperation{edit})
		content := map[string]core.RelicPartContent{part.id: {Fields: cloneRelicFields(fields)}}
		tip = writeRelicChild(t, repo, config, tip, content, edit)
	}
	return tip
}

func cloneRelicFields(fields map[string]json.RawMessage) map[string]json.RawMessage {
	clone := make(map[string]json.RawMessage, len(fields))
	for name, value := range fields {
		clone[name] = value
	}
	return clone
}

// Validating relic histories starts a number of Git processes that does not
// grow with the number of commits a history holds, nor with the number of
// relics validated together.
func TestValidatingRelicHistoriesUsesABoundedNumberOfGitProcesses(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	ctx := context.Background()

	short := writeRelicFieldChain(t, repo, config, 1, 3)
	long := writeRelicFieldChain(t, repo, config, 2, 40)
	var singles []core.RelicHead
	for number := 10; number < 30; number++ {
		tip := writeRelicFieldChain(t, repo, config, number, 1)
		singles = append(singles, core.RelicHead{RelicID: tip.Operation.RelicID, ObjectID: tip.Head})
	}

	var commands [][]string
	repo.commandObserver = func(args []string) { commands = append(commands, args) }
	validate := func(heads []core.RelicHead, want []int) int {
		t.Helper()
		commands = nil
		results, err := repo.ValidateRelicHistories(ctx, config, heads)
		if err != nil {
			t.Fatalf("ValidateRelicHistories() error = %v", err)
		}
		for index, result := range results {
			if result.Err != nil || result.Failure != nil || result.Checked != want[index] {
				t.Fatalf("relic %s: checked %d, failure %+v, err %v; want %d valid commits",
					heads[index].RelicID, result.Checked, result.Failure, result.Err, want[index])
			}
		}
		return len(commands)
	}
	head := func(tip core.RelicSnapshot) core.RelicHead {
		return core.RelicHead{RelicID: tip.Operation.RelicID, ObjectID: tip.Head}
	}

	shortCount := validate([]core.RelicHead{head(short)}, []int{3})
	longCount := validate([]core.RelicHead{head(long)}, []int{40})
	oneCount := validate(singles[:1], []int{1})
	ones := make([]int, len(singles))
	for index := range ones {
		ones[index] = 1
	}
	manyCount := validate(singles, ones)
	t.Logf("Git commands: 3 commits %d, 40 commits %d, 1 relic %d, 20 relics %d",
		shortCount, longCount, oneCount, manyCount)

	// One listing of the histories, then one read of the commits' documents,
	// three of their parts, and one of the fields R7 has to read.
	const bound = 6
	if shortCount > bound || longCount != shortCount {
		t.Fatalf("validation ran %d Git commands for 3 commits and %d for 40, want the same and at most %d",
			shortCount, longCount, bound)
	}
	if oneCount > bound || manyCount != oneCount {
		t.Fatalf("validation ran %d Git commands for 1 relic and %d for 20, want the same and at most %d",
			oneCount, manyCount, bound)
	}
}

// Histories validated together, a few commits at a time, are each judged as
// they are alone: the same commits checked, and the same commit refused for
// the same reason, wherever the rounds fall.
func TestValidatingRelicHistoriesTogetherJudgesEachAsAlone(t *testing.T) {
	t.Parallel()
	repo, config := relicRepository(t, testrepo.FormatSHA1)
	ctx := context.Background()

	// A field edit whose tree does not apply it, refused only once its
	// fields are read, and two good commits above it.
	tip, a, _ := relicRuleHistory(t, repo, config)
	brokenID := tip.Operation.RelicID
	bad := forgeRelicChild(t, repo, tip,
		relicChildPack(tip, relicFieldSet(700010, a.id, "a", "new")), forgedPartsOf(t, repo, tip.Head))
	pointRelicRef(t, repo, brokenID, bad)
	later := writeRelicChild(t, repo, config, readRelicTip(t, repo, config, brokenID), nil,
		relicTitleSet(700011, "A later title"))
	later = writeRelicChild(t, repo, config, later, nil, relicTitleSet(700012, "A still later title"))

	long := writeRelicFieldChain(t, repo, config, 2, 7)
	single := writeRelicFieldChain(t, repo, config, 3, 1)
	heads := []core.RelicHead{
		{RelicID: long.Operation.RelicID, ObjectID: long.Head},
		{RelicID: brokenID, ObjectID: later.Head},
		{RelicID: "WB-R-01M9A000000000000000000099", ObjectID: "not-an-object-id"},
		{RelicID: single.Operation.RelicID, ObjectID: single.Head},
	}
	alone := make([]RelicHistoryResult, len(heads))
	for index, head := range heads {
		checked, failure, err := repo.ValidateRelicHistory(ctx, config, head)
		alone[index] = RelicHistoryResult{Checked: checked, Failure: failure, Err: err}
	}
	if got := alone[1]; got.Failure == nil || got.Failure.Commit != bad || got.Checked != 2 {
		t.Fatalf("the broken relic alone: %+v; want commit %s refused after 2", got, bad)
	}
	if alone[0].Checked != 7 || alone[0].Failure != nil || alone[3].Checked != 1 || alone[2].Err == nil {
		t.Fatalf("results alone = %+v", alone)
	}

	for _, round := range []int{1, 2, 3, 5, 128} {
		together, err := repo.validateRelicHistories(ctx, config, heads, round)
		if err != nil {
			t.Fatalf("round %d: validateRelicHistories() error = %v", round, err)
		}
		for index := range heads {
			got, want := together[index], alone[index]
			if got.Checked != want.Checked || (got.Failure == nil) != (want.Failure == nil) ||
				fmt.Sprint(got.Err) != fmt.Sprint(want.Err) {
				t.Fatalf("round %d, relic %d: together %+v, alone %+v", round, index, got, want)
			}
			if got.Failure != nil && (got.Failure.Commit != want.Failure.Commit ||
				got.Failure.Err.Error() != want.Failure.Err.Error()) {
				t.Fatalf("round %d, relic %d: together refused %s: %v; alone %s: %v", round, index,
					got.Failure.Commit, got.Failure.Err, want.Failure.Commit, want.Failure.Err)
			}
		}
	}
}

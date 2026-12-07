package cli

import (
	"strings"
	"testing"
)

// gitProcessBudget is the most top-level Git processes one command may start,
// in all and as `for-each-ref`, in the scenario below. They are the counts
// measured when the budget was set, so a change that adds a process to one of
// these commands fails here and has to raise the number on purpose.
type gitProcessBudget struct {
	processes  int
	forEachRef int
}

// Ordinary commands in a teammate's clone with the tasks on origin start no
// more Git processes than they did when their repeated ref listings were
// removed: one listing for the canonical and tracking task refs where there
// were two, and one read of the configuration ledger per command where there
// were two or three. The counts are of processes, not time, so a slow machine
// cannot fail this and a fast one cannot hide a regression.
func TestOrdinaryCommandsStayWithinTheirGitProcessBudget(t *testing.T) {
	t.Parallel()
	binary := buildWorkbookBinary(t)
	project, clone := costProject(t, false)
	task := project.ids[0]
	// The first read after setup brings the projection up to the refs; the
	// budget is for the reads after it.
	tracedCommand(t, binary, clone, nil, "list", "--json")

	steps := []struct {
		name   string
		args   []string
		budget gitProcessBudget
	}{
		{"list", []string{"list", "--json"}, gitProcessBudget{processes: 6, forEachRef: 3}},
		{"show", []string{"show", task, "--json"}, gitProcessBudget{processes: 8, forEachRef: 4}},
		{"update published inline", []string{"update", task, "--title", "Retitled and published", "--json"}, gitProcessBudget{processes: 29, forEachRef: 10}},
		{"update without sync", []string{"update", task, "--title", "Retitled locally", "--no-sync", "--json"}, gitProcessBudget{processes: 15, forEachRef: 5}},
		{"list after a local update", []string{"list", "--json"}, gitProcessBudget{processes: 6, forEachRef: 3}},
	}
	for _, step := range steps {
		cost, _ := tracedCommand(t, binary, clone, nil, step.args...)
		forEachRef := 0
		for _, command := range cost.commands {
			if strings.HasPrefix(command, "for-each-ref ") {
				forEachRef++
			}
		}
		t.Logf("%s: %d processes, %d for-each-ref: %v", step.name, cost.processes, forEachRef, cost.commands)
		if cost.processes > step.budget.processes || forEachRef > step.budget.forEachRef {
			t.Errorf("%s started %d Git processes, %d of them for-each-ref; the budget is %d and %d: %v",
				step.name, cost.processes, forEachRef, step.budget.processes, step.budget.forEachRef, cost.commands)
		}
	}
}

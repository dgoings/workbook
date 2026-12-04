package gitstore

import (
	"context"

	"github.com/dgoings/workbook/internal/core"
)

// fetchRefAttempts bounds how many times a fetch tries one ref transaction,
// the task one or the relic one, after Git refuses it.
//
// Two fetches in one checkout, such as a board's background synchronization
// and a fetch command, read the same tracking refs and plan the same moves.
// The one that commits second finds its compare-and-swap refused because the
// first already moved the refs. A refused transaction applies nothing, so the
// fetch reads the refs again and sorts each planned move by where its ref now
// points: still at the tip the plan expected, the move is tried again; already
// at the tip the plan was going to write, another writer did the same move and
// there is nothing left to do; anywhere else, something the fetch did not
// expect wrote the ref, such as a local edit or another fetch's replay, and
// the fetch fails as before. The bound keeps a ref that keeps moving from
// holding a command forever.
const fetchRefAttempts = 3

// plannedRefMove is what sorting a refused transaction needs from one update:
// the record it moves, the tip it expects ("" to create) and the tip it writes.
type plannedRefMove struct {
	id, expected, next string
}

// pendingAfterRefusal sorts the updates of a refused fetch transaction by
// where their refs now point, as fetchRefAttempts describes. It returns the
// updates still to apply, or false when a ref moved somewhere the fetch did
// not plan.
func pendingAfterRefusal[U any](updates []U, move func(U) plannedRefMove, current map[string]string) ([]U, bool) {
	pending := updates[:0:0]
	for _, update := range updates {
		planned := move(update)
		switch current[planned.id] {
		case planned.expected:
			pending = append(pending, update)
		case planned.next:
		default:
			return nil, false
		}
	}
	return pending, true
}

// moveFetchedTaskRefs applies a fetch's task ref updates, planned from the
// canonical refs listed in refs, and tries again as fetchRefAttempts
// describes when Git refuses the transaction.
func (r *Repository) moveFetchedTaskRefs(
	ctx context.Context,
	config core.ProjectConfig,
	refs []taskRefRecord,
	updates []canonicalRefUpdate,
) error {
	for attempt := 1; ; attempt++ {
		err := r.updateCanonicalRefsFromValidated(ctx, config, refs, updates)
		if err == nil || attempt == fetchRefAttempts || ctx.Err() != nil || core.CategoryOf(err) != core.CategoryStaleWrite {
			return err
		}
		fresh, _, listErr := r.listOwnedTaskRefs(ctx, config, taskRefPrefix)
		if listErr != nil {
			return err
		}
		current := make(map[string]string, len(fresh))
		for _, ref := range fresh {
			current[ref.taskID] = ref.objectID
		}
		pending, planned := pendingAfterRefusal(updates, func(update canonicalRefUpdate) plannedRefMove {
			return plannedRefMove{id: update.TaskID, expected: update.Expected, next: update.Next}
		}, current)
		if !planned {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		refs, updates = fresh, pending
	}
}

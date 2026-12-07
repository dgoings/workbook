package gitstore

import (
	"context"

	"github.com/dgoings/workbook/internal/core"
)

// ParkedRefHolds reports whether the parked ref a conflict named still holds
// the commit it was created at.
//
// A sync watcher holds each conflict its background synchronization meets
// until a command reports it, and a person can deal with the set-aside edit
// on the board first by dismissing it, which deletes the parked ref and does
// nothing else. The watcher and the command ask this, so a conflict whose
// set-aside edit is gone is not reported to anyone again.
//
// The commit is compared as well as the name, because a parked ref's name is
// reused: once a task's only parked ref is dismissed, the next reconciliation
// that parks on the task takes the same name for a different edit. An empty
// commit, from a conflict recorded by a build that did not carry it, compares
// the name alone. A name outside the task's own parked namespace is never one
// this clone parked, and reports false.
func (r *Repository) ParkedRefHolds(ctx context.Context, config core.ProjectConfig, taskID, name, commit string) (bool, error) {
	if !validParkedRefName(taskID, name) {
		return false, nil
	}
	target, found, err := r.parkedRefTarget(ctx, config, taskID, name)
	if err != nil || !found {
		return false, err
	}
	return commit == "" || target == commit, nil
}

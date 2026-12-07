package gitstore

import (
	"context"

	"github.com/dgoings/workbook/internal/core"
)

// HasParkedRef reports whether the parked ref a conflict named still exists.
//
// A sync watcher holds each conflict its background synchronization meets
// until a command reports it, and a person can deal with the set-aside edit
// on the board first by dismissing it, which deletes the parked ref and does
// nothing else. The watcher and the command ask this, so a conflict whose
// set-aside edit is gone is not reported to anyone again. A name outside the
// task's own parked namespace is never one this clone parked, and reports
// false.
func (r *Repository) HasParkedRef(ctx context.Context, config core.ProjectConfig, taskID, name string) (bool, error) {
	if !validParkedRefName(taskID, name) {
		return false, nil
	}
	_, found, err := r.parkedRefTarget(ctx, config, taskID, name)
	return found, err
}

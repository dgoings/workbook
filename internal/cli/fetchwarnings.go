package cli

import (
	"context"
	"io"
	"sync"

	"github.com/dgoings/workbook/internal/core"
)

// fetchWarnings holds the warnings a command's fetch raised that the command
// has not yet said: a description or relic body the fetch merged is merged
// once, and no later fetch reports it again. A command that fails after its
// fetch for another reason, such as an unknown task, a validation error or a
// refused publication, returns before it writes them, so Run says them in
// text before the error. A JSON error envelope has no place for a warning, so
// they are not repeated there.
type fetchWarnings struct {
	mu       sync.Mutex
	warnings []core.Warning
}

type fetchWarningsKey struct{}

// withFetchWarnings gives a command's context a place for the warnings its
// fetch raises.
func withFetchWarnings(ctx context.Context) (context.Context, *fetchWarnings) {
	pending := &fetchWarnings{}
	return context.WithValue(ctx, fetchWarningsKey{}, pending), pending
}

// fetchWarningsOf is the place ctx gives for a fetch's warnings, or nil.
func fetchWarningsOf(ctx context.Context) *fetchWarnings {
	pending, _ := ctx.Value(fetchWarningsKey{}).(*fetchWarnings)
	return pending
}

// note records the warnings a fetch raised, replacing any an earlier fetch of
// the same command recorded.
func (pending *fetchWarnings) note(warnings []core.Warning) {
	if pending == nil {
		return
	}
	pending.mu.Lock()
	defer pending.mu.Unlock()
	pending.warnings = append([]core.Warning(nil), warnings...)
}

// said records that the command said its fetch's warnings, as a stopped
// command's conflict report does, so its failure does not say them twice.
func (pending *fetchWarnings) said() {
	pending.note(nil)
}

// writeUnsaid writes, in text, the fetch warnings the failed command did not
// say.
func (pending *fetchWarnings) writeUnsaid(stderr io.Writer, jsonMode bool) {
	pending.mu.Lock()
	defer pending.mu.Unlock()
	if jsonMode {
		return
	}
	writeRelicWarnings(stderr, pending.warnings)
}

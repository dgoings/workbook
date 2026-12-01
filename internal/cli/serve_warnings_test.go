package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// serverLog is what a served board wrote to standard error, readable while the
// board is still serving.
type serverLog struct {
	mu      sync.Mutex
	written bytes.Buffer
}

func (log *serverLog) Write(contents []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.written.Write(contents)
}

func (log *serverLog) String() string {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.written.String()
}

// With no watcher answering, the board fetches before it changes the project's
// configuration. What that fetch merged is said in the server's log, once each,
// whether or not the change itself is then accepted.
func TestServeLogsTheWarningsOfItsOwnFetch(t *testing.T) {
	t.Parallel()
	first, second := schemaSharedClones(t)
	task := cliCreateTask(t, first, "Merged description")
	compactRun(t, first, "update", task.ID, "--description", mergeBaseText)
	compactRun(t, second, "sync")
	compactRun(t, second, "update", task.ID, "--description", mergeOurText, "--no-sync")
	mustPutSchema(t, second, "spec", specSchemaTwo, "--no-sync")
	compactRun(t, first, "update", task.ID, "--description", mergeTheirText)
	mustPutSchema(t, first, "spec", specSchemaOne)
	standInWatcher(t, second)

	reserved := reserveListener(t)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	log := &serverLog{}
	go func() {
		result <- runServeWith(ctx, reserved.listen, []string{"--addr", reserved.addr}, second, io.Discard, log)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("runServeWith() error = %v; stderr = %q", err, log.String())
		}
	})
	waitForHTTP(t, "http://"+reserved.addr+"/healthz")

	merged := "workbook: " + core.WarningDescriptionMerged + ": " + mergedDescriptionMessage(task.ID, "origin") + "\n"
	renumbered := "workbook: " + core.WarningRelicSchemaRenumbered +
		": the schema for spec saved here as version 1 is now version 2"
	if got := log.String(); strings.Contains(got, merged) || strings.Contains(got, renumbered) {
		t.Fatalf("the board fetched before any change was asked of it: %q", got)
	}
	add := func(status, head string) int {
		t.Helper()
		_, code := boardRequest(t, http.MethodPost, "http://"+reserved.addr+"/api/vocabulary/statuses",
			`{"status":`+quoteJSON(status)+`,"label":"Added","expectedHead":`+quoteJSON(head)+`}`)
		return code
	}
	// The fetch moves the configuration past the head the page named, so this
	// change is refused after the merge has been made.
	stale := boardVocabularyDocument(t, reserved.addr).Head
	if code := add("icebox", stale); code != http.StatusConflict {
		t.Fatalf("a change against the head from before the fetch = %d, want %d", code, http.StatusConflict)
	}
	if code := add("icebox", boardVocabularyDocument(t, reserved.addr).Head); code != http.StatusOK {
		t.Fatalf("a change against the fetched head = %d, want 200; stderr = %q", code, log.String())
	}
	for _, want := range []string{merged, renumbered} {
		if got := strings.Count(log.String(), want); got != 1 {
			t.Errorf("the server's log says %q %d times, want once; log = %q", want, got, log.String())
		}
	}
	if got := showTask(t, second, task.ID).Description; got != mergeResultText {
		t.Errorf("description = %q, want the merge %q", got, mergeResultText)
	}
}

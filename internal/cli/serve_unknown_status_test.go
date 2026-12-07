package cli

import (
	"net/http"
	"strings"
	"testing"
)

// The board's unknown-status region against a real repository, through the real
// serve wiring: a task whose ref holds a status this checkout's ledger does not
// define is drawn in the region and in no column, the poll reports it under its
// stored status, and the write a drag out of the region sends files it.
func TestRunServeDrawsAndFilesATaskWithAnUnknownStatus(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	stranded := writeTaskInAForeignStatus(t, repository, "Written by a clone we have not fetched", "ghost")
	addr := startServeBoard(t, repository)
	card := `data-task-id="` + stranded.ID + `"`

	page := boardPage(t, addr)
	if !strings.Contains(page, `data-unknown-section data-visible="true"`) {
		t.Fatal("the board hides the unknown-status region while a task belongs in it")
	}
	if !strings.Contains(page, `<span class="count" data-unknown-count>1</span>`) {
		t.Fatal("the unknown-status region does not count its one task")
	}
	columns, region := splitAtUnknownRegion(t, page)
	if !strings.Contains(region, card) || !strings.Contains(region, "out of the unrecognized status ghost") {
		t.Fatalf("the unknown-status region does not hold the task:\n%s", region)
	}
	if strings.Contains(columns, card) {
		t.Fatal("the task is drawn in a column, which misreports its status")
	}
	listed := boardTaskIDs(t, "http://"+addr+"/api/tasks")
	if len(listed) != 1 || listed[0] != stranded.ID {
		t.Fatalf("GET /api/tasks = %v, want the stranded task %s", listed, stranded.ID)
	}

	body, status := boardRequest(t, http.MethodPatch, "http://"+addr+"/api/tasks/"+stranded.ID+"/position",
		`{"status":"ready","expectedHead":"`+stranded.Head+`"}`)
	filed := decodeServeMutation(t, body, status)
	if filed.Status != "ready" {
		t.Fatalf("position returned status %q, want ready", filed.Status)
	}
	assertUnresolvedTasks(t, repository, "")

	page = boardPage(t, addr)
	if !strings.Contains(page, `data-unknown-section data-visible="false"`) {
		t.Fatal("the emptied unknown-status region stayed visible")
	}
	columns, region = splitAtUnknownRegion(t, page)
	if strings.Contains(region, card) {
		t.Fatal("the filed task is still in the unknown-status region")
	}
	_, ready, found := strings.Cut(columns, `data-drop-status="ready">`)
	ready, _, _ = strings.Cut(ready, "</section>")
	if !found || !strings.Contains(ready, card) {
		t.Fatalf("the filed task is not drawn in the ready column:\n%s", ready)
	}
}

// boardPage is the board's server-rendered page.
func boardPage(t *testing.T, addr string) string {
	t.Helper()
	body, status := boardRequest(t, http.MethodGet, "http://"+addr+"/", "")
	if status != http.StatusOK {
		t.Fatalf("GET / = %d, want %d; body = %s", status, http.StatusOK, body)
	}
	return string(body)
}

// splitAtUnknownRegion cuts the page into what comes before the unknown-status
// region, which holds the columns, and the region itself.
func splitAtUnknownRegion(t *testing.T, page string) (string, string) {
	t.Helper()
	columns, rest, found := strings.Cut(page, `<section class="unknown-status" data-unknown-section`)
	if !found {
		t.Fatal("the board has no unknown-status region")
	}
	region, _, found := strings.Cut(rest, "</section>")
	if !found {
		t.Fatal("the unknown-status region is not closed")
	}
	return columns, region
}

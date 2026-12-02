package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/webui"
)

// The board's relic schema editor saves through the code path behind `workbook
// schema put`, so a save from the board and a put of the same bytes are the
// same version.

// boardSaveSchema posts text to a served board as relicType's next version,
// composed from the version expected names.
func boardSaveSchema(t *testing.T, addr, relicType, expected, text string) ([]byte, int) {
	t.Helper()
	return boardRequest(t, http.MethodPost,
		"http://"+addr+"/api/schemas/"+relicType+"?expected="+url.QueryEscape(expected), text)
}

func mustBoardSaveSchema(t *testing.T, addr, relicType, expected, text string) webui.RelicSchemaSaveDocument {
	t.Helper()
	body, status := boardSaveSchema(t, addr, relicType, expected, text)
	if status != http.StatusOK {
		t.Fatalf("POST /api/schemas/%s = %d; body = %s", relicType, status, body)
	}
	var document webui.RelicSchemaSaveDocument
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("decode save: %v; body = %s", err, body)
	}
	return document
}

func boardSchema(t *testing.T, addr, relicType string) webui.RelicSchemaView {
	t.Helper()
	body, status := boardRequest(t, http.MethodGet, "http://"+addr+"/api/schemas/"+relicType, "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/schemas/%s = %d; body = %s", relicType, status, body)
	}
	var document webui.RelicSchemaDocument
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("decode schema: %v; body = %s", err, body)
	}
	return document.Schema
}

func compactSchemaText(t *testing.T, text string) string {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, []byte(text)); err != nil {
		t.Fatalf("compact %q: %v", text, err)
	}
	return compacted.String()
}

func TestBoardSchemaSaveStoresWhatSchemaPutStores(t *testing.T) {
	t.Parallel()
	board, command := schemaSharedClones(t)
	addr := startServeBoard(t, board)

	builtIn := boardSchema(t, addr, "spec")
	if !builtIn.BuiltIn || builtIn.ID != "workbook:spec:1" || builtIn.Text == "" {
		t.Fatalf("the board's spec before any save = %+v", builtIn)
	}
	saved := mustBoardSaveSchema(t, addr, "spec", builtIn.ID, specSchemaOne)
	if !saved.Changed || saved.Schema.Version != 1 || saved.Schema.Newest != saved.Schema.ID {
		t.Fatalf("board save = %+v", saved)
	}

	put := mustPutSchema(t, command, "spec", specSchemaOne, "--no-sync")
	if put.Version != saved.Schema.Version || put.Bytes != saved.Schema.Bytes ||
		compactSchemaText(t, saved.Schema.Text) != string(put.Schema) || len(put.References) != len(saved.Schema.References) {
		t.Fatalf("a put of the same bytes stored %+v, the board stored %+v", put, saved.Schema)
	}

	// The same bytes again, from either side, are the version already saved.
	again := mustPutSchema(t, board, "spec", specSchemaOne, "--no-sync")
	if again.Changed || again.ID != saved.Schema.ID {
		t.Fatalf("a put of the board's bytes = %+v, want no change at %s", again, saved.Schema.ID)
	}
	shown := boardSchema(t, addr, "spec")
	if back := mustBoardSaveSchema(t, addr, "spec", shown.Newest, shown.Text); back.Changed || back.Schema.ID != saved.Schema.ID {
		t.Fatalf("saving the shown text back = %+v, want no change at %s", back, saved.Schema.ID)
	}
	var listed []schemaListData
	mustSchema(t, board, &listed, "list")
	for _, row := range listed {
		if row.Type == "spec" && (row.Versions != 1 || row.ID != saved.Schema.ID) {
			t.Fatalf("schema list = %+v, want one spec version", listed)
		}
	}
}

func TestBoardSchemaSaveRefusesWithSchemaPutsReasonAndStoresNothing(t *testing.T) {
	t.Parallel()
	board, _ := schemaSharedClones(t)
	addr := startServeBoard(t, board)
	refused := `{"title": "Spec", "colour": "blue"}`
	want := schemaErrorMessage(t, board, 5, core.CategoryValidation, "put", "spec", writeSchemaFile(t, refused), "--no-sync")

	body, status := boardSaveSchema(t, addr, "spec", "workbook:spec:1", refused)
	if status != http.StatusBadRequest {
		t.Fatalf("refused save = %d; body = %s", status, body)
	}
	var document struct {
		Error webui.ErrorBody `json:"error"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	if document.Error.Message != want {
		t.Fatalf("the board's reason = %q, schema put's = %q", document.Error.Message, want)
	}
	if shown := boardSchema(t, addr, "spec"); !shown.BuiltIn {
		t.Fatalf("a refused save stored %+v", shown)
	}

	// A document too large for the store is refused in the command's words.
	large := `{"title": "` + strings.Repeat("x", core.MaxRelicSchemaBytes) + `"}`
	body, status = boardSaveSchema(t, addr, "spec", "workbook:spec:1", large)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "the limit is") {
		t.Fatalf("an oversized save = %d; body = %s", status, body)
	}

	// A save composed from a version somebody has since replaced lands nowhere.
	mustPutSchema(t, board, "spec", specSchemaOne, "--no-sync")
	body, status = boardSaveSchema(t, addr, "spec", "workbook:spec:1", specSchemaTwo)
	if status != http.StatusConflict {
		t.Fatalf("a stale save = %d; body = %s", status, body)
	}
	if shown := boardSchema(t, addr, "spec"); shown.Version != 1 {
		t.Fatalf("a stale save stored version %d", shown.Version)
	}
}

func TestBoardSchemaSaveCountsTheRelicsBehindIt(t *testing.T) {
	t.Parallel()
	board, _ := schemaSharedClones(t)
	mustPutSchema(t, board, "note", `{"title": "Note"}`)
	mustCreateRelic(t, board, "One", "--type", "note")
	mustCreateRelic(t, board, "Two", "--type", "note")
	addr := startServeBoard(t, board)
	saved := mustBoardSaveSchema(t, addr, "note", boardSchema(t, addr, "note").Newest, `{"title": "Note", "description": "v2"}`)
	if saved.Schema.Version != 2 || saved.Behind != 2 {
		t.Fatalf("save = %+v, want version 2 with two relics behind", saved)
	}
}

// Two clones save a schema for one type while apart. Both saves land, and the
// one that reaches origin second is renumbered and says so.
func TestBoardSchemaSavesFromTwoClonesBothLandAndTheSecondIsRenumbered(t *testing.T) {
	t.Parallel()
	first, second := schemaSharedClones(t)
	bare := strings.TrimSpace(gitOutput(t, second, "remote", "get-url", "origin"))
	standInWatcher(t, first)
	standInWatcher(t, second)
	firstBoard, secondBoard := startServeBoard(t, first), startServeBoard(t, second)

	// The second clone saves while origin cannot be reached: the save lands
	// here and is not published.
	if err := os.Rename(bare, bare+".away"); err != nil {
		t.Fatal(err)
	}
	offline := mustBoardSaveSchema(t, secondBoard, "spec", "workbook:spec:1", specSchemaTwo)
	if err := os.Rename(bare+".away", bare); err != nil {
		t.Fatal(err)
	}
	if offline.Schema.Version != 1 || len(offline.Warnings) == 0 {
		t.Fatalf("the offline save = %+v, want version 1 with a publication warning", offline)
	}
	// The first clone saves the same type and publishes it.
	published := mustBoardSaveSchema(t, firstBoard, "spec", "workbook:spec:1", specSchemaOne)
	if published.Schema.Version != 1 {
		t.Fatalf("the first clone's save = %+v", published)
	}

	// The second clone's next save fetches, which replays its version after
	// the first clone's, and says so. Its own version is still the newest, so
	// a save composed from it lands.
	next := mustBoardSaveSchema(t, secondBoard, "spec", offline.Schema.ID, specSchemaTwo+"\n")
	renumbered := 0
	for _, warning := range next.Warnings {
		if warning.Code == core.WarningRelicSchemaRenumbered {
			renumbered++
		}
	}
	if renumbered != 1 {
		t.Fatalf("warnings = %+v, want one %s", next.Warnings, core.WarningRelicSchemaRenumbered)
	}
	shown := boardSchema(t, secondBoard, "spec")
	if len(shown.Versions) != 2 || shown.Newest != offline.Schema.ID || shown.Version != 2 {
		t.Fatalf("the second clone's spec = %+v, want two versions with its own renumbered to 2", shown)
	}
	if shown.Versions[1].ID != published.Schema.ID {
		t.Fatalf("version 1 = %+v, want the first clone's %s", shown.Versions[1], published.Schema.ID)
	}
}

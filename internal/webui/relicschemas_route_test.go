package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// The relic schema routes, over a fake that keeps versions the way the
// configuration ledger does: a type's versions are numbered from one, a save
// adds the next, and a type with none of its own answers with its built-in.

const (
	fakeSpecBuiltIn = "workbook:spec:1"
	fakePlanBuiltIn = "workbook:plan:1"
	fakeSpecText    = "{\n  \"type\": \"object\"\n}\n"
)

type schemaFakeVersion struct {
	id   string
	text string
}

// schemaFake answers the three schema capabilities. Saved holds each type's
// own versions, oldest first; a type in builtIns has a built-in.
type schemaFake struct {
	mu       sync.Mutex
	saved    map[string][]schemaFakeVersion
	builtIns map[string]string
	saves    []RelicSchemaSave
	refuse   error
	warnings []core.Warning
	behind   int
}

func newSchemaFake() *schemaFake {
	return &schemaFake{
		saved: map[string][]schemaFakeVersion{
			"note": {{id: "01NOTE1", text: "{\n  \"title\": \"one\"\n}\n"}, {id: "01NOTE2", text: "{\n  \"title\": \"two\"\n}\n"}},
		},
		builtIns: map[string]string{"spec": fakeSpecBuiltIn, "plan": fakePlanBuiltIn},
	}
}

func (fake *schemaFake) types() []string {
	var types []string
	for relicType := range fake.saved {
		types = append(types, relicType)
	}
	for relicType := range fake.builtIns {
		if _, saved := fake.saved[relicType]; !saved {
			types = append(types, relicType)
		}
	}
	slices.Sort(types)
	return types
}

func (fake *schemaFake) view(relicType string, number int) (RelicSchemaView, error) {
	versions := fake.saved[relicType]
	var entries []RelicSchemaVersionEntry
	for index := len(versions) - 1; index >= 0; index-- {
		entries = append(entries, RelicSchemaVersionEntry{Version: index + 1, ID: versions[index].id, Bytes: int64(len(versions[index].text))})
	}
	if len(versions) == 0 {
		builtIn, ok := fake.builtIns[relicType]
		if !ok {
			return RelicSchemaView{}, core.Errorf(core.CategoryNotFound, "type %s has no schema", relicType)
		}
		if number != 0 {
			return RelicSchemaView{}, core.Errorf(core.CategoryNotFound,
				"type %s has no schema version %d of this project's own; its built-in schema is %s", relicType, number, builtIn)
		}
		entry := RelicSchemaVersionEntry{ID: builtIn, Bytes: int64(len(fakeSpecText)), BuiltIn: true}
		return RelicSchemaView{
			Type: relicType, ID: builtIn, Bytes: entry.Bytes, BuiltIn: true, Text: fakeSpecText,
			References: map[string]string{}, Newest: builtIn, Versions: []RelicSchemaVersionEntry{entry},
		}, nil
	}
	if number == 0 {
		number = len(versions)
	}
	if number > len(versions) {
		return RelicSchemaView{}, core.Errorf(core.CategoryNotFound, "type %s has no schema version %d", relicType, number)
	}
	version := versions[number-1]
	return RelicSchemaView{
		Type: relicType, Version: number, ID: version.id, Bytes: int64(len(version.text)), Text: version.text,
		References: map[string]string{}, Newest: versions[len(versions)-1].id, Versions: entries,
	}, nil
}

func (fake *schemaFake) apply(options *Options) {
	options.ListRelicSchemas = func(context.Context) ([]RelicSchemaSummary, error) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var summaries []RelicSchemaSummary
		for _, relicType := range fake.types() {
			view, err := fake.view(relicType, 0)
			if err != nil {
				return nil, err
			}
			summaries = append(summaries, RelicSchemaSummary{
				Type: relicType, Version: view.Version, Versions: len(fake.saved[relicType]),
				Bytes: view.Bytes, ID: view.ID, BuiltIn: view.BuiltIn,
			})
		}
		return summaries, nil
	}
	options.ShowRelicSchema = func(_ context.Context, relicType string, number int) (RelicSchemaView, error) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.view(relicType, number)
	}
	options.SaveRelicSchema = func(_ context.Context, save RelicSchemaSave) (RelicSchemaSaved, error) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.saves = append(fake.saves, save)
		if fake.refuse != nil {
			return RelicSchemaSaved{}, fake.refuse
		}
		if !json.Valid(save.Source) {
			return RelicSchemaSaved{}, core.Errorf(core.CategoryValidation, "schema for %s: the file is not JSON", save.Type)
		}
		newest := ""
		if view, err := fake.view(save.Type, 0); err == nil {
			newest = view.ID
		}
		if newest != save.ExpectedID {
			return RelicSchemaSaved{}, core.Errorf(core.CategoryStaleWrite, "the schema for %s has changed", save.Type)
		}
		id := fmt.Sprintf("01%s%d", strings.ToUpper(save.Type), len(fake.saved[save.Type])+1)
		fake.saved[save.Type] = append(fake.saved[save.Type], schemaFakeVersion{id: id, text: string(save.Source)})
		view, err := fake.view(save.Type, 0)
		if err != nil {
			return RelicSchemaSaved{}, err
		}
		return RelicSchemaSaved{Schema: view, Changed: true, Behind: fake.behind, Warnings: fake.warnings}, nil
	}
}

// schemaRouteOptions is an administrable board that reads relics, with the
// fake's schema capabilities.
func schemaRouteOptions(t *testing.T, fake *schemaFake) Options {
	t.Helper()
	options := administrableOptions()
	relics := relicRouteOptions(&relicRouteCalls{}, nil)
	options.ListRelics, options.ShowRelic, options.RelicPart = relics.ListRelics, relics.ShowRelic, relics.RelicPart
	fake.apply(&options)
	return options
}

// administrableOptions is administrableHandler's options.
func administrableOptions() Options {
	unreached := func() (VocabularyMutation, error) { return VocabularyMutation{}, nil }
	return Options{
		Vocabulary: staticVocabulary(core.DefaultVocabulary(), "head-1"),
		List:       func(context.Context) ([]core.Task, error) { return nil, nil },
		AddStatus: func(context.Context, VocabularyStatusAddition) (VocabularyMutation, error) {
			return unreached()
		},
		EditStatus: func(context.Context, core.Status, VocabularyStatusEdit) (VocabularyMutation, error) {
			return unreached()
		},
		RemoveStatus: func(context.Context, core.Status, VocabularyStatusRemoval) (VocabularyMutation, error) {
			return unreached()
		},
		ReorderStatus: func(context.Context, VocabularyOrder) (VocabularyMutation, error) {
			return unreached()
		},
	}
}

func decodeSchemaDocument[T any](t *testing.T, response *httptest.ResponseRecorder, want int) T {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, want, response.Body.String())
	}
	var document T
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatalf("decode: %v; body = %s", err, response.Body.String())
	}
	return document
}

func TestHandlerListsRelicSchemasWithBuiltIns(t *testing.T) {
	t.Parallel()
	handler := NewHandler(schemaRouteOptions(t, newSchemaFake()))
	document := decodeSchemaDocument[RelicSchemasDocument](t, request(t, handler, http.MethodGet, "/api/schemas"), http.StatusOK)
	if document.Format != "workbook.relic-schemas" || document.Version != 1 || !document.Writable {
		t.Fatalf("envelope = %+v", document)
	}
	want := []RelicSchemaSummary{
		{Type: "note", Version: 2, Versions: 2, Bytes: int64(len("{\n  \"title\": \"two\"\n}\n")), ID: "01NOTE2"},
		{Type: "plan", Bytes: int64(len(fakeSpecText)), ID: fakePlanBuiltIn, BuiltIn: true},
		{Type: "spec", Bytes: int64(len(fakeSpecText)), ID: fakeSpecBuiltIn, BuiltIn: true},
	}
	if !slices.Equal(document.Schemas, want) {
		t.Fatalf("schemas = %+v, want %+v", document.Schemas, want)
	}
}

func TestHandlerShowsARelicSchemaNewestOlderAndBuiltIn(t *testing.T) {
	t.Parallel()
	handler := NewHandler(schemaRouteOptions(t, newSchemaFake()))

	newest := decodeSchemaDocument[RelicSchemaDocument](t, request(t, handler, http.MethodGet, "/api/schemas/note"), http.StatusOK)
	if newest.Format != "workbook.relic-schema" || newest.Schema.Version != 2 || newest.Schema.Text != "{\n  \"title\": \"two\"\n}\n" ||
		newest.Schema.Newest != "01NOTE2" || len(newest.Schema.Versions) != 2 || !newest.Writable {
		t.Fatalf("newest = %+v", newest)
	}
	older := decodeSchemaDocument[RelicSchemaDocument](t, request(t, handler, http.MethodGet, "/api/schemas/note?version=1"), http.StatusOK)
	if older.Schema.Version != 1 || older.Schema.ID != "01NOTE1" || older.Schema.Newest != "01NOTE2" {
		t.Fatalf("older = %+v", older.Schema)
	}
	builtIn := decodeSchemaDocument[RelicSchemaDocument](t, request(t, handler, http.MethodGet, "/api/schemas/spec"), http.StatusOK)
	if !builtIn.Schema.BuiltIn || builtIn.Schema.ID != fakeSpecBuiltIn || builtIn.Schema.Text != fakeSpecText {
		t.Fatalf("built-in = %+v", builtIn.Schema)
	}

	for target, want := range map[string]int{
		"/api/schemas/note?version=9":    http.StatusNotFound,
		"/api/schemas/none":              http.StatusNotFound,
		"/api/schemas/note?version=0":    http.StatusBadRequest,
		"/api/schemas/note?version=x":    http.StatusBadRequest,
		"/api/schemas/note?version=-1":   http.StatusBadRequest,
		"/api/schemas/spec?version=2":    http.StatusNotFound,
		"/api/schemas/note?version=1&x=": http.StatusOK,
	} {
		if response := request(t, handler, http.MethodGet, target); response.Code != want {
			t.Errorf("GET %s = %d, want %d; body = %s", target, response.Code, want, response.Body.String())
		}
	}
}

func TestHandlerSavesARelicSchema(t *testing.T) {
	t.Parallel()
	fake := newSchemaFake()
	fake.behind = 3
	fake.warnings = []core.Warning{{Code: core.WarningRelicSchemaRenumbered, Message: "renumbered"}}
	handler := NewHandler(schemaRouteOptions(t, fake))

	text := "{\"title\": \"spec\"}"
	response := requestJSON(t, handler, http.MethodPost, "/api/schemas/spec?expected="+fakeSpecBuiltIn, text)
	saved := decodeSchemaDocument[RelicSchemaSaveDocument](t, response, http.StatusOK)
	if saved.Format != "workbook.relic-schema-save" || saved.Schema.Version != 1 || saved.Schema.Type != "spec" ||
		!saved.Changed || saved.Behind != 3 || len(saved.Warnings) != 1 || saved.Warnings[0].Code != core.WarningRelicSchemaRenumbered {
		t.Fatalf("saved = %+v", saved)
	}
	if len(fake.saves) != 1 || string(fake.saves[0].Source) != text || fake.saves[0].Type != "spec" || fake.saves[0].ExpectedID != fakeSpecBuiltIn {
		t.Fatalf("saves = %+v", fake.saves)
	}

	// A type with no schema at all names none.
	created := requestJSON(t, handler, http.MethodPost, "/api/schemas/decision?expected=", "{}")
	if document := decodeSchemaDocument[RelicSchemaSaveDocument](t, created, http.StatusOK); document.Schema.Type != "decision" {
		t.Fatalf("created = %+v", document)
	}
}

func TestHandlerRefusesARelicSchemaSaveWithTheCapabilitysReason(t *testing.T) {
	t.Parallel()
	fake := newSchemaFake()
	handler := NewHandler(schemaRouteOptions(t, fake))

	refused := requestJSON(t, handler, http.MethodPost, "/api/schemas/note?expected=01NOTE2", "{not json")
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("refused = %d; body = %s", refused.Code, refused.Body.String())
	}
	if body := errorDocumentOf(t, refused.Body.Bytes()); body.Message != "schema for note: the file is not JSON" {
		t.Fatalf("refusal = %+v", body)
	}
	stale := requestJSON(t, handler, http.MethodPost, "/api/schemas/note?expected=01NOTE1", "{}")
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale = %d; body = %s", stale.Code, stale.Body.String())
	}
	if got := len(fake.saved["note"]); got != 2 {
		t.Fatalf("a refused save stored a version: %d versions", got)
	}
	// The version the text was composed from is required.
	missing := requestJSON(t, handler, http.MethodPost, "/api/schemas/note", "{}")
	if missing.Code != http.StatusBadRequest || len(fake.saves) != 2 {
		t.Fatalf("a save naming no version = %d (%d saves); body = %s", missing.Code, len(fake.saves), missing.Body.String())
	}
}

func TestHandlerRefusesAnOversizedRelicSchemaBeforeReadingIt(t *testing.T) {
	t.Parallel()
	fake := newSchemaFake()
	handler := NewHandler(schemaRouteOptions(t, fake))
	body := `{"description":"` + strings.Repeat("x", MaxRelicSchemaBodyBytes) + `"}`
	response := requestJSON(t, handler, http.MethodPost, "/api/schemas/note?expected=01NOTE2", body)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("oversized = %d; body = %s", response.Code, response.Body.String())
	}
	if len(fake.saves) != 0 {
		t.Fatalf("an oversized body reached the capability: %d saves", len(fake.saves))
	}
	if MaxRelicSchemaBodyBytes < core.MaxRelicSchemaBytes || MaxRelicSchemaBodyBytes > core.MaxRelicSchemaBytes+16<<10 {
		t.Fatalf("the body limit %d is not the schema limit %d with a small margin", MaxRelicSchemaBodyBytes, core.MaxRelicSchemaBytes)
	}
}

func TestHandlerAnswersSchemaRoutesNotFoundWithoutTheCapabilityOrRelics(t *testing.T) {
	t.Parallel()
	withoutRelics := schemaRouteOptions(t, newSchemaFake())
	withoutRelics.ListRelics = nil
	withoutSchemas := schemaRouteOptions(t, newSchemaFake())
	withoutSchemas.ListRelicSchemas = nil
	withoutShow := schemaRouteOptions(t, newSchemaFake())
	withoutShow.ShowRelicSchema = nil
	for name, options := range map[string]Options{
		"no relics": withoutRelics, "no list": withoutSchemas, "no show": withoutShow,
	} {
		handler := NewHandler(options)
		for _, call := range []struct{ method, target string }{
			{http.MethodGet, "/api/schemas"},
			{http.MethodGet, "/api/schemas/note"},
			{http.MethodPost, "/api/schemas/note?expected=01NOTE2"},
		} {
			if response := requestJSON(t, handler, call.method, call.target, "{}"); response.Code != http.StatusNotFound {
				t.Errorf("%s: %s %s = %d, want 404", name, call.method, call.target, response.Code)
			}
		}
	}
}

// A board that reads schemas and cannot save them says so, and refuses a save.
func TestHandlerReadsSchemasOnABoardThatCannotSaveThem(t *testing.T) {
	t.Parallel()
	options := schemaRouteOptions(t, newSchemaFake())
	options.SaveRelicSchema = nil
	handler := NewHandler(options)
	listed := decodeSchemaDocument[RelicSchemasDocument](t, request(t, handler, http.MethodGet, "/api/schemas"), http.StatusOK)
	shown := decodeSchemaDocument[RelicSchemaDocument](t, request(t, handler, http.MethodGet, "/api/schemas/note"), http.StatusOK)
	if listed.Writable || shown.Writable {
		t.Fatalf("a board with no saver says it can save: %t, %t", listed.Writable, shown.Writable)
	}
	if response := requestJSON(t, handler, http.MethodPost, "/api/schemas/note?expected=01NOTE2", "{}"); response.Code == http.StatusOK {
		t.Fatalf("a board with no saver saved: %s", response.Body.String())
	}
}

// One rule decides whether a board edits schemas: the settings page's Relics
// sub-page, the save route and the writable flag all follow it. A board with
// the saver but without the status changes offers no sub-page, so it neither
// says it can save nor saves.
func TestHandlerGatesSchemaSavesLikeTheRelicsSubPage(t *testing.T) {
	t.Parallel()
	notAdministrable := schemaRouteOptions(t, newSchemaFake())
	notAdministrable.AddStatus, notAdministrable.EditStatus, notAdministrable.RemoveStatus, notAdministrable.ReorderStatus = nil, nil, nil, nil
	for _, board := range []struct {
		name    string
		options Options
		offered bool
	}{
		{"administrable", schemaRouteOptions(t, newSchemaFake()), true},
		{"without the status changes", notAdministrable, false},
	} {
		if board.options.SaveRelicSchema == nil {
			t.Fatalf("%s: the board has no saver", board.name)
		}
		handler := NewHandler(board.options)
		subPage := request(t, handler, http.MethodGet, "/config/relics").Code == http.StatusOK
		listed := decodeSchemaDocument[RelicSchemasDocument](t, request(t, handler, http.MethodGet, "/api/schemas"), http.StatusOK)
		shown := decodeSchemaDocument[RelicSchemaDocument](t, request(t, handler, http.MethodGet, "/api/schemas/note"), http.StatusOK)
		saved := requestJSON(t, handler, http.MethodPost, "/api/schemas/spec?expected="+fakeSpecBuiltIn, "{}").Code == http.StatusOK
		if subPage != board.offered || listed.Writable != board.offered || shown.Writable != board.offered || saved != board.offered {
			t.Errorf("%s: sub-page %t, list writable %t, schema writable %t, saved %t; want all %t",
				board.name, subPage, listed.Writable, shown.Writable, saved, board.offered)
		}
	}
}

func TestHandlerAllowsOnlyTheSchemaRoutesMethods(t *testing.T) {
	t.Parallel()
	handler := NewHandler(schemaRouteOptions(t, newSchemaFake()))
	for _, call := range []struct{ method, target, allow string }{
		{http.MethodPost, "/api/schemas", "GET"},
		{http.MethodDelete, "/api/schemas/note", "GET, POST"},
	} {
		response := requestJSON(t, handler, call.method, call.target, "{}")
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != call.allow {
			t.Errorf("%s %s = %d Allow %q", call.method, call.target, response.Code, response.Header().Get("Allow"))
		}
	}
}

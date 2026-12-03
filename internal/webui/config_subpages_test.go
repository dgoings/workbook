package webui

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// The settings page is three sub-pages: Tasks at /config and /config/tasks,
// Board at /config/board and Relics at /config/relics. Each address is the
// board's page, as every other route is, and each is served only where the
// board has something to show there.

var configAddresses = []string{"/config", "/config/tasks", "/config/board", "/config/relics"}

// fullSettingsOptions is the board `workbook serve` builds: every settings
// section, relics and relic schemas.
func fullSettingsOptions(t *testing.T) Options {
	t.Helper()
	options := schemaRouteOptions(t, newSchemaFake())
	options.SetDisplay = func(context.Context, DisplayChange) (DisplayMutation, error) { return DisplayMutation{}, nil }
	options.AddKey = func(context.Context, VocabularyKeyAddition) (VocabularyKeyMutation, error) {
		return VocabularyKeyMutation{}, nil
	}
	options.EditKey = func(context.Context, string, VocabularyKeyEdit) (VocabularyKeyMutation, error) {
		return VocabularyKeyMutation{}, nil
	}
	return options
}

func TestHandlerServesEverySettingsSubPageAsTheBoardsPage(t *testing.T) {
	t.Parallel()
	handler := NewHandler(fullSettingsOptions(t))
	board := headerElement(t, request(t, handler, http.MethodGet, "/").Body.String())
	for _, path := range configAddresses {
		response := request(t, handler, http.MethodGet, path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, response.Code)
		}
		body := response.Body.String()
		if header := headerElement(t, body); header != board {
			t.Errorf("GET %s serves a different header", path)
		}
		for _, marker := range []string{`class="admin" data-vocabulary-panel`, `class="admin" data-display-panel`, `class="admin" data-key-panel`, `class="admin" data-schema-panel`} {
			if !strings.Contains(body, marker) {
				t.Errorf("GET %s carries no %s", path, marker)
			}
		}
		if !strings.Contains(body, `data-schema-writable="true"`) {
			t.Errorf("GET %s does not say its schemas can be saved", path)
		}
	}
	if response := request(t, handler, http.MethodPost, "/config/relics"); response.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /config/relics = %d, want 405", response.Code)
	}
}

func TestHandlerGatesEachSettingsSubPage(t *testing.T) {
	t.Parallel()
	notAdministrable := fullSettingsOptions(t)
	notAdministrable.AddStatus = nil
	noSchemas := fullSettingsOptions(t)
	noSchemas.ShowRelicSchema = nil
	noRelics := fullSettingsOptions(t)
	noRelics.RelicPart = nil
	noBoardSettings := fullSettingsOptions(t)
	noBoardSettings.SetDisplay, noBoardSettings.AddKey = nil, nil
	onlyKeys := fullSettingsOptions(t)
	onlyKeys.SetDisplay = nil
	readOnlySchemas := fullSettingsOptions(t)
	readOnlySchemas.SaveRelicSchema = nil

	for name, expected := range map[string]struct {
		options Options
		served  map[string]bool
		schemas string
	}{
		"not administrable": {notAdministrable, map[string]bool{}, ""},
		"no schema reads":   {noSchemas, map[string]bool{"/config": true, "/config/tasks": true, "/config/board": true}, ""},
		"no relic reads":    {noRelics, map[string]bool{"/config": true, "/config/tasks": true, "/config/board": true}, ""},
		"no board settings": {noBoardSettings, map[string]bool{"/config": true, "/config/tasks": true, "/config/relics": true}, "true"},
		"only keys":         {onlyKeys, map[string]bool{"/config": true, "/config/tasks": true, "/config/board": true, "/config/relics": true}, "true"},
		"read-only schemas": {readOnlySchemas, map[string]bool{"/config": true, "/config/tasks": true, "/config/board": true, "/config/relics": true}, "false"},
	} {
		handler := NewHandler(expected.options)
		for _, path := range configAddresses {
			want := http.StatusNotFound
			if expected.served[path] {
				want = http.StatusOK
			}
			if response := request(t, handler, http.MethodGet, path); response.Code != want {
				t.Errorf("%s: GET %s = %d, want %d", name, path, response.Code, want)
			}
		}
		page := request(t, handler, http.MethodGet, "/").Body.String()
		panel := strings.Contains(page, `class="admin" data-schema-panel`)
		if panel != (expected.schemas != "") {
			t.Errorf("%s: the page carries the schema panel = %t", name, panel)
		}
		if expected.schemas != "" && !strings.Contains(page, `data-schema-writable="`+expected.schemas+`"`) {
			t.Errorf("%s: the schema panel does not say writable=%s", name, expected.schemas)
		}
	}
}

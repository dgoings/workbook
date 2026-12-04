package webui

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/dgoings/workbook/internal/core"
)

// The relic schema capabilities a board is built with: two reads, and the
// save the settings page's Relics sub-page drives. Each is the command line's
// own code path behind `workbook schema list`, `schema show` and `schema put`,
// so the board and the command cannot disagree about what a schema is or what
// saving one records.
type (
	// RelicSchemaLister lists each relic type that has a schema, described by
	// its newest version, built-ins included.
	RelicSchemaLister func(context.Context) ([]RelicSchemaSummary, error)
	// RelicSchemaShower reads one version of a type's schema: the newest when
	// version is zero.
	RelicSchemaShower func(ctx context.Context, relicType string, version int) (RelicSchemaView, error)
	// RelicSchemaSaver saves a schema document as its type's next version.
	RelicSchemaSaver func(context.Context, RelicSchemaSave) (RelicSchemaSaved, error)
)

// MaxRelicSchemaBodyBytes bounds a schema save's body before it is read: the
// largest stored schema and a small margin, so a document the command line
// would refuse for its size is refused by the capability in the command's
// words, and anything far past it is refused without being read.
const MaxRelicSchemaBodyBytes = core.MaxRelicSchemaBytes + 4<<10

// RelicSchemaSummary is one row of `workbook schema list --json`.
type RelicSchemaSummary struct {
	Type     string `json:"type"`
	Version  int    `json:"version,omitempty"`
	Versions int    `json:"versions"`
	Bytes    int64  `json:"bytes"`
	ID       string `json:"id"`
	BuiltIn  bool   `json:"builtIn,omitempty"`
}

// RelicSchemaVersionEntry is one version of a type's schema in the list a
// schema view carries. A built-in has no version number.
type RelicSchemaVersionEntry struct {
	Version int    `json:"version,omitempty"`
	ID      string `json:"id"`
	Bytes   int64  `json:"bytes"`
	BuiltIn bool   `json:"builtIn,omitempty"`
}

// RelicSchemaView is one version of a type's schema, as the editor shows it.
// Text is the schema indented the way `workbook schema show` prints it, which
// saves back as the same version. Newest is the ID of the type's newest
// version, which a save names as the version its text was composed from, and
// Versions lists the type's saved versions newest first, or its built-in alone
// when the project has saved none.
type RelicSchemaView struct {
	Type       string                    `json:"type"`
	Version    int                       `json:"version,omitempty"`
	ID         string                    `json:"id"`
	Bytes      int64                     `json:"bytes"`
	BuiltIn    bool                      `json:"builtIn,omitempty"`
	References map[string]string         `json:"references"`
	Text       string                    `json:"text"`
	Newest     string                    `json:"newest"`
	Versions   []RelicSchemaVersionEntry `json:"versions"`
}

// RelicSchemaSave is one save from the editor. ExpectedID is the type's
// newest version when the editor was opened, empty for a type that had no
// schema: a save composed from a version somebody has since replaced is
// refused rather than laid over theirs.
type RelicSchemaSave struct {
	Type       string
	Source     []byte
	ExpectedID string
}

// RelicSchemaSaved is what a save recorded: the type's newest version, whether
// the save added it or found it already holding the same schema, how many of
// the type's relics are now behind it, and the warnings `schema put` would
// have given.
type RelicSchemaSaved struct {
	Schema   RelicSchemaView
	Changed  bool
	Behind   int
	Warnings []core.Warning
}

// RelicSchemasDocument answers GET /api/schemas. Writable says whether this
// board can save a schema.
type RelicSchemasDocument struct {
	Format   string               `json:"format"`
	Version  int                  `json:"version"`
	Schemas  []RelicSchemaSummary `json:"schemas"`
	Writable bool                 `json:"writable"`
}

// RelicSchemaDocument answers GET /api/schemas/{type}.
type RelicSchemaDocument struct {
	Format   string          `json:"format"`
	Version  int             `json:"version"`
	Schema   RelicSchemaView `json:"schema"`
	Writable bool            `json:"writable"`
}

// RelicSchemaSaveDocument answers POST /api/schemas/{type}.
type RelicSchemaSaveDocument struct {
	Format   string          `json:"format"`
	Version  int             `json:"version"`
	Schema   RelicSchemaView `json:"schema"`
	Changed  bool            `json:"changed"`
	Behind   int             `json:"behind"`
	Warnings []core.Warning  `json:"warnings,omitempty"`
}

// relicSchemasReadable is whether this board shows relic schemas: it reads
// them, and it reads relics, since a schema describes nothing on a board that
// shows none.
func (handler *handler) relicSchemasReadable() bool {
	return handler.relicsReadable() && handler.ListRelicSchemas != nil && handler.ShowRelicSchema != nil
}

// relicSchemasWritable is whether this board can save a schema as well. It
// is the same rule that offers the settings page's Relics sub-page, so a board
// that has no sub-page neither says it can save a schema nor saves one, even
// when it was given the saver.
func (handler *handler) relicSchemasWritable() bool {
	return handler.relicSchemasAdministrable() && handler.SaveRelicSchema != nil
}

// relicSchemasAdministrable is whether the settings page has its Relics
// sub-page: the page exists only on an administrable board.
func (handler *handler) relicSchemasAdministrable() bool {
	return handler.administrable() && handler.relicSchemasReadable()
}

func (handler *handler) serveRelicSchemas(writer http.ResponseWriter, request *http.Request) {
	if !handler.relicSchemasReadable() {
		http.NotFound(writer, request)
		return
	}
	summaries, err := handler.ListRelicSchemas(request.Context())
	if err != nil {
		handler.writeError(writer, err)
		return
	}
	if summaries == nil {
		summaries = []RelicSchemaSummary{}
	}
	writeJSON(writer, http.StatusOK, RelicSchemasDocument{
		Format: "workbook.relic-schemas", Version: 1, Schemas: summaries, Writable: handler.relicSchemasWritable(),
	})
}

func (handler *handler) serveRelicSchema(writer http.ResponseWriter, request *http.Request) {
	if !handler.relicSchemasReadable() {
		http.NotFound(writer, request)
		return
	}
	number := 0
	if query := request.URL.Query(); query.Has("version") {
		text := query.Get("version")
		parsed, err := strconv.Atoi(text)
		if err != nil || parsed < 1 {
			handler.writeError(writer, core.Errorf(core.CategoryValidation,
				"version %q is not a version number; give 1 or more", text))
			return
		}
		number = parsed
	}
	view, err := handler.ShowRelicSchema(request.Context(), request.PathValue("type"), number)
	if err != nil {
		handler.writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, RelicSchemaDocument{
		Format: "workbook.relic-schema", Version: 1, Schema: view, Writable: handler.relicSchemasWritable(),
	})
}

// saveRelicSchema saves the body, which is the schema document's text, as the
// type's next version. The query names the version the text was composed
// from: expected=<id>, empty for a type with no schema.
func (handler *handler) saveRelicSchema(writer http.ResponseWriter, request *http.Request) {
	if !handler.relicSchemasReadable() {
		http.NotFound(writer, request)
		return
	}
	if !handler.relicSchemasWritable() {
		handler.writeError(writer, core.Errorf(core.CategoryOperational, "saving relic schemas is not configured"))
		return
	}
	query := request.URL.Query()
	if !query.Has("expected") {
		handler.writeError(writer, core.Errorf(core.CategoryValidation,
			"expected is required; it names the schema version this text was composed from, and is empty for a type with no schema"))
		return
	}
	source, err := io.ReadAll(request.Body)
	if err != nil {
		handler.writeError(writer, decodeRequestError("read the schema", err))
		return
	}
	saved, err := handler.SaveRelicSchema(request.Context(), RelicSchemaSave{
		Type: request.PathValue("type"), Source: source, ExpectedID: query.Get("expected"),
	})
	if err != nil {
		handler.writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, RelicSchemaSaveDocument{
		Format: "workbook.relic-schema-save", Version: 1,
		Schema: saved.Schema, Changed: saved.Changed, Behind: saved.Behind,
		Warnings: handler.disclosed(saved.Warnings),
	})
}

// relicSchemaPathType is the type a schema route names, or "" for a path that
// is not one.
func relicSchemaPathType(path string) string {
	const prefix = "/api/schemas/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	relicType := strings.TrimPrefix(path, prefix)
	if relicType == "" || strings.Contains(relicType, "/") {
		return ""
	}
	return relicType
}

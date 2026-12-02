package cli

import (
	"context"
	"slices"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/webui"
)

// boardSchemas is the relic schemas' second surface, the sibling of the
// schema commands: the board's settings page lists, shows and saves schemas
// through the code `workbook schema list`, `schema show` and `schema put` run,
// so the two cannot disagree about what is stored.
//
// A save takes the surroundings every settings write from the board takes —
// see boardVocabulary.apply: it fetches first unless a watcher is keeping this
// clone current, it regenerates no documentation, and it publishes the ledger
// with the board's publisher. The schemas are not in the generated guidelines,
// so there is no staleness of theirs to report.
type boardSchemas struct {
	repository *gitstore.Repository
	config     core.ProjectConfig
	publisher  *boardPublisher
	// behind counts relicType's relics behind its newest version under the
	// configuration a save left, as `workbook relic list --behind` would.
	behind func(ctx context.Context, state gitstore.VocabularyState, relicType string) (int, error)
}

func (board *boardSchemas) list(ctx context.Context) ([]webui.RelicSchemaSummary, error) {
	listing, err := board.repository.RelicSchemaListing(ctx, board.config)
	if err != nil {
		return nil, err
	}
	entries := schemaListEntries(listing)
	summaries := make([]webui.RelicSchemaSummary, len(entries))
	for index, entry := range entries {
		summaries[index] = webui.RelicSchemaSummary{
			Type: entry.Type, Version: entry.Version, Versions: entry.Versions,
			Bytes: entry.Bytes, ID: entry.ID, BuiltIn: entry.BuiltIn,
		}
	}
	return summaries, nil
}

// show reads relicType's newest version, or the version numbered number, in
// schema show's words when there is none.
func (board *boardSchemas) show(ctx context.Context, relicType string, number int) (webui.RelicSchemaView, error) {
	if err := core.ValidateRelicType(relicType); err != nil {
		return webui.RelicSchemaView{}, err
	}
	listing, err := board.repository.RelicSchemaListing(ctx, board.config)
	if err != nil {
		return webui.RelicSchemaView{}, err
	}
	version, err := schemaToShow(listing.WithBuiltIns(), relicType, false, number)
	if err != nil {
		return webui.RelicSchemaView{}, err
	}
	return board.view(ctx, listing, version)
}

// view is one version as the editor shows it, with the type's versions.
func (board *boardSchemas) view(
	ctx context.Context,
	listing core.RelicSchemaListing,
	version core.RelicSchemaVersion,
) (webui.RelicSchemaView, error) {
	document, _, err := core.ReadRelicSchemaVersion(ctx, board.repository, board.config, version)
	if err != nil {
		return webui.RelicSchemaView{}, err
	}
	shown := schemaView(version, document)
	text, err := indentedSchema(shown.Schema)
	if err != nil {
		return webui.RelicSchemaView{}, err
	}
	newest, _ := listing.WithBuiltIns().Newest(version.Type)
	var versions []webui.RelicSchemaVersionEntry
	for _, saved := range savedSchemaVersions(listing, version.Type) {
		versions = append(versions, webui.RelicSchemaVersionEntry{Version: saved.Version, ID: saved.ID, Bytes: saved.Bytes})
	}
	// Newest first, the order the editor offers them in.
	slices.SortFunc(versions, func(a, b webui.RelicSchemaVersionEntry) int { return b.Version - a.Version })
	if len(versions) == 0 && newest.IsBuiltIn() {
		versions = append(versions, webui.RelicSchemaVersionEntry{ID: newest.ID, Bytes: newest.Bytes, BuiltIn: true})
	}
	return webui.RelicSchemaView{
		Type: shown.Type, Version: shown.Version, ID: shown.ID, Bytes: shown.Bytes, BuiltIn: shown.BuiltIn,
		References: shown.References, Text: text, Newest: newest.ID, Versions: versions,
	}, nil
}

// save is schema put from the board: the document is compiled and stored by
// putRelicSchema, after the fetch every board settings write makes, and the
// ledger is published after it. A save composed from a version that is no
// longer the type's newest is refused, since saving it would lay the text over
// a version its author never saw.
func (board *boardSchemas) save(ctx context.Context, save webui.RelicSchemaSave) (webui.RelicSchemaSaved, error) {
	if err := core.ValidateRelicType(save.Type); err != nil {
		return webui.RelicSchemaSaved{}, err
	}
	if err := refuseLargeSchemaSource(save.Type, "the board", save.Source); err != nil {
		return webui.RelicSchemaSaved{}, err
	}
	// What the fetch's replay of the ledger had to say travels with the
	// answer, as it does in schema put's: a version saved here and renumbered
	// behind a teammate's is something the person saving needs to hear.
	warnings := fetchConfigBeforeWarnings(ctx, board.repository, board.config, board.publisher)
	// The write names the settings tip the newest version was checked at, so
	// a save that lands in between loses the swap instead of being laid over.
	// A tip moved by something else (another type's schema, a status) is no
	// reason to refuse: the check is made again on the new tip and the write
	// retried, a few times at most.
	var result schemaPutResult
	for attempt := 0; ; attempt++ {
		state, err := board.repository.LoadVocabularyState(ctx, board.config)
		if err != nil {
			return webui.RelicSchemaSaved{}, err
		}
		if newest, _ := state.Schemas.WithBuiltIns().Newest(save.Type); newest.ID != save.ExpectedID {
			return webui.RelicSchemaSaved{}, staleSchemaSave(save.Type, save.ExpectedID, newest)
		}
		head := state.Head
		result, err = putRelicSchemaOnto(ctx, board.repository, board.config, state.Schemas, save.Type, save.Source, &head)
		if err == nil {
			break
		}
		if core.CategoryOf(err) != core.CategoryStaleWrite || attempt >= schemaSaveRetries {
			return webui.RelicSchemaSaved{}, err
		}
	}
	warnings = append(warnings, board.publisher.publishConfig(ctx)...)
	after, err := board.repository.LoadVocabularyState(ctx, board.config)
	if err != nil {
		return webui.RelicSchemaSaved{}, err
	}
	version, found := after.Schemas.ByID(result.ID)
	if !found {
		return webui.RelicSchemaSaved{}, core.Errorf(core.CategoryOperational,
			"the configuration ledger recorded the schema for %s but does not list it", save.Type)
	}
	view, err := board.view(ctx, after.Schemas, version)
	if err != nil {
		return webui.RelicSchemaSaved{}, err
	}
	behind, err := board.behind(ctx, after, save.Type)
	if err != nil {
		return webui.RelicSchemaSaved{}, err
	}
	return webui.RelicSchemaSaved{Schema: view, Changed: result.Changed, Behind: behind, Warnings: warnings}, nil
}

// schemaSaveRetries is how many times a board save is tried again after the
// settings tip moved under it without replacing the version it started from.
const schemaSaveRetries = 3

// staleSchemaSave refuses a save composed from a version that is no longer
// its type's newest.
func staleSchemaSave(relicType, expected string, newest core.RelicSchemaVersion) error {
	if newest.ID == "" {
		return core.Errorf(core.CategoryStaleWrite,
			"type %s has no schema, so this text cannot have been started from %s; nothing was saved", relicType, expected)
	}
	return core.Errorf(core.CategoryStaleWrite,
		"the schema for %s is now %s, which this text was not started from; nothing was saved, so open the newest version and make the change again",
		relicType, newest.Name())
}

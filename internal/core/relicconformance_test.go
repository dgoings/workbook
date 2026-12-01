package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// memorySchemaStore is a RelicSchemaStore over a testSchemaSet. hidden holds
// versions this clone's listing does not show yet, and corrupt holds versions
// whose stored document cannot be read.
type memorySchemaStore struct {
	set     *testSchemaSet
	order   []RelicSchemaVersion
	hidden  map[string]bool
	corrupt map[string]bool
	reads   int
}

func newMemorySchemaStore() *memorySchemaStore {
	return &memorySchemaStore{set: newTestSchemaSet(), hidden: map[string]bool{}, corrupt: map[string]bool{}}
}

func (s *memorySchemaStore) put(t *testing.T, relicType, source string) RelicSchemaVersion {
	t.Helper()
	version, _, _ := s.set.put(t, relicType, source)
	s.order = append(s.order, version)
	return version
}

func (s *memorySchemaStore) RelicSchemaListing(context.Context, ProjectConfig) (RelicSchemaListing, error) {
	listing := RelicSchemaListing{}
	for _, version := range s.order {
		if !s.hidden[version.ID] {
			listing.Versions = append(listing.Versions, version)
		}
	}
	return listing, nil
}

func (s *memorySchemaStore) ReadRelicSchema(_ context.Context, _ ProjectConfig, version RelicSchemaVersion) (RelicSchemaDocument, *RelicSchema, error) {
	s.reads++
	if s.corrupt[version.ID] {
		return RelicSchemaDocument{}, nil, corrupt("the schema for %s version %d cannot be read", version.Type, version.Version)
	}
	schema, ok := s.set.byID[version.ID]
	if !ok {
		return RelicSchemaDocument{}, nil, corrupt("the schema for %s version %d is missing", version.Type, version.Version)
	}
	document, err := DecodeRelicSchemaDocument(s.set.stored[version.ID])
	return document, schema, err
}

// Schema versions the tests below save: spec 1 lets a relic have a status and
// an owner and asks a section for a heading; spec 2 also requires the status;
// plan 1 accepts anything.
const (
	specSchemaV1 = `{"properties":{"type":"object","properties":{"status":{"enum":["draft","approved"]},"owner":{"type":"string"}}},` +
		`"parts":{"section":{"fields":{"type":"object","required":["heading"],"properties":{"heading":{"type":"string"}}}},"note":{}}}`
	specSchemaV2 = `{"properties":{"type":"object","required":["status"],"properties":{"status":{"enum":["draft","approved"]},"owner":{"type":"string"}}},` +
		`"parts":{"section":{"fields":{"type":"object","required":["heading"],"properties":{"heading":{"type":"string"}}}},"note":{}}}`
	planSchemaV1 = `{}`
)

type schemaTestVersions struct{ spec1, spec2, plan1 RelicSchemaVersion }

func newSchemaTestService(t *testing.T) (*memoryRelicStore, *memorySchemaStore, RelicService, schemaTestVersions) {
	t.Helper()
	schemas := newMemorySchemaStore()
	versions := schemaTestVersions{
		spec1: schemas.put(t, "spec", specSchemaV1),
		spec2: schemas.put(t, "spec", specSchemaV2),
		plan1: schemas.put(t, "plan", planSchemaV1),
	}
	store := newMemoryRelicStore()
	service := newRelicTestService(store, relicServiceIDs(1, 200))
	service.Schemas = schemas
	return store, schemas, service, versions
}

// putRelicNaming stores a relic of the type, naming the schema version, with
// one section part per ID and no fields: each section lacks its heading. A
// relic naming a built-in declares the generation the name needs.
func putRelicNaming(t *testing.T, store *memoryRelicStore, number int, relicType, schema string, partIDs ...string) RelicSnapshot {
	t.Helper()
	snapshot := relicSnapshotForTest(t, number, relicType, partIDs, false, false)
	snapshot.Record.State.Relic.Schema = schema
	snapshot.Record.State.MinReader = max(snapshot.Record.State.MinReader, relicSchemaMinReader(schema))
	store.put(snapshot)
	return snapshot
}

func lastWrittenPack(t *testing.T, store *memoryRelicStore) RelicOperationPack {
	t.Helper()
	if len(store.writes) == 0 {
		t.Fatal("nothing was written")
	}
	return store.writes[len(store.writes)-1].pack
}

func TestCreateNamesTheNewestVersionAndChecksTheWhole(t *testing.T) {
	store, _, service, versions := newSchemaTestService(t)
	ctx := context.Background()

	_, err := service.Create(ctx, RelicCreateInput{Title: "Archive", Type: "spec"})
	requireRelicCategory(t, "a create missing a required property", err, CategoryValidation)
	if want := `relic does not fit schema spec version 2: property "status": ` + missingRequiredMessage(t) + ` (required)`; err.Error() != want {
		t.Fatalf("refusal = %q, want %q", err, want)
	}
	_, err = service.Create(ctx, RelicCreateInput{Title: "Archive", Type: "spec",
		Properties: map[string]json.RawMessage{"status": relicRawString("draft")},
		Parts:      []RelicPartInput{{Type: "note"}, {Type: "section"}}})
	requireRelicCategory(t, "a create whose second part lacks a field", err, CategoryValidation,
		"relic does not fit schema spec version 2: part 2 (section)", "(required)")
	_, err = service.Create(ctx, RelicCreateInput{Title: "Archive", Type: "spec",
		Properties: map[string]json.RawMessage{"status": relicRawString("draft")},
		Parts:      []RelicPartInput{{Type: "decision"}}})
	requireRelicCategory(t, "a create with a part type the schema leaves out", err, CategoryValidation,
		"part 1 (decision): the schema allows no part of this type (parts)")
	requireRelicWrites(t, "refused creates", store, 0)

	created, err := service.Create(ctx, RelicCreateInput{Title: "Archive", Type: "spec",
		Properties: map[string]json.RawMessage{"status": relicRawString("draft")},
		Parts:      []RelicPartInput{{Type: "section", Fields: map[string]json.RawMessage{"heading": relicRawString("Goals")}}}})
	if err != nil {
		t.Fatalf("Create(fits): %v", err)
	}
	if got := lastWrittenPack(t, store).Operations[0].Relic.Schema; got != versions.spec2.ID {
		t.Errorf("relic.create schema = %q, want spec version 2 %s", got, versions.spec2.ID)
	}
	if ref := created.Relic.Schema; ref == nil || *ref != (RelicSchemaRef{Type: "spec", ID: versions.spec2.ID, Version: 2}) {
		t.Errorf("created relic names %+v, want spec version 2", ref)
	}
}

// missingRequiredMessage is the message the schema checker gives for a
// required property that is absent, read from the checker itself so this test
// pins the refusal's frame and not the checker's own wording.
func missingRequiredMessage(t *testing.T) string {
	t.Helper()
	problem := mustCompileSchema(t, "spec", specSchemaV2).CheckRelic(RelicData{Properties: map[string]json.RawMessage{}}, nil, nil)
	if problem == nil || problem.Where != `property "status"` || problem.Keyword != "required" {
		t.Fatalf("CheckRelic(no status) = %+v", problem)
	}
	return problem.Message
}

func TestCreateUnderAnOpenTypeIsUnchecked(t *testing.T) {
	store, _, service, _ := newSchemaTestService(t)
	input := relicCreateInputForTest()
	input.Type = "note"
	created, err := service.Create(context.Background(), input)
	if err != nil {
		t.Fatalf("Create(open type): %v", err)
	}
	if created.Relic.Schema != nil || lastWrittenPack(t, store).Operations[0].Relic.Schema != "" {
		t.Errorf("an open type's relic names %+v", created.Relic.Schema)
	}
	encoded, _ := json.Marshal(created.Relic)
	if !strings.Contains(string(encoded), `"schema":null`) {
		t.Errorf("summary = %s, want \"schema\":null", encoded)
	}
}

func TestUpdateChecksOnlyThePieceSaved(t *testing.T) {
	store, _, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	p1, p2 := relicTestID(11), relicTestID(12)
	relic := putRelicNaming(t, store, 1, "spec", versions.spec2.ID, p1, p2)
	relicID := relic.Record.State.RelicID

	if _, err := service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditSetProperty, Name: "status", Value: relicRawString("draft")}}); err != nil {
		t.Fatalf("setting a valid property on a relic that breaks a rule elsewhere: %v", err)
	}
	_, err := service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditSetProperty, Name: "status", Value: relicRawString("wip")}})
	requireRelicCategory(t, "a property outside its enum", err, CategoryValidation,
		`relic does not fit schema spec version 2: property "status": `, "(enum)")
	_, err = service.Update(ctx, relicID, []RelicEdit{
		{Kind: RelicEditTitle, Title: "Renamed"},
		{Kind: RelicEditPart, Part: p1, Fields: []RelicFieldEdit{{Name: "other", Value: json.RawMessage(`1`)}}},
	})
	requireRelicCategory(t, "editing the broken part without fixing it", err, CategoryValidation,
		"relic does not fit schema spec version 2: part "+p1+" (section)", "(required)")
	_, err = service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditClearProperty, Name: "status"}})
	requireRelicCategory(t, "clearing a required property", err, CategoryValidation,
		`relic does not fit schema spec version 2: property "status": the property is required (required)`)
	_, err = service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditAddPart, PartType: "section"}})
	requireRelicCategory(t, "adding a part that lacks a field", err, CategoryValidation, "(section)", "(required)")
	requireRelicWrites(t, "refused updates", store, 1)

	if _, err := service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditMovePart, Part: p1, After: p2}}); err != nil {
		t.Fatalf("moving the broken part: %v", err)
	}
	if _, err := service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditRemovePart, Part: p1}}); err != nil {
		t.Fatalf("removing the broken part: %v", err)
	}
	_, err = service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditRestorePart, Part: p1}})
	requireRelicCategory(t, "restoring the broken part", err, CategoryValidation, "part "+p1+" (section)")
	if _, err := service.Update(ctx, relicID, []RelicEdit{
		{Kind: RelicEditPart, Part: p2, Fields: []RelicFieldEdit{{Name: "heading", Value: relicRawString("Goals")}}},
	}); err != nil {
		t.Fatalf("fixing the other part: %v", err)
	}
}

func TestUpdateIsCheckedUnderTheNamedVersion(t *testing.T) {
	store, _, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	onOne := putRelicNaming(t, store, 1, "spec", versions.spec1.ID)
	onTwo := putRelicNaming(t, store, 2, "spec", versions.spec2.ID)
	for _, relic := range []RelicSnapshot{onOne, onTwo} {
		if _, err := service.Update(ctx, relic.Record.State.RelicID, []RelicEdit{
			{Kind: RelicEditSetProperty, Name: "status", Value: relicRawString("draft")},
		}); err != nil {
			t.Fatalf("setting the status: %v", err)
		}
	}
	if _, err := service.Update(ctx, onOne.Record.State.RelicID, []RelicEdit{{Kind: RelicEditClearProperty, Name: "status"}}); err != nil {
		t.Errorf("a relic on version 1 cannot clear a property only version 2 requires: %v", err)
	}
	_, err := service.Update(ctx, onTwo.Record.State.RelicID, []RelicEdit{{Kind: RelicEditClearProperty, Name: "status"}})
	requireRelicCategory(t, "a relic on version 2 clearing its status", err, CategoryValidation, "spec version 2", "(required)")
}

func TestUpdateOfAnUnknownVersionIsRefused(t *testing.T) {
	store, schemas, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	schemas.hidden[versions.spec2.ID] = true
	relic := putRelicNaming(t, store, 1, "spec", versions.spec2.ID)
	relicID := relic.Record.State.RelicID

	_, err := service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditTitle, Title: "Renamed"}})
	requireRelicCategory(t, "updating a relic naming an unsynced version", err, CategoryStaleWrite)
	if want := "relic " + relicID + " names a schema version for spec this clone has not synced; run `workbook sync` and try again"; err.Error() != want {
		t.Fatalf("refusal = %q, want %q", err, want)
	}

	shown, err := service.Show(ctx, relicID, RelicShowOptions{})
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if shown.RelicConformance.State != RelicConformanceUnknownSchema || shown.Schema == nil || shown.Schema.Version != 0 || shown.Schema.ID != versions.spec2.ID {
		t.Errorf("shown schema %+v, conformance %+v; want an unknown version", shown.Schema, shown.RelicConformance)
	}

	if _, err := service.Delete(ctx, relicID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := service.Restore(ctx, relicID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	migrated, err := service.Migrate(ctx, relicID, "1")
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if ref := migrated.Relic.Schema; ref == nil || ref.ID != versions.spec1.ID || ref.Version != 1 {
		t.Errorf("migrated relic names %+v, want spec version 1", ref)
	}
	if _, err := service.Update(ctx, relicID, []RelicEdit{{Kind: RelicEditTitle, Title: "Renamed"}}); err != nil {
		t.Errorf("updating after the migration: %v", err)
	}
}

func TestCreateFromFileSchemaMember(t *testing.T) {
	store, _, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	document := func(schema string) RelicCreateInput {
		t.Helper()
		decoded, err := DecodeRelicDocument([]byte(`{"format":"workbook.relic","version":1,"title":"Archive","type":"spec",` +
			`"schema":` + schema + `,"properties":{"status":"draft"},"parts":[],"links":[]}`))
		if err != nil {
			t.Fatalf("DecodeRelicDocument(%s): %v", schema, err)
		}
		input, err := RelicCreateInputFromDocument(decoded)
		if err != nil {
			t.Fatalf("RelicCreateInputFromDocument(%s): %v", schema, err)
		}
		return input
	}
	ref := func(version RelicSchemaVersion) string {
		return fmt.Sprintf(`{"type":%q,"id":%q,"version":%d}`, version.Type, version.ID, version.Version)
	}

	for label, test := range map[string]struct {
		schema string
		want   RelicSchemaVersion
	}{
		"null":              {"null", versions.spec2},
		"a known older one": {ref(versions.spec1), versions.spec1},
		"the newest by ID":  {`{"type":"spec","id":"` + versions.spec2.ID + `"}`, versions.spec2},
	} {
		created, err := service.Create(ctx, document(test.schema))
		if err != nil {
			t.Fatalf("%s: Create: %v", label, err)
		}
		if got := created.Relic.Schema; got == nil || got.ID != test.want.ID || got.Version != test.want.Version {
			t.Errorf("%s: created relic names %+v, want %+v", label, got, test.want)
		}
	}
	writes := len(store.writes)
	_, err := service.Create(ctx, document(`{"type":"spec","id":"`+relicTestID(999)+`"}`))
	requireRelicCategory(t, "an unknown version", err, CategoryStaleWrite,
		"the document names schema version "+relicTestID(999), "workbook sync")
	_, err = service.Create(ctx, document(ref(versions.plan1)))
	requireRelicCategory(t, "another type's version", err, CategoryValidation, versions.plan1.ID, "plan")
	requireRelicWrites(t, "refused creates", store, writes)

	decoded, err := DecodeRelicDocument([]byte(`{"format":"workbook.relic","version":1,"title":"A","type":"spec",` +
		`"schema":{"type":"spec","id":"spec"},"properties":{},"parts":[],"links":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = RelicCreateInputFromDocument(decoded)
	requireRelicCategory(t, "a schema ID that is not an ID", err, CategoryValidation, "schema")
}

func TestJudgeRelicStates(t *testing.T) {
	schemas := newMemorySchemaStore()
	spec := schemas.put(t, "spec", specSchemaV2)
	broken := schemas.put(t, "spec", specSchemaV1)
	schemas.corrupt[broken.ID] = true
	listing, _ := schemas.RelicSchemaListing(context.Background(), ProjectConfig{})
	load := func(version RelicSchemaVersion) (*RelicSchema, error) {
		_, schema, err := schemas.ReadRelicSchema(context.Background(), ProjectConfig{}, version)
		return schema, err
	}
	part := RelicPart{ID: relicTestID(11), Type: "section", Position: "1/1"}
	relic := func(schema string, properties map[string]json.RawMessage, parts ...RelicPart) RelicData {
		if properties == nil {
			properties = map[string]json.RawMessage{}
		}
		return RelicData{Type: "spec", Schema: schema, Properties: properties, Parts: append([]RelicPart{}, parts...)}
	}
	heading := map[string]map[string]json.RawMessage{part.ID: {"heading": relicRawString("Goals")}}
	draft := map[string]json.RawMessage{"status": relicRawString("draft")}
	removed := part
	removed.Removed = true
	stub := func(deleted bool) RelicData {
		data := relic(spec.ID, nil)
		data.Deleted = deleted
		data.Compacted = &RelicCompaction{RunID: "run", Boundary: RelicBoundaryDeleted}
		return data
	}

	for label, test := range map[string]struct {
		relic  RelicData
		fields map[string]map[string]json.RawMessage
		want   RelicConformance
	}{
		"open":                         {relic("", nil, part), nil, RelicConformance{State: RelicConformanceOpen}},
		"conforms":                     {relic(spec.ID, draft, part), heading, RelicConformance{State: RelicConformanceConforms}},
		"a removed part is not judged": {relic(spec.ID, draft, removed), nil, RelicConformance{State: RelicConformanceConforms}},
		"properties are judged first": {relic(spec.ID, nil, part), nil, RelicConformance{State: RelicConformanceNotConforming,
			Problem: `property "status": ` + missingRequiredMessage(t) + ` (required)`}},
		"then parts": {relic(spec.ID, draft, part), nil, RelicConformance{State: RelicConformanceNotConforming}},
		"unknown":    {relic(relicTestID(999), nil, part), nil, RelicConformance{State: RelicConformanceUnknownSchema}},
		"a deleted relic's compaction stub is not judged": {stub(true), nil, RelicConformance{State: RelicConformanceConforms}},
		"a restored stub is judged": {stub(false), nil, RelicConformance{State: RelicConformanceNotConforming,
			Problem: `property "status": ` + missingRequiredMessage(t) + ` (required)`}},
		"a corrupt blob": {relic(broken.ID, nil, part), nil, RelicConformance{State: RelicConformanceUnknownSchema}},
	} {
		got, err := JudgeRelic(test.relic, test.fields, nil, listing, load)
		if err != nil {
			t.Fatalf("%s: JudgeRelic: %v", label, err)
		}
		if label == "then parts" {
			if got.State != RelicConformanceNotConforming || !strings.HasPrefix(got.Problem, "part "+part.ID+" (section)") {
				t.Errorf("%s: JudgeRelic = %+v", label, got)
			}
			continue
		}
		if got != test.want {
			t.Errorf("%s: JudgeRelic = %+v, want %+v", label, got, test.want)
		}
	}

	failing := func(RelicSchemaVersion) (*RelicSchema, error) {
		return nil, Errorf(CategoryOperational, "git is not answering")
	}
	if _, err := JudgeRelic(relic(spec.ID, draft), nil, nil, listing, failing); CategoryOf(err) != CategoryOperational {
		t.Errorf("JudgeRelic with a failing store = %v, want the store's error", err)
	}

	for label, conformance := range map[string]RelicConformance{
		`"conformance":"open"}`:                               {State: RelicConformanceOpen},
		`"conformance":"not-conforming","schemaProblem":"x"}`: {State: RelicConformanceNotConforming, Problem: "x"},
	} {
		if encoded, _ := json.Marshal(conformance); string(encoded) != "{"+label {
			t.Errorf("conformance encodes as %s, want {%s", encoded, label)
		}
	}
}

// summaryJSON is a summary's JSON object, for tests that pin which members
// it carries.
func summaryJSON(t *testing.T, summary RelicSummary) string {
	t.Helper()
	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// A summary carries a conformance state only where the whole relic was just
// judged: list, and the results of create and migrate, whose check has just
// run. An update, delete or restore judges no whole relic, so its result
// leaves the member out; an empty state is never written.
func TestRelicSummariesCarryConformanceOnlyWhereJudged(t *testing.T) {
	store, _, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	draft := map[string]json.RawMessage{"status": relicRawString("draft")}

	created, err := service.Create(ctx, RelicCreateInput{Title: "Spec", Type: "spec", Properties: draft})
	if err != nil {
		t.Fatalf("Create(spec): %v", err)
	}
	spec := summaryJSON(t, created.Relic)
	if want := `"schema":{"type":"spec","id":"` + versions.spec2.ID + `","version":2},"conformance":"conforms","author":`; !strings.Contains(spec, want) {
		t.Errorf("create result = %s, want %s", spec, want)
	}
	opened, err := service.Create(ctx, RelicCreateInput{Title: "Note", Type: "note"})
	if err != nil {
		t.Fatalf("Create(note): %v", err)
	}
	if note := summaryJSON(t, opened.Relic); !strings.Contains(note, `"schema":null,"conformance":"open","author":`) {
		t.Errorf("open create result = %s, want conformance open", note)
	}

	specID := created.Relic.ID
	for _, step := range []struct {
		label string
		run   func() (RelicMutationResult, error)
	}{
		{"update", func() (RelicMutationResult, error) {
			return service.Update(ctx, specID, []RelicEdit{{Kind: RelicEditTitle, Title: "Renamed"}})
		}},
		{"unchanged update", func() (RelicMutationResult, error) {
			return service.Update(ctx, specID, []RelicEdit{{Kind: RelicEditTitle, Title: "Renamed"}})
		}},
		{"delete", func() (RelicMutationResult, error) { return service.Delete(ctx, specID) }},
		{"restore", func() (RelicMutationResult, error) { return service.Restore(ctx, specID) }},
	} {
		label := step.label
		result, err := step.run()
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got := summaryJSON(t, result.Relic); strings.Contains(got, `"conformance"`) || strings.Contains(got, `"schemaProblem"`) ||
			!strings.Contains(got, `"version":2},"author":`) {
			t.Errorf("%s result = %s, want no conformance member and the schema then the author", label, got)
		}
	}

	migrated, err := service.Migrate(ctx, specID, "1")
	if err != nil || !migrated.Changed {
		t.Fatalf("Migrate(1) = %+v, %v", migrated, err)
	}
	if got := summaryJSON(t, migrated.Relic); !strings.Contains(got, `"version":1},"conformance":"conforms","author":`) {
		t.Errorf("migrate result = %s, want conforms", got)
	}
	unchanged, err := service.Migrate(ctx, specID, "1")
	if err != nil || unchanged.Changed {
		t.Fatalf("Migrate(1) again = %+v, %v", unchanged, err)
	}
	if got := summaryJSON(t, unchanged.Relic); !strings.Contains(got, `"conformance":"conforms"`) {
		t.Errorf("unchanged migrate result = %s, want conforms", got)
	}
	toOpen, err := service.Migrate(ctx, opened.Relic.ID, "memo")
	if err != nil {
		t.Fatalf("Migrate(memo): %v", err)
	}
	if got := summaryJSON(t, toOpen.Relic); !strings.Contains(got, `"schema":null,"conformance":"open"`) {
		t.Errorf("migrate to an open type = %s, want open", got)
	}

	// A relic two edits left not fitting, and one naming a version this clone
	// lacks, are listed with their states.
	broken := putRelicNaming(t, store, 3, "spec", versions.spec2.ID)
	unknown := putRelicNaming(t, store, 4, "spec", relicTestID(999))
	listed, err := service.List(ctx, RelicListFilter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	states := map[string]RelicConformance{}
	for _, summary := range listed {
		if summary.RelicConformance == nil {
			t.Fatalf("listed %s with no conformance: %s", summary.ID, summaryJSON(t, summary))
		}
		states[summary.ID] = *summary.RelicConformance
	}
	want := map[string]RelicConformance{
		specID:                       {State: RelicConformanceConforms},
		opened.Relic.ID:              {State: RelicConformanceOpen},
		broken.Record.State.RelicID:  {State: RelicConformanceNotConforming, Problem: `property "status": ` + missingRequiredMessage(t) + ` (required)`},
		unknown.Record.State.RelicID: {State: RelicConformanceUnknownSchema},
	}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Errorf("listed states = %+v, want %+v", states, want)
	}
	for _, summary := range listed {
		if summary.ID == broken.Record.State.RelicID {
			if got := summaryJSON(t, summary); !strings.Contains(got, `"conformance":"not-conforming","schemaProblem":"property \"status\": `) {
				t.Errorf("listed broken relic = %s", got)
			}
		}
	}
}

// LinkedTo numbers the version a linked relic names from the listing, as list
// does, without reading any schema, and keeps the conformance the index
// stored; a relic the index stored no judgment for is judged as list judges.
func TestLinkedToNumbersTheSchemaVersion(t *testing.T) {
	store, schemas, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	judged := putRelicNaming(t, store, 1, "spec", versions.spec1.ID).Record.State.RelicID
	unjudged := putRelicNaming(t, store, 2, "spec", versions.spec2.ID).Record.State.RelicID
	link := func(relicID string, number int, conformance *RelicConformance) RelicLinkSource {
		schema := versions.spec1.ID
		if relicID == unjudged {
			schema = versions.spec2.ID
		}
		return RelicLinkSource{
			Relic: RelicSummary{ID: relicID, Title: "Plan", Type: "spec", Schema: &RelicSchemaRef{Type: "spec", ID: schema},
				RelicConformance: conformance},
			Link: RelicLink{ID: relicTestID(number), To: RelicLinkTarget{Task: linkTestTaskID(1)}, Rel: "relates-to"},
		}
	}
	service.Links = &fixedRelicLinkIndex{lookup: RelicLinkLookup{Sources: []RelicLinkSource{
		link(judged, 20, &RelicConformance{State: RelicConformanceConforms}),
		link(unjudged, 21, nil),
	}}}
	reads := schemas.reads
	summaries, _, err := service.LinkedToTask(ctx, linkTestTaskID(1), RelicListFilter{})
	if err != nil || len(summaries) != 2 {
		t.Fatalf("LinkedToTask = %+v, %v", summaries, err)
	}
	if ref := summaries[0].Schema; ref == nil || *ref != (RelicSchemaRef{Type: "spec", ID: versions.spec1.ID, Version: 1}) {
		t.Errorf("linked relic names %+v, want spec version 1", ref)
	}
	if got := summaryJSON(t, summaries[0]); !strings.Contains(got, `"version":1},"conformance":"conforms","behind":true,"author":`) {
		t.Errorf("linked relic = %s", got)
	}
	if schemas.reads != reads+1 {
		t.Errorf("LinkedToTask read %d schema documents, want one, for the relic with no stored judgment", schemas.reads-reads)
	}
	if got := summaries[1].RelicConformance; got == nil || got.State != RelicConformanceNotConforming || summaries[1].Behind {
		t.Errorf("unjudged linked relic = %+v, behind %t; want it judged not conforming", got, summaries[1].Behind)
	}
	behind, _, err := service.LinkedToTask(ctx, linkTestTaskID(1), RelicListFilter{Behind: true})
	if err != nil || len(behind) != 1 || behind[0].ID != judged {
		t.Fatalf("LinkedToTask(behind) = %+v, %v; want the relic on version 1", behind, err)
	}

	// Workbook show of a task has no schema store: nothing is judged.
	service.Schemas = nil
	shown, _, err := service.LinkedToTask(ctx, linkTestTaskID(1), RelicListFilter{})
	if err != nil || len(shown) != 2 || shown[0].RelicConformance != nil || shown[1].RelicConformance != nil {
		t.Fatalf("LinkedToTask with no schema store = %+v, %v", shown, err)
	}
}

// List keeps the judgment a snapshot carries from the index when it agrees
// with the listing, judges again when it does not, and keeps only the relics
// behind their type's newest version when asked.
func TestListUsesTheIndexJudgmentThatAgreesWithTheListing(t *testing.T) {
	store, schemas, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	stored := putRelicNaming(t, store, 1, "spec", versions.spec1.ID)
	stored.Conformance = &RelicConformance{State: RelicConformanceNotConforming, Problem: "as the index stored it"}
	store.put(stored)
	stale := putRelicNaming(t, store, 2, "spec", versions.spec2.ID)
	stale.Conformance = &RelicConformance{State: RelicConformanceUnknownSchema}
	store.put(stale)
	none := putRelicNaming(t, store, 3, "spec", "")
	open := putRelicNaming(t, store, 4, "note", "")
	unknown := putRelicNaming(t, store, 5, "spec", relicTestID(999))
	schemas.reads = 0

	listed, err := service.List(ctx, RelicListFilter{})
	if err != nil || len(listed) != 5 {
		t.Fatalf("List = %+v, %v", listed, err)
	}
	if got := *listed[0].RelicConformance; got != *stored.Conformance {
		t.Errorf("relic with an agreeing stored judgment = %+v, want it kept", got)
	}
	if got := *listed[1].RelicConformance; got.State != RelicConformanceNotConforming {
		t.Errorf("relic stored unknown under a listed version = %+v, want it judged again", got)
	}
	if schemas.reads != 1 {
		t.Errorf("List read %d schemas, want one for the relic judged again", schemas.reads)
	}
	behind, err := service.List(ctx, RelicListFilter{Behind: true})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, summary := range behind {
		if !summary.Behind {
			t.Errorf("behind list holds %s not behind", summary.ID)
		}
		ids = append(ids, summary.ID)
	}
	want := []string{stored.Record.State.RelicID, none.Record.State.RelicID}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Errorf("behind = %v, want %v (not %s or %s)", ids, want, open.Record.State.RelicID, unknown.Record.State.RelicID)
	}
	if summaryJSON(t, listed[2]) == "" || !strings.Contains(summaryJSON(t, listed[1]), `"schemaProblem"`) ||
		strings.Contains(summaryJSON(t, listed[1]), `"behind"`) {
		t.Errorf("listed = %s", summaryJSON(t, listed[1]))
	}
}

// A deleted relic's compaction stub is not judged, even when the index stored
// a not-conforming judgment for it before this rule.
func TestListDoesNotJudgeADeletedRelicsCompactionStub(t *testing.T) {
	store, _, service, versions := newSchemaTestService(t)
	ctx := context.Background()
	snapshot := putRelicNaming(t, store, 1, "spec", versions.spec2.ID)
	snapshot.Record.State.Relic.Deleted = true
	snapshot.Record.State.Relic.Compacted = &RelicCompaction{RunID: "run", Boundary: RelicBoundaryDeleted}
	snapshot.Conformance = &RelicConformance{State: RelicConformanceNotConforming, Problem: "as the index stored it"}
	store.put(snapshot)

	listed, err := service.List(ctx, RelicListFilter{IncludeDeleted: true})
	if err != nil || len(listed) != 1 {
		t.Fatalf("List = %+v, %v", listed, err)
	}
	if got := *listed[0].RelicConformance; got.State != RelicConformanceConforms || got.Problem != "" {
		t.Errorf("deleted stub listed as %+v, want conforms", got)
	}
}

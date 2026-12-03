package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// RelicReader is what the relic service reads relics through.
type RelicReader interface {
	ListRelicHeads(context.Context, ProjectConfig) ([]RelicHead, error)
	ReadRelicTips(context.Context, ProjectConfig, []RelicHead) ([]RelicSnapshot, error)
	GetRelic(context.Context, ProjectConfig, string) (RelicSnapshot, error)
	ReadRelicParts(context.Context, ProjectConfig, RelicSnapshot, []string, bool) (map[string]RelicPartContent, error)
}

// RelicWriter is what the relic service writes relics through.
type RelicWriter interface {
	WriteRelic(context.Context, ProjectConfig, *RelicSnapshot, RelicOperationPack, RelicRecord, map[string]RelicPartContent, string) (RelicSnapshot, error)
}

// RelicService creates, reads and changes relics. Keys, Now and Actor are read
// the way Service reads them: a zero Keys is the founding key, a nil Now is
// the clock, and an actor on the context wins over Actor.
type RelicService struct {
	Config ProjectConfig
	Keys   KeySet
	Reader RelicReader
	Writer RelicWriter
	// Tasks resolves the tasks links point at: the repository for a change,
	// the index for a read. Only link edits, and a show of a relic with links,
	// use it.
	Tasks TaskReader
	// Links answers which relics link to a task; only LinkedTo uses it.
	Links RelicLinkIndex
	// Schemas reads the project's relic schema versions. Nil leaves every
	// type open.
	Schemas RelicSchemaStore
	IDs     IDSource
	Now     func() time.Time
	Actor   string

	// HistoryReader serves relic history and diffs; only History and Diff
	// use it.
	HistoryReader RelicHistoryReader
}

// RelicSummary is one relic as relic list shows it. Parts counts live parts.
// RelicConformance is set only where the whole relic was judged: on list, and
// on the results of create and migrate, whose check has just run. Nil leaves
// the conformance members out.
type RelicSummary struct {
	ID     string          `json:"id"`
	Head   string          `json:"head"`
	Title  string          `json:"title"`
	Type   string          `json:"type"`
	Schema *RelicSchemaRef `json:"schema"`
	*RelicConformance
	// Behind is set only by list: the relic's type has a schema version newer
	// than the one the relic names, or the relic names none.
	Behind  bool   `json:"behind,omitempty"`
	Author  string `json:"author"`
	Retired bool   `json:"retired"`
	Deleted bool   `json:"deleted"`
	// Compacted says that the relic's history was replaced by a checkpoint,
	// or is null.
	Compacted *RelicCompaction `json:"compacted"`
	CreatedAt time.Time        `json:"createdAt"`
	UpdatedAt time.Time        `json:"updatedAt"`
	Parts     int              `json:"parts"`
	// LinkedBy is set only by LinkedTo: the relic's links to the task asked
	// about.
	LinkedBy []RelicLinkMatch `json:"linkedBy,omitempty"`
	// NewerWriter says that a newer Workbook wrote the relic's tip. It is
	// reported as a warning, not as a member.
	NewerWriter bool `json:"-"`
}

// RelicMutationResult is what a command that changes a relic reports. Parts
// holds the parts the command added or edited, in command order, without
// body text.
type RelicMutationResult struct {
	Relic RelicSummary        `json:"relic"`
	Parts []RelicDocumentPart `json:"parts"`
	// Links holds each link a relic update added, in the order added, so the
	// new link's ID can be read without a relic show. It is absent when the
	// command added none.
	Links    []RelicLink `json:"links,omitempty"`
	Changed  bool        `json:"changed"`
	Warnings []Warning   `json:"warnings,omitempty"`
}

// RelicBodyInput is a body to save: its format label and its exact bytes.
type RelicBodyInput struct {
	Format  string
	Content []byte
}

// RelicPartInput is a part to add. A nil Body adds a part without a body.
type RelicPartInput struct {
	Type   string
	Fields map[string]json.RawMessage
	Body   *RelicBodyInput
}

// RelicCreateInput is a relic to create, with its parts in order. Schema is
// the ID of the schema version to write it under; empty names the type's
// newest.
type RelicCreateInput struct {
	Title, Type string
	Schema      string
	Properties  map[string]json.RawMessage
	Parts       []RelicPartInput
}

// RelicListFilter narrows relic list. An empty Type matches every type.
// Deleted relics are left out unless IncludeDeleted and retired ones unless
// IncludeRetired, so a relic that is both needs both. Behind keeps only the
// relics behind their type's newest schema version.
type RelicListFilter struct {
	Type           string
	IncludeDeleted bool
	IncludeRetired bool
	Behind         bool
}

// RelicShowOptions says what relic show reads besides fields: bodies, and
// removed parts when no one part is addressed.
type RelicShowOptions struct{ Bodies, Removed bool }

func (s RelicService) keys() KeySet {
	if s.Keys.IsZero() {
		return FoundingKeySet(s.Config.Key)
	}
	return s.Keys
}

func (s RelicService) actorFor(ctx context.Context) string {
	if actor, asserted := ActorFrom(ctx); asserted {
		return actor
	}
	return s.Actor
}

// now is the instant a change is recorded at, in UTC whatever zone the clock
// answers in: a stored time is UTC, and a reader refuses any other.
func (s RelicService) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

// newID mints one canonical ULID that is not in seen, and adds it.
func (s RelicService) newID(seen map[string]struct{}) (string, error) {
	if s.IDs == nil {
		return "", Errorf(CategoryOperational, "ID source is required")
	}
	id, err := s.IDs.New()
	if err != nil {
		return "", Wrap(CategoryOperational, "cannot generate ID", err)
	}
	if err := validateGeneratedULID(id); err != nil {
		return "", err
	}
	if _, exists := seen[id]; exists {
		return "", Errorf(CategoryValidation, "ID source returned duplicate ULID %q", id)
	}
	seen[id] = struct{}{}
	return id, nil
}

// newIDs mints count distinct canonical ULIDs.
func (s RelicService) newIDs(count int) ([]string, error) {
	ids := make([]string, count)
	seen := make(map[string]struct{}, count)
	for index := range ids {
		id, err := s.newID(seen)
		if err != nil {
			return nil, err
		}
		ids[index] = id
	}
	return ids, nil
}

// ResolveRelicPrefix finds the one relic whose ID is idOrPrefix or starts
// with it, ignoring case.
func ResolveRelicPrefix(heads []RelicHead, idOrPrefix string) (RelicHead, error) {
	if strings.TrimSpace(idOrPrefix) == "" {
		return RelicHead{}, Errorf(CategoryValidation, "give a relic ID, or a prefix of one")
	}
	wanted := strings.ToUpper(idOrPrefix)
	var matches []RelicHead
	for _, head := range heads {
		id := strings.ToUpper(head.RelicID)
		if id == wanted {
			return head, nil
		}
		if strings.HasPrefix(id, wanted) {
			matches = append(matches, head)
		}
	}
	switch len(matches) {
	case 0:
		return RelicHead{}, Errorf(CategoryNotFound, "no relic matches %q", idOrPrefix)
	case 1:
		return matches[0], nil
	default:
		return RelicHead{}, Errorf(CategoryValidation,
			"relic prefix %q matches %d relics; use more characters", idOrPrefix, len(matches))
	}
}

// ResolvePartPrefix finds the one part, live or removed, whose ID is prefix or
// starts with it, ignoring case. Its messages call the relic "the relic"; the
// service's own lookups name it.
func ResolvePartPrefix(parts []RelicPart, prefix string) (RelicPart, error) {
	return resolvePartPrefix("the relic", parts, prefix)
}

func resolvePartPrefix(relic string, parts []RelicPart, prefix string) (RelicPart, error) {
	if strings.TrimSpace(prefix) == "" {
		return RelicPart{}, Errorf(CategoryValidation, "give a part ID, or a prefix of one")
	}
	wanted := strings.ToUpper(prefix)
	var matches []RelicPart
	for _, part := range parts {
		id := strings.ToUpper(part.ID)
		if id == wanted {
			return part, nil
		}
		if strings.HasPrefix(id, wanted) {
			matches = append(matches, part)
		}
	}
	switch len(matches) {
	case 0:
		return RelicPart{}, Errorf(CategoryNotFound, "no part of %s matches %q", relic, prefix)
	case 1:
		return matches[0], nil
	default:
		return RelicPart{}, Errorf(CategoryValidation,
			"part prefix %q matches %d parts of %s; use more characters", prefix, len(matches), relic)
	}
}

// canonicalRelicValue checks one property or field and returns its value in
// its stored form. kind is "property" or "field".
func canonicalRelicValue(kind, name string, value json.RawMessage) (json.RawMessage, error) {
	if err := ValidateRelicName(kind, name); err != nil {
		return nil, err
	}
	stored, err := CanonicalRelicValue(value)
	if err != nil {
		return nil, Errorf(CategoryValidation, "the %s %q: %s", kind, name, err.Error())
	}
	// One value over the limit for one value is never stored, whatever the
	// change does to the total.
	if err := checkRelicValueSize(kind, len(stored)); err != nil {
		return nil, Errorf(CategoryValidation, "the %s %q: %s", kind, name, err.Error())
	}
	return stored, nil
}

// canonicalRelicValues checks a properties or fields object and returns it
// with every value in its stored form. kind is "property" or "field".
func canonicalRelicValues(kind string, values map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	canonical := make(map[string]json.RawMessage, len(values))
	for name, value := range values {
		stored, err := canonicalRelicValue(kind, name, value)
		if err != nil {
			return nil, err
		}
		canonical[name] = stored
	}
	return canonical, nil
}

// checkRelicPropertiesGrowth refuses a change that leaves all of a relic's
// properties together over their limit and larger than they were. before is
// nil for a new relic, which grows from nothing.
//
// The limit is a total, so it is compared with the relic before the change
// and not with the limit alone, for the reason checkRelicGrowth gives: a relic
// may already be over it, because reading never checks a total, and only a
// change that makes it grow is refused. Clearing a property, or setting one to
// a value no larger, is written even then.
func checkRelicPropertiesGrowth(before, after map[string]json.RawMessage) error {
	encoded, err := json.Marshal(after)
	if err != nil {
		return Wrap(CategoryValidation, "the relic's properties cannot be encoded", err)
	}
	if len(encoded) <= MaxRelicPropertiesBytes {
		return nil
	}
	was := 0
	if before != nil {
		previous, err := json.Marshal(before)
		if err != nil {
			return Wrap(CategoryValidation, "the relic's properties cannot be encoded", err)
		}
		was = len(previous)
	}
	if len(encoded) <= was {
		return nil
	}
	return relicTotalSizeError("the relic's properties", len(encoded), was, MaxRelicPropertiesBytes)
}

// relicFieldsSize is the size of the fields.json that would store fields,
// which ends with a newline.
func relicFieldsSize(what string, fields map[string]json.RawMessage) (int, error) {
	measured, err := json.Marshal(NewRelicFields(fields))
	if err != nil {
		return 0, Wrap(CategoryValidation, fmt.Sprintf("the fields of %s cannot be encoded", what), err)
	}
	return len(measured) + 1, nil
}

// checkRelicFieldsGrowth refuses a change that leaves one part's fields
// together over their limit and larger than they were, as
// checkRelicPropertiesGrowth does for properties. what names the part, as in
// "part 3", and before is nil for a new part, which grows from nothing.
func checkRelicFieldsGrowth(what string, before, after map[string]json.RawMessage) error {
	size, err := relicFieldsSize(what, after)
	if err != nil || size <= MaxRelicPartFieldsBytes {
		return err
	}
	was := 0
	if before != nil {
		if was, err = relicFieldsSize(what, before); err != nil {
			return err
		}
	}
	if size <= was {
		return nil
	}
	return relicTotalSizeError("the fields of "+what, size, was, MaxRelicPartFieldsBytes)
}

// checkRelicBodyInput checks a body to save: its format label and its size.
// what names the part, as in "part 3".
func checkRelicBodyInput(what string, body RelicBodyInput) error {
	if err := ValidateRelicBodyFormat(body.Format); err != nil {
		return Errorf(CategoryValidation, "%s: %s", what, err.Error())
	}
	if size := len(body.Content); size > MaxRelicBodyBytes {
		return relicSizeError("the body of "+what, size, MaxRelicBodyBytes)
	}
	return nil
}

// relicCreatePart is one part of a create after its values are checked.
type relicCreatePart struct {
	input  RelicPartInput
	fields map[string]json.RawMessage
}

// checkRelicCreate checks every value a create stores, and the limits a create
// can pass, before anything is minted or written.
func checkRelicCreate(input RelicCreateInput) (string, map[string]json.RawMessage, []relicCreatePart, error) {
	title, err := ValidateRelicTitle(input.Title)
	if err != nil {
		return "", nil, nil, err
	}
	if err := ValidateRelicType(input.Type); err != nil {
		return "", nil, nil, err
	}
	properties, err := canonicalRelicValues("property", input.Properties)
	if err != nil {
		return "", nil, nil, err
	}
	if err := checkRelicPropertiesGrowth(nil, properties); err != nil {
		return "", nil, nil, err
	}

	// A new relic starts from nothing, so every part it has is one it adds.
	created := relicPartTotals{live: len(input.Parts), all: len(input.Parts)}
	parts := make([]relicCreatePart, len(input.Parts))
	for index, part := range input.Parts {
		what := fmt.Sprintf("part %d", index+1)
		if err := ValidateRelicPartType(part.Type); err != nil {
			return "", nil, nil, Errorf(CategoryValidation, "%s: %s", what, err.Error())
		}
		fields, err := canonicalRelicValues("field", part.Fields)
		if err != nil {
			return "", nil, nil, Errorf(CategoryValidation, "%s: %s", what, err.Error())
		}
		if err := checkRelicFieldsGrowth(what, nil, fields); err != nil {
			return "", nil, nil, err
		}
		if part.Body != nil {
			if err := checkRelicBodyInput(what, *part.Body); err != nil {
				return "", nil, nil, err
			}
			created.liveBodyBytes += int64(len(part.Body.Content))
		}
		parts[index] = relicCreatePart{input: part, fields: fields}
	}
	if err := checkRelicGrowth(relicPartTotals{}, created); err != nil {
		return "", nil, nil, err
	}
	return title, properties, parts, nil
}

// Create writes a new relic as one commit: relic.create, a property.set per
// property in name order, and a part.add per part in input order at positions
// 1/1, 2/1, and so on. Every value is checked before anything is written.
func (s RelicService) Create(ctx context.Context, input RelicCreateInput) (RelicMutationResult, error) {
	title, properties, parts, err := checkRelicCreate(input)
	if err != nil {
		return RelicMutationResult{}, err
	}
	listing, version, schema, err := s.schemaForCreate(ctx, input.Type, input.Schema)
	if err != nil {
		return RelicMutationResult{}, err
	}
	if schema != nil {
		if problem := checkRelicCreateSchema(schema, properties, parts); problem != nil {
			return RelicMutationResult{}, RelicSchemaRefusal(version, *problem)
		}
	}
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Strings(names)

	ids, err := s.newIDs(3 + len(names) + len(parts))
	if err != nil {
		return RelicMutationResult{}, err
	}
	relicID := NewRelicID(s.keys().Current(), ids[0])
	generation, operationIDs := ids[1], ids[2:]
	now := s.now()

	operations := make([]RelicOperation, 0, len(operationIDs))
	operations = append(operations, RelicOperation{
		ID:    operationIDs[0],
		Type:  RelicOperationCreate,
		Relic: &RelicCreateData{Title: title, Type: input.Type, Schema: version.ID, CreatedAt: now},
	})
	for index, name := range names {
		operations = append(operations, RelicOperation{
			ID: operationIDs[1+index], Type: RelicOperationPropertySet, Name: name, Value: properties[name],
		})
	}
	partIDs := operationIDs[1+len(names):]
	content := make(map[string]RelicPartContent, len(parts))
	for index, part := range parts {
		operation := RelicOperation{
			ID:       partIDs[index],
			Type:     RelicOperationPartAdd,
			PartType: part.input.Type,
			Position: fmt.Sprintf("%d/1", index+1),
		}
		partContent := RelicPartContent{Fields: part.fields}
		if body := part.input.Body; body != nil {
			operation.Body = &RelicBodyChange{Format: body.Format, Bytes: int64(len(body.Content))}
			partContent.Body, partContent.HasBody = body.Content, true
		}
		operations = append(operations, operation)
		content[operation.ID] = partContent
	}

	pack := NewRelicOperationPack(s.Config.ProjectID, relicID, generation, s.actorFor(ctx), 1, now, operations)
	record, err := ApplyRelic(nil, pack)
	if err != nil {
		return RelicMutationResult{}, err
	}
	written, err := s.Writer.WriteRelic(ctx, s.Config, nil, pack, record, content, "create relic "+relicID)
	if err != nil {
		return RelicMutationResult{}, err
	}

	result := RelicMutationResult{
		Relic:   relicSummaryUnder(written, listing),
		Parts:   make([]RelicDocumentPart, 0, len(partIDs)),
		Changed: true,
	}
	result.Relic.RelicConformance = judgedAs(schema != nil)
	for index, partID := range partIDs {
		part, _ := written.Record.State.Relic.Part(partID)
		result.Parts = append(result.Parts, newRelicDocumentPart(part, RelicPartContent{Fields: parts[index].fields}))
	}
	return result, nil
}

// List returns relic summaries in relic ID order, which is creation order. It
// reads each relic's tip without checking it against its parent, and judges
// each listed relic against the version it names: from the local index when
// the snapshot carries its judgment, and otherwise from Git.
func (s RelicService) List(ctx context.Context, filter RelicListFilter) ([]RelicSummary, error) {
	heads, err := s.Reader.ListRelicHeads(ctx, s.Config)
	if err != nil {
		return nil, err
	}
	snapshots, err := s.Reader.ReadRelicTips(ctx, s.Config, heads)
	if err != nil {
		return nil, err
	}
	return s.listSnapshots(ctx, snapshots, filter)
}

// ListReadable is List that leaves out each relic whose tip the reader
// refuses, and returns those relics' IDs, in relic ID order, instead of
// failing. Whatever says nothing about one relic, such as a read that never
// reached Git or the caller's cancellation, still fails it.
func (s RelicService) ListReadable(ctx context.Context, filter RelicListFilter) ([]RelicSummary, []string, error) {
	heads, err := s.Reader.ListRelicHeads(ctx, s.Config)
	if err != nil {
		return nil, nil, err
	}
	snapshots, unread, err := s.readRelicTipsSkipping(ctx, heads)
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(unread)
	summaries, err := s.listSnapshots(ctx, snapshots, filter)
	if err != nil {
		return nil, nil, err
	}
	return summaries, unread, nil
}

// readRelicTipsSkipping reads heads in one batch and, when the reader refuses
// a relic, halves the batch until each refused relic is alone, so the healthy
// ones are read in a few batches however many relics there are.
func (s RelicService) readRelicTipsSkipping(ctx context.Context, heads []RelicHead) ([]RelicSnapshot, []string, error) {
	snapshots, err := s.Reader.ReadRelicTips(ctx, s.Config, heads)
	if err == nil {
		return snapshots, nil, nil
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if !RelicReadRefused(err) {
		return nil, nil, err
	}
	if len(heads) == 1 {
		return nil, []string{heads[0].RelicID}, nil
	}
	middle := len(heads) / 2
	left, leftUnread, err := s.readRelicTipsSkipping(ctx, heads[:middle])
	if err != nil {
		return nil, nil, err
	}
	right, rightUnread, err := s.readRelicTipsSkipping(ctx, heads[middle:])
	if err != nil {
		return nil, nil, err
	}
	return append(left, right...), append(leftUnread, rightUnread...), nil
}

// RelicReadRefused reports whether a failed relic read is a verdict on the
// relic read, rather than a read that never reached it: any category but an
// operational failure, a stale write, or none.
func RelicReadRefused(err error) bool {
	switch CategoryOf(err) {
	case "", CategoryOperational, CategoryStaleWrite:
		return false
	}
	return true
}

// listSnapshots is List over tips already read.
func (s RelicService) listSnapshots(ctx context.Context, snapshots []RelicSnapshot, filter RelicListFilter) ([]RelicSummary, error) {
	listing, err := s.schemaListing(ctx)
	if err != nil {
		return nil, err
	}
	summaries := make([]RelicSummary, 0, len(snapshots))
	for _, snapshot := range snapshots {
		relic := snapshot.Record.State.Relic
		if relic.Deleted && !filter.IncludeDeleted || relic.Retired && !filter.IncludeRetired {
			continue
		}
		if filter.Type != "" && relic.Type != filter.Type {
			continue
		}
		behind := RelicBehind(relic, listing)
		if filter.Behind && !behind {
			continue
		}
		summary := relicSummaryUnder(snapshot, listing)
		summary.Behind = behind
		conformance, err := s.listedConformance(ctx, snapshot, listing)
		if err != nil {
			return nil, err
		}
		summary.RelicConformance = &conformance
		summaries = append(summaries, summary)
	}
	sort.Slice(summaries, func(i, j int) bool { return summaries[i].ID < summaries[j].ID })
	return summaries, nil
}

// Show returns a relic addressed as <relic> or <relic>#<part>, either of them
// a prefix. Without a part it returns the live parts in order, and the removed
// ones too when options.Removed; with one it returns that part, removed or
// not. Bodies are read only when options.Bodies. LinkedFrom lists the links
// other relics have to what is shown, from one reverse lookup.
func (s RelicService) Show(ctx context.Context, address string, options RelicShowOptions) (RelicDocument, error) {
	relicPrefix, partPrefix, hasPart, err := ParsePartAddress(address)
	if err != nil {
		return RelicDocument{}, err
	}
	snapshot, err := s.getRelic(ctx, relicPrefix)
	if err != nil {
		return RelicDocument{}, err
	}
	relic := snapshot.Record.State.Relic
	var parts []RelicPart
	switch {
	case hasPart:
		part, err := resolvePartPrefix(snapshot.Record.State.RelicID, relic.Parts, partPrefix)
		if err != nil {
			return RelicDocument{}, err
		}
		parts = []RelicPart{part}
	case options.Removed:
		parts = relic.Parts
	default:
		parts = relic.LiveParts()
	}
	links, warnings, err := s.relicDocumentLinks(ctx, snapshot, parts, !hasPart, true)
	if err != nil {
		return RelicDocument{}, err
	}
	incoming, unread, err := s.relicIncomingLinks(ctx, snapshot.Record.State.RelicID, parts, !hasPart)
	if err != nil {
		return RelicDocument{}, err
	}
	document, err := s.relicDocument(ctx, snapshot, parts, links, options.Bodies)
	if err != nil {
		return RelicDocument{}, err
	}
	document.LinkedFrom = incoming
	document.Warnings = append(warnings, unread...)
	return document, nil
}

// Export returns the whole relic with its bodies, its live parts and the
// stubs of parts a compaction dropped, as the workbook.relic document create
// --from-file reads, and every link it stores, as stored: no task is read.
func (s RelicService) Export(ctx context.Context, idOrPrefix string) (RelicDocument, error) {
	snapshot, err := s.getRelic(ctx, idOrPrefix)
	if err != nil {
		return RelicDocument{}, err
	}
	links := make([]RelicDocumentLink, 0, len(snapshot.Record.Links.Links))
	for _, link := range snapshot.Record.Links.Links {
		links = append(links, RelicDocumentLink{RelicLink: link})
	}
	var parts []RelicPart
	for _, part := range snapshot.Record.State.Relic.Parts {
		if !part.Removed || part.Dropped != nil {
			parts = append(parts, part)
		}
	}
	return s.relicDocument(ctx, snapshot, parts, links, true)
}

// getRelic resolves an ID or prefix and reads that relic, checked against its
// parent.
func (s RelicService) getRelic(ctx context.Context, idOrPrefix string) (RelicSnapshot, error) {
	heads, err := s.Reader.ListRelicHeads(ctx, s.Config)
	if err != nil {
		return RelicSnapshot{}, err
	}
	head, err := ResolveRelicPrefix(heads, idOrPrefix)
	if err != nil {
		return RelicSnapshot{}, err
	}
	return s.Reader.GetRelic(ctx, s.Config, head.RelicID)
}

func (s RelicService) relicDocument(ctx context.Context, snapshot RelicSnapshot, parts []RelicPart, links []RelicDocumentLink, bodies bool) (RelicDocument, error) {
	partIDs := make([]string, len(parts))
	for index, part := range parts {
		partIDs[index] = part.ID
	}
	content, err := s.Reader.ReadRelicParts(ctx, s.Config, snapshot, partIDs, bodies)
	if err != nil {
		return RelicDocument{}, err
	}
	document := newRelicDocument(snapshot, parts, content)
	document.Links = links
	if err := s.presentSchema(ctx, &document, snapshot, content); err != nil {
		return RelicDocument{}, err
	}
	return document, nil
}

func relicSummaryOf(snapshot RelicSnapshot) RelicSummary {
	relic := snapshot.Record.State.Relic
	return RelicSummary{
		ID:        snapshot.Record.State.RelicID,
		Head:      snapshot.Head,
		Title:     relic.Title,
		Type:      relic.Type,
		Schema:    ResolveRelicSchemaRef(relic, RelicSchemaListing{}),
		Author:    relic.Author,
		Retired:   relic.Retired,
		Deleted:   relic.Deleted,
		Compacted: relic.Compacted,
		CreatedAt: relic.CreatedAt,
		UpdatedAt: relic.UpdatedAt,
		Parts:     len(relic.LiveParts()),

		NewerWriter: snapshot.NewerWriter(),
	}
}

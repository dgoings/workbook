package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// RelicReplayInput is what a replay knows of origin's side beyond the state
// it writes onto. Held is every operation origin's history holds, by ID.
// SameBody[partID] is true when the pack's saved body for the part equals the
// parent's, by blob and stored format label. Source is the state of the local
// commit the pack was first recorded in, and SourceParent the state of that
// commit's parent: a stale body save is merged from them (rule 4). Without
// both, a stale save is a body conflict that cannot be merged.
// SameBase[partID] is true when the source parent's body for the part equals
// the parent's, by blob and stored format label: a save from the source
// parent's version then started from the text that stands, and is rebased
// onto it (rule 4).
//
// SetAside names the parts whose body this replay already set aside: an
// earlier pack's save of the part met a body conflict. A later save of such a
// part that the fold onto parent ignores is set aside with it, and is neither
// merged nor a second conflict (rule 4).
//
// DeletedHere is true when the deletion standing on the parent is this
// replay's own: origin's tip is live, and an earlier local pack the replay
// wrote deleted the relic. Rule 1 stops a pack only on a deletion origin
// made, so the packs that follow this clone's own delete, its restore first
// among them, replay as the local fold took them.
type RelicReplayInput struct {
	Held                 map[string]RelicOperation
	SameBody             map[string]bool
	SameBase             map[string]bool
	SetAside             map[string]bool
	Source, SourceParent *RelicRecord
	DeletedHere          bool
}

// RelicBodyMergeNeed is one part whose body a replay has to merge: the body
// both saves started from (the source parent's), the one that stands (the
// replay parent's) and the one saved here (the source's), each by version,
// label and size. A side with no body has an empty Version. OtherOperation is
// the last body save of the part the local fold took, the save the merge
// takes in, and Stale is the first, the one a conflict names. StaleSaves is
// every save of the part the local fold took, oldest first, Stale among them:
// the saves a conflict sets aside when the merge is refused.
type RelicBodyMergeNeed struct {
	Part                     string
	Ancestor, Current, Other RelicBody
	OtherOperation           string
	Stale                    string
	StaleSaves               []string
}

// RelicSetAside is one operation of a replayed pack that the fold onto the
// replay's parent ignores, so it is written and not applied: a body save that
// could not be merged (Type body) or an operation naming a stub (Type
// dropped), each for Part. Conflict is set on the operation that raises a
// conflict in this pack; an entry without one belongs to a conflict an earlier
// pack, or another entry for the same part, raised. A replay reports each
// conflict once per part, with the operations set aside after it listed as
// unapplied.
type RelicSetAside struct {
	Type      RelicConflictType
	Part      string
	Operation string
	Conflict  *RelicConflict
}

// RelicReplayStep is what replay does with one local pack: skip it, stop on
// Conflict, or write it with Record as the state beside it. ConflictOperation
// is the ID of the pack's operation that Conflict names; a step with Conflict
// set writes nothing, and the replay stops there. Merges is set, sorted by
// part, when the pack's stale body saves have to be merged before it is
// written; the caller reads the texts, merges them with MergeRelicBody and
// folds Pack with AppendRelicBodyMerges, and a merge it cannot make is a body
// conflict on that part, whose saves are then written and not applied.
// SetAside lists, in pack order, the operations the pack writes and the fold
// ignores, with the conflicts they raise. Pack, set with Record, is the pack to
// write: the local pack with any save rebased under rule 4, at the local
// pack's clock. Record is its fold onto parent without any merge.
type RelicReplayStep struct {
	Skip              bool
	Conflict          *RelicConflict
	ConflictOperation string
	Record            RelicRecord
	Merges            []RelicBodyMergeNeed
	SetAside          []RelicSetAside
	Pack              RelicOperationPack
}

// PlanRelicReplay decides what replaying one local pack onto parent does. It
// applies, in order, the rules of a relic replay:
//
//  1. Onto a relic origin deleted, a pack of anything but relic.tombstone
//     stops on a tombstone conflict; a pack of only relic.tombstone is
//     skipped, as is a pack of only relic.restore onto a live relic. A relic
//     deleted by an earlier pack of this replay (input.DeletedHere) is not
//     one origin deleted: the rule leaves the pack to the fold, which takes
//     the restore that follows a delete as the local fold did. Stopping
//     there would publish the delete without the restore that took it back.
//  2. A pack whose every operation origin already holds, with the same
//     content, is skipped, as is one whose only operations origin lacks are
//     body merges of a save it holds (RelicPackHeldBy). One held in part
//     otherwise, or held with other content, is an error.
//  3. An operation naming a stub of the parent, a part whose content a
//     checkpoint dropped, is a dropped conflict: the change it records has
//     nothing left to apply to. The fold ignores it, so the pack is written
//     and its other operations apply, and the operation is set aside
//     (SetAside). A part.remove of a stub is no conflict: both sides wanted
//     the part gone, so it replays as the no-op the fold makes it. A link.add
//     from a stub is the exception the other way: the fold would add the
//     link, so the pack stops on the dropped conflict and nothing is written.
//  4. A body save the local fold took but the fold onto parent would not is
//     stale. When the saved body equals the parent's, the two sides agree and
//     the fold ignores it. When instead the body it started from, the source
//     parent's, equals the parent's (SameBase), it started from the text that
//     stands: its base is rebased onto the parent's version, and it replays
//     as an ordinary save, as after a save both sides made alike was skipped.
//     A stale save of a part the replay already set aside (input.SetAside) is
//     set aside with it: the conflict already holds its text, so it is not
//     merged and raises no second conflict. Otherwise, given Source and
//     SourceParent, the part's body is merged (Merges) when every save of the
//     part the local fold took is stale onto parent and every one it ignored
//     is ignored there too. Any other shape, which no honest writer makes, is
//     a body conflict with reason unmergeable. Either way a body conflict
//     sets the part's stale saves aside and the pack is still written, so the
//     rest of it applies. A save the local fold ignored, and that parent
//     ignores as well, changed nothing and is no conflict.
//
// Retire and unretire need no rule: they set a mark as title.set sets a
// title, so the replayed pack's mark stands and neither conflicts with an
// edit.
//
// Counts and totals are never refused here; RelicOverLimitWarnings reports
// them. Otherwise Record is the fold of the pack onto parent, at the clock of
// a child of parent. An error from the fold is returned in its own category,
// naming the relic.
func PlanRelicReplay(parent RelicRecord, pack RelicOperationPack, input RelicReplayInput) (RelicReplayStep, error) {
	relicID := parent.State.RelicID
	// A document this build may not understand is refused as newer before
	// any rule here judges it.
	if err := refuseNewerRelicWriter(&parent, pack); err != nil {
		return RelicReplayStep{}, relicReplayError(relicID, err)
	}
	if len(pack.Operations) == 0 {
		return RelicReplayStep{}, relicReplayError(relicID, corrupt("the relic operation pack holds no operation"))
	}

	if step, decided := planRelicReplayOnDeletion(parent, pack, input.DeletedHere); decided {
		return step, nil
	}
	if skip, err := relicPackHeld(pack, input.Held); err != nil || skip {
		return RelicReplayStep{Skip: skip}, relicReplayError(relicID, err)
	}
	stubs := relicOperationsOnStubs(relicID, parent.State.Relic, pack)
	for _, aside := range stubs {
		if aside.Conflict != nil && aside.linkFromStub {
			return RelicReplayStep{Conflict: aside.Conflict, ConflictOperation: aside.Operation}, nil
		}
	}

	original := pack
	if input.Source != nil && input.SourceParent != nil {
		pack = rebaseRelicBodySaves(parent.State.Relic, input.SourceParent.State.Relic, pack, input.SameBody, input.SameBase)
	}
	child := pack
	child.LogicalClock = parent.State.LogicalClock + 1
	record, err := ApplyRelic(&parent, child)
	if err != nil {
		return RelicReplayStep{}, relicReplayError(relicID, err)
	}
	var bodies []indexedSetAside
	var needs []RelicBodyMergeNeed
	if input.Source == nil || input.SourceParent == nil {
		bodies, err = staleRelicBodies(relicID, parent.State.Relic, pack, input.SameBody, input.SetAside)
	} else {
		needs, bodies, err = planRelicBodyMerges(relicID, parent.State.Relic, *input.SourceParent, *input.Source, original, pack,
			input.SameBody, input.SetAside)
	}
	if err != nil {
		return RelicReplayStep{}, relicReplayError(relicID, err)
	}
	return RelicReplayStep{Record: record, Merges: needs, SetAside: orderedSetAside(stubs, bodies), Pack: pack}, nil
}

// indexedSetAside is a RelicSetAside with the index of its operation in the
// pack, by which the planner puts them in pack order. linkFromStub marks a
// link.add from a stub, which the fold would not ignore.
type indexedSetAside struct {
	RelicSetAside
	index        int
	linkFromStub bool
}

// orderedSetAside joins the operations set aside for stubs and for bodies in
// pack order, or returns nil when there are none.
func orderedSetAside(lists ...[]indexedSetAside) []RelicSetAside {
	var all []indexedSetAside
	for _, list := range lists {
		all = append(all, list...)
	}
	if len(all) == 0 {
		return nil
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].index < all[j].index })
	ordered := make([]RelicSetAside, len(all))
	for index, aside := range all {
		ordered[index] = aside.RelicSetAside
	}
	return ordered
}

// bodySetAside is the entry for a stale save of part, carrying a body
// conflict of reason when raise is true.
func bodySetAside(relicID, part string, index int, operation string, raise bool, reason RelicMergeReason) indexedSetAside {
	aside := indexedSetAside{RelicSetAside: RelicSetAside{Type: RelicConflictBody, Part: part, Operation: operation}, index: index}
	if raise {
		aside.Conflict = &RelicConflict{RelicID: relicID, Type: RelicConflictBody, Part: part,
			Body: &RelicBodyConflict{Reason: reason}}
	}
	return aside
}

// rebaseRelicBodySaves is the rebase of rule 4: each part.body.set or
// part.body.merge whose base is the source parent's version of its part,
// where that body is the parent's text (sameBase) under another version and
// the save's own body is not (sameBody), gets the parent's version as its
// base. The save started from the text that stands, so the fold onto parent
// takes it as the local fold did. The caller's pack is left as it was.
func rebaseRelicBodySaves(parent, sourceParent RelicData, pack RelicOperationPack, sameBody, sameBase map[string]bool) RelicOperationPack {
	var operations []RelicOperation
	for index, operation := range pack.Operations {
		if operation.Type != RelicOperationPartBodySet && operation.Type != RelicOperationPartBodyMerge {
			continue
		}
		if !sameBase[operation.Part] || sameBody[operation.Part] {
			continue
		}
		local, standing := relicPartBodyOf(sourceParent, operation.Part), relicPartBodyOf(parent, operation.Part)
		if local.Version == "" || standing.Version == "" || local.Version == standing.Version || operation.Body.Base != local.Version {
			continue
		}
		if operations == nil {
			operations = append([]RelicOperation(nil), pack.Operations...)
		}
		body := *operation.Body
		body.Base = standing.Version
		operations[index].Body = &body
	}
	if operations == nil {
		return pack
	}
	pack.Operations = operations
	return pack
}

// planRelicBodyMerges is rule 4 given the local commit the pack came from. It
// walks the pack's body saves twice, onto the source parent as the local fold
// took them and onto parent as the replay's fold will, and judges each part in
// ID order:
//
//   - A part whose saves both folds take alike needs nothing.
//   - A part the replay already set aside (setAside) has every save the local
//     fold took and parent does not set aside with it, with no conflict.
//   - A part where the local fold took some saves and parent takes none is
//     stale: it needs a merge, unless the saved body equals parent's.
//   - Any other part is a body conflict with reason unmergeable, named by the
//     first save the two folds disagree on, and its other stale saves are set
//     aside with it.
//
// The merge takes the source parent's body as the ancestor, parent's as the
// current one and the source's as the other, so OtherOperation, the last save
// the local fold took, is the source's body version. original is the pack as
// the local fold took it and pack as it replays, with any save rebased; the
// two differ only in bases.
func planRelicBodyMerges(
	relicID string,
	parent RelicData,
	sourceParent, source RelicRecord,
	original, pack RelicOperationPack,
	sameBody, setAside map[string]bool,
) ([]RelicBodyMergeNeed, []indexedSetAside, error) {
	onParent, err := relicBodySavesTaken(parent, pack)
	if err != nil {
		return nil, nil, err
	}
	locally, err := relicBodySavesTaken(sourceParent.State.Relic, original)
	if err != nil {
		return nil, nil, err
	}
	saves := map[string][]int{}
	var parts []string
	for index, operation := range pack.Operations {
		if operation.Type != RelicOperationPartBodySet && operation.Type != RelicOperationPartBodyMerge {
			continue
		}
		if _, seen := saves[operation.Part]; !seen {
			parts = append(parts, operation.Part)
		}
		saves[operation.Part] = append(saves[operation.Part], index)
	}
	sort.Strings(parts)
	stubs := relicStubs(parent)

	var needs []RelicBodyMergeNeed
	var aside []indexedSetAside
	// conflicting sets aside the part's saves the fold onto parent ignores,
	// the one named raising the conflict.
	conflicting := func(partID string, named int) {
		aside = append(aside, bodySetAside(relicID, partID, named, pack.Operations[named].ID, true, RelicMergeUnmergeable))
		for _, index := range saves[partID] {
			if index != named && locally[index] && !onParent[index] {
				aside = append(aside, bodySetAside(relicID, partID, index, pack.Operations[index].ID, false, ""))
			}
		}
	}
	for _, partID := range parts {
		first, last, differing, takenThere := -1, -1, -1, false
		var stale []string
		for _, index := range saves[partID] {
			if locally[index] != onParent[index] && differing < 0 {
				differing = index
			}
			if locally[index] {
				if first < 0 {
					first = index
				}
				last = index
				stale = append(stale, pack.Operations[index].ID)
			}
			takenThere = takenThere || onParent[index]
		}
		if differing < 0 || stubs[partID] {
			// A save to a stub is rule 3's.
			continue
		}
		if setAside[partID] {
			for _, index := range saves[partID] {
				if locally[index] && !onParent[index] {
					aside = append(aside, bodySetAside(relicID, partID, index, pack.Operations[index].ID, false, ""))
				}
			}
			continue
		}
		if takenThere || first < 0 {
			conflicting(partID, differing)
			continue
		}
		if sameBody[partID] {
			continue
		}
		need := RelicBodyMergeNeed{
			Part:           partID,
			Ancestor:       relicPartBodyOf(sourceParent.State.Relic, partID),
			Current:        relicPartBodyOf(parent, partID),
			Other:          relicPartBodyOf(source.State.Relic, partID),
			OtherOperation: pack.Operations[last].ID,
			Stale:          pack.Operations[first].ID,
			StaleSaves:     stale,
		}
		if need.Other.Version != need.OtherOperation {
			// The source does not hold what its own pack saved last, which a
			// verified commit never does; nothing is merged from it.
			conflicting(partID, first)
			continue
		}
		needs = append(needs, need)
	}
	return needs, aside, nil
}

// relicBodySavesTaken reports, for each operation of the pack, whether the
// fold onto start takes it as a body save: a part.body.set or part.body.merge
// whose base is the part's version at that point, empty when it has no body.
// A save for a part neither start nor the pack has is an error: no honest
// writer saved it.
func relicBodySavesTaken(start RelicData, pack RelicOperationPack) ([]bool, error) {
	versions := map[string]string{}
	for _, part := range start.Parts {
		versions[part.ID] = ""
		if part.Body != nil {
			versions[part.ID] = part.Body.Version
		}
	}
	taken := make([]bool, len(pack.Operations))
	for index, operation := range pack.Operations {
		switch operation.Type {
		case RelicOperationPartAdd:
			if _, exists := versions[operation.ID]; exists {
				continue
			}
			versions[operation.ID] = ""
			if operation.Body != nil {
				versions[operation.ID] = operation.ID
			}
		case RelicOperationPartBodySet, RelicOperationPartBodyMerge:
			current, exists := versions[operation.Part]
			if !exists {
				return nil, corrupt("%s %s names part %s, which the relic does not have", operation.Type, operation.ID, operation.Part)
			}
			if operation.Body.Base == current {
				versions[operation.Part] = operation.ID
				taken[index] = true
			}
		}
	}
	return taken, nil
}

// relicPartBodyOf is a part's body in data, or the zero body, whose version is
// empty, when the part has none or is not there.
func relicPartBodyOf(data RelicData, partID string) RelicBody {
	part, ok := data.Part(partID)
	if !ok || part.Body == nil {
		return RelicBody{}
	}
	return *part.Body
}

// relicReplayError names the relic at the front of an error replay returns,
// keeping its category. A message that already names the relic is kept.
func relicReplayError(relicID string, err error) error {
	if err == nil {
		return nil
	}
	if strings.HasPrefix(err.Error(), "relic "+relicID+" ") || strings.HasPrefix(err.Error(), "relic "+relicID+":") {
		return err
	}
	if typed, ok := err.(*Error); ok {
		named := *typed
		named.Message = "relic " + relicID + ": " + typed.Message
		return &named
	}
	return Wrap(CategoryCorruptData, "relic "+relicID, err)
}

// planRelicReplayOnDeletion is rule 1. decided is false when the rule leaves
// the pack to the rules after it. deletedHere says the parent's deletion is
// the replay's own, which is no conflict.
func planRelicReplayOnDeletion(parent RelicRecord, pack RelicOperationPack, deletedHere bool) (RelicReplayStep, bool) {
	if !parent.State.Relic.Deleted {
		if relicPackOnly(pack, RelicOperationRestore) {
			return RelicReplayStep{Skip: true}, true
		}
		return RelicReplayStep{}, false
	}
	if relicPackOnly(pack, RelicOperationTombstone) {
		return RelicReplayStep{Skip: true}, true
	}
	if deletedHere {
		return RelicReplayStep{}, false
	}
	// The operation named is the first edit; a pack that only restores, and
	// perhaps deletes again, names its restore.
	var blocked *RelicOperation
	for index := range pack.Operations {
		operation := &pack.Operations[index]
		switch operation.Type {
		case RelicOperationTombstone:
			continue
		case RelicOperationRestore:
			if blocked == nil {
				blocked = operation
			}
			continue
		}
		blocked = operation
		break
	}
	return RelicReplayStep{Conflict: &RelicConflict{
		RelicID:   parent.State.RelicID,
		Type:      RelicConflictTombstone,
		Tombstone: &RelicTombstoneConflict{OperationID: blocked.ID, Operation: blocked.Type},
	}, ConflictOperation: blocked.ID}, true
}

// relicOperationsOnStubs is rule 3: each operation of the pack, other than a
// part.remove, that names a stub of the parent, as the part it changes or the
// part a link is from. The first naming each stub carries its dropped
// conflict. A link.add from a stub is marked, since the fold would not ignore
// it.
func relicOperationsOnStubs(relicID string, parent RelicData, pack RelicOperationPack) []indexedSetAside {
	stubs := relicStubs(parent)
	if len(stubs) == 0 {
		return nil
	}
	var aside []indexedSetAside
	raised := map[string]bool{}
	for index, candidate := range pack.Operations {
		if candidate.Type == RelicOperationPartRemove {
			continue
		}
		named := candidate.Part
		link := candidate.Type == RelicOperationLinkAdd && candidate.Link != nil
		if link {
			named = candidate.Link.From
		}
		if !stubs[named] {
			continue
		}
		entry := indexedSetAside{
			RelicSetAside: RelicSetAside{Type: RelicConflictDropped, Part: named, Operation: candidate.ID},
			index:         index,
			linkFromStub:  link,
		}
		if !raised[named] || link {
			raised[named] = true
			entry.Conflict = &RelicConflict{RelicID: relicID, Type: RelicConflictDropped, Part: named}
		}
		aside = append(aside, entry)
	}
	return aside
}

// relicStubs is the set of the parent's stubs, by part ID.
func relicStubs(parent RelicData) map[string]bool {
	stubs := map[string]bool{}
	for _, part := range parent.Parts {
		if part.Dropped != nil {
			stubs[part.ID] = true
		}
	}
	return stubs
}

// relicPackOnly reports whether every operation of the pack has the type.
func relicPackOnly(pack RelicOperationPack, kind RelicOperationType) bool {
	for _, operation := range pack.Operations {
		if operation.Type != kind {
			return false
		}
	}
	return true
}

// relicPackHeld is rule 2: true when origin holds every operation of the pack
// with the same content, false when it holds none, and an error otherwise,
// unless the pack counts as held by RelicPackHeldBy: every operation origin
// lacks is a part.body.merge derived from one it holds.
func relicPackHeld(pack RelicOperationPack, held map[string]RelicOperation) (bool, error) {
	count := 0
	for _, operation := range pack.Operations {
		origin, ok := held[operation.ID]
		if !ok {
			continue
		}
		count++
		same, err := sameRelicOperation(operation, origin)
		if err != nil {
			return false, err
		}
		if !same {
			return false, corrupt("operation %s is held on the remote with other content; an operation ID is used once", operation.ID)
		}
	}
	switch {
	case count == 0:
		return false, nil
	case count == len(pack.Operations):
		return true, nil
	case RelicPackHeldBy(pack, func(id string) bool { _, found := held[id]; return found }):
		return true, nil
	default:
		return false, corrupt("the remote holds %d of the %d operations of the local pack at logical clock %d; a pack is written whole",
			count, len(pack.Operations), pack.LogicalClock)
	}
}

// RelicPackHeldBy reports whether a history counts as holding the whole of
// pack, given isHeld, which says whether the history records an operation.
// It does when it records every operation of the pack, or when every one it
// does not record is a part.body.merge derived from one it does. This is the
// one rule by which a relic operation a history does not record still counts
// as held there.
//
// A part.body.merge is derived from the save it names as merge.other: it
// records that save merged onto the body it met, and other names an earlier
// body operation of its own pack. It counts as held where following other, on
// through any earlier merge of the pack that is not held, ends at an
// operation that is held. The history holding that save already has it, and
// whichever replay there brought it together with the other side's body
// recorded its own merge, under another ID. Writing this pack there would
// record the held save a second time.
//
// It arises when move-tasks reads the old place after a save there met one
// published at the new place: the read replays this checkout's save onto the
// old place's and appends a merge, [save L, merge M], while the new place
// holds [save L] alone. Any operation that is not held and is not such a merge
// makes this false, so a pack only part of whose own changes are held is
// still refused. Replay (rule 2 of PlanRelicReplay), the move's verification
// (relicChangesNotHeld), which the clean-up after a move relies on, and the
// settling of a compacted relic (gitstore's localAccountsForRemote, which
// decides the leased push, and the adoption of origin's checkpoint) apply it.
// A checkpoint lists the save and not a merge another place made of it, so
// the rule is needed there as much as on an uncompacted history.
func RelicPackHeldBy(pack RelicOperationPack, isHeld func(string) bool) bool {
	byID := make(map[string]RelicOperation, len(pack.Operations))
	for _, operation := range pack.Operations {
		byID[operation.ID] = operation
	}
	for _, operation := range pack.Operations {
		if !isHeld(operation.ID) && !relicMergeOfHeld(operation, byID, isHeld) {
			return false
		}
	}
	return true
}

// relicMergeOfHeld reports whether operation is a part.body.merge whose other
// chain within its pack (byID) ends at an operation isHeld holds.
func relicMergeOfHeld(operation RelicOperation, byID map[string]RelicOperation, isHeld func(string) bool) bool {
	// Each step goes to an earlier operation of the pack, so the chain is at
	// most as long as the pack; the bound only guards one that loops.
	for steps := 0; steps <= len(byID); steps++ {
		if operation.Type != RelicOperationPartBodyMerge || operation.Merge == nil {
			return false
		}
		other, found := byID[operation.Merge.Other]
		if !found {
			return false
		}
		if isHeld(other.ID) {
			return true
		}
		operation = other
	}
	return false
}

// sameRelicOperation compares two operations by their stored form.
func sameRelicOperation(a, b RelicOperation) (bool, error) {
	encodedA, err := json.Marshal(a)
	if err != nil {
		return false, Wrap(CategoryCorruptData, fmt.Sprintf("operation %s cannot be encoded", a.ID), err)
	}
	encodedB, err := json.Marshal(b)
	if err != nil {
		return false, Wrap(CategoryCorruptData, fmt.Sprintf("operation %s cannot be encoded", b.ID), err)
	}
	return bytes.Equal(encodedA, encodedB), nil
}

// staleRelicBodies is rule 4 without the local commit. It walks the pack's
// body saves against the parent's versions, as the fold will, and sets aside
// each save that is stale and disagrees with the parent's body: the first of
// each part raises a body conflict with reason unmergeable, unless the replay
// already set the part aside. A save for a part neither the parent nor the
// pack has is an error: no honest writer saved it.
func staleRelicBodies(relicID string, parent RelicData, pack RelicOperationPack, sameBody, setAside map[string]bool) ([]indexedSetAside, error) {
	versions := map[string]string{}
	for _, part := range parent.Parts {
		versions[part.ID] = ""
		if part.Body != nil {
			versions[part.ID] = part.Body.Version
		}
	}
	var aside []indexedSetAside
	raised := map[string]bool{}
	stubs := relicStubs(parent)
	for index := range pack.Operations {
		operation := &pack.Operations[index]
		switch operation.Type {
		case RelicOperationPartAdd:
			if _, exists := versions[operation.ID]; exists {
				continue
			}
			versions[operation.ID] = ""
			if operation.Body != nil {
				versions[operation.ID] = operation.ID
			}
		case RelicOperationPartBodySet, RelicOperationPartBodyMerge:
			current, exists := versions[operation.Part]
			if !exists {
				return nil, corrupt("%s %s names part %s, which the relic does not have", operation.Type, operation.ID, operation.Part)
			}
			if operation.Body.Base == current {
				versions[operation.Part] = operation.ID
				continue
			}
			if sameBody[operation.Part] || stubs[operation.Part] {
				// A save to a stub is rule 3's.
				continue
			}
			raise := !setAside[operation.Part] && !raised[operation.Part]
			raised[operation.Part] = true
			aside = append(aside, bodySetAside(relicID, operation.Part, index, operation.ID, raise, RelicMergeUnmergeable))
		}
	}
	return aside, nil
}

// RelicRemovedPartWarnings warns, once per part removed in result, when one
// side of a synchronization removed the part and the other edited it: set or
// cleared a field, saved its body, moved it or linked from it. An operation both sides hold
// was not made apart from the other side, so it counts for neither.
func RelicRemovedPartWarnings(relicID string, local, remote []RelicOperationPack, result RelicRecord) []Warning {
	localIDs, remoteIDs := relicOperationIDs(local), relicOperationIDs(remote)
	localSide := relicPartChanges(local, remoteIDs)
	remoteSide := relicPartChanges(remote, localIDs)

	var warnings []Warning
	for _, part := range result.State.Relic.Parts {
		if !part.Removed {
			continue
		}
		var where string
		switch {
		case localSide.removed[part.ID] && remoteSide.edited[part.ID]:
			where = "removed here and edited in another clone"
		case remoteSide.removed[part.ID] && localSide.edited[part.ID]:
			where = "edited here and removed in another clone"
		default:
			continue
		}
		warnings = append(warnings, Warning{
			Code: WarningRelicEditOnRemovedPart,
			Message: "relic " + relicID + ": part " + part.ID + " was " + where +
				"; it stays removed and holds the edit; `workbook relic show " + relicID + "#" + part.ID +
				"` shows the part with the edit, and `workbook relic update " + relicID +
				" --restore-part " + part.ID + "` restores it for everyone",
		})
	}
	return warnings
}

type relicPartChangeSet struct{ removed, edited map[string]bool }

func relicOperationIDs(packs []RelicOperationPack) map[string]bool {
	ids := map[string]bool{}
	for _, pack := range packs {
		for _, operation := range pack.Operations {
			ids[operation.ID] = true
		}
	}
	return ids
}

// relicPartChanges lists the parts one side removed and edited, leaving out
// the operations the other side holds too.
func relicPartChanges(packs []RelicOperationPack, other map[string]bool) relicPartChangeSet {
	changes := relicPartChangeSet{removed: map[string]bool{}, edited: map[string]bool{}}
	for _, pack := range packs {
		for _, operation := range pack.Operations {
			if other[operation.ID] {
				continue
			}
			switch operation.Type {
			case RelicOperationPartRemove:
				changes.removed[operation.Part] = true
			case RelicOperationPartFieldSet, RelicOperationPartFieldClear, RelicOperationPartBodySet,
				RelicOperationPartBodyMerge, RelicOperationPartMove:
				changes.edited[operation.Part] = true
			case RelicOperationLinkAdd:
				// A link from a part is an edit of that part.
				if operation.Link != nil && operation.Link.From != "" {
					changes.edited[operation.Link.From] = true
				}
			}
		}
	}
	return changes
}

// RelicOverLimitWarnings warns for each count or total that after passes and
// before did not: the live parts, the parts counting removed ones, the bodies
// of the live parts together, the properties together and the live links. Each is measured as
// the growth check on save measures it. A relic already over a limit is not
// reported again, and the message never holds a value.
func RelicOverLimitWarnings(relicID string, before, after RelicRecord) []Warning {
	was, now := relicTotalsOf(before), relicTotalsOf(after)
	advice := "; both changes are kept, and the next change that makes it larger is refused"
	var messages []string
	if now.live > MaxRelicLiveParts && was.live <= MaxRelicLiveParts {
		messages = append(messages, fmt.Sprintf("the relic has %d live parts; the limit is %d%s; remove a part to bring it back",
			now.live, MaxRelicLiveParts, advice))
	}
	if now.all > MaxRelicParts && was.all <= MaxRelicParts {
		messages = append(messages, fmt.Sprintf("the relic holds %d parts counting removed ones; the limit is %d%s; put new parts in another relic",
			now.all, MaxRelicParts, advice))
	}
	if now.liveBodyBytes > MaxRelicLiveBodyBytes && was.liveBodyBytes <= MaxRelicLiveBodyBytes {
		messages = append(messages, fmt.Sprintf("the bodies of the relic's live parts total %d bytes; the limit is %d bytes%s; shorten a body or remove a part",
			now.liveBodyBytes, MaxRelicLiveBodyBytes, advice))
	}
	if size := relicPropertiesSize(after.State.Relic.Properties); size > MaxRelicPropertiesBytes &&
		relicPropertiesSize(before.State.Relic.Properties) <= MaxRelicPropertiesBytes {
		messages = append(messages, fmt.Sprintf("the relic's properties are %d bytes; the limit is %d bytes%s; clear or shorten a property",
			size, MaxRelicPropertiesBytes, advice))
	}
	if now.links > MaxRelicLinks && was.links <= MaxRelicLinks {
		messages = append(messages, fmt.Sprintf("the relic has %d links; the limit is %d%s; remove a link to bring it back",
			now.links, MaxRelicLinks, advice))
	}
	warnings := make([]Warning, 0, len(messages))
	for _, message := range messages {
		warnings = append(warnings, Warning{Code: WarningRelicOverLimit, Message: "relic " + relicID + ": " + message})
	}
	if len(warnings) == 0 {
		return nil
	}
	return warnings
}

// relicPropertiesSize is the size checkRelicPropertiesGrowth measures. A value
// that cannot be encoded counts as nothing: the fold and the reader refuse it.
func relicPropertiesSize(properties map[string]json.RawMessage) int {
	if properties == nil {
		return 0
	}
	encoded, err := json.Marshal(properties)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// RelicFieldsOverLimitWarning is the warning for a part whose fields together
// are bytes long, past their total, after a synchronization joined two edits.
func RelicFieldsOverLimitWarning(relicID, part string, bytes int64) Warning {
	return Warning{
		Code: WarningRelicOverLimit,
		Message: fmt.Sprintf("relic %s: the fields of part %s are %d bytes; the limit is %d bytes; "+
			"both changes are kept, and the next change that makes them larger is refused; clear or shorten a field",
			relicID, part, bytes, MaxRelicPartFieldsBytes),
	}
}

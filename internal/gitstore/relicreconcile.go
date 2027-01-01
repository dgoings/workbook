package gitstore

import (
	"bytes"
	"context"
	"fmt"
	"sort"

	"github.com/dgoings/workbook/internal/core"
)

// A relic whose local and fetched tips have diverged is reconciled by replay:
// each pack only this clone holds, oldest first, is written again on top of the
// fetched tip, as core.PlanRelicReplay decides. The shape of the result is
//
//	shared - r1 - r2                 fetched tip (origin's side)
//	       \                \
//	        l1 - l2          l1' - l2'   Next
//
// l1' records l1's operations byte for byte except the logical clock, the
// base of a save rebased onto a version holding the text it started from, the
// merge operations appended and the minimum reader, in a commit of its own
// whose parent is r2. A pack origin already holds, or that would change
// nothing, is not written.
//
// A body save in l1 from a version r1 or r2 replaced is merged line by line
// when the two edits change different lines (mergeReplayedBodies). The merge
// is a part.body.merge appended to l1's pack, so the stale save and the merge
// apply together. Bob's replay of b1 onto Alice's save c2:
//
//	refs/workbook/relics/WB-R-…
//	 c1 ── c2 (Alice: part.body.set base c1)               origin's tip
//	        └── b1' operation.json  [part.body.set 01SAVEBOB… base c1   (not applied)
//	                                 part.body.merge 01MERGE… base c2,
//	                                   ancestor c1, other 01SAVEBOB…]  minReader 9
//	            state.json          part body version 01MERGE…, minReader 9
//	            parts/01PART…/body  the merged text (new blob)
//	            merges/01MERGE…     Bob's text: the blob of his original commit b1
//
// The merge's ID derives from its inputs and the pack's wall time, so the
// same replay always writes the same tree, and every other clone reads the
// stored text rather than merging again. Overlapping edits, and every save
// that cannot be merged safely, are a body conflict whose reason says why.
// The replay goes on past it: the pack is written byte for byte all the same,
// the fold ignores the stale save, and the rest of the pack applies. A later
// save of that part is written and ignored with it, never merged and never a
// second conflict, since the conflict's text is the parked tip's, which holds
// it. An operation naming a part a checkpoint dropped is a dropped conflict,
// and its pack is written the same way. Alice saved part A, and Bob saved A
// and then set a title:
//
//	 c1 ── c2 (Alice: part.body.set base c1)               origin's tip
//	        └── b1' [part.body.set 01SAVEBOB… base c1]      not applied
//	              └── b2' [title.set …]                      applied
//
// Only a relic the remote deleted, or a link added from a dropped part, which
// the fold would not ignore, stops the replay: Next is then the fetched tip
// plus the packs written before the stop. With any conflict, the old local
// tip l2 is returned as ParkedHead for the caller to keep.
//
// Nothing here moves a ref or talks to a remote. Every object written is
// unreferenced until the caller moves the relic's ref, so a replay that stops
// halfway has changed nothing anyone can see.

// relicReconcileRequest names one relic's two tips: Local is the canonical
// ref's, Remote the fetched one's.
type relicReconcileRequest struct {
	RelicID, Local, Remote string
}

// relicReconcileOutcome is what replaying one relic's local packs produced.
// Next is the fetched tip plus every pack replayed. Conflicts lists what the
// replay met, at most one per part and kind, in the order met. ParkedHead is
// the old local tip, set only when Conflicts is. With Err set, Next is empty
// and nothing may move. Skipped counts the local packs not written because
// origin already holds them or because they would change nothing.
//
// Four flags are set only by reconcileCompactedRelics, for two tips in
// different history generations. Adopted is a move onto a checkpoint origin
// holds (the relic's reflog is expired once the ref moves). Dropped is this
// clone's unpublished checkpoint left behind for origin's history, with the
// warning. Unrelated is two histories neither accounts for, set beside Err.
// AwaitsPublication is a local checkpoint that accounts for everything origin
// holds: nothing moves, and the push publishes it with a lease.
type relicReconcileOutcome struct {
	RelicID, Next, ParkedHead string
	Replayed, Skipped         int
	Conflicts                 []core.RelicConflict
	Warnings                  []core.Warning
	Err                       error

	Adopted, Dropped, Unrelated, AwaitsPublication bool
}

// classifyRelicHeads sorts pairs of tips by how they relate, with one Git
// ancestry walk over every tip that differs: ahead is local ahead of remote,
// behind is remote ahead of local, and diverged is neither. A pair whose tips
// are equal is in none of them. graph is the walk's parent graph, which holds
// everything reconcileDivergentRelics needs to find each diverged relic's
// shared commit and both sides' own commits.
func (r *Repository) classifyRelicHeads(
	ctx context.Context,
	pairs []relicReconcileRequest,
) (ahead, behind, diverged []relicReconcileRequest, graph map[string][]string, err error) {
	graph = map[string][]string{}
	if len(pairs) == 0 {
		return nil, nil, nil, graph, nil
	}
	if err := r.ensureGitObjectIDWidth(ctx); err != nil {
		return nil, nil, nil, nil, err
	}
	seen := make(map[string]struct{}, len(pairs))
	unequal := make([]relicReconcileRequest, 0, len(pairs))
	seenHeads := make(map[string]struct{}, len(pairs)*2)
	var input bytes.Buffer
	for _, pair := range pairs {
		if _, duplicate := seen[pair.RelicID]; duplicate {
			return nil, nil, nil, nil, core.Errorf(core.CategoryCorruptData,
				"relic head pairs name relic %s twice", pair.RelicID)
		}
		seen[pair.RelicID] = struct{}{}
		for _, head := range []string{pair.Local, pair.Remote} {
			if err := r.validateFullObjectID(head); err != nil {
				return nil, nil, nil, nil, core.Wrap(core.CategoryCorruptData,
					fmt.Sprintf("relic %s: head object ID is invalid", pair.RelicID), err)
			}
		}
		if pair.Local == pair.Remote {
			continue
		}
		unequal = append(unequal, pair)
		for _, head := range []string{pair.Local, pair.Remote} {
			if _, repeated := seenHeads[head]; repeated {
				continue
			}
			seenHeads[head] = struct{}{}
			fmt.Fprintln(&input, head)
		}
	}
	if len(unequal) == 0 {
		return nil, nil, nil, graph, nil
	}

	output, err := r.Git(ctx, input.Bytes(), "rev-list", "--parents", "--stdin")
	if err != nil {
		return nil, nil, nil, nil, core.Wrap(core.CategoryCorruptData, "cannot classify relic head relationships", err)
	}
	graph, err = parseParentGraph(output)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for objectID, parents := range graph {
		for _, id := range append([]string{objectID}, parents...) {
			if err := r.validateFullObjectID(id); err != nil {
				return nil, nil, nil, nil, core.Wrap(core.CategoryCorruptData, "Git returned an invalid parent graph object ID", err)
			}
		}
	}
	if err := validateCompleteParentGraph(graph); err != nil {
		return nil, nil, nil, nil, err
	}

	for _, pair := range unequal {
		for _, head := range []string{pair.Local, pair.Remote} {
			if _, found := graph[head]; !found {
				return nil, nil, nil, nil, core.Errorf(core.CategoryCorruptData,
					"relic %s: Git parent graph omitted head %s", pair.RelicID, head)
			}
		}
		switch {
		case graphReaches(graph, pair.Local, pair.Remote):
			ahead = append(ahead, pair)
		case graphReaches(graph, pair.Remote, pair.Local):
			behind = append(behind, pair)
		default:
			diverged = append(diverged, pair)
		}
	}
	return ahead, behind, diverged, graph, nil
}

// relicDivergence returns the commit a relic's two histories share and each
// side's own commits, oldest first. Both are single-parent chains, so one walk
// of the graph answers it without a Git process.
func relicDivergence(graph map[string][]string, request relicReconcileRequest) (base string, local, remote []string, err error) {
	remoteChain, err := commitChain(graph, request.Remote)
	if err != nil {
		return "", nil, nil, corruptRelic(request.RelicID, "cannot walk the fetched history: %v", err)
	}
	localChain, err := commitChain(graph, request.Local)
	if err != nil {
		return "", nil, nil, corruptRelic(request.RelicID, "cannot walk the local history: %v", err)
	}
	position := make(map[string]int, len(remoteChain))
	for index, objectID := range remoteChain {
		position[objectID] = index
	}
	for index, objectID := range localChain {
		at, shared := position[objectID]
		if !shared {
			continue
		}
		return objectID, oldestFirst(localChain[:index]), oldestFirst(remoteChain[:at]), nil
	}
	return "", nil, nil, corruptRelic(request.RelicID, "the local and fetched histories share no commit")
}

// relicChainPacks reads the operation packs of commits, all of the relic
// named relicID, in order, through one Git batch process. It is for origin's
// side of a divergence, whose parts a replay never needs.
func (r *Repository) relicChainPacks(
	ctx context.Context,
	config core.ProjectConfig,
	relicID string,
	commits []string,
) ([]core.RelicOperationPack, error) {
	heads := make([]core.RelicHead, len(commits))
	for index, commit := range commits {
		heads[index] = core.RelicHead{RelicID: relicID, ObjectID: commit}
	}
	read, errs := r.readRelicCommitDocuments(ctx, config, heads)
	packs := make([]core.RelicOperationPack, len(read))
	for index, commit := range read {
		if errs[index] != nil {
			return nil, errs[index]
		}
		packs[index] = commit.Operation
	}
	return packs, nil
}

// reconcileDivergentRelics replays each diverged relic's local packs onto its
// fetched tip, as relicReconcileOutcome describes, and returns one outcome per
// request in the same order. graph is classifyRelicHeads's. One relic's
// failure never fails another's.
//
// The commits each replay builds on are read together, through the readers
// readRelicCommitsPartial uses: the shared commit, the local commits and the
// fetched tip. Origin's own commits are read for their packs alone. No body
// is opened; a part's fields.json is read only when both sides changed that
// part's fields.
func (r *Repository) reconcileDivergentRelics(
	ctx context.Context,
	config core.ProjectConfig,
	requests []relicReconcileRequest,
	graph map[string][]string,
) []relicReconcileOutcome {
	outcomes := make([]relicReconcileOutcome, len(requests))
	type divergence struct {
		remote []string
		// at is where the shared commit is among heads; the local commits and
		// then the fetched tip follow it. remoteAt is where origin's own
		// commits start among remoteHeads.
		at, locals, remoteAt int
	}
	divergences := make([]divergence, len(requests))
	var heads, remoteHeads []core.RelicHead
	for index, request := range requests {
		outcomes[index].RelicID = request.RelicID
		base, local, remote, err := relicDivergence(graph, request)
		if err == nil && (len(local) == 0 || len(remote) == 0) {
			err = core.Errorf(core.CategoryCorruptData,
				"relic %s: the local and fetched tips have not diverged, so there is nothing to replay", request.RelicID)
		}
		if err != nil {
			outcomes[index].Err = err
			continue
		}
		divergences[index] = divergence{remote: remote, at: len(heads), locals: len(local), remoteAt: len(remoteHeads)}
		for _, commit := range remote {
			remoteHeads = append(remoteHeads, core.RelicHead{RelicID: request.RelicID, ObjectID: commit})
		}
		heads = append(heads, core.RelicHead{RelicID: request.RelicID, ObjectID: base})
		for _, commit := range local {
			heads = append(heads, core.RelicHead{RelicID: request.RelicID, ObjectID: commit})
		}
		heads = append(heads, core.RelicHead{RelicID: request.RelicID, ObjectID: request.Remote})
	}
	if len(heads) == 0 {
		return outcomes
	}
	commits, errs := r.readRelicCommitsPartial(ctx, config, heads)
	remoteCommits, remoteErrs := r.readRelicCommitDocuments(ctx, config, remoteHeads)

	objects := r.newRelicReplayObjects()
	defer objects.close()
	for index, request := range requests {
		if outcomes[index].Err != nil {
			continue
		}
		divergence := divergences[index]
		end := divergence.at + divergence.locals + 2
		var err error
		for _, readErr := range errs[divergence.at:end] {
			if readErr != nil {
				err = readErr
				break
			}
		}
		if err != nil {
			outcomes[index].Err = namedRelicError(request.RelicID, err)
			continue
		}
		remotePacks := make([]core.RelicOperationPack, len(divergence.remote))
		for offset := range divergence.remote {
			if err = remoteErrs[divergence.remoteAt+offset]; err != nil {
				break
			}
			remotePacks[offset] = remoteCommits[divergence.remoteAt+offset].Operation
		}
		if err != nil {
			outcomes[index].Err = namedRelicError(request.RelicID, err)
			continue
		}
		outcomes[index] = r.replayRelic(ctx, objects, request, commits[divergence.at:end], remotePacks, nil, false)
	}
	flushReplayedRelics(ctx, objects, outcomes)
	return outcomes
}

// flushReplayedRelics writes every object the pass's replays hold. If that
// fails, each outcome that names an unwritten commit fails with it, so no ref
// moves to one; an outcome that wrote nothing stands.
func flushReplayedRelics(ctx context.Context, objects *relicReplayObjects, outcomes []relicReconcileOutcome) {
	held := make([]bool, len(outcomes))
	for index, outcome := range outcomes {
		held[index] = outcome.Err == nil && objects.holds(outcome.Next)
	}
	err := objects.flush(ctx)
	if err == nil {
		return
	}
	for index, outcome := range outcomes {
		if held[index] {
			outcomes[index] = relicReconcileOutcome{RelicID: outcome.RelicID, Err: namedRelicError(outcome.RelicID, err)}
		}
	}
}

// replayRelic replays one relic. read is the commit the local commits build
// on, then the local commits oldest first, then the fetched tip; remotePacks
// are the packs of origin's own commits, which origin holds with their
// content. listed is operation IDs origin holds without their content, those
// a checkpoint on either side lists as replaced: a local operation with one
// of those IDs counts as held, since an operation ID is used once.
//
// Each pack is written in the fetched tip's history generation. Within one
// generation that changes nothing; across a checkpoint it is what puts a
// local change from the old history onto the new one. aboveDroppedCheckpoint
// is set when the local commits build on this clone's own unpublished
// checkpoint, which gives way to origin's history: a stale body save made
// above it is still merged (mergeReplayedBodies).
func (r *Repository) replayRelic(
	ctx context.Context,
	objects *relicReplayObjects,
	request relicReconcileRequest,
	read []RelicCommit,
	remotePacks []core.RelicOperationPack,
	listed []string,
	aboveDroppedCheckpoint bool,
) relicReconcileOutcome {
	relicID := request.RelicID
	fail := func(err error) relicReconcileOutcome {
		return relicReconcileOutcome{RelicID: relicID, Err: namedRelicError(relicID, err)}
	}
	base, locals, tip := read[0], read[1:len(read)-1], read[len(read)-1]

	// A replay reuses the blobs of the local commits, so each has to follow
	// from its parent as a read of it would demand. This reads nothing more.
	for index := range locals {
		parent := &base
		if index > 0 {
			parent = &locals[index-1]
		}
		if err := r.VerifyRelicTransition(ctx, parent, locals[index], false); err != nil {
			return fail(err)
		}
	}

	held := map[string]core.RelicOperation{}
	for _, pack := range remotePacks {
		for _, operation := range pack.Operations {
			held[operation.ID] = operation
		}
	}
	if len(listed) > 0 {
		replaced := make(map[string]struct{}, len(listed))
		for _, id := range listed {
			replaced[id] = struct{}{}
		}
		for _, local := range locals {
			for _, operation := range local.Operation.Operations {
				if _, isListed := replaced[operation.ID]; isListed {
					if _, holds := held[operation.ID]; !holds {
						held[operation.ID] = operation
					}
				}
			}
		}
	}

	outcome := relicReconcileOutcome{RelicID: relicID}
	parent := tip
	var replayed []core.RelicOperationPack
	var met relicReplayConflicts
	setAside := map[string]bool{}
	for index, source := range locals {
		sourceParent := base
		if index > 0 {
			sourceParent = locals[index-1]
		}
		pack := source.Operation
		pack.HistoryGeneration = parent.Record.State.History.Generation
		step, err := core.PlanRelicReplay(parent.Record, pack, core.RelicReplayInput{
			Held: held, SameBody: sameRelicBodies(parent, source, pack),
			SameBase: sameRelicBodies(parent, sourceParent, pack),
			SetAside: setAside,
			Source:   &source.Record, SourceParent: &sourceParent.Record,
			// The fetched tip is origin's last word on the relic. A
			// deletion standing on a parent past a live tip is one this
			// replay wrote from a local pack.
			DeletedHere: parent.Record.State.Relic.Deleted && !tip.Record.State.Relic.Deleted,
		})
		if err != nil {
			return fail(err)
		}
		if step.Conflict != nil {
			// A relic the remote deleted, or a link from a dropped part:
			// nothing from here on is written.
			conflict := *step.Conflict
			conflict.Unreplayed = len(locals) - index
			conflict.Unapplied = relicUnappliedOperations(locals[index:], step.ConflictOperation, held)
			met.list = append(met.list, relicReplayConflict{conflict: conflict, sourceParent: sourceParent})
			break
		}
		if step.Skip {
			outcome.Skipped++
			continue
		}
		if len(step.Pack.Operations) > 0 {
			// A save from a version whose text stands is rebased onto it.
			pack = step.Pack
		}
		replay := pack
		replay.LogicalClock = parent.Record.State.LogicalClock + 1
		record := step.Record
		aside := step.SetAside
		var merged relicReplayMerges
		if step.Merges != nil {
			merged, err = r.mergeReplayedBodies(ctx, objects, parent, source, sourceParent, pack, step.Merges, aboveDroppedCheckpoint)
			if err != nil {
				return fail(err)
			}
			replay, record = merged.pack, merged.record
			aside = append(aside, merged.refused...)
		}
		for _, entry := range aside {
			met.note(entry, source, sourceParent, held)
			if entry.Type == core.RelicConflictBody {
				setAside[entry.Part] = true
			}
		}

		// A pack holding a change the conflict set aside is written even when
		// nothing else in it changes the relic, so the history records the
		// change as not applied. A later replay of that pack, before it is
		// published, sets nothing aside and skips it like any other pack that
		// changes nothing; the parked tip still holds what it saved.
		written, warnings, err := r.writeReplayedRelic(ctx, objects, parent, source, sourceParent, replay, record,
			merged.texts, merged.inputs, len(aside) > 0)
		if err != nil {
			return fail(err)
		}
		warnings = append(warnings, merged.warnings...)
		if written.ObjectID == parent.ObjectID {
			// The pack changes neither the state nor any part's content.
			outcome.Skipped++
			continue
		}
		outcome.Replayed++
		outcome.Warnings = append(outcome.Warnings, warnings...)
		replayed = append(replayed, replay)
		parent = written
	}

	outcome.Next = parent.ObjectID
	if len(met.list) > 0 {
		outcome.Conflicts = met.conflicts(locals[len(locals)-1], parent)
		outcome.ParkedHead = request.Local
	}
	outcome.Warnings = append(outcome.Warnings, core.RelicRemovedPartWarnings(relicID, replayed, remotePacks, parent.Record)...)
	outcome.Warnings = append(outcome.Warnings, core.RelicOverLimitWarnings(relicID, tip.Record, parent.Record)...)
	if len(outcome.Warnings) == 0 {
		outcome.Warnings = nil
	}
	return outcome
}

// relicReplayConflict is one conflict a replay met, with the parent of the
// local commit that raised it: a body conflict's base is that commit's body.
type relicReplayConflict struct {
	conflict     core.RelicConflict
	sourceParent RelicCommit
}

// relicReplayConflicts gathers the conflicts one replay meets, one per part
// and kind, each with the operations set aside after the one it names.
type relicReplayConflicts struct {
	list   []relicReplayConflict
	byPart map[string]int
}

// note records an operation the replay of source set aside: it raises the
// part's conflict the first time, and is listed as unapplied under it after
// that. An operation the remote already holds is not listed.
func (met *relicReplayConflicts) note(entry core.RelicSetAside, source, sourceParent RelicCommit, held map[string]core.RelicOperation) {
	if met.byPart == nil {
		met.byPart = map[string]int{}
	}
	key := string(entry.Type) + "\x00" + entry.Part
	at, found := met.byPart[key]
	if !found {
		if entry.Conflict == nil {
			return
		}
		met.byPart[key] = len(met.list)
		met.list = append(met.list, relicReplayConflict{conflict: *entry.Conflict, sourceParent: sourceParent})
		return
	}
	if _, holds := held[entry.Operation]; holds {
		return
	}
	for _, operation := range source.Operation.Operations {
		if operation.ID == entry.Operation {
			met.list[at].conflict.Unapplied = append(met.list[at].conflict.Unapplied, core.RelicUnappliedOperation{
				OperationID: operation.ID, Operation: operation.Type, Commit: source.ObjectID,
			})
			return
		}
	}
}

// conflicts returns the conflicts met, each body conflict with its three
// versions: the body its save started from, the one at the parked local tip
// and the one that stands at the replay's last commit, with the reason the
// replay gave.
func (met *relicReplayConflicts) conflicts(local, stands RelicCommit) []core.RelicConflict {
	conflicts := make([]core.RelicConflict, len(met.list))
	for index, item := range met.list {
		conflict := item.conflict
		if conflict.Type == core.RelicConflictBody {
			body := relicBodyConflictAt(item.sourceParent, local, stands, conflict.Part)
			if conflict.Body != nil {
				body.Reason, body.Overlaps = conflict.Body.Reason, conflict.Body.Overlaps
			}
			conflict.Body = body
		}
		conflicts[index] = conflict
	}
	return conflicts
}

// relicUnappliedOperations lists, oldest first, the operations of the local
// commits a stopped replay did not apply: every one but named, the operation
// the conflict names, and those the fetched history already holds.
func relicUnappliedOperations(stopped []RelicCommit, named string, held map[string]core.RelicOperation) []core.RelicUnappliedOperation {
	var unapplied []core.RelicUnappliedOperation
	for _, commit := range stopped {
		for _, operation := range commit.Operation.Operations {
			if _, holds := held[operation.ID]; holds || operation.ID == named {
				continue
			}
			unapplied = append(unapplied, core.RelicUnappliedOperation{
				OperationID: operation.ID, Operation: operation.Type, Commit: commit.ObjectID,
			})
		}
	}
	return unapplied
}

// sameRelicBodies says, for each part the pack saves a body for, whether the
// body the local commit (source) stores for it is the one parent stores: the
// same blob under the same stored format label. Given the local commit's
// parent as source, it says whether each save started from the text that
// stands.
func sameRelicBodies(parent, source RelicCommit, pack core.RelicOperationPack) map[string]bool {
	same := map[string]bool{}
	for _, operation := range pack.Operations {
		if operation.Type != core.RelicOperationPartBodySet && operation.Type != core.RelicOperationPartBodyMerge {
			continue
		}
		saved, savedOK := relicBodyVersionAt(source, operation.Part)
		current, currentOK := relicBodyVersionAt(parent, operation.Part)
		same[operation.Part] = savedOK && currentOK && saved.Object == current.Object && saved.Format == current.Format
	}
	return same
}

// relicReplayMerges is what merging one pack's stale body saves produced:
// the pack with its merges appended and its fold, the merged texts and the
// other side's blob of each merge by merge ID, and a warning per merge.
// refused lists the stale saves of each part that could not be merged, in
// part order, the first of each carrying its body conflict.
type relicReplayMerges struct {
	pack     core.RelicOperationPack
	record   core.RelicRecord
	texts    map[string][]byte
	inputs   map[string]RelicMergeObject
	warnings []core.Warning
	refused  []core.RelicSetAside
}

// mergeReplayedBodies merges each stale body save PlanRelicReplay found in
// pack, recorded in source on top of sourceParent, onto parent:
//
//  1. A source in another history generation than parent's is base-dropped:
//     a compaction lies between them, and the version it started from is not
//     trusted to be shared (story 12 adopts such a history). The exception is
//     a source above this clone's own unpublished checkpoint, dropped for
//     origin's history (aboveDroppedCheckpoint): the checkpoint compacted a
//     tip origin's history holds, so the version a save made above it started
//     from is shared, or is a local one the replay carries, and its text is in
//     the source parent. Such a source is base-dropped only when the source
//     parent holds no body for the part.
//  2. Each need's labels are judged, and the three texts of every need not
//     refused are read in one Git batch.
//  3. Each is merged in part order; one that cannot be is a body conflict,
//     its stale saves are set aside, and the others are still merged.
//  4. A merged text equal to parent's records no merge, so the stale save
//     replays as one the fold ignores; every other one appends a
//     part.body.merge, and the pack is folded at parent's next clock, with
//     the saves of a refused part ignored by the fold.
//
// No text is read for a need refused on its labels or its generation, and
// nothing is written here.
func (r *Repository) mergeReplayedBodies(
	ctx context.Context,
	objects *relicReplayObjects,
	parent, source, sourceParent RelicCommit,
	pack core.RelicOperationPack,
	needs []core.RelicBodyMergeNeed,
	aboveDroppedCheckpoint bool,
) (relicReplayMerges, error) {
	relicID := parent.Record.State.RelicID
	result := relicReplayMerges{texts: map[string][]byte{}, inputs: map[string]RelicMergeObject{}}
	refuse := func(need core.RelicBodyMergeNeed, reason core.RelicMergeReason, overlaps []core.LineMergeOverlap) {
		for _, save := range need.StaleSaves {
			aside := core.RelicSetAside{Type: core.RelicConflictBody, Part: need.Part, Operation: save}
			if save == need.Stale {
				aside.Conflict = &core.RelicConflict{RelicID: relicID, Type: core.RelicConflictBody, Part: need.Part,
					Body: &core.RelicBodyConflict{Reason: reason, Overlaps: overlaps}}
			}
			result.refused = append(result.refused, aside)
		}
	}
	differentGeneration := source.Operation.HistoryGeneration != parent.Record.State.History.Generation
	var readable []core.RelicBodyMergeNeed
	for _, need := range needs {
		switch {
		case sourceParent.Record.State.History.Generation != source.Record.State.History.Generation,
			differentGeneration && (!aboveDroppedCheckpoint || need.Ancestor.Version == ""):
			refuse(need, core.RelicMergeBaseDropped, nil)
		default:
			if reason := core.CheckRelicBodyMerge(need); reason != "" {
				refuse(need, reason, nil)
				continue
			}
			readable = append(readable, need)
		}
	}
	texts, err := r.readRelicMergeTexts(ctx, objects, relicID, parent, source, sourceParent, readable)
	if err != nil {
		return relicReplayMerges{}, err
	}
	var operations []core.RelicOperation
	for index, need := range readable {
		merged, reason, overlaps := core.MergeRelicBody(need, texts[index])
		if reason != "" {
			refuse(need, reason, overlaps)
			continue
		}
		if bytes.Equal(merged, texts[index].Current) {
			continue
		}
		operation := core.RelicBodyMergeOperation(relicID, need, merged, pack.WallTime)
		operations = append(operations, operation)
		other := source.Parts[need.Part]
		result.texts[operation.ID] = merged
		result.inputs[operation.ID] = RelicMergeObject{Blob: other.Body, Bytes: other.BodyBytes}
		result.warnings = append(result.warnings, core.RelicBodyMergedWarning(relicID, r.remote(), operation))
	}
	// The refusals were met in two passes; the conflicts are reported in
	// part order, as the needs are.
	sort.SliceStable(result.refused, func(i, j int) bool { return result.refused[i].Part < result.refused[j].Part })
	result.pack, result.record, err = core.AppendRelicBodyMerges(parent.Record, pack, operations)
	if err != nil {
		return relicReplayMerges{}, err
	}
	return result, nil
}

// readRelicMergeTexts reads the three texts of each need, the source parent's,
// parent's and the source's body of its part, through the pass's read
// process, each within the limit for one body.
func (r *Repository) readRelicMergeTexts(
	ctx context.Context,
	objects *relicReplayObjects,
	relicID string,
	parent, source, sourceParent RelicCommit,
	needs []core.RelicBodyMergeNeed,
) ([]core.RelicBodyMergeTexts, error) {
	if len(needs) == 0 {
		return nil, nil
	}
	type wanted struct{ part, side, blob string }
	var asked []wanted
	var blobs []string
	for _, need := range needs {
		for _, side := range []struct {
			name   string
			commit RelicCommit
		}{{"ancestor", sourceParent}, {"current", parent}, {"other", source}} {
			blob := side.commit.Parts[need.Part].Body
			if blob == "" {
				return nil, corruptRelic(relicID, "commit %s has no body for part %s, which its state records",
					side.commit.ObjectID, need.Part)
			}
			asked = append(asked, wanted{need.Part, side.name, blob})
			blobs = append(blobs, blob)
		}
	}
	read, err := objects.read(ctx, blobs, core.MaxRelicBodyBytes, "cannot read relic bodies to merge from Git batch")
	if err != nil {
		return nil, err
	}
	contents := make([][]byte, len(asked))
	for index, item := range asked {
		object := read[index]
		switch {
		case object.missing || object.kind != "blob":
			return nil, corruptRelic(relicID, "part %s: the %s body %s is missing from Git or is not a blob", item.part, item.side, item.blob)
		case object.refused != nil:
			return nil, corruptRelic(relicID, "part %s: the %s body is %d bytes, over the %d byte limit for a body",
				item.part, item.side, object.size, core.MaxRelicBodyBytes)
		}
		contents[index] = object.contents
	}
	texts := make([]core.RelicBodyMergeTexts, len(needs))
	for index := range needs {
		texts[index] = core.RelicBodyMergeTexts{
			Ancestor: contents[3*index], Current: contents[3*index+1], Other: contents[3*index+2],
		}
	}
	return texts, nil
}

// relicBodyVersionAt describes the body a commit stores for a part, without
// its content. ok is false when the part has no body there.
func relicBodyVersionAt(commit RelicCommit, partID string) (version core.RelicBodyVersion, ok bool) {
	part, listed := commit.Record.State.Relic.Part(partID)
	if !listed || part.Body == nil {
		return core.RelicBodyVersion{}, false
	}
	return core.RelicBodyVersion{
		Version: part.Body.Version,
		Format:  part.Body.Format,
		Bytes:   part.Body.Bytes,
		Object:  commit.Parts[partID].Body,
	}, true
}

// relicBodyConflictAt describes a body conflict's three versions: the shared
// commit's, which is nil when the part had no body there, the local tip's and
// the one that stands.
func relicBodyConflictAt(base, local, stands RelicCommit, partID string) *core.RelicBodyConflict {
	conflict := &core.RelicBodyConflict{}
	if version, ok := relicBodyVersionAt(base, partID); ok {
		conflict.Base = &version
	}
	conflict.Ours, _ = relicBodyVersionAt(local, partID)
	conflict.Theirs, _ = relicBodyVersionAt(stands, partID)
	return conflict
}

// writeReplayedRelic writes the commit that records pack on top of parent,
// with record as its state, and returns it with its parts. source is the local
// commit the pack was first recorded in and sourceParent that commit's parent;
// their blobs are reused wherever they are still right, so no body is read:
//
//   - A body the fold applied, and a new part's fields.json, are source's.
//   - An existing part's fields.json, when the pack sets or clears a field of
//     it, is source's when sourceParent and parent hold the same fields.json
//     for the part. Otherwise both sides changed the part's fields, and it is
//     parent's fields.json, read under the object ceiling, with the pack's
//     field operations applied, written in the stored form.
//   - Every other part keeps parent's subtree.
//   - A body whose version is a merge of merged, which maps each merge this
//     replay appended to its text, is that text, written as a new blob.
//
// The commit's merges tree holds one entry per part.body.merge of pack: the
// blob inputs gives for a merge this replay appended, which is source's body
// and so already stored, and source's own entry for a merge source already
// held. No text is copied.
//
// Fields combined that way may pass their total. They are written all the
// same and returned with a warning, since two honest edits can pass it
// together. Fields a reader would refuse, a value over its own limit or a form
// no writer stores, are an error, and then nothing is written.
//
// A pack that changes neither the state, leaving the logical clock and the
// time of the last change aside, nor any part's subtree writes nothing, and
// parent itself is returned, unless keep is set: the pack holds a change a
// conflict set aside, which the history records all the same.
func (r *Repository) writeReplayedRelic(
	ctx context.Context,
	objects *relicReplayObjects,
	parent RelicCommit,
	source RelicCommit,
	sourceParent RelicCommit,
	pack core.RelicOperationPack,
	record core.RelicRecord,
	merged map[string][]byte,
	inputs map[string]RelicMergeObject,
	keep bool,
) (RelicCommit, []core.Warning, error) {
	relicID := record.State.RelicID
	if err := core.ValidateRelicCheckpoint(&parent.Record, pack, record); err != nil {
		if core.CategoryOf(err) == core.CategoryNewerWriter {
			return RelicCommit{}, nil, err
		}
		return RelicCommit{}, nil, corruptRelic(relicID, "%s", err.Error())
	}

	named := make(map[string]struct{})
	for _, partID := range core.RelicPartsNamedBy(pack) {
		named[partID] = struct{}{}
	}
	fieldsEdited := relicPartsWithFieldOperations(pack, record.State.Relic)
	parts := make(map[string]RelicPartObjects, len(record.State.Relic.Parts))
	var combine []string
	var mergedParts []string
	for _, part := range record.State.Relic.Parts {
		before, existed := parent.Parts[part.ID]
		if _, isNamed := named[part.ID]; !isNamed {
			if !existed {
				return RelicCommit{}, nil, corruptRelic(relicID, "commit %s has no subtree for part %s", parent.ObjectID, part.ID)
			}
			parts[part.ID] = before
			continue
		}
		objects := before
		saved, inSource := source.Parts[part.ID]
		_, isEdited := fieldsEdited[part.ID]
		switch {
		case !existed:
			if !inSource {
				return RelicCommit{}, nil, corruptRelic(relicID,
					"commit %s does not hold part %s, which its pack adds", source.ObjectID, part.ID)
			}
			objects.Fields, objects.FieldsBytes = saved.Fields, saved.FieldsBytes
		case isEdited:
			if previous, ok := sourceParent.Parts[part.ID]; ok && inSource && previous.Fields == before.Fields {
				objects.Fields, objects.FieldsBytes = saved.Fields, saved.FieldsBytes
			} else {
				combine = append(combine, part.ID)
			}
		}

		objects.Body, objects.BodyBytes = "", 0
		if part.Body != nil {
			_, isMerged := merged[part.Body.Version]
			switch {
			case isMerged:
				// Written below, once the merged text is stored.
				objects.Body, objects.BodyBytes = "", int64(len(merged[part.Body.Version]))
				mergedParts = append(mergedParts, part.ID)
			case core.RelicBodySavedBy(&parent.Record, pack, record, part.ID):
				stored, listed := source.Record.State.Relic.Part(part.ID)
				if !inSource || !listed || stored.Body == nil || stored.Body.Version != part.Body.Version || saved.Body == "" {
					return RelicCommit{}, nil, corruptRelic(relicID,
						"commit %s does not hold the body of part %s that its pack saves", source.ObjectID, part.ID)
				}
				objects.Body, objects.BodyBytes = saved.Body, saved.BodyBytes
			case existed && before.Body != "":
				objects.Body, objects.BodyBytes = before.Body, before.BodyBytes
			default:
				return RelicCommit{}, nil, corruptRelic(relicID,
					"commit %s has no body for part %s, which the replayed relic records", parent.ObjectID, part.ID)
			}
		}
		parts[part.ID] = objects
	}

	// Fields both sides changed are combined, and checked as a reader would
	// check them, before anything is written.
	var warnings []core.Warning
	var fieldBlobs [][]byte
	var fieldParts []string
	if len(combine) > 0 {
		stored, err := r.readRelicFieldsBlobs(ctx, objects, relicID, parent, combine)
		if err != nil {
			return RelicCommit{}, nil, err
		}
		for index, partID := range combine {
			previous, err := core.DecodeRelicFieldsDocument(stored[index])
			if err != nil {
				return RelicCommit{}, nil, corruptRelic(relicID, "part %s: its %s is invalid: %v", partID, relicFieldsPath, err)
			}
			encoded, err := encodeRelicPartFields(partID, core.ApplyRelicFields(previous.Fields, partID, pack.Operations))
			if err == nil {
				_, err = core.DecodeRelicFieldsDocument(encoded)
			}
			if err != nil {
				return RelicCommit{}, nil, corruptRelic(relicID,
					"the fields of part %s cannot be combined with the fields from the other side: %v", partID, err)
			}
			if bytes.Equal(encoded, stored[index]) {
				continue
			}
			// Any part this replay rewrites with fields over the total warns,
			// whether the replay crossed the total, grew a part already over
			// it, or shrank one that is still over it: the warning is about
			// the bytes this replay wrote, not about a change in size.
			if len(encoded) > core.MaxRelicPartFieldsBytes {
				warnings = append(warnings, core.RelicFieldsOverLimitWarning(relicID, partID, int64(len(encoded))))
			}
			fieldBlobs = append(fieldBlobs, encoded)
			fieldParts = append(fieldParts, partID)
		}
	}

	changedSubtree := len(fieldBlobs) > 0 || len(mergedParts) > 0
	for partID := range named {
		objects, listed := parts[partID]
		before, existed := parent.Parts[partID]
		if listed && (!existed || objects.Fields != before.Fields || objects.Body != before.Body) {
			changedSubtree = true
		}
	}
	if !keep && !changedSubtree && !relicRecordChanged(parent.Record, record) {
		return parent, nil, nil
	}

	blobs := make([][]byte, 0, 3+len(fieldBlobs))
	for _, document := range []any{pack, record.State, record.Links} {
		encoded, err := core.EncodeDocument(document)
		if err != nil {
			return RelicCommit{}, nil, corruptRelic(relicID, "the replayed commit cannot be encoded: %v", err)
		}
		if len(encoded) > MaxObjectBytes {
			return RelicCommit{}, nil, corruptRelic(relicID,
				"the replayed commit's documents are %d bytes; the limit for one stored object is %d bytes", len(encoded), MaxObjectBytes)
		}
		blobs = append(blobs, encoded)
	}
	blobs = append(blobs, fieldBlobs...)
	for _, partID := range mergedParts {
		part, _ := record.State.Relic.Part(partID)
		blobs = append(blobs, merged[part.Body.Version])
	}
	blobIDs, err := objects.blobs(ctx, blobs)
	if err != nil {
		return RelicCommit{}, nil, err
	}
	for index, partID := range fieldParts {
		objects := parts[partID]
		objects.Fields, objects.FieldsBytes = blobIDs[3+index], int64(len(fieldBlobs[index]))
		parts[partID] = objects
	}
	for index, partID := range mergedParts {
		objects := parts[partID]
		objects.Body = blobIDs[3+len(fieldBlobs)+index]
		parts[partID] = objects
	}
	mergeEntries, err := relicReplayedMergeEntries(relicID, source, pack, inputs)
	if err != nil {
		return RelicCommit{}, nil, err
	}

	// A part gets a new subtree when one of its blobs changed.
	var subtrees [][]relicTreeEntry
	var subtreeParts []string
	for _, part := range record.State.Relic.Parts {
		objects := parts[part.ID]
		before, existed := parent.Parts[part.ID]
		if existed && objects.Fields == before.Fields && objects.Body == before.Body {
			continue
		}
		entries := []relicTreeEntry{{mode: regularBlobMode, kind: "blob", objectID: objects.Fields, name: relicFieldsPath}}
		if objects.Body != "" {
			entries = append(entries, relicTreeEntry{mode: regularBlobMode, kind: "blob", objectID: objects.Body, name: relicBodyPath})
		}
		subtrees = append(subtrees, entries)
		subtreeParts = append(subtreeParts, part.ID)
	}
	if len(subtrees) > 0 {
		treeIDs, err := objects.trees(ctx, subtrees)
		if err != nil {
			return RelicCommit{}, nil, err
		}
		for index, partID := range subtreeParts {
			objects := parts[partID]
			objects.Tree = treeIDs[index]
			parts[partID] = objects
		}
	}

	top := []relicTreeEntry{
		{mode: regularBlobMode, kind: "blob", objectID: blobIDs[0], name: relicOperationPath},
		{mode: regularBlobMode, kind: "blob", objectID: blobIDs[1], name: relicStatePath},
		{mode: regularBlobMode, kind: "blob", objectID: blobIDs[2], name: relicLinksPath},
	}
	if len(record.State.Relic.Parts) > 0 {
		entries := make([]relicTreeEntry, 0, len(record.State.Relic.Parts))
		for _, part := range record.State.Relic.Parts {
			entries = append(entries, relicTreeEntry{mode: mktreeSubtreeMode, kind: "tree", objectID: parts[part.ID].Tree, name: part.ID})
		}
		partsTree, err := objects.trees(ctx, [][]relicTreeEntry{entries})
		if err != nil {
			return RelicCommit{}, nil, err
		}
		top = append(top, relicTreeEntry{mode: mktreeSubtreeMode, kind: "tree", objectID: partsTree[0], name: relicPartsPath})
	}
	if len(mergeEntries) > 0 {
		names := make([]string, 0, len(mergeEntries))
		for name := range mergeEntries {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := make([]relicTreeEntry, 0, len(names))
		for _, name := range names {
			entries = append(entries, relicTreeEntry{mode: regularBlobMode, kind: "blob", objectID: mergeEntries[name].Blob, name: name})
		}
		mergesTree, err := objects.trees(ctx, [][]relicTreeEntry{entries})
		if err != nil {
			return RelicCommit{}, nil, err
		}
		top = append(top, relicTreeEntry{mode: mktreeSubtreeMode, kind: "tree", objectID: mergesTree[0], name: relicMergesPath})
	}
	tree, err := objects.trees(ctx, [][]relicTreeEntry{top})
	if err != nil {
		return RelicCommit{}, nil, err
	}

	written := RelicCommit{Parent: parent.ObjectID, Operation: pack, Record: record, Parts: parts, Merges: mergeEntries}
	// The commit has to pass what a read of it checks; this costs no Git
	// process, and a commit that fails is never written.
	if err := r.VerifyRelicTransition(ctx, &parent, written, false); err != nil {
		return RelicCommit{}, nil, err
	}
	written.ObjectID, err = objects.commit(ctx, tree[0], parent.ObjectID, "replay relic "+relicID, pack.Actor.ID, source.ObjectID)
	if err != nil {
		return RelicCommit{}, nil, err
	}
	return written, warnings, nil
}

// relicReplayedMergeEntries is the merges tree of a replayed commit, by
// merge ID: inputs' entry for each merge the replay appended, and source's
// own for each merge source already recorded. It is nil when pack holds no
// merge. A merge neither holds is an error: its other text would be lost.
func relicReplayedMergeEntries(
	relicID string,
	source RelicCommit,
	pack core.RelicOperationPack,
	inputs map[string]RelicMergeObject,
) (map[string]RelicMergeObject, error) {
	ids := relicPackMergeIDs(pack)
	if len(ids) == 0 {
		return nil, nil
	}
	entries := make(map[string]RelicMergeObject, len(ids))
	for _, id := range ids {
		if entry, appended := inputs[id]; appended {
			entries[id] = entry
			continue
		}
		entry, held := source.Merges[id]
		if !held {
			return nil, corruptRelic(relicID, "commit %s does not hold %s/%s for the merge its pack records",
				source.ObjectID, relicMergesPath, id)
		}
		entries[id] = entry
	}
	return entries, nil
}

// relicRecordChanged reports whether next records any change from previous,
// in its state or its links, beyond the logical clock and the time of the
// last change, which every pack moves.
func relicRecordChanged(previous, next core.RelicRecord) bool {
	next.State.LogicalClock = previous.State.LogicalClock
	next.State.Relic.UpdatedAt = previous.State.Relic.UpdatedAt
	for _, documents := range [][2]any{{previous.State, next.State}, {previous.Links, next.Links}} {
		before, errBefore := core.EncodeDocument(documents[0])
		after, errAfter := core.EncodeDocument(documents[1])
		if errBefore != nil || errAfter != nil || !bytes.Equal(before, after) {
			return true
		}
	}
	return false
}

// readRelicFieldsBlobs reads the fields.json commit stores for each part,
// through the pass's read process, each under the ceiling for one stored
// object.
func (r *Repository) readRelicFieldsBlobs(
	ctx context.Context,
	objects *relicReplayObjects,
	relicID string,
	commit RelicCommit,
	partIDs []string,
) ([][]byte, error) {
	blobs := make([]string, len(partIDs))
	for index, partID := range partIDs {
		blobs[index] = commit.Parts[partID].Fields
	}
	read, err := objects.read(ctx, blobs, MaxObjectBytes, "cannot read relic part fields from Git batch")
	if err != nil {
		return nil, err
	}
	contents := make([][]byte, len(partIDs))
	for index, partID := range partIDs {
		object := read[index]
		switch {
		case object.missing:
			return nil, corruptRelic(relicID, "part %s: its %s is missing from Git", partID, relicFieldsPath)
		case object.kind != "blob":
			return nil, corruptRelic(relicID, "part %s: its %s is not a blob", partID, relicFieldsPath)
		case object.size > MaxObjectBytes:
			return nil, corruptRelic(relicID, "part %s: its %s is %d bytes; the limit is %d bytes",
				partID, relicFieldsPath, object.size, MaxObjectBytes)
		case object.refused != nil:
			return nil, object.refused
		}
		contents[index] = object.contents
	}
	return contents, nil
}

// Two tips of one relic in different history generations meet when either
// side compacted it, which is a parentless history.checkpoint that opens a
// new generation:
//
//	origin   K' ── e1              this clone   C1 ── C2 ── C3 ── l1
//	         (checkpoint of C3)                 (the old generation)
//
// They share no commit, so replay cannot find a base by ancestry. What ties
// them is the checkpoint's list of the operations it replaced: an operation
// ID is used once, so a commit whose operations a checkpoint lists, or that
// the other side's chain holds, is a change both sides have.
// reconcileCompactedRelics settles each such pair by the first rule that
// applies:
//
//  1. This clone's tip is rooted at a checkpoint that accounts for every
//     operation on origin's chain (relicSides.localAccountsForRemote): it
//     waits for its leased push, and nothing moves.
//  2. Origin's tip is rooted at a checkpoint (adoption). Local commits that
//     origin's list or chain holds are dropped; the rest, from the first one
//     origin lacks, are replayed onto origin's tip. With none left, the ref
//     moves to origin's tip.
//  3. This clone's tip is rooted at a checkpoint origin never received, and
//     origin's tip descends from the tip it replaced (compactedFrom): origin
//     moved on with changes the checkpoint lacks. The local commits above
//     the checkpoint are replayed onto origin's tip and the checkpoint is left
//     unreachable, with the relic-compaction-dropped warning. Origin's chain
//     reaches compactedFrom, so it holds every operation the checkpoint
//     listed, and nothing is lost.
//  4. Otherwise neither history accounts for the other, and the relic is
//     withheld as unrelated.
//
// A replay that stops parks the old local tip as any relic replay does.
// Wall-clock time decides nothing here: ancestry, generations and operation
// IDs do. Nothing moves a ref; each outcome is for the caller to apply.

// relicSides is both chains of a pair in different generations, oldest first,
// with their packs.
type relicSides struct {
	localChain, remoteChain []string
	localPacks, remotePacks []core.RelicOperationPack
}

// readRelicSides walks both chains of request in graph and reads their packs.
func (r *Repository) readRelicSides(
	ctx context.Context,
	config core.ProjectConfig,
	graph map[string][]string,
	request relicReconcileRequest,
) (relicSides, error) {
	var sides relicSides
	localChain, err := commitChain(graph, request.Local)
	if err != nil {
		return sides, corruptRelic(request.RelicID, "cannot walk the local history: %v", err)
	}
	remoteChain, err := commitChain(graph, request.Remote)
	if err != nil {
		return sides, corruptRelic(request.RelicID, "cannot walk the fetched history: %v", err)
	}
	sides.localChain, sides.remoteChain = oldestFirst(localChain), oldestFirst(remoteChain)
	if sides.localPacks, err = r.relicChainPacks(ctx, config, request.RelicID, sides.localChain); err != nil {
		return sides, err
	}
	if sides.remotePacks, err = r.relicChainPacks(ctx, config, request.RelicID, sides.remoteChain); err != nil {
		return sides, err
	}
	return sides, nil
}

// rootCheckpoint is the summary of the checkpoint a chain's packs are rooted
// at, if they are.
func rootCheckpoint(packs []core.RelicOperationPack) (core.RelicCheckpointData, bool) {
	if len(packs) == 0 {
		return core.RelicCheckpointData{}, false
	}
	return packs[0].Checkpoint()
}

// relicOperationSet is every operation ID of packs, with extra.
func relicOperationSet(packs []core.RelicOperationPack, extra []string) map[string]struct{} {
	set := make(map[string]struct{}, len(extra))
	for _, id := range extra {
		set[id] = struct{}{}
	}
	for _, pack := range packs {
		for _, operation := range pack.Operations {
			set[operation.ID] = struct{}{}
		}
	}
	return set
}

// localAccountsForRemote reports whether the local chain is rooted at a
// checkpoint and every pack on origin's chain is held by it: each operation is
// in that checkpoint's list or on the local chain, or is a body merge derived
// from one that is (relicPackHeldBy). That is the condition for publishing the
// local tip over origin's with a lease (Decision 20), and for a fetch to leave
// it waiting for that push. A checkpoint lists a save and not the merge
// another place recorded with it when the tasks moved, so without the derived
// rule origin's copy holding that merge would never be accounted for.
func (sides relicSides) localAccountsForRemote() bool {
	summary, ok := rootCheckpoint(sides.localPacks)
	if !ok {
		return false
	}
	accounted := relicOperationSet(sides.localPacks, summary.CompactedOperations)
	for _, pack := range sides.remotePacks {
		if !relicPackHeldBy(pack, accounted) {
			return false
		}
	}
	return true
}

// relicCannotCombine is the refusal for two histories of a relic neither of
// which accounts for the other.
func relicCannotCombine(relicID, remote string) error {
	return core.Errorf(core.CategoryCorruptData,
		"relic %s: cannot combine this clone's history of it with %s's: they share no commit, and no checkpoint on "+
			"either side accounts for the other's changes; it was left where it is and not published", relicID, remote)
}

// relicCompactionDroppedWarning says that this clone's unpublished checkpoint
// gave way to origin's history.
func relicCompactionDroppedWarning(relicID, remote string) core.Warning {
	return core.Warning{
		Code: core.WarningRelicCompactionDropped,
		Message: fmt.Sprintf("relic %s: this clone compacted it, but %s changed it before the checkpoint was published, "+
			"so the compaction was dropped and %s's history kept, with every change the checkpoint replaced and "+
			"this clone's later changes replayed onto it; run `workbook compact --relics` to compact it again",
			relicID, remote, remote),
	}
}

// reconcileCompactedRelics settles each pair, whose tips are in different
// history generations, as the comment above says, and returns one outcome per
// request in the same order. graph is classifyRelicHeads's. One relic's
// failure never fails another's.
func (r *Repository) reconcileCompactedRelics(
	ctx context.Context,
	config core.ProjectConfig,
	requests []relicReconcileRequest,
	graph map[string][]string,
) []relicReconcileOutcome {
	outcomes := make([]relicReconcileOutcome, len(requests))
	objects := r.newRelicReplayObjects()
	defer objects.close()
	for index, request := range requests {
		outcomes[index] = r.reconcileCompactedRelic(ctx, objects, config, request, graph)
	}
	flushReplayedRelics(ctx, objects, outcomes)
	return outcomes
}

func (r *Repository) reconcileCompactedRelic(
	ctx context.Context,
	objects *relicReplayObjects,
	config core.ProjectConfig,
	request relicReconcileRequest,
	graph map[string][]string,
) relicReconcileOutcome {
	relicID := request.RelicID
	fail := func(err error) relicReconcileOutcome {
		return relicReconcileOutcome{RelicID: relicID, Err: namedRelicError(relicID, err)}
	}
	unrelated := func() relicReconcileOutcome {
		return relicReconcileOutcome{RelicID: relicID, Err: relicCannotCombine(relicID, r.remote()), Unrelated: true}
	}
	sides, err := r.readRelicSides(ctx, config, graph, request)
	if err != nil {
		return fail(err)
	}
	local, localRooted := rootCheckpoint(sides.localPacks)
	remote, remoteRooted := rootCheckpoint(sides.remotePacks)

	switch {
	case sides.localAccountsForRemote():
		return relicReconcileOutcome{RelicID: relicID, AwaitsPublication: true}

	case remoteRooted:
		// Adoption: what origin holds is its checkpoint's list and its chain.
		held := relicOperationSet(sides.remotePacks, remote.CompactedOperations)
		first := -1
		for index, pack := range sides.localPacks {
			if summary, ok := pack.Checkpoint(); ok && index == 0 {
				// This clone's own checkpoint is no change of anyone's; what
				// it stands for is the operations it lists.
				for _, id := range summary.CompactedOperations {
					if _, found := held[id]; !found {
						return unrelated()
					}
				}
				continue
			}
			if !relicPackHeldBy(pack, held) {
				first = index
				break
			}
		}
		if first < 0 {
			return relicReconcileOutcome{RelicID: relicID, Next: request.Remote, Adopted: true}
		}
		if first == 0 {
			return unrelated()
		}
		outcome := r.replayAcrossGenerations(ctx, objects, config, request,
			sides.localChain[first-1:], sides.remotePacks, remote.CompactedOperations, false)
		outcome.Adopted = outcome.Err == nil
		return outcome

	case localRooted && graphReaches(graph, request.Remote, local.CompactedFrom):
		// Origin moved on from the tip this clone compacted. Its own commits
		// since then are what it holds with content; the list is the rest.
		above := sides.remotePacks
		for index, commit := range sides.remoteChain {
			if commit == local.CompactedFrom {
				above = sides.remotePacks[index+1:]
				break
			}
		}
		var outcome relicReconcileOutcome
		if len(sides.localChain) == 1 {
			outcome = relicReconcileOutcome{RelicID: relicID, Next: request.Remote}
		} else {
			outcome = r.replayAcrossGenerations(ctx, objects, config, request, sides.localChain, above, local.CompactedOperations, true)
		}
		if outcome.Err == nil {
			outcome.Dropped = true
			outcome.Warnings = append([]core.Warning{relicCompactionDroppedWarning(relicID, r.remote())}, outcome.Warnings...)
		}
		return outcome

	default:
		return unrelated()
	}
}

// relicPackHeldBy reports whether held holds the whole of pack: every
// operation is named in held, or is a body merge derived from one that is
// (core.RelicPackHeldBy).
func relicPackHeldBy(pack core.RelicOperationPack, held map[string]struct{}) bool {
	return core.RelicPackHeldBy(pack, func(id string) bool { _, found := held[id]; return found })
}

// replayAcrossGenerations replays chain[1:] onto request.Remote, with chain[0]
// as the commit they build on. remotePacks are what origin holds with
// content and listed what it holds by ID alone (replayRelic).
// aboveDroppedCheckpoint is replayRelic's.
func (r *Repository) replayAcrossGenerations(
	ctx context.Context,
	objects *relicReplayObjects,
	config core.ProjectConfig,
	request relicReconcileRequest,
	chain []string,
	remotePacks []core.RelicOperationPack,
	listed []string,
	aboveDroppedCheckpoint bool,
) relicReconcileOutcome {
	heads := make([]core.RelicHead, 0, len(chain)+1)
	for _, commit := range append(append([]string(nil), chain...), request.Remote) {
		heads = append(heads, core.RelicHead{RelicID: request.RelicID, ObjectID: commit})
	}
	commits, errs := r.readRelicCommitsPartial(ctx, config, heads)
	for _, err := range errs {
		if err != nil {
			return relicReconcileOutcome{RelicID: request.RelicID, Err: namedRelicError(request.RelicID, err)}
		}
	}
	return r.replayRelic(ctx, objects, request, commits, remotePacks, listed, aboveDroppedCheckpoint)
}

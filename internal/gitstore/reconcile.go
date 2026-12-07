package gitstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/dgoings/workbook/internal/core"
)

// reconciledRefPrefix holds the orphaned local tips that reconciliation
// replaced. The namespace sits outside taskRefPrefix, so every task-ref
// enumeration — including the one that builds a push refspec — ignores it and
// parked history stays local without a second exclusion rule.
const reconciledRefPrefix = "refs/workbook/reconciled/"

// maxParkedRefsPerTask bounds the settled parked tips kept per task: those
// whose every edit the task carries or replayed, which a reconciliation that
// stopped on nothing parks too. Keeping a few lets a person look at what a
// recent reconciliation replaced. A parked tip holding an edit the task lacks
// is not counted and never retired automatically, however many a task has:
// it is a person's work that only this clone holds, and it goes when a person
// dismisses it (see DismissSetAside and settledParkedRefs).
const maxParkedRefsPerTask = 3

// reconcileRequest is one divergent task: a validated local tip that origin
// does not contain, and the validated remote tip it must be replayed onto.
type reconcileRequest struct {
	TaskID string
	Local  core.Snapshot
	Remote core.Snapshot
}

// reconcileOutcome reports one task's replay. Head is the canonical value the
// caller must move the task ref to: the remote tip when every local operation
// was a no-op or the first one conflicted, and otherwise the last replayed
// commit. Conflict and Err are mutually exclusive and both leave Head at the
// furthest point replay reached before stopping. Merges lists the
// description.merge operations the replayed commits recorded whose merged text
// differs from the text they were merged onto, one per commit, oldest first:
// the merges a person is told about.
type reconcileOutcome struct {
	TaskID    string
	Head      string
	Parked    string
	ParkedRef string
	Replayed  int
	Skipped   int
	Snapshot  core.Snapshot
	Conflict  *core.Conflict
	Merges    []core.Operation
	// Dropped reports the local comment edits replay dropped because the
	// fetched history had removed their comments. Unlike Conflict it does not
	// stop replay, so it can accompany a clean outcome or a stopped one.
	Dropped *core.Conflict
	Err     error
}

// reconcileDivergentTasks replays each task's local-only operation packs onto
// its fetched remote tip and returns the resulting canonical head. It writes
// commit objects but never moves a ref: the caller applies every outcome in the
// same compare-and-swap transaction that performs ordinary fetch updates, so an
// interrupted run leaves unreferenced objects rather than a half-reconciled ref.
//
// graph must be the parent graph the head classification already produced, and
// dependencies must be the post-fetch dependency edges of every active task.
func (r *Repository) reconcileDivergentTasks(
	ctx context.Context,
	config core.ProjectConfig,
	graph map[string][]string,
	dependencies map[string][]string,
	requests []reconcileRequest,
) ([]reconcileOutcome, error) {
	outcomes := make([]reconcileOutcome, len(requests))
	if len(requests) == 0 {
		return outcomes, nil
	}
	if err := r.verifyIdentity(ctx); err != nil {
		return nil, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return nil, err
	}

	parked, err := r.nextParkedRefIndexes(ctx, config)
	if err != nil {
		return nil, err
	}

	// Reading every task's base and local-only commits through one batch keeps
	// the Git process count independent of how many tasks diverged.
	var heads []TaskHead
	spans := make([][]string, len(requests))
	for index, request := range requests {
		outcomes[index].TaskID = request.TaskID
		outcomes[index].Head = request.Remote.Head
		outcomes[index].Parked = request.Local.Head
		outcomes[index].Snapshot = request.Remote
		// Replay onto a history this build cannot fold is not hard, it is
		// undefined: the operations would have to be applied to a checkpoint
		// whose rules are unknown here. So it is refused before anything is
		// written, and refused in the direction that loses nothing — the
		// canonical ref is left exactly where it is, holding every local
		// operation, and the fetched tip stays in the tracking namespace until
		// a build that can fold it arrives. Nothing is parked, because nothing
		// was replaced.
		if err := refuseNewerWriterReplay(request); err != nil {
			outcomes[index].Err = err
			continue
		}
		base, localOnly, err := localOnlyCommits(graph, request)
		if err != nil {
			outcomes[index].Err = err
			continue
		}
		spans[index] = append([]string{base}, localOnly...)
		for _, objectID := range spans[index] {
			heads = append(heads, TaskHead{TaskID: request.TaskID, ObjectID: objectID})
		}
	}

	tips, err := r.readTaskHeadsPartial(ctx, config, heads)
	if err != nil {
		return nil, err
	}
	subjects, err := r.readCommitSubjects(ctx, heads)
	if err != nil {
		return nil, err
	}
	held, err := r.remoteOnlyOperations(ctx, graph, requests, spans)
	if err != nil {
		return nil, err
	}

	position := 0
	for index, request := range requests {
		span := spans[index]
		if span == nil {
			continue
		}
		read := tips[position : position+len(span)]
		position += len(span)
		if outcomes[index].Err != nil {
			continue
		}
		for _, tip := range read {
			if tip.Err != nil {
				outcomes[index].Err = tip.Err
				break
			}
		}
		if outcomes[index].Err != nil {
			continue
		}

		// Each task checks cycles against the fetched graph plus its own
		// replayed edges. Letting one task's replay feed another's check would
		// make the outcome depend on task order, and closing a cycle across two
		// concurrently changed tasks is already possible through two clean
		// fast-forwards that conflict with nothing.
		replay := taskReplay{
			config:       config,
			taskID:       request.TaskID,
			parent:       request.Remote,
			dependencies: taskDependencyGraph(dependencies, request.TaskID, request.Remote.State.Task),
			subjects:     subjects,
			held:         held[index],
			remote:       core.ConflictRemote(r.remote()),
		}
		localPacks := make([]core.OperationPack, 0, len(read)-1)
		for _, tip := range read[1:] {
			localPacks = append(localPacks, tip.Snapshot.Operation)
		}
		replay.ownRemovals = localCommentRemovals(localPacks)
		// Each local commit's own parent is the one before it in the span:
		// the shared base for the first, and the previous local commit after.
		for position, tip := range read[1:] {
			done, err := replay.next(ctx, r, read[position].Snapshot.State, tip.Snapshot)
			if err != nil {
				outcomes[index].Err = err
				break
			}
			if done {
				break
			}
		}
		outcomes[index].Head = replay.parent.Head
		outcomes[index].Snapshot = replay.parent
		outcomes[index].Replayed = replay.replayed
		outcomes[index].Skipped = replay.skipped
		outcomes[index].Conflict = replay.conflict
		outcomes[index].Merges = replay.merges
		outcomes[index].ParkedRef = fmt.Sprintf("%s%s/%d", reconciledRefPrefix, request.TaskID, parked[request.TaskID])
		if len(replay.dropped) > 0 {
			outcomes[index].Dropped = &core.Conflict{
				TaskID: request.TaskID,
				Type:   core.ConflictCommentRemoved,
				CommentRemoved: &core.CommentRemovedConflict{
					ParkedRef: outcomes[index].ParkedRef,
					Edits:     replay.dropped,
				},
				Remote: replay.remote,
			}
		}
	}
	return outcomes, nil
}

// remoteOnlyOperations reads, for each request, the operations on the fetched
// side after the shared base: the history its local-only packs are replayed
// onto, beyond what both sides share. A local-only pack can only repeat one of
// those, since anything before the base is on its own chain too. One batch of
// operation blobs serves every request.
func (r *Repository) remoteOnlyOperations(
	ctx context.Context,
	graph map[string][]string,
	requests []reconcileRequest,
	spans [][]string,
) ([]heldOperations, error) {
	held := make([]heldOperations, len(requests))
	var heads []TaskHead
	owners := make([]int, 0)
	for index, request := range requests {
		if spans[index] == nil {
			continue
		}
		base := spans[index][0]
		chain, err := commitChain(graph, request.Remote.Head)
		if err != nil {
			return nil, core.Wrap(core.CategoryCorruptData,
				fmt.Sprintf("cannot walk fetched history for task %s", request.TaskID), err)
		}
		held[index] = heldOperations{}
		for _, objectID := range chain {
			if objectID == base {
				break
			}
			heads = append(heads, TaskHead{TaskID: request.TaskID, ObjectID: objectID})
			owners = append(owners, index)
		}
	}
	packs, err := r.readOperationPacks(ctx, heads)
	if err != nil {
		return nil, err
	}
	for position, pack := range packs {
		if pack.err != nil {
			return nil, pack.err
		}
		if err := held[owners[position]].record(heads[position].ObjectID, pack.pack); err != nil {
			return nil, err
		}
	}
	return held, nil
}

// refuseNewerWriterReplay reports a divergence this build must not resolve.
//
// It is not what makes the replay safe. core.Apply is: it refuses to fold onto
// a checkpoint carrying a watermark this build cannot meet, so deleting this
// function changes the outcome of a synchronization in no way a test can see —
// the replay still stops, the ref still keeps its local operations, the run
// still exits newer-writer. What this buys is the wording and the moment. The
// refusal happens before any object is written rather than partway through a
// chain, and it says what became of the local work, which is the question
// somebody reading it actually has; Apply can only say that the task was
// written by a newer Workbook.
//
// Either side is checked. Origin's tip carrying the marker is the case the
// contract is about; the local tip carrying it means this clone fetched a newer
// history and then authored on top of it, which the mutation gate already
// refuses. Checking both costs a comparison.
func refuseNewerWriterReplay(request reconcileRequest) error {
	if !request.Remote.State.RequiresNewerReader() && !request.Local.State.RequiresNewerReader() {
		return nil
	}
	return core.Errorf(core.CategoryNewerWriter,
		"task %s has local changes that were not replayed: origin's history for it was written by a "+
			"newer workbook; upgrade workbook to publish them. They are unchanged on this clone's task ref.",
		request.TaskID)
}

// taskReplay carries the state one task's replay advances through.
//
// A description edit is compared three ways: the description in the replayed
// commit's own Git parent (the ancestor the edit started from), the commit's
// own description, and the description of the commit it is replayed onto. The
// ancestor is per commit, not the base the two histories share, so a second
// local edit is judged against the first one, which is what it changed. When
// origin changed the text too and the two edits changed different lines, the
// replayed commit's pack gains a description.merge holding the merged text,
// and its tree and state are written as for any replayed pack:
//
//	c0 (description "one\ntwo\nthree\n")
//	├── a1 (origin: field.set description "one\nTWO\nthree\n")
//	│    └── b1' operation.json [field.set 01BOB "one\ntwo\nTHREE\n",
//	│                            description.merge value "one\nTWO\nTHREE\n",
//	│                              other 01BOB, ancestor c0's text, current a1's]  minReader 10
//	└── b1 (local: field.set 01BOB), parked under refs/workbook/reconciled/
type taskReplay struct {
	config       core.ProjectConfig
	taskID       string
	parent       core.Snapshot
	dependencies map[string][]string
	subjects     map[string]string
	// generation, when set, is the history generation the replayed packs are
	// rewritten into: the target's, when replay crosses a compaction. It also
	// makes the replay record every pack, including one whose effect the
	// target already has. Across a compaction an operation is known to be
	// somewhere only by its ID being on the chain or in the checkpoint's list,
	// so a pack dropped as a no-op would read as lost to every guard that
	// checks the move.
	generation string
	// originWins makes a description or dependency-cycle conflict apply the
	// replayed pack over the value it ran into instead of stopping, and
	// records the first such conflict in overridden. Replay runs this way
	// when the replayed packs are origin's, so that, as in an ordinary
	// reconcile, origin's side is the one kept. A tombstone conflict still
	// stops: a pack cannot be applied to a deleted task.
	originWins bool
	overridden *core.Conflict
	// overriddenDescription is the first commit the replay wrote that
	// applied a description over a conflicting one, when originWins. Only a
	// description conflict overrides an edit of this task: a dependency that
	// closes a cycle does so through another task's dependency, which is
	// kept.
	overriddenDescription string
	// held is every operation the history being replayed onto already
	// records, as far as the caller read it. A pack all of whose operations
	// are held with the same content is skipped, whatever its commit ID, and
	// one only some of whose operations are held is refused: writing it would
	// record an operation ID twice in one history, which no reader can fold.
	// Without this, two places that each hold the other's operations under
	// different commits replayed them into each other on every round trip. A
	// pack that reuses a held ID for other content is refused as corrupt
	// (heldOperations.match): skipping it would take the other value silently.
	// The one exception to the refusal is a pack whose operations that are not
	// held are all description merges of a held edit (derivedFromHeld): it is
	// skipped as held, since its merge is accounted for wherever that edit is.
	held heldOperations
	// remote is what a conflict's Remote member records: the remote whose
	// history is replayed onto, or nothing for origin (core.ConflictRemote).
	remote   string
	replayed int
	skipped  int
	// carried counts the packs whose operations held already recorded.
	carried  int
	conflict *core.Conflict
	// dropped lists the local comment edits whose comment the history being
	// replayed onto had removed. The fold drops them (a removal is not undone
	// by an edit), so they are collected here to be reported rather than
	// counted as already applied.
	dropped []core.DroppedCommentEdit
	// ownRemovals names the comments the local packs being replayed remove.
	// An edit of one of them is not reported when a removal on the other side
	// drops it: this clone removed the comment too.
	ownRemovals map[string]struct{}
	// merges are the description.merge operations of the commits written,
	// those whose merged text differs from the text merged onto.
	merges []core.Operation
}

// descriptionMerge is a merge classify found a pack needs: its ancestor and
// current texts, and the merged text.
type descriptionMerge struct {
	ancestor, current, merged string
}

// next replays one local operation pack, whose commit's own Git parent has
// state sourceParent. It reports done when replay must stop, which happens only
// for a conflict. A description both sides changed on different lines is
// merged (classify); every other concurrent change is silent last-syncer-wins.
func (replay *taskReplay) next(ctx context.Context, r *Repository, sourceParent core.StateDocument, local core.Snapshot) (bool, error) {
	overrides := false
	if replay.held != nil {
		recorded, err := replay.held.match(replay.taskID, local.Head, local.Operation)
		if err != nil {
			return false, err
		}
		switch {
		case recorded == len(local.Operation.Operations),
			recorded > 0 && derivedFromHeld(local.Operation, replay.held.has):
			replay.skipped++
			replay.carried++
			return false, nil
		case recorded > 0:
			return false, core.Errorf(core.CategoryCorruptData,
				"cannot replay task %s commit %s: some of its operations are already in the history it would be "+
					"replayed onto and some are not, so replaying it would record an operation twice",
				replay.taskID, local.Head)
		}
	}
	conflict, merge := replay.classify(sourceParent, local)
	if conflict != nil {
		conflict.Remote = replay.remote
		if !replay.originWins || conflict.Type == core.ConflictTombstone {
			replay.conflict = conflict
			return true, nil
		}
		if replay.overridden == nil {
			replay.overridden = conflict
		}
		if conflict.Type == core.ConflictDescription && replay.overriddenDescription == "" {
			overrides = true
		}
	}
	if replay.generation == "" && replayNoOp(replay.parent.State, local.Operation) {
		replay.skipped++
		return false, nil
	}
	// Only the logical clock, and across a compaction the generation, are
	// rewritten, and a description merge appended, with the minimum reader it
	// needs. Actor, wall time, and operation ULIDs are the record of what
	// someone actually did, and rewriting them would make the replayed history
	// a different claim than the original.
	pack := local.Operation

	// An edit of a comment the fetched history removed is dropped by the fold
	// whatever happens here, so it is left out of the replayed pack rather
	// than written into shared history beside the operations that do apply:
	// its text would otherwise be published by a command whose report says it
	// is kept only on this clone, and the set-aside reader would count the
	// pack as replayed and let the parked ref holding the text be pruned. The
	// rest of the pack replays under its own operation IDs; the left-out
	// operation stays on the parked tip. Across a compaction every pack is
	// recorded whole (see generation), so nothing is left out there.
	var dropped []core.DroppedCommentEdit
	if replay.generation == "" {
		dropped = droppedCommentEdits(replay.parent.State.Task, local.Head, local.Operation, replay.ownRemovals)
		replay.dropped = append(replay.dropped, dropped...)
		pack.Operations = withoutLostCommentEdits(replay.parent.State.Task, local.Operation.Operations)
		if len(pack.Operations) == 0 {
			// A pack that only edited removed comments is reported through
			// dropped, not as already applied upstream.
			if len(dropped) == 0 {
				replay.skipped++
			}
			return false, nil
		}
	}
	pack.LogicalClock = replay.parent.State.LogicalClock + 1
	if replay.generation != "" {
		pack.HistoryGeneration = replay.generation
	}
	var state core.StateDocument
	var err error
	if merge != nil {
		// A merged text equal to the current one is still appended: the
		// field.set before it would otherwise overwrite the current text.
		// With nothing else in the pack, the commit is then dropped below.
		pack, state, err = core.AppendDescriptionMerge(replay.parent.State, pack, merge.ancestor, merge.current, merge.merged)
	} else {
		state, err = core.Apply(&replay.parent.State, pack)
	}
	if err != nil {
		// A newer-writer refusal keeps its own category rather than being
		// restated as corruption. reconcileDivergentTasks refuses such a
		// divergence before replay begins, so this is defence rather than a
		// live path — but the category is the whole point of the signal, and a
		// wrapper that silently drops it would be a bug nobody could see.
		category := core.CategoryCorruptData
		if core.CategoryOf(err) == core.CategoryNewerWriter {
			category = core.CategoryNewerWriter
		}
		return false, core.Wrap(
			category,
			fmt.Sprintf("cannot replay task %s operation %s onto the fetched tip", replay.taskID, local.Head),
			err,
		)
	}
	if replay.generation == "" && sameTaskState(replay.parent.State.Task, state.Task) {
		// A pack whose only effect was a dropped comment edit is reported
		// through dropped, not as already applied upstream.
		if len(dropped) == 0 {
			replay.skipped++
		}
		return false, nil
	}

	subject := replay.subjects[local.Head]
	if subject == "" {
		subject = "workbook: replay task operation"
	}
	head, err := r.writeTaskObjects(ctx, replay.parent.Head, pack, state, subject, local.Head)
	if err != nil {
		return false, err
	}
	replay.parent = core.Snapshot{Head: head, Operation: pack, State: state}
	replay.replayed++
	if merge != nil && merge.merged != merge.current {
		replay.merges = append(replay.merges, pack.Operations[len(pack.Operations)-1])
	}
	if overrides {
		replay.overriddenDescription = head
	}
	if replay.held != nil {
		if err := replay.held.record(head, pack); err != nil {
			return false, err
		}
	}
	replay.dependencies[replay.taskID] = append([]string(nil), state.Task.Dependencies...)
	return false, nil
}

// droppedCommentEdits returns the comment edits in pack that the fold will drop
// because task no longer holds their comment, and that are worth reporting: the
// history being replayed onto removed the comment. An edit of a comment the
// same pack adds is not one of them, and neither is an edit of a comment named
// in ownRemovals, the comments this clone's own local operations removed: the
// edit's author, or someone on the same clone after them, removed it too, so
// nothing was lost that anybody still wanted.
func droppedCommentEdits(task core.TaskData, commit string, pack core.OperationPack, ownRemovals map[string]struct{}) []core.DroppedCommentEdit {
	var dropped []core.DroppedCommentEdit
	added := make(map[string]struct{})
	for _, operation := range pack.Operations {
		switch operation.Type {
		case core.OperationCommentAdd:
			added[operation.ID] = struct{}{}
		case core.OperationCommentEdit:
			if !lostCommentEdit(task, added, operation) {
				continue
			}
			if _, removed := ownRemovals[operation.CommentID]; removed {
				continue
			}
			dropped = append(dropped, core.DroppedCommentEdit{
				CommentID:   operation.CommentID,
				OperationID: operation.ID,
				Commit:      commit,
				Body:        operation.Body,
			})
		}
	}
	return dropped
}

// lostCommentEdit reports a comment edit the fold drops when applied to task:
// task does not hold its comment and the pack did not add it earlier (added).
func lostCommentEdit(task core.TaskData, added map[string]struct{}, operation core.Operation) bool {
	if operation.Type != core.OperationCommentEdit {
		return false
	}
	if _, found := added[operation.CommentID]; found {
		return false
	}
	return !holdsComment(task, operation.CommentID)
}

// withoutLostCommentEdits returns operations without the comment edits the
// fold would drop on task, as a new slice.
func withoutLostCommentEdits(task core.TaskData, operations []core.Operation) []core.Operation {
	kept := make([]core.Operation, 0, len(operations))
	added := make(map[string]struct{})
	for _, operation := range operations {
		if operation.Type == core.OperationCommentAdd {
			added[operation.ID] = struct{}{}
		}
		if lostCommentEdit(task, added, operation) {
			continue
		}
		kept = append(kept, operation)
	}
	return kept
}

// localCommentRemovals returns the comments the given local packs remove.
func localCommentRemovals(packs []core.OperationPack) map[string]struct{} {
	removed := make(map[string]struct{})
	for _, pack := range packs {
		for _, operation := range pack.Operations {
			if operation.Type == core.OperationCommentRemove {
				removed[operation.CommentID] = struct{}{}
			}
		}
	}
	return removed
}

func holdsComment(task core.TaskData, id string) bool {
	for _, comment := range task.Comments {
		if comment.ID == id {
			return true
		}
	}
	return false
}

// classify reports the one situation, if any, in which this pack expresses
// intent that the fetched history already contradicts, or the description
// merge it needs instead. sourceParent is the state of the local commit's own
// Git parent, the ancestor of its description edit.
//
// The description is judged once per pack (core.PlanDescriptionReplay): a
// pack whose text origin left alone, or already holds, replays as it is, and
// one both sides changed is merged when the edits changed different lines.
// Anything MergeDescription refuses is the description conflict, unchanged.
// A replay of origin's packs (originWins) merges nothing: its conflict is
// applied over, as before.
func (replay *taskReplay) classify(sourceParent core.StateDocument, local core.Snapshot) (*core.Conflict, *descriptionMerge) {
	pack := local.Operation
	parent := replay.parent.State.Task
	// Replaying origin's packs onto a task this clone deleted, even origin's
	// own deletion conflicts: across a compaction a pack is recorded rather
	// than skipped, and nothing can be recorded on a deleted task.
	if parent.Deleted && (replay.originWins || !replayNoOp(replay.parent.State, pack)) {
		blocked := pack.Operations[0]
		for _, operation := range pack.Operations {
			if operation.Type != core.OperationTaskRestore {
				blocked = operation
				break
			}
		}
		return &core.Conflict{
			TaskID: replay.taskID,
			Type:   core.ConflictTombstone,
			Tombstone: &core.TombstoneConflict{
				OperationID: blocked.ID,
				Operation:   blocked.Type,
				Field:       blocked.Field,
				Value:       blocked.Value,
			},
		}, nil
	}

	var merge *descriptionMerge
	judged := false
	for _, operation := range pack.Operations {
		switch {
		case (operation.Type == core.OperationFieldSet && operation.Field == "description") ||
			operation.Type == core.OperationDescriptionMerge:
			if judged {
				continue
			}
			judged = true
			// Upstream leaving the description alone means nothing was
			// concurrently written, and matching values mean both sides already
			// agree. Only genuinely divergent prose needs merging, and a person
			// when it cannot be merged.
			plan := core.PlanDescriptionReplay(sourceParent.Task, local.State.Task, parent, pack)
			if !plan.Merge {
				continue
			}
			if !replay.originWins {
				if merged, refusal := core.MergeDescription(plan.Ancestor, plan.Theirs, plan.Ours); refusal == "" {
					merge = &descriptionMerge{ancestor: plan.Ancestor, current: plan.Theirs, merged: merged}
					continue
				}
			}
			return &core.Conflict{
				TaskID: replay.taskID,
				Type:   core.ConflictDescription,
				Description: &core.DescriptionConflict{
					Base:   plan.Ancestor,
					Ours:   plan.Ours,
					Theirs: plan.Theirs,
				},
			}, nil
		case operation.Type == core.OperationSetAdd && operation.Field == "dependencies":
			if hasValue(parent.Dependencies, operation.Value) {
				continue
			}
			path := core.DependencyClosingPath(replay.dependencies, replay.taskID, operation.Value)
			if path == nil {
				continue
			}
			return &core.Conflict{
				TaskID: replay.taskID,
				Type:   core.ConflictDependencyCycle,
				Dependency: &core.DependencyConflict{
					From: replay.taskID,
					To:   operation.Value,
					Path: path,
				},
			}, nil
		}
	}
	return nil, merge
}

// replayNoOp reports packs whose effect the fetched history already contains.
// A tombstone applied to an already-tombstoned task is the common case: both
// clones deleted the same task, and recording it twice would say nothing.
func replayNoOp(parent core.StateDocument, pack core.OperationPack) bool {
	if !parent.Task.Deleted {
		return false
	}
	for _, operation := range pack.Operations {
		if operation.Type != core.OperationTaskTombstone {
			return false
		}
	}
	return true
}

// sameTaskState compares two checkpoints for the operator-visible change that
// decides whether a replayed pack earns a commit. The update timestamp is
// display metadata, so a pack that only restates upstream values is dropped
// rather than recorded as an empty edit.
func sameTaskState(parent, next core.TaskData) bool {
	if parent.Title != next.Title ||
		parent.Description != next.Description ||
		parent.Status != next.Status ||
		parent.Priority != next.Priority ||
		parent.Due != next.Due ||
		parent.Rank != next.Rank ||
		parent.Deleted != next.Deleted ||
		!parent.CreatedAt.Equal(next.CreatedAt) {
		return false
	}
	return sameStrings(parent.Labels, next.Labels) &&
		sameStrings(parent.Dependencies, next.Dependencies) &&
		core.SameAssignments(parent.Assignments, next.Assignments) &&
		core.SameComments(parent.Comments, next.Comments) &&
		core.SameAttachments(parent.Attachments, next.Attachments)
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// taskDependencyGraph copies the fetched edges so one task's replay can update
// its own entry without changing what another task is checked against.
func taskDependencyGraph(fetched map[string][]string, taskID string, task core.TaskData) map[string][]string {
	graph := make(map[string][]string, len(fetched)+1)
	for id, edges := range fetched {
		graph[id] = edges
	}
	if task.Deleted {
		delete(graph, taskID)
		return graph
	}
	graph[taskID] = append([]string(nil), task.Dependencies...)
	return graph
}

func hasValue(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// localOnlyCommits returns the shared base commit and the local commits that
// origin does not have, oldest first. Both histories are single-parent chains,
// which is what lets one linear walk answer this without a Git process.
func localOnlyCommits(graph map[string][]string, request reconcileRequest) (string, []string, error) {
	remote, err := commitChain(graph, request.Remote.Head)
	if err != nil {
		return "", nil, core.Wrap(core.CategoryCorruptData,
			fmt.Sprintf("cannot walk fetched history for task %s", request.TaskID), err)
	}
	shared := make(map[string]struct{}, len(remote))
	for _, objectID := range remote {
		shared[objectID] = struct{}{}
	}

	local, err := commitChain(graph, request.Local.Head)
	if err != nil {
		return "", nil, core.Wrap(core.CategoryCorruptData,
			fmt.Sprintf("cannot walk local history for task %s", request.TaskID), err)
	}
	for index, objectID := range local {
		if _, found := shared[objectID]; !found {
			continue
		}
		newestFirst := local[:index]
		oldestFirst := make([]string, len(newestFirst))
		for offset := range newestFirst {
			oldestFirst[len(newestFirst)-1-offset] = newestFirst[offset]
		}
		return objectID, oldestFirst, nil
	}
	return "", nil, core.Errorf(
		core.CategoryCorruptData,
		"task %s local and fetched histories share no common commit",
		request.TaskID,
	)
}

// commitChain walks one single-parent history newest first. A commit with more
// than one parent is rejected here for the same reason the tip and history
// readers reject it: Workbook never writes one, so encountering one means the
// ref is not a Workbook history.
func commitChain(graph map[string][]string, head string) ([]string, error) {
	chain := make([]string, 0, len(graph))
	seen := make(map[string]struct{}, len(graph))
	for current := head; ; {
		if _, repeated := seen[current]; repeated {
			return nil, core.Errorf(core.CategoryCorruptData, "history contains a parent cycle at commit %q", current)
		}
		seen[current] = struct{}{}
		chain = append(chain, current)
		parents, found := graph[current]
		if !found {
			return nil, core.Errorf(core.CategoryCorruptData, "parent graph omitted commit %q", current)
		}
		if len(parents) > 1 {
			return nil, core.Errorf(core.CategoryCorruptData, "commit %q has more than one parent", current)
		}
		if len(parents) == 0 {
			return chain, nil
		}
		current = parents[0]
	}
}

// readCommitSubjects returns each commit's message so a replayed commit keeps
// the description its author wrote. Messages are presentation only; every
// authoritative value is parsed from the operation blob.
func (r *Repository) readCommitSubjects(ctx context.Context, heads []TaskHead) (map[string]string, error) {
	subjects := make(map[string]string, len(heads))
	if len(heads) == 0 {
		return subjects, nil
	}
	var input bytes.Buffer
	ordered := make([]string, 0, len(heads))
	for _, head := range heads {
		if _, seen := subjects[head.ObjectID]; seen {
			continue
		}
		subjects[head.ObjectID] = ""
		ordered = append(ordered, head.ObjectID)
		fmt.Fprintln(&input, head.ObjectID)
	}

	// Streamed rather than buffered, so one commit is resident at a time and the
	// per-object ceiling bounds this read instead of merely describing memory
	// already spent.
	batch, err := r.startObjectBatch(ctx, func(writer io.Writer) error {
		_, err := writer.Write(input.Bytes())
		return err
	})
	if err != nil {
		return nil, err
	}
	defer batch.Close()

	for _, objectID := range ordered {
		object, err := readBatchObject(batch.Reader())
		if err != nil {
			return nil, batch.ReadFailure("cannot read task commit messages", err)
		}
		if object.refused != nil {
			return nil, object.refused
		}
		if object.missing || object.kind != "commit" || object.objectID != objectID {
			return nil, core.Errorf(core.CategoryCorruptData, "Git returned an unexpected object for commit %q", objectID)
		}
		headerEnd := bytes.Index(object.contents, []byte("\n\n"))
		if headerEnd < 0 {
			return nil, core.Errorf(core.CategoryCorruptData, "task commit %q has no header terminator", objectID)
		}
		subjects[objectID] = strings.TrimRight(string(object.contents[headerEnd+2:]), "\n")
	}
	if err := batch.Finish(); err != nil {
		return nil, err
	}
	return subjects, nil
}

// validParkedRefName reports whether a ref name is one this clone could have
// constructed for the named task. The ref-update transaction checks it because
// a name reaching Git from a wrong task would delete or create the wrong ref.
func validParkedRefName(taskID, name string) bool {
	suffix, found := strings.CutPrefix(name, reconciledRefPrefix+taskID+"/")
	if !found {
		return false
	}
	index, err := strconv.Atoi(suffix)
	return err == nil && index >= 0 && strconv.Itoa(index) == suffix
}

type parkedRef struct {
	taskID   string
	index    int
	name     string
	objectID string
	// overridden is the commit the side ref name+overriddenRefSuffix names,
	// or empty when there is none: the replayed commit that applied
	// origin's description over this clone's (see replayOntoLocalCheckpoint).
	overridden string
}

// overriddenRefSuffix names the side ref beside a parked ref that records
// where a replay of origin's edits onto this clone's checkpoint overrode the
// description the parked tip holds: refs/workbook/reconciled/<id>/<n> parks
// the pre-sync tip, and refs/workbook/reconciled/<id>/<n>-overridden names the
// replayed commit that wrote origin's text over it. The suffix keeps it out of
// every enumeration of parked refs, which reads only <id>/<n>, and it goes
// wherever its parked ref goes. It is local, never pushed, and holds no data
// of its own: what it says is which commit it names.
const overriddenRefSuffix = "-overridden"

// overriddenRefName is the side ref beside the parked ref name.
func overriddenRefName(name string) string {
	return name + overriddenRefSuffix
}

// refNames is the parked ref's name and, when it has one, its side ref's.
func (ref parkedRef) refNames() []string {
	if ref.overridden == "" {
		return []string{ref.name}
	}
	return []string{ref.name, overriddenRefName(ref.name)}
}

// overriddenCommits is the commit the side ref names, as a list of
// zero or one, for a walk that starts there as well.
func (ref parkedRef) overriddenCommits() []string {
	if ref.overridden == "" {
		return nil
	}
	return []string{ref.overridden}
}

// deleteLines is the update-ref --stdin lines that delete the parked ref and
// its side ref, each only while it still names what it was listed with.
func (ref parkedRef) deleteLines() string {
	line := fmt.Sprintf("delete %s %s\n", ref.name, ref.objectID)
	if ref.overridden != "" {
		line += fmt.Sprintf("delete %s %s\n", overriddenRefName(ref.name), ref.overridden)
	}
	return line
}

// parkedTaskHeads returns the orphaned tips this clone retains, grouped by task.
func (r *Repository) parkedTaskHeads(ctx context.Context, config core.ProjectConfig) (map[string]map[string]struct{}, error) {
	refs, err := r.listParkedRefs(ctx, config, reconciledRefPrefix)
	if err != nil {
		return nil, err
	}
	heads := make(map[string]map[string]struct{}, len(refs))
	for _, ref := range refs {
		if heads[ref.taskID] == nil {
			heads[ref.taskID] = make(map[string]struct{}, 1)
		}
		heads[ref.taskID][ref.objectID] = struct{}{}
	}
	return heads, nil
}

// nextParkedRefIndexes returns the index each task's next parked ref should
// use, one greater than the highest already present. A side ref left without
// its parked ref, by a hand edit or a build that did not know it, counts as
// present too, so a new parked ref never takes a name whose side ref records
// an override of some other tip.
func (r *Repository) nextParkedRefIndexes(ctx context.Context, config core.ProjectConfig) (map[string]int, error) {
	refs, orphans, err := r.listParkedRefsAndOrphans(ctx, config, reconciledRefPrefix)
	if err != nil {
		return nil, err
	}
	next := make(map[string]int, len(refs))
	for _, ref := range append(refs, orphans...) {
		if ref.index >= next[ref.taskID] {
			next[ref.taskID] = ref.index + 1
		}
	}
	return next, nil
}

// PruneParkedRefs retires settled parked tips past the retention bound across
// every task and reports how many refs it deleted. A parked tip that holds an
// edit its task lacks, or that cannot be read, is kept (see settledParkedRefs).
//
// Pruning inside a mutation bounds retention only for tasks this clone still
// mutates. A clone that fetches and reconciles but never mutates a task again
// keeps every tip that task ever orphaned, so the sweep has to be able to stand
// alone. Running it after a fetch does not contradict that fetch's refusal to
// prune: retention counted from the post-fetch state always ranks the tip the
// fetch just parked among the newest, so the recoverable work survives the
// command that orphaned it.
func (r *Repository) PruneParkedRefs(ctx context.Context, config core.ProjectConfig) (int, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return 0, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return 0, err
	}
	refs, err := r.listParkedRefs(ctx, config, reconciledRefPrefix)
	if err != nil {
		return 0, err
	}
	r.forgetVanishedVerdicts(refs)
	counts := make(map[string]int, len(refs))
	for _, ref := range refs {
		counts[ref.taskID]++
	}
	crowded := false
	for _, count := range counts {
		if count > maxParkedRefsPerTask {
			crowded = true
			break
		}
	}
	if !crowded {
		return 0, nil
	}
	tasks, _, err := r.listOwnedTaskRefs(ctx, config, taskRefPrefix)
	if err != nil {
		return 0, err
	}
	tips := make(map[string]string, len(tasks))
	for _, task := range tasks {
		tips[task.taskID] = task.objectID
	}
	retired, err := r.settledParkedRefs(ctx, config, refs, tips)
	if err != nil || len(retired) == 0 {
		return 0, err
	}

	var input bytes.Buffer
	input.WriteString("start\noption no-deref\n")
	names := make([]string, 0, len(retired))
	for _, ref := range retired {
		input.WriteString(ref.deleteLines())
		names = append(names, ref.refNames()...)
	}
	input.WriteString("prepare\ncommit\n")
	if _, err := r.Git(
		ctx,
		input.Bytes(),
		"update-ref", "--no-deref", "-m", "workbook: prune parked refs", "--stdin",
	); err != nil {
		return 0, err
	}
	r.forgetVerdicts(names)
	return len(names), nil
}

// prunableParkedRefs returns the settled parked refs for one task past the
// retention bound, oldest first, judged against tip, the task's head. Nothing
// is returned when they cannot be judged: retiring a parked tip is never worth
// failing the mutation that would have done it.
func (r *Repository) prunableParkedRefs(ctx context.Context, config core.ProjectConfig, taskID, tip string) ([]string, error) {
	refs, err := r.listParkedRefs(ctx, config, reconciledRefPrefix+taskID+"/")
	if err != nil {
		return nil, err
	}
	if len(refs) <= maxParkedRefsPerTask || tip == "" {
		return nil, nil
	}
	retired, err := r.settledParkedRefs(ctx, config, refs, map[string]string{taskID: tip})
	if err != nil {
		return nil, nil
	}
	names := make([]string, 0, len(retired))
	for _, ref := range retired {
		names = append(names, ref.refNames()...)
	}
	return names, nil
}

// listParkedRefs enumerates the local reconciliation namespace. Entries that do
// not name a task and an index are ignored rather than reported: these refs are
// disposable local bookkeeping, and a stray hand-written ref must not be able to
// stop synchronization.
func (r *Repository) listParkedRefs(ctx context.Context, config core.ProjectConfig, prefix string) ([]parkedRef, error) {
	refs, _, err := r.listParkedRefsAndOrphans(ctx, config, prefix)
	return refs, err
}

// listParkedRefsAndOrphans is listParkedRefs, and also every side ref whose
// parked ref is not there, as the parked ref it would belong to with an empty
// objectID.
func (r *Repository) listParkedRefsAndOrphans(ctx context.Context, config core.ProjectConfig, prefix string) ([]parkedRef, []parkedRef, error) {
	keys, err := r.keySet(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	contents, err := r.Git(ctx, nil, "for-each-ref", "--format=%(refname)%00%(objectname)", prefix)
	if err != nil {
		return nil, nil, err
	}
	if len(contents) == 0 {
		return nil, nil, nil
	}
	if contents[len(contents)-1] != '\n' {
		return nil, nil, core.Errorf(core.CategoryCorruptData, "Git returned an unterminated ref record")
	}

	refs := make([]parkedRef, 0, bytes.Count(contents, []byte{'\n'}))
	overridden := make(map[string]string)
	sideTask := make(map[string]string)
	for _, line := range bytes.Split(contents[:len(contents)-1], []byte{'\n'}) {
		name, objectID, split := strings.Cut(string(line), "\x00")
		if !split || objectID == "" {
			return nil, nil, core.Errorf(core.CategoryCorruptData, "Git returned an invalid ref record")
		}
		if !strings.HasPrefix(name, reconciledRefPrefix) {
			return nil, nil, core.Errorf(core.CategoryCorruptData, "Git returned a ref outside %q", reconciledRefPrefix)
		}
		taskID, suffix, found := strings.Cut(strings.TrimPrefix(name, reconciledRefPrefix), "/")
		if !found || !keys.Owns(taskID) {
			continue
		}
		if parked, side := strings.CutSuffix(suffix, overriddenRefSuffix); side {
			if index, err := strconv.Atoi(parked); err == nil && index >= 0 && strconv.Itoa(index) == parked {
				overridden[strings.TrimSuffix(name, overriddenRefSuffix)] = objectID
				sideTask[strings.TrimSuffix(name, overriddenRefSuffix)] = taskID
			}
			continue
		}
		index, err := strconv.Atoi(suffix)
		if err != nil || index < 0 || strconv.Itoa(index) != suffix {
			continue
		}
		refs = append(refs, parkedRef{taskID: taskID, index: index, name: name, objectID: objectID})
	}
	for position := range refs {
		refs[position].overridden = overridden[refs[position].name]
		delete(overridden, refs[position].name)
	}
	var orphans []parkedRef
	for name, objectID := range overridden {
		index, _ := strconv.Atoi(strings.TrimPrefix(name, reconciledRefPrefix+sideTask[name]+"/"))
		orphans = append(orphans, parkedRef{taskID: sideTask[name], index: index, name: name, overridden: objectID})
	}
	return refs, orphans, nil
}

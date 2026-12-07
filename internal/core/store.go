package core

import "context"

// Snapshot is one task head together with the operation and checkpoint stored
// in that head's commit.
type Snapshot struct {
	Head      string
	Operation OperationPack
	State     StateDocument
}

// TaskReader retrieves task snapshots from a selected read model.
type TaskReader interface {
	List(context.Context, ProjectConfig) ([]Snapshot, error)
	Get(context.Context, ProjectConfig, string) (Snapshot, error)
	Resolve(context.Context, ProjectConfig, string) (string, error)
}

// CanonicalTaskWriter durably appends a mutation whose parent was already
// observed and validated through the canonical repository read path.
type CanonicalTaskWriter interface {
	WriteValidated(context.Context, ProjectConfig, *Snapshot, OperationPack, StateDocument, string) (Snapshot, error)
}

// AttachmentBlobStore durably records an attached file's bytes and reports the
// object ID the operation will name.
//
// It is a separate interface from CanonicalTaskWriter, and separate because the
// two are needed at different moments. The bytes have to exist as an object
// before the operation that names them can be built, because the checkpoint
// stores the object ID — that is what makes reading an attachment one
// `cat-file` rather than a walk. Writing an object touches no ref, so a
// mutation that is refused afterwards leaves an unreferenced blob, which is
// what every other object this build writes ahead of a ref update also leaves
// and what Git collects.
//
// A Service without one can do everything except attach a file, which is why it
// is a separate field rather than a widened writer: the read-only services the
// command line builds have no writer at all, and the ones that do gain this in
// the same breath.
type AttachmentBlobStore interface {
	StageAttachment(context.Context, ProjectConfig, []byte) (string, error)
}

// AttachmentBlobReader returns an attached file's bytes by the object ID the
// checkpoint recorded.
//
// It is the read half of AttachmentBlobStore and a separate interface for the
// same reason that one is separate from the writer: the two are needed by
// different services. Every read-only service can serve an attachment and none
// of them may write one, so a single read-write interface would have forced a
// writer onto `show`.
type AttachmentBlobReader interface {
	ReadAttachment(context.Context, ProjectConfig, string) ([]byte, error)
}

// ProjectionUpdater conditionally advances or invalidates disposable task
// projection rows after a canonical mutation succeeds.
type ProjectionUpdater interface {
	Advance(context.Context, ProjectConfig, string, Snapshot) (bool, error)
	Invalidate(context.Context, ProjectConfig, string, string, string) error
}

const WarningProjectionUpdate = "projection-update-failed"

// WarningAutoSync reports that automatic synchronization did not complete
// cleanly. Usually the change was recorded locally and nothing was published;
// it also covers a synchronization that published while leaving something
// behind, such as a ref on origin it could not validate.
const WarningAutoSync = "auto-sync-incomplete"

// WarningTasksMoved reports a change recorded locally whose publication was
// refused because the remote it would go to is marked as the place this
// project's tasks moved away from, or that a remote accepted just as it was
// marked. The change stays recorded; the message says what to run.
const WarningTasksMoved = "tasks-moved"

// WarningPublicationUnconfirmed reports a publication the remote accepted
// that this command could not check afterwards: listing the remote again, to
// see whether it had just been marked as the place this project's tasks moved
// away from, failed. The push succeeded; the message gives Git's reason.
const WarningPublicationUnconfirmed = "publication-unconfirmed"

// WarningStatusFilter reports that a status filter had to be forwarded through
// a rename or a removal to select anything.
//
// It never accompanies an empty result from a status nothing resolves to: List
// refuses that case outright, so a caller sees this warning only alongside
// tasks that came back under a different name than the one it typed — which is
// the part of the answer the answer itself does not show.
//
// The code was spelled "status-filter-unresolved" until 0.6.0, when the
// refusal took that case away and left the name describing the one thing this
// warning no longer reports. It is a value callers match on, so renaming it is
// a breaking change, and it rides the release that broke the behavior anyway
// rather than leaving a permanent mismatch with its priority sibling.
const WarningStatusFilter = "status-filter-forwarded"

// WarningPriorityFilter reports that a priority filter had to be forwarded
// through a rename or a removal to select anything.
//
// It is WarningStatusFilter's mirror and carries the same rule: a priority
// nothing resolves to is refused by List rather than warned about, so a caller
// sees this warning only alongside tasks that came back under a different name
// than the one it typed.
const WarningPriorityFilter = "priority-filter-forwarded"

// WarningDocsRefresh reports that generated documentation this change
// invalidated could not be rewritten — usually because somebody edited the
// generated file, which Workbook never overwrites without being told to.
//
// It is a warning rather than a refusal for the same reason an incomplete
// synchronization is: the change itself is recorded, and undoing a durable,
// published configuration change because a Markdown file could not be rewritten
// would be the worse outcome by far.
const WarningDocsRefresh = "docs-refresh-incomplete"

// WarningNewerWriter reports that something this read showed was written by a
// newer Workbook than the one running.
//
// It is a warning rather than a refusal because the read succeeded and the
// answer is the author's own: every read serves a task from its stored
// checkpoint, and a checkpoint a newer build wrote is still that build's
// account of the task. What the reader has to know is the part that is not
// visible in the answer — that this build cannot replay the history behind it
// and will refuse to change it until it is upgraded.
const WarningNewerWriter = "newer-writer"

// WarningDamagedTask reports that a read answered without one task because
// that task's tip could not be read: its ref or its stored documents were
// rewritten by something other than Workbook. The message names the task and
// the reason, and `workbook validate` is the command that reports it in full.
const WarningDamagedTask = "damaged-task"

// WarningAssignmentShared reports that an assignment this command recorded
// landed beside somebody else's.
//
// It is a warning rather than a refusal because the assignment is recorded:
// either the caller forced it, which is the design's deliberate way of pairing
// two agents on one task, or a teammate's claim arrived between the check and
// the write and both survived — a spike, which is a meaningful outcome. The
// refusal is a different condition entirely and carries CategoryAssigned, under
// which nothing is written at all.
const WarningAssignmentShared = "assignment-shared"

// WarningNextHeldByOthers reports that `workbook next` had nothing to offer
// only because every eligible task is already somebody else's.
//
// It exists because "there is no work" and "the work is being done" are
// different answers that a caller reading an empty result cannot otherwise tell
// apart, and the second one is the one that means look again later rather than
// go and write more tasks.
const WarningNextHeldByOthers = "next-held-by-others"

// WarningStatusRenameReresolves reports that a status rename took a name a
// rename or a removal had retired, and so moved every task whose stored status
// still forwarded through that name into the renamed column.
//
// It is a warning rather than a refusal because taking the name back is a
// legitimate decision — the forwarding decays as tasks are written to, and an
// old project may want its old column name — but the move is invisible in the
// rename's own arguments, so the person making it is told where those tasks
// used to land and how many of them this clone holds. The structured account
// travels beside it as the result's `reresolved` member.
const WarningStatusRenameReresolves = "status-rename-reresolves"

// WarningRelicEditOnRemovedPart reports that a synchronization joined a
// change that removed a part of a relic with a change, made apart from it,
// that edited the same part.
//
// It is a warning rather than a conflict because nothing is lost and nothing
// has to be decided: the part stays removed and holds the edit, and restoring
// the part shows it. The person who made the edit has to be told, because a
// removed part is not shown and the edit would otherwise seem to have gone.
const WarningRelicEditOnRemovedPart = "relic-edit-on-removed-part"

// WarningRelicBodyMerged reports that a synchronization met a body saved
// here from a version another clone had already replaced, and merged the two
// edits, which changed different lines, into a new version recorded as a
// part.body.merge.
//
// It is a warning rather than a conflict because nothing has to be decided
// and nothing is lost: both edits stand, and the other side's text is kept
// beside the merge. The person who saved here is told because the text they
// saved is no longer the text that stands, and a clean line merge can still
// be wrong in meaning; `workbook relic diff` shows what the merge did.
const WarningRelicBodyMerged = "relic-body-merged"

// WarningDescriptionMerged reports that a synchronization met a task
// description changed both here and on the tasks remote, and merged the two
// edits, which changed different lines, recording the result as a
// description.merge.
//
// It is a warning rather than a conflict for WarningRelicBodyMerged's reason:
// both edits stand, and nothing has to be decided. The person who edited here
// is told because the text they wrote is no longer the text that stands, and
// a clean line merge can still be wrong in meaning; `workbook show --history`
// shows what the merge did.
const WarningDescriptionMerged = "description-merged"

// WarningRelicContentDropped says that a restored relic came back without the
// content its compaction dropped.
const WarningRelicContentDropped = "relic-content-dropped"

// WarningRelicCompactionDropped says that a synchronization dropped this
// clone's unpublished relic compaction in favor of origin's history.
const WarningRelicCompactionDropped = "relic-compaction-dropped"

// WarningRelicOverLimit reports that a synchronization joined two changes
// that together take a relic past a count or a total: its live parts, its
// parts counting removed ones, the bodies of its live parts together, all of
// its properties together or all of one part's fields together.
//
// It is a warning rather than a refusal because each change was within the
// limit when it was saved, and refusing one of them here would drop work that
// was accepted. Both are kept; the next change that would make the relic
// larger still is refused when it is saved.
const WarningRelicOverLimit = "relic-over-limit"

// WarningRelicSchemaRenumbered reports that a synchronization replayed a
// schema version saved here after one a teammate saved for the same type
// first, so the version saved here has a higher number than it had. Its ID,
// which relics name, is unchanged, so no relic changes the version it names.
const WarningRelicSchemaRenumbered = "relic-schema-renumbered"

type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// StatusCorrection reports that a mutation rewrote a task's stored status to
// the live status it already resolved to.
//
// It is deliberately not a Warning. A warning says something went wrong and
// asks the reader to consider acting; this says the opposite — a task that had
// been carrying a stale token because no clone could rewrite it from outside
// finally got written to, and the write took the opportunity to settle it.
// Filing that under warnings would train people to ignore warnings.
type StatusCorrection struct {
	From Status `json:"from"`
	To   Status `json:"to"`
}

type MutationResult struct {
	Task Task `json:"task"`
	// StatusCorrected is set when this mutation also settled a stale stored
	// status. It is a pointer so that the common case adds nothing to the
	// JSON envelope.
	StatusCorrected *StatusCorrection `json:"statusCorrected,omitempty"`
	Warnings        []Warning         `json:"warnings,omitempty"`
	// Others and Already describe what an assignment intent landed beside, and
	// are the zero value for every mutation that carried none.
	//
	// They live here rather than on a result type of their own because an
	// assignment rides on an ordinary update — `update X --status in-progress
	// --assign self` is one pack — so the answer has to come back through the
	// result any update returns. Both are populated whether or not anything was
	// written, which is what lets a caller explain the outcome without reading
	// the task a second time: claiming a task synchronously means fetch, check,
	// append, push in one stroke, and the warning has to describe the
	// assignments that were there when the pack was written rather than
	// whatever a second read finds a moment later.
	//
	// Others are the assignments the task already carried under a principal no
	// addition in this update named, in stored order. Already reports that
	// every addition this update carried named an assignment the task already
	// held, so none of them was written — adding an assignment twice is
	// idempotent by design, and this is how a caller tells that from a fresh
	// claim.
	Others  []Assignment `json:"others,omitempty"`
	Already bool         `json:"already,omitempty"`
}

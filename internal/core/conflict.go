package core

import (
	"strconv"
	"strings"
)

// ConflictType discriminates the concurrent situations Workbook refuses to
// decide on its own, or will not decide without saying so. Every other
// concurrent field change is silent last-syncer-wins, so this set is
// deliberately closed and small.
type ConflictType string

const (
	// ConflictDescription reports that both sides edited the description.
	// Descriptions carry the reasoning a person or agent wrote, so silently
	// dropping one side's text loses work no later command can recover.
	ConflictDescription ConflictType = "description"
	// ConflictDependencyCycle reports a replayed dependency edge that closes a
	// cycle against the fetched dependency graph. Recording it would make the
	// tasks on the cycle permanently ineligible for `workbook next`.
	ConflictDependencyCycle ConflictType = "dependency-cycle"
	// ConflictTombstone reports a local operation that cannot apply because
	// the fetched history tombstoned the task first.
	ConflictTombstone ConflictType = "tombstone"
	// ConflictCommentRemoved reports local edits of a comment that the fetched
	// history had already removed. It is a report, not a stop: the removal
	// stands and the edit is dropped, which is the documented rule (see
	// applyCommentEdit), so nothing needs deciding before work goes on. It
	// never refuses or fails a command (see StopsReplay). What is reported is
	// the loss: without it the person who made the edit would read "already
	// applied upstream" and believe it went through, while the text survives
	// only on this clone's parked tip.
	ConflictCommentRemoved ConflictType = "comment-removed"
)

// Conflict names one task whose replay stopped, or whose replayed comment edits
// were dropped, and carries exactly the detail a caller needs to decide what to
// do. Exactly one detail member is populated, selected by Type.
type Conflict struct {
	TaskID      string               `json:"taskId"`
	Type        ConflictType         `json:"type"`
	Description *DescriptionConflict `json:"description,omitempty"`
	Dependency  *DependencyConflict  `json:"dependency,omitempty"`
	Tombstone   *TombstoneConflict   `json:"tombstone,omitempty"`
	// CommentRemoved is the detail of a comment-removed conflict.
	CommentRemoved *CommentRemovedConflict `json:"commentRemoved,omitempty"`
	// Remote names the remote whose history the conflict was met against,
	// when that is not origin. It is empty for origin, so a project that
	// shares its tasks through origin reports exactly what it always did.
	Remote string `json:"remote,omitempty"`
	// ParkedRef names the ref under refs/workbook/reconciled/ that keeps
	// the local edits the reconciliation set aside on this conflict, when it
	// kept any. A sync watcher holding the conflict for the next command lets
	// it go once this ref is gone: deleting it is how a person says, on the
	// board, that the set-aside edit is dealt with.
	ParkedRef string `json:"parkedRef,omitempty"`
	// Parked is the commit ParkedRef was created at. Parked ref names are
	// reused once a ref is dismissed, so the name alone does not say the ref
	// still holds this conflict's edit; the name and the commit together do.
	Parked string `json:"parked,omitempty"`
}

// conflictRemote is the remote a conflict's wording names.
func conflictRemote(remote string) string {
	if remote == "" {
		return DefaultTasksRemote
	}
	return remote
}

// ConflictRemoteName is the remote a conflict's wording names: remote, or
// origin when it is empty.
func ConflictRemoteName(remote string) string {
	return conflictRemote(remote)
}

// ConflictRemote is what a conflict's Remote member holds for remote: the
// name, or nothing for origin.
func ConflictRemote(remote string) string {
	if remote == DefaultTasksRemote {
		return ""
	}
	return remote
}

// DescriptionConflict presents the three descriptions a caller needs to write
// a replacement. A replay merges two edits that changed different lines (a
// description.merge); these are the edits it could not merge. Workbook never
// writes a marker or a half-merged text into a commit; the values are
// reported and the local operation is dropped.
type DescriptionConflict struct {
	Base   string `json:"base"`
	Ours   string `json:"ours"`
	Theirs string `json:"theirs"`
}

// DependencyConflict carries the rejected edge and the existing path that
// closes it into a cycle. Path starts at To and ends at From.
type DependencyConflict struct {
	From string   `json:"from"`
	To   string   `json:"to"`
	Path []string `json:"path"`
}

// TombstoneConflict carries the local operation that could not apply to a
// task the fetched history had already tombstoned.
type TombstoneConflict struct {
	OperationID string        `json:"operationId"`
	Operation   OperationType `json:"operation"`
	Field       string        `json:"field,omitempty"`
	Value       string        `json:"value,omitempty"`
}

// CommentRemovedConflict lists the local comment edits a replay dropped
// because the fetched history had removed their comments, and where their text
// can still be read.
//
// ParkedRef is this clone's parked tip, which holds every dropped edit's
// commit. It is never pushed, so the edits are recoverable only on the clone
// that reported them. A parked tip holding such an edit is not retired by the
// retention bound: it is reported as a set-aside edit until somebody copies the
// text back into a new comment or dismisses it.
type CommentRemovedConflict struct {
	ParkedRef string               `json:"parkedRef"`
	Edits     []DroppedCommentEdit `json:"edits"`
}

// DroppedCommentEdit is one dropped comment edit: the comment it edited, the
// operation and the parked commit that recorded it, and the text it wrote.
type DroppedCommentEdit struct {
	CommentID   string `json:"commentId"`
	OperationID string `json:"operationId"`
	Commit      string `json:"commit"`
	Body        string `json:"body"`
}

// StopsReplay reports a conflict that stopped its task's replay and needs a
// decision: every type except comment-removed, which is a report of an edit
// the fold dropped and never refuses or fails a command.
func (conflict Conflict) StopsReplay() bool {
	return conflict.Type != ConflictCommentRemoved
}

// StoppingConflicts returns the conflicts in the list that stopped replay.
func StoppingConflicts(conflicts []Conflict) []Conflict {
	var stopping []Conflict
	for _, conflict := range conflicts {
		if conflict.StopsReplay() {
			stopping = append(stopping, conflict)
		}
	}
	return stopping
}

// ConflictError summarizes a conflict list as the command's failure. The
// envelope carries the detail; this message only has to tell a person which
// task or how many need a decision. Only conflicts that stopped replay are a
// failure, so a comment-removed report in the list is not counted; a caller
// passes at least one conflict that stopped replay.
func ConflictError(conflicts []Conflict) error {
	if stopping := StoppingConflicts(conflicts); len(stopping) > 0 {
		conflicts = stopping
	}
	if len(conflicts) == 1 {
		return Errorf(CategoryConflict, "task %s: %s", conflicts[0].TaskID, ConflictDetail(conflicts[0]))
	}
	return Errorf(
		CategoryConflict,
		"%d task(s) need a decision before their local operations can be replayed",
		len(conflicts),
	)
}

// ConflictDetail renders one conflict as a single line for terminal output and
// per-task synchronization detail.
func ConflictDetail(conflict Conflict) string {
	switch conflict.Type {
	case ConflictDescription:
		return "the description changed here and on " + conflictRemote(conflict.Remote) + "; reapply the wanted text"
	case ConflictDependencyCycle:
		return "the dependency on " + conflict.Dependency.To + " would close a cycle against the fetched graph"
	case ConflictTombstone:
		return conflictRemote(conflict.Remote) + " tombstoned this task, so the local " +
			string(conflict.Tombstone.Operation) + " operation cannot apply"
	case ConflictCommentRemoved:
		return commentRemovedDetail(conflict)
	default:
		return string(conflict.Type)
	}
}

func commentRemovedDetail(conflict Conflict) string {
	remote := conflictRemote(conflict.Remote)
	detail := conflict.CommentRemoved
	if detail == nil || len(detail.Edits) == 0 {
		return remote + " removed a comment this clone edited, so the edit was dropped"
	}
	if len(detail.Edits) == 1 {
		return remote + " removed comment " + detail.Edits[0].CommentID +
			", so the local edit of it was dropped; its text is kept in " + detail.ParkedRef
	}
	comments := make([]string, 0, len(detail.Edits))
	seen := make(map[string]struct{}, len(detail.Edits))
	for _, edit := range detail.Edits {
		if _, found := seen[edit.CommentID]; found {
			continue
		}
		seen[edit.CommentID] = struct{}{}
		comments = append(comments, edit.CommentID)
	}
	return remote + " removed comment(s) " + strings.Join(comments, ", ") + ", so " +
		strconv.Itoa(len(detail.Edits)) + " local edit(s) of them were dropped; their text is kept in " + detail.ParkedRef
}

// ConfigConflictType discriminates the concurrent configuration situations
// Workbook refuses to decide on its own.
//
// This is a second, separate union rather than four more members on
// ConflictType, and deliberately so. The task union names situations that stop
// one task's replay and are reported against a task ID; these name situations
// that stop the project's configuration replay and are reported against a
// status or a priority. Merging them would give every consumer of a task
// conflict a member that can never be populated for it, and would make the
// task union — which is documented as closed and small — open.
type ConfigConflictType string

const (
	// ConfigConflictStatusRename reports two renames of the same status to
	// different tokens. The fold keeps whichever applied first and leaves the
	// other's token unclaimed, which converges but discards an intent.
	ConfigConflictStatusRename ConfigConflictType = "status-rename"
	// ConfigConflictStatusRetired reports a status removed on both sides into
	// different destinations, or an operation whose subject the fetched
	// history had already retired. Where a task's tasks land is not something
	// a tiebreak should decide.
	ConfigConflictStatusRetired ConfigConflictType = "status-retired"
	// ConfigConflictStatusDefinition reports two definitions of the same
	// status name that disagree — most often two clones adding the same status
	// with different labels. The fold keeps the first; this reports the
	// discarded one so the label is not lost silently.
	ConfigConflictStatusDefinition ConfigConflictType = "status-definition"
	// ConfigConflictStatusArity reports a replay whose result violates an arity
	// rule the author's clone would have refused. ApplyConfig normalizes it so
	// the project stays usable; this names what was normalized, because the
	// repair picked a status by position and nobody chose it.
	ConfigConflictStatusArity ConfigConflictType = "status-arity"
	// ConfigConflictRootVocabulary reports two configuration ledgers that were
	// started from different vocabularies. Adopting one root over the other is
	// how unrelated ledgers converge, and it is safe only while both roots say
	// the same thing; when they do not, adopting silently redefines the whole
	// project — a column can vanish with tasks in it, or appear in a project
	// that never had it.
	//
	// It is the one status-set member that names no status, because the two
	// intents disagree about the starting point rather than about one column.
	// Consumers that render a status render nothing for it; both vocabularies
	// are in Ours and Theirs.
	ConfigConflictRootVocabulary ConfigConflictType = "root-vocabulary"
	// ConfigConflictDisplaySetting reports two clones setting the same display
	// setting to different things, or one setting it while the other cleared it.
	// What is lost is the local intent, but not for the reason the status
	// members lose it: the display fold is last-write-wins, so a replayed local
	// operation would overwrite upstream's value rather than lose to it. Origin's
	// value survives because the replay stops at the first conflict and the
	// clone adopts origin's ledger whole — this is the report of what that
	// adoption drops.
	//
	// Like root-vocabulary it names no status, because a display setting is a
	// property of the project rather than of a column; the setting it is about is
	// named in Detail, where a consumer that renders a status renders nothing.
	// Two clones that chose the same value are not a conflict — there is nothing
	// for anybody to decide — and two clones that changed different settings are
	// not either, because the section holds three independent values.
	ConfigConflictDisplaySetting ConfigConflictType = "display-setting"
	// ConfigConflictPriorityRename reports two renames of the same priority to
	// different tokens. The fold keeps whichever applied first and leaves the
	// other's token unclaimed, which converges but discards an intent — the
	// same loss ConfigConflictStatusRename reports for a status.
	ConfigConflictPriorityRename ConfigConflictType = "priority-rename"
	// ConfigConflictPriorityRetired reports a priority removed on both sides
	// into different destinations, or an operation whose subject the fetched
	// history had already retired. Where a task's priority lands is not
	// something a tiebreak should decide.
	ConfigConflictPriorityRetired ConfigConflictType = "priority-retired"
	// ConfigConflictPriorityDefinition reports two definitions of the same
	// priority name that disagree — most often two clones adding the same
	// priority with different labels, ranks or colors. The fold keeps the
	// first; this reports the discarded one so it is not lost silently.
	//
	// A color disagreement lands here rather than getting a type of its own.
	// Color is a field inside a priority's definition, the same as its label,
	// and neither a color nor a label disagreement is a decision worth
	// stopping for: both arrive through an in-place edit — priority.recolor,
	// priority.relabel — that is last-write-wins, exactly like a display
	// setting's fold. What earns ConfigConflictDisplaySetting a type of its
	// own is not that its fold is last-write-wins while a priority's is not —
	// applyRecolor and applyRelabel are last-write-wins too — it is that a
	// display setting's classifier compares the edit's value against what is
	// stored and stops for a disagreement, while classifyConfigPrioritySubject
	// (like classifyConfigSubject for a relabel) never does: it only asks
	// whether the subject still exists. A color could only reach this type
	// through the one classifier that does compare values,
	// classifyConfigPriorityAdd, and priority.add can never carry a color —
	// see its own comment.
	ConfigConflictPriorityDefinition ConfigConflictType = "priority-definition"
	// ConfigConflictPriorityArity reports a replay whose result violates the
	// one arity rule a priority vocabulary carries: exactly one priority
	// tagged default. ApplyConfig normalizes it so the project stays usable;
	// this names what was normalized, because the repair picked a priority by
	// position and nobody chose it — the same report ConfigConflictStatusArity
	// makes for a status role.
	ConfigConflictPriorityArity ConfigConflictType = "priority-arity"
)

// ConfigConflict names one status or priority whose configuration replay
// needs a decision.
//
// Ours and Theirs carry the two competing values in whatever form the type
// implies — two rename targets, two destinations, two labels — as strings,
// because a caller renders them rather than acting on them, and a union of
// detail structs would be four types to carry one pair each.
type ConfigConflict struct {
	Type   ConfigConflictType `json:"type"`
	Status Status             `json:"status"`
	// Priority names the priority a priority-set conflict is about, populated
	// instead of Status. Status cannot hold a priority — it is a distinct type,
	// the same distinction that keeps a task's status and its priority from
	// colliding everywhere else — so reusing it would mislabel every priority
	// conflict as a status. omitempty keeps every conflict recorded before this
	// field existed, and every status conflict recorded after, byte-identical.
	Priority Priority `json:"priority,omitempty"`
	Ours     string   `json:"ours,omitempty"`
	Theirs   string   `json:"theirs,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	// Remote names the remote whose ledger the conflict was met against, when
	// that is not origin, as Conflict.Remote does.
	Remote string `json:"remote,omitempty"`
}

// ConfigConflictError summarizes a configuration conflict list as the command's
// failure.
func ConfigConflictError(conflicts []ConfigConflict) error {
	if len(conflicts) == 1 {
		conflict := conflicts[0]
		// A priority conflict names its subject in Priority, not Status, so it
		// gets its own prefix rather than falling into the status-shaped
		// branches below — reusing "status %s" would mislabel it.
		if conflict.Priority != "" {
			return Errorf(CategoryConflict, "priority %s: %s", conflict.Priority, ConfigConflictDetail(conflict))
		}
		// A conflict about the ledger's starting point names no status, so the
		// message leads with what happened rather than with an empty name.
		if conflict.Status == "" {
			return Errorf(CategoryConflict, "%s", ConfigConflictDetail(conflict))
		}
		return Errorf(CategoryConflict, "status %s: %s", conflict.Status, ConfigConflictDetail(conflict))
	}
	return Errorf(
		CategoryConflict,
		"%d configuration change(s) need a decision before the project configuration can be replayed",
		len(conflicts),
	)
}

// ConfigConflictDetail renders one configuration conflict as a single line.
func ConfigConflictDetail(conflict ConfigConflict) string {
	if conflict.Detail != "" {
		return conflict.Detail
	}
	remote := conflictRemote(conflict.Remote)
	switch conflict.Type {
	case ConfigConflictStatusRename:
		return "this status was renamed to " + conflict.Ours + " here and to " + conflict.Theirs + " on " + remote
	case ConfigConflictStatusRetired:
		return "this status was removed into " + conflict.Ours + " here and into " + conflict.Theirs + " on " + remote
	case ConfigConflictStatusDefinition:
		return "this status was defined as " + conflict.Ours + " here and as " + conflict.Theirs + " on " + remote
	case ConfigConflictStatusArity:
		return "replaying this change left the project without a required status role"
	case ConfigConflictRootVocabulary:
		return "this project's configuration started from " + conflict.Ours +
			" here and from " + conflict.Theirs + " on " + remote
	case ConfigConflictDisplaySetting:
		// Reached only by a conflict somebody built without a detail line; the
		// classifier always writes one, because the setting's name is the whole
		// subject and this union has no member to put it in.
		return "this display setting was changed here and on " + remote
	case ConfigConflictPriorityRename:
		return "this priority was renamed to " + conflict.Ours + " here and to " + conflict.Theirs + " on " + remote
	case ConfigConflictPriorityRetired:
		return "this priority was removed into " + conflict.Ours + " here and into " + conflict.Theirs + " on " + remote
	case ConfigConflictPriorityDefinition:
		return "this priority was defined as " + conflict.Ours + " here and as " + conflict.Theirs + " on " + remote
	case ConfigConflictPriorityArity:
		return "replaying this change left the project without a required priority role"
	default:
		return string(conflict.Type)
	}
}

// DependencyClosingPath returns the existing dependency path that adding the
// edge from -> to would close into a cycle, or nil when the edge is safe. The
// returned path starts at to and ends at from.
//
// dependencies must contain only tasks that participate in scheduling; a
// tombstoned task is absent, which matches the eligibility rule `workbook next`
// applies.
func DependencyClosingPath(dependencies map[string][]string, from, to string) []string {
	if from == to {
		return []string{from}
	}

	path := []string{}
	visited := make(map[string]struct{}, len(dependencies))
	var visit func(string) bool
	visit = func(id string) bool {
		if _, seen := visited[id]; seen {
			return false
		}
		visited[id] = struct{}{}
		path = append(path, id)
		if id == from {
			return true
		}
		for _, dependency := range dependencies[id] {
			if visit(dependency) {
				return true
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if !visit(to) {
		return nil
	}
	return path
}

package core

import (
	"fmt"
	"strconv"
	"strings"
)

// RelicConflictType discriminates the situations that stop a relic's replay.
// It is a union of its own, beside the task and configuration unions, because
// a relic conflict is reported against a relic and a part.
type RelicConflictType string

const (
	// RelicConflictBody reports a part whose body was saved here and on the
	// remote from the same version, to different bytes. Neither text is
	// dropped: the remote's stands and this clone's is parked.
	RelicConflictBody RelicConflictType = "body"
	// RelicConflictTombstone reports local changes to a relic the remote had
	// already deleted.
	RelicConflictTombstone RelicConflictType = "tombstone"
	// RelicConflictDropped reports a local change to a part the remote's
	// checkpoint turned into a stub, whose content is gone.
	RelicConflictDropped RelicConflictType = "dropped"
)

// RelicBodyVersion is one version of a part's body in a conflict report: its
// version, label, size and blob, and its content as exactly one of Text and
// Base64 when the content was read. See SetRelicBodyVersionContent.
type RelicBodyVersion struct {
	Version string  `json:"version"`
	Format  string  `json:"format,omitempty"`
	Bytes   int64   `json:"bytes"`
	Object  string  `json:"object"`
	Text    *string `json:"text,omitempty"`
	Base64  *string `json:"base64,omitempty"`
}

// RelicMergeReason says why a body conflict's two edits were not merged.
type RelicMergeReason string

const (
	// RelicMergeOverlap is two edits that change the same or touching lines.
	RelicMergeOverlap RelicMergeReason = "overlap"
	// RelicMergeTooManyChanges is edits too many, or too costly to compare,
	// to merge within the merge's bounds.
	RelicMergeTooManyChanges RelicMergeReason = "too-many-changes"
	// RelicMergeTooLarge is a merged text over MaxRelicBodyBytes.
	RelicMergeTooLarge RelicMergeReason = "too-large"
	// RelicMergeNotText is a text of the three that is not valid UTF-8.
	RelicMergeNotText RelicMergeReason = "not-text"
	// RelicMergeFormat is format labels that differ among the three.
	RelicMergeFormat RelicMergeReason = "format"
	// RelicMergeNoBase is a part with no body at the version both edits
	// started from, or at the version that stands.
	RelicMergeNoBase RelicMergeReason = "no-base"
	// RelicMergeBaseDropped is an edit from a history a compaction replaced,
	// whose starting version can no longer be trusted to be shared.
	RelicMergeBaseDropped RelicMergeReason = "base-dropped"
	// RelicMergeUnmergeable is a stale save of a shape no honest writer
	// makes, which is never merged.
	RelicMergeUnmergeable RelicMergeReason = "unmergeable"
)

// RelicBodyConflict carries the three bodies of a body conflict. Base is the
// part's body at the parent of the local commit whose save stopped the replay,
// the version that save started from, nil when the part had none there; Ours
// is the body at the parked local tip; Theirs is the body at the fetched tip,
// which is the one that stands. Reason says why the edits were not merged,
// and Overlaps, set only for overlap, where they meet in Base's lines.
type RelicBodyConflict struct {
	Base     *RelicBodyVersion  `json:"base,omitempty"`
	Ours     RelicBodyVersion   `json:"ours"`
	Theirs   RelicBodyVersion   `json:"theirs"`
	Reason   RelicMergeReason   `json:"reason,omitempty"`
	Overlaps []LineMergeOverlap `json:"overlaps,omitempty"`
}

// RelicTombstoneConflict names the local operation that could not apply to a
// relic the fetched history had already deleted.
type RelicTombstoneConflict struct {
	OperationID string             `json:"operationId"`
	Operation   RelicOperationType `json:"operation"`
}

// RelicUnappliedOperation is a local operation a replay did not apply, other
// than the one its conflict names. Commit is the local commit whose
// operation.json holds it.
type RelicUnappliedOperation struct {
	OperationID string             `json:"operationId"`
	Operation   RelicOperationType `json:"operation"`
	Commit      string             `json:"commit"`
}

// RelicConflict is one conflict a relic's replay met. ParkedRef names the
// ref that keeps the local tip, and Unreplayed counts the local packs that
// were not replayed.
//
// A replay goes on past a body or dropped conflict: every pack is written, the
// fold ignores the operations the conflict set aside, and Unreplayed is 0.
// Unapplied then lists, oldest first, the conflict's own operations after the
// one it names: the later saves of the part's body, whose text the parked tip
// holds, or the other changes to the stub. One relic can report several such
// conflicts, one per part. A replay stops on a tombstone conflict, and on a
// link added from a stub: Unapplied then lists every operation of the packs
// not replayed other than the one the conflict names and those the remote
// already holds. Remote names the remote when it is not origin.
type RelicConflict struct {
	RelicID    string                    `json:"relicId"`
	Type       RelicConflictType         `json:"type"`
	Part       string                    `json:"part,omitempty"`
	Body       *RelicBodyConflict        `json:"body,omitempty"`
	Tombstone  *RelicTombstoneConflict   `json:"tombstone,omitempty"`
	ParkedRef  string                    `json:"parkedRef,omitempty"`
	Unreplayed int                       `json:"unreplayed"`
	Unapplied  []RelicUnappliedOperation `json:"unapplied,omitempty"`
	Remote     string                    `json:"remote,omitempty"`
}

// SetRelicBodyVersionContent fills in a version's content as a relic document
// carries a body: the text when the bytes are valid UTF-8, their base64 when
// they are not. It replaces whatever content the version held.
func SetRelicBodyVersionContent(version *RelicBodyVersion, content []byte) {
	version.Text, version.Base64 = relicBodyTextOrBase64(content)
}

// RelicConflictError summarizes a relic conflict list as the command's
// failure. The envelope carries each conflict in full.
//
// One relic can hold several conflicts, one per part, so the summary counts
// relics and conflicts apart.
func RelicConflictError(conflicts []RelicConflict) error {
	if len(conflicts) == 1 {
		return Errorf(CategoryConflict, "%s", RelicConflictDetail(conflicts[0]))
	}
	relics := map[string]struct{}{}
	for _, conflict := range conflicts {
		relics[conflict.RelicID] = struct{}{}
	}
	if len(relics) == 1 {
		return Errorf(CategoryConflict, "relic %s has %d conflicts that need a decision", conflicts[0].RelicID, len(conflicts))
	}
	if len(relics) == len(conflicts) {
		return Errorf(CategoryConflict, "%d relics have a conflict that needs a decision", len(relics))
	}
	return Errorf(CategoryConflict, "%d relics have %d conflicts that need a decision", len(relics), len(conflicts))
}

// RelicConflictFailure is a command's failure on relic conflicts it met
// itself, such as a relic update whose save from an older version could not
// be merged. Its category is conflict and its message RelicConflictError's;
// the caller puts Conflicts in the envelope's relicConflict list.
type RelicConflictFailure struct {
	Conflicts []RelicConflict
}

func (failure RelicConflictFailure) Error() string { return failure.Unwrap().Error() }

// Unwrap is the categorized error, so CategoryOf reads conflict.
func (failure RelicConflictFailure) Unwrap() error { return RelicConflictError(failure.Conflicts) }

// RelicConflictDetail renders one relic conflict as a single line that names
// the relic, says what happened and what to do. It never holds body text.
func RelicConflictDetail(conflict RelicConflict) string {
	relic := "relic " + conflict.RelicID + ": "
	remote := conflictRemote(conflict.Remote)
	switch conflict.Type {
	case RelicConflictBody:
		if relicReplayWentOn(conflict) {
			return relic + relicBodyConflictDetail(conflict, remote) + relicAppliedDetail(conflict,
				" later save(s) of this part's body were not applied either, and the text saved here holds them: ", false)
		}
		return relic + relicBodyConflictDetail(conflict, remote) + relicUnappliedDetail(conflict, "saving the body")
	case RelicConflictTombstone:
		detail := remote + " deleted this relic, so the local changes cannot apply"
		if conflict.Tombstone != nil {
			detail = fmt.Sprintf("%s deleted this relic, so the local %s operation %s cannot apply",
				remote, conflict.Tombstone.Operation, conflict.Tombstone.OperationID)
		}
		if conflict.ParkedRef != "" {
			detail += "; the local changes are kept at " + conflict.ParkedRef
		}
		return relic + detail + "; to keep them, run `workbook relic restore " + conflict.RelicID +
			"` and make the changes again" + relicUnappliedDetail(conflict, "the restore")
	case RelicConflictDropped:
		detail := "part " + conflict.Part + ": " + remote +
			" compacted this relic and dropped the part's content, so the local change to it cannot apply"
		if conflict.ParkedRef != "" {
			detail += "; the local changes are kept at " + conflict.ParkedRef
		}
		detail += "; `workbook relic show " + conflict.RelicID + "#" + conflict.Part +
			"` shows when it was removed and dropped"
		if relicReplayWentOn(conflict) {
			return relic + detail + relicAppliedDetail(conflict, " other local change(s) to this part were not applied either: ", true)
		}
		return relic + detail + relicUnappliedDetail(conflict, "this sync")
	default:
		return relic + string(conflict.Type)
	}
}

// relicBodyConflictDetail is a body conflict's detail after the relic: the
// three commands of the recovery when the local tip is parked, and the two
// that still apply when it is not.
func relicBodyConflictDetail(conflict RelicConflict, remote string) string {
	if relicUpdateBodyConflict(conflict) {
		return relicUpdateBodyConflictDetail(conflict)
	}
	part := conflict.Part
	detail := "part " + part + ": the body was saved here and on " + remote +
		" from the same version; the text from " + remote + " stands" + relicMergeReasonDetail(conflict.Body)
	show := "`workbook relic show " + conflict.RelicID + "#" + part + " --body > current.md`"
	if conflict.ParkedRef == "" {
		return detail + "; run " + show + " to read it, combine it with the text saved here in mine.md, then run " +
			"`workbook relic update " + conflict.RelicID + " --part " + part + " --body-file mine.md --base <version>`" +
			" with the version it shows"
	}
	theirs := "<version>"
	if conflict.Body != nil && conflict.Body.Theirs.Version != "" {
		theirs = conflict.Body.Theirs.Version
	}
	base, combine := "", "combine the two in mine.md"
	if conflict.Body != nil && conflict.Body.Base != nil && conflict.Body.Base.Object != "" {
		base = "`git cat-file blob " + conflict.Body.Base.Object + " > base.md` to write the text the save here started from, "
		combine = "combine the edits in mine.md"
	}
	return detail + "; the text saved here is kept at " + conflict.ParkedRef +
		"; run `git cat-file blob " + conflict.ParkedRef + ":parts/" + part + "/body > mine.md` to write it, " +
		base + show + " to write the text that stands, " + combine + ", then run " +
		"`workbook relic update " + conflict.RelicID + " --part " + part + " --body-file mine.md --base " + theirs + "`"
}

// relicUpdateBodyConflict reports whether a body conflict is a relic update's
// own: its save was never recorded, so ours has no version. Every conflict a
// replay meets names the local save it parked.
func relicUpdateBodyConflict(conflict RelicConflict) bool {
	return conflict.Body != nil && conflict.Body.Ours.Version == ""
}

// relicUpdateBodyConflictDetail is the detail of a relic update's body
// conflict: the version the save started from and the one that stands, why
// they were not merged, and how to save the edits again.
func relicUpdateBodyConflictDetail(conflict RelicConflict) string {
	part, body := conflict.Part, conflict.Body
	theirs := body.Theirs.Version
	var detail string
	if body.Base != nil {
		detail = "part " + part + ": this save started from version " + body.Base.Version +
			", and the body has since been saved as version " + theirs + relicMergeReasonDetail(body)
	} else {
		detail = "part " + part + ": this save started from a version that was dropped when the relic was compacted" +
			", so it cannot be merged onto version " + theirs
	}
	return detail + "; nothing was saved; the file given still holds this save's text; run `workbook relic show " +
		conflict.RelicID + "#" + part + " --body > current.md` to write the text that stands, make the edits again in current.md, " +
		"then run `workbook relic update " + conflict.RelicID + " --part " + part + " --body-file current.md --base " + theirs + "`"
}

// relicMergeReasonDetail says why a body conflict's edits were not merged, as
// a clause that follows a semicolon, or "" when the conflict gives no reason.
func relicMergeReasonDetail(body *RelicBodyConflict) string {
	if body == nil || body.Reason == "" {
		return ""
	}
	if body.Reason == RelicMergeOverlap {
		if len(body.Overlaps) == 0 {
			return "; the edits overlap"
		}
		ranges := make([]string, 0, len(body.Overlaps))
		for _, overlap := range body.Overlaps {
			switch {
			case overlap.BaseLines == 0:
				ranges = append(ranges, "after "+strconv.Itoa(overlap.BaseStart))
			case overlap.BaseLines == 1:
				ranges = append(ranges, strconv.Itoa(overlap.BaseStart))
			default:
				ranges = append(ranges, strconv.Itoa(overlap.BaseStart)+"-"+strconv.Itoa(overlap.BaseStart+overlap.BaseLines-1))
			}
		}
		return "; the edits overlap at base lines " + strings.Join(ranges, ", ")
	}
	return "; it cannot be merged: " + relicMergeReasonWords(body.Reason)
}

// relicMergeReasonWords is a reason other than overlap in words.
func relicMergeReasonWords(reason RelicMergeReason) string {
	switch reason {
	case RelicMergeTooManyChanges:
		return "the edits change too many lines to compare"
	case RelicMergeTooLarge:
		return fmt.Sprintf("the merged text would be over the %d byte limit for a body", MaxRelicBodyBytes)
	case RelicMergeNotText:
		return "one of the texts is not UTF-8 text"
	case RelicMergeFormat:
		return "the texts carry different format labels"
	case RelicMergeNoBase:
		return "the part had no body at the version one of the edits started from"
	case RelicMergeBaseDropped:
		return "the save here was made in a history that a compaction replaced"
	case RelicMergeUnmergeable:
		return "the saves recorded here do not follow from the version they started from"
	default:
		return string(reason)
	}
}

// relicUnappliedNamed bounds how many unapplied operations a detail names.
const relicUnappliedNamed = 5

// relicReplayWentOn reports whether a sync's replay went on past the
// conflict: it parked the local tip and replayed every local commit.
func relicReplayWentOn(conflict RelicConflict) bool {
	return conflict.ParkedRef != "" && conflict.Unreplayed == 0
}

// relicAppliedDetail is the end of the detail of a conflict the replay went
// on past: that the other local changes were applied, then the conflict's own
// operations that were not, named by type and ID as relicUnappliedDetail
// names them, with how to see each when show is set.
func relicAppliedDetail(conflict RelicConflict, what string, show bool) string {
	detail := "; this checkout's other local changes to the relic were applied"
	unapplied := conflict.Unapplied
	if len(unapplied) == 0 {
		return detail
	}
	detail += "; " + strconv.Itoa(len(unapplied)) + what + relicUnappliedList(unapplied)
	if show {
		detail += "; `git cat-file blob " + unapplied[0].Commit + ":operation.json` shows the first, " +
			"and the report's `unapplied` list under --json gives the commit of each"
	}
	return detail
}

// relicUnappliedList names up to relicUnappliedNamed operations by type and
// ID, and counts the rest.
func relicUnappliedList(unapplied []RelicUnappliedOperation) string {
	named := make([]string, 0, relicUnappliedNamed)
	for index, operation := range unapplied {
		if index == relicUnappliedNamed {
			break
		}
		named = append(named, string(operation.Operation)+" "+operation.OperationID)
	}
	list := strings.Join(named, ", ")
	if more := len(unapplied) - len(named); more > 0 {
		list += " and " + strconv.Itoa(more) + " more"
	}
	return list
}

// relicUnappliedDetail is the end of the detail of a conflict that stopped the
// replay, naming the other local changes it did not apply, or "" when there
// are none. It names each
// by its operation type and ID, never by anything the relic holds, and says
// how to see them and to make them again after the recovery.
func relicUnappliedDetail(conflict RelicConflict, after string) string {
	unapplied := conflict.Unapplied
	if len(unapplied) == 0 {
		return ""
	}
	detail := "; " + strconv.Itoa(len(unapplied)) + " other local change(s) were not applied either: " + relicUnappliedList(unapplied)
	if conflict.ParkedRef != "" {
		detail += "; they are kept at " + conflict.ParkedRef
	}
	return detail + "; `git cat-file blob " + unapplied[0].Commit + ":operation.json` shows the first, " +
		"and the report's `unapplied` list under --json gives the commit of each; make them again after " + after
}

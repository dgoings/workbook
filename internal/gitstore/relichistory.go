package gitstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dgoings/workbook/internal/core"
)

// What makes a relic commit valid. For a commit with pack P, its parent commit
// (none for the root) and its stored record S:
//
//	R1  S is what folding P onto the parent's record computes, byte for byte.
//	R2  The tree holds operation.json, state.json and links.json as regular
//	    blobs and, exactly when the state lists a part, the tree parts. A root
//	    commit has no parent and opens with relic.create or, for a compacted
//	    relic, is one history.checkpoint; every other commit has exactly one
//	    parent.
//	R3  parts/ holds one subtree per part the state lists, named by part ID.
//	    Each holds fields.json, body exactly when the state records a body,
//	    and nothing else.
//	R4  A fields.json is at most 4194304 bytes, the ceiling for one stored
//	    object, and each value in it is at most 16384 bytes. A body is at
//	    most 1048576 bytes and is the size the state records.
//	R5  A part P does not name has the subtree it had in the parent.
//	R6  A part's body differs from the parent's only when this commit saved
//	    it: the state's body version for it is the ID of an operation in P,
//	    and the part is new in this commit or that version is not the one in
//	    the parent's state. A repeated part.body.set, which leaves the
//	    version as it was, therefore cannot carry new text. (A repeated
//	    part.add never gets here: the fold refuses it, which is R1.)
//	R7  A part's fields.json is its parent's with P's field operations for it
//	    applied in order. For a part P adds, it is a canonical fields document
//	    that agrees with any field operations P carries for it.
//
// And one rule about what a merge keeps (R-merges), since generation nine:
//
//	The tree holds merges, a tree, exactly when P holds a part.body.merge.
//	merges/ holds one regular blob per part.body.merge of P, named by its
//	ID, and nothing else. Each blob is the size the save its merge names as
//	its other side records, and is UTF-8 text. No checkpoint root holds one,
//	since its pack is one history.checkpoint.
//
// A stub, a part whose content a checkpoint dropped, has a subtree that never
// changes after the checkpoint: the fold ignores every operation naming one,
// so R5 holds it to its parent's subtree whether P names it or not, and R7
// never applies P's field operations to it.
//
// A checkpoint root has no parent to follow from, so R1, R5, R6 and R7 give
// way to the root rules core.ValidateRelicCheckpointRoot holds its pack and
// record to, and to one more judged by object ID:
//
//	R7  Each stub's fields.json is the canonical empty fields document, the
//	    object Git names it by in this repository's format. Every other
//	    part's fields.json is a canonical fields document, which takes a read
//	    and is checked where the rest of R7 is.
//
// R-merges is judged from the tree listing and sizes, except that each blob is
// text, which takes reading it and is checked only by `workbook validate`.
//
// R1 to R6 are judged from object IDs and sizes, except the limit on one field
// value, which takes reading the fields.json that holds it. So is one case of
// R7: a part that P names without setting or clearing a field, and that the
// parent has, keeps its fields.json object. The rest of R7 reads the
// fields.json of the parts P names, and only `workbook validate` pays for
// that; it is also where the limit on one field value is checked for a
// history, since a value enters a fields.json only in a commit that names its
// part. A read of a part's fields checks it for the part read.
//
// No rule limits how large one part's fields are together, or one relic's
// properties: those are totals, checked when a change makes one grow and
// never when a relic is read, like the number of parts.
//
// One thing no rule about a commit and its parent can hold: an operation ID
// is used once in a relic's history, the operations a checkpoint lists as
// replaced included. The fold refuses the reuse the parent's state shows, a
// part's ID or a body's current version taken again. Any other reuse is seen
// only by the walk over the whole history, ValidateRelicHistory, which keeps
// every ID it has passed along that one history, and every ID the checkpoint
// it is rooted at lists, and compares nothing across refs.
//
// The rules are this build's. A commit whose pack or state declares a newer
// generation is not judged by them: it is neither valid nor corrupt here, and
// the commands that would have to know which refuse it as written by a newer
// Workbook.

// RelicPartObjects names what one part stores in one commit: its subtree and
// the blobs in it, with their sizes as Git reports them. Body is empty, and
// BodyBytes zero, when the part has no body.
type RelicPartObjects struct {
	Tree, Fields, Body     string
	FieldsBytes, BodyBytes int64
}

// RelicMergeObject is one entry of a commit's merges/ tree: the blob that
// keeps the other side's text of one part.body.merge, and its size as Git
// reports it.
type RelicMergeObject struct {
	Blob  string
	Bytes int64
}

// RelicCommit is one relic commit read for checking against the rules: its
// documents, its parent and the objects of every part its state lists. Parent
// is empty for a root. Parts is nil for a commit this build cannot judge
// because it declares a newer generation. Merges holds the entries of the
// commit's merges/ tree by name, and is nil for a commit whose pack holds no
// part.body.merge.
type RelicCommit struct {
	ObjectID  string
	Parent    string
	Operation core.RelicOperationPack
	Record    core.RelicRecord
	Parts     map[string]RelicPartObjects
	Merges    map[string]RelicMergeObject
}

// RelicHistoryFailure names the first commit of a relic's history that breaks
// a rule, or that this build is too old to check.
type RelicHistoryFailure struct {
	Commit string
	Err    error
}

func (commit RelicCommit) needsNewerReader() bool {
	return commit.Operation.RequiresNewerReader() || commit.Record.State.RequiresNewerReader()
}

func newerRelicHistory(relicID string) error {
	return core.Errorf(core.CategoryNewerWriter,
		"relic %s was written by a newer workbook; upgrade workbook to check its history", relicID)
}

// ReadRelicCommit reads one commit of the relic named relicID and checks what
// can be checked from that commit alone: rules R2, R3 and R4, R-merges short
// of reading a blob, that its documents are the bytes this build writes, and
// that they belong to this project and this relic.
//
// A commit that declares a newer generation is returned as far as it can be
// read, with no Parts and none of this build's rules applied.
func (r *Repository) ReadRelicCommit(
	ctx context.Context,
	config core.ProjectConfig,
	relicID, objectID string,
) (RelicCommit, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return RelicCommit{}, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return RelicCommit{}, err
	}
	return r.readRelicCommit(ctx, config, relicID, objectID)
}

// readRelicCommit is ReadRelicCommit for a caller that has already checked the
// repository and its configuration. Whatever it cannot read, the error names
// the relic.
func (r *Repository) readRelicCommit(
	ctx context.Context,
	config core.ProjectConfig,
	relicID, objectID string,
) (RelicCommit, error) {
	commits, errs := r.readRelicCommitDocuments(ctx, config, []core.RelicHead{{RelicID: relicID, ObjectID: objectID}})
	if errs[0] != nil {
		return RelicCommit{}, errs[0]
	}
	if commits[0].needsNewerReader() {
		return commits[0], nil
	}
	r.readRelicCommitParts(ctx, commits, errs)
	if errs[0] != nil {
		return RelicCommit{}, namedRelicError(relicID, errs[0])
	}
	return commits[0], nil
}

// readRelicCommitsPartial is readRelicCommit for many commits at once, each
// read as the relic its head names. The results are in the order of heads. One
// failure never fails another head: a commit that cannot be read, or that
// breaks rule R2, R3 or R4, leaves a zero commit and an error naming its relic
// in its own place, and every other commit is returned.
//
// Git is started at most four times however many heads there are: once for
// every commit's documents, and three times for their parts, as
// readRelicPartObjectsBatch describes. A commit whose pack holds a merge takes
// two more, shared by every such commit: see readRelicMergeObjects.
func (r *Repository) readRelicCommitsPartial(
	ctx context.Context,
	config core.ProjectConfig,
	heads []core.RelicHead,
) ([]RelicCommit, []error) {
	commits, errs := r.readRelicCommitDocuments(ctx, config, heads)
	r.readRelicCommitParts(ctx, commits, errs)
	return commits, errs
}

// readRelicCommitDocuments reads the commit each head names through one Git
// batch process and checks what a tip read checks, which is everything
// ReadRelicCommit checks short of the parts: each commit comes back with Parts
// nil. A head that cannot be read fails alone. Only a response this reader
// cannot follow fails the heads after it too, because nothing after a garbled
// record can be trusted.
func (r *Repository) readRelicCommitDocuments(
	ctx context.Context,
	config core.ProjectConfig,
	heads []core.RelicHead,
) ([]RelicCommit, []error) {
	commits := make([]RelicCommit, len(heads))
	errs := make([]error, len(heads))
	type request struct{ index, objectIDBytes int }
	requests := make([]request, 0, len(heads))
	var input bytes.Buffer
	for index, head := range heads {
		decoded, err := decodeObjectID(head.ObjectID)
		if err != nil {
			errs[index] = namedRelicError(head.RelicID,
				core.Wrap(core.CategoryValidation, "relic commit object ID is invalid", err))
			continue
		}
		requests = append(requests, request{index: index, objectIDBytes: len(decoded)})
		// The same five objects a tip read asks for, so the same check judges them.
		requestRelicTipObjects(&input, head.ObjectID)
	}
	if len(requests) == 0 {
		return commits, errs
	}
	fail := func(failed []request, err error) {
		for _, request := range failed {
			commits[request.index] = RelicCommit{}
			errs[request.index] = namedRelicError(heads[request.index].RelicID, err)
		}
	}

	batch, err := r.startRelicObjectBatch(ctx, input.Bytes())
	if err != nil {
		fail(requests, err)
		return commits, errs
	}
	defer batch.Close()
	for position, request := range requests {
		head := heads[request.index]
		objects, err := readRelicTipObjects(batch)
		if err != nil {
			fail(requests[position:], err)
			return commits, errs
		}
		snapshot, err := validateRelicTip(objects, config, head, request.objectIDBytes)
		if err != nil {
			errs[request.index] = err
			continue
		}
		parent, err := relicCommitParent(objects[0].contents)
		if err != nil {
			errs[request.index] = namedRelicError(head.RelicID, err)
			continue
		}
		commits[request.index] = RelicCommit{
			ObjectID: head.ObjectID, Parent: parent, Operation: snapshot.Operation, Record: snapshot.Record,
		}
	}
	if err := batch.Finish(); err != nil {
		// Git and this reader disagree about the stream, so no record read
		// from it can be trusted.
		fail(requests, err)
	}
	return commits, errs
}

// readRelicCommitParts fills in Parts for every commit that was read, which is
// one whose error is nil, and that this build can judge, through one call of
// readRelicPartObjectsBatch, and Merges for those whose pack holds a merge,
// through readRelicMergeObjects. A commit whose parts break rule R3 or R4, or
// whose merges break R-merges, or that cannot be read, becomes a zero commit
// with the error in its place.
func (r *Repository) readRelicCommitParts(ctx context.Context, commits []RelicCommit, errs []error) {
	indexes := make([]int, 0, len(commits))
	requests := make([]relicPartsRequest, 0, len(commits))
	for index, commit := range commits {
		if errs[index] != nil || commit.needsNewerReader() {
			continue
		}
		indexes = append(indexes, index)
		requests = append(requests, relicPartsRequest{Commit: commit.ObjectID, State: commit.Record.State})
	}
	parts, partErrs := r.readRelicPartObjectsBatch(ctx, requests)
	for position, index := range indexes {
		if partErrs[position] != nil {
			commits[index], errs[index] = RelicCommit{}, partErrs[position]
			continue
		}
		commits[index].Parts = parts[position]
	}
	r.readRelicMergeObjects(ctx, commits, errs)
}

// readRelicMergeObjects fills in Merges for every commit that was read and
// whose pack holds a part.body.merge, and holds each to R-merges short of
// reading a blob. Git is started twice, however many such commits there are,
// and never when there is none:
//
//  1. `cat-file --batch` for each commit's merges tree. Its size is known to
//     the byte from the merges its pack holds, and a larger one is refused
//     from Git's header, before it is read.
//  2. `cat-file --batch-check` for the blobs those trees name, which gives
//     their types and sizes without opening any.
//
// A tip read has already held the top tree to having a merges tree exactly
// when the pack holds a merge. A commit that fails becomes a zero commit with
// the error, naming its relic, in its place.
func (r *Repository) readRelicMergeObjects(ctx context.Context, commits []RelicCommit, errs []error) {
	type mergesRead struct {
		index         int
		merges        []relicPackMerge
		objectIDBytes int
		entries       map[string]RelicMergeObject
	}
	var reads []*mergesRead
	var input bytes.Buffer
	for index, commit := range commits {
		if errs[index] != nil || commit.needsNewerReader() {
			continue
		}
		merges := relicPackMerges(commit.Operation)
		if len(merges) == 0 {
			continue
		}
		decoded, err := decodeObjectID(commit.ObjectID)
		if err != nil {
			errs[index] = core.Wrap(core.CategoryValidation, "relic commit object ID is invalid", err)
			continue
		}
		reads = append(reads, &mergesRead{index: index, merges: merges, objectIDBytes: len(decoded)})
		fmt.Fprintf(&input, "%s:%s\n", commit.ObjectID, relicMergesPath)
	}
	if len(reads) == 0 {
		return
	}
	fail := func(read *mergesRead, err error) {
		commits[read.index], errs[read.index] = RelicCommit{}, err
	}
	failAll := func(remaining []*mergesRead, err error) {
		for _, read := range remaining {
			fail(read, namedRelicError(commits[read.index].Record.State.RelicID, err))
		}
	}

	batch, err := r.startRelicObjectBatch(ctx, input.Bytes())
	if err != nil {
		failAll(reads, err)
		return
	}
	defer batch.Close()
	for position, read := range reads {
		relicID := commits[read.index].Record.State.RelicID
		var expected int64
		for _, merge := range read.merges {
			expected += rawTreeEntryBytes(regularBlobMode, merge.id, read.objectIDBytes)
		}
		object, err := readBatchObjectWithin(batch.Reader(), expected)
		if err != nil {
			failAll(reads[position:], batch.ReadFailure("cannot read relic merges trees from Git batch", err))
			return
		}
		switch {
		case object.missing || object.kind != "tree":
			fail(read, relicDirectoryMissing(relicID, commits[read.index].ObjectID))
			continue
		case object.size > expected:
			fail(read, corruptRelic(relicID, "the commit's %s directory holds more than one entry for each merge in its pack",
				relicMergesPath))
			continue
		case object.refused != nil:
			fail(read, namedRelicError(relicID, object.refused))
			continue
		}
		read.entries = map[string]RelicMergeObject{}
		err = scanRawTreeEntries(object.contents, read.objectIDBytes, "relic merges tree", func(mode, name, objectID string) error {
			if mode != regularBlobMode {
				return corruptRelic(relicID, "the commit's %s/%s is not one regular blob", relicMergesPath, name)
			}
			read.entries[name] = RelicMergeObject{Blob: objectID}
			return nil
		})
		if err != nil {
			fail(read, namedRelicError(relicID, err))
		}
	}
	if err := batch.Finish(); err != nil {
		failAll(reads, err)
		return
	}

	var asked []string
	seen := map[string]struct{}{}
	input.Reset()
	for _, read := range reads {
		if errs[read.index] != nil {
			continue
		}
		for _, entry := range read.entries {
			if _, repeated := seen[entry.Blob]; !repeated {
				seen[entry.Blob] = struct{}{}
				asked = append(asked, entry.Blob)
				fmt.Fprintf(&input, "%s\n", entry.Blob)
			}
		}
	}
	blobs := map[string]relicBlobInfo{}
	if len(asked) > 0 {
		output, err := r.Git(ctx, input.Bytes(), "cat-file", "--batch-check")
		if err == nil {
			blobs, err = parseRelicBlobInfo(output, asked)
		}
		if err != nil {
			var live []*mergesRead
			for _, read := range reads {
				if errs[read.index] == nil {
					live = append(live, read)
				}
			}
			failAll(live, err)
			return
		}
	}
	for _, read := range reads {
		if errs[read.index] != nil {
			continue
		}
		relicID := commits[read.index].Record.State.RelicID
		for name, entry := range read.entries {
			blob := blobs[entry.Blob]
			if blob.missing || blob.kind != "blob" {
				fail(read, corruptRelic(relicID, "the commit's %s/%s is missing from Git or is not a blob", relicMergesPath, name))
				break
			}
			entry.Bytes = blob.size
			read.entries[name] = entry
		}
		if errs[read.index] != nil {
			continue
		}
		commits[read.index].Merges = read.entries
		if err := checkRelicMerges(relicID, commits[read.index].Operation, read.entries); err != nil {
			fail(read, err)
		}
	}
}

// checkRelicMerges holds a commit's merges/ entries to the merges of its pack,
// as R-merges does short of reading a blob: one regular blob per merge, named
// by its ID, of the size of the save the merge names as its other side, and
// nothing else. merges is nil for a commit with no merges tree.
func checkRelicMerges(relicID string, pack core.RelicOperationPack, merges map[string]RelicMergeObject) error {
	want := relicPackMerges(pack)
	if len(want) == 0 {
		if merges != nil {
			return corruptRelic(relicID, "the commit stores %s, but its operation pack holds no part.body.merge", relicMergesPath)
		}
		return nil
	}
	if merges == nil {
		return corruptRelic(relicID, "the commit stores no %s, though its operation pack holds a part.body.merge", relicMergesPath)
	}
	for _, merge := range want {
		entry, stored := merges[merge.id]
		if !stored {
			return corruptRelic(relicID, "the commit's %s has no entry for merge %s", relicMergesPath, merge.id)
		}
		if entry.Bytes != merge.otherBytes {
			return corruptRelic(relicID, "the commit's %s/%s is %d bytes, but the save it merges in records %d bytes",
				relicMergesPath, merge.id, entry.Bytes, merge.otherBytes)
		}
	}
	if len(merges) != len(want) {
		return corruptRelic(relicID, "the commit's %s holds an entry for no merge in its operation pack", relicMergesPath)
	}
	return nil
}

// relicMergeTextReads returns the blobs of a commit's merges/ in name order,
// each to be read and refused unless it is UTF-8 text, the part of R-merges
// that takes a read. checkRelicMerges has already held each to the size its
// merge records, which is within the limit for one body.
func relicMergeTextReads(commit RelicCommit) []relicMergeTextRead {
	if len(commit.Merges) == 0 {
		return nil
	}
	names := make([]string, 0, len(commit.Merges))
	for name := range commit.Merges {
		names = append(names, name)
	}
	sort.Strings(names)
	reads := make([]relicMergeTextRead, len(names))
	for index, name := range names {
		reads[index] = relicMergeTextRead{name: name, blob: commit.Merges[name].Blob}
	}
	return reads
}

// startRelicObjectBatch starts one Git batch process for requests, which holds
// one object name to a line, and tells the test seam what is being asked for.
func (r *Repository) startRelicObjectBatch(ctx context.Context, requests []byte) (*objectBatch, error) {
	if r.relicObjectObserver != nil {
		for _, request := range bytes.Split(bytes.TrimSuffix(requests, []byte{'\n'}), []byte{'\n'}) {
			r.relicObjectObserver(string(request))
		}
	}
	return r.startObjectBatch(ctx, func(writer io.Writer) error {
		_, err := writer.Write(requests)
		return err
	})
}

// relicCommitParent returns the parent a commit object names, or "" for a
// commit with none. A relic commit is never a merge.
func relicCommitParent(contents []byte) (string, error) {
	headerEnd := bytes.Index(contents, []byte("\n\n"))
	if headerEnd < 0 {
		return "", core.Errorf(core.CategoryCorruptData, "relic commit has no header terminator")
	}
	parent := ""
	for _, line := range bytes.Split(contents[:headerEnd], []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("parent ")) {
			continue
		}
		fields := bytes.Fields(line)
		if len(fields) != 2 {
			return "", core.Errorf(core.CategoryCorruptData, "relic commit has an invalid parent header")
		}
		if parent != "" {
			return "", core.Errorf(core.CategoryCorruptData, "relic commit must not be a merge")
		}
		parent = string(fields[1])
		if _, err := decodeObjectID(parent); err != nil {
			return "", core.Wrap(core.CategoryCorruptData, "relic commit parent ID is invalid", err)
		}
	}
	return parent, nil
}

// VerifyRelicTransition checks a commit against its parent, nil for a root.
// Rules R1, R5 and R6, the case of R7 that object IDs settle, and R-merges
// short of reading a blob, need only what ReadRelicCommit returned for the
// two, and are always checked. The rest of R7, which reads the fields.json of
// the parts the commit's pack names, and the rest of R-merges, which reads
// each blob of merges/, are checked when deep is true, through one Git batch
// process.
//
// Either commit declaring a newer generation is CategoryNewerWriter: this
// build cannot say whether one follows from the other.
func (r *Repository) VerifyRelicTransition(ctx context.Context, parent *RelicCommit, commit RelicCommit, deep bool) error {
	reads, err := r.verifyRelicTransitionShallow(ctx, parent, commit)
	if err != nil || !deep {
		return err
	}
	return r.verifyRelicDeepReads(ctx, []relicDeepReads{reads})[0]
}

// verifyRelicTransitionShallow is VerifyRelicTransition short of every read of
// a blob. It returns the reads the rest of the rules need, for
// verifyRelicDeepReads to make, so that a caller checking many commits can
// make all of theirs through one Git process.
func (r *Repository) verifyRelicTransitionShallow(
	ctx context.Context,
	parent *RelicCommit,
	commit RelicCommit,
) (relicDeepReads, error) {
	relicID := commit.Record.State.RelicID
	reads := relicDeepReads{relicID: relicID, operations: commit.Operation.Operations}
	parentID := ""
	if parent != nil {
		parentID = parent.ObjectID
	}
	if commit.Parent != parentID {
		return reads, core.Errorf(core.CategoryValidation,
			"relic %s: commit %s cannot be checked against a commit that is not its parent", relicID, commit.ObjectID)
	}
	if commit.needsNewerReader() || (parent != nil && parent.needsNewerReader()) {
		return reads, newerRelicHistory(relicID)
	}

	var parentRecord *core.RelicRecord
	var parentParts map[string]RelicPartObjects
	if parent != nil {
		parentRecord, parentParts = &parent.Record, parent.Parts
	}
	if err := core.ValidateRelicCheckpoint(parentRecord, commit.Operation, commit.Record); err != nil {
		if core.CategoryOf(err) == core.CategoryNewerWriter {
			return reads, err
		}
		// The fold's refusal is the whole cause: what the pack may not do, or
		// that the stored relic is not what its operations produce.
		return reads, corruptRelic(relicID, "%s", err.Error())
	}
	if err := checkRelicMerges(relicID, commit.Operation, commit.Merges); err != nil {
		return reads, err
	}

	if _, isCheckpoint := commit.Operation.Checkpoint(); parent == nil && isCheckpoint {
		return r.verifyRelicCheckpointRoot(ctx, commit, reads)
	}

	named := make(map[string]struct{})
	for _, partID := range core.RelicPartsNamedBy(commit.Operation) {
		named[partID] = struct{}{}
	}
	fieldsEdited := relicPartsWithFieldOperations(commit.Operation, commit.Record.State.Relic)
	for _, part := range commit.Record.State.Relic.Parts {
		objects := commit.Parts[part.ID]
		before, existed := parentParts[part.ID]
		if part.Dropped != nil {
			// Only a checkpoint makes a stub, so the parent has it too.
			if !existed || objects.Tree != before.Tree {
				return reads, corruptRelic(relicID, "part %s changed, but its content was dropped when the relic was compacted",
					part.ID)
			}
			continue
		}
		if _, isNamed := named[part.ID]; !isNamed {
			if !existed || objects.Tree != before.Tree {
				return reads, corruptRelic(relicID, "part %s changed, but no operation in the commit names it", part.ID)
			}
			continue
		}
		// before.Body is empty for a part the commit adds, which then has a
		// body only if the commit saved one.
		if objects.Body != before.Body && !core.RelicBodySavedBy(parentRecord, commit.Operation, commit.Record, part.ID) {
			return reads, corruptRelic(relicID, "the body of part %s changed, but no operation in the commit saved it", part.ID)
		}
		// The case of rule R7 that takes no read. A part the commit adds is
		// not held to it: its fields arrive in the tree.
		if _, isEdited := fieldsEdited[part.ID]; existed && !isEdited && objects.Fields != before.Fields {
			return reads, corruptRelic(relicID,
				"the fields of part %s changed, but no operation in the commit sets or clears one", part.ID)
		}
	}
	reads.merges = relicMergeTextReads(commit)
	reads.fields = relicFieldsChecks(parentParts, commit, core.RelicPartsNamedBy(commit.Operation), fieldsEdited)
	return reads, nil
}

// verifyRelicCheckpointRoot checks the part of a checkpoint root's rules that
// is Git's to judge, once core has held its pack and record to the root
// rules: each stub's subtree holds the empty fields.json and nothing else,
// which R3 has already held to fields.json and no body. It adds to reads the
// read that holds every other part's fields.json to being a canonical fields
// document.
func (r *Repository) verifyRelicCheckpointRoot(
	ctx context.Context,
	commit RelicCommit,
	reads relicDeepReads,
) (relicDeepReads, error) {
	relicID := commit.Record.State.RelicID
	var live []string
	var emptyFields string
	for _, part := range commit.Record.State.Relic.Parts {
		if part.Dropped == nil {
			live = append(live, part.ID)
			continue
		}
		if emptyFields == "" {
			var err error
			if emptyFields, err = r.emptyRelicFieldsObjectID(ctx); err != nil {
				return reads, err
			}
		}
		if objects := commit.Parts[part.ID]; objects.Fields != emptyFields || objects.Body != "" {
			return reads, corruptRelic(relicID,
				"part %s was dropped when the relic was compacted, so its %s must be the empty one, alone",
				part.ID, relicFieldsPath)
		}
	}
	// Every live part is held to its fields as a part a commit adds is: they
	// arrive in the tree, and nothing in the pack says otherwise.
	reads.fields = relicFieldsChecks(nil, commit, live, nil)
	return reads, nil
}

// emptyRelicFieldsObjectID returns the object ID Git gives the canonical
// fields.json of a part with no fields, the one a stub stores, in this
// repository's object format. Git computes it without writing the object, once
// for each opened repository.
func (r *Repository) emptyRelicFieldsObjectID(ctx context.Context) (string, error) {
	r.metadataMu.RLock()
	known := r.emptyRelicFields
	r.metadataMu.RUnlock()
	if known != "" {
		return known, nil
	}
	encoded, err := core.EncodeDocument(core.NewRelicFields(nil))
	if err != nil {
		return "", err
	}
	output, err := r.Git(ctx, encoded, "hash-object", "--no-filters", "--stdin")
	if err != nil {
		return "", err
	}
	objectID, err := gitSingleLine(output)
	if err == nil {
		_, err = decodeObjectID(objectID)
	}
	if err != nil {
		return "", core.Wrap(core.CategoryOperational, "Git returned an invalid object ID", err)
	}
	r.metadataMu.Lock()
	r.emptyRelicFields = objectID
	r.metadataMu.Unlock()
	return objectID, nil
}

// relicPartsWithFieldOperations returns the parts a pack sets or clears a
// field of, leaving out every stub of relic, the record the pack folds to. A
// stub's fields never change: the fold ignores an operation naming one, and so
// do the writer, the replay and the rules that read fields.json, which all
// take the parts to rewrite from here.
func relicPartsWithFieldOperations(pack core.RelicOperationPack, relic core.RelicData) map[string]struct{} {
	edited := make(map[string]struct{})
	for _, operation := range pack.Operations {
		switch operation.Type {
		case core.RelicOperationPartFieldSet, core.RelicOperationPartFieldClear:
			if part, listed := relic.Part(operation.Part); listed && part.Dropped != nil {
				continue
			}
			edited[operation.Part] = struct{}{}
		}
	}
	return edited
}

// relicFieldsCheck is one fields.json rule R7 has to read to judge.
type relicFieldsCheck struct {
	partID string
	// before is the parent's fields.json, empty for a part the commit adds.
	before string
	after  string
}

// relicFieldsChecks returns the part of rule R7 that has to read fields.json:
// of the parts given, which are the parts a commit's pack names, the ones it
// adds, and the ones it sets or clears a field of. verifyRelicTransitionShallow
// has already held every other part the pack names to the fields.json object
// it had.
func relicFieldsChecks(
	parentParts map[string]RelicPartObjects,
	commit RelicCommit,
	parts []string,
	fieldsEdited map[string]struct{},
) []relicFieldsCheck {
	var checks []relicFieldsCheck
	for _, partID := range parts {
		objects, listed := commit.Parts[partID]
		if !listed {
			// The fold ignored an operation naming a part the relic does not have.
			continue
		}
		before, existed := parentParts[partID]
		if _, isEdited := fieldsEdited[partID]; existed && !isEdited {
			continue
		}
		check := relicFieldsCheck{partID: partID, after: objects.Fields}
		if existed {
			check.before = before.Fields
		}
		checks = append(checks, check)
	}
	return checks
}

// relicMergeTextRead is one blob of a commit's merges/ that R-merges holds to
// being UTF-8 text.
type relicMergeTextRead struct{ name, blob string }

// relicDeepReads is what the rules still have to read of one commit once
// verifyRelicTransitionShallow has passed it: the blobs of its merges/, then
// the fields.json of the parts rule R7 reads.
type relicDeepReads struct {
	relicID    string
	operations []core.RelicOperation
	merges     []relicMergeTextRead
	fields     []relicFieldsCheck
}

// verifyRelicDeepReads makes the reads of every commit given through one Git
// batch process, and returns, in the order given, the first rule each commit
// breaks, or nil. A commit is read in the order VerifyRelicTransition always
// judged it: its merge texts, then each part's fields, the parent's before the
// commit's. Each object is read one at a time, so the check holds one object
// in memory however many commits it is given, and each is held to the bound it
// always was: a merge text to the limit for one body, a fields.json to the
// ceiling for one object.
//
// One commit's refusal never fails another: the objects it still had to read
// are read and dropped, which keeps the stream in step. Only a stream this
// reader cannot follow fails every commit not yet judged.
func (r *Repository) verifyRelicDeepReads(ctx context.Context, commits []relicDeepReads) []error {
	errs := make([]error, len(commits))
	var input bytes.Buffer
	for _, reads := range commits {
		for _, merge := range reads.merges {
			fmt.Fprintf(&input, "%s\n", merge.blob)
		}
		for _, check := range reads.fields {
			if check.before != "" {
				fmt.Fprintf(&input, "%s\n", check.before)
			}
			fmt.Fprintf(&input, "%s\n", check.after)
		}
	}
	if input.Len() == 0 {
		return errs
	}
	failFrom := func(position int, err error) []error {
		for index := position; index < len(errs); index++ {
			if errs[index] == nil {
				errs[index] = err
			}
		}
		return errs
	}
	batch, err := r.startRelicObjectBatch(ctx, input.Bytes())
	if err != nil {
		return failFrom(0, err)
	}
	defer batch.Close()
	for position, reads := range commits {
		refusal, err := readRelicDeepObjects(batch, reads)
		if err != nil {
			return failFrom(position, err)
		}
		errs[position] = refusal
	}
	if err := batch.Finish(); err != nil {
		// Git and this reader disagree about the stream, so no object read
		// from it can be trusted.
		return failFrom(0, err)
	}
	return errs
}

// readRelicDeepObjects reads every object one commit asked verifyRelicDeepReads
// for, and returns the first rule they break. err is for a stream that cannot
// be followed past the object it failed at.
func readRelicDeepObjects(batch *objectBatch, reads relicDeepReads) (refusal, err error) {
	relicID := reads.relicID
	for _, merge := range reads.merges {
		object, err := readBatchObjectWithin(batch.Reader(), core.MaxRelicBodyBytes)
		if err != nil {
			return nil, batch.ReadFailure("cannot read relic merge texts from Git batch", err)
		}
		if refusal != nil {
			continue
		}
		switch {
		case object.missing || object.kind != "blob" || object.size > core.MaxRelicBodyBytes:
			refusal = corruptRelic(relicID, "the commit's %s/%s is missing from Git or is not a blob",
				relicMergesPath, merge.name)
		case object.refused != nil:
			refusal = object.refused
		case !utf8.Valid(object.contents):
			refusal = corruptRelic(relicID, "the commit's %s/%s, the text merge %s merged in, is not UTF-8 text",
				relicMergesPath, merge.name, merge.name)
		}
	}
	readFields := func(partID string) ([]byte, error, error) {
		object, err := readBatchObject(batch.Reader())
		if err != nil {
			return nil, nil, batch.ReadFailure("cannot read relic part fields from Git batch", err)
		}
		switch {
		case object.missing:
			return nil, corruptRelic(relicID, "part %s: its %s is missing from Git", partID, relicFieldsPath), nil
		case object.kind != "blob":
			return nil, corruptRelic(relicID, "part %s: its %s is not a blob", partID, relicFieldsPath), nil
		case object.size > MaxObjectBytes:
			return nil, corruptRelic(relicID, "part %s: its %s is %d bytes; the limit is %d bytes",
				partID, relicFieldsPath, object.size, MaxObjectBytes), nil
		case object.refused != nil:
			return nil, object.refused, nil
		}
		return object.contents, nil, nil
	}
	for _, check := range reads.fields {
		var before []byte
		if check.before != "" {
			contents, failed, err := readFields(check.partID)
			if err != nil {
				return nil, err
			}
			if refusal == nil {
				before, refusal = contents, failed
			}
		}
		after, failed, err := readFields(check.partID)
		if err != nil {
			return nil, err
		}
		if refusal != nil {
			continue
		}
		if refusal = failed; refusal == nil {
			refusal = checkRelicFields(relicID, check, reads.operations, before, after)
		}
	}
	return refusal, nil
}

// checkRelicFields judges one part's fields.json by rule R7. before is the
// parent's fields.json, and is not used for a part the commit adds.
func checkRelicFields(relicID string, check relicFieldsCheck, operations []core.RelicOperation, before, after []byte) error {
	partID := check.partID
	if check.before == "" {
		// A new part's fields arrive in the tree, so there is nothing for them
		// to follow from. They must be the document this build writes, and a
		// field operation in the same pack must not say otherwise.
		stored, err := core.DecodeRelicFieldsDocument(after)
		if err != nil {
			return corruptRelic(relicID, "part %s: its %s is invalid: %v", partID, relicFieldsPath, err)
		}
		if err := requireCanonicalRelicDocument(relicFieldsPath, after, stored); err != nil {
			return corruptRelic(relicID, "part %s: its %s is not canonical", partID, relicFieldsPath)
		}
		if !relicFieldsAre(after, stored.Fields, partID, operations) {
			return corruptRelic(relicID,
				"the fields of part %s disagree with the field operations in the commit that adds it", partID)
		}
		return nil
	}
	previous, err := core.DecodeRelicFieldsDocument(before)
	if err != nil {
		return corruptRelic(relicID, "part %s: the %s it had before the commit is invalid: %v", partID, relicFieldsPath, err)
	}
	if !relicFieldsAre(after, previous.Fields, partID, operations) {
		return corruptRelic(relicID,
			"the fields of part %s are not the ones it had with the commit's field operations applied", partID)
	}
	return nil
}

// relicFieldsAre reports whether stored is byte for byte the fields.json of
// fields with the part's field operations applied in order.
func relicFieldsAre(stored []byte, fields map[string]json.RawMessage, partID string, operations []core.RelicOperation) bool {
	// Fields that cannot be encoded, for one because a value is over the limit
	// for one value, are not what any stored blob a reader accepts holds.
	expected, err := core.EncodeDocument(core.NewRelicFields(core.ApplyRelicFields(fields, partID, operations)))
	return err == nil && bytes.Equal(expected, stored)
}

// verifyRelicTips reads the commit each head names and checks it as a
// single-relic read does: alone by rules R2 to R4, and against its first
// parent by rules R1, R5 and R6 and the case of R7 that object IDs settle. A
// state or a body that does not follow from the fold is refused, and so are
// fields that changed with no operation to change them. The rest of R7, and
// anything further back in the history, is `workbook validate`'s to check.
//
// The results are in the order of heads, and one failure never fails another
// head: a tip that fails leaves a zero commit and an error naming its relic.
// A tip that declares a newer generation cannot be checked. Its error is
// CategoryNewerWriter, and it alone is returned beside its error, as far as it
// could be read, so that a caller can tell it from a commit of this build's
// generation that sits on top of a newer one, which fails the same way with a
// zero commit.
//
// The caller has checked the repository and its configuration. Git is started
// at most five times however many heads there are: for the tips' documents,
// for their parents' documents, and three times for the parts of both
// together, so that a subtree a tip shares with its parent is read once, and
// twice more when a tip or a parent holds a merge (see readRelicMergeObjects).
func (r *Repository) verifyRelicTips(
	ctx context.Context,
	config core.ProjectConfig,
	heads []core.RelicHead,
) ([]RelicCommit, []error) {
	commits, errs := r.readRelicCommitDocuments(ctx, config, heads)
	// parentAt is where each tip's parent is read to, after the tips, or -1
	// for a tip with no parent to read.
	parentAt := make([]int, len(heads))
	var parentHeads []core.RelicHead
	for index, commit := range commits {
		parentAt[index] = -1
		if errs[index] != nil || commit.needsNewerReader() || commit.Parent == "" {
			continue
		}
		parentAt[index] = len(heads) + len(parentHeads)
		parentHeads = append(parentHeads, core.RelicHead{RelicID: heads[index].RelicID, ObjectID: commit.Parent})
	}
	parents, parentErrs := r.readRelicCommitDocuments(ctx, config, parentHeads)
	commits, errs = append(commits, parents...), append(errs, parentErrs...)
	r.readRelicCommitParts(ctx, commits, errs)

	for index, head := range heads {
		if errs[index] != nil {
			continue
		}
		if commits[index].needsNewerReader() {
			errs[index] = newerRelicHistory(head.RelicID)
			continue
		}
		var parent *RelicCommit
		if at := parentAt[index]; at >= 0 {
			if errs[at] != nil {
				commits[index], errs[index] = RelicCommit{}, errs[at]
				continue
			}
			parent = &commits[at]
		}
		if err := r.VerifyRelicTransition(ctx, parent, commits[index], false); err != nil {
			commits[index], errs[index] = RelicCommit{}, namedRelicError(head.RelicID, err)
		}
	}
	return commits[:len(heads):len(heads)], errs[:len(heads):len(heads)]
}

// verifiedRelicTip reads the commit a relic's ref points at and checks it as
// verifyRelicTips does, which is what a single-relic read promises.
//
// A tip that declares a newer generation is returned unverified, as far as it
// can be read. Whoever uses it sees the marker and refuses to change it.
func (r *Repository) verifiedRelicTip(
	ctx context.Context,
	config core.ProjectConfig,
	relicID, head string,
) (core.RelicSnapshot, error) {
	commits, errs := r.verifyRelicTips(ctx, config, []core.RelicHead{{RelicID: relicID, ObjectID: head}})
	commit, err := commits[0], errs[0]
	// Only a newer writer's own tip comes back beside its error.
	if err != nil && !commit.needsNewerReader() {
		return core.RelicSnapshot{}, err
	}
	return core.RelicSnapshot{Head: commit.ObjectID, Operation: commit.Operation, Record: commit.Record}, nil
}

// relicHistoryGap finds why Git could not walk a relic's history from head: a
// commit that cannot be read, or one that names a parent Git does not have. It
// returns the commit to report and the reason, or a nil reason when every
// commit down to the one that created the relic is there, so that the walk
// failed for some cause this cannot see.
//
// It starts from the oldest commit Git reached before it gave up, which a walk
// that is not reversed prints as it goes, and follows parents from there by
// hand. That listing is only a place to start: nothing is concluded from it.
func (r *Repository) relicHistoryGap(ctx context.Context, config core.ProjectConfig, head core.RelicHead) (string, error) {
	objectID := head.ObjectID
	reached := strings.Fields(string(r.gitWithEnvResult(ctx, nil, nil, "rev-list", "--first-parent", head.ObjectID).stdout))
	if len(reached) > 0 {
		if _, err := decodeObjectID(reached[len(reached)-1]); err == nil {
			objectID = reached[len(reached)-1]
		}
	}
	for ctx.Err() == nil {
		commit, err := r.readRelicCommit(ctx, config, head.RelicID, objectID)
		if err != nil {
			return objectID, err
		}
		if commit.Parent == "" {
			return "", nil
		}
		if _, err := r.Git(ctx, nil, "cat-file", "-e", commit.Parent); err != nil {
			if !gitExitedWithFailure(ctx, err) {
				return "", nil
			}
			return objectID, corruptRelic(head.RelicID,
				"commit %s: its parent %s is missing from Git, so the history cannot be followed past it", objectID, commit.Parent)
		}
		objectID = commit.Parent
	}
	return "", nil
}

// relicValidationRound is how many commits ValidateRelicHistories reads and
// checks at a time, across all the histories it walks. It bounds the commits
// held in memory, and so the Git processes started grow by a handful for each
// round, not for each commit.
const relicValidationRound = 128

// RelicHistoryResult is what ValidateRelicHistories reports of one history,
// as ValidateRelicHistory reports it.
type RelicHistoryResult struct {
	Checked int
	Failure *RelicHistoryFailure
	Err     error
}

// ValidateRelicHistory checks every commit of one relic's history, root to
// tip, against all seven rules and for an operation ID an earlier commit of
// the same history already used, and stops at the first that fails. checked is
// the number of commits that passed before it, which is the whole history when
// failure is nil.
//
// A commit that breaks a rule, and a commit this build is too old to check
// (CategoryNewerWriter), are reported as the failure. err is for a history
// that could not be read at all.
func (r *Repository) ValidateRelicHistory(
	ctx context.Context,
	config core.ProjectConfig,
	head core.RelicHead,
) (checked int, failure *RelicHistoryFailure, err error) {
	results, err := r.ValidateRelicHistories(ctx, config, []core.RelicHead{head})
	if err != nil {
		return 0, nil, err
	}
	return results[0].Checked, results[0].Failure, results[0].Err
}

// ValidateRelicHistories is ValidateRelicHistory for every head given, in the
// order given. Each history is judged alone, exactly as ValidateRelicHistory
// judges it, and one history's failure or error never touches another's. err
// is for a repository that cannot be checked at all, or a context that ended.
//
// The histories are walked together, relicValidationRound commits at a time,
// so that Git is started a handful of times for each round and not for each
// commit: once to list every history, then for each round once for the
// commits' documents, three times for their parts and once for the blobs the
// rules read, as readRelicCommitsPartial and verifyRelicDeepReads describe. A
// history Git cannot list with the others is listed alone, as it always was.
func (r *Repository) ValidateRelicHistories(
	ctx context.Context,
	config core.ProjectConfig,
	heads []core.RelicHead,
) ([]RelicHistoryResult, error) {
	return r.validateRelicHistories(ctx, config, heads, relicValidationRound)
}

// validateRelicHistories is ValidateRelicHistories checking at most round
// commits at a time.
func (r *Repository) validateRelicHistories(
	ctx context.Context,
	config core.ProjectConfig,
	heads []core.RelicHead,
	round int,
) ([]RelicHistoryResult, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return nil, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return nil, err
	}
	walks := make([]*relicHistoryWalk, len(heads))
	var listable []*relicHistoryWalk
	for index, head := range heads {
		walk := &relicHistoryWalk{head: head, usedIn: map[string]string{}, compacted: map[string]struct{}{}}
		walks[index] = walk
		if _, err := decodeObjectID(head.ObjectID); err != nil {
			walk.finish(RelicHistoryResult{Err: core.Wrap(core.CategoryValidation, "relic head object ID is invalid", err)})
			continue
		}
		listable = append(listable, walk)
	}
	r.listRelicHistories(ctx, config, listable)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var steps []relicHistoryStep
		for _, walk := range walks {
			for !walk.done && len(walk.pending) > 0 && len(steps) < round {
				steps = append(steps, relicHistoryStep{walk: walk, objectID: walk.pending[0]})
				walk.pending = walk.pending[1:]
			}
		}
		if len(steps) == 0 {
			break
		}
		r.checkRelicHistoryRound(ctx, config, steps)
	}
	results := make([]RelicHistoryResult, len(walks))
	for index, walk := range walks {
		results[index] = walk.result
	}
	return results, nil
}

// relicHistoryWalk is one history ValidateRelicHistories is walking.
type relicHistoryWalk struct {
	head core.RelicHead
	// pending is what is still to be checked, oldest first.
	pending []string
	done    bool
	result  RelicHistoryResult
	// previous is the last commit that passed.
	previous *RelicCommit
	// usedIn is the commit each operation ID of this history first appeared
	// in. It covers this one walk and nothing else: another ref may hold the
	// same commits, and so the same IDs, and that is no fault of either.
	usedIn map[string]string
	// compactedBy is the checkpoint the history is rooted at, when it is, and
	// compacted the operations that checkpoint replaced. No later commit may
	// record one of them again.
	compactedBy string
	compacted   map[string]struct{}
}

func (walk *relicHistoryWalk) finish(result RelicHistoryResult) {
	walk.done, walk.pending, walk.result = true, nil, result
}

// fail ends the walk on a refusal of commit, sorting it into the failure the
// history is reported with, or an error that says nothing about the history.
// checked is the number of commits that passed before it.
func (walk *relicHistoryWalk) fail(ctx context.Context, checked int, commit string, refusal error) {
	refusal = namedRelicError(walk.head.RelicID, refusal)
	switch core.CategoryOf(refusal) {
	case core.CategoryCorruptData, core.CategoryNewerWriter:
		if ctx.Err() == nil {
			walk.finish(RelicHistoryResult{Checked: checked, Failure: &RelicHistoryFailure{Commit: commit, Err: refusal}})
			return
		}
	}
	walk.finish(RelicHistoryResult{Checked: checked, Err: refusal})
}

// relicHistoryStep is one commit of one walk in a round.
type relicHistoryStep struct {
	walk     *relicHistoryWalk
	objectID string
}

// listRelicHistories sets each walk's pending commits to its history, root to
// tip, by following first parents. Every history is listed by one Git process.
// A walk that listing does not settle, because Git refused it or because its
// head or one of its commits is not in what Git listed, is listed alone by
// listRelicHistory.
func (r *Repository) listRelicHistories(ctx context.Context, config core.ProjectConfig, walks []*relicHistoryWalk) {
	if len(walks) == 0 {
		return
	}
	var input bytes.Buffer
	for _, walk := range walks {
		fmt.Fprintf(&input, "%s\n", walk.head.ObjectID)
	}
	parents := map[string]string{}
	output, err := r.Git(ctx, input.Bytes(), "rev-list", "--first-parent", "--parents", "--stdin")
	if err == nil {
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.Fields(line)
			switch {
			case len(fields) == 0:
			case len(fields) == 1:
				parents[fields[0]] = ""
			default:
				parents[fields[0]] = fields[1]
			}
		}
	}
	for _, walk := range walks {
		if history := relicFirstParentChain(parents, walk.head.ObjectID); history != nil {
			walk.pending = history
			continue
		}
		r.listRelicHistory(ctx, config, walk)
	}
}

// relicFirstParentChain follows first parents from head through what Git
// listed, and returns the commits root first, or nil when head or a parent on
// the way is not among them.
func relicFirstParentChain(parents map[string]string, head string) []string {
	var chain []string
	for objectID := head; ; {
		parent, listed := parents[objectID]
		if !listed || len(chain) > len(parents) {
			return nil
		}
		chain = append(chain, objectID)
		if parent == "" {
			break
		}
		objectID = parent
	}
	for left, right := 0, len(chain)-1; left < right; left, right = left+1, right-1 {
		chain[left], chain[right] = chain[right], chain[left]
	}
	return chain
}

// listRelicHistory lists one walk's history by itself, and says why it cannot
// when Git does not walk from the head.
func (r *Repository) listRelicHistory(ctx context.Context, config core.ProjectConfig, walk *relicHistoryWalk) {
	head := walk.head
	output, err := r.Git(ctx, nil, "rev-list", "--reverse", "--first-parent", head.ObjectID)
	commits := strings.Fields(string(output))
	if err == nil && len(commits) > 0 && commits[len(commits)-1] == head.ObjectID {
		walk.pending = commits
		return
	}
	// Git walks only from a commit it has: it fails for an object it does
	// not have, and lists nothing for a tree or a blob. Why this head is
	// not a relic commit is the head's failure to report, and reading it
	// says why.
	if _, readErr := r.readRelicCommit(ctx, config, head.RelicID, head.ObjectID); readErr != nil {
		walk.fail(ctx, 0, head.ObjectID, readErr)
		return
	}
	if err != nil {
		// The head is a relic commit, and Git still could not walk from
		// it: some commit further back is not in the object store. Which
		// one is this relic's failure to report, in words of our own.
		if gitExitedWithFailure(ctx, err) {
			if commit, gap := r.relicHistoryGap(ctx, config, head); gap != nil {
				walk.fail(ctx, 0, commit, gap)
				return
			}
		}
		walk.finish(RelicHistoryResult{Err: namedRelicError(head.RelicID, err)})
		return
	}
	walk.finish(RelicHistoryResult{Err: core.Errorf(core.CategoryOperational,
		"relic %s: Git did not list the history of commit %s", head.RelicID, head.ObjectID)})
}

// checkRelicHistoryRound reads every commit of a round and checks each walk's
// commits in order, as a walk of one history commit by commit would, and with
// the same result: the first commit that fails is the one reported.
//
// Each commit is first held to everything but the rules that read a blob,
// until one fails or the operation ID rule refuses one. The blobs of the
// commits that passed, and of one the operation ID rule refused, are then read
// together, and a refusal among them reports the earliest such commit, since
// a walk commit by commit read a commit's blobs before it came to the
// operation ID rule, and before it came to the next commit.
func (r *Repository) checkRelicHistoryRound(ctx context.Context, config core.ProjectConfig, round []relicHistoryStep) {
	heads := make([]core.RelicHead, len(round))
	for index, step := range round {
		heads[index] = core.RelicHead{RelicID: step.walk.head.RelicID, ObjectID: step.objectID}
	}
	commits, errs := r.readRelicCommitsPartial(ctx, config, heads)

	// stop is a walk's first refusal in this round short of the blob reads:
	// the position of its commit among the walk's commits in the round, and
	// whether the commit's own blobs were to be read before it.
	type stop struct {
		position   int
		commit     string
		refusal    error
		afterReads bool
	}
	type walkRound struct {
		walk *relicHistoryWalk
		// first is where the walk's deep reads start in deep.
		first, count int
		stop         *stop
		checked      int
	}
	var walks []*walkRound
	var deep []relicDeepReads
	var deepCommits []string
	byWalk := map[*relicHistoryWalk]*walkRound{}
	for index, step := range round {
		state := byWalk[step.walk]
		if state == nil {
			state = &walkRound{walk: step.walk, first: len(deep), checked: step.walk.result.Checked}
			byWalk[step.walk] = state
			walks = append(walks, state)
		}
		if state.stop != nil {
			continue
		}
		walk, objectID, position := step.walk, step.objectID, state.count
		state.count++
		halt := func(refusal error, afterReads bool) {
			state.stop = &stop{position: position, commit: objectID, refusal: refusal, afterReads: afterReads}
		}
		if errs[index] != nil {
			halt(errs[index], false)
			continue
		}
		commit := &commits[index]
		if commit.needsNewerReader() {
			halt(newerRelicHistory(walk.head.RelicID), false)
			continue
		}
		if walk.previous == nil && commit.Parent != "" {
			// Git listed this commit first, so it does not have the parent the
			// commit names.
			halt(corruptRelic(walk.head.RelicID, "the history does not reach the commit that created the relic"), false)
			continue
		}
		reads, err := r.verifyRelicTransitionShallow(ctx, walk.previous, *commit)
		if err != nil {
			halt(err, false)
			continue
		}
		deep, deepCommits = append(deep, reads), append(deepCommits, objectID)
		// An operation ID is used once in a relic's history. The rules above
		// judge a commit against its parent alone, and the parent's state
		// keeps only some IDs: a body's earlier versions and most operations
		// leave no trace in it, so only the walk can see one used again.
		if refusal := walk.reusedOperationID(objectID, *commit); refusal != nil {
			halt(refusal, true)
			continue
		}
		if summary, isCheckpoint := commit.Operation.Checkpoint(); walk.previous == nil && isCheckpoint {
			walk.compactedBy = objectID
			for _, id := range summary.CompactedOperations {
				walk.compacted[id] = struct{}{}
			}
		}
		for _, operation := range commit.Operation.Operations {
			walk.usedIn[operation.ID] = objectID
		}
		walk.previous = commit
	}

	deepErrs := r.verifyRelicDeepReads(ctx, deep)
	for _, state := range walks {
		walk := state.walk
		passed := state.count
		if state.stop != nil {
			passed = state.stop.position
			if state.stop.afterReads {
				passed++
			}
		}
		failedReads := false
		for offset := range passed {
			if err := deepErrs[state.first+offset]; err != nil {
				walk.fail(ctx, state.checked+offset, deepCommits[state.first+offset], err)
				failedReads = true
				break
			}
		}
		switch {
		case failedReads:
		case state.stop != nil:
			walk.fail(ctx, state.checked+state.stop.position, state.stop.commit, state.stop.refusal)
		default:
			walk.result.Checked += state.count
			if len(walk.pending) == 0 {
				walk.finish(walk.result)
			} else {
				// Keep the walk's last commit alone, not the round's whole
				// slice of commits it points into.
				previous := *walk.previous
				walk.previous = &previous
			}
		}
	}
}

// reusedOperationID refuses a commit that records an operation ID an earlier
// commit of the walk used, or one the checkpoint the history is rooted at
// lists among those it replaced.
func (walk *relicHistoryWalk) reusedOperationID(objectID string, commit RelicCommit) error {
	for _, operation := range commit.Operation.Operations {
		if first, used := walk.usedIn[operation.ID]; used {
			return corruptRelic(walk.head.RelicID,
				"operation ID %s is used in commit %s and again in commit %s; an operation ID is used once in a relic's history",
				operation.ID, first, objectID)
		}
		if _, replaced := walk.compacted[operation.ID]; replaced {
			return corruptRelic(walk.head.RelicID,
				"operation ID %s is used in commit %s, but checkpoint %s lists it among the changes it replaced; an operation ID is used once in a relic's history",
				operation.ID, objectID, walk.compactedBy)
		}
	}
	return nil
}

package gitstore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/dgoings/workbook/internal/core"
)

// MaxObjectBytes is the largest Git object Workbook will read into memory.
//
// Every object Workbook reads is one commit, one task tree, or one Workbook
// document, and core's field ceilings — title, description, labels, rank and
// dependencies, every field a task document holds — bound the largest one this
// version can write to roughly 80 KiB. This ceiling sits about fifty times
// above that so it never fires on a document a Workbook wrote, and stays low
// enough that a hand-built object pushed by a collaborator cannot exhaust
// memory in a clone that fetches it. It is checked against the size in Git's
// batch header, before the object is allocated, so an absurd claim costs one
// comparison rather than the memory it names.
const MaxObjectBytes = 4 << 20

// HeadAdvance pairs a previously validated snapshot with a newly observed
// current task head.
type HeadAdvance struct {
	Previous core.Snapshot
	Current  TaskHead
}

type tipReadResult struct {
	Head     TaskHead
	Snapshot core.Snapshot
	Err      error
}

// ReadTaskHeads returns validated tip snapshots in the same order as heads,
// using one Git batch process for every requested object.
func (r *Repository) ReadTaskHeads(
	ctx context.Context,
	config core.ProjectConfig,
	heads []TaskHead,
) ([]core.Snapshot, error) {
	results, err := r.readTaskHeadsPartial(ctx, config, heads)
	if err != nil {
		return nil, err
	}
	snapshots := make([]core.Snapshot, 0, len(results))
	for _, result := range results {
		if result.Err != nil {
			return nil, &core.DamagedTaskError{TaskID: result.Head.TaskID, Err: result.Err}
		}
		snapshots = append(snapshots, result.Snapshot)
	}
	return snapshots, nil
}

// ReadTaskHeadsEach is ReadTaskHeads that does not stop at a task whose tip
// cannot be read: it returns, in the order of heads, each task's snapshot or
// that task's failure as a *core.DamagedTaskError, from one batch. A failure
// that is not one task's, such as Git failing, is returned as the error.
func (r *Repository) ReadTaskHeadsEach(
	ctx context.Context,
	config core.ProjectConfig,
	heads []TaskHead,
) ([]core.Snapshot, []error, error) {
	results, err := r.readTaskHeadsPartial(ctx, config, heads)
	if err != nil {
		return nil, nil, err
	}
	snapshots := make([]core.Snapshot, len(results))
	failures := make([]error, len(results))
	for index, result := range results {
		if result.Err != nil {
			failures[index] = &core.DamagedTaskError{TaskID: result.Head.TaskID, Err: result.Err}
			continue
		}
		snapshots[index] = result.Snapshot
	}
	return snapshots, failures, nil
}

// readTaskHeadsPartial reads every valid requested commit through one batch
// process. Requests may repeat a task ID so callers can flatten histories into
// one batch. Object and Workbook-document failures remain attributed to one
// request; malformed batch framing is fatal because later records cannot be
// trusted.
func (r *Repository) readTaskHeadsPartial(
	ctx context.Context,
	config core.ProjectConfig,
	heads []TaskHead,
) ([]tipReadResult, error) {
	return r.readTaskHeadsPartialBatch(ctx, config, heads, false)
}

// readTaskHeadsPartialBatch optionally runs an empty batch so fixed-shape
// callers retain the same framing and command-failure boundary with no objects.
func (r *Repository) readTaskHeadsPartialBatch(
	ctx context.Context,
	config core.ProjectConfig,
	heads []TaskHead,
	runEmpty bool,
) ([]tipReadResult, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return nil, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return nil, err
	}
	if len(heads) == 0 && !runEmpty {
		return []tipReadResult{}, nil
	}

	results := make([]tipReadResult, len(heads))
	var input bytes.Buffer
	type batchRequest struct {
		index         int
		head          TaskHead
		objectIDBytes int
	}
	validRequests := make([]batchRequest, 0, len(heads))
	for i, head := range heads {
		results[i].Head = head
		decoded, err := decodeObjectID(head.ObjectID)
		if err != nil {
			results[i].Err = core.Wrap(core.CategoryCorruptData, "task head object ID is invalid", err)
			continue
		}
		validRequests = append(validRequests, batchRequest{index: i, head: head, objectIDBytes: len(decoded)})
		fmt.Fprintf(
			&input,
			"%s\n%s^{tree}\n%s:operation.json\n%s:state.json\n",
			head.ObjectID,
			head.ObjectID,
			head.ObjectID,
			head.ObjectID,
		)
	}
	if len(validRequests) == 0 && !runEmpty {
		return results, nil
	}

	// Responses are streamed rather than buffered. Buffering the whole batch
	// holds every requested object resident at once, which makes List's cost
	// additive across tasks and leaves the per-object ceiling with nothing left
	// to protect: the memory is already spent by the time a header is parsed.
	batch, err := r.startObjectBatch(ctx, func(writer io.Writer) error {
		_, err := writer.Write(input.Bytes())
		return err
	})
	if err != nil {
		return nil, err
	}
	defer batch.Close()

	for _, request := range validRequests {
		objects, err := readBatchObjects(batch.Reader())
		if err != nil {
			return nil, batch.ReadFailure("cannot read task objects from Git batch", err)
		}
		snapshot, err := validateBatchSnapshot(objects, config, request.head, request.objectIDBytes)
		if err != nil {
			results[request.index].Err = err
			continue
		}
		if err := r.rememberGitObjectID(snapshot.Head); err != nil {
			results[request.index].Err = core.Wrap(core.CategoryCorruptData, "Git returned an invalid task object ID", err)
			continue
		}
		results[request.index].Snapshot = snapshot
	}
	if err := batch.Finish(); err != nil {
		return nil, err
	}
	return results, nil
}

type batchObject struct {
	objectID string
	kind     string
	// size is the object's size as Git's batch header states it. It is set for
	// a refused object too, whose contents were never read.
	size     int64
	contents []byte
	missing  bool
	// refused holds the reason an object present in the response stream was not
	// read into memory. The record was still consumed in full, so the stream is
	// synchronized and the failure belongs to the one request that asked for it.
	refused error
}

// batchReadError categorizes a batch-reader failure for a caller.
//
// The reader states framing failures as plain errors, which need both a
// category and the context of what was being read. It states a refused object
// as a categorized error that already names the object and the ceiling, and
// error reporting shows only the outermost message, so re-wrapping that one
// would replace the only sentence that explains the failure with a generic one.
func batchReadError(context string, err error) error {
	var typed *core.Error
	if errors.As(err, &typed) {
		return typed
	}
	return core.Wrap(core.CategoryCorruptData, context, err)
}

func readBatchObjects(reader *bufio.Reader) ([4]batchObject, error) {
	var objects [4]batchObject
	for i := range objects {
		object, err := readBatchObject(reader)
		if err != nil {
			return [4]batchObject{}, err
		}
		objects[i] = object
	}
	return objects, nil
}

func validateBatchSnapshot(
	objects [4]batchObject,
	config core.ProjectConfig,
	head TaskHead,
	objectIDBytes int,
) (core.Snapshot, error) {
	commit, tree, operationBlob, stateBlob := objects[0], objects[1], objects[2], objects[3]
	for _, object := range objects {
		if object.refused != nil {
			return core.Snapshot{}, object.refused
		}
		if object.missing {
			return core.Snapshot{}, core.Errorf(core.CategoryCorruptData, "requested task object %q is missing", object.objectID)
		}
	}

	if commit.objectID != head.ObjectID || commit.kind != "commit" {
		return core.Snapshot{}, core.Errorf(core.CategoryCorruptData, "task ref does not point directly to a commit")
	}
	if tree.kind != "tree" {
		return core.Snapshot{}, core.Errorf(core.CategoryCorruptData, "task commit does not point to a tree")
	}
	if operationBlob.kind != "blob" || stateBlob.kind != "blob" {
		return core.Snapshot{}, core.Errorf(core.CategoryCorruptData, "task documents are not blobs")
	}

	commitTree, err := commitTreeObjectID(commit.contents, "task commit")
	if err != nil {
		return core.Snapshot{}, err
	}
	if tree.objectID != commitTree {
		return core.Snapshot{}, core.Errorf(core.CategoryCorruptData, "task commit tree does not match its batch object")
	}
	treeEntries, err := parseRawTaskTree(tree.contents, objectIDBytes)
	if err != nil {
		return core.Snapshot{}, err
	}
	if treeEntries.objectID("operation.json") != operationBlob.objectID ||
		treeEntries.objectID("state.json") != stateBlob.objectID {
		return core.Snapshot{}, core.Errorf(core.CategoryCorruptData, "task tree entries do not match their batch objects")
	}

	pack, err := decodeCanonicalOperation(operationBlob.contents)
	if err != nil {
		return core.Snapshot{}, err
	}
	if err := validateTipTopologyBytes(commit.contents, pack); err != nil {
		return core.Snapshot{}, err
	}
	// The tree's shape is judged here, after the pack has been decoded, and only
	// for a pack this build is entitled to judge. A newer generation may put
	// entries in its trees that this build has no name for, and calling those
	// corrupt would put a wall in front of the next format change exactly where
	// the marker was supposed to remove one. What such a commit gets instead is
	// the newer-writer treatment every other check here already gives it: read
	// from the checkpoint, refuse to build on.
	if !pack.RequiresNewerReader() {
		if err := validateTaskTreeEntries(treeEntries); err != nil {
			return core.Snapshot{}, err
		}
		if err := validateAttachmentBlobs(pack, treeEntries); err != nil {
			return core.Snapshot{}, err
		}
	}
	state, err := decodeCanonicalState(stateBlob.contents)
	if err != nil {
		return core.Snapshot{}, err
	}
	if err := validateTipIdentity(config, head.TaskID, pack, state); err != nil {
		return core.Snapshot{}, err
	}
	// A root tip is checked against its own fold, which is the one checkpoint a
	// read can verify without walking the chain. That covers a compacted task's
	// history.checkpoint as well as a task.create: the checkpoint carries the
	// whole task, so its stored state must be exactly what it folds to. A pack
	// that needs a newer reader is exempt: folding it is exactly what this build
	// must not do, and the refusal belongs to the mutation that would build on
	// it rather than to the read that only has to show it.
	if !pack.RequiresNewerReader() && isRootPack(pack) {
		if err := core.ValidateCheckpoint(nil, pack, state); err != nil {
			return core.Snapshot{}, err
		}
	}
	return core.Snapshot{Head: head.ObjectID, Operation: pack, State: state}, nil
}

// isRootPack reports a pack that begins a task's chain: a task.create, or the
// history.checkpoint a compaction replaced the history with.
func isRootPack(pack core.OperationPack) bool {
	if len(pack.Operations) != 1 {
		return false
	}
	switch pack.Operations[0].Type {
	case core.OperationTaskCreate, core.OperationHistoryCheckpoint:
		return true
	}
	return false
}

// readBatchObject reads one record of a `git cat-file --batch` response,
// refusing an object over the ceiling for one stored object.
func readBatchObject(reader *bufio.Reader) (batchObject, error) {
	return readBatchObjectWithin(reader, MaxObjectBytes)
}

// readBatchObjectWithin is readBatchObject for a caller that knows how large
// the object it asked for may be, which can be far below the ceiling: a tree
// whose entries the caller can count before reading it. An object over limit
// is refused exactly as one over the ceiling is, from the size in the header
// and before anything is allocated for it. A limit above the ceiling is the
// ceiling.
func readBatchObjectWithin(reader *bufio.Reader, limit int64) (batchObject, error) {
	// No caller's limit raises the ceiling.
	limit = min(limit, MaxObjectBytes)
	header, err := reader.ReadString('\n')
	if err != nil {
		return batchObject{}, err
	}
	fields := strings.Fields(strings.TrimSuffix(header, "\n"))
	if len(fields) == 2 && fields[1] == "missing" {
		return batchObject{objectID: fields[0], missing: true}, nil
	}
	if len(fields) != 3 {
		return batchObject{}, fmt.Errorf("invalid Git batch object header")
	}
	if _, err := decodeObjectID(fields[0]); err != nil {
		return batchObject{}, fmt.Errorf("invalid Git batch object ID: %w", err)
	}
	// A size no object could have is framing rather than a record: it names no
	// span this reader could skip, so nothing after it can be trusted. Bounding
	// it here is also what lets the refusal below add one to it safely.
	size, err := strconv.ParseUint(fields[2], 10, 64)
	if err != nil || size >= math.MaxInt64 {
		return batchObject{}, fmt.Errorf("invalid Git batch object size")
	}
	// The header is Git's claim about an object this process has not read yet,
	// and on a fetched ref it originates with whoever pushed it. Refusing here
	// is the whole point: allocating first and validating afterwards would spend
	// the memory the ceiling exists to withhold.
	//
	// The record is still consumed, because Git stated its exact length and a
	// skipped record costs no memory. That keeps the response stream usable, so
	// one over-ceiling object fails the task that owns it instead of every task
	// sharing the batch. The alternative trades a memory exhaustion for a worse
	// availability failure: one pushed ref that no command can read past.
	if int64(size) > limit {
		refused := core.Errorf(
			core.CategoryCorruptData,
			"Git object %s is %d bytes, over Workbook's %d byte object ceiling",
			fields[0], size, MaxObjectBytes,
		)
		if limit != MaxObjectBytes {
			// The caller knows what it asked for and says so in its own words;
			// this is what is reported if it does not.
			refused = core.Errorf(
				core.CategoryCorruptData,
				"Git object %s is %d bytes; the limit for it is %d bytes",
				fields[0], size, limit,
			)
		}
		if _, err := io.CopyN(io.Discard, reader, int64(size)+1); err != nil {
			return batchObject{}, err
		}
		return batchObject{objectID: fields[0], kind: fields[1], size: int64(size), refused: refused}, nil
	}
	contents := make([]byte, int(size))
	if _, err := io.ReadFull(reader, contents); err != nil {
		return batchObject{}, err
	}
	terminator, err := reader.ReadByte()
	if err != nil {
		return batchObject{}, err
	}
	if terminator != '\n' {
		return batchObject{}, fmt.Errorf("Git batch object has no newline terminator")
	}
	return batchObject{objectID: fields[0], kind: fields[1], size: int64(size), contents: contents}, nil
}

func decodeObjectID(objectID string) ([]byte, error) {
	if objectID == "" || objectID != strings.ToLower(objectID) {
		return nil, fmt.Errorf("expected a lowercase hexadecimal object ID")
	}
	decoded, err := hex.DecodeString(objectID)
	if err != nil || len(decoded) == 0 {
		return nil, fmt.Errorf("expected a nonempty even-length hexadecimal object ID")
	}
	return decoded, nil
}

// commitTreeObjectID reads one commit object's tree header. noun names the kind
// of commit being read so a failure says which one Workbook was reading.
func commitTreeObjectID(contents []byte, noun string) (string, error) {
	headerEnd := bytes.Index(contents, []byte("\n\n"))
	if headerEnd < 0 {
		return "", core.Errorf(core.CategoryCorruptData, "%s has no header terminator", noun)
	}
	var treeID string
	for _, line := range bytes.Split(contents[:headerEnd], []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("tree ")) {
			continue
		}
		fields := bytes.Fields(line)
		if len(fields) != 2 || treeID != "" {
			return "", core.Errorf(core.CategoryCorruptData, "%s has an invalid tree header", noun)
		}
		treeID = string(fields[1])
		if _, err := decodeObjectID(treeID); err != nil {
			return "", core.Wrap(core.CategoryCorruptData, noun+" tree ID is invalid", err)
		}
	}
	if treeID == "" {
		return "", core.Errorf(core.CategoryCorruptData, "%s has no tree header", noun)
	}
	return treeID, nil
}

// rawTreeEntryBytes is the size of one entry of a raw tree object, by the
// layout scanRawTreeEntries reads: the mode, a space, the name, a NUL and the
// object ID as bytes. A reader that knows which entries a tree may hold adds
// these up to learn the tree's size before reading it.
func rawTreeEntryBytes(mode, name string, objectIDBytes int) int64 {
	return int64(len(mode)) + 1 + int64(len(name)) + 1 + int64(objectIDBytes)
}

// scanRawTreeEntries walks a raw tree object, handing each entry to visit. The
// framing is Git's; what counts as an acceptable entry belongs to the caller,
// because a task tree and a project identity tree accept different names.
func scanRawTreeEntries(
	contents []byte,
	objectIDBytes int,
	noun string,
	visit func(mode, name, objectID string) error,
) error {
	if objectIDBytes <= 0 {
		return core.Errorf(core.CategoryCorruptData, "%s object ID width is invalid", noun)
	}
	for offset := 0; offset < len(contents); {
		modeEnd := bytes.IndexByte(contents[offset:], ' ')
		if modeEnd < 0 {
			return core.Errorf(core.CategoryCorruptData, "%s has an invalid mode", noun)
		}
		modeEnd += offset
		nameEnd := bytes.IndexByte(contents[modeEnd+1:], 0)
		if nameEnd < 0 {
			return core.Errorf(core.CategoryCorruptData, "%s has an invalid name", noun)
		}
		nameEnd += modeEnd + 1
		objectStart := nameEnd + 1
		objectEnd := objectStart + objectIDBytes
		if objectEnd > len(contents) {
			return core.Errorf(core.CategoryCorruptData, "%s has a truncated object ID", noun)
		}

		mode := string(contents[offset:modeEnd])
		name := string(contents[modeEnd+1 : nameEnd])
		if err := visit(mode, name, hex.EncodeToString(contents[objectStart:objectEnd])); err != nil {
			return err
		}
		offset = objectEnd
	}
	return nil
}

// parseRawTaskTree reads a commit's tree and judges only what is true of a
// Workbook tree in every generation of the format.
//
// What it judges: the tree parses, no name appears twice, and the two documents
// every Workbook commit has are present as regular blobs. What it deliberately
// does not judge is whether it recognizes the *other* entries — because that
// question cannot be answered before the pack beside them has been decoded and
// asked what generation it needs.
//
// That ordering is the whole point, and it was learned the expensive way. Tree
// shape used to be judged here, which put a hard wall in front of every future
// generation: a build that added a new kind of entry would have its commits
// reported as corrupt data by every older clone, at fetch and at read, before
// any `minReader` marker could be consulted — exactly the situation the
// writer-format contract exists to end, recreated one layer lower and frozen
// into a release. So the name judgment moved out, to
// validateTaskTreeEntryNames, which every caller runs after decoding the pack
// and skips when the pack declares a generation this build cannot fold.
// Corruption is still corruption at this build's own generation; a newer
// generation is merely unreadable.
func parseRawTaskTree(contents []byte, objectIDBytes int) (workbookTree, error) {
	return parseRawWorkbookTree(contents, objectIDBytes, "task tree")
}

// workbookTree is one commit's tree as this reader needs it: what each entry
// points at, and what mode it was stored under.
//
// The mode travels with the entry rather than being checked and discarded,
// because the two questions it answers are asked at different moments. Whether
// the two documents are regular blobs holds at every generation and is answered
// during the parse; whether a *recognized* entry is a regular blob is a question
// about a name this build claims to know, so it belongs with the name check,
// after the marker has been consulted.
type workbookTree struct {
	objects map[string]string
	modes   map[string]string
	noun    string
}

func (tree workbookTree) objectID(name string) string { return tree.objects[name] }

const regularBlobMode = "100644"

func parseRawWorkbookTree(contents []byte, objectIDBytes int, noun string) (workbookTree, error) {
	tree := workbookTree{
		objects: make(map[string]string, 2),
		modes:   make(map[string]string, 2),
		noun:    noun,
	}
	err := scanRawTreeEntries(contents, objectIDBytes, noun, func(mode, name, objectID string) error {
		if _, duplicate := tree.objects[name]; duplicate {
			return core.Errorf(core.CategoryCorruptData, "%s contains duplicate entry %q", noun, name)
		}
		tree.objects[name] = objectID
		tree.modes[name] = mode
		return nil
	})
	if err != nil {
		return workbookTree{}, err
	}
	// The two documents are the one shape that holds at every generation: a
	// reader that cannot find the checkpoint cannot serve the task at all, which
	// is the one thing the contract promises an older clone can still do. So
	// their absence, and their being anything but a regular blob, is corruption
	// whatever a marker says.
	for _, required := range []string{"operation.json", "state.json"} {
		if tree.objects[required] == "" {
			return workbookTree{}, core.Errorf(core.CategoryCorruptData,
				"%s must contain operation.json and state.json", noun)
		}
		if tree.modes[required] != regularBlobMode {
			return workbookTree{}, core.Errorf(core.CategoryCorruptData,
				"%s entry %q is not a regular blob", noun, required)
		}
	}
	return tree, nil
}

// attachmentEntryPattern is the one name an attachment entry may have: the
// prefix and the attachment's ULID, uppercase as every canonical ULID is.
var attachmentEntryPattern = regexp.MustCompile(`^` + attachmentEntryPrefix + `[0-9A-HJKMNP-TV-Z]{26}$`)

func validAttachmentEntryName(name string) bool {
	return attachmentEntryPattern.MatchString(name)
}

// validateTaskTreeEntries refuses an entry this build does not recognize in a
// task commit's tree, and a recognized one stored as something other than a
// regular blob.
//
// It is the strictness parseRawTaskTree used to apply inline, moved to where it
// can be conditional: a caller runs it only for a pack at or below this build's
// generation, so a tree written under rules this build does not have is left
// alone rather than called corrupt. At this build's own generation nothing has
// changed — an entry that is neither one of the two documents nor an attachment
// blob is a commit nobody wrote on purpose.
//
// The mode is checked here, on recognized names only, and that placement was a
// bug once. Moving the mode check out of the parser and onto the two documents
// alone quietly accepted an `attachment-<ULID>` entry stored as a subtree, an
// executable, or a symlink — nothing followed it, so nothing was unsafe, but
// `validate` blessed a commit that every earlier build called corrupt. A name
// this build claims to know is a name it also knows the shape of.
func validateTaskTreeEntries(tree workbookTree) error {
	for name, mode := range tree.modes {
		switch {
		case name == "operation.json" || name == "state.json":
			continue
		case validAttachmentEntryName(name):
			if mode != regularBlobMode {
				return core.Errorf(core.CategoryCorruptData,
					"task tree entry %q is not a regular blob", name)
			}
		default:
			return core.Errorf(core.CategoryCorruptData, "task tree has an unexpected entry")
		}
	}
	return nil
}

// validateConfigTreeEntries is the same rule for the configuration ledger,
// whose trees hold the two documents and, beside a pack that saves relic
// schema versions, one `relic-schema-<operation-id>` blob per schema.put in
// that pack, holding exactly the object the operation names.
//
// Attachment names are deliberately not accepted here. The ledger shares this
// parser with task refs, and while the shape check lived inside the parser it
// silently inherited the task tree's allowance: a configuration commit carrying
// an `attachment-<ULID>` blob read as valid, in a document where an attachment
// means nothing at all. Nothing writes one, so nothing accepts one.
func validateConfigTreeEntries(tree workbookTree, pack core.ConfigOperationPack) error {
	schemas := relicSchemaTreeEntries(pack)
	for name, mode := range tree.modes {
		if name == configOperationPath || name == configStatePath {
			continue
		}
		blob, named := schemas[name]
		if !named {
			return core.Errorf(core.CategoryCorruptData, "the Workbook configuration tree has an unexpected entry")
		}
		if mode != regularBlobMode || tree.objectID(name) != blob {
			return core.Errorf(core.CategoryCorruptData,
				"the Workbook configuration tree entry %s does not hold the schema its schema.put names", name)
		}
	}
	for name := range schemas {
		if _, carried := tree.modes[name]; !carried {
			return core.Errorf(core.CategoryCorruptData,
				"the Workbook configuration commit saves a relic schema but its tree does not carry %s", name)
		}
	}
	return nil
}

// validateAttachmentBlobs checks that a pack which attached files brought them
// with it.
//
// This is the reachability invariant enforced at the moment it can be: the
// bytes an attachment.add names have to be in the tree of the commit that adds
// them, so that a task's attachments are reachable through that task's own ref
// history and through nothing else. A commit that names a blob it does not
// carry would be a task pointing into somebody else's object graph, which is
// exactly what the future compaction verb must never have to reason about.
//
// A checkpoint is the other moment. It adds nothing, but it is a root, so the
// blobs its task still claims have to be in its own tree: nothing older is
// reachable from it. Every kept file attachment has its entry, and a dropped
// one has none, because dropping the bytes is the point of dropping it.
func validateAttachmentBlobs(pack core.OperationPack, tree workbookTree) error {
	if _, ok := pack.Checkpoint(); ok {
		return validateCheckpointAttachmentBlobs(pack, tree)
	}
	for _, operation := range pack.Operations {
		if operation.Type != core.OperationAttachmentAdd || operation.Attachment == nil {
			continue
		}
		if operation.Attachment.Kind != core.AttachmentFile {
			continue
		}
		if tree.objectID(attachmentTreeName(operation.ID)) != operation.Attachment.Blob {
			return core.Errorf(
				core.CategoryCorruptData,
				"task commit attaches %s but its tree does not carry the blob",
				operation.ID,
			)
		}
	}
	return nil
}

func validateCheckpointAttachmentBlobs(pack core.OperationPack, tree workbookTree) error {
	task := pack.Operations[0].Task
	if task == nil {
		// The fold refuses a checkpoint without its task; this is not the
		// check that reports it.
		return nil
	}
	for _, attachment := range task.Attachments {
		if attachment.Kind != core.AttachmentFile {
			continue
		}
		entry := tree.objectID(attachmentTreeName(attachment.ID))
		if attachment.IsDropped() {
			if entry != "" {
				return core.Errorf(
					core.CategoryCorruptData,
					"task checkpoint dropped %s but its tree still carries the blob",
					attachment.ID,
				)
			}
			continue
		}
		if entry != attachment.Blob {
			return core.Errorf(
				core.CategoryCorruptData,
				"task checkpoint keeps %s but its tree does not carry the blob",
				attachment.ID,
			)
		}
	}
	return nil
}

// ValidateTaskHeadAdvances verifies all changed heads with one bounded ancestry
// walk. Each previous head and its ancestors are excluded from Git's traversal.
func (r *Repository) ValidateTaskHeadAdvances(
	ctx context.Context,
	config core.ProjectConfig,
	advances []HeadAdvance,
) error {
	_, err := r.ValidateTaskHeadAdvancesWithCompactions(ctx, config, advances)
	return err
}

// ValidateTaskHeadAdvancesWithCompactions is ValidateTaskHeadAdvances that
// also returns the IDs of the tasks whose advance it accepted as a compaction.
// Those are the only tasks whose history generation may change across the
// advance, so a caller that sees a generation change for any other task
// reports it as a rewrite.
func (r *Repository) ValidateTaskHeadAdvancesWithCompactions(
	ctx context.Context,
	config core.ProjectConfig,
	advances []HeadAdvance,
) (map[string]struct{}, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return nil, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return nil, err
	}

	seenTaskIDs := make(map[string]struct{}, len(advances))
	changed := make([]HeadAdvance, 0, len(advances))
	for _, advance := range advances {
		taskID := advance.Current.TaskID
		if _, duplicate := seenTaskIDs[taskID]; duplicate {
			return nil, core.Errorf(core.CategoryCorruptData, "task head advance contains duplicate task ID %q", taskID)
		}
		seenTaskIDs[taskID] = struct{}{}
		if taskID != advance.Previous.Operation.TaskID ||
			taskID != advance.Previous.State.TaskID {
			return nil, core.Errorf(core.CategoryCorruptData, "task head advance IDs do not match")
		}
		if _, err := decodeObjectID(advance.Current.ObjectID); err != nil {
			return nil, core.Wrap(core.CategoryCorruptData, "current task head is missing or invalid", err)
		}
		if _, err := decodeObjectID(advance.Previous.Head); err != nil {
			return nil, core.Wrap(core.CategoryCorruptData, "previous task head is missing or invalid", err)
		}
		if advance.Current.ObjectID != advance.Previous.Head {
			changed = append(changed, advance)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}

	var input bytes.Buffer
	for _, advance := range changed {
		fmt.Fprintln(&input, advance.Current.ObjectID)
	}
	for _, advance := range changed {
		fmt.Fprintf(&input, "^%s\n", advance.Previous.Head)
	}
	output, err := r.Git(ctx, input.Bytes(), "rev-list", "--parents", "--stdin")
	if err != nil {
		if missing := r.missingPreviousHead(ctx, changed); missing != nil {
			return nil, missing
		}
		return nil, core.Wrap(core.CategoryCorruptData, "cannot validate task head advances", err)
	}
	graph, err := parseParentGraph(output)
	if err != nil {
		return nil, err
	}
	unreachable := make([]HeadAdvance, 0, len(changed))
	for _, advance := range changed {
		if !graphReaches(graph, advance.Current.ObjectID, advance.Previous.Head) {
			unreachable = append(unreachable, advance)
		}
	}
	if len(unreachable) == 0 {
		return nil, nil
	}

	// Reconciliation and compaction are the two things that legitimately move
	// a canonical ref off its previous tip. Reconciliation parks that tip in
	// the process, or a descendant of it when the ref moved on before the
	// projection caught up (withoutParkedAncestors), so the parked ref is the
	// evidence that distinguishes a replay from a ref rolled backwards by
	// corruption. Compaction parks
	// nothing, because parking would keep the history it drops alive; its
	// evidence is a checkpoint that accounts for every operation the previous
	// tip held, proven for every unparked advance at once. Both cost Git
	// processes only on this already-exceptional path.
	parked, err := r.parkedTaskHeads(ctx, config)
	if err != nil {
		return nil, err
	}
	unparked := make([]HeadAdvance, 0, len(unreachable))
	for _, advance := range unreachable {
		if _, found := parked[advance.Current.TaskID][advance.Previous.Head]; !found {
			unparked = append(unparked, advance)
		}
	}
	if unparked, err = r.withoutParkedAncestors(ctx, unparked, parked); err != nil {
		return nil, err
	}
	if len(unparked) == 0 {
		return nil, nil
	}
	compacted, err := r.provenCompactions(ctx, config, unparked)
	if err != nil {
		return nil, err
	}
	for _, advance := range unparked {
		if _, found := compacted[advance.Current.TaskID]; found {
			continue
		}
		return nil, core.Errorf(
			core.CategoryCorruptData,
			"task %q current head is not a descendant of its previous head and that head was not parked by a reconciliation; run `workbook rebuild`",
			advance.Current.TaskID,
		)
	}
	return compacted, nil
}

// withoutParkedAncestors returns the advances whose previous head is not an
// ancestor of a tip parked for the same task. Such a head is evidence of a
// reconciliation as good as a parked tip itself: the ref moved on from it
// before the reconciliation that parked its descendant, with nothing
// recording the step in between, as when move-tasks carries a straggler onto
// the ref and then moves the tasks back over it. Every operation the previous
// head holds is still held by the parked tip.
//
// It costs one rev-list over the parked tips of those tasks, bounded by the
// current heads: the previous head is not reachable from its current head, so
// it is listed exactly when a parked tip reaches it. A commit belongs to one
// task's history, so a tip parked for another task cannot reach it. A walk
// that fails proves nothing, and the advances it was asked about stay refused.
func (r *Repository) withoutParkedAncestors(
	ctx context.Context,
	advances []HeadAdvance,
	parked map[string]map[string]struct{},
) ([]HeadAdvance, error) {
	var input bytes.Buffer
	var candidates int
	for _, advance := range advances {
		tips := parked[advance.Current.TaskID]
		if len(tips) == 0 {
			continue
		}
		candidates++
		for tip := range tips {
			fmt.Fprintln(&input, tip)
		}
	}
	if candidates == 0 {
		return advances, nil
	}
	for _, advance := range advances {
		if len(parked[advance.Current.TaskID]) > 0 {
			fmt.Fprintf(&input, "^%s\n", advance.Current.ObjectID)
		}
	}
	output, err := r.Git(ctx, input.Bytes(), "rev-list", "--stdin")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return advances, nil
	}
	reachable := make(map[string]struct{})
	for _, line := range strings.Fields(string(output)) {
		reachable[line] = struct{}{}
	}
	kept := advances[:0:0]
	for _, advance := range advances {
		if _, found := reachable[advance.Previous.Head]; found && len(parked[advance.Current.TaskID]) > 0 {
			continue
		}
		kept = append(kept, advance)
	}
	return kept, nil
}

// missingPreviousHead explains a failed ancestry walk whose cause is a
// previous head Git no longer holds, which is what a projection that missed a
// history change looks like once Git prunes the history it last read. Nothing
// can prove that advance any more, so it stays an error, but the projection is
// a cache built from the refs, and the error names the command that rebuilds
// it. It returns nil when every previous head is still there, or the probe
// itself fails, leaving the walk's own error to speak.
func (r *Repository) missingPreviousHead(ctx context.Context, advances []HeadAdvance) error {
	var input bytes.Buffer
	for _, advance := range advances {
		fmt.Fprintln(&input, advance.Previous.Head)
	}
	output, err := r.Git(ctx, input.Bytes(), "cat-file", "--batch-check")
	if err != nil || len(output) == 0 || output[len(output)-1] != '\n' {
		return nil
	}
	lines := bytes.Split(output[:len(output)-1], []byte{'\n'})
	if len(lines) != len(advances) {
		return nil
	}
	for index, line := range lines {
		advance := advances[index]
		fields := bytes.Fields(line)
		if len(fields) == 2 && string(fields[0]) == advance.Previous.Head && string(fields[1]) == "missing" {
			return core.Errorf(
				core.CategoryCorruptData,
				"cannot validate task head advances: task %q was last read at %s, which Git no longer has; "+
					"run `workbook rebuild` to rebuild the cache from the task refs",
				advance.Current.TaskID, advance.Previous.Head,
			)
		}
	}
	return nil
}

func parseParentGraph(contents []byte) (map[string][]string, error) {
	graph := make(map[string][]string)
	if len(contents) == 0 {
		return graph, nil
	}
	if contents[len(contents)-1] != '\n' {
		return nil, core.Errorf(core.CategoryCorruptData, "Git returned an unterminated parent graph")
	}
	for _, line := range bytes.Split(contents[:len(contents)-1], []byte{'\n'}) {
		fields := bytes.Fields(line)
		if len(fields) == 0 {
			return nil, core.Errorf(core.CategoryCorruptData, "Git returned an invalid parent graph record")
		}
		for _, field := range fields {
			if _, err := decodeObjectID(string(field)); err != nil {
				return nil, core.Wrap(core.CategoryCorruptData, "Git returned an invalid parent graph object ID", err)
			}
		}
		objectID := string(fields[0])
		if _, duplicate := graph[objectID]; duplicate {
			return nil, core.Errorf(core.CategoryCorruptData, "Git returned a duplicate parent graph record")
		}
		parents := make([]string, 0, len(fields)-1)
		for _, parent := range fields[1:] {
			parents = append(parents, string(parent))
		}
		graph[objectID] = parents
	}
	return graph, nil
}

func graphReaches(graph map[string][]string, current, previous string) bool {
	pending := []string{current}
	visited := make(map[string]struct{}, len(graph))
	for len(pending) > 0 {
		last := len(pending) - 1
		objectID := pending[last]
		pending = pending[:last]
		if objectID == previous {
			return true
		}
		if _, seen := visited[objectID]; seen {
			continue
		}
		visited[objectID] = struct{}{}
		parents, found := graph[objectID]
		if !found {
			continue
		}
		pending = append(pending, parents...)
	}
	return false
}

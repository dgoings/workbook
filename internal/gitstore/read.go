package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/dgoings/workbook/internal/core"
)

// TaskHead identifies a task ref and the commit at its tip.
type TaskHead struct {
	TaskID   string
	ObjectID string
}

const taskRefFormat = "%(refname)%00%(objectname)%00%(symref)"

// eachRefRecord walks a for-each-ref listing written with taskRefFormat and
// calls visit with each record's ref name, object ID and symbolic target, in
// Git's order, stopping at the first error. A listing that does not end in a
// newline, or a record without three fields, a name and an object ID, is
// corrupt data; what names the refs in that refusal, as in "relic ref".
func eachRefRecord(contents []byte, what string, visit func(refName, objectID, symbolicTarget string) error) error {
	if len(contents) == 0 {
		return nil
	}
	if contents[len(contents)-1] != '\n' {
		return core.Errorf(core.CategoryCorruptData, "Git returned an unterminated %s record", what)
	}
	for _, line := range bytes.Split(contents[:len(contents)-1], []byte{'\n'}) {
		parts := bytes.Split(line, []byte{0})
		if len(parts) != 3 || len(parts[0]) == 0 || len(parts[1]) == 0 {
			return core.Errorf(core.CategoryCorruptData, "Git returned an invalid %s record", what)
		}
		if err := visit(string(parts[0]), string(parts[1]), string(parts[2])); err != nil {
			return err
		}
	}
	return nil
}

// ListTaskHeads returns every Workbook task ref tip, ordered by task ID. It
// uses Git's ref enumeration so packed and loose refs behave the same way.
func (r *Repository) ListTaskHeads(ctx context.Context, config core.ProjectConfig) ([]TaskHead, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return nil, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return nil, err
	}

	refs, err := r.listTaskRefs(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].taskID < refs[j].taskID })

	heads := make([]TaskHead, 0, len(refs))
	for _, ref := range refs {
		heads = append(heads, TaskHead{TaskID: ref.taskID, ObjectID: ref.objectID})
	}
	return heads, nil
}

// InspectTaskHead returns the exact canonical task ref without reading its
// target object. Prefix resolution is intentionally not performed here.
func (r *Repository) InspectTaskHead(
	ctx context.Context,
	config core.ProjectConfig,
	taskID string,
) (TaskHead, bool, error) {
	// The caller named this task, so this is the boundary where a name that is
	// not one of this project's is refused. It is asked in two steps because
	// only the second needs the repository: a name that is not a task ID at all
	// is refused before any Git process runs — see
	// TestInspectTaskHeadRejectsInvalidFullIDBeforeRunningGit — while whether
	// this project has the key is the configuration ledger's answer, and the
	// refusal names the keys it does have.
	if err := core.ValidateTaskIDShape(taskID); err != nil {
		return TaskHead{}, false, core.Wrap(core.CategoryValidation, "task ID is invalid", err)
	}
	if err := r.verifyIdentity(ctx); err != nil {
		return TaskHead{}, false, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return TaskHead{}, false, err
	}
	keys, err := r.keySet(ctx, config)
	if err != nil {
		return TaskHead{}, false, err
	}
	if err := keys.RequireOwned(taskID); err != nil {
		return TaskHead{}, false, core.Wrap(core.CategoryValidation, "task ID is invalid", err)
	}

	ref, found, err := r.taskRef(ctx, taskID)
	if err != nil {
		return TaskHead{}, false, err
	}
	if !found {
		return TaskHead{}, false, nil
	}
	return TaskHead{TaskID: ref.taskID, ObjectID: ref.objectID}, true, nil
}

// ReadTaskHead returns the validated snapshot stored at head.
func (r *Repository) ReadTaskHead(ctx context.Context, config core.ProjectConfig, head TaskHead) (core.Snapshot, error) {
	snapshots, err := r.ReadTaskHeads(ctx, config, []TaskHead{head})
	if err != nil {
		return core.Snapshot{}, err
	}
	return snapshots[0], nil
}

// List returns every validated Workbook task snapshot, ordered by canonical
// task ID. It uses Git's ref enumeration so packed and loose refs behave the
// same way.
func (r *Repository) List(ctx context.Context, config core.ProjectConfig) ([]core.Snapshot, error) {
	heads, err := r.ListTaskHeads(ctx, config)
	if err != nil {
		return nil, err
	}
	return r.ReadTaskHeads(ctx, config, heads)
}

// Get returns the validated current snapshot stored at taskID's ref. It reads
// only the tip commit's two documents; replaying task history is a separate
// projection concern.
func (r *Repository) Get(ctx context.Context, config core.ProjectConfig, taskID string) (core.Snapshot, error) {
	head, found, err := r.InspectTaskHead(ctx, config, taskID)
	if err != nil {
		return core.Snapshot{}, err
	}
	if !found {
		return core.Snapshot{}, core.Errorf(core.CategoryNotFound, "task %q was not found", taskID)
	}
	return r.ReadTaskHead(ctx, config, head)
}

// Resolve returns a canonical full task ID for an unambiguous case-insensitive
// prefix.
//
// A full task ID is answered from its own ref, reading no other task, so a
// damaged task elsewhere does not stop it. A prefix is matched against the
// ref names, and every task it matches is read, so a damaged task never hides
// behind a prefix that also matches a healthy one: such a prefix is refused,
// naming the damaged task. A task ref is named for the task its documents
// must carry, so a task the prefix does not match cannot be the one meant.
func (r *Repository) Resolve(ctx context.Context, config core.ProjectConfig, prefix string) (string, error) {
	if strings.TrimSpace(prefix) == "" {
		return "", core.Errorf(core.CategoryValidation, "task ID prefix must not be blank")
	}
	if taskID := strings.ToUpper(prefix); core.ValidateTaskIDShape(taskID) == nil {
		_, found, err := r.InspectTaskHead(ctx, config, taskID)
		if err != nil && core.CategoryOf(err) != core.CategoryValidation {
			return "", err
		}
		if err == nil && found {
			return taskID, nil
		}
	}
	heads, err := r.ListTaskHeads(ctx, config)
	if err != nil {
		return "", err
	}

	needle := strings.ToLower(prefix)
	var matching []TaskHead
	for _, head := range heads {
		if strings.HasPrefix(strings.ToLower(head.TaskID), needle) {
			matching = append(matching, head)
		}
	}
	if len(matching) > 0 {
		if _, err := r.ReadTaskHeads(ctx, config, matching); err != nil {
			var damaged *core.DamagedTaskError
			if errors.As(err, &damaged) {
				return "", core.DamagedPrefixRefusal(prefix, damaged.TaskID, err.Error())
			}
			return "", err
		}
	}
	switch len(matching) {
	case 0:
		return "", core.Errorf(core.CategoryNotFound, "no task matches %q", prefix)
	case 1:
		return matching[0].TaskID, nil
	default:
		return "", core.Errorf(core.CategoryValidation, "task ID prefix %q is ambiguous", prefix)
	}
}

type taskRefRecord struct {
	taskID   string
	objectID string
}

// IgnoredRef names one ref under origin's Workbook task namespace that this
// version does not recognize as naming exactly one task, together with why.
// Ref is always stated under the canonical prefix origin holds it at, even when
// the ref was observed through the local tracking mirror, because that is the
// name a user would have to act on.
type IgnoredRef struct {
	Ref    string `json:"ref"`
	Reason string `json:"reason"`
	// PlausibleTask reports that the name could still be some Workbook's task
	// ref — this project's key with an ID format this build predates, or a
	// second project's key sharing origin's namespace — even though this build
	// does not read it as one. Shared task history is append-only, so a caller
	// must never suggest deleting such a ref; only a name no project's format
	// can produce is safe to offer for removal.
	PlausibleTask bool `json:"plausibleTask"`
}

// Every ignored ref is reported with one of these verdicts, chosen by its
// PlausibleTask, wherever Workbook names a ref it will not read. Only a ref
// given IgnoredRefRemovable is ever named with a deletion command.
const (
	IgnoredRefRemovable = "no project's task"
	IgnoredRefPlausible = "may be another Workbook's task"
)

// Verdict is the one of IgnoredRefRemovable and IgnoredRefPlausible that
// applies to the ref.
func (ignored IgnoredRef) Verdict() string {
	if ignored.PlausibleTask {
		return IgnoredRefPlausible
	}
	return IgnoredRefRemovable
}

func (r *Repository) listTaskRefs(ctx context.Context) ([]taskRefRecord, error) {
	config, err := r.LoadConfig()
	if err != nil {
		return nil, err
	}
	// The canonical namespace holds no unrecognized names to report; every one
	// of them fails this listing outright.
	refs, _, err := r.listOwnedTaskRefs(ctx, config, taskRefPrefix)
	return refs, err
}

// listOwnedTaskRefs enumerates one Workbook task namespace. Its second result
// is populated only for the tracking namespace, where a name this version does
// not recognize is skipped rather than fatal.
func (r *Repository) listOwnedTaskRefs(
	ctx context.Context,
	config core.ProjectConfig,
	prefix string,
) ([]taskRefRecord, []IgnoredRef, error) {
	keys, err := r.keySet(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	contents, err := r.Git(ctx, nil, "for-each-ref", "--format="+taskRefFormat, prefix)
	if err != nil {
		return nil, nil, err
	}
	if err := r.rememberObjectIDWidthFromOwnedRefOutput(contents); err != nil {
		return nil, nil, err
	}
	return r.parseOwnedRefRecords(keys, prefix, contents, "")
}

// listCanonicalAndTrackingTaskRefs enumerates the canonical task namespace and
// one tracking namespace in a single Git process. Each half is validated
// exactly as listOwnedTaskRefs validates it, canonical first, so the results
// and refusals are those of the two separate listings it replaces; only the
// tracking half reports ignored names.
//
// One process is also one moment: both halves are read from the same ref
// enumeration, which two listings in a row could not promise. It is not a
// cache — every call asks Git.
func (r *Repository) listCanonicalAndTrackingTaskRefs(
	ctx context.Context,
	config core.ProjectConfig,
	trackingPrefix string,
) ([]taskRefRecord, []taskRefRecord, []IgnoredRef, error) {
	if !isTrackingTaskRefPrefix(trackingPrefix) {
		return nil, nil, nil, core.Errorf(core.CategoryCorruptData, "unsupported Workbook task ref namespace %q", trackingPrefix)
	}
	keys, err := r.keySet(ctx, config)
	if err != nil {
		return nil, nil, nil, err
	}
	contents, err := r.Git(ctx, nil, "for-each-ref", "--format="+taskRefFormat, taskRefPrefix, trackingPrefix)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := r.rememberObjectIDWidthFromOwnedRefOutput(contents); err != nil {
		return nil, nil, nil, err
	}
	canonicalContents, trackingContents, err := splitTaskRefListing(contents, trackingPrefix)
	if err != nil {
		return nil, nil, nil, err
	}
	canonical, _, err := r.parseOwnedRefRecords(keys, taskRefPrefix, canonicalContents, "")
	if err != nil {
		return nil, nil, nil, err
	}
	tracking, ignored, err := r.parseOwnedRefRecords(keys, trackingPrefix, trackingContents, "")
	if err != nil {
		return nil, nil, nil, err
	}
	return canonical, tracking, ignored, nil
}

// splitTaskRefListing divides one for-each-ref listing of the canonical and a
// tracking task namespace into the listing each namespace alone would have
// produced. A record under neither prefix is refused in the words the
// single-namespace parser uses for it.
func splitTaskRefListing(contents []byte, trackingPrefix string) ([]byte, []byte, error) {
	if len(contents) == 0 {
		return nil, nil, nil
	}
	if contents[len(contents)-1] != '\n' {
		return nil, nil, core.Errorf(core.CategoryCorruptData, "Git returned an unterminated task ref record")
	}
	var canonical, tracking []byte
	for start := 0; start < len(contents); {
		end := start + bytes.IndexByte(contents[start:], '\n') + 1
		line := contents[start:end]
		switch {
		case bytes.HasPrefix(line, []byte(taskRefPrefix)):
			canonical = append(canonical, line...)
		case bytes.HasPrefix(line, []byte(trackingPrefix)):
			tracking = append(tracking, line...)
		default:
			return nil, nil, core.Errorf(core.CategoryCorruptData, "Git returned a ref outside the task namespace")
		}
		start = end
	}
	return canonical, tracking, nil
}

func (r *Repository) taskRef(ctx context.Context, taskID string) (taskRefRecord, bool, error) {
	config, err := r.LoadConfig()
	if err != nil {
		return taskRefRecord{}, false, err
	}
	keys, err := r.keySet(ctx, config)
	if err != nil {
		return taskRefRecord{}, false, err
	}
	contents, err := r.Git(ctx, nil, "for-each-ref", "--format="+taskRefFormat, taskRefPrefix+taskID)
	if err != nil {
		return taskRefRecord{}, false, err
	}
	if err := r.rememberObjectIDWidthFromOwnedRefOutput(contents); err != nil {
		return taskRefRecord{}, false, err
	}
	refs, _, err := r.parseOwnedRefRecords(keys, taskRefPrefix, contents, taskID)
	if err != nil {
		return taskRefRecord{}, false, err
	}
	switch len(refs) {
	case 0:
		return taskRefRecord{}, false, nil
	case 1:
		return refs[0], true, nil
	default:
		return taskRefRecord{}, false, core.Errorf(core.CategoryCorruptData, "task ref %q has nested entries", taskRefPrefix+taskID)
	}
}

// rememberObjectIDWidthFromOwnedRefOutput learns object width only from the
// direct output of Git's full-width %(objectname) atom. The parser itself never
// lets caller-supplied ref records establish this validation boundary.
func (r *Repository) rememberObjectIDWidthFromOwnedRefOutput(contents []byte) error {
	lineEnd := bytes.IndexByte(contents, '\n')
	if lineEnd < 0 {
		return nil
	}
	parts := bytes.Split(contents[:lineEnd], []byte{0})
	if len(parts) != 3 || len(parts[1]) == 0 {
		return nil
	}
	if err := r.rememberGitObjectID(string(parts[1])); err != nil {
		return core.Wrap(core.CategoryCorruptData, "Git returned an invalid task ref object ID", err)
	}
	return nil
}

// parseOwnedRefRecords validates a for-each-ref listing of one Workbook task
// namespace, applying the strictness that namespace has earned.
//
// The canonical namespace is under this tool's exclusive control, so a name
// there that does not resolve to one task is corruption and fails the listing.
// The tracking namespace mirrors whatever origin's collaborators pushed, and
// anyone with push access can write an arbitrary name under it; refusing the
// whole listing would let one stray ref deny fetch, push, and sync to every
// clone. Such a name is skipped and reported instead. Everything that is not a
// name — Git's own record framing, object ID width, symbolic refs, and repeated
// task IDs — stays fatal in both namespaces, because none of it is something a
// collaborator can write by choosing a ref name.
func (r *Repository) parseOwnedRefRecords(
	keys core.KeySet,
	prefix string,
	contents []byte,
	expectedTaskID string,
) ([]taskRefRecord, []IgnoredRef, error) {
	tracking := isTrackingTaskRefPrefix(prefix)
	if prefix != taskRefPrefix && !tracking {
		return nil, nil, core.Errorf(core.CategoryCorruptData, "unsupported Workbook task ref namespace %q", prefix)
	}
	tolerateUnrecognizedNames := tracking
	if len(contents) == 0 {
		return nil, nil, nil
	}

	lines := bytes.Count(contents, []byte{'\n'})
	refs := make([]taskRefRecord, 0, lines)
	var ignored []IgnoredRef
	seen := make(map[string]struct{}, lines)
	err := eachRefRecord(contents, "task ref", func(refName, objectID, symbolicTarget string) error {
		if !strings.HasPrefix(refName, prefix) {
			return core.Errorf(core.CategoryCorruptData, "Git returned a ref outside the task namespace")
		}
		taskID := strings.TrimPrefix(refName, prefix)
		if taskID == "" || strings.Contains(taskID, "/") {
			if tolerateUnrecognizedNames {
				ignored = append(ignored, ignoredTaskRef(keys, prefix, refName, "the ref does not name one task"))
				return nil
			}
			return core.Errorf(core.CategoryCorruptData, "task ref %q does not name one task", refName)
		}
		if err := keys.RequireOwned(taskID); err != nil {
			if tolerateUnrecognizedNames {
				ignored = append(ignored, ignoredTaskRef(keys, prefix, refName, err.Error()))
				return nil
			}
			return core.Wrap(core.CategoryCorruptData, "task ref ID is invalid", err)
		}
		if expectedTaskID != "" && taskID != expectedTaskID {
			return core.Errorf(core.CategoryCorruptData, "task ref %q has nested entries", prefix+expectedTaskID)
		}
		if symbolicTarget != "" {
			return core.Errorf(core.CategoryCorruptData, "task ref %q must not be symbolic", refName)
		}
		if err := r.validateFullObjectID(objectID); err != nil {
			return core.Wrap(core.CategoryCorruptData, "task ref object ID is invalid", err)
		}
		if err := r.rememberGitObjectID(objectID); err != nil {
			return core.Wrap(core.CategoryCorruptData, "task ref object ID is invalid", err)
		}
		if _, duplicate := seen[taskID]; duplicate {
			return core.Errorf(core.CategoryCorruptData, "task ref %q was returned more than once", refName)
		}
		seen[taskID] = struct{}{}
		refs = append(refs, taskRefRecord{taskID: taskID, objectID: objectID})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return refs, ignored, nil
}

// ignoredTaskRef restates a ref observed in the local tracking mirror under the
// canonical prefix origin holds it at. Removing one is a push to origin, so
// naming the local mirror would name a ref the user must not, and cannot
// usefully, delete: the next fetch prunes it once origin's copy is gone.
//
// It also records whether the name could still be another Workbook's task, so
// no caller has to re-derive that from the reason text before deciding what to
// advise.
func ignoredTaskRef(keys core.KeySet, prefix, refName, reason string) IgnoredRef {
	name := strings.TrimPrefix(refName, prefix)
	return IgnoredRef{
		Ref:           taskRefPrefix + name,
		Reason:        reason,
		PlausibleTask: keys.PlausibleTaskID(name),
	}
}

// ignoredForeignProjectRef restates a fetched task ref whose documents name
// another project as one entry of the ignored-ref report.
//
// The reason names both project IDs rather than saying only that they differ,
// because the reader's question is whose ref this is, and the answer is a
// project they may well be able to identify. It also says the key is this
// project's, since that is the fact a reader will otherwise contradict from
// `workbook key list`: the key was added here, and the ref still is not ours.
//
// It goes through ignoredTaskRef so this entry is named the way every other one
// is — under the canonical prefix origin holds it at, and with the flag that
// stands between a ref and advice to delete it. That flag is true here for the
// most literal possible reason: the ref is another Workbook's task.
func (r *Repository) ignoredForeignProjectRef(keys core.KeySet, config core.ProjectConfig, taskID, projectID string) IgnoredRef {
	reason := fmt.Sprintf(
		"task ID %q carries this project's key, but its documents carry project ID %s rather than this project's %s, "+
			"so the ref belongs to another project sharing this origin",
		taskID, projectID, config.ProjectID)
	prefix := r.remoteTaskRefPrefix()
	return ignoredTaskRef(keys, prefix, prefix+taskID, reason)
}

// readTip reads one tip through the batch reader, which is deliberately the
// only code in this package that reads object contents.
//
// A per-object reader used to sit beside it, pulling operation.json,
// state.json, the raw commit, and the tree through `git show` and `git ls-tree`
// into an uncapped buffer. Routing every content read through one reader is
// what lets MaxObjectBytes bound them all; a second, unbounded path would leave
// standing exactly the hazard that ceiling exists to close.
func (r *Repository) readTip(ctx context.Context, config core.ProjectConfig, taskID, objectID string) (core.Snapshot, error) {
	return r.ReadTaskHead(ctx, config, TaskHead{TaskID: taskID, ObjectID: objectID})
}

// commitParentCount counts one commit object's parent headers. noun names the
// kind of commit being read so a failure says which one Workbook was reading.
func commitParentCount(contents []byte, noun string) (int, error) {
	headerEnd := bytes.Index(contents, []byte("\n\n"))
	if headerEnd < 0 {
		return 0, core.Errorf(core.CategoryCorruptData, "%s has no header terminator", noun)
	}

	parentCount := 0
	for _, line := range bytes.Split(contents[:headerEnd], []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("parent ")) {
			continue
		}
		if fields := bytes.Fields(line); len(fields) != 2 {
			return 0, core.Errorf(core.CategoryCorruptData, "%s has an invalid parent header", noun)
		}
		parentCount++
	}
	return parentCount, nil
}

func validateTipTopologyBytes(contents []byte, pack core.OperationPack) error {
	parentCount, err := commitParentCount(contents, "task commit")
	if err != nil {
		return err
	}

	// A pack this build cannot fold is not a pack it can reason about the shape
	// of either. The rule below reads the operation list to decide whether a
	// commit is a root, and a newer build's root may open with an operation type
	// that does not exist here — which would make every such task look like a
	// root pack with a parent, or an ordinary pack without one. What stays true
	// across generations is that a task commit is a chain: no merges. That is
	// what is checked, and the rest is left to the build that can read it.
	if pack.RequiresNewerReader() {
		if parentCount > 1 {
			return core.Errorf(core.CategoryCorruptData, "task tip must not be a merge commit")
		}
		return nil
	}

	// A task has two kinds of root: the task.create that started it, and the
	// history.checkpoint that replaced its history when it was compacted. Each
	// is the only operation in its pack and has no parent.
	for _, root := range []core.OperationType{core.OperationTaskCreate, core.OperationHistoryCheckpoint} {
		contains := false
		for _, operation := range pack.Operations {
			if operation.Type == root {
				contains = true
			}
		}
		if !contains {
			continue
		}
		if len(pack.Operations) != 1 {
			return core.Errorf(core.CategoryCorruptData, "%s must be the only operation in a root pack", root)
		}
		if parentCount != 0 {
			return core.Errorf(core.CategoryCorruptData, "%s tip must have no parents", root)
		}
		return nil
	}
	if parentCount != 1 {
		return core.Errorf(core.CategoryCorruptData, "ordinary task tip must have exactly one parent")
	}
	return nil
}

func (r *Repository) rejectSymbolicTaskRef(ctx context.Context, refName string) error {
	if _, err := r.Git(ctx, nil, "symbolic-ref", "--quiet", refName); err == nil {
		return core.Errorf(core.CategoryCorruptData, "task ref %q must not be symbolic", refName)
	} else {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && exitError.ExitCode() == 1 {
			return nil
		}
		return core.Wrap(core.CategoryCorruptData, "cannot determine whether task ref is symbolic", err)
	}
}

// decodeCanonicalOperation reads a stored pack and proves it is the exact bytes
// this build would have written for it.
//
// The proof is skipped for a pack that declared a newer writer-format
// generation, and it has to be: canonicality here means "re-encoding the
// decoded value reproduces the file", and a decoder that dropped members it
// does not know cannot reproduce anything. Demanding it would report every
// newer pack as non-canonical — that is, as corruption — which is the outcome
// the marker exists to prevent.
func decodeCanonicalOperation(contents []byte) (core.OperationPack, error) {
	pack, err := core.DecodeOperationPack(contents)
	if err != nil {
		return core.OperationPack{}, err
	}
	if pack.RequiresNewerReader() {
		return pack, nil
	}
	canonical, err := core.EncodeDocument(pack)
	if err != nil {
		return core.OperationPack{}, core.Wrap(core.CategoryCorruptData, "cannot canonicalize task operation", err)
	}
	if !bytes.Equal(contents, canonical) {
		return core.OperationPack{}, core.Errorf(core.CategoryCorruptData, "task operation is not canonical")
	}
	return pack, nil
}

func decodeCanonicalState(contents []byte) (core.StateDocument, error) {
	state, err := core.DecodeStateDocument(contents)
	if err != nil {
		return core.StateDocument{}, err
	}
	// Skipped for the same reason the pack's proof is, and with the same
	// consequence: this build serves the task from the checkpoint without being
	// able to vouch for every member of it, and refuses to write anything on
	// top.
	if state.RequiresNewerReader() {
		return state, nil
	}
	canonical, err := core.EncodeDocument(state)
	if err != nil {
		return core.StateDocument{}, core.Wrap(core.CategoryCorruptData, "cannot canonicalize task state", err)
	}
	if !bytes.Equal(contents, canonical) {
		return core.StateDocument{}, core.Errorf(core.CategoryCorruptData, "task state is not canonical")
	}
	return state, nil
}

func validateReadConfig(config core.ProjectConfig) error {
	if config.Format != projectFormat {
		return core.Errorf(core.CategoryValidation, "unsupported Workbook configuration format %q", config.Format)
	}
	if !supportedProjectVersion(config.Version) {
		return core.Errorf(core.CategoryValidation, "unsupported Workbook configuration version %d", config.Version)
	}
	if err := validateProjectID(config.ProjectID); err != nil {
		return err
	}
	if err := core.ValidateProjectKey(config.Key); err != nil {
		return err
	}
	return nil
}

// foreignProjectDocumentsError is the one tip refusal that is not necessarily a
// statement about this project's repository: documents naming a different
// project.
//
// Every other check in validateTipIdentity compares a document against the ref
// it hangs from or against its own twin, so failing one means somebody wrote a
// tip that does not follow from what Workbook writes. This one is different.
// Origin's task namespace is shared, and a ref there whose documents name
// another project is that project's history, arriving intact. Whether it is
// corruption depends entirely on where the ref was read: in the local canonical
// namespace, which only this tool writes, it is corruption; in the tracking
// mirror of a shared origin it is somebody else's work, and the fetch
// classifies it as an ignored ref rather than refusing the whole run.
//
// It carries the category the message always had, so every caller that does not
// ask keeps the exit code and the wording it had before this type existed. What
// it adds is the project ID, so the one caller that does ask can say in its
// report which project the ref belongs to.
//
// It is therefore only produced when both documents name that same project. A
// tip whose operation and state name two different projects gets
// mismatchedProjectDocuments instead: there is no project such a ref belongs
// to, so there is nothing for this type to carry.
type foreignProjectDocumentsError struct {
	// ProjectID is the project the documents name, which is the one fact a
	// report about such a ref has that the reader does not.
	ProjectID string
	cause     error
}

func (e *foreignProjectDocumentsError) Error() string { return e.cause.Error() }

func (e *foreignProjectDocumentsError) Unwrap() error { return e.cause }

// mismatchedProjectDocuments is the same refusal without the claim that some
// one other project owns the tip. Both forms carry one message, so a caller
// that tells them apart does it by asking rather than by reading text.
func mismatchedProjectDocuments() error {
	return core.Errorf(core.CategoryCorruptData, "task documents do not match the configured project")
}

func foreignProjectDocuments(projectID string) error {
	return &foreignProjectDocumentsError{
		ProjectID: projectID,
		cause:     mismatchedProjectDocuments(),
	}
}

// foreignProjectOf reports the project a refused tip's documents name, and
// whether the refusal was that one at all.
func foreignProjectOf(err error) (string, bool) {
	var foreign *foreignProjectDocumentsError
	if errors.As(err, &foreign) {
		return foreign.ProjectID, true
	}
	return "", false
}

func (r *Repository) validateRepositoryConfig(config core.ProjectConfig) error {
	if err := validateReadConfig(config); err != nil {
		return err
	}
	canonical, err := r.LoadConfig()
	if err != nil {
		return err
	}
	if config != canonical {
		return core.Errorf(core.CategoryValidation, "project configuration does not match this repository")
	}
	return nil
}

func validateTipIdentity(config core.ProjectConfig, taskID string, pack core.OperationPack, state core.StateDocument) error {
	if pack.ProjectID != config.ProjectID || state.ProjectID != config.ProjectID {
		// Another project's tip only when both documents name the same other
		// project. That pair is what a project writes, so a ref carrying it on
		// a shared origin is somebody else's history arriving intact, and the
		// fetch may report it rather than refuse the run.
		//
		// Two documents naming two different projects are no project's history:
		// nothing writes that pair, and a report about it would have to pick one
		// of the two IDs and say the ref belongs to it, which is false of the
		// other. So it keeps the refusal this check has always given, and the
		// fetch keeps treating it as a tracking ref that failed validation.
		if pack.ProjectID != state.ProjectID {
			return mismatchedProjectDocuments()
		}
		return foreignProjectDocuments(pack.ProjectID)
	}
	if pack.TaskID != taskID || state.TaskID != taskID {
		return core.Errorf(core.CategoryCorruptData, "task documents do not match the task ref")
	}
	if pack.TaskID != state.TaskID {
		return core.Errorf(core.CategoryCorruptData, "task operation and state task IDs do not match")
	}
	if pack.HistoryGeneration != state.History.Generation {
		return core.Errorf(core.CategoryCorruptData, "task operation and state history generations do not match")
	}
	if pack.LogicalClock != state.LogicalClock {
		return core.Errorf(core.CategoryCorruptData, "task operation and state logical clocks do not match")
	}
	return nil
}

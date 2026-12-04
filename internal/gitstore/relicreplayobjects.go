package gitstore

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/dgoings/workbook/internal/core"
)

// relicReplayObjects is what one pass of relic replays writes and reads
// through, so that the number of Git processes a sync starts does not grow
// with the number of relics it replays.
//
// Each replayed commit's blobs, trees and commit are hashed here, in the
// repository's object format, and kept until flush writes all of them: every
// blob with one `git hash-object`, every tree with a second and every commit
// with a third. Git hashes what it is given again, and flush refuses any
// object ID that differs from the one computed here, so nothing names an
// object whose bytes Git did not store under that name. The bytes are the
// ones `git mktree` and `git commit-tree` write: a tree's entries in Git's
// order, and a commit's author and committer lines as `git var` reports them
// under the environment commit-tree would have run with.
//
// Nothing is referenced until the caller moves a ref after flush, so a pass
// that stops before or during flush leaves only unreferenced objects, as a
// write by separate processes did.
//
// The texts a replay merges and the fields it combines are read through one
// `git cat-file --batch` process kept for the whole pass, which answers an
// object this pass wrote but has not flushed from memory.
//
// A repository whose commits Git writes with an encoding header, which
// i18n.commitEncoding asks for, is written object by object as before: such
// a commit is rare, and its header is Git's to write.
type relicReplayObjects struct {
	r *Repository

	prepared bool
	// direct is set when the objects go straight to Git, one process per
	// write, as they did before this pass existed.
	direct  bool
	newHash func() hash.Hash
	idents  map[string][2]string

	pending []relicPendingObject
	byID    map[string]int

	reader *relicObjectReader
}

type relicPendingObject struct {
	kind     string
	objectID string
	contents []byte
}

func (r *Repository) newRelicReplayObjects() *relicReplayObjects {
	return &relicReplayObjects{r: r, idents: map[string][2]string{}, byID: map[string]int{}}
}

// prepare learns, once, how this repository hashes and writes commits.
func (o *relicReplayObjects) prepare(ctx context.Context) error {
	if o.prepared {
		return nil
	}
	output, err := o.r.Git(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	format, err := gitSingleLine(output)
	if err != nil {
		return core.Wrap(core.CategoryOperational, "Git returned an invalid object format", err)
	}
	encoding, err := o.r.Git(ctx, nil, "config", "--default", "", "--get", "i18n.commitEncoding")
	if err != nil {
		return err
	}
	switch format {
	case "sha1":
		o.newHash = sha1.New
	case "sha256":
		o.newHash = sha256.New
	default:
		// An object format this build cannot hash is written by Git alone.
		o.direct = true
	}
	if !isUTF8EncodingName(strings.TrimSpace(string(encoding))) {
		o.direct = true
	}
	o.prepared = true
	return nil
}

// isUTF8EncodingName reports an encoding for which Git writes no encoding
// header in a commit: none, or UTF-8 by either of its names.
func isUTF8EncodingName(name string) bool {
	return name == "" || strings.EqualFold(name, "utf-8") || strings.EqualFold(name, "utf8")
}

// objectID hashes contents as an object of kind.
func (o *relicReplayObjects) objectID(kind string, contents []byte) string {
	digest := o.newHash()
	fmt.Fprintf(digest, "%s %d\x00", kind, len(contents))
	digest.Write(contents)
	return hex.EncodeToString(digest.Sum(nil))
}

func (o *relicReplayObjects) add(kind string, contents []byte) (string, error) {
	objectID := o.objectID(kind, contents)
	if err := o.r.validateFullObjectID(objectID); err != nil {
		return "", core.Wrap(core.CategoryOperational, "the object ID computed for a relic "+kind+" does not fit this repository", err)
	}
	if _, held := o.byID[objectID]; !held {
		o.byID[objectID] = len(o.pending)
		o.pending = append(o.pending, relicPendingObject{kind: kind, objectID: objectID, contents: contents})
	}
	return objectID, nil
}

// holds reports an object this pass wrote and has not yet flushed.
func (o *relicReplayObjects) holds(objectID string) bool {
	_, held := o.byID[objectID]
	return held
}

// blobs writes blobs as hashRelicBlobs does and returns their IDs in order.
func (o *relicReplayObjects) blobs(ctx context.Context, blobs [][]byte) ([]string, error) {
	if err := o.prepare(ctx); err != nil {
		return nil, err
	}
	if o.direct {
		return o.r.hashRelicBlobs(ctx, blobs)
	}
	objectIDs := make([]string, len(blobs))
	for index, blob := range blobs {
		objectID, err := o.add("blob", blob)
		if err != nil {
			return nil, err
		}
		objectIDs[index] = objectID
	}
	return objectIDs, nil
}

// trees writes trees as writeRelicTrees does and returns their IDs in order.
func (o *relicReplayObjects) trees(ctx context.Context, trees [][]relicTreeEntry) ([]string, error) {
	if err := o.prepare(ctx); err != nil {
		return nil, err
	}
	if o.direct {
		return o.r.writeRelicTrees(ctx, trees)
	}
	objectIDs := make([]string, len(trees))
	for index, entries := range trees {
		encoded, err := encodeRelicTree(entries)
		if err != nil {
			return nil, err
		}
		if objectIDs[index], err = o.add("tree", encoded); err != nil {
			return nil, err
		}
	}
	return objectIDs, nil
}

// encodeRelicTree is the tree object `git mktree` writes for entries: each
// entry's mode in Git's canonical form, its name and its binary object ID,
// in Git's order, which compares a subtree's name as if it ended in a slash.
func encodeRelicTree(entries []relicTreeEntry) ([]byte, error) {
	if len(entries) == 0 {
		return nil, core.Errorf(core.CategoryOperational, "a relic tree has no entries")
	}
	sorted := append([]relicTreeEntry(nil), entries...)
	key := func(entry relicTreeEntry) string {
		if entry.kind == "tree" {
			return entry.name + "/"
		}
		return entry.name
	}
	sort.Slice(sorted, func(i, j int) bool { return key(sorted[i]) < key(sorted[j]) })
	var encoded bytes.Buffer
	for index, entry := range sorted {
		if index > 0 && sorted[index-1].name == entry.name {
			return nil, core.Errorf(core.CategoryOperational, "a relic tree names %s twice", entry.name)
		}
		mode := entry.mode
		switch {
		case entry.kind == "tree" && (mode == mktreeSubtreeMode || mode == subtreeMode):
			mode = subtreeMode
		case entry.kind == "blob" && mode == regularBlobMode:
		default:
			return nil, core.Errorf(core.CategoryOperational, "a relic tree entry %s has mode %s for a %s", entry.name, mode, entry.kind)
		}
		if entry.name == "" || strings.ContainsAny(entry.name, "/\x00") {
			return nil, core.Errorf(core.CategoryOperational, "a relic tree entry has the invalid name %q", entry.name)
		}
		objectID, err := decodeObjectID(entry.objectID)
		if err != nil {
			return nil, core.Wrap(core.CategoryOperational, "a relic tree entry has an invalid object ID", err)
		}
		encoded.WriteString(mode)
		encoded.WriteByte(' ')
		encoded.WriteString(entry.name)
		encoded.WriteByte(0)
		encoded.Write(objectID)
	}
	return encoded.Bytes(), nil
}

// commit writes the commit writeCommit would and returns its ID: tree, the
// parent when there is one, the author and committer Git names under the
// environment commitIdentityEnvironment gives, and reason as its message.
func (o *relicReplayObjects) commit(ctx context.Context, tree, parent, reason, actor, replayOf string) (string, error) {
	if err := o.prepare(ctx); err != nil {
		return "", err
	}
	if o.direct {
		return o.r.writeCommit(ctx, tree, parent, reason, actor, replayOf)
	}
	environment, err := o.r.commitIdentityEnvironment(ctx, actor, replayOf)
	if err != nil {
		return "", err
	}
	ident, err := o.identity(ctx, environment)
	if err != nil {
		return "", err
	}
	var encoded bytes.Buffer
	fmt.Fprintf(&encoded, "tree %s\n", tree)
	if parent != "" {
		fmt.Fprintf(&encoded, "parent %s\n", parent)
	}
	fmt.Fprintf(&encoded, "author %s\ncommitter %s\n\n", ident[0], ident[1])
	// `git commit-tree -m` ends the message with a newline.
	encoded.WriteString(reason)
	if reason != "" && !strings.HasSuffix(reason, "\n") {
		encoded.WriteByte('\n')
	}
	return o.add("commit", encoded.Bytes())
}

// identity is the author and committer Git writes under environment, read
// once per environment for the pass. Their time is when it was first read,
// which a commit's dates only display.
func (o *relicReplayObjects) identity(ctx context.Context, environment []string) ([2]string, error) {
	key := strings.Join(environment, "\x00")
	if ident, known := o.idents[key]; known {
		return ident, nil
	}
	var ident [2]string
	for index, variable := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		output, err := o.r.gitWithEnv(ctx, environment, nil, "var", variable)
		if err != nil {
			return [2]string{}, err
		}
		line, err := gitSingleLine(output)
		if err != nil || line == "" {
			return [2]string{}, core.Errorf(core.CategoryOperational, "Git returned an invalid %s", variable)
		}
		ident[index] = line
	}
	o.idents[key] = ident
	return ident, nil
}

// flush writes every object this pass holds: the blobs, then the trees, then
// the commits, each kind with one Git process, and refuses an object ID Git
// computed differently. Nothing it writes is referenced yet.
func (o *relicReplayObjects) flush(ctx context.Context) error {
	o.close()
	if len(o.pending) == 0 {
		return nil
	}
	for _, kind := range []string{"blob", "tree", "commit"} {
		var contents [][]byte
		var want []string
		for _, object := range o.pending {
			if object.kind == kind {
				contents = append(contents, object.contents)
				want = append(want, object.objectID)
			}
		}
		if len(contents) == 0 {
			continue
		}
		got, err := o.r.hashRelicObjects(ctx, kind, contents)
		if err != nil {
			return err
		}
		for index := range want {
			if got[index] != want[index] {
				return core.Errorf(core.CategoryOperational,
					"Git stored a relic %s as %s, but Workbook computed %s for it", kind, got[index], want[index])
			}
		}
	}
	o.pending, o.byID = nil, map[string]int{}
	return nil
}

// close ends the pass's read process, if it started one.
func (o *relicReplayObjects) close() {
	if o.reader != nil {
		o.reader.close()
		o.reader = nil
	}
}

// read returns objectIDs, in order, as `git cat-file --batch` would, each
// within limit: from memory for an object this pass holds, and otherwise
// from the pass's read process, started on first use. context names what is
// read when the stream fails.
func (o *relicReplayObjects) read(ctx context.Context, objectIDs []string, limit int64, context string) ([]batchObject, error) {
	objects := make([]batchObject, len(objectIDs))
	for index, objectID := range objectIDs {
		if held, found := o.byID[objectID]; found {
			object := o.pending[held]
			objects[index] = heldBatchObject(object, limit)
			continue
		}
		if o.reader == nil {
			reader, err := o.r.startRelicObjectReader(ctx)
			if err != nil {
				return nil, err
			}
			o.reader = reader
		}
		object, err := o.reader.read(objectID, limit, context)
		if err != nil {
			o.close()
			return nil, err
		}
		objects[index] = object
	}
	return objects, nil
}

// heldBatchObject is what readBatchObjectWithin returns for object.
func heldBatchObject(object relicPendingObject, limit int64) batchObject {
	limit = min(limit, MaxObjectBytes)
	size := int64(len(object.contents))
	read := batchObject{objectID: object.objectID, kind: object.kind, size: size}
	if size > limit {
		read.refused = core.Errorf(core.CategoryCorruptData,
			"Git object %s is %d bytes; the limit for it is %d bytes", object.objectID, size, limit)
		return read
	}
	read.contents = object.contents
	return read
}

// relicObjectReader is one `git cat-file --batch` process that answers one
// request at a time, so a pass can ask for objects as it finds it needs them.
// Each request is sent only after the answer to the one before it has been
// read, so Git never blocks on a full output pipe while Workbook waits to
// send.
type relicObjectReader struct {
	r         *Repository
	batch     *objectBatch
	requests  chan string
	closeOnce sync.Once
}

func (r *Repository) startRelicObjectReader(ctx context.Context) (*relicObjectReader, error) {
	requests := make(chan string)
	batch, err := r.startObjectBatch(ctx, func(writer io.Writer) error {
		flusher, _ := writer.(interface{ Flush() error })
		var writeErr error
		// The requests are drained to the end whatever happens, so that a
		// sender is never left waiting on a writer that stopped.
		for request := range requests {
			if writeErr != nil {
				continue
			}
			if _, writeErr = io.WriteString(writer, request+"\n"); writeErr == nil && flusher != nil {
				writeErr = flusher.Flush()
			}
		}
		return writeErr
	})
	if err != nil {
		return nil, err
	}
	return &relicObjectReader{r: r, batch: batch, requests: requests}, nil
}

func (reader *relicObjectReader) read(objectID string, limit int64, context string) (batchObject, error) {
	if reader.r.relicObjectObserver != nil {
		reader.r.relicObjectObserver(objectID)
	}
	reader.requests <- objectID
	object, err := readBatchObjectWithin(reader.batch.Reader(), limit)
	if err != nil {
		reader.closeRequests()
		return batchObject{}, reader.batch.ReadFailure(context, err)
	}
	return object, nil
}

func (reader *relicObjectReader) closeRequests() {
	reader.closeOnce.Do(func() { close(reader.requests) })
}

func (reader *relicObjectReader) close() {
	reader.closeRequests()
	reader.batch.Close()
}

// hashRelicObjects writes objects of kind with a single Git process and
// returns their object IDs in order. See hashRelicBlobs.
func (r *Repository) hashRelicObjects(ctx context.Context, kind string, objects [][]byte) ([]string, error) {
	if kind == "blob" {
		return r.hashRelicBlobs(ctx, objects)
	}
	return r.hashRelicFiles(ctx, kind, objects, "-t", kind)
}

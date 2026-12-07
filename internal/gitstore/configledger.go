package gitstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dgoings/workbook/internal/core"
)

const (
	// configRef holds a project's canonical configuration ledger: the status
	// vocabulary, and whatever later sections the ledger grows.
	//
	// Like the identity ref it sits outside refs/workbook/tasks/*, so a v0.4.x
	// client is blind to it — that version's fetch refspec and ls-remote
	// patterns name only the task namespace, and a project that starts
	// configuring statuses stays readable by a teammate who has not upgraded.
	//
	// The name is a leaf and must stay one. Git's directory/file rule means no
	// ref may ever be created under refs/workbook/config/*, and this package
	// enforces it on the local side: a listing that returns anything but this
	// exact name is corruption rather than something to skip. A future family
	// of configuration documents needs a sibling namespace, not children of
	// this ref.
	configRef = "refs/workbook/config"

	// The tasks remote's configuration ledger is mirrored at
	// refs/workbook/remotes/<remote>/config (remoteConfigRefFor), beside the
	// task and identity tracking namespaces so one fetch populates all three.
	//
	// It is permanently childless for the same directory/file reason, but the
	// verdict on a name found beneath it differs: the remote's namespace is
	// not under this tool's control, and a stray ref there is skipped and
	// reported rather than treated as corruption. See listConfigRefs.
	//
	// Its fetch refspec (configFetchRefspecFor) ends in a glob, and the glob is
	// load-bearing, the lesson the identity ref already paid for: Git fails a
	// whole fetch when an explicitly named source ref is missing, so a plain
	// `+refs/workbook/config:...` refspec would break every fetch against a
	// remote that has no ledger — which is every project until somebody changes
	// a status. A pattern refspec matches nothing silently instead.

	// parkedConfigRefPrefix retains the orphaned configuration tips that
	// reconciliation replaced.
	//
	// It is deliberately not under refs/workbook/reconciled/. That namespace's
	// lister splits every name into a task ID and an index and skips whatever
	// does not parse as one, so a configuration entry filed there would be
	// silently invisible to its own sweep and would accumulate forever. A
	// separate prefix with its own lister and its own retention bound is the
	// only shape in which the parked tips can be found again.
	parkedConfigRefPrefix = "refs/workbook/parked/config/"

	// maxParkedConfigRefs bounds retained orphaned configuration tips. It
	// mirrors maxParkedRefsPerTask, and for the same reason: a parked tip
	// exists so a person can recover an intent a conflict dropped, which is a
	// short-lived need, while the canonical ledger is the durable record.
	maxParkedConfigRefs = 3

	// The tree a configuration commit carries is the task tree's shape, an
	// operation beside the checkpoint it produced, so it is read by the same
	// parser and bounded by the same per-object ceiling.
	configOperationPath = "operation.json"
	configStatePath     = "state.json"

	configRefLogReason   = "workbook: project configuration"
	configGenesisSubject = "workbook: seed project configuration"
	configUpdateSubject  = "workbook: update project configuration"
	configReplaySubject  = "workbook: replay configuration operation"
	configPruneReason    = "workbook: prune parked configuration refs"
)

// configRecord is one validated configuration ledger tip: the commit it names,
// and the two documents that commit carries.
type configRecord struct {
	Head      string
	Operation core.ConfigOperationPack
	State     core.ConfigStateDocument
}

// ConfigWriteResult reports one authored write to the configuration ledger.
type ConfigWriteResult struct {
	// Head is the ledger's new tip.
	Head string
	// Seeded reports that this write also created the ledger's genesis root,
	// which happens once in a project's life and only for a project that
	// predates the ledger.
	Seeded bool
	// State is the checkpoint the write recorded.
	State core.ConfigStateDocument
}

// Vocabulary reads the written checkpoint's status vocabulary.
func (result ConfigWriteResult) Vocabulary() core.Vocabulary {
	return result.State.Vocabulary()
}

// PriorityVocabulary reads the written checkpoint's priority vocabulary, so a
// priority change reports the priorities its own write produced rather than the
// ones the session opened with.
func (result ConfigWriteResult) PriorityVocabulary() core.PriorityVocabulary {
	return result.State.PriorityVocabulary()
}

// Display reads the written checkpoint's display settings, the third of the
// sections one configuration commit carries and read off it for the reason the
// other two are: a caller that answered with the statuses this write produced
// and the name some earlier read had would be describing a project that never
// existed.
func (result ConfigWriteResult) Display() core.DisplaySettings {
	return result.State.Display()
}

// KeySet reads the written checkpoint's project keys, so a key change reports
// the set its own write produced rather than the one the session opened with.
func (result ConfigWriteResult) KeySet(founding string) core.KeySet {
	return result.State.KeySet(founding)
}

// LoadVocabulary returns the project's configured status vocabulary, resolving
// it once per opened repository exactly as LoadConfig and LoadIdentity resolve
// theirs.
//
// A project with no ledger is not an error and never will be. Most projects
// have none — the ledger is seeded lazily, by the first status change anybody
// makes — and a command that failed without one would fail for every user who
// never customized anything. Absence reads as core.LegacyVocabulary: what a
// project that predates the ledger was already using. That is a different
// accessor from DefaultVocabulary on purpose; see its comment.
//
// It reads no network and tolerates having none. The canonical ref is local,
// and whether it is current is synchronization's business, not this read's.
func (r *Repository) LoadVocabulary(ctx context.Context) (core.Vocabulary, error) {
	r.metadataMu.RLock()
	loaded, vocabulary := r.vocabularyLoaded, r.vocabulary
	r.metadataMu.RUnlock()
	if loaded {
		return vocabulary, nil
	}

	config, err := r.LoadConfig()
	if err != nil {
		return core.Vocabulary{}, err
	}
	record, found, err := r.readConfigRef(ctx, config, configRef)
	if err != nil {
		return core.Vocabulary{}, unreadableConfigLedger(err)
	}
	if !found {
		// A project with no ledger costs one ref enumeration and no object
		// read at all, which is the state every project is in until somebody
		// runs a status command.
		return r.rememberVocabulary(core.LegacyVocabulary()), nil
	}
	return r.rememberVocabulary(record.State.Vocabulary()), nil
}

// VocabularyState is a read of the project's statuses together with where they
// came from.
//
// LoadVocabulary answers the question every command asks — what are this
// project's statuses — and deliberately says nothing about provenance, because
// no command should behave differently for a project that has never configured
// one. The status verbs are the exception: `status list` has to be able to say
// "these are the built-in statuses, and nothing has been recorded yet", which
// is a different statement from the same six statuses read out of a ledger.
type VocabularyState struct {
	// Head is the configuration ledger's tip, empty for a project with none.
	Head string
	// Seeded reports that the project has a configuration ledger. A false
	// value means the statuses below are the fallback this build supplies, not
	// a recorded decision.
	Seeded     bool
	Vocabulary core.Vocabulary
	// Display is the project's resolved display settings, read from the same
	// tip as the vocabulary because it is the same read. Two accessors would be
	// two commits: a caller that asked for the statuses and then for the name
	// could be answered from either side of a fetch that moved the ledger, and
	// would render a board out of two configurations.
	Display core.DisplaySettings
	// Priorities is the project's configured priority vocabulary, read from
	// the same tip and carried here for the same reason Display is. It is the
	// zero vocabulary for a project that has configured none, which every
	// PriorityVocabulary accessor but Document and Validate reads as the
	// built-in three — so a caller that wants "what is this project using"
	// needs no substitution of its own, and a caller writing a checkpoint
	// still has the un-substituted answer.
	Priorities core.PriorityVocabulary
	// Keys is this project's task-ID keys, read from the same tip as the
	// statuses because it is the same read. A caller that asked for the columns
	// and then for the keys could be answered from either side of a fetch, and
	// would classify a ref against one configuration while drawing another.
	//
	// It is never the zero KeySet: a project whose ledger records nothing about
	// keys reports the founding key alone, which is the set that project
	// actually has.
	Keys core.KeySet
	// Schemas lists the saved relic schema versions of the same tip. It names
	// each version's document and holds none, so reading it reads no schema.
	Schemas core.RelicSchemaListing
}

// LoadVocabularyState reads the project's statuses and reports whether a ledger
// supplied them.
//
// It reads no network, exactly as LoadVocabulary does not: whether this clone's
// ledger is current is synchronization's business. It deliberately does not
// consult the vocabulary memo LoadVocabulary fills, because that memo does not
// record a head and this caller is asking which tip the answer came from —
// which is the whole reason `workbook serve` calls this rather than that on
// every request.
//
// The ref enumeration therefore happens every time; only the decode is
// memoized, and keyed on the tip it decoded. That is exact rather than a
// tolerance: a commit's contents cannot change, so a head this process has
// already read decodes to the same vocabulary forever, and a head that moved
// misses the memo and is read. The enumeration is what notices the move, so
// skipping the decode cannot make this answer stale.
//
// What it read also seeds the key memo (keySet) when that is empty, and is kept
// for ReloadVocabularyState, so the command that opened with this read does not
// enumerate the ledger again to classify its first ref listing. Both are kept
// only when nothing dropped the key memo while the read ran (keysGeneration):
// a read that raced this process's own move of the ledger, or a long-lived
// caller's discovery that the ledger moved elsewhere, is answered to its
// caller and remembered by nobody.
func (r *Repository) LoadVocabularyState(ctx context.Context, config core.ProjectConfig) (VocabularyState, error) {
	r.metadataMu.RLock()
	generation := r.keysGeneration
	r.metadataMu.RUnlock()
	state, err := r.readVocabularyState(ctx, config)
	if err != nil {
		return VocabularyState{}, err
	}
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	if r.keysGeneration == generation {
		if !r.keysLoaded || r.keysFounding != config.Key {
			r.keys, r.keysFounding, r.keysLoaded = state.Keys, config.Key, true
			r.keysHead = state.Head
		}
		r.lastState, r.lastStateKnown = state, true
		r.lastStateFounding, r.lastStateGeneration = config.Key, generation
	}
	return state, nil
}

// ReloadVocabularyState answers what LoadVocabularyState would, without
// enumerating the ledger again when this handle's last read of it is still
// about the ledger in front of it: nothing in this process has moved it,
// fetched it, or dropped the key memo since that read began.
//
// It is for a one-shot command refreshing its configuration after the fetch it
// ran, which is what refreshConfiguration is: the fetch reads the ledger after
// its configuration stage, so the read it leaves behind is the refreshed one,
// and a command that did not fetch is still looking at the ledger it opened
// with. Another process's change in between is the same race a second read a
// moment later would also lose. A long-lived caller, which must notice
// another process's change between two requests, uses LoadVocabularyState.
func (r *Repository) ReloadVocabularyState(ctx context.Context, config core.ProjectConfig) (VocabularyState, error) {
	r.metadataMu.RLock()
	state, current := r.lastState, r.lastStateKnown &&
		r.lastStateFounding == config.Key && r.lastStateGeneration == r.keysGeneration
	r.metadataMu.RUnlock()
	if current {
		return state, nil
	}
	return r.LoadVocabularyState(ctx, config)
}

// readVocabularyState is LoadVocabularyState's read, with nothing remembered
// but the decode.
func (r *Repository) readVocabularyState(ctx context.Context, config core.ProjectConfig) (VocabularyState, error) {
	listing, err := r.listConfigRefs(ctx, configRef)
	if err != nil {
		return VocabularyState{}, unreadableConfigLedger(err)
	}
	head, found := listing.Heads[configRef]
	if !found {
		return VocabularyState{Vocabulary: core.LegacyVocabulary(), Keys: core.FoundingKeySet(config.Key)}, nil
	}
	if decoded, found := r.decodedConfigAt(head, config.Key); found {
		return vocabularyStateAt(head, decoded), nil
	}
	record, err := r.readConfigRecordAt(ctx, config, configRef, head)
	if err != nil {
		return VocabularyState{}, unreadableConfigLedger(err)
	}
	decoded := decodedConfigOf(record.State, config.Key)
	r.rememberDecodedConfig(head, decoded)
	return vocabularyStateAt(head, decoded), nil
}

// decodedConfigOf resolves every section of one checkpoint, so each reader
// that fills the memo fills all of it.
func decodedConfigOf(state core.ConfigStateDocument, founding string) decodedConfig {
	return decodedConfig{
		vocabulary: state.Vocabulary(),
		display:    state.Display(),
		priorities: state.PriorityVocabulary(),
		keys:       state.KeySet(founding),
		schemas:    state.RelicSchemas(),
		founding:   founding,
	}
}

// vocabularyStateAt assembles the state from a decoded tip, so the memo hit and
// the cold read cannot disagree about which sections a state carries.
func vocabularyStateAt(head string, decoded decodedConfig) VocabularyState {
	return VocabularyState{
		Head:       head,
		Seeded:     true,
		Vocabulary: decoded.vocabulary,
		Display:    decoded.display,
		Priorities: decoded.priorities,
		Keys:       decoded.keys,
		Schemas:    decoded.schemas,
	}
}

// decodedConfig is one ledger tip's resolved sections, memoized together
// because they were decoded together. Memoizing one and re-reading the other
// would reintroduce the skew the single read exists to avoid.
type decodedConfig struct {
	vocabulary core.Vocabulary
	display    core.DisplaySettings
	// priorities is the third section of the same tip, memoized beside the
	// other two for the reason they are memoized together: a caller that asked
	// for the statuses and then for the priorities could otherwise be answered
	// from either side of a fetch that moved the ledger, and would describe a
	// project out of two configurations.
	priorities core.PriorityVocabulary
	// keys is the fourth section of the same tip. It is resolved here rather
	// than by the caller because resolving it takes the project's founding key,
	// and a memo holding the un-substituted section would hand every reader the
	// same substitution to make — and the chance to make it differently.
	keys core.KeySet
	// schemas is the relic schema listing of the same tip: pointers to each
	// version's blob, never a schema itself.
	schemas core.RelicSchemaListing
	// founding records which founding key the set above was resolved against.
	// It is part of the memo's key, not part of its answer: every other section
	// is a function of the commit alone, so the tip identifies it, while an
	// absent key section is read as whichever founding key the caller supplied.
	// Keying on the tip alone would answer a question about one project's keys
	// out of a substitution made for another's.
	founding string
}

// decodedConfigAt returns the configuration this process already decoded from a
// ledger tip.
func (r *Repository) decodedConfigAt(head, founding string) (decodedConfig, bool) {
	r.metadataMu.RLock()
	defer r.metadataMu.RUnlock()
	if r.stateHead == "" || r.stateHead != head {
		return decodedConfig{}, false
	}
	if r.stateConfig.founding != founding {
		return decodedConfig{}, false
	}
	return r.stateConfig, true
}

func (r *Repository) rememberDecodedConfig(head string, decoded decodedConfig) {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	r.stateHead, r.stateConfig = head, decoded
}

// unreadableConfigLedger names the ref and the command that diagnoses it.
//
// Failing here rather than degrading to the legacy vocabulary is deliberate: a
// clone that silently fell back would draw every board in the wrong columns and
// accept status values the project does not have, which is worse than not
// running. But this failure reaches a person through `workbook list`, `show`,
// `next` and `create` alike, and what those used to say was whatever the
// decoder said — "cannot decode document", naming nothing. Every command that
// stops has to say which ref stopped it and what reads it in detail.
func unreadableConfigLedger(err error) error {
	category := core.CategoryOf(err)
	if category == "" {
		category = core.CategoryCorruptData
	}
	return core.Wrap(category,
		"cannot read this project's status configuration from "+configRef+
			"; run `workbook validate` to see which configuration commit is at fault",
		err)
}

func (r *Repository) rememberVocabulary(vocabulary core.Vocabulary) core.Vocabulary {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	if !r.vocabularyLoaded {
		r.vocabulary = vocabulary
		r.vocabularyLoaded = true
	}
	return r.vocabulary
}

// replaceVocabulary updates the memoized vocabulary after this process moved
// the ledger, so later work in the same command does not read the superseded
// configuration. It mirrors replaceConfig, and exists for the same reason: a
// command that changes a status and then projects a task must project it
// against what it just wrote.
func (r *Repository) replaceVocabulary(vocabulary core.Vocabulary, head string) {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	r.vocabulary = vocabulary
	r.vocabularyLoaded = true
	r.configLocalHead = head
	// The key set is dropped rather than replaced, because this function's
	// callers have the new vocabulary in hand and not the founding key the key
	// set is resolved against. Dropping it is the safe half of the same job:
	// the next caller that needs keys re-reads the tip this write just made.
	// It happens under this lock so that no reader can see the new vocabulary
	// beside the superseded keys.
	r.forgetKeySetLocked()
}

// keySet resolves the project's keys for the boundaries that classify names.
//
// It is memoized for the life of the opened repository, because a key set is
// read by every ref listing and `internal/perf` prices synchronization in Git
// processes: a fresh enumeration per listing would add one process per listing
// to every command. The memo is dropped exactly where the ledger moves — a
// configuration write, and the configuration stage of a fetch — so no caller
// can classify a ref against a key set the same command has already superseded.
//
// The founding key is part of the memo's key for the reason it is part of the
// decoded tip's: a project that has recorded no key section has the set its
// founding key implies, so the answer depends on the caller's argument and not
// on the ledger alone. A memo keyed on "this repository" would answer a
// question about one project's keys out of a substitution made for another's.
func (r *Repository) keySet(ctx context.Context, config core.ProjectConfig) (core.KeySet, error) {
	r.metadataMu.RLock()
	loaded, founding, keys := r.keysLoaded, r.keysFounding, r.keys
	r.metadataMu.RUnlock()
	if loaded && founding == config.Key {
		return keys, nil
	}
	// LoadVocabularyState installs what it read unless the memo was dropped
	// while it read; then this caller is answered from its own read and the
	// next one reads again.
	state, err := r.LoadVocabularyState(ctx, config)
	if err != nil {
		return core.KeySet{}, err
	}
	r.metadataMu.RLock()
	defer r.metadataMu.RUnlock()
	if r.keysLoaded && r.keysFounding == config.Key {
		return r.keys, nil
	}
	return state.Keys, nil
}

// ForgetKeySetUnlessAt drops the memo when the ledger tip a caller has just
// read is not the tip the memo was resolved at.
//
// It exists for the one caller that outlives the ledger: `workbook serve` runs
// for hours, resolves the configuration on every request, and meets a
// teammate's `workbook key add` between two of them. The memo above is dropped
// where *this* process moves the ledger — a configuration write, and the
// configuration stage of a fetch — and a change made by another process moves
// nothing here, so a board that had served one task request went on
// classifying refs against the set it had memoized. The consequence was not a
// stale reading but a broken one: a task ID under the new key is not another
// project's ref, it is a task ref whose ID this handle calls invalid, so the
// poll and the page answered 500 and the board's own writes were refused.
//
// It drops and never installs, which is what makes it safe to call from a
// request. A caller hands over the head it observed, not the set it read: two
// requests racing a third's write could hand back a set the ledger is already
// past, and installing that would put a superseded answer where every ref
// listing reads it. Dropping is monotone — the next caller re-reads the tip —
// and a memo another path has already dropped is left alone.
//
// It asks Git nothing, which is what keeps it off the hot path. The head is one
// the caller already has from LoadVocabularyState, and a head that has not
// moved costs a mutex and a string comparison.
//
// An empty memo is dropped too, which changes nothing but keysGeneration. That
// is the half that keeps LoadVocabularyState's seeding safe for a request: a
// slower request that read an older tip before this caller saw a newer one
// must not install it afterwards, and the generation is how it learns not to.
// A board's requests find the memo loaded at the head they read, so this costs
// them nothing.
func (r *Repository) ForgetKeySetUnlessAt(head string) {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	if !r.keysLoaded || r.keysHead != head {
		r.forgetKeySetLocked()
	}
}

// forgetKeySet drops the memo after this process moved the configuration ledger
// or fetched a new one.
func (r *Repository) forgetKeySet() {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	r.forgetKeySetLocked()
}

// forgetKeySetLocked is forgetKeySet for a caller already holding the metadata
// lock, so that a write which also replaces another memo can do both in one
// critical section rather than leaving a window between them.
func (r *Repository) forgetKeySetLocked() {
	r.keys, r.keysFounding, r.keysLoaded = core.KeySet{}, "", false
	r.keysHead = ""
	r.keysGeneration++
	r.lastState, r.lastStateKnown = VocabularyState{}, false
}

// WriteConfigOperation records one batch of configuration changes as the
// ledger's next commit.
//
// The authoring gate runs first and against the current tip: ValidateConfigAuthoring
// is where arity and the size ceilings are refused, because this is the moment
// a person can still choose differently. The same operations arriving from a
// peer fold without that gate, which is the whole asymmetry the configuration
// fold is built around.
//
// A project with no ledger grows one here, lazily. The first write puts down a
// root commit whose pack is a config.genesis carrying core.LegacyVocabulary as
// data, and the author's operations as the commit after it. Writing the whole
// vocabulary into the root rather than saying "start from the defaults" is what
// makes the ledger version independent: the built-in defaults change between
// releases, and a v0.9 clone folding a v0.5 ledger has to reproduce the v0.5
// project.
//
// Two clones can seed concurrently. Fetching before mutating settles the common
// case, because the second clone sees the first's root and appends to it, and
// this function settles the local race by creating the ref rather than updating
// it: the loser re-reads and replays onto the winner. What neither settles is
// two clones that seeded while offline, which produces two unrelated histories
// rather than a conflict inside one; reconciliation resolves that by adopting
// origin's root.
func (r *Repository) WriteConfigOperation(
	ctx context.Context,
	config core.ProjectConfig,
	ids core.IDSource,
	operations []core.ConfigOperation,
	reason string,
) (ConfigWriteResult, error) {
	return r.writeConfigOperation(ctx, config, ids, operations, reason, nil)
}

// WriteConfigOperationOnto records the same batch, and only onto the ledger tip
// the caller names.
//
// It is for the caller whose change was composed against a vocabulary somebody
// was looking at, rather than against whatever this clone holds at the moment
// the write runs — the board's status panel, where the two are seconds apart and
// a teammate can land a change in between. Applying the batch to a tip that
// moved is not "recording it against current state": a rename authored against
// one set of statuses, replayed onto another, answers a question nobody asked
// and tells neither author about it.
//
// The expectation is enforced at the ref transaction rather than beside it. The
// tip this checks is the same value handed to the compare-and-swap below, so a
// write that lands between the check and the swap loses the swap, and both
// outcomes reach the caller as the same stale write. An expectation of no ledger
// at all — the empty string, which is what a project that has never recorded a
// status change reports — is settled by the creation, which fails if the ref
// exists by then.
//
// expectedHead names a tip; "" names a project with no ledger.
func (r *Repository) WriteConfigOperationOnto(
	ctx context.Context,
	config core.ProjectConfig,
	ids core.IDSource,
	operations []core.ConfigOperation,
	reason string,
	expectedHead string,
) (ConfigWriteResult, error) {
	return r.writeConfigOperation(ctx, config, ids, operations, reason, &expectedHead)
}

// writeConfigOperation is both writes. expected is nil for a caller that means
// "onto whatever this clone holds", which is every command: a verb reads the
// vocabulary, authors against it, and writes in one uninterrupted sequence, so
// there is no window for it to name a tip about.
func (r *Repository) writeConfigOperation(
	ctx context.Context,
	config core.ProjectConfig,
	ids core.IDSource,
	operations []core.ConfigOperation,
	reason string,
	expected *string,
) (ConfigWriteResult, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return ConfigWriteResult{}, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return ConfigWriteResult{}, err
	}
	if ids == nil {
		return ConfigWriteResult{}, core.Errorf(core.CategoryOperational, "configuration ID source is required")
	}
	if len(operations) == 0 {
		return ConfigWriteResult{}, core.Errorf(core.CategoryValidation,
			"a configuration write must carry at least one operation")
	}
	if len(operations) > core.MaxConfigOperationsPerPack {
		return ConfigWriteResult{}, core.Errorf(core.CategoryValidation,
			"a configuration write carries %d operations and must not exceed %d; split it into several commands",
			len(operations), core.MaxConfigOperationsPerPack)
	}
	authored, err := authoredConfigOperations(ids, operations)
	if err != nil {
		return ConfigWriteResult{}, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = configUpdateSubject
	}
	actor, err := r.Actor(ctx)
	if err != nil {
		return ConfigWriteResult{}, err
	}

	tip, found, err := r.readConfigRef(ctx, config, configRef)
	if err != nil {
		return ConfigWriteResult{}, err
	}
	// Read here and compared here, because this is the value the append's
	// compare-and-swap is about to be given: a check made against any other read
	// would leave a window this one does not have.
	if expected != nil {
		current := ""
		if found {
			current = tip.Head
		}
		if current != *expected {
			return ConfigWriteResult{}, supersededConfigLedger(*expected, current)
		}
	}
	if !found {
		result, seeded, err := r.seedConfigLedger(ctx, config, ids, authored, actor, reason)
		if err != nil {
			return ConfigWriteResult{}, err
		}
		if seeded {
			return result, nil
		}
		// Another process in this repository seeded the ledger between the read
		// and the create. Its root is the project's root now, so this write
		// becomes an ordinary append onto it and the operations keep the IDs
		// they were already given.
		tip, found, err = r.readConfigRef(ctx, config, configRef)
		if err != nil {
			return ConfigWriteResult{}, err
		}
		if !found {
			return ConfigWriteResult{}, core.Errorf(core.CategoryStaleWrite,
				"%s was created and removed during this write; rerun the command", configRef)
		}
		// A caller that named a tip named no ledger at all, and there is one
		// now. Appending would record its change onto a root it never saw.
		if expected != nil {
			return ConfigWriteResult{}, supersededConfigLedger(*expected, tip.Head)
		}
	}
	return r.appendConfigOperation(ctx, config, tip, ids, authored, actor, reason)
}

// supersededConfigLedger refuses a write whose caller named a tip that is no
// longer the ledger's.
//
// It states both tips, because the caller is a surface with a reader behind it:
// what they composed against, and what the project holds now. A project with no
// ledger is named as such rather than as an empty string, which would read as a
// missing value rather than as the ordinary state of a project nobody has
// configured.
func supersededConfigLedger(expected, current string) error {
	return core.Errorf(core.CategoryStaleWrite,
		"this change was composed against %s and the configuration ledger is at %s; nothing was recorded",
		describeConfigTip(expected), describeConfigTip(current))
}

func describeConfigTip(head string) string {
	if head == "" {
		return "no configuration ledger"
	}
	return head
}

// authoredConfigOperations copies the caller's operations and mints an ID for
// every one that has none.
//
// Supplied IDs are kept rather than replaced, because an operation ID is the
// identity of one recorded intent: a caller retrying the same authored change
// after a lost race must produce the same IDs, so the retry is one operation
// delivered twice rather than two operations.
//
// A config.genesis is refused here. The root is bookkeeping the ledger writes
// for itself, and a caller that could author one could give a project a second
// root.
func authoredConfigOperations(ids core.IDSource, operations []core.ConfigOperation) ([]core.ConfigOperation, error) {
	authored := make([]core.ConfigOperation, len(operations))
	for index, operation := range operations {
		if operation.Type == core.ConfigGenesis {
			return nil, core.Errorf(core.CategoryValidation,
				"config.genesis is written by the configuration ledger itself and cannot be authored")
		}
		if operation.ID == "" {
			id, err := ids.New()
			if err != nil {
				return nil, core.Wrap(core.CategoryOperational, "cannot generate configuration operation ID", err)
			}
			operation.ID = id
		}
		authored[index] = operation
	}
	return authored, nil
}

// seedConfigLedger writes the genesis root and the author's first pack as two
// commits, then claims the ref with one creation.
//
// Both commits are written before any ref moves, so an interrupted seed leaves
// unreferenced objects rather than a ledger holding a root nobody asked for.
// The creation is the compare-and-swap: Git's create verb fails if the ref
// exists at all, so a lost race is discovered rather than overwritten, and the
// second result reports it so the caller can replay onto the winner.
func (r *Repository) seedConfigLedger(
	ctx context.Context,
	config core.ProjectConfig,
	ids core.IDSource,
	operations []core.ConfigOperation,
	actor string,
	reason string,
) (ConfigWriteResult, bool, error) {
	generation, err := ids.New()
	if err != nil {
		return ConfigWriteResult{}, false, core.Wrap(core.CategoryOperational,
			"cannot generate configuration history generation", err)
	}
	// The root records core.LegacyVocabulary, not the vocabulary this build
	// mints a project with. This function runs for a project that already
	// existed without a ledger, and what such a project is using is a fact about
	// it rather than a decision this release gets to make; `workbook setup`
	// seeds the minting default only when it mints the project itself.
	//
	// Priorities get the same reasoning in their own voice: unlike statuses,
	// there is no legacy priority set to diverge from the built-in one — every
	// project, ledger or not, has always used today's built-in three (see
	// core.BuiltInPriorityVocabulary's comment) — so recording
	// core.BuiltInPriorityVocabulary() here is not this release choosing a
	// vocabulary for the project, it is writing down the fact that was already
	// true of it.
	genesisState, genesisHead, err := r.writeConfigGenesis(
		ctx, config, ids, generation, actor, core.LegacyVocabulary(), core.BuiltInPriorityVocabulary())
	if err != nil {
		return ConfigWriteResult{}, false, err
	}

	// The genesis above carries statuses and priorities and deliberately not
	// keys, so this write is the project's first key change if it touches keys
	// at all — and the backfill has to run here too, against the genesis this
	// function just wrote rather than against a tip somebody else recorded.
	authored := len(operations)
	operations, err = backfilledConfigOperations(&genesisState, config, ids, operations)
	if err != nil {
		return ConfigWriteResult{}, false, err
	}
	if err := checkBackfilledPackBudget(operations, authored); err != nil {
		return ConfigWriteResult{}, false, err
	}

	pack, err := core.NewConfigOperationPack(config.ProjectID, generation, actor, 2, r.configWallTime(), operations)
	if err != nil {
		return ConfigWriteResult{}, false, err
	}
	if err := core.ValidateConfigAuthoring(&genesisState, pack); err != nil {
		return ConfigWriteResult{}, false, err
	}
	state, err := core.ApplyConfig(&genesisState, pack)
	if err != nil {
		return ConfigWriteResult{}, false, err
	}
	head, err := r.writeConfigObjects(ctx, genesisHead, pack, state, reason, "")
	if err != nil {
		return ConfigWriteResult{}, false, err
	}
	if err := r.createRefWithReason(ctx, configRef, head, configRefLogReason); err != nil {
		if _, exists, readErr := r.readConfigRef(ctx, config, configRef); readErr != nil {
			return ConfigWriteResult{}, false, readErr
		} else if !exists {
			return ConfigWriteResult{}, false, core.Wrap(core.CategoryOperational,
				"cannot create the Workbook configuration ledger", err)
		}
		return ConfigWriteResult{}, false, nil
	}
	r.replaceVocabulary(state.Vocabulary(), head)
	return ConfigWriteResult{Head: head, Seeded: true, State: state}, true, nil
}

// writeConfigGenesis durably records a ledger's root commit without touching
// any ref, and returns the checkpoint it produced.
//
// Writing the whole vocabulary into the root rather than saying "start from the
// defaults" is what makes the ledger version independent: the built-in defaults
// change between releases — `blocked` left them once dependencies said what a
// task waits on — and a later clone folding this root has to reproduce this
// project rather than its own build's idea of a new one. Priorities are
// recorded the same way and for the same reason, now that both callers below
// have a vocabulary to hand it.
//
// Recording priorities here does mark every genesis this build writes as
// minReader 3 (ConfigPackMinReader fires on the section's presence, not on
// its content), so an older clone of a project this build creates cannot
// touch its configuration until it upgrades. That is accepted, not
// incidental: README.md:114 states the project's synchronization design —
// "A team can require synchronization by committing a tracked project
// policy that outranks personal preferences" — and consistency with how
// statuses are already recorded was chosen over sparing un-upgraded clones.
func (r *Repository) writeConfigGenesis(
	ctx context.Context,
	config core.ProjectConfig,
	ids core.IDSource,
	generation string,
	actor string,
	vocabulary core.Vocabulary,
	priorities core.PriorityVocabulary,
) (core.ConfigStateDocument, string, error) {
	genesisID, err := ids.New()
	if err != nil {
		return core.ConfigStateDocument{}, "", core.Wrap(core.CategoryOperational,
			"cannot generate configuration operation ID", err)
	}
	priorityDocument := priorities.Document()
	pack, err := core.NewConfigOperationPack(config.ProjectID, generation, actor, 1, r.configWallTime(),
		[]core.ConfigOperation{{
			ID:   genesisID,
			Type: core.ConfigGenesis,
			Config: &core.ConfigData{
				Vocabulary: vocabulary.Document(),
				Priorities: &priorityDocument,
			},
		}})
	if err != nil {
		return core.ConfigStateDocument{}, "", err
	}
	state, err := core.ApplyConfig(nil, pack)
	if err != nil {
		return core.ConfigStateDocument{}, "", err
	}
	head, err := r.writeConfigObjects(ctx, "", pack, state, configGenesisSubject, "")
	if err != nil {
		return core.ConfigStateDocument{}, "", err
	}
	return state, head, nil
}

// MintConfigLedger records this build's default statuses as a brand-new
// project's configuration genesis, and reports whether it wrote one.
//
// It is the one caller of core.DefaultVocabulary that durably records it, and
// the reason the accessor is separate from core.LegacyVocabulary. A project
// minted today gets the statuses this release ships; a project that already
// existed keeps the six it was using until somebody removes one, because a
// build that dropped a column out from under a running board would be
// destroying data nobody asked it to touch.
//
// A ledger that already exists is left alone and reported as not seeded, which
// covers both the clone that fetched one and the concurrent process that won
// the creation race — the same compare-and-swap the lazy seed relies on.
func (r *Repository) MintConfigLedger(
	ctx context.Context,
	config core.ProjectConfig,
	ids core.IDSource,
) (bool, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return false, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return false, err
	}
	if ids == nil {
		return false, core.Errorf(core.CategoryOperational, "configuration ID source is required")
	}
	listing, err := r.listConfigRefs(ctx, configRef)
	if err != nil {
		return false, unreadableConfigLedger(err)
	}
	if _, found := listing.Heads[configRef]; found {
		return false, nil
	}
	actor, err := r.Actor(ctx)
	if err != nil {
		return false, err
	}
	generation, err := ids.New()
	if err != nil {
		return false, core.Wrap(core.CategoryOperational,
			"cannot generate configuration history generation", err)
	}
	state, head, err := r.writeConfigGenesis(
		ctx, config, ids, generation, actor, core.DefaultVocabulary(), core.BuiltInPriorityVocabulary())
	if err != nil {
		return false, err
	}
	if err := r.createRefWithReason(ctx, configRef, head, configRefLogReason); err != nil {
		if _, exists, readErr := r.readConfigRef(ctx, config, configRef); readErr != nil {
			return false, readErr
		} else if !exists {
			return false, core.Wrap(core.CategoryOperational,
				"cannot create the Workbook configuration ledger", err)
		}
		return false, nil
	}
	r.replaceVocabulary(state.Vocabulary(), head)
	return true, nil
}

// appendConfigOperation records one pack on top of an observed tip.
func (r *Repository) appendConfigOperation(
	ctx context.Context,
	config core.ProjectConfig,
	tip configRecord,
	ids core.IDSource,
	operations []core.ConfigOperation,
	actor string,
	reason string,
) (ConfigWriteResult, error) {
	authored := len(operations)
	operations, err := backfilledConfigOperations(&tip.State, config, ids, operations)
	if err != nil {
		return ConfigWriteResult{}, err
	}
	if err := checkBackfilledPackBudget(operations, authored); err != nil {
		return ConfigWriteResult{}, err
	}
	pack, err := core.NewConfigOperationPack(
		tip.State.ProjectID,
		tip.State.History.Generation,
		actor,
		tip.State.LogicalClock+1,
		r.configWallTime(),
		operations,
	)
	if err != nil {
		return ConfigWriteResult{}, err
	}
	if err := core.ValidateConfigAuthoring(&tip.State, pack); err != nil {
		return ConfigWriteResult{}, err
	}
	state, err := core.ApplyConfig(&tip.State, pack)
	if err != nil {
		return ConfigWriteResult{}, err
	}
	head, err := r.writeConfigObjects(ctx, tip.Head, pack, state, reason, "")
	if err != nil {
		return ConfigWriteResult{}, err
	}
	// A successful configuration write is the one moment this clone is
	// certainly acting on the ledger and already moving its ref, so superseded
	// parked tips are retired in the same transaction. Reads and fetches leave
	// them alone, exactly as they do for a task's parked tips.
	pruned, err := r.prunableParkedConfigRefs(ctx)
	if err != nil {
		return ConfigWriteResult{}, err
	}
	if err := r.commitConfigRefUpdate(ctx, head, tip.Head, pruned, configRefLogReason); err != nil {
		return ConfigWriteResult{}, err
	}
	r.replaceVocabulary(state.Vocabulary(), head)
	return ConfigWriteResult{Head: head, State: state}, nil
}

// backfilledConfigOperations adds what a project's first change to a section
// has to record beside it, for the sections a genesis does not carry.
//
// Two sections need it, for two different reasons, and both are the same
// mechanism: one pack is one commit, so there is no folded state in which the
// caller's change exists without the facts it depends on.
func backfilledConfigOperations(
	state *core.ConfigStateDocument,
	config core.ProjectConfig,
	ids core.IDSource,
	operations []core.ConfigOperation,
) ([]core.ConfigOperation, error) {
	operations, err := prependBuiltInPriorities(state, ids, operations)
	if err != nil {
		return nil, err
	}
	return prependFoundingKey(state, config, ids, operations)
}

// checkBackfilledPackBudget re-asks the pack ceiling about what is actually
// going to be written.
//
// The write path already refused a batch over the ceiling, but it counted what
// the caller asked for, and the backfill has since added to it. The ceiling has
// to hold against what is actually written: the reader's budget check refuses
// an oversized pack, and a ledger is append-only, so a pack written past it is
// a configuration no clone can ever fold again — including the one that wrote
// it.
//
// The refusal names the backfill that pushed the pack over, composed from what
// was actually prepended, because "split it into several commands" is only
// actionable to a caller who knows the pack is bigger than the batch they
// wrote.
func checkBackfilledPackBudget(operations []core.ConfigOperation, authored int) error {
	if len(operations) <= core.MaxConfigOperationsPerPack {
		return nil
	}
	priorities := 0
	keys := false
	for _, operation := range operations[:len(operations)-authored] {
		switch {
		case operation.Type.TouchesPriorities():
			priorities++
		case operation.Type.TouchesKeys():
			keys = true
		}
	}
	// Each clause is a bare predicate, so one of them completes "and this
	// project's …" exactly as the single-backfill sentence always read, and two
	// of them join into one sentence about one project rather than two
	// sentences stapled together.
	var clauses []string
	if priorities > 0 {
		clauses = append(clauses, fmt.Sprintf("first priority change also records the %d built-in "+
			"priorities its existing tasks depend on", priorities))
	}
	if keys {
		clauses = append(clauses, "first key change also records the key its existing task IDs carry")
	}
	if len(clauses) == 0 {
		// No backfill fired, so the batch itself is over the ceiling — which
		// the write path refuses before it reaches here. Said plainly anyway,
		// because a message that promised a backfill nobody made would send the
		// caller looking for one.
		return core.Errorf(core.CategoryValidation,
			"a configuration write carries %d operations and must not exceed %d; split it into several commands",
			len(operations), core.MaxConfigOperationsPerPack)
	}
	return core.Errorf(core.CategoryValidation,
		"a configuration write carries %d operations and must not exceed %d: %d were authored, and this project's "+
			"%s; split it into several commands",
		len(operations), core.MaxConfigOperationsPerPack, authored, strings.Join(clauses, " and its "))
}

// prependFoundingKey records the project's founding key in the same pack as its
// first key change.
//
// Every task ID this project has ever minted carries that key, and the ledger
// does not record it: it lives in the identity ref, and the fold reads an absent
// key section as "the founding key alone". The moment a pack writes the section,
// that substitution stops — every later reader reads only what has been folded —
// so a pack that recorded `key.add NEW` alone would tell the next reader that
// NEW is this project's only key, and every existing task would become another
// project's ref.
//
// It is also what makes the order and the reverse commands well defined: the
// founding key is the first entry, so `workbook key list` reads in add order
// from the beginning of the project rather than from the day somebody added a
// second key.
//
// Any key operation triggers it, not only key.add. A key.current or key.retire
// authored against an unrecorded section names a key the fold cannot see, so it
// would fold to nothing at all; prepending the founding key is what makes the
// rule one sentence — a project's first key change records the key its existing
// task IDs carry — rather than three cases a later operation could be added
// outside of.
func prependFoundingKey(
	state *core.ConfigStateDocument,
	config core.ProjectConfig,
	ids core.IDSource,
	operations []core.ConfigOperation,
) ([]core.ConfigOperation, error) {
	if state != nil && state.Config.Keys != nil {
		return operations, nil
	}
	if !operationsTouchKeys(operations) {
		return operations, nil
	}
	id, err := ids.New()
	if err != nil {
		return nil, core.Wrap(core.CategoryOperational, "cannot generate configuration operation ID", err)
	}
	return append([]core.ConfigOperation{{
		ID:   id,
		Type: core.ConfigKeyAdd,
		Key:  config.Key,
	}}, operations...), nil
}

// operationsTouchKeys reports whether any operation in the batch belongs to the
// key section. Which types those are is ConfigOperationType.TouchesKeys's to
// say, for the reason operationsTouchPriorities defers to TouchesPriorities.
func operationsTouchKeys(operations []core.ConfigOperation) bool {
	for _, operation := range operations {
		if operation.Type.TouchesKeys() {
			return true
		}
	}
	return false
}

// prependBuiltInPriorities backfills the built-in three into the same pack as
// a project's first priority change, for the one case seedConfigLedger and
// MintConfigLedger cannot reach: a ledger whose genesis was written before
// this build existed, and so carries no priorities section at all.
//
// That project's tasks have always been high, medium, or low — every one of
// them was filed under the built-in three before anything here could ask
// otherwise — and the genesis that could have said so is immutable now. The
// first priority.* operation authored against it is the last moment the
// ledger can still be told what those tasks already depend on: once this
// pack folds, the section is no longer nil, and every later reader stops
// substituting the built-ins and starts reading only what has been folded —
// so a pack that recorded the caller's change without also recording the
// three would leave every task still on high, medium, or low unresolvable by
// the very next read. Writing both in one pack is what makes that outcome
// unreachable rather than merely unlikely: one pack is one commit, so there
// is no folded state in which the caller's change exists without the
// priorities it depends on.
//
// backfilledConfigOperations asks it on the seed path too, where it never
// fires: a genesis this build writes carries priorities, so the guard below
// short-circuits. It is asked anyway because the sections must not each have
// their own idea of where a backfill is due — see prependFoundingKey, whose
// answer on that same path is the opposite one.
func prependBuiltInPriorities(
	state *core.ConfigStateDocument,
	ids core.IDSource,
	operations []core.ConfigOperation,
) ([]core.ConfigOperation, error) {
	if state != nil && state.Config.Priorities != nil {
		return operations, nil
	}
	if !operationsTouchPriorities(operations) {
		return operations, nil
	}
	definitions := core.BuiltInPriorityVocabulary().Definitions()
	backfilled := make([]core.ConfigOperation, 0, len(definitions)+len(operations))
	for _, definition := range definitions {
		id, err := ids.New()
		if err != nil {
			return nil, core.Wrap(core.CategoryOperational, "cannot generate configuration operation ID", err)
		}
		backfilled = append(backfilled, core.ConfigOperation{
			ID:           id,
			Type:         core.ConfigPriorityAdd,
			PriorityName: definition.Priority,
			Label:        definition.Label,
			Rank:         definition.Rank,
			PriorityTags: definition.Tags,
		})
	}
	return append(backfilled, operations...), nil
}

// operationsTouchPriorities reports whether any operation in the batch belongs
// to the priority section. The trigger is deliberately this narrow: a status
// or display change reaching a ledger that predates priorities must come out
// with no priorities section at all, so only a priority.* operation may cause
// one to be written.
//
// Which types those are is ConfigOperationType.TouchesPriorities's to say,
// not this package's — it is the same question the fold asks when routing an
// operation to a section, and the two answers have to be identical. See that
// method's comment for what a divergence would cost.
func operationsTouchPriorities(operations []core.ConfigOperation) bool {
	for _, operation := range operations {
		if operation.Type.TouchesPriorities() {
			return true
		}
	}
	return false
}

// configWallTime stamps a pack's display timestamp. Wall time is attribution
// only — the logical clock and the commit graph carry every causal claim — so
// this reads the process clock unless the repository was opened with one of
// its own.
func (r *Repository) configWallTime() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// writeConfigObjects durably records one configuration pack and its checkpoint
// without touching any ref.
//
// The tree is the task tree's shape, operation.json beside state.json, and that
// is deliberate rather than incidental: a configuration commit is the same kind
// of object as a task commit — an immutable operation and the checkpoint it
// produced — so it is read by the same tree parser and bounded by the same
// per-object ceiling.
func (r *Repository) writeConfigObjects(
	ctx context.Context,
	parentHead string,
	pack core.ConfigOperationPack,
	state core.ConfigStateDocument,
	reason string,
	replayOf string,
) (string, error) {
	packBytes, err := core.EncodeDocument(pack)
	if err != nil {
		return "", err
	}
	stateBytes, err := core.EncodeDocument(state)
	if err != nil {
		return "", err
	}
	operationBlob, err := r.writeBlob(ctx, packBytes)
	if err != nil {
		return "", err
	}
	stateBlob, err := r.writeBlob(ctx, stateBytes)
	if err != nil {
		return "", err
	}
	// A schema.put's document rides in the tree of the commit that saves it,
	// so a first write and a replay both carry it, and fetching the ledger
	// brings every version.
	tree, err := r.writeTaskTree(ctx, operationBlob, stateBlob, relicSchemaTreeEntryList(pack)...)
	if err != nil {
		return "", err
	}
	return r.writeCommit(ctx, tree, parentHead, reason, pack.Actor.ID, replayOf)
}

// commitConfigRefUpdate compare-and-swaps the configuration ref and retires
// superseded parked refs in one transaction.
func (r *Repository) commitConfigRefUpdate(ctx context.Context, head, expected string, pruned []string, reason string) error {
	var input bytes.Buffer
	input.WriteString("start\noption no-deref\n")
	fmt.Fprintf(&input, "update %s %s %s\n", configRef, head, expected)
	for _, name := range pruned {
		fmt.Fprintf(&input, "delete %s\n", name)
	}
	input.WriteString("prepare\ncommit\n")
	if _, err := r.Git(ctx, input.Bytes(),
		"update-ref", "--no-deref", "--create-reflog", "-m", reason, "--stdin"); err != nil {
		if r.refValueDiffers(ctx, configRef, expected) {
			return core.Wrap(core.CategoryStaleWrite, "the configuration ledger changed concurrently", err)
		}
		return err
	}
	return nil
}

// configRefListing is one enumeration of the configuration refs: the tips that
// exist, and the names under origin's mirror this version does not read.
type configRefListing struct {
	Heads map[string]string
	// Ignored names refs the fetch mirrored from origin's configuration
	// namespace that are not the configuration ref. They are stated under the
	// name origin holds them at, because that is the name a person would have
	// to act on, and reporting one is never an instruction to delete it.
	Ignored []string
}

// listConfigRefs enumerates the named configuration refs in one Git process.
//
// Each name is also a prefix pattern, so the listing reports any ref created
// under one of them, and the two namespaces earn different verdicts for exactly
// the reason the identity refs do. The canonical ref is under this tool's
// exclusive control: a name beneath it means the local namespace was
// rearranged, and that is corruption. Origin's mirror is not — anyone with push
// access can create refs/workbook/config/x on a remote that has no ledger yet,
// Git's directory/file rule only forbids the two coexisting, and the fetch
// refspec mirrors it faithfully. Refusing to read past that would let one stray
// ref deny synchronization to every clone, permanently, with no way for the
// affected user to clear it. Such a name is skipped and reported instead.
func (r *Repository) listConfigRefs(ctx context.Context, refs ...string) (configRefListing, error) {
	contents, err := r.Git(ctx, nil, append([]string{"for-each-ref", "--format=" + taskRefFormat}, refs...)...)
	if err != nil {
		return configRefListing{}, err
	}
	return parseConfigRefRecords(refs, contents)
}

func parseConfigRefRecords(refs []string, contents []byte) (configRefListing, error) {
	listing := configRefListing{Heads: make(map[string]string, len(refs))}
	err := eachRefRecord(contents, "configuration ref", func(refName, objectID, symbolicTarget string) error {
		requested := ""
		for _, ref := range refs {
			if refName == ref {
				requested = ref
				break
			}
		}
		if requested == "" {
			if name, mirrored := mirroredConfigChild(refName); mirrored {
				listing.Ignored = append(listing.Ignored, name)
				return nil
			}
			return configRefChildError(configRefAncestorOf(refs, refName))
		}
		if symbolicTarget != "" {
			return core.Errorf(core.CategoryCorruptData, "configuration ref %q must not be symbolic", refName)
		}
		if _, duplicate := listing.Heads[requested]; duplicate {
			return core.Errorf(core.CategoryCorruptData, "configuration ref %q was returned more than once", refName)
		}
		listing.Heads[requested] = objectID
		return nil
	})
	if err != nil {
		return configRefListing{}, err
	}
	return listing, nil
}

// mirroredConfigChild recognizes a name some remote holds under its
// configuration ref, as a fetch mirrored it, and restates it under the ref the
// remote holds it at. The local mirror is rebuilt by every fetch, so naming it
// would name a ref the user cannot usefully remove.
func mirroredConfigChild(refName string) (string, bool) {
	if !strings.HasPrefix(refName, remoteTrackingRoot) {
		return "", false
	}
	_, tail, found := strings.Cut(strings.TrimPrefix(refName, remoteTrackingRoot), "/")
	if !found || !strings.HasPrefix(tail, "config/") {
		return "", false
	}
	return configRef + strings.TrimPrefix(tail, "config"), true
}

func configRefAncestorOf(refs []string, refName string) string {
	for _, ref := range refs {
		if strings.HasPrefix(refName, ref+"/") {
			return ref
		}
	}
	return refName
}

func configRefChildError(ref string) error {
	return core.Errorf(core.CategoryCorruptData,
		"%s must be one ref holding one ledger; Git's directory/file rule means nothing may be created under that name", ref)
}

// readConfigRef reads and structurally validates one configuration ref tip.
func (r *Repository) readConfigRef(ctx context.Context, config core.ProjectConfig, ref string) (configRecord, bool, error) {
	listing, err := r.listConfigRefs(ctx, ref)
	if err != nil {
		return configRecord{}, false, err
	}
	head, found := listing.Heads[ref]
	if !found {
		return configRecord{}, false, nil
	}
	record, err := r.readConfigRecordAt(ctx, config, ref, head)
	if err != nil {
		return configRecord{}, false, err
	}
	return record, true, nil
}

// readConfigRecordAt reads one already-observed configuration tip.
func (r *Repository) readConfigRecordAt(ctx context.Context, config core.ProjectConfig, ref, head string) (configRecord, error) {
	records, err := r.readConfigRecords(ctx, config, ref, []string{head})
	if err != nil {
		return configRecord{}, err
	}
	return records[0], nil
}

// readConfigRecords reads every named configuration commit through one batch
// process, so replaying a divergent ledger costs one Git process however many
// commits it has to fold.
//
// Reads go through the same batch reader every other object read uses, so
// MaxObjectBytes bounds them: a hand-built commit pushed by a collaborator
// cannot make a clone that fetches it allocate without limit.
func (r *Repository) readConfigRecords(
	ctx context.Context,
	config core.ProjectConfig,
	ref string,
	heads []string,
) ([]configRecord, error) {
	records := make([]configRecord, len(heads))
	if len(heads) == 0 {
		return records, nil
	}
	widths := make([]int, len(heads))
	for index, head := range heads {
		if err := r.rememberGitObjectID(head); err != nil {
			return nil, core.Wrap(core.CategoryCorruptData, "Git returned an invalid configuration ref object ID", err)
		}
		decoded, err := decodeObjectID(head)
		if err != nil {
			return nil, core.Wrap(core.CategoryCorruptData, "Git returned an invalid configuration ref object ID", err)
		}
		widths[index] = len(decoded)
	}

	batch, err := r.startObjectBatch(ctx, func(writer io.Writer) error {
		for _, head := range heads {
			if _, err := fmt.Fprintf(writer, "%s\n%s^{tree}\n%s:%s\n%s:%s\n",
				head, head, head, configOperationPath, head, configStatePath); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer batch.Close()

	for index, head := range heads {
		objects, err := readBatchObjects(batch.Reader())
		if err != nil {
			return nil, batch.ReadFailure("cannot read Workbook configuration objects from Git batch", err)
		}
		record, err := validateConfigObjects(objects, config, ref, head, widths[index])
		if err != nil {
			return nil, err
		}
		records[index] = record
	}
	if err := batch.Finish(); err != nil {
		return nil, err
	}
	return records, nil
}

// validateConfigObjects enforces the shape of one configuration commit: a tree
// holding exactly the operation and the checkpoint, canonical bytes for both, a
// topology that matches what the pack claims to be, and a root whose checkpoint
// recomputes.
//
// A non-root commit's checkpoint is not recomputed here, exactly as a task
// tip's is not: recomputing needs the parent, which needs the whole chain, and
// paying for that on every read would make opening a repository cost the
// project's history. `workbook validate` folds the chain and compares every
// checkpoint; this read checks what one object can answer for.
func validateConfigObjects(
	objects [4]batchObject,
	config core.ProjectConfig,
	ref, head string,
	objectIDBytes int,
) (configRecord, error) {
	commit, tree, operationBlob, stateBlob := objects[0], objects[1], objects[2], objects[3]
	for _, object := range objects {
		if object.refused != nil {
			return configRecord{}, object.refused
		}
		if object.missing {
			return configRecord{}, core.Errorf(core.CategoryCorruptData,
				"requested Workbook configuration object %q is missing", object.objectID)
		}
	}
	if commit.objectID != head || commit.kind != "commit" {
		return configRecord{}, core.Errorf(core.CategoryCorruptData, "%s does not point directly to a commit", ref)
	}
	if tree.kind != "tree" {
		return configRecord{}, core.Errorf(core.CategoryCorruptData, "the Workbook configuration commit does not point to a tree")
	}
	if operationBlob.kind != "blob" || stateBlob.kind != "blob" {
		return configRecord{}, core.Errorf(core.CategoryCorruptData, "the Workbook configuration documents are not blobs")
	}
	commitTree, err := commitTreeObjectID(commit.contents, "the Workbook configuration commit")
	if err != nil {
		return configRecord{}, err
	}
	if tree.objectID != commitTree {
		return configRecord{}, core.Errorf(core.CategoryCorruptData,
			"the Workbook configuration commit tree does not match its batch object")
	}
	entries, err := parseRawWorkbookTree(tree.contents, objectIDBytes, "the Workbook configuration tree")
	if err != nil {
		return configRecord{}, err
	}
	if entries.objectID(configOperationPath) != operationBlob.objectID ||
		entries.objectID(configStatePath) != stateBlob.objectID {
		return configRecord{}, core.Errorf(core.CategoryCorruptData,
			"the Workbook configuration tree entries do not match their batch objects")
	}

	pack, err := decodeCanonicalConfigOperation(operationBlob.contents)
	if err != nil {
		return configRecord{}, err
	}
	// The ledger's tree shape is judged after the pack, and only for a pack this
	// build can fold, for the reason validateTaskTreeEntryNames records: a
	// generation this build does not have may write entries it has no name for,
	// and the marker exists so that such a commit reads as newer rather than as
	// broken.
	if !pack.RequiresNewerReader() {
		if err := validateConfigTreeEntries(entries, pack); err != nil {
			return configRecord{}, err
		}
	}
	if err := validateConfigPackBudget(pack); err != nil {
		return configRecord{}, err
	}
	state, err := decodeCanonicalConfigState(stateBlob.contents)
	if err != nil {
		return configRecord{}, err
	}
	if err := validateConfigTipIdentity(config, pack, state); err != nil {
		return configRecord{}, err
	}
	parents, err := commitParentCount(commit.contents, "the Workbook configuration commit")
	if err != nil {
		return configRecord{}, err
	}
	// A ledger tip this build cannot fold gets the one topology check that holds
	// across every generation — a configuration commit is a chain, never a
	// merge — and none of the shape checks that read the pack's operations.
	if pack.RequiresNewerReader() {
		if parents > 1 {
			return configRecord{}, core.Errorf(core.CategoryCorruptData,
				"the Workbook configuration tip must not be a merge commit")
		}
		return configRecord{Head: head, Operation: pack, State: state}, nil
	}
	if isConfigGenesisPack(pack) {
		if parents != 0 {
			return configRecord{}, core.Errorf(core.CategoryCorruptData,
				"the Workbook configuration genesis commit must have no parents")
		}
		if err := core.ValidateConfigCheckpoint(nil, pack, state); err != nil {
			return configRecord{}, err
		}
	} else if parents != 1 {
		return configRecord{}, core.Errorf(core.CategoryCorruptData,
			"an ordinary Workbook configuration commit must have exactly one parent")
	}
	return configRecord{Head: head, Operation: pack, State: state}, nil
}

// isConfigGenesisPack reports the one pack shape that may root a ledger.
func isConfigGenesisPack(pack core.ConfigOperationPack) bool {
	return pack.LogicalClock == 1 && len(pack.Operations) == 1 && pack.Operations[0].Type == core.ConfigGenesis
}

// validateConfigPackBudget refuses to fold a pack larger than this process is
// willing to spend on somebody else's history.
//
// The category is deliberately operational and never CategoryCorruptData. The
// pack is well formed, it already folded on the clone that wrote it, and the
// same command with a raised bound folds it here — so this is a statement about
// this process, not a verdict on the data. Saying otherwise would tell a whole
// team their configuration history is broken because one of them scripted a
// large change, and would strand a project that append-only storage gives no
// way to repair.
func validateConfigPackBudget(pack core.ConfigOperationPack) error {
	if len(pack.Operations) > core.MaxConfigOperationsPerPack {
		return core.Errorf(core.CategoryOperational,
			"a configuration pack carries %d operations, over this clone's fold budget of %d "+
				"(MaxConfigOperationsPerPack); the ledger is unchanged, and raising the bound is the only thing that reads it",
			len(pack.Operations), core.MaxConfigOperationsPerPack)
	}
	return nil
}

func validateConfigTipIdentity(config core.ProjectConfig, pack core.ConfigOperationPack, state core.ConfigStateDocument) error {
	if pack.ProjectID != config.ProjectID || state.ProjectID != config.ProjectID {
		return core.Errorf(core.CategoryCorruptData, "the Workbook configuration documents do not match the configured project")
	}
	if pack.HistoryGeneration != state.History.Generation {
		return core.Errorf(core.CategoryCorruptData, "configuration operation and state history generations do not match")
	}
	if pack.LogicalClock != state.LogicalClock {
		return core.Errorf(core.CategoryCorruptData, "configuration operation and state logical clocks do not match")
	}
	return nil
}

func decodeCanonicalConfigOperation(contents []byte) (core.ConfigOperationPack, error) {
	pack, err := core.DecodeConfigOperationPack(contents)
	if err != nil {
		return core.ConfigOperationPack{}, err
	}
	// A pack that declared a newer writer-format generation cannot be proved
	// canonical here: this build decoded only the members it knows, so
	// re-encoding it would never reproduce the file. Demanding the proof would
	// report the ledger as corrupt, which is the answer the marker exists to
	// replace.
	if pack.RequiresNewerReader() {
		return pack, nil
	}
	canonical, err := core.EncodeDocument(pack)
	if err != nil {
		return core.ConfigOperationPack{}, core.Wrap(core.CategoryCorruptData, "cannot canonicalize the configuration operation", err)
	}
	if !bytes.Equal(contents, canonical) {
		return core.ConfigOperationPack{}, core.Errorf(core.CategoryCorruptData, "the configuration operation is not canonical")
	}
	return pack, nil
}

func decodeCanonicalConfigState(contents []byte) (core.ConfigStateDocument, error) {
	state, err := core.DecodeConfigStateDocument(contents)
	if err != nil {
		return core.ConfigStateDocument{}, err
	}
	if state.RequiresNewerReader() {
		return state, nil
	}
	canonical, err := core.EncodeDocument(state)
	if err != nil {
		return core.ConfigStateDocument{}, core.Wrap(core.CategoryCorruptData, "cannot canonicalize the configuration checkpoint", err)
	}
	if !bytes.Equal(contents, canonical) {
		return core.ConfigStateDocument{}, core.Errorf(core.CategoryCorruptData, "the configuration checkpoint is not canonical")
	}
	return state, nil
}

// parkedConfigRef is one retained orphaned configuration tip.
type parkedConfigRef struct {
	index    int
	name     string
	objectID string
}

// validParkedConfigRefName reports whether a name is one this clone could have
// constructed. The ref-update transaction checks it because a malformed name
// reaching Git would create the wrong ref.
func validParkedConfigRefName(name string) bool {
	suffix, found := strings.CutPrefix(name, parkedConfigRefPrefix)
	if !found {
		return false
	}
	index, err := strconv.Atoi(suffix)
	return err == nil && index >= 0 && strconv.Itoa(index) == suffix
}

// listParkedConfigRefs enumerates the configuration parking namespace.
//
// It is a separate lister from listParkedRefs rather than a parameterization of
// it, and that is the point: that one splits every name into a task ID and an
// index and skips whatever does not parse, so it would skip every configuration
// entry silently and forever. Entries here that do not name an index are
// ignored for the same reason task parks ignore theirs — these refs are
// disposable local bookkeeping, and a stray hand-written ref must not be able
// to stop synchronization.
func (r *Repository) listParkedConfigRefs(ctx context.Context) ([]parkedConfigRef, error) {
	contents, err := r.Git(ctx, nil, "for-each-ref", "--format=%(refname)%00%(objectname)", parkedConfigRefPrefix)
	if err != nil {
		return nil, err
	}
	if len(contents) == 0 {
		return nil, nil
	}
	if contents[len(contents)-1] != '\n' {
		return nil, core.Errorf(core.CategoryCorruptData, "Git returned an unterminated ref record")
	}
	refs := make([]parkedConfigRef, 0, bytes.Count(contents, []byte{'\n'}))
	for _, line := range bytes.Split(contents[:len(contents)-1], []byte{'\n'}) {
		name, objectID, split := strings.Cut(string(line), "\x00")
		if !split || objectID == "" {
			return nil, core.Errorf(core.CategoryCorruptData, "Git returned an invalid ref record")
		}
		if !strings.HasPrefix(name, parkedConfigRefPrefix) {
			return nil, core.Errorf(core.CategoryCorruptData, "Git returned a ref outside %q", parkedConfigRefPrefix)
		}
		suffix := strings.TrimPrefix(name, parkedConfigRefPrefix)
		index, err := strconv.Atoi(suffix)
		if err != nil || index < 0 || strconv.Itoa(index) != suffix {
			continue
		}
		refs = append(refs, parkedConfigRef{index: index, name: name, objectID: objectID})
	}
	return refs, nil
}

// nextParkedConfigRefIndex returns the index the next parked configuration tip
// should use, one greater than the highest already present.
func (r *Repository) nextParkedConfigRefIndex(ctx context.Context) (int, error) {
	refs, err := r.listParkedConfigRefs(ctx)
	if err != nil {
		return 0, err
	}
	next := 0
	for _, ref := range refs {
		if ref.index >= next {
			next = ref.index + 1
		}
	}
	return next, nil
}

// prunableParkedConfigRefs returns the parked configuration refs past the
// retention bound, oldest first.
func (r *Repository) prunableParkedConfigRefs(ctx context.Context) ([]string, error) {
	refs, err := r.listParkedConfigRefs(ctx)
	if err != nil {
		return nil, err
	}
	if len(refs) <= maxParkedConfigRefs {
		return nil, nil
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].index < refs[j].index })
	names := make([]string, 0, len(refs)-maxParkedConfigRefs)
	for _, ref := range refs[:len(refs)-maxParkedConfigRefs] {
		names = append(names, ref.name)
	}
	return names, nil
}

// PruneParkedConfigRefs retires orphaned configuration tips past the retention
// bound and reports how many refs it deleted.
//
// It stands alone for the same reason the task sweep does: pruning inside a
// write bounds retention only for a clone that keeps writing, and a clone that
// fetches and reconciles but never changes a status again would otherwise keep
// every tip its ledger ever orphaned. The synchronization watcher calls it on
// every tick, beside the task sweep, which is what makes the bound a bound
// rather than a comment.
func (r *Repository) PruneParkedConfigRefs(ctx context.Context) (int, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return 0, err
	}
	names, err := r.prunableParkedConfigRefs(ctx)
	if err != nil {
		return 0, err
	}
	if len(names) == 0 {
		return 0, nil
	}
	var input bytes.Buffer
	input.WriteString("start\noption no-deref\n")
	for _, name := range names {
		fmt.Fprintf(&input, "delete %s\n", name)
	}
	input.WriteString("prepare\ncommit\n")
	if _, err := r.Git(ctx, input.Bytes(), "update-ref", "--no-deref", "-m", configPruneReason, "--stdin"); err != nil {
		return 0, err
	}
	return len(names), nil
}

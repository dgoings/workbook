package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dgoings/workbook/internal/core"
)

// MoveTasksResult reports one run of `workbook move-tasks`.
type MoveTasksResult struct {
	// From is the remote the tasks were copied from and that is now marked.
	From core.TasksRemoteTarget `json:"from"`
	// To is the project's tasks remote, which now holds them.
	To core.TasksRemoteTarget `json:"to"`
	// Remote reports what this run did about the tasks remote in this
	// checkout: "added" from the settings, or "kept" as it was.
	Remote string `json:"remote"`
	// Marked is "marked" when this run marked the old place, and "already"
	// when an earlier run had.
	Marked string `json:"marked"`
	// Returned is present only for a move back to a place the tasks left
	// earlier: "returned" when this run recorded their return there, and
	// "already" when an earlier run had.
	Returned string `json:"returned,omitempty"`
	// Tasks is the number of task refs the old place holds.
	Tasks int `json:"tasks"`
	// Identical counts those the new place holds at exactly the same commit.
	// Carried counts the rest: the new place holds every one of their
	// operations, under other commits, because it was edited there after the
	// copy or because an edit published to the old place was carried onto
	// its history. Aside counts those whose operations the new place holds
	// except some kept set aside in this checkout (SetAside), which it lacks.
	// Every task ref is one of the three, or the run fails.
	Identical int `json:"identical"`
	Carried   int `json:"carried"`
	Aside     int `json:"aside"`
	// Relics is the number of relic refs the old place holds, and
	// RelicsIdentical and RelicsCarried count them as Identical and Carried
	// count tasks: at the same commit at the new place, or with every
	// operation held there under other commits or parked in this checkout.
	// RelicsAside counts, among the carried, those the new place holds only
	// with a change parked in this checkout added, as Aside counts tasks.
	// All four are absent when the old place holds no relic.
	Relics          int `json:"relics,omitempty"`
	RelicsIdentical int `json:"relicsIdentical,omitempty"`
	RelicsCarried   int `json:"relicsCarried,omitempty"`
	RelicsAside     int `json:"relicsAside,omitempty"`
	// Stragglers reports the operations this run found at the old place that
	// the new place lacked and carried across, and who made them. It is
	// absent when there were none.
	Stragglers *MoveStragglers `json:"stragglers,omitempty"`
	// SetAside names the tasks whose operations from the old place could not
	// be applied onto the new place's history because they conflict with it.
	// They are parked in this checkout for a person to look at and are not
	// tried again by a later run here.
	SetAside []MoveSetAside `json:"setAside,omitempty"`
	// Config says what became of the old place's configuration ledger:
	// "unchanged" when this checkout already held it, "carried" when this run
	// took it, and "not-carried" when it holds a change this checkout's own
	// ledger has diverged from, which a move does not combine.
	Config string `json:"config"`
	// Copy and Recopy are the two synchronizations with the new place, before
	// and after the old place was marked.
	Copy   SyncRunResult `json:"copy"`
	Recopy SyncRunResult `json:"recopy"`
	// Verified is set once the new place has been shown to hold every
	// operation the old place does, and this run set nothing aside. A run
	// that set edits aside, or found some set aside here, finishes without
	// it: Finished is set, SetAside names them, and Aside counts the tasks
	// the new place lacks them for.
	Verified bool `json:"verified"`
	// Finished is set once the run has done every step, whether or not it
	// set edits aside. A run that stops partway leaves it unset.
	Finished bool `json:"-"`
	// Replaced names the tasks whose older copy at the new place this run
	// replaced with the checkpoint they were compacted to, by a leased
	// non-fast-forward push, and Bundles the backups of those copies it wrote
	// first (tasksmove_backup.go). Both are absent when there were none.
	Replaced []string `json:"replaced,omitempty"`
	Bundles  []string `json:"bundles,omitempty"`
	// TaskWarnings is every description-merged warning of the run: those its
	// synchronizations with the new place reported, including those of a
	// synchronization a later one in the same step replaced in Copy or
	// Recopy, and one for each merge made while carrying the old place's
	// operations. Callers lift it to the result envelope, as for SyncResult.
	TaskWarnings []core.Warning `json:"-"`
	// RelicWarnings is every relic warning of the run, once each: those its
	// synchronizations with the new place reported, and those of its relic
	// stage reading the old place (moveReadSource) that still stand once the
	// tasks are copied, a relic-body-merged among them when it merged this
	// checkout's save onto the old place's. Callers lift it to the result
	// envelope beside TaskWarnings.
	RelicWarnings []core.Warning `json:"-"`
	// RelicConflicts is every relic conflict the run met, reading the old
	// place or synchronizing with the new one, including those of a
	// synchronization a later one replaced in Copy or Recopy: what its refusal
	// counts. Callers lift it to the result envelope as for a
	// synchronization's.
	RelicConflicts []core.RelicConflict `json:"-"`
	// readWarnings is what the relic stage reading the old place warned of,
	// kept until the run knows whether each still stands (standingReadWarnings).
	readWarnings []relicWarnedAt
}

// MoveStragglers is what one run carried by operation identity.
type MoveStragglers struct {
	Operations int      `json:"operations"`
	Tasks      []string `json:"tasks"`
	Actors     []string `json:"actors"`
}

// MoveSetAside is one task whose operations from the old place were set aside.
type MoveSetAside struct {
	TaskID     string   `json:"taskId"`
	Title      string   `json:"title"`
	Operations []string `json:"operations"`
	// ParkedRef holds the old place's history for the task, when this run
	// parked it. A task set aside by an earlier run has none here.
	ParkedRef string `json:"parkedRef,omitempty"`
}

// MoveTasksOptions are the choices a person makes for one move.
type MoveTasksOptions struct {
	// From names the remote the tasks are in now; origin when empty.
	From string
	// AllowBranches accepts a destination that holds branches.
	AllowBranches bool
	// NoBackup writes no bundle of the copies a move back replaces at the
	// destination, and Backup names where to write it, as for compact.
	NoBackup bool
	Backup   string
	// Flags are the flags as given, for the bundle's manifest, and RunID
	// and Now name and date it; a fresh ULID and the clock by default.
	Flags []string
	RunID string
	Now   func() time.Time
}

// switchRemote points this handle at name for the next synchronization and
// forgets everything it established about the remote it pointed at before:
// whether that remote agreed about the identity, and whether it was marked.
func (r *Repository) switchRemote(name string) {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	r.remoteOverride = name
	r.originIdentity = originIdentityUnknown
	r.originMoved = nil
	r.identityReport = nil
}

// MoveTasks copies this project's tasks from the remote options.From names
// (origin when empty) to the tasks remote its settings name, marks the old
// place so a checkout that has not picked up the settings is refused there,
// and proves that the new place holds every operation the old place does.
//
// Every step is safe to repeat, so an interrupted run is finished by running
// it again, and so is a run made at any later time:
//
//  1. read the old place into its tracking refs, and nothing else;
//  2. synchronize with the new place, carry onto this checkout's tasks every
//     operation the old place holds that they lack, and synchronize again,
//     which publishes them there;
//  3. mark the old place: one fast-forward of its refs/workbook/project;
//  4. and 5. read the old place again and carry what was published there
//     before the mark, or since;
//  6. for a place the tasks are coming back to, record their return there:
//     one fast-forward of its refs/workbook/project on top of its marker;
//  7. compare, task by task, the operation IDs the two places hold.
//
// A place the tasks come back to stays marked until step 6, and the place
// they leave is marked at step 3, so no stop between them leaves two places
// accepting a publish: in between each names the other, every checkout but
// this run is refused at both (movedLoopRefusal), and running this again from
// a clone whose settings name either place finishes a move to that place.
//
// Carrying is by operation identity. A task whose every operation this
// checkout holds is carried, whatever its commits; one the old place holds at
// a descendant of this checkout's tip is fast-forwarded, so its commits are
// the old place's own; and an operation this checkout lacks is applied once
// onto its history by the ordinary replay. A conflict stops that task's
// replay, parks the old place's history beside it, and is reported; a later
// run finds it parked and does not try it again.
//
// The mark cannot be made atomic with the edits that other checkouts publish:
// Git has no compare-and-swap across two refs. A checkout still on the old
// settings that publishes in the moment around the mark is told so by its own
// command (strandedPublication), and running this again carries the edit.
func (r *Repository) MoveTasks(ctx context.Context, config core.ProjectConfig, options MoveTasksOptions) (MoveTasksResult, error) {
	result, err := r.moveTasks(ctx, config, options)
	r.PackMovedRelicRefs(ctx)
	// The bundles a run wrote are reported however it ended: a person who
	// has to look for a replaced copy needs to know where it is.
	if backup := r.endMoveBackup(); backup != nil {
		result.Bundles = backup.bundles
		for taskID := range backup.replaced {
			result.Replaced = append(result.Replaced, taskID)
		}
		sort.Strings(result.Replaced)
	}
	return result, err
}

func (r *Repository) moveTasks(ctx context.Context, config core.ProjectConfig, options MoveTasksOptions) (MoveTasksResult, error) {
	if err := r.verifyIdentity(ctx); err != nil {
		return MoveTasksResult{}, err
	}
	tracked, exists, err := r.readConfig()
	if err != nil {
		return MoveTasksResult{}, err
	}
	noDestination := core.Errorf(core.CategoryValidation,
		"this project's settings name no tasks remote to move to; "+
			"run workbook config set tasks-remote <name> --url <address> first")
	if !exists {
		return MoveTasksResult{}, noDestination
	}
	to := tracked.TasksRemote
	if !to.Chosen() {
		// Settings that name no tasks remote share the tasks through origin,
		// which is somewhere to move them only when they left it earlier.
		to, err = r.originAsDestination(ctx)
		if err != nil {
			return MoveTasksResult{}, err
		}
		if to.Name == "" {
			return MoveTasksResult{}, noDestination
		}
	}
	setup, err := r.EnsureTasksRemote(ctx)
	if err != nil {
		return MoveTasksResult{}, err
	}
	remoteStatus := "kept"
	if setup != nil {
		remoteStatus = setup.Status
	}
	defer r.switchRemote("")
	defer r.setReturning("")
	r.moveSourceKeys = core.KeySet{}
	if err := r.beginMoveBackup(to.Name, options); err != nil {
		return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup, err)
	}

	// Both places are asked before anything is written, so a run without
	// access to one of them, or pointed at the wrong repository, stops having
	// changed nothing.
	r.switchRemote(to.Name)
	if _, err := r.ProbeTasksRemote(ctx); err != nil {
		return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup, err)
	}
	destination, _, err := r.remoteIdentityRecord(ctx, to.Name)
	if err != nil {
		return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup,
			wrapKeepingCategory("cannot read the project identity "+to.Name+" holds", err))
	}
	from := options.From
	if from == "" {
		from, err = r.defaultMoveSource(ctx, to.Name, destination.Departed)
		if err != nil {
			return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup, err)
		}
	}
	if err := core.ValidateTasksRemoteName(from); err != nil {
		return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup, core.Wrap(core.CategoryInvocation, "--from must name a Git remote", err))
	}
	if from == to.Name {
		return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup, core.Errorf(core.CategoryInvocation,
			"--from names %s, which is already this project's tasks remote", from))
	}
	if !r.hasGitRemote(ctx, from) {
		return MoveTasksResult{}, r.forgetAddedRemote(ctx, setup, core.Errorf(core.CategoryNotFound,
			"this checkout has no Git remote named %q to move the tasks from", from))
	}
	result := MoveTasksResult{
		From:   core.TasksRemoteTarget{Remote: from, URL: redactURLCredentials(r.gitRemoteURL(ctx, from))},
		To:     core.TasksRemoteTarget{Remote: to.Name, URL: to.URL},
		Remote: remoteStatus,
	}
	r.switchRemote(from)
	if _, err := r.ProbeTasksRemote(ctx); err != nil {
		return result, r.forgetAddedRemote(ctx, setup, err)
	}
	// A source already marked as moved somewhere else cannot be marked for
	// this move, so it is refused before anything is written anywhere.
	source, found, err := r.remoteIdentityRecord(ctx, from)
	if err != nil {
		return result, r.forgetAddedRemote(ctx, setup,
			wrapKeepingCategory("cannot read the project identity "+from+" holds", err))
	}
	if found && source.Moved != nil {
		if err := r.refuseMarkedElsewhere(ctx, from, *source.Moved, to); err != nil {
			return result, r.forgetAddedRemote(ctx, setup, err)
		}
	}
	returning := destination.Departed != nil
	if err := r.refuseUnfitDestination(ctx, from, to.Name, options.AllowBranches); err != nil {
		return result, r.forgetAddedRemote(ctx, setup, err)
	}
	if returning {
		// Until its return is recorded, the place the tasks are coming back to
		// is read as live by this run alone, so it can be brought up to date
		// while every other checkout is still refused there.
		r.setReturning(to.Name)
	}

	carried := newMoveCarry()
	if err := r.moveStep("read"); err != nil {
		return result, err
	}
	relicConflicts, err := r.moveReadSource(ctx, config, from, &result)
	if err != nil {
		return result, err
	}
	// Before the mark, carrying is the copy itself. Once the old place is
	// marked, whatever is carried from it reached it afterwards, or in the
	// moment around the mark, and is reported as such.
	carried.counting = r.observedMove() != nil
	if err := r.moveStep("copy"); err != nil {
		return result, err
	}
	result.Copy, err = r.moveCopy(ctx, config, from, to.Name, carried, &result)
	if err != nil {
		return result, err
	}

	if err := r.moveStep("mark"); err != nil {
		return result, err
	}
	r.switchRemote(from)
	marked, err := r.markTasksMoved(ctx, from, to)
	if err != nil {
		return result, err
	}
	result.Marked = marked

	if err := r.moveStep("reread"); err != nil {
		return result, err
	}
	reread, err := r.moveReadSource(ctx, config, from, &result)
	if err != nil {
		return result, err
	}
	relicConflicts = append(relicConflicts, reread...)
	carried.counting = true
	if err := r.moveStep("recopy"); err != nil {
		return result, err
	}
	result.Recopy, err = r.moveCopy(ctx, config, from, to.Name, carried, &result)
	if err != nil {
		return result, err
	}

	if err := r.standingReadWarnings(ctx, &result); err != nil {
		return result, err
	}

	if returning {
		// The return is recorded last, once the old place is marked and
		// everything published there before the mark is carried: until then
		// both places are marked, each naming the other, so every checkout
		// but this run is refused at both and nothing is published to either.
		// A run stopped in between is finished by running it again.
		if err := r.moveStep("return"); err != nil {
			return result, err
		}
		r.switchRemote(to.Name)
		result.Returned, err = r.markTasksReturned(ctx, to.Name, from)
		if err != nil {
			return result, err
		}
	}

	if err := r.moveStep("verify"); err != nil {
		return result, err
	}
	// Both are compared before either is reported, so one refusal names
	// every task and relic the new place lacks.
	shortfall := &moveShortfall{}
	if err := r.verifyMovedTasks(ctx, config, from, to.Name, &result, shortfall); err != nil {
		return result, err
	}
	if err := r.verifyMovedRelics(ctx, config, from, to.Name, &result, shortfall); err != nil {
		return result, err
	}
	if err := shortfall.refusal(from, to.Name); err != nil {
		return result, err
	}
	result.Finished = true
	result.Stragglers = carried.report()
	for _, item := range r.takeMoveSetAside() {
		result.SetAside = append(result.SetAside, MoveSetAside{
			TaskID: item.taskID, Title: item.title, Operations: item.operations, ParkedRef: item.parkedRef,
		})
		if item.conflict != nil {
			carried.conflicts = append(carried.conflicts, moveConflict{
				conflict: *item.conflict, title: item.title, parkedRef: item.parkedRef, madeAtDestination: true,
			})
		}
	}
	// A relic whose local changes could not be replayed, onto the old place's
	// history or the new place's, had its local tip parked in this checkout.
	// The run reports them as a sync does, so a person looks at them before
	// --clean-up runs. A run that also set task edits aside names them in
	// that refusal too. Those of the synchronizations were collected as each
	// ran (syncDestination); the read steps' go before them.
	relicConflicts = append(relicConflicts, result.RelicConflicts...)
	result.RelicConflicts = relicConflicts
	// Verified only when nothing is set aside: an edit kept in this checkout,
	// a task's or a relic's, is one the new place does not hold.
	result.Verified = result.Aside == 0 && len(result.SetAside) == 0 &&
		result.RelicsAside == 0 && len(relicConflicts) == 0
	if len(carried.conflicts) > 0 {
		return result, setAsideRefusal(from, to.Name, carried.conflicts, relicConflicts)
	}
	if len(relicConflicts) > 0 {
		return result, core.RelicConflictError(relicConflicts)
	}
	return result, nil
}

// moveConflict is one task whose edits from the old place were set aside.
type moveConflict struct {
	conflict  core.Conflict
	title     string
	parkedRef string
	// madeAtDestination says the edit was made at the place the tasks return
	// to, to a task deleted and compacted at the place they leave, rather
	// than at the old place.
	madeAtDestination bool
}

// setAsideRefusal is the exit-8 report of a run that set edits aside: which
// tasks, why each could not be applied, where its text is kept and what the
// person does about it. The old place's edits are the ones that could not
// apply, and the new place's history is what they met. Each relic whose
// replay the run stopped is named after them, one line apiece.
func setAsideRefusal(from, to string, conflicts []moveConflict, relicConflicts []core.RelicConflict) error {
	lines := make([]string, 0, len(conflicts))
	refs := make([]string, 0, len(conflicts))
	atDestination := 0
	for _, item := range conflicts {
		reason := moveConflictReason(item.conflict, from, to)
		if item.madeAtDestination {
			reason = destinationConflictReason(item.conflict, from, to)
			atDestination++
		}
		lines = append(lines, fmt.Sprintf("%q (%s): %s", item.title, item.conflict.TaskID, reason))
		refs = append(refs, item.parkedRef)
	}
	lead := fmt.Sprintf("edits made at %s to %d task(s) could not be applied at %s, "+
		"because each conflicts with what happened to its task there", from, len(conflicts), to)
	if atDestination > 0 {
		lead = fmt.Sprintf("edits to %d task(s) could not be applied, "+
			"because each conflicts with what happened to its task at the other place", len(conflicts))
	}
	relics := ""
	if len(relicConflicts) > 0 {
		details := make([]string, 0, len(relicConflicts))
		for _, conflict := range relicConflicts {
			details = append(details, core.RelicConflictDetail(conflict))
		}
		relics = fmt.Sprintf(". The run also stopped replaying %d relic(s): %s", len(relicConflicts), strings.Join(details, "; "))
	}
	return core.Errorf(core.CategoryConflict,
		"the move is finished, but %s: %s. "+
			"They are set aside, not lost: each one's text is kept in this clone under %s, "+
			"and workbook serve run from this clone shows it on its task as a set-aside edit; "+
			"apply what you want of it by hand. Running workbook move-tasks again from this clone does not report them again%s",
		lead, strings.Join(lines, "; "), strings.Join(refs, ", "), relics)
}

// destinationConflictReason says why an edit made at the place the tasks
// return to could not apply: its task was deleted and compacted at the place
// they leave.
func destinationConflictReason(conflict core.Conflict, from, to string) string {
	edit := "the edit"
	if conflict.Tombstone != nil {
		edit = "the edit (" + string(conflict.Tombstone.Operation) + ")"
		if conflict.Tombstone.Field != "" {
			edit = "the change to its " + conflict.Tombstone.Field
		}
	}
	return "it was deleted and compacted at " + from + ", so " + edit + " made at " + to + " cannot apply to it"
}

// moveConflictReason says why one of the old place's edits could not apply
// onto the new place's history.
func moveConflictReason(conflict core.Conflict, from, to string) string {
	switch conflict.Type {
	case core.ConflictDescription:
		return "its description was changed both at " + from + " and at " + to
	case core.ConflictTombstone:
		edit := "the edit (" + string(conflict.Tombstone.Operation) + ")"
		if conflict.Tombstone.Field != "" {
			edit = "the change to its " + conflict.Tombstone.Field
		}
		return "it was deleted at " + to + ", so " + edit + " made at " + from + " cannot apply to it"
	case core.ConflictDependencyCycle:
		return "the dependency on " + conflict.Dependency.To + " made at " + from + " would close a dependency cycle at " + to
	default:
		return string(conflict.Type)
	}
}

// defaultMoveSource is where the tasks are now, for a move whose --from was
// left out.
//
// For a destination the tasks never left, it is origin, or, when origin is
// marked as moved to some other remote, the place its marker names, and so on
// along the markers. That is how a second move (origin to tasks, then tasks to
// third) finds the tasks without being told: origin's marker names tasks, and
// tasks is not marked yet. A marker naming the destination itself is a first
// move run again, whose source is still the marked place.
//
// For a destination the tasks left earlier, departed is the newest marker
// there, and the walk starts from the place it names instead: the tasks went
// there when they left, and every place they went since is marked with the
// next, so the walk ends at the place that still holds them, or, on a run
// that is finishing a move back, at the place already marked as moved to the
// destination. A walk that comes back to a place it passed stops and says so.
//
// Each hop costs one listing of that remote, and a fetch of its identity ref
// when it changed. A remote that cannot be listed ends the walk there, and the
// probe that follows says what it needs. A marker naming a remote this
// checkout does not have is refused with the --from that would work.
func (r *Repository) defaultMoveSource(ctx context.Context, to string, departed *TasksMoved) (string, error) {
	from := core.DefaultTasksRemote
	seen := map[string]bool{}
	if departed != nil {
		from = departed.Remote
		seen[to] = true
		if !r.hasGitRemote(ctx, from) {
			return "", missingMoveHop(to, *departed)
		}
	}
	var path []string
	for r.hasGitRemote(ctx, from) {
		if seen[from] {
			loop := path[slices.Index(path, from):]
			return "", core.Errorf(core.CategoryConflict,
				"following the moved markers from %s leads back to %s (%s), so no place says it holds the tasks: "+
					"a move between %s is unfinished. Finish it first with workbook move-tasks, "+
					"from a clone whose tasks-remote names where that move was taking the tasks, then run this one",
				to, from, strings.Join(append(path, from), " -> "), joinPlaces(loop))
		}
		seen[from] = true
		path = append(path, from)
		moved, err := r.remoteMoveMarker(ctx, from)
		if err != nil || moved == nil || moved.Remote == to {
			return from, nil
		}
		if !r.hasGitRemote(ctx, moved.Remote) {
			return "", missingMoveHop(from, *moved)
		}
		from = moved.Remote
	}
	return from, nil
}

// joinPlaces names the places on a circle of markers: "origin and tasks", or
// "origin, tasks and third".
func joinPlaces(places []string) string {
	if len(places) < 2 {
		return strings.Join(places, "")
	}
	return strings.Join(places[:len(places)-1], ", ") + " and " + places[len(places)-1]
}

// missingMoveHop refuses a walk that reached a marker naming a remote this
// checkout does not have.
func missingMoveHop(from string, moved TasksMoved) error {
	return core.Errorf(core.CategoryValidation,
		"%s is marked as moved to %s (remote %q), which this checkout does not have, so the tasks are there or further on; "+
			"add it with git remote add %s %s and run workbook move-tasks again, "+
			"or run workbook move-tasks --from <remote> naming this checkout's own remote for that address",
		from, moved.URL, moved.Remote, moved.Remote, moved.URL)
}

// originAsDestination is origin as the place to move the tasks back to, for
// settings that name no tasks remote: its name and its address in this
// checkout, without credentials. It is empty when origin is not somewhere the
// tasks left, which a move to it cannot be about.
func (r *Repository) originAsDestination(ctx context.Context) (core.TasksRemoteSetting, error) {
	const origin = core.DefaultTasksRemote
	if !r.hasGitRemote(ctx, origin) {
		return core.TasksRemoteSetting{}, nil
	}
	record, found, err := r.remoteIdentityRecord(ctx, origin)
	if err != nil || !found || record.Departed == nil {
		return core.TasksRemoteSetting{}, nil
	}
	address := redactURLCredentials(r.gitRemoteURL(ctx, origin))
	if err := core.ValidateTasksRemoteURL(address); err != nil {
		return core.TasksRemoteSetting{}, core.Wrap(core.CategoryValidation,
			"origin's address cannot be recorded as where the tasks moved to", err)
	}
	return core.TasksRemoteSetting{Name: origin, URL: address}, nil
}

// setReturning names the remote this handle's move is bringing the tasks back
// to, or clears it.
func (r *Repository) setReturning(name string) {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	r.returningTo = name
	r.originIdentity = originIdentityUnknown
	r.originMoved = nil
}

// remoteMoveMarker reads the tasks-moved marker on remote's identity ref,
// asking remote, or nil when it carries none.
func (r *Repository) remoteMoveMarker(ctx context.Context, remote string) (*TasksMoved, error) {
	record, found, err := r.remoteIdentityRecord(ctx, remote)
	if err != nil || !found {
		return nil, err
	}
	return record.Moved, nil
}

// forgetAddedRemote removes the tasks remote again when this run added it and
// then refused, so a refusal leaves the checkout as it found it.
func (r *Repository) forgetAddedRemote(ctx context.Context, setup *TasksRemoteSetup, refusal error) error {
	if setup != nil && setup.Status == "added" {
		_, _ = r.Git(ctx, nil, "remote", "remove", setup.Name)
		r.forgetTasksRemote()
	}
	return refusal
}

// moveReadSource reads the old place into its tracking refs. No task ref
// moves: the old place is not the project's tasks remote, so the fetch is a
// read-only one (fetchTracking), and carrying tasks is moveCopy's.
//
// Relics are carried here instead, because fetchTracking reads no relic. The
// old place's relic refs are fetched into its relic tracking namespace and
// folded into this checkout's relic refs by the relic stage a fetch from the
// tasks remote runs: created, fast-forwarded, or replayed onto the old
// place's tip. Folding is safe to repeat for relics, as it is not for tasks,
// because a relic replay skips every pack whose operations the other side
// already holds. The next synchronization with the new place publishes what
// moved. It returns the relic conflicts the stage parked, and adds its
// warnings to result's.
//
// One relic is not folded: one whose changes at the old place this checkout
// lacks only because it parked them (relicChangesParkedHere). Folding it
// would put a change the new place already refused back into this
// checkout's history, for the next synchronization to refuse, park and
// report again, twice in every run.
func (r *Repository) moveReadSource(
	ctx context.Context, config core.ProjectConfig, from string, result *MoveTasksResult,
) ([]core.RelicConflict, error) {
	r.switchRemote(from)
	_, err := r.Fetch(ctx, config)
	if err != nil {
		return nil, wrapKeepingCategory("cannot read the tasks from "+from, err)
	}
	if _, err := r.Git(ctx, nil, "fetch", "--no-tags", "--prune", "--no-auto-maintenance", from,
		relicFetchRefspecFor(from)); err != nil {
		return nil, core.Wrap(core.CategoryOperational, "cannot read the relics from "+from, err)
	}
	// The old place's relics now have tracking refs here, usually new ones.
	r.noteRelicRefsMoved(from)
	parked, err := r.parkedRelicTips(ctx)
	if err != nil {
		return nil, wrapKeepingCategory("cannot read the relics from "+from, err)
	}
	_, stage := r.foldFetchedRelics(ctx, config, r.relicChangesParkedHere(ctx, config, parked))
	result.readWarnings = append(result.readWarnings, stage.warnedAt...)
	for _, failure := range []error{stage.corruptError(), stage.newerWriterError(), stage.otherError()} {
		if failure != nil {
			return nil, wrapKeepingCategory("cannot read the relics from "+from, failure)
		}
	}
	return stage.Conflicts, nil
}

// relicChangesParkedHere answers, for a relic whose local tip and the tip
// fetched from the old place differ, whether a move leaves the relic as it
// is: true when the fetched history holds changes the local one lacks, and
// every one of them is held by a relic tip parked in this checkout. An
// earlier synchronization with the new place met a conflict on those
// changes, parked them and reported them, and the changes the local history
// lacks are exactly the ones it could not take. A fetched change that no
// parked tip holds is new, so the relic is folded again and whatever the new
// place makes of it is reported. parked is parkedRelicTips' answer.
//
// A history that cannot be compared is not left: the fold reads the same
// commits and reports what is wrong with them.
func (r *Repository) relicChangesParkedHere(
	ctx context.Context, config core.ProjectConfig, parked map[string][]string,
) func(relicID, local, fetched string) bool {
	return func(relicID, local, fetched string) bool {
		tips := parked[relicID]
		if len(tips) == 0 {
			return false
		}
		lacking, err := r.relicChangesNotHeld(ctx, config, relicID, fetched, append([]string{local}, tips...))
		if err != nil || lacking > 0 {
			return false
		}
		alone, err := r.relicChangesNotHeld(ctx, config, relicID, fetched, []string{local})
		return err == nil && alone > 0
	}
}

// moveCopy synchronizes with the new place, carries what the old place holds
// and this checkout lacks, and synchronizes again when that changed anything.
// Synchronizing first is what makes the carry safe to repeat: this checkout
// then holds everything the new place does, so an operation an earlier run or
// another checkout already carried there is found held and not carried again.
func (r *Repository) moveCopy(
	ctx context.Context,
	config core.ProjectConfig,
	from, to string,
	carried *moveCarry,
	result *MoveTasksResult,
) (SyncRunResult, error) {
	run, err := r.syncDestination(ctx, config, to, result)
	if err != nil && core.CategoryOf(err) != core.CategoryConflict {
		return run, copyFailure(to, err)
	}
	changed, err := r.carryFromTracking(ctx, config, from, carried, result)
	if err != nil {
		return run, err
	}
	if !changed {
		return run, nil
	}
	run, err = r.syncDestination(ctx, config, to, result)
	if err != nil && core.CategoryOf(err) != core.CategoryConflict {
		return run, copyFailure(to, err)
	}
	return run, nil
}

// syncDestination synchronizes with the new place. A leased push that found
// the tip it was taken on changed, or whose backup found it changed, pushed
// nothing over it; the synchronization runs again, which reads the place
// afresh, backs up what it holds now and leases on that, up to three times.
// A tip that keeps changing is left for the verification to report. Each
// attempt's description-merged and relic warnings and its relic conflicts are
// added to result's, since a merge an attempt landed, or a conflict it parked,
// is not met again by the next.
func (r *Repository) syncDestination(
	ctx context.Context,
	config core.ProjectConfig,
	to string,
	result *MoveTasksResult,
) (SyncRunResult, error) {
	for attempt := 0; ; attempt++ {
		r.switchRemote(to)
		run, err := r.Sync(ctx, config)
		result.TaskWarnings = append(result.TaskWarnings, run.Fetch.TaskWarnings...)
		result.addRelicWarnings(run.Fetch.RelicWarnings)
		result.RelicConflicts = append(result.RelicConflicts, run.Fetch.RelicConflicts...)
		if !r.takeStaleLease() || attempt == 2 {
			return run, err
		}
	}
}

// standingReadWarnings adds to result's relic warnings each the relic stage
// reading the old place reported whose relic's ref still reaches the commit
// that stage moved it to. The copy step that follows can move the ref to the
// new place's history instead, as when the new place already holds this
// checkout's save: the read step's merge then does not stand, and the copy
// step's synchronization reports the merge that does. So does every later
// run's read step, which merges this checkout's save onto the old place's
// again only for the copy step to move the ref back. A ref whose history
// cannot be read keeps its warnings: saying a merge was made that a later
// step replaced is better than not saying one was made that stands, and the
// report is no reason to fail a run whose copy is done. Only a cancelled run
// returns an error.
func (r *Repository) standingReadWarnings(ctx context.Context, result *MoveTasksResult) error {
	for _, warned := range result.readWarnings {
		stands, err := r.onLocalHistory(ctx, relicRefPrefix+warned.relicID, warned.next)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if stands || err != nil {
			result.addRelicWarnings(warned.warnings)
		}
	}
	result.readWarnings = nil
	return nil
}

// addRelicWarnings adds each of warnings that result does not hold yet. A
// later step of the run meets what an earlier one did, and a warning it
// reports again says nothing new.
func (result *MoveTasksResult) addRelicWarnings(warnings []core.Warning) {
	for _, warning := range warnings {
		if !slices.Contains(result.RelicWarnings, warning) {
			result.RelicWarnings = append(result.RelicWarnings, warning)
		}
	}
}

// moveCarry accumulates what a run carried by operation identity.
type moveCarry struct {
	// counting says whether what is carried now is reported as stragglers.
	counting   bool
	operations int
	tasks      map[string]struct{}
	actors     map[string]struct{}
	conflicts  []moveConflict
}

func newMoveCarry() *moveCarry {
	return &moveCarry{tasks: map[string]struct{}{}, actors: map[string]struct{}{}}
}

// add records one carried commit, when what is carried now is reported.
func (carry *moveCarry) add(taskID string, commit OperationCommit) {
	if !carry.counting {
		return
	}
	carry.tasks[taskID] = struct{}{}
	carry.actors[commit.Operation.Actor.ID] = struct{}{}
	carry.operations += len(commit.Operation.Operations)
}

// countTaken records what taking the old place's commits for one task
// carries: every operation on its history from head that this checkout's
// history to local, if any, does not hold.
func (r *Repository) countTaken(ctx context.Context, config core.ProjectConfig, carry *moveCarry, taskID, head, local string) error {
	if !carry.counting {
		return nil
	}
	if local == "" {
		chains, err := r.completeTaskChains(ctx, config, []TaskHead{{TaskID: taskID, ObjectID: head}})
		if err != nil {
			return err
		}
		for _, commit := range chains[0] {
			carry.add(taskID, commit)
		}
		return nil
	}
	missing, err := r.operationsNotIn(ctx, config, taskID, head, local, nil)
	if err != nil {
		return err
	}
	for _, commit := range missing {
		carry.add(taskID, commit)
	}
	return nil
}

func (carry *moveCarry) report() *MoveStragglers {
	if carry.operations == 0 {
		return nil
	}
	report := &MoveStragglers{Operations: carry.operations}
	for taskID := range carry.tasks {
		report.Tasks = append(report.Tasks, taskID)
	}
	for actor := range carry.actors {
		report.Actors = append(report.Actors, actor)
	}
	sort.Strings(report.Tasks)
	sort.Strings(report.Actors)
	return report
}

// carryFromTracking brings into this checkout's task refs what the old
// place's tracking refs hold and they lack, in one compare-and-swap
// transaction, and reports whether it moved anything. See MoveTasks for the
// rule; the configuration ledger is carried only by fast-forward (carryConfig).
func (r *Repository) carryFromTracking(
	ctx context.Context,
	config core.ProjectConfig,
	from string,
	carried *moveCarry,
	result *MoveTasksResult,
) (bool, error) {
	configChanged, err := r.carryConfig(ctx, config, from, result)
	if err != nil {
		return false, err
	}
	trackingRefs, _, err := r.listOwnedTaskRefs(ctx, config, remoteTaskRefPrefixFor(from))
	if err != nil {
		return false, err
	}
	canonicalRefs, _, err := r.listOwnedTaskRefs(ctx, config, taskRefPrefix)
	if err != nil {
		return false, err
	}
	local := make(map[string]string, len(canonicalRefs))
	for _, ref := range canonicalRefs {
		local[ref.taskID] = ref.objectID
	}
	heads := make([]TaskHead, 0, len(trackingRefs)+len(canonicalRefs))
	for _, ref := range trackingRefs {
		heads = append(heads, TaskHead{TaskID: ref.taskID, ObjectID: ref.objectID})
	}
	for _, ref := range canonicalRefs {
		heads = append(heads, TaskHead{TaskID: ref.taskID, ObjectID: ref.objectID})
	}
	tips, err := r.readTaskHeadsPartial(ctx, config, heads)
	if err != nil {
		return false, err
	}
	source := make(map[string]core.Snapshot, len(trackingRefs))
	canonical := make(map[string]core.Snapshot, len(canonicalRefs))
	for index, tip := range tips {
		if index < len(trackingRefs) {
			if tip.Err != nil {
				return false, core.Wrap(core.CategoryOf(tip.Err),
					fmt.Sprintf("%s holds task %s at a commit this checkout cannot read, so it was not carried", from, tip.Head.TaskID),
					tip.Err)
			}
			source[tip.Head.TaskID] = tip.Snapshot
			continue
		}
		if tip.Err == nil {
			canonical[tip.Head.TaskID] = tip.Snapshot
		}
	}

	dependencies := make(map[string][]string, len(canonical))
	for taskID, snapshot := range canonical {
		if !snapshot.State.Task.Deleted {
			dependencies[taskID] = snapshot.State.Task.Dependencies
		}
	}
	var updates []canonicalRefUpdate
	var pairs []taskHeadPair
	var byIdentity []string
	for _, ref := range trackingRefs {
		remote := source[ref.taskID]
		head, found := local[ref.taskID]
		switch {
		case !found:
			// The old place's own commits, so the new place gets the same
			// commit IDs, not only the same operation IDs.
			updates = append(updates, canonicalRefUpdate{TaskID: ref.taskID, Next: remote.Head})
			if err := r.countTaken(ctx, config, carried, ref.taskID, remote.Head, ""); err != nil {
				return false, err
			}
		case head == remote.Head:
		default:
			mine, readable := canonical[ref.taskID]
			if !readable {
				return false, core.Errorf(core.CategoryCorruptData,
					"this checkout's task ref %s cannot be read, so %s's copy of it was not carried", ref.taskID, from)
			}
			if mine.Operation.HistoryGeneration != remote.Operation.HistoryGeneration {
				byIdentity = append(byIdentity, ref.taskID)
				continue
			}
			pairs = append(pairs, taskHeadPair{TaskID: ref.taskID, Local: mine, Remote: remote})
		}
	}
	relationships, _, err := r.classifyTaskHeadRelationships(ctx, config, pairs)
	if err != nil {
		return false, err
	}
	for _, relationship := range relationships {
		switch relationship.Relationship {
		case taskHeadsRemoteAhead:
			updates = append(updates, canonicalRefUpdate{
				TaskID: relationship.TaskID, Next: source[relationship.TaskID].Head, Expected: local[relationship.TaskID],
			})
			if err := r.countTaken(ctx, config, carried, relationship.TaskID,
				source[relationship.TaskID].Head, local[relationship.TaskID]); err != nil {
				return false, err
			}
		case taskHeadsDiverged:
			byIdentity = append(byIdentity, relationship.TaskID)
		}
	}
	sort.Strings(byIdentity)

	parkedIndexes, err := r.nextParkedRefIndexes(ctx, config)
	if err != nil {
		return false, err
	}
	parked, err := r.parkedTaskHeads(ctx, config)
	if err != nil {
		return false, err
	}
	var merged []core.Warning
	for _, taskID := range byIdentity {
		update, warnings, err := r.carryTask(ctx, config, from, taskID, canonical[taskID], source[taskID], parked[taskID],
			parkedIndexes[taskID], dependencies, carried, result)
		if err != nil {
			return false, err
		}
		if update != nil {
			updates = append(updates, *update)
		}
		merged = append(merged, warnings...)
	}
	if len(updates) == 0 {
		return configChanged, nil
	}
	if err := r.updateCanonicalRefsFromValidated(ctx, config, canonicalRefs, updates); err != nil {
		return false, err
	}
	// Only now have the refs moved onto the merges.
	result.TaskWarnings = append(result.TaskWarnings, merged...)
	return true, nil
}

// carryTask applies onto this checkout's history of one task the operations
// the old place holds for it and this checkout lacks, skipping those already
// set aside here. It returns the canonical ref update to make, if any, and the
// description-merged warnings that hold once that update has landed.
func (r *Repository) carryTask(
	ctx context.Context,
	config core.ProjectConfig,
	from, taskID string,
	mine, theirs core.Snapshot,
	parkedHeads map[string]struct{},
	parkedIndex int,
	dependencies map[string][]string,
	carried *moveCarry,
	result *MoveTasksResult,
) (*canonicalRefUpdate, []core.Warning, error) {
	chains, err := r.completeTaskChains(ctx, config, []TaskHead{{TaskID: taskID, ObjectID: mine.Head}})
	if err != nil {
		return nil, nil, err
	}
	if chains[0] == nil {
		return nil, nil, core.Errorf(core.CategoryCorruptData,
			"this checkout cannot read the whole history of task %s, so %s's copy of it was not carried", taskID, from)
	}
	var exclude map[string]struct{}
	held := heldOperations{}
	if err := held.recordChain(chains[0]); err != nil {
		return nil, nil, err
	}
	if checkpoint, ok := chains[0][0].Operation.Checkpoint(); ok {
		exclude = operationIDSet(checkpoint.CompactedOperations)
		held.recordIDs(checkpoint.CompactedOperations)
	}
	// An operation the old place holds under an ID this history records is
	// the same operation or a forgery, and only content tells them apart:
	// carrying is by operation identity, so a forgery would otherwise be
	// counted as held and its task reported carried.
	sourceChains, err := r.completeTaskChains(ctx, config, []TaskHead{{TaskID: taskID, ObjectID: theirs.Head}})
	if err != nil {
		return nil, nil, err
	}
	for _, commit := range sourceChains[0] {
		if _, err := held.match(taskID, commit.ObjectID, commit.Operation); err != nil {
			return nil, nil, err
		}
	}
	// A pack whose only operations this history lacks are merges of an edit
	// it holds is held (operationAccount.covers), and is not carried.
	missing, err := r.operationsNotIn(ctx, config, taskID, theirs.Head, mine.Head, exclude)
	if err != nil {
		return nil, nil, err
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}

	// What this checkout parked earlier is set aside, not missing: a person
	// was shown it, and trying it again on every run would show it again as
	// if it were new.
	setAside, err := r.parkedAccount(ctx, config, taskID, parkedHeads)
	if err != nil {
		return nil, nil, err
	}
	var pending []OperationCommit
	var aside []string
	for _, commit := range missing {
		if setAside.covers(commit) {
			for _, operation := range commit.Operation.Operations {
				aside = append(aside, operation.ID)
			}
			continue
		}
		pending = append(pending, commit)
	}
	if len(pending) == 0 {
		// The second copy of a run finds what its first one parked.
		for _, earlier := range result.SetAside {
			if earlier.TaskID == taskID {
				return nil, nil, nil
			}
		}
		result.SetAside = append(result.SetAside, MoveSetAside{TaskID: taskID, Title: mine.State.Task.Title, Operations: aside})
		return nil, nil, nil
	}

	// The replay adds what it writes to held, so whether a pack was carried
	// or found already recorded is decided against a copy taken before it.
	before := make(operationAccount, len(held))
	for id := range held {
		before[id] = struct{}{}
	}
	replay, failure, err := r.replayOperations(ctx, config, taskID, mine, pending, false,
		mine.Operation.HistoryGeneration, dependencies, held)
	if err != nil {
		return nil, nil, err
	}
	if failure != nil {
		return nil, nil, wrapKeepingCategory(fmt.Sprintf("cannot carry task %s from %s", taskID, from), failure)
	}
	processed := replay.replayed + replay.skipped
	for _, commit := range pending[:processed] {
		if !before.covers(commit) {
			carried.add(taskID, commit)
		}
	}
	update := &canonicalRefUpdate{TaskID: taskID, Next: replay.parent.Head, Expected: mine.Head}
	if replay.conflict != nil {
		parkedRef := fmt.Sprintf("%s%s/%d", reconciledRefPrefix, taskID, parkedIndex)
		update.ParkedRef = parkedRef
		update.ParkedHead = theirs.Head
		var operations []string
		for _, commit := range pending[processed:] {
			if before.covers(commit) {
				continue
			}
			for _, operation := range commit.Operation.Operations {
				operations = append(operations, operation.ID)
			}
		}
		result.SetAside = append(result.SetAside, MoveSetAside{
			TaskID: taskID, Title: mine.State.Task.Title, Operations: operations, ParkedRef: parkedRef,
		})
		carried.conflicts = append(carried.conflicts, moveConflict{
			conflict: *replay.conflict, title: mine.State.Task.Title, parkedRef: parkedRef,
		})
	}
	if update.Next == update.Expected && update.ParkedRef == "" {
		return nil, nil, nil
	}
	var warnings []core.Warning
	for range replay.merges {
		// The other edit is the old place's, the one being carried.
		warnings = append(warnings, core.DescriptionMergedWarning(taskID, from))
	}
	return update, warnings, nil
}

// parkedAccount is the operations this checkout holds parked for one task.
func (r *Repository) parkedAccount(ctx context.Context, config core.ProjectConfig, taskID string, heads map[string]struct{}) (operationAccount, error) {
	account := operationAccount{}
	if len(heads) == 0 {
		return account, nil
	}
	requests := make([]TaskHistoryRequest, 0, len(heads))
	for head := range heads {
		requests = append(requests, TaskHistoryRequest{Head: TaskHead{TaskID: taskID, ObjectID: head}})
	}
	sort.Slice(requests, func(i, j int) bool { return requests[i].Head.ObjectID < requests[j].Head.ObjectID })
	// One request per call: the reader takes each task once.
	for _, request := range requests {
		results, err := r.ReadTaskOperations(ctx, config, []TaskHistoryRequest{request})
		if err != nil {
			return nil, err
		}
		for _, commit := range results[0].Commits {
			for _, operation := range commit.Operation.Operations {
				account[operation.ID] = struct{}{}
			}
		}
	}
	return account, nil
}

// carryConfig takes the old place's configuration ledger when it is ahead of
// this checkout's, by fast-forward only. A ledger replay between two places
// would have the same trouble a task replay had (see tasksread.go), and the
// ledger has no replay by operation identity, so a divergence is reported
// rather than combined.
func (r *Repository) carryConfig(ctx context.Context, config core.ProjectConfig, from string, result *MoveTasksResult) (bool, error) {
	tracking := remoteConfigRefFor(from)
	listing, err := r.listConfigRefs(ctx, configRef, tracking)
	if err != nil {
		return false, err
	}
	localHead, localFound := listing.Heads[configRef]
	remoteHead, remoteFound := listing.Heads[tracking]
	switch {
	case !remoteFound || localHead == remoteHead:
		if result.Config == "" {
			result.Config = "unchanged"
		}
		return false, nil
	case localFound:
		if _, err := r.Git(ctx, nil, "merge-base", "--is-ancestor", remoteHead, localHead); err == nil {
			if result.Config == "" {
				result.Config = "unchanged"
			}
			return false, nil
		}
		if _, err := r.Git(ctx, nil, "merge-base", "--is-ancestor", localHead, remoteHead); err != nil {
			// The old place's configuration is not combined, but its keys are
			// still this project's: a teammate may have added one there and
			// created tasks or relics under it, which the verification and
			// the clean-up must count as this project's (moveKeySet). Only
			// this case reads the old place's configuration, so a move whose
			// configuration has not diverged starts no Git process for it.
			record, err := r.readConfigRecordAt(ctx, config, tracking, remoteHead)
			if err != nil {
				return false, wrapKeepingCategory("cannot read the configuration "+from+" holds", err)
			}
			r.moveSourceKeys = record.State.KeySet(config.Key)
			result.Config = "not-carried"
			return false, nil
		}
	}
	// The ordinary configuration stage, pointed at the old place, creates or
	// fast-forwards the ledger with all its checks; the cases above are the
	// only ones it would replay in, and they never reach it.
	r.switchRemote(from)
	outcome := r.reconcileConfig(ctx, config)
	if outcome.Fatal != nil {
		return false, outcome.Fatal
	}
	if outcome.Deferred != nil {
		return false, outcome.Deferred
	}
	result.Config = "carried"
	return true, nil
}

// refuseUnfitDestination refuses a destination that is the same repository
// as the old place, however its address is spelled, and then one that holds
// branches, unless the person said they mean it or the destination is this
// checkout's own code repository (codeOrigin).
//
// Sameness is decided by what the two hold, not by their addresses: a ref
// with a name nobody else could pick is written to the destination and looked
// for at the old place, then removed. A different repository cannot show it,
// so there is no false refusal for a fresh tasks repository or for one
// somebody filled beforehand, and the same repository always does, through any
// spelling, link or case of its address. It costs four round trips (a listing
// of the destination, the write, the look and the removal), and needs the push
// access to the destination that the move needs anyway.
//
// The probe refs are this command's own: a run removes, with its own, every
// probe an earlier run left behind, which a stopped run or a refused removal
// does. Every probe listed is removed, whatever its name sorts as: names are
// ULIDs, and one drawn on a machine whose clock ran fast sorts after every
// later run's. A destination that refuses to delete refs is
// refused once, saying so: a run that finds an earlier probe it cannot remove
// stops before writing another, so at most one is ever left there.
func (r *Repository) refuseUnfitDestination(ctx context.Context, from, to string, allowBranches bool) error {
	local, found, err := r.readIdentityRef(ctx, identityRef)
	if err != nil {
		return err
	}
	if !found {
		return core.Errorf(core.CategoryCorruptData, "%s is missing; rerun workbook setup", identityRef)
	}
	nonce, err := core.CryptoULIDSource{}.New()
	if err != nil {
		return err
	}
	probe := sameRepositoryProbePrefix + nonce
	listing, err := r.Git(ctx, nil, "ls-remote", "--refs", to, "refs/heads/*", sameRepositoryProbePrefix+"*")
	if err != nil {
		return core.Wrap(core.CategoryOperational, "cannot list "+to, err)
	}
	var branches, branchTips, leftover []string
	for _, line := range strings.Split(string(listing), "\n") {
		tip, name, found := strings.Cut(line, "\t")
		if !found {
			continue
		}
		switch {
		case strings.HasPrefix(name, "refs/heads/"):
			branches = append(branches, name)
			branchTips = append(branchTips, tip)
		case strings.HasPrefix(name, sameRepositoryProbePrefix):
			leftover = append(leftover, name)
		}
	}
	if len(leftover) > 0 {
		if err := r.removeProbes(ctx, to, leftover); err != nil {
			return err
		}
	}
	write := r.gitWithEnvResult(ctx, []string{"WORKBOOK_PRE_PUSH_ACTIVE=1"}, nil,
		"push", "--porcelain", to, local.Head+":"+probe)
	if write.err != nil {
		return core.Wrap(core.CategoryOperational,
			fmt.Sprintf("cannot write to %s, which the move needs: moving the tasks there needs push access to it", to),
			gitCommandResultError(write))
	}
	looked, listErr := r.Git(ctx, nil, "ls-remote", "--refs", from, probe)
	removeErr := r.removeProbes(ctx, to, []string{probe})
	if listErr != nil {
		return core.Wrap(core.CategoryOperational, "cannot list "+from+" to tell it apart from "+to, listErr)
	}
	if len(listedRefNames(looked)) > 0 {
		return sameRepositoryRefusal(to, redactURLCredentials(r.gitRemoteURL(ctx, to)),
			from, redactURLCredentials(r.gitRemoteURL(ctx, from)))
	}
	if removeErr != nil {
		return removeErr
	}
	if len(branches) > 0 && !allowBranches && !r.codeOrigin(ctx, to, branchTips) {
		shown := branches
		if len(shown) > 3 {
			shown = append(append([]string(nil), shown[:3]...), fmt.Sprintf("and %d more", len(branches)-3))
		}
		return core.Errorf(core.CategoryValidation,
			"%s (%s) holds branches (%s), and a repository for tasks holds only Workbook refs; "+
				"check that its address is the tasks repository's, or pass --allow-branches if it is. "+
				"Never pass it for a mirror, a repository updated from the code repository: "+
				"whatever updates it would overwrite or delete the tasks",
			to, redactURLCredentials(r.gitRemoteURL(ctx, to)), strings.Join(shown, ", "))
	}
	return nil
}

// codeOrigin reports a destination whose branches are expected: the remote
// named origin, in a checkout whose HEAD shares history with one of the
// branch tips origin lists, so origin holds this checkout's code.
//
// A mirror cannot pass it. The destination is the remote named origin only
// for settings that name no tasks remote, and settings can never name origin
// (config set tasks-remote origin is the same as unsetting it, and an address
// beside it is refused), so a mirror of the code is a destination only under
// another name, and its branches are then refused like any other's. The
// destination's own refs, a marker recording that tasks left it among them,
// never excuse the check: a mirror made after the code repository was marked
// carries that marker too.
func (r *Repository) codeOrigin(ctx context.Context, to string, branchTips []string) bool {
	if to != core.DefaultTasksRemote {
		return false
	}
	head, err := r.Git(ctx, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return false
	}
	here := strings.TrimSpace(string(head))
	for _, tip := range branchTips {
		if tip == here {
			return true
		}
		if _, err := r.Git(ctx, nil, "cat-file", "-e", tip+"^{commit}"); err != nil {
			continue
		}
		if _, err := r.Git(ctx, nil, "merge-base", "--is-ancestor", tip, here); err == nil {
			return true
		}
		if _, err := r.Git(ctx, nil, "merge-base", "--is-ancestor", here, tip); err == nil {
			return true
		}
	}
	return false
}

// removeProbes deletes probe refs from to in one push, and says plainly when
// to refuses to delete refs.
func (r *Repository) removeProbes(ctx context.Context, to string, probes []string) error {
	args := []string{"push", "--porcelain", to}
	for _, probe := range probes {
		args = append(args, ":"+probe)
	}
	result := r.gitWithEnvResult(ctx, []string{"WORKBOOK_PRE_PUSH_ACTIVE=1"}, nil, args...)
	if result.err == nil {
		return nil
	}
	return core.Wrap(core.CategoryOperational,
		fmt.Sprintf("cannot remove %s from %s: move-tasks writes a ref under %s there to tell it apart from the old place "+
			"and removes it again, and writes no other while one is left; if %s refuses to delete refs, "+
			"allow deleting refs under %s there, or remove %s by hand, then run move-tasks again",
			strings.Join(probes, ", "), to, sameRepositoryProbePrefix, to, sameRepositoryProbePrefix, strings.Join(probes, ", ")),
		gitCommandResultError(result))
}

// sameRepositoryProbePrefix holds the refs refuseUnfitDestination writes and
// removes. Nothing reads this namespace.
const sameRepositoryProbePrefix = "refs/workbook/probes/"

func listedRefNames(listing []byte) []string {
	var names []string
	for _, line := range strings.Split(string(listing), "\n") {
		if _, name, found := strings.Cut(line, "\t"); found {
			names = append(names, name)
		}
	}
	return names
}

// markTasksMoved publishes the marker on from's identity ref, on top of the
// commit it holds now: the identity commit, or the return recorded when the
// tasks came back there earlier. The marker commit is deterministic, so a
// repeated run pushes the same commit and Git reports it up to date, and a
// run that finds the marker already there reports it so.
func (r *Repository) markTasksMoved(ctx context.Context, from string, to core.TasksRemoteSetting) (string, error) {
	local, moved, err := r.moveMarker(ctx, to)
	if err != nil {
		return "", err
	}
	tracking := remoteIdentityRefFor(from)
	base := local
	current, found, err := r.remoteIdentityRecord(ctx, from)
	if err != nil {
		return "", core.Wrap(core.CategoryOperational,
			fmt.Sprintf("cannot read %s's identity ref to mark it; the tasks are copied to %s, "+
				"and running workbook move-tasks again finishes the move", from, to.Name), err)
	}
	if found {
		if current.Moved != nil {
			if err := r.refuseMarkedElsewhere(ctx, from, *current.Moved, to); err != nil {
				return "", err
			}
			return "already", nil
		}
		base = current
	}
	marker, err := r.writeTasksMovedCommit(ctx, base, moved)
	if err != nil {
		return "", err
	}
	push := r.gitWithEnvResult(ctx, []string{"WORKBOOK_PRE_PUSH_ACTIVE=1"}, nil,
		"push", "--porcelain", from, marker+":"+identityRef)
	if push.err != nil {
		return "", core.Wrap(core.CategoryOperational,
			fmt.Sprintf("cannot mark %s as the place the tasks moved away from; the tasks are copied to %s, "+
				"and running workbook move-tasks again finishes the move", from, to.Name),
			gitCommandResultError(push))
	}
	if _, err := r.Git(ctx, nil, "update-ref", "--no-deref", tracking, marker); err != nil {
		return "", core.Wrap(core.CategoryOperational, "cannot record the published marker", err)
	}
	return "marked", nil
}

// moveMarker is this checkout's identity record and the marker a move to to
// writes on the place it leaves.
func (r *Repository) moveMarker(ctx context.Context, to core.TasksRemoteSetting) (identityRecord, TasksMoved, error) {
	local, found, err := r.readIdentityRef(ctx, identityRef)
	if err != nil {
		return identityRecord{}, TasksMoved{}, err
	}
	if !found {
		return identityRecord{}, TasksMoved{}, core.Errorf(core.CategoryCorruptData, "%s is missing; rerun workbook setup", identityRef)
	}
	return local, TasksMoved{
		Format:    tasksMovedFormat,
		Version:   tasksMovedVersion,
		ProjectID: local.Identity.ProjectID,
		Remote:    to.Name,
		URL:       to.URL,
	}, nil
}

// refuseMarkedElsewhere refuses a move from a place already marked as moved
// to somewhere other than to, which this move's own marker cannot replace.
func (r *Repository) refuseMarkedElsewhere(ctx context.Context, from string, current TasksMoved, to core.TasksRemoteSetting) error {
	_, moved, err := r.moveMarker(ctx, to)
	if err != nil {
		return err
	}
	if current == moved || sameOriginMarker(current, moved) {
		return nil
	}
	return core.Errorf(core.CategoryConflict,
		"%s is marked as moved to %s (remote %q) already, not to %s; "+
			"run workbook move-tasks --from <remote> naming the place that holds the tasks now",
		from, current.URL, current.Remote, to.Name)
}

// sameOriginMarker reports two markers naming origin as where the tasks went.
// A move back to origin records origin's address as the checkout that made it
// spells it, which another checkout may spell differently, and every reader
// resolves the name through its own remote of that name.
func sameOriginMarker(a, b TasksMoved) bool {
	return a.Remote == core.DefaultTasksRemote && b.Remote == core.DefaultTasksRemote && a.ProjectID == b.ProjectID
}

// markTasksReturned records on to's identity ref that the tasks came back:
// one commit on top of the marker it carries, whose tree is the identity
// commit's own. Like the marker, it is a fast-forward with fixed inputs, so a
// repeated run pushes the same commit, and a run that finds to live already
// reports "already".
func (r *Repository) markTasksReturned(ctx context.Context, to, from string) (string, error) {
	record, found, err := r.remoteIdentityRecord(ctx, to)
	if err != nil {
		return "", core.Wrap(core.CategoryOperational,
			fmt.Sprintf("cannot read %s's identity ref to record that the tasks are back; "+
				"running workbook move-tasks again finishes the move", to), err)
	}
	if !found || record.hidden == nil {
		return "already", nil
	}
	commit, err := r.writeTasksReturnedCommit(ctx, record)
	if err != nil {
		return "", err
	}
	push := r.gitWithEnvResult(ctx, []string{"WORKBOOK_PRE_PUSH_ACTIVE=1"}, nil,
		"push", "--porcelain", to, commit+":"+identityRef)
	if push.err != nil {
		return "", core.Wrap(core.CategoryOperational,
			fmt.Sprintf("cannot record on %s that the tasks are back; they are copied there and %s is marked, "+
				"so every checkout is refused at both until running workbook move-tasks again finishes the move", to, from),
			gitCommandResultError(push))
	}
	if _, err := r.Git(ctx, nil, "update-ref", "--no-deref", remoteIdentityRefFor(to), commit); err != nil {
		return "", core.Wrap(core.CategoryOperational, "cannot record the published return", err)
	}
	return "returned", nil
}

// verifyMovedTasks lists both places afresh and requires the new place to
// hold, for every one of this project's tasks the old place holds, every one
// of its operation IDs, or to have it set aside in this checkout. A ref whose
// name is not one of this project's task IDs (ownsWorkbookRef) is another
// project's, or no project's, and is left out: the move neither carries nor
// counts it, and says nothing about it. Equal commits are counted without
// reading anything: a commit ID names the whole history below it. Everything
// else is compared by operation ID, because a task carried by replay holds
// the same operations under other commits. A description merge the new place
// does not record counts as held when the edit it merged is held there
// (operationAccount.covers): a replay there merged that edit itself. A history at the
// new place that records an operation twice fails the run too.
func (r *Repository) verifyMovedTasks(
	ctx context.Context, config core.ProjectConfig, from, to string, result *MoveTasksResult, shortfall *moveShortfall,
) error {
	for _, remote := range []string{from, to} {
		if _, err := r.Git(ctx, nil, "fetch", "--no-tags", "--prune", "--no-auto-maintenance", remote,
			"+"+taskRefPrefix+"*:"+remoteTaskRefPrefixFor(remote)+"*", relicFetchRefspecFor(remote)); err != nil {
			return core.Wrap(core.CategoryOperational, "cannot list the task and relic refs "+remote+" holds", err)
		}
		r.noteRelicRefsMoved(remote)
	}
	source, err := r.trackingRefHeads(ctx, remoteTaskRefPrefixFor(from))
	if err != nil {
		return err
	}
	destination, err := r.trackingRefHeads(ctx, remoteTaskRefPrefixFor(to))
	if err != nil {
		return err
	}
	keys, err := r.moveKeySet(ctx, config)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(source))
	for name := range source {
		if keys.owns(taskRefPrefix + name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	result.Tasks = len(names)
	result.Identical, result.Carried, result.Aside = 0, 0, 0

	var differing []string
	var missing []string
	for _, name := range names {
		have, found := destination[name]
		switch {
		case !found:
			missing = append(missing, name+" (absent)")
		case have == source[name]:
			result.Identical++
		default:
			differing = append(differing, name)
		}
	}
	if len(differing) > 0 {
		sourceHeads := make([]TaskHead, 0, len(differing))
		destinationHeads := make([]TaskHead, 0, len(differing))
		for _, name := range differing {
			sourceHeads = append(sourceHeads, TaskHead{TaskID: name, ObjectID: source[name]})
			destinationHeads = append(destinationHeads, TaskHead{TaskID: name, ObjectID: destination[name]})
		}
		sourceChains, err := r.completeTaskChains(ctx, config, sourceHeads)
		if err != nil {
			return err
		}
		destinationChains, err := r.completeTaskChains(ctx, config, destinationHeads)
		if err != nil {
			return err
		}
		parked, err := r.parkedTaskHeads(ctx, config)
		if err != nil {
			return err
		}
		for index, name := range differing {
			theirs, ours := sourceChains[index], destinationChains[index]
			if theirs == nil || ours == nil {
				missing = append(missing, name+" (a history this checkout cannot read in full)")
				continue
			}
			if detail, repeated := repeatedOperation(ours); repeated {
				missing = append(missing, name+" ("+detail+")")
				continue
			}
			var compacted []string
			if checkpoint, ok := ours[0].Operation.Checkpoint(); ok {
				compacted = checkpoint.CompactedOperations
			}
			account := newOperationAccount(compacted, ours)
			// Held by ID is not enough: the same ID with other content is a
			// forgery on one side, and counting it as held would report the
			// task carried while the two places disagree about it.
			held := heldOperations{}
			if err := held.recordChain(ours); err != nil {
				return err
			}
			held.recordIDs(compacted)
			aside, err := r.parkedAccount(ctx, config, name, parked[name])
			if err != nil {
				return err
			}
			var lacking []string
			setAside := false
			for _, commit := range theirs {
				if _, err := held.match(name, commit.ObjectID, commit.Operation); err != nil {
					return wrapKeepingCategory(fmt.Sprintf("%s and %s disagree about task %s", from, to, name), err)
				}
				if account.covers(commit) {
					continue
				}
				if aside.covers(commit) {
					setAside = true
					continue
				}
				for _, operation := range commit.Operation.Operations {
					lacking = append(lacking, operation.ID)
				}
			}
			if len(lacking) > 0 {
				missing = append(missing, fmt.Sprintf("%s (lacks operation(s) %s)", name, strings.Join(lacking, ", ")))
				continue
			}
			if setAside {
				result.Aside++
				continue
			}
			result.Carried++
		}
	}
	shortfall.add(missing, keys.unseen(taskRefPrefix, names, destination))
	return nil
}

// moveVerificationError is the refusal of a move whose verification found the
// new place lacking something of this project's that the old place holds.
// Running move-tasks again carries it, unless it is under a key only the old
// place's diverged configuration has (unseen): nothing carries a task or a
// relic under a key this checkout does not have, so the person is told to add
// each such key here first, and retire again one the old place has retired.
func moveVerificationError(from, to string, missing []string, unseen []unseenKey) error {
	if len(missing) == 0 {
		return nil
	}
	if len(unseen) == 0 {
		return core.Errorf(core.CategoryConflict,
			"%s does not hold everything %s holds: %s; run workbook move-tasks again",
			to, from, strings.Join(missing, "; "))
	}
	names := make([]string, 0, len(unseen))
	var commands []string
	for _, key := range unseen {
		names = append(names, key.key)
		commands = append(commands, "workbook key add "+key.key)
		if key.retired {
			commands = append(commands, "workbook key retire "+key.key)
		}
	}
	noun, verb := "project key", "it"
	if len(names) > 1 {
		noun, verb = "project keys", "them"
	}
	return core.Errorf(core.CategoryConflict,
		"%s does not hold everything %s holds: %s; %s's configuration has %s %s, which this checkout's does not "+
			"because the two configurations have diverged, so nothing under %s was carried; "+
			"run %s here, then workbook move-tasks again",
		to, from, strings.Join(missing, "; "), from, noun, strings.Join(names, ", "), verb,
		strings.Join(commands, ", then "))
}

// moveShortfall is what the verification found the new place lacking, tasks
// first and then relics, and the keys only the old place's configuration has
// among them.
type moveShortfall struct {
	missing []string
	unseen  []unseenKey
}

func (shortfall *moveShortfall) add(missing []string, unseen []unseenKey) {
	shortfall.missing = append(shortfall.missing, missing...)
	for _, key := range unseen {
		if !slices.Contains(shortfall.unseen, key) {
			shortfall.unseen = append(shortfall.unseen, key)
		}
	}
}

func (shortfall *moveShortfall) refusal(from, to string) error {
	sort.Slice(shortfall.unseen, func(i, j int) bool { return shortfall.unseen[i].key < shortfall.unseen[j].key })
	return moveVerificationError(from, to, shortfall.missing, shortfall.unseen)
}

// moveKeys is the key set a move decides ownership by: this checkout's, and,
// when the configuration at the place left has diverged from it, that
// configuration's too (Repository.moveSourceKeys). A key the old place's own
// configuration has is this project's key even when this checkout has not
// seen it, so its tasks and relics are counted, verified and never left
// behind unmentioned, and the clean-up deletes nothing while they are not
// carried.
type moveKeys struct {
	own, source core.KeySet
}

// moveKeySet is this checkout's key set joined with the old place's, for the
// move running now or the clean-up after it. It starts no Git process beyond
// the memoized read of this checkout's.
func (r *Repository) moveKeySet(ctx context.Context, config core.ProjectConfig) (moveKeys, error) {
	own, err := r.keySet(ctx, config)
	if err != nil {
		return moveKeys{}, err
	}
	return moveKeys{own: own, source: r.moveSourceKeys}, nil
}

// owns is ownsWorkbookRef against either set.
func (keys moveKeys) owns(ref string) bool {
	return ownsWorkbookRef(keys.own, ref) || (!keys.source.IsZero() && ownsWorkbookRef(keys.source, ref))
}

// unseenKey is a key only the old place's configuration has.
type unseenKey struct {
	key     string
	retired bool
}

// unseen is every key, in order, that only the old place's configuration has
// and that names one of names (under prefix) the destination lacks.
func (keys moveKeys) unseen(prefix string, names []string, destination map[string]string) []unseenKey {
	if keys.source.IsZero() {
		return nil
	}
	found := map[string]bool{}
	for _, name := range names {
		if _, held := destination[name]; held || ownsWorkbookRef(keys.own, prefix+name) {
			continue
		}
		var key string
		if prefix == relicRefPrefix {
			key, _, _ = core.ParseRelicID(name)
		} else {
			key, _, _ = core.ParseTaskID(name)
		}
		state, _ := keys.source.State(key)
		found[key] = state == core.KeyStateRetired
	}
	unseen := make([]unseenKey, 0, len(found))
	for key, retired := range found {
		unseen = append(unseen, unseenKey{key: key, retired: retired})
	}
	sort.Slice(unseen, func(i, j int) bool { return unseen[i].key < unseen[j].key })
	return unseen
}

// ownsWorkbookRef reports whether a move concerns ref: every ref outside the
// task and relic namespaces, and, inside them, a ref whose name is one of this
// project's task or relic IDs under any key it has, active or retired, which
// is the rule a fetch reads a ref as this project's by. The name alone
// decides, so nothing is read. A ref it rejects is another project's, or a
// name that fits no project, and a move leaves it where it is.
func ownsWorkbookRef(keys core.KeySet, ref string) bool {
	if name, found := strings.CutPrefix(ref, taskRefPrefix); found {
		return keys.RequireOwned(name) == nil
	}
	if name, found := strings.CutPrefix(ref, relicRefPrefix); found {
		return keys.OwnsRelic(name)
	}
	return true
}

// verifyMovedRelics proves, after verifyMovedTasks has fetched both places'
// relic refs into their tracking namespaces, that the new place holds every
// operation of every relic the old place holds, or that this checkout holds
// it in a parked relic tip. A relic at the same commit at both places counts
// as identical without reading anything. For any other, the commits of the
// old place's history that neither the new place's history nor a parked tip
// reaches are read, and each operation in them must be found by ID in the
// commits on the other side that the old place's history does not reach,
// except a body merge derived from a save found there (core.RelicPackHeldBy).
// A name under the relic namespace that is not one of this project's relic
// IDs (ownsWorkbookRef) is left out, as verifyMovedTasks leaves such a task
// ref out, and --clean-up leaves it at the old place.
func (r *Repository) verifyMovedRelics(
	ctx context.Context, config core.ProjectConfig, from, to string, result *MoveTasksResult, shortfall *moveShortfall,
) error {
	source, err := r.trackingRefHeads(ctx, relicTrackingRefPrefixFor(from))
	if err != nil {
		return err
	}
	destination, err := r.trackingRefHeads(ctx, relicTrackingRefPrefixFor(to))
	if err != nil {
		return err
	}
	keys, err := r.moveKeySet(ctx, config)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(source))
	var missing []string
	for name := range source {
		if keys.owns(relicRefPrefix + name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	result.Relics, result.RelicsIdentical, result.RelicsCarried, result.RelicsAside = len(names), 0, 0, 0

	var parked map[string][]string
	for _, name := range names {
		have, found := destination[name]
		if found && have == source[name] {
			result.RelicsIdentical++
			continue
		}
		if parked == nil {
			if parked, err = r.parkedRelicTips(ctx); err != nil {
				return err
			}
		}
		others := append([]string{}, parked[name]...)
		if found {
			others = append(others, have)
		}
		lacking, err := r.relicChangesNotHeld(ctx, config, name, source[name], others)
		if err != nil {
			return wrapKeepingCategory(fmt.Sprintf("cannot compare relic %s at %s and %s", name, from, to), err)
		}
		if lacking > 0 {
			missing = append(missing, fmt.Sprintf("relic %s (lacks %d change(s))", name, lacking))
			continue
		}
		result.RelicsCarried++
		// Held only with a parked tip's changes counted: the new place lacks
		// those, as it lacks a task's set-aside edit (Aside).
		if len(parked[name]) > 0 {
			var held []string
			if found {
				held = []string{have}
			}
			alone, err := r.relicChangesNotHeld(ctx, config, name, source[name], held)
			if err != nil {
				return wrapKeepingCategory(fmt.Sprintf("cannot compare relic %s at %s and %s", name, from, to), err)
			}
			if alone > 0 {
				result.RelicsAside++
			}
		}
	}
	shortfall.add(missing, keys.unseen(relicRefPrefix, names, destination))
	return nil
}

// parkedRelicTips is every parked relic tip in this checkout, by relic ID.
func (r *Repository) parkedRelicTips(ctx context.Context) (map[string][]string, error) {
	records, err := r.relicRefRecords(ctx, relicParkedRefPrefix)
	if err != nil {
		return nil, err
	}
	tips := map[string][]string{}
	for _, record := range records {
		relicID, _, found := strings.Cut(strings.TrimPrefix(record.name, relicParkedRefPrefix), "/")
		if found && record.symbolicTarget == "" {
			tips[relicID] = append(tips[relicID], record.objectID)
		}
	}
	return tips, nil
}

// relicChangesNotHeld counts the commits of the relic's history at tip whose
// operations are not all held by the histories at others. A commit others
// reach is held. Any other is held when every operation ID it records is
// held by ID on the other side: recorded by a commit others reach that tip
// does not, or listed as replaced by a checkpoint others reach, since a
// checkpoint holds by ID every operation it lists.
//
// A checkpoint at tip's side is the one operation that records no one's
// change: it stands for the operations it lists. It is held when its own ID
// is held, or when every operation it lists is held, so a checkpoint that was
// superseded without being listed (two compactions of the same history, or
// one a fetch dropped) holds nothing the other side lacks. Every other
// operation, a real change, is held only when the other side records it or
// a checkpoint there lists it, and a commit counts as held when
// core.RelicPackHeldBy says so: a body merge the other side does not record
// is held when the save it merged is, since a replay there merged that save
// itself.
func (r *Repository) relicChangesNotHeld(ctx context.Context, config core.ProjectConfig, relicID, tip string, others []string) (int, error) {
	exclusive := func(include string, exclude []string) ([]string, error) {
		input := include + "\n"
		for _, objectID := range exclude {
			input += "^" + objectID + "\n"
		}
		output, err := r.Git(ctx, []byte(input), "rev-list", "--stdin")
		if err != nil {
			return nil, err
		}
		return strings.Fields(string(output)), nil
	}
	theirs, err := exclusive(tip, others)
	if err != nil || len(theirs) == 0 {
		return 0, err
	}
	held := map[string]struct{}{}
	for _, other := range others {
		commits, err := exclusive(other, []string{tip})
		if err != nil {
			return 0, err
		}
		packs, err := r.relicChainPacks(ctx, config, relicID, commits)
		if err != nil {
			return 0, err
		}
		for _, pack := range packs {
			for _, operation := range pack.Operations {
				held[operation.ID] = struct{}{}
			}
		}
		// A checkpoint can only be a root, so the roots are every checkpoint
		// other reaches, the ones tip reaches too among them.
		roots, err := r.Git(ctx, nil, "rev-list", "--max-parents=0", other)
		if err != nil {
			return 0, err
		}
		rootPacks, err := r.relicChainPacks(ctx, config, relicID, strings.Fields(string(roots)))
		if err != nil {
			return 0, err
		}
		for _, pack := range rootPacks {
			if summary, ok := pack.Checkpoint(); ok {
				for _, id := range summary.CompactedOperations {
					held[id] = struct{}{}
				}
			}
		}
	}
	allHeld := func(ids []string) bool {
		for _, id := range ids {
			if _, found := held[id]; !found {
				return false
			}
		}
		return true
	}
	packs, err := r.relicChainPacks(ctx, config, relicID, theirs)
	if err != nil {
		return 0, err
	}
	lacking := 0
	for _, pack := range packs {
		if summary, ok := pack.Checkpoint(); ok {
			if _, found := held[pack.Operations[0].ID]; !found && !allHeld(summary.CompactedOperations) {
				lacking++
			}
			continue
		}
		if !core.RelicPackHeldBy(pack, func(id string) bool { _, found := held[id]; return found }) {
			lacking++
		}
	}
	return lacking, nil
}

// trackingRefHeads lists one tracking namespace by task ID, without reading
// any object.
func (r *Repository) trackingRefHeads(ctx context.Context, prefix string) (map[string]string, error) {
	output, err := r.Git(ctx, nil, "for-each-ref", "--format=%(objectname) %(refname)", prefix)
	if err != nil {
		return nil, err
	}
	heads := make(map[string]string)
	for _, line := range strings.Split(string(bytes.TrimSpace(output)), "\n") {
		objectID, refName, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		heads[strings.TrimPrefix(refName, prefix)] = objectID
	}
	return heads, nil
}

// CheckMoveDone refuses setup in a checkout whose settings name a tasks
// remote while the place the tasks were in before still holds task refs and
// is not marked as moved: whoever changed the settings has not run
// move-tasks, or it stopped before the mark, and joining now would publish to
// one place while teammates publish to the other. Settings that name no tasks
// remote are checked by the synchronization setup runs (RequireFinishedMove),
// where origin's identity is read anyway, so a project that never moved its
// tasks pays nothing for it.
//
// A tasks remote marked as moved itself is not this check's: every command
// refuses it with the place the tasks are now. Otherwise the place the tasks
// were in before is checked as checkMoveFinished says.
func (r *Repository) CheckMoveDone(ctx context.Context) error {
	tracked, exists, err := r.readConfig()
	if err != nil || !exists || !tracked.TasksRemote.Chosen() {
		return err
	}
	to := tracked.TasksRemote
	destination, found, err := r.remoteIdentityRecord(ctx, to.Name)
	if err != nil {
		return wrapKeepingCategory("cannot read the project identity "+to.Name+" holds to check that the tasks' move there finished", err)
	}
	if found && destination.Moved != nil {
		return nil
	}
	return r.checkMoveFinished(ctx, to, destination.Departed)
}

// RequireFinishedMove makes this handle's synchronizations check, when the
// remote they read records that the tasks left it once and came back, that
// the place they came back from is marked (checkMoveFinished), and refuse
// before publishing anything when it is not. Setup asks for it. The check
// runs only for a remote that records a departure, which a project that never
// moved its tasks has none of.
func (r *Repository) RequireFinishedMove() {
	r.metadataMu.Lock()
	defer r.metadataMu.Unlock()
	r.requireFinishedMove = true
}

func (r *Repository) finishedMoveRequired() bool {
	r.metadataMu.RLock()
	defer r.metadataMu.RUnlock()
	return r.requireFinishedMove
}

// checkMoveFinished refuses when the place the tasks were in before they went
// to to still holds task refs and is not marked as moved. That place is found
// as move-tasks finds it: origin, or where its markers lead, for a place the
// tasks never left (departed is nil); and for one they came back to, the
// place they went when they left it (departed), or where its markers lead.
// Each hop is read through this checkout's remote of the name the marker
// gives, or, when it has none, at the address the marker records.
//
// A place on the way that cannot be read refuses with what to do, because a
// check that skips what it cannot read is the one that lets two places be
// live at once.
func (r *Repository) checkMoveFinished(ctx context.Context, to core.TasksRemoteSetting, departed *TasksMoved) error {
	notMoved := func(place TasksMoved) error {
		return core.TasksRemoteError(core.CategoryNotInitialized,
			core.TasksRemoteRefusal{
				Reason:  core.TasksRemoteNotMoved,
				Remote:  to.Name,
				URL:     to.URL,
				MovedTo: &core.TasksRemoteTarget{Remote: to.Name, URL: to.URL},
				Command: "workbook move-tasks",
			},
			"this project's settings say its tasks are in %s (remote %q), but %s (%s) still holds them and is not marked as moved, "+
				"so the move has not finished; whoever changed tasks-remote in %s runs workbook move-tasks, "+
				"and this checkout runs workbook setup after that",
			to.URL, to.Name, place.Remote, place.URL, configPath)
	}
	place := TasksMoved{Remote: core.DefaultTasksRemote, URL: redactURLCredentials(r.gitRemoteURL(ctx, core.DefaultTasksRemote))}
	if departed != nil {
		place = *departed
	}
	seen := map[string]bool{to.Name: true}
	for hops := 0; ; hops++ {
		if seen[place.Remote] || hops >= movedFollowLimit {
			return notMoved(place)
		}
		seen[place.Remote] = true
		unreadable := func(cause error) error {
			return core.Wrap(core.CategoryOperational,
				fmt.Sprintf("cannot read %s (%s), where this project's tasks were before they went to %s, "+
					"so this checkout cannot check that the move there finished; check that this checkout can reach it "+
					"and run workbook setup again, or, if that repository no longer exists and you know the move finished, "+
					"run workbook setup --no-sync and then workbook sync", place.Remote, place.URL, to.Name),
				cause)
		}
		record, found, err := r.readPlaceIdentity(ctx, place)
		if err != nil {
			return unreadable(err)
		}
		if found && record.Moved != nil {
			if record.Moved.Remote == to.Name {
				return nil
			}
			place = *record.Moved
			continue
		}
		address := place.Remote
		if !r.hasGitRemote(ctx, address) {
			address = place.URL
		}
		listing, err := r.Git(ctx, nil, "ls-remote", "--refs", address, taskRefPrefix+"*")
		if err != nil {
			return unreadable(err)
		}
		if len(listedRefNames(listing)) == 0 {
			return nil
		}
		return notMoved(place)
	}
}

// copyFailure says which place the tasks could not be copied to, and why. A
// command prints only the outermost message of a refusal that is not
// operational, and "cannot copy the tasks" alone names neither the task or
// relic nor the reason, so the reason is said in that message. A refusal about
// the tasks remote is left wrapped: a command finds it by its type and says it
// as written.
func copyFailure(to string, err error) error {
	message := "cannot copy the tasks to " + to
	category := core.CategoryOf(err)
	if category == "" || category == core.CategoryOperational {
		return wrapKeepingCategory(message, err)
	}
	for current := err; current != nil; current = errors.Unwrap(current) {
		if typed, ok := current.(*core.Error); ok && typed.TasksRemote != nil {
			return wrapKeepingCategory(message, err)
		}
	}
	return core.Errorf(category, "%s: %v", message, err)
}

// wrapKeepingCategory adds context to err without changing its exit code.
func wrapKeepingCategory(message string, err error) error {
	category := core.CategoryOf(err)
	if category == "" {
		category = core.CategoryOperational
	}
	return core.Wrap(category, message, err)
}

func (r *Repository) moveStep(step string) error {
	if r.moveStepHook == nil {
		return nil
	}
	return r.moveStepHook(step)
}

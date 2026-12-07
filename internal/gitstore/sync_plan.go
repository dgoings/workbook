package gitstore

import (
	"bytes"
	"context"
	"fmt"

	"github.com/dgoings/workbook/internal/core"
)

type taskHeadPair struct {
	TaskID string
	Local  core.Snapshot
	Remote core.Snapshot
}

type taskHeadRelationship string

const (
	taskHeadsEqual       taskHeadRelationship = "equal"
	taskHeadsLocalAhead  taskHeadRelationship = "local-ahead"
	taskHeadsRemoteAhead taskHeadRelationship = "remote-ahead"
	taskHeadsDiverged    taskHeadRelationship = "diverged"
)

type taskHeadRelationshipResult struct {
	TaskID       string
	Relationship taskHeadRelationship
}

type canonicalRefUpdate struct {
	TaskID   string
	Next     string
	Expected string
	// ParkedRef and ParkedHead retain a reconciliation's orphaned local tip.
	// They ride in the same transaction that moves the canonical ref off that
	// tip, so the commit is never unreachable even momentarily.
	ParkedRef  string
	ParkedHead string
	// OverriddenHead, with ParkedRef, creates the parked ref's side ref
	// (overriddenRefName) at this commit: the replayed commit that applied
	// origin's description over the one the parked tip holds.
	OverriddenHead string
	// NoPark marks a move off the old tip that deliberately keeps nothing of
	// it, as adopting origin's compaction does: parking the tip, or leaving it
	// in the task ref's reflog, would keep the compacted history alive. It
	// excludes ParkedRef, and the caller expires the reflog once the
	// transaction lands.
	NoPark bool
	// DropParked deletes every refs/workbook/reconciled/<id>/* in the same
	// transaction, for the same reason. A person asks for that by hand, after
	// the parked tips have been saved to a bundle unless they declined it.
	DropParked bool
	// DropSettledParked deletes, in the same transaction, only the parked
	// tips whose every edit the task carries at Next: adopting origin's
	// compaction automatically keeps any parked tip that still holds an edit
	// the task lacks, so the edit stays on show until a person dismisses it,
	// at the cost of keeping that much of the compacted history alive.
	DropSettledParked bool
}

// classifyTaskHeadRelationships classifies validated canonical and tracking
// snapshots with at most one Git ancestry walk. It also returns that walk's
// parent graph, which already contains everything reconciliation needs to find
// a divergent task's shared base and local-only commits.
func (r *Repository) classifyTaskHeadRelationships(
	ctx context.Context,
	config core.ProjectConfig,
	pairs []taskHeadPair,
) ([]taskHeadRelationshipResult, map[string][]string, error) {
	graph := map[string][]string{}
	if err := r.verifyIdentity(ctx); err != nil {
		return nil, nil, err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return nil, nil, err
	}
	if err := r.ensureGitObjectIDWidth(ctx); err != nil {
		return nil, nil, err
	}

	results := make([]taskHeadRelationshipResult, len(pairs))
	unequal := make([]taskHeadPair, 0, len(pairs))
	seenTaskIDs := make(map[string]struct{}, len(pairs))
	for i, pair := range pairs {
		if _, duplicate := seenTaskIDs[pair.TaskID]; duplicate {
			return nil, nil, core.Errorf(core.CategoryCorruptData, "task head pairs contain duplicate task ID %q", pair.TaskID)
		}
		seenTaskIDs[pair.TaskID] = struct{}{}
		if err := r.validateClassifiableTaskHead(config, pair.TaskID, pair.Local); err != nil {
			return nil, nil, err
		}
		if err := r.validateClassifiableTaskHead(config, pair.TaskID, pair.Remote); err != nil {
			return nil, nil, err
		}
		if pair.Local.Operation.HistoryGeneration != pair.Remote.Operation.HistoryGeneration {
			return nil, nil, core.Errorf(core.CategoryCorruptData, "task %q heads use different history generations", pair.TaskID)
		}

		results[i].TaskID = pair.TaskID
		if pair.Local.Head == pair.Remote.Head {
			results[i].Relationship = taskHeadsEqual
			continue
		}
		unequal = append(unequal, pair)
	}
	if len(unequal) == 0 {
		return results, graph, nil
	}

	var input bytes.Buffer
	seenHeads := make(map[string]struct{}, len(unequal)*2)
	for _, pair := range unequal {
		for _, head := range []string{pair.Local.Head, pair.Remote.Head} {
			if _, seen := seenHeads[head]; seen {
				continue
			}
			seenHeads[head] = struct{}{}
			fmt.Fprintln(&input, head)
		}
	}
	output, err := r.Git(ctx, input.Bytes(), "rev-list", "--parents", "--stdin")
	if err != nil {
		return nil, nil, core.Wrap(core.CategoryCorruptData, "cannot classify task head relationships", err)
	}
	graph, err = parseParentGraph(output)
	if err != nil {
		return nil, nil, err
	}
	for objectID, parents := range graph {
		if err := r.validateFullObjectID(objectID); err != nil {
			return nil, nil, core.Wrap(core.CategoryCorruptData, "Git returned an invalid parent graph object ID", err)
		}
		for _, parent := range parents {
			if err := r.validateFullObjectID(parent); err != nil {
				return nil, nil, core.Wrap(core.CategoryCorruptData, "Git returned an invalid parent graph object ID", err)
			}
		}
	}
	if err := validateCompleteParentGraph(graph); err != nil {
		return nil, nil, err
	}

	for i, pair := range pairs {
		if results[i].Relationship == taskHeadsEqual {
			continue
		}
		if _, found := graph[pair.Local.Head]; !found {
			return nil, nil, core.Errorf(core.CategoryCorruptData, "Git parent graph omitted local head for task %q", pair.TaskID)
		}
		if _, found := graph[pair.Remote.Head]; !found {
			return nil, nil, core.Errorf(core.CategoryCorruptData, "Git parent graph omitted remote head for task %q", pair.TaskID)
		}
		switch {
		case graphReaches(graph, pair.Remote.Head, pair.Local.Head):
			results[i].Relationship = taskHeadsRemoteAhead
		case graphReaches(graph, pair.Local.Head, pair.Remote.Head):
			results[i].Relationship = taskHeadsLocalAhead
		default:
			results[i].Relationship = taskHeadsDiverged
		}
	}
	return results, graph, nil
}

func validateCompleteParentGraph(graph map[string][]string) error {
	for _, parents := range graph {
		for _, parent := range parents {
			if _, found := graph[parent]; !found {
				return core.Errorf(
					core.CategoryCorruptData,
					"Git parent graph omitted referenced commit %q",
					parent,
				)
			}
		}
	}
	return nil
}

func (r *Repository) validateClassifiableTaskHead(config core.ProjectConfig, taskID string, snapshot core.Snapshot) error {
	if err := r.validateFullObjectID(snapshot.Head); err != nil {
		return core.Wrap(core.CategoryCorruptData, "task head object ID is invalid", err)
	}
	if err := validateTipIdentity(config, taskID, snapshot.Operation, snapshot.State); err != nil {
		return err
	}
	return nil
}

// updateCanonicalRefs atomically creates and compare-and-swaps canonical task
// refs. A transaction failure leaves every requested change unapplied.
func (r *Repository) updateCanonicalRefs(
	ctx context.Context,
	config core.ProjectConfig,
	updates []canonicalRefUpdate,
) error {
	if len(updates) == 0 {
		return nil
	}
	refs, _, err := r.listOwnedTaskRefs(ctx, config, taskRefPrefix)
	if err != nil {
		return err
	}
	return r.updateCanonicalRefsFromValidated(ctx, config, refs, updates)
}

// updateCanonicalRefsFromValidated applies updates planned from one owned-ref
// enumeration. Its refs argument must come from listOwnedTaskRefs, which
// rejects symbolic canonical refs before this transaction is constructed.
func (r *Repository) updateCanonicalRefsFromValidated(
	ctx context.Context,
	config core.ProjectConfig,
	refs []taskRefRecord,
	updates []canonicalRefUpdate,
) error {
	if err := r.verifyIdentity(ctx); err != nil {
		return err
	}
	if err := r.validateRepositoryConfig(config); err != nil {
		return err
	}
	if len(updates) == 0 {
		return nil
	}
	if err := r.ensureGitObjectIDWidth(ctx); err != nil {
		return err
	}

	observed := make(map[string]string, len(refs))
	for _, ref := range refs {
		if _, duplicate := observed[ref.taskID]; duplicate {
			return core.Errorf(core.CategoryCorruptData, "validated canonical refs contain duplicate task ID %q", ref.taskID)
		}
		if err := r.validateFullObjectID(ref.objectID); err != nil {
			return core.Wrap(core.CategoryCorruptData, "validated canonical task ref target is invalid", err)
		}
		observed[ref.taskID] = ref.objectID
	}

	seenTaskIDs := make(map[string]struct{}, len(updates))
	for _, update := range updates {
		if _, duplicate := seenTaskIDs[update.TaskID]; duplicate {
			return core.Errorf(core.CategoryCorruptData, "canonical ref updates contain duplicate task ID %q", update.TaskID)
		}
		seenTaskIDs[update.TaskID] = struct{}{}
		if err := r.validateFullObjectID(update.Next); err != nil {
			return core.Wrap(core.CategoryCorruptData, "canonical task ref target is invalid", err)
		}
		if update.Expected != "" {
			if err := r.validateFullObjectID(update.Expected); err != nil {
				return core.Wrap(core.CategoryCorruptData, "canonical task ref expected target is invalid", err)
			}
		}
		if update.ParkedRef != "" && (update.NoPark || update.DropParked || update.DropSettledParked) {
			return core.Errorf(core.CategoryCorruptData, "canonical ref update for task %q both parks and drops its old tip", update.TaskID)
		}
		if update.ParkedRef != "" {
			if !validParkedRefName(update.TaskID, update.ParkedRef) {
				return core.Errorf(core.CategoryCorruptData, "parked task ref %q does not name task %q", update.ParkedRef, update.TaskID)
			}
			if err := r.validateFullObjectID(update.ParkedHead); err != nil {
				return core.Wrap(core.CategoryCorruptData, "parked task ref target is invalid", err)
			}
		}
		if update.OverriddenHead != "" {
			if update.ParkedRef == "" {
				return core.Errorf(core.CategoryCorruptData, "canonical ref update for task %q records an override without parking", update.TaskID)
			}
			if err := r.validateFullObjectID(update.OverriddenHead); err != nil {
				return core.Wrap(core.CategoryCorruptData, "overridden description target is invalid", err)
			}
		}
		current, found := observed[update.TaskID]
		switch {
		case update.Expected == "" && found:
			return core.Errorf(core.CategoryStaleWrite, "canonical task ref %q appeared after planning", taskRefPrefix+update.TaskID)
		case update.Expected != "" && (!found || current != update.Expected):
			return core.Errorf(core.CategoryStaleWrite, "canonical task ref %q changed after planning", taskRefPrefix+update.TaskID)
		}
	}

	var input bytes.Buffer
	input.WriteString("start\noption no-deref\n")
	for _, update := range updates {
		ref := taskRefPrefix + update.TaskID
		if update.ParkedRef != "" {
			fmt.Fprintf(&input, "create %s %s\n", update.ParkedRef, update.ParkedHead)
			if update.OverriddenHead != "" {
				fmt.Fprintf(&input, "create %s %s\n", overriddenRefName(update.ParkedRef), update.OverriddenHead)
			}
		}
		if update.DropParked || update.DropSettledParked {
			parked, err := r.listParkedRefs(ctx, config, reconciledRefPrefix+update.TaskID+"/")
			if err != nil {
				return err
			}
			if update.DropSettledParked && len(parked) > 0 {
				verdicts, err := r.parkedVerdicts(ctx, config, parked, map[string]string{update.TaskID: update.Next})
				if err != nil {
					return err
				}
				settled := parked[:0:0]
				for _, entry := range parked {
					if verdict, found := verdicts[entry.name]; found && verdict.settled() {
						settled = append(settled, entry)
					}
				}
				parked = settled
			}
			for _, entry := range parked {
				if !validParkedRefName(update.TaskID, entry.name) {
					return core.Errorf(core.CategoryCorruptData, "parked ref %q does not belong to task %s", entry.name, update.TaskID)
				}
				input.WriteString(entry.deleteLines())
			}
		}
		if update.Expected == "" {
			fmt.Fprintf(&input, "create %s %s\n", ref, update.Next)
			continue
		}
		fmt.Fprintf(&input, "update %s %s %s\n", ref, update.Next, update.Expected)
	}
	input.WriteString("prepare\ncommit\n")
	if _, err := r.Git(
		ctx,
		input.Bytes(),
		"update-ref",
		"--no-deref",
		"--create-reflog",
		"-m",
		"workbook: fetch origin",
		"--stdin",
	); err != nil {
		return core.Wrap(core.CategoryStaleWrite, "canonical task refs changed during fetch", err)
	}
	for _, update := range updates {
		if update.ParkedRef != "" || update.DropParked || update.DropSettledParked {
			r.parkedRefsChanged()
			break
		}
	}
	return nil
}

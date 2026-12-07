package syncloop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/testrepo"
)

const probeDeadline = 500 * time.Millisecond

// The request handler shares no lock with the synchronizing goroutine, so a
// watcher wedged on a hung fetch still answers. Without this a command would
// pay the full network timeout before falling back.
func TestStatusAnswersWhileASyncIsBlocked(t *testing.T) {
	release := make(chan struct{})
	syncer := &fakeSyncer{origin: true, block: release}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
	})
	defer close(release)
	waitForOutput(t, output, ReadyPrefix)

	answered := make(chan Status, 1)
	go func() {
		client, err := Dial(directory, probeDeadline)
		if err != nil {
			return
		}
		defer client.Close()
		status, err := client.Status()
		if err != nil {
			return
		}
		answered <- status
	}()

	select {
	case status := <-answered:
		if status.Format != StatusFormat {
			t.Fatalf("status format = %q, want %q", status.Format, StatusFormat)
		}
		if status.Trustworthy(time.Now()) {
			t.Fatal("a watcher that has never completed a sync reported itself trustworthy")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("status did not answer while a synchronization was blocked")
	}
}

func TestBurstOfNudgesCoalescesIntoOneFollowUpSync(t *testing.T) {
	syncer := &fakeSyncer{origin: true}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 150 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	for range 10 {
		nudge(t, directory)
	}
	waitForSyncs(t, syncer, 2)
	time.Sleep(300 * time.Millisecond)

	if got := syncer.syncCount(); got != 2 {
		t.Fatalf("syncs after a burst of 10 nudges = %d, want 2 (the opening sync and one coalesced follow-up)", got)
	}
}

func TestScheduledTickIsSuppressedWhileANudgeIsPending(t *testing.T) {
	syncer := &fakeSyncer{origin: true}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = 20 * time.Millisecond
		options.Quiet = 600 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	nudge(t, directory)
	// A tick can land between the opening synchronization and the watcher
	// taking up the nudge, and that one is not suppressed. Let two intervals
	// pass so any such tick is counted before the sample begins.
	time.Sleep(40 * time.Millisecond)
	before := syncer.syncCount()

	// Sample inside the quiet window. Roughly ten ticks fall in it, and every
	// one must be skipped because a nudged synchronization is already pending.
	time.Sleep(200 * time.Millisecond)
	if got := syncer.syncCount(); got != before {
		t.Fatalf("syncs inside the quiet window went from %d to %d, want none (the ticks suppressed)", before, got)
	}

	// The pending synchronization still has to arrive.
	waitForSyncs(t, syncer, before+1)
}

func TestLoopIsAQuietNoOpWithoutAnOrigin(t *testing.T) {
	syncer := &fakeSyncer{origin: false}
	_, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = 20 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	time.Sleep(150 * time.Millisecond)

	if got := syncer.syncCount(); got != 0 {
		t.Fatalf("syncs with no origin = %d, want 0", got)
	}
	remainder := strings.TrimPrefix(output.String(), output.String()[:strings.IndexByte(output.String(), '\n')+1])
	if strings.TrimSpace(remainder) != "" {
		t.Fatalf("watcher with no origin wrote %q, want only the readiness line", remainder)
	}
}

func TestFinalSyncRunsOnCancellation(t *testing.T) {
	syncer := &fakeSyncer{origin: true}
	ctx, cancel := context.WithCancel(context.Background())
	output := &syncBuffer{}
	directory := t.TempDir()
	finished := make(chan error, 1)
	go func() {
		finished <- Run(ctx, Options{
			CommonGitDir: directory,
			Repository:   syncer,
			Config:       watcherConfig(),
			Interval:     time.Hour,
			Stderr:       output,
			published:    syncer.notePublished,
		})
	}()
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}

	if got := syncer.syncCount(); got != 2 {
		t.Fatalf("syncs = %d, want 2 (the opening sync and the final one)", got)
	}
	if syncer.lastContextErr != nil {
		t.Fatalf("the final sync ran on a cancelled context: %v", syncer.lastContextErr)
	}
}

// A round has no command behind it, so a publication it could not check
// afterwards is written to the watcher's terminal, once, and taken from the
// repository so it reaches nothing else.
func TestRoundWritesAPublicationItCouldNotCheckAfterwards(t *testing.T) {
	syncer := &fakeSyncer{origin: true, warnings: []core.Warning{{
		Code:    core.WarningPublicationUnconfirmed,
		Message: "origin accepted WB-1, but listing it again afterwards failed",
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	output := &syncBuffer{}
	finished := make(chan error, 1)
	go func() {
		finished <- Run(ctx, Options{
			CommonGitDir: t.TempDir(),
			Repository:   syncer,
			Config:       watcherConfig(),
			Interval:     time.Hour,
			Stderr:       output,
			published:    syncer.notePublished,
		})
	}()
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}

	line := "workbook: publication-unconfirmed: origin accepted WB-1, but listing it again afterwards failed"
	if got := strings.Count(output.String(), line); got != 1 {
		t.Fatalf("the watcher wrote the warning %d times, want once:\n%s", got, output.String())
	}
	if left := syncer.PublicationWarnings(); len(left) != 0 {
		t.Fatalf("warnings left with the repository = %v, want none", left)
	}
}

// The final sync is cut loose from the cancellation that ended the watcher,
// not from the values it was started with, so it runs with exactly what every
// earlier sync in the loop ran with.
func TestFinalSyncKeepsTheActingPerson(t *testing.T) {
	syncer := &fakeSyncer{origin: true}
	parent, err := core.WithActor(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(parent)
	output := &syncBuffer{}
	finished := make(chan error, 1)
	go func() {
		finished <- Run(ctx, Options{
			CommonGitDir: t.TempDir(),
			Repository:   syncer,
			Config:       watcherConfig(),
			Interval:     time.Hour,
			Stderr:       output,
			published:    syncer.notePublished,
		})
	}()
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	if got := syncer.syncCount(); got != 2 {
		t.Fatalf("syncs = %d, want 2 (the opening sync and the final one)", got)
	}
	syncer.mu.Lock()
	defer syncer.mu.Unlock()
	if syncer.lastActor != "alice@example.com" {
		t.Fatalf("final sync actor = %q, want the person the watcher was started as", syncer.lastActor)
	}
}

func TestConflictEntryExpiresWhenTheTaskHeadMoves(t *testing.T) {
	const taskID = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	syncer := &fakeSyncer{
		origin:    true,
		heads:     map[string]string{taskID: "head-1"},
		conflicts: []core.Conflict{{TaskID: taskID, Type: core.ConflictDescription, Description: &core.DescriptionConflict{}}},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	if entries := readStatus(t, directory).Conflicts; len(entries) != 1 || entries[0].TaskID != taskID {
		t.Fatalf("conflicts after the reporting sync = %#v, want one for %s", entries, taskID)
	}

	syncer.setConflicts(nil)
	syncer.setHead(taskID, "head-2")
	nudge(t, directory)
	waitForSyncs(t, syncer, 2)

	if entries := readStatus(t, directory).Conflicts; len(entries) != 0 {
		t.Fatalf("conflicts after the task head moved = %#v, want none", entries)
	}
}

// Dismissing a set-aside edit on the board deletes its parked ref and moves
// no tip, so the watcher lets a conflict go when the ref it named is gone,
// and only that conflict: one whose edit is still parked stays for the next
// command to report.
func TestConflictEntryExpiresWhenItsParkedRefIsDismissed(t *testing.T) {
	const dismissed = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	const kept = "WB-01K0M6B8A4FTT8C39MXXYTW7D2"
	syncer := &fakeSyncer{
		origin: true,
		heads:  map[string]string{dismissed: "head-1", kept: "head-1"},
		conflicts: []core.Conflict{
			{TaskID: dismissed, Type: core.ConflictDescription, Description: &core.DescriptionConflict{},
				ParkedRef: "refs/workbook/reconciled/" + dismissed + "/0"},
			{TaskID: kept, Type: core.ConflictDescription, Description: &core.DescriptionConflict{},
				ParkedRef: "refs/workbook/reconciled/" + kept + "/0"},
		},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForPublished(t, syncer, 1)
	if entries := readStatus(t, directory).Conflicts; len(entries) != 2 || entries[0].ParkedRef == "" {
		t.Fatalf("conflicts after the reporting sync = %#v, want two naming their parked refs", entries)
	}

	syncer.setConflicts(nil)
	syncer.dismiss("refs/workbook/reconciled/" + dismissed + "/0")
	nudge(t, directory)
	waitForPublished(t, syncer, 2)

	entries := readStatus(t, directory).Conflicts
	if len(entries) != 1 || entries[0].TaskID != kept {
		t.Fatalf("conflicts after dismissing %s = %#v, want only %s", dismissed, entries, kept)
	}
}

// A command reads the held set, decides, and acknowledges on a second
// connection. A round that replaces the task's conflict in between records one
// nobody has seen, and the acknowledgement of the one that was read must not
// drop it.
func TestAcknowledgementOfAReplacedConflictKeepsTheNewOne(t *testing.T) {
	const taskID = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	set := newConflictSet[ConflictEntry]()
	seen := ConflictEntry{
		Conflict: core.Conflict{TaskID: taskID, Type: core.ConflictDescription,
			ParkedRef: "refs/workbook/reconciled/" + taskID + "/0", Parked: "parked-a"},
		Head: "head-1",
	}
	set.add(seen)
	replacement := ConflictEntry{
		Conflict: core.Conflict{TaskID: taskID, Type: core.ConflictDescription,
			ParkedRef: "refs/workbook/reconciled/" + taskID + "/0", Parked: "parked-b"},
		Head: "head-2",
	}
	set.add(replacement)

	key := seen.Key()
	if set.acknowledge(taskID, &key) {
		t.Fatal("acknowledging the conflict that was read dropped the one that replaced it")
	}
	if held := set.list(); len(held) != 1 || held[0].Parked != "parked-b" {
		t.Fatalf("held = %#v, want the replacement", held)
	}
	key = replacement.Key()
	if !set.acknowledge(taskID, &key) || len(set.list()) != 0 {
		t.Fatalf("acknowledging the held conflict itself left %#v", set.list())
	}

	// A command from before acknowledgements named their entry sends the
	// task alone, and drops whatever the task holds, as it always did.
	set.add(seen)
	if !set.acknowledge(taskID, nil) || len(set.list()) != 0 {
		t.Fatalf("a task-only acknowledgement left %#v", set.list())
	}
}

// The same holds across the socket: an acknowledgement naming an entry the
// task no longer holds leaves the task's current conflict for the next command.
func TestWatcherKeepsAConflictRecordedAfterTheAcknowledgedOneWasRead(t *testing.T) {
	const taskID = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	syncer := &fakeSyncer{
		origin: true,
		heads:  map[string]string{taskID: "head-1"},
		conflicts: []core.Conflict{{TaskID: taskID, Type: core.ConflictDescription, Description: &core.DescriptionConflict{},
			ParkedRef: "refs/workbook/reconciled/" + taskID + "/0", Parked: "parked-a"}},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForPublished(t, syncer, 1)
	read := readStatus(t, directory).Conflicts
	if len(read) != 1 {
		t.Fatalf("held = %#v, want one", read)
	}

	// A round meets a new conflict on the task before the acknowledgement.
	syncer.setHead(taskID, "head-2")
	syncer.setConflicts([]core.Conflict{{TaskID: taskID, Type: core.ConflictDescription, Description: &core.DescriptionConflict{},
		ParkedRef: "refs/workbook/reconciled/" + taskID + "/1", Parked: "parked-b"}})
	nudge(t, directory)
	waitForPublished(t, syncer, 2)

	client, err := Dial(directory, probeDeadline)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	if err := client.AcknowledgeEntry(read[0]); err != nil {
		t.Fatalf("AcknowledgeEntry() error = %v", err)
	}
	client.Close()

	held := readStatus(t, directory).Conflicts
	if len(held) != 1 || held[0].Parked != "parked-b" {
		t.Fatalf("held after acknowledging the replaced conflict = %#v, want the new one", held)
	}
}

func TestAcknowledgementRemovesOneConflict(t *testing.T) {
	const reported = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	const other = "WB-01K0M6B8A4FTT8C39MXXYTW7D2"
	syncer := &fakeSyncer{
		origin: true,
		heads:  map[string]string{reported: "head-1", other: "head-1"},
		conflicts: []core.Conflict{
			{TaskID: reported, Type: core.ConflictDescription, Description: &core.DescriptionConflict{}},
			{TaskID: other, Type: core.ConflictDescription, Description: &core.DescriptionConflict{}},
		},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)
	if entries := readStatus(t, directory).Conflicts; len(entries) != 2 {
		t.Fatalf("conflicts = %#v, want two", entries)
	}

	client, err := Dial(directory, probeDeadline)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	if err := client.Acknowledge(reported); err != nil {
		t.Fatalf("Acknowledge() error = %v", err)
	}
	client.Close()

	entries := readStatus(t, directory).Conflicts
	if len(entries) != 1 || entries[0].TaskID != other {
		t.Fatalf("conflicts after acknowledging %s = %#v, want only %s", reported, entries, other)
	}
}

// A comment-removed report is held apart from the conflicts: a stopping
// conflict on the same task neither hides it nor is hidden by it, it survives
// the task moving on, a second drop on the task is folded into it, an
// acknowledgement of the notice as it was before that drop leaves it, the
// current one's acknowledgement leaves the conflict in place, and a notice
// whose set-aside edit was dismissed expires.
func TestWatcherKeepsADroppedEditReportBesideAConflict(t *testing.T) {
	const taskID = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	dropped := func(index int, operation, body string) core.Conflict {
		parked := fmt.Sprintf("refs/workbook/reconciled/%s/%d", taskID, index)
		return core.Conflict{TaskID: taskID, Type: core.ConflictCommentRemoved, CommentRemoved: &core.CommentRemovedConflict{
			ParkedRef: parked,
			Edits:     []core.DroppedCommentEdit{{CommentID: "C", OperationID: operation, Body: body}},
		}, ParkedRef: parked, Parked: fmt.Sprintf("parked-%d", index)}
	}
	acknowledgeNotice := func(directory string, entry ConflictEntry) {
		t.Helper()
		client, err := Dial(directory, probeDeadline)
		if err != nil {
			t.Fatalf("Dial() error = %v", err)
		}
		defer client.Close()
		if err := client.AcknowledgeNotice(entry); err != nil {
			t.Fatalf("AcknowledgeNotice() error = %v", err)
		}
	}
	syncer := &fakeSyncer{
		origin: true,
		heads:  map[string]string{taskID: "head-1"},
		conflicts: []core.Conflict{
			dropped(0, "O1", "first text"),
			{TaskID: taskID, Type: core.ConflictDescription, Description: &core.DescriptionConflict{}},
		},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForOutput(t, output, "comment edit dropped on "+taskID)
	waitForOutput(t, output, "conflict on "+taskID)

	status := readStatus(t, directory)
	if len(status.Conflicts) != 1 || status.Conflicts[0].Type != core.ConflictDescription {
		t.Fatalf("conflicts = %#v, want the description conflict", status.Conflicts)
	}
	if len(status.Notices) != 1 || status.Notices[0].Type != core.ConflictCommentRemoved {
		t.Fatalf("notices = %#v, want the dropped edit", status.Notices)
	}

	before := status.Notices[0]
	syncer.setConflicts([]core.Conflict{dropped(1, "O2", "second text")})
	syncer.setHead(taskID, "head-2")
	nudge(t, directory)
	waitForSyncs(t, syncer, 2)
	status = readStatus(t, directory)
	if len(status.Conflicts) != 0 {
		t.Fatalf("conflicts after the head moved = %#v, want none", status.Conflicts)
	}
	if len(status.Notices) != 1 || len(status.Notices[0].CommentRemoved.Edits) != 2 {
		t.Fatalf("notices after a second drop = %#v, want both edits in one report", status.Notices)
	}

	acknowledgeNotice(directory, before)
	if status = readStatus(t, directory); len(status.Notices) != 1 {
		t.Fatalf("notices after acknowledging the earlier notice = %#v, want the merged one kept", status.Notices)
	}

	syncer.setConflicts([]core.Conflict{{TaskID: taskID, Type: core.ConflictTombstone, Tombstone: &core.TombstoneConflict{}}})
	nudge(t, directory)
	waitForSyncs(t, syncer, 3)
	status = readStatus(t, directory)
	acknowledgeNotice(directory, status.Notices[0])
	status = readStatus(t, directory)
	if len(status.Notices) != 0 || len(status.Conflicts) != 1 || status.Conflicts[0].Type != core.ConflictTombstone {
		t.Fatalf("after acknowledging the notice: conflicts %#v, notices %#v", status.Conflicts, status.Notices)
	}

	// A new drop whose set-aside edit is then dismissed expires on the next
	// round, though the task has not moved.
	syncer.setConflicts([]core.Conflict{dropped(2, "O3", "third text")})
	nudge(t, directory)
	waitForSyncs(t, syncer, 4)
	if status = readStatus(t, directory); len(status.Notices) != 1 {
		t.Fatalf("notices = %#v, want the third drop", status.Notices)
	}
	syncer.setConflicts(nil)
	syncer.dismiss(fmt.Sprintf("refs/workbook/reconciled/%s/2", taskID))
	nudge(t, directory)
	waitForSyncs(t, syncer, 5)
	if status = readStatus(t, directory); len(status.Notices) != 0 {
		t.Fatalf("notices after the set-aside edit was dismissed = %#v, want none", status.Notices)
	}
}

// A conflict occurs with nobody at the keyboard and vanishes from Git on the
// next fetch, so the watcher's terminal is the only place it is ever observable.
func TestWatcherReportsEachConflictToItsTerminalOnce(t *testing.T) {
	const taskID = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	syncer := &fakeSyncer{
		origin:    true,
		heads:     map[string]string{taskID: "head-1"},
		conflicts: []core.Conflict{{TaskID: taskID, Type: core.ConflictDescription, Description: &core.DescriptionConflict{}}},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForOutput(t, output, "conflict on "+taskID)

	nudge(t, directory)
	waitForSyncs(t, syncer, 2)

	if got := strings.Count(output.String(), "conflict on "+taskID); got != 1 {
		t.Fatalf("conflict reported %d times, want once", got)
	}
}

// relicTestID builds the canonical ULID relic tests name things with, as the
// other packages' helpers of the same name do.
func relicTestID(n int) string {
	return fmt.Sprintf("01M9A%021d", n)
}

func relicTestRelicID(n int) string {
	return core.NewRelicID("WB", relicTestID(600000+n))
}

// A watcher from the previous release does not push relics, so a command that
// handed it a relic change would exit as if the change were published.
func TestStatusFromAnOlderWatcherIsNotTrusted(t *testing.T) {
	status := Status{
		Format:     StatusFormat,
		Version:    1,
		IntervalMS: 5000,
		LastSyncAt: time.Now(),
		LastSyncOK: true,
	}
	if status.Trustworthy(time.Now()) {
		t.Fatal("a version 1 status with a fresh synchronization is trusted")
	}
	status.Version = StatusVersion
	if !status.Trustworthy(time.Now()) {
		t.Fatalf("a version %d status with a fresh synchronization is not trusted", StatusVersion)
	}
}

func relicBodyConflictFor(relicID string) core.RelicConflict {
	return core.RelicConflict{
		RelicID:   relicID,
		Type:      core.RelicConflictBody,
		Part:      relicTestID(1),
		Body:      &core.RelicBodyConflict{Ours: core.RelicBodyVersion{Version: "v-ours"}, Theirs: core.RelicBodyVersion{Version: "v-theirs"}},
		ParkedRef: "refs/workbook/reconciled-relics/" + relicID + "/1",
	}
}

func TestRelicConflictEntryExpiresWhenTheRelicHeadMoves(t *testing.T) {
	relicID := relicTestRelicID(1)
	syncer := &fakeSyncer{
		origin:         true,
		relicHeads:     map[string]string{relicID: "head-1"},
		relicConflicts: []core.RelicConflict{relicBodyConflictFor(relicID)},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForPublished(t, syncer, 1)

	entries := readStatus(t, directory).RelicConflicts
	if len(entries) != 1 || entries[0].RelicID != relicID || entries[0].Head != "head-1" {
		t.Fatalf("relic conflicts after the reporting sync = %#v, want one for %s at head-1", entries, relicID)
	}

	syncer.setRelicConflicts(nil)
	syncer.setRelicHead(relicID, "head-2")
	nudge(t, directory)
	waitForPublished(t, syncer, 2)

	if entries := readStatus(t, directory).RelicConflicts; len(entries) != 0 {
		t.Fatalf("relic conflicts after the relic head moved = %#v, want none", entries)
	}
}

func TestRelicAcknowledgementRemovesOneConflict(t *testing.T) {
	reported, other := relicTestRelicID(1), relicTestRelicID(2)
	const taskID = "WB-01K0M6B8A4FTT8C39MXXYTW7D1"
	syncer := &fakeSyncer{
		origin:         true,
		heads:          map[string]string{taskID: "head-1"},
		conflicts:      []core.Conflict{{TaskID: taskID, Type: core.ConflictDescription, Description: &core.DescriptionConflict{}}},
		relicHeads:     map[string]string{reported: "head-1", other: "head-1"},
		relicConflicts: []core.RelicConflict{relicBodyConflictFor(reported), relicBodyConflictFor(other)},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForPublished(t, syncer, 1)
	if entries := readStatus(t, directory).RelicConflicts; len(entries) != 2 {
		t.Fatalf("relic conflicts = %#v, want two", entries)
	}

	client, err := Dial(directory, probeDeadline)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	if err := client.AcknowledgeRelic(reported); err != nil {
		t.Fatalf("AcknowledgeRelic() error = %v", err)
	}
	client.Close()

	status := readStatus(t, directory)
	if len(status.RelicConflicts) != 1 || status.RelicConflicts[0].RelicID != other {
		t.Fatalf("relic conflicts after acknowledging %s = %#v, want only %s", reported, status.RelicConflicts, other)
	}
	if len(status.Conflicts) != 1 || status.Conflicts[0].TaskID != taskID {
		t.Fatalf("task conflicts after a relic acknowledgement = %#v, want the task's kept", status.Conflicts)
	}
}

// A relic conflict, like a task's, is observable to a person only on the
// watcher's terminal at the moment the watcher meets it, and a warning a
// watcher's synchronization produced reaches no later command at all. What the
// lines quote is written by anyone who can push, so they pass through the
// control-byte filter.
func TestWatcherReportsEachRelicConflictAndWarningToItsTerminalOnce(t *testing.T) {
	relicID := relicTestRelicID(1)
	conflict := relicBodyConflictFor(relicID)
	conflict.Part = "Hostile \x1b[2J\a part"
	syncer := &fakeSyncer{
		origin:         true,
		relicHeads:     map[string]string{relicID: "head-1"},
		relicConflicts: []core.RelicConflict{conflict},
		relicWarnings: []core.Warning{{
			Code:    core.WarningRelicEditOnRemovedPart,
			Message: "relic " + relicID + ": part with title \x1b[2J\a was removed here and edited in another clone",
		}},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForOutput(t, output, "conflict on relic "+relicID)
	waitForOutput(t, output, core.WarningRelicEditOnRemovedPart)

	// The conflict stays on the next synchronization, as a conflict a fetch
	// keeps meeting would; the warning came from one replay and does not.
	syncer.setRelicWarnings(nil)
	nudge(t, directory)
	waitForPublished(t, syncer, 2)

	written := output.String()
	if got := strings.Count(written, "conflict on relic "+relicID); got != 1 {
		t.Fatalf("relic conflict reported %d times, want once:\n%s", got, written)
	}
	if got := strings.Count(written, core.WarningRelicEditOnRemovedPart); got != 1 {
		t.Fatalf("relic warning reported %d times, want once:\n%s", got, written)
	}
	for index := 0; index < len(written); index++ {
		if b := written[index]; b < 0x20 && b != '\t' && b != '\n' {
			t.Fatalf("the watcher's terminal holds byte %#x at %d: %q", b, index, written)
		}
	}
}

// A replay of the configuration ledger can renumber a schema version saved
// here, and a watcher's synchronization is then the only place to say so.
func TestWatcherReportsEachConfigWarningToItsTerminal(t *testing.T) {
	syncer := &fakeSyncer{
		origin: true,
		configWarnings: []core.Warning{{
			Code:    core.WarningRelicSchemaRenumbered,
			Message: "the schema for spec saved here as version 1 is now version 2; a teammate saved version 1 first",
		}},
	}
	_, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, "workbook: "+core.WarningRelicSchemaRenumbered+": the schema for spec")
}

// A failed synchronization reaches the watcher's terminal, which for a board is
// serve's log: once when it starts failing, again when the failure changes,
// and once more when it clears. It is not repeated on every tick, which would
// bury everything else the log says.
func TestWatcherReportsEachDistinctSyncFailureToItsTerminalOnce(t *testing.T) {
	syncer := &fakeSyncer{origin: true, err: errors.New("fatal: origin unreachable")}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForOutput(t, output, "fatal: origin unreachable")
	nudge(t, directory)
	waitForSyncs(t, syncer, 2)
	waitForPublished(t, syncer, 2)
	if got := strings.Count(output.String(), "fatal: origin unreachable"); got != 1 {
		t.Fatalf("the same failure was reported %d times, want once; output = %q", got, output.String())
	}

	syncer.setErr(errors.New("fatal: credential refused"))
	nudge(t, directory)
	waitForOutput(t, output, "workbook: background sync failed: fatal: credential refused")

	syncer.setErr(nil)
	nudge(t, directory)
	waitForOutput(t, output, "workbook: background sync is working again")
	nudge(t, directory)
	waitForSyncs(t, syncer, 5)
	waitForPublished(t, syncer, 5)
	if got := strings.Count(output.String(), "working again"); got != 1 {
		t.Fatalf("the recovery was reported %d times, want once; output = %q", got, output.String())
	}
}

// A ref origin holds that this build cannot read is skipped on every tick, and
// the watcher recorded nothing about it, so `sync --status` reported a healthy
// watcher and no reason to look. The set is the one the last synchronization
// observed rather than an accumulating memory: the tracking mirror is pruned
// against origin each fetch, so a ref that is gone from origin is gone here.
func TestStatusCarriesTheIgnoredRefsTheLastSyncObserved(t *testing.T) {
	const strayRef = "refs/workbook/tasks/EVIL"
	syncer := &fakeSyncer{
		origin:  true,
		ignored: []gitstore.IgnoredRef{{Ref: strayRef, Reason: "the ref does not name one task"}},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	entries := readStatus(t, directory).IgnoredRefs
	if len(entries) != 1 || entries[0].Ref != strayRef {
		t.Fatalf("ignored refs after the reporting sync = %#v, want one entry for %s", entries, strayRef)
	}
	if entries[0].Reason == "" {
		t.Fatalf("ignored ref %#v carries no reason", entries[0])
	}

	syncer.setIgnored(nil)
	nudge(t, directory)
	waitForSyncs(t, syncer, 2)

	if entries := readStatus(t, directory).IgnoredRefs; len(entries) != 0 {
		t.Fatalf("ignored refs after origin no longer holds one = %#v, want none", entries)
	}
}

// The same argument that makes a watcher announce a conflict applies here: it
// synchronizes with nobody present, so its terminal is the only channel by
// which a person learns what origin holds. The line names the ref and why it
// was skipped and stops there, because such a ref may be a newer version's or
// another project's real history.
func TestWatcherReportsEachIgnoredRefToItsTerminalOnce(t *testing.T) {
	const strayRef = "refs/workbook/tasks/EVIL"
	syncer := &fakeSyncer{
		origin:  true,
		ignored: []gitstore.IgnoredRef{{Ref: strayRef, Reason: "the ref does not name one task"}},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForOutput(t, output, strayRef)

	nudge(t, directory)
	waitForSyncs(t, syncer, 2)

	if got := strings.Count(output.String(), strayRef); got != 1 {
		t.Fatalf("ignored ref reported %d times, want once; wrote %q", got, output.String())
	}
	if strings.Contains(output.String(), "--delete") {
		t.Fatalf("watcher advised deleting a ref on origin: %q", output.String())
	}
}

func TestSecondWatcherReportsTheRepositoryIsAlreadyOwned(t *testing.T) {
	syncer := &fakeSyncer{origin: true}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
	})
	waitForOutput(t, output, ReadyPrefix)

	err := Run(context.Background(), Options{
		CommonGitDir: directory,
		Repository:   &fakeSyncer{origin: true},
		Config:       watcherConfig(),
		Interval:     time.Hour,
		Stderr:       &syncBuffer{},
	})
	if !errors.Is(err, ErrWatcherLive) {
		t.Fatalf("second Run() error = %v, want ErrWatcherLive", err)
	}
}

func TestDialReportsNoWatcherWithoutAPointer(t *testing.T) {
	if _, err := Dial(t.TempDir(), probeDeadline); !errors.Is(err, ErrNoWatcher) {
		t.Fatalf("Dial(no pointer) error = %v, want ErrNoWatcher", err)
	}
}

func TestDialReportsNoWatcherForADeadSocket(t *testing.T) {
	directory := t.TempDir()
	published := pointer{
		Format:  PointerFormat,
		Version: PointerVersion,
		Socket:  filepath.Join(directory, "absent.sock"),
		PID:     os.Getpid(),
	}
	if err := writePointer(directory, published); err != nil {
		t.Fatalf("writePointer() error = %v", err)
	}
	if _, err := Dial(directory, probeDeadline); !errors.Is(err, ErrNoWatcher) {
		t.Fatalf("Dial(dead socket) error = %v, want ErrNoWatcher", err)
	}
}

func TestPointerRoundTripsThroughTheRepositoryDirectory(t *testing.T) {
	directory := t.TempDir()
	published := pointer{Format: PointerFormat, Version: PointerVersion, Socket: "/tmp/wb-test.sock", PID: 4211}
	if err := writePointer(directory, published); err != nil {
		t.Fatalf("writePointer() error = %v", err)
	}
	read, err := readPointer(directory)
	if err != nil {
		t.Fatalf("readPointer() error = %v", err)
	}
	if read != published {
		t.Fatalf("readPointer() = %#v, want %#v", read, published)
	}

	if err := os.WriteFile(pointerPath(directory), []byte(`{"format":"other","version":1,"socket":"/x"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := readPointer(directory); err == nil {
		t.Fatal("readPointer(foreign format) error = nil, want a rejection")
	}
}

// --- helpers ---

func watcherConfig() core.ProjectConfig {
	return core.ProjectConfig{Format: "workbook.project", Version: 1, ProjectID: "01K0M6B8A4FTT8C39MXXYTW7D0", Key: "WB"}
}

func startWatcher(t *testing.T, syncer *fakeSyncer, adjust func(*Options)) (string, *syncBuffer) {
	t.Helper()
	directory := t.TempDir()
	output := &syncBuffer{}
	options := Options{
		CommonGitDir: directory,
		Repository:   syncer,
		Config:       watcherConfig(),
		Stderr:       output,
		published:    syncer.notePublished,
	}
	if adjust != nil {
		adjust(&options)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- Run(ctx, options) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Error("watcher did not stop")
		}
	})
	return directory, output
}

func nudge(t *testing.T, directory string) {
	t.Helper()
	client, err := Dial(directory, probeDeadline)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer client.Close()
	if err := client.Nudge(""); err != nil {
		t.Fatalf("Nudge() error = %v", err)
	}
}

func readStatus(t *testing.T, directory string) Status {
	t.Helper()
	client, err := Dial(directory, probeDeadline)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer client.Close()
	status, err := client.Status()
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	return status
}

func waitForOutput(t *testing.T, output *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(output.String(), want) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("watcher never wrote %q; wrote %q", want, output.String())
}

// waitForSyncs waits until the watcher has finished its want-th
// synchronization: the syncer was called and the status that run produced is
// stored. Waiting for the call alone is not enough. Everything a test reads
// afterwards — the status, the conflict set, the terminal, the parking sweeps
// — is written after Sync returns, so a test that looked as soon as the call
// was counted could still see the run before.
func waitForSyncs(t *testing.T, syncer *fakeSyncer, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if syncer.publishedSyncCount() >= want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("watcher finished %d syncs (%d called), want at least %d",
		syncer.publishedSyncCount(), syncer.syncCount(), want)
}

type syncBuffer struct {
	mu       sync.Mutex
	contents bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.contents.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.contents.String()
}

type fakeSyncer struct {
	mu             sync.Mutex
	syncs          int
	publishedSyncs int
	prunes         int
	configPrunes   int
	origin         bool
	block          chan struct{}
	heads          map[string]string
	dismissed      map[string]bool
	conflicts      []core.Conflict
	ignored        []gitstore.IgnoredRef
	err            error
	lastContextErr error
	lastActor      string
	warnings       []core.Warning
	relicHeads     map[string]string
	relicConflicts []core.RelicConflict
	relicWarnings  []core.Warning
	configWarnings []core.Warning
	taskWarnings   []core.Warning
}

func (f *fakeSyncer) PublicationWarnings() []core.Warning {
	f.mu.Lock()
	defer f.mu.Unlock()
	warnings := f.warnings
	f.warnings = nil
	return warnings
}

func (f *fakeSyncer) PackMovedRelicRefs(context.Context) {}

func (f *fakeSyncer) Sync(ctx context.Context, _ core.ProjectConfig) (gitstore.SyncRunResult, error) {
	f.mu.Lock()
	f.syncs++
	f.lastContextErr = ctx.Err()
	f.lastActor, _ = core.ActorFrom(ctx)
	blocker := f.block
	conflicts := append([]core.Conflict{}, f.conflicts...)
	ignored := append([]gitstore.IgnoredRef{}, f.ignored...)
	err := f.err
	relicConflicts := append([]core.RelicConflict{}, f.relicConflicts...)
	relicWarnings := append([]core.Warning{}, f.relicWarnings...)
	configWarnings := append([]core.Warning{}, f.configWarnings...)
	taskWarnings := append([]core.Warning{}, f.taskWarnings...)
	f.mu.Unlock()

	if blocker != nil {
		<-blocker
	}

	// Only the fetch phase names what origin's namespace holds, which is the
	// shape a real run has: the push phase of a run publishes tips fetch already
	// inspected and lists that namespace no second time.
	result := gitstore.SyncRunResult{
		Remote: "origin",
		Fetch: gitstore.SyncResult{
			Remote:         "origin",
			Status:         gitstore.SyncPhaseCompleted,
			Conflicts:      conflicts,
			Ignored:        ignored,
			RelicConflicts: relicConflicts,
			RelicWarnings:  relicWarnings,
			TaskWarnings:   taskWarnings,
		},
		Push: gitstore.SyncResult{Remote: "origin", Status: gitstore.SyncPhaseCompleted},
	}
	if len(configWarnings) > 0 {
		result.Fetch.Config = &gitstore.SyncConfigResult{Status: gitstore.SyncConfigReconciled, Warnings: configWarnings}
	}
	if len(conflicts) > 0 && err == nil {
		err = core.ConflictError(conflicts)
	}
	if len(relicConflicts) > 0 && err == nil {
		err = core.RelicConflictError(relicConflicts)
	}
	return result, err
}

func (f *fakeSyncer) InspectRelicHead(_ context.Context, _ core.ProjectConfig, relicID string) (core.RelicHead, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	head, found := f.relicHeads[relicID]
	if !found {
		return core.RelicHead{}, false, nil
	}
	return core.RelicHead{RelicID: relicID, ObjectID: head}, true, nil
}

func (f *fakeSyncer) setRelicConflicts(conflicts []core.RelicConflict) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relicConflicts = conflicts
}

func (f *fakeSyncer) setRelicWarnings(warnings []core.Warning) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relicWarnings = warnings
}

func (f *fakeSyncer) setTaskWarnings(warnings []core.Warning) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taskWarnings = warnings
}

func (f *fakeSyncer) setRelicHead(relicID, head string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relicHeads[relicID] = head
}

func (f *fakeSyncer) PruneParkedRefs(context.Context, core.ProjectConfig) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prunes++
	return 0, nil
}

func (f *fakeSyncer) PruneParkedConfigRefs(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configPrunes++
	return 0, nil
}

func (f *fakeSyncer) configPruneCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.configPrunes
}

func (f *fakeSyncer) InspectTaskHead(_ context.Context, _ core.ProjectConfig, taskID string) (gitstore.TaskHead, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	head, found := f.heads[taskID]
	if !found {
		return gitstore.TaskHead{}, false, nil
	}
	return gitstore.TaskHead{TaskID: taskID, ObjectID: head}, true, nil
}

// ParkedRefHolds reports every parked ref present until dismiss removes it.
func (f *fakeSyncer) ParkedRefHolds(_ context.Context, _ core.ProjectConfig, _, name, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.dismissed[name], nil
}

func (f *fakeSyncer) dismiss(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dismissed == nil {
		f.dismissed = make(map[string]bool)
	}
	f.dismissed[name] = true
}

func (f *fakeSyncer) HasTasksRemote(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.origin
}

// notePublished is the watcher's published seam: it records how many
// synchronizations had been called when a status was stored, which is how many
// have finished, since the watcher runs one at a time.
func (f *fakeSyncer) notePublished() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.publishedSyncs = f.syncs
}

func (f *fakeSyncer) publishedSyncCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.publishedSyncs
}

func (f *fakeSyncer) syncCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncs
}

func (f *fakeSyncer) setConflicts(conflicts []core.Conflict) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conflicts = conflicts
}

func (f *fakeSyncer) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func waitForPublished(t *testing.T, syncer *fakeSyncer, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for syncer.publishedSyncCount() < want {
		if time.Now().After(deadline) {
			t.Fatalf("published syncs = %d, want %d", syncer.publishedSyncCount(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *fakeSyncer) setIgnored(ignored []gitstore.IgnoredRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ignored = ignored
}

func (f *fakeSyncer) setHead(taskID, head string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heads[taskID] = head
}

// TestChangedRefsSeesARealReconcileThatWasThenPublished is the projection
// refresh gate's hardest case, and it is deliberately driven by a real
// synchronization rather than a hand-built result.
//
// A synthetic result cannot see the bug this guards: a run that reconciles the
// ledger locally and then publishes it reports the publication as its status,
// because publishing is the last thing that happened. A gate that read the
// status alone would conclude nothing moved, in exactly the run where the local
// canonical ref moved the furthest. Only a run that actually did both says
// which fact the result carries.
func TestChangedRefsSeesARealReconcileThatWasThenPublished(t *testing.T) {
	ctx := context.Background()
	first, second, config := watcherSyncRepositories(t)

	// Both clones hold the same ledger.
	writeWatcherConfig(t, first, config, "ready", "todo")
	if _, err := first.Sync(ctx, config); err != nil {
		t.Fatalf("first Sync() error = %v", err)
	}
	if _, err := second.Fetch(ctx, config); err != nil {
		t.Fatalf("second Fetch() error = %v", err)
	}

	// Then both change a different status, so the second clone must replay its
	// own operation onto origin's tip and publish the result.
	writeWatcherConfig(t, first, config, "blocked", "waiting")
	if _, err := first.Sync(ctx, config); err != nil {
		t.Fatalf("first Sync(diverge) error = %v", err)
	}
	writeWatcherConfig(t, second, config, "in-review", "review")

	before := watcherRefValue(t, second, "refs/workbook/config")
	run, err := second.Sync(ctx, config)
	if err != nil {
		t.Fatalf("second Sync() error = %v; result = %#v", err, run)
	}
	if run.Config == nil {
		t.Fatal("Sync() reported no configuration outcome for a run that reconciled and published")
	}
	if got := watcherRefValue(t, second, "refs/workbook/config"); got == before {
		t.Fatalf("the fixture did not move the local ledger: still %q", got)
	}
	if run.Config.Status != gitstore.SyncConfigPublished {
		t.Fatalf("configuration status = %q, want the publication to be the last word", run.Config.Status)
	}
	if !changedRefs(run) {
		t.Fatalf("changedRefs() = false for a run that moved the local ledger and then published it; config = %#v", run.Config)
	}
}

// TestChangedRefsIgnoresAConfigurationOutcomeThatMovedNothing is the other
// half: a run whose only configuration work was on origin's side leaves the
// local ref alone and must not buy a projection refresh.
func TestChangedRefsIgnoresAConfigurationOutcomeThatMovedNothing(t *testing.T) {
	ctx := context.Background()
	first, _, config := watcherSyncRepositories(t)

	writeWatcherConfig(t, first, config, "ready", "todo")
	before := watcherRefValue(t, first, "refs/workbook/config")
	run, err := first.Sync(ctx, config)
	if err != nil {
		t.Fatalf("Sync() error = %v; result = %#v", err, run)
	}
	if run.Config == nil || run.Config.Status != gitstore.SyncConfigPublished {
		t.Fatalf("configuration outcome = %#v, want a publication", run.Config)
	}
	if got := watcherRefValue(t, first, "refs/workbook/config"); got != before {
		t.Fatalf("the local ledger moved during a publication: %q → %q", before, got)
	}
	if changedRefs(run) {
		t.Fatalf("changedRefs() = true for a run that only published; config = %#v", run.Config)
	}

	quiet := gitstore.SyncRunResult{
		Fetch: gitstore.SyncResult{Tasks: []gitstore.SyncTaskResult{{Status: gitstore.SyncUnchanged}}},
		Push:  gitstore.SyncResult{Tasks: []gitstore.SyncTaskResult{{Status: gitstore.SyncUpToDate}}},
	}
	if changedRefs(quiet) {
		t.Fatal("changedRefs() = true for a run that moved nothing")
	}
}

// TestEverySynchronizationSweepsBothParkingNamespaces is the production caller
// the configuration ledger's retention bound needs.
//
// Pruning inside a configuration write bounds retention only for a clone that
// keeps changing statuses. A clone that reconciles the ledger and then never
// touches a status again keeps every tip it ever orphaned, so the bound is only
// a bound if something else sweeps — and the watcher is the something else, on
// the same tick that sweeps the task parks.
func TestEverySynchronizationSweepsBothParkingNamespaces(t *testing.T) {
	syncer := &fakeSyncer{origin: true}
	_, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
	})
	waitForOutput(t, output, ReadyPrefix)
	waitForSyncs(t, syncer, 1)

	if got := syncer.configPruneCount(); got != 1 {
		t.Fatalf("configuration parking sweeps = %d, want one per synchronization", got)
	}
}

// watcherSyncRepositories builds a bare origin and two clones of one Workbook
// project. The loop's own tests use fakes, but a gate over a real
// synchronization result has to be handed a real one.
func watcherSyncRepositories(t *testing.T) (*gitstore.Repository, *gitstore.Repository, core.ProjectConfig) {
	t.Helper()
	ctx := context.Background()
	bare := filepath.Join(t.TempDir(), "origin.git")
	watcherGit(t, t.TempDir(), "init", "--bare", "--quiet", bare)
	watcherGit(t, bare, "config", "receive.autogc", "false")
	watcherGit(t, bare, "config", "gc.auto", "0")
	watcherGit(t, bare, "config", "maintenance.auto", "false")

	seedPath := testrepo.New(t)
	watcherGit(t, seedPath, "branch", "-M", "main")
	seed, err := gitstore.Open(ctx, seedPath)
	if err != nil {
		t.Fatal(err)
	}
	config, _, err := seed.Init(ctx, "WB", core.CryptoULIDSource{})
	if err != nil {
		t.Fatal(err)
	}
	watcherGit(t, seedPath, "add", ".workbook/config.json")
	watcherGit(t, seedPath, "commit", "--quiet", "-m", "Initialize Workbook")
	watcherGit(t, seedPath, "remote", "add", "origin", bare)
	watcherGit(t, seedPath, "push", "--quiet", "-u", "origin", "main")
	watcherGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return watcherClone(t, bare), watcherClone(t, bare), config
}

func watcherClone(t *testing.T, bare string) *gitstore.Repository {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clone")
	watcherGit(t, t.TempDir(), "clone", "--quiet", bare, path)
	watcherGit(t, path, "config", "user.name", "Workbook Test")
	watcherGit(t, path, "config", "user.email", "workbook@example.test")
	// A synchronization's fetch lets Git run its automatic maintenance, which
	// detaches and can still be writing in the clone when t.TempDir removes
	// it.
	watcherGit(t, path, "config", "maintenance.auto", "false")
	repository, err := gitstore.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

func writeWatcherConfig(t *testing.T, repository *gitstore.Repository, config core.ProjectConfig, from, to core.Status) {
	t.Helper()
	if _, err := repository.WriteConfigOperation(context.Background(), config, core.CryptoULIDSource{},
		[]core.ConfigOperation{{Type: core.ConfigStatusRename, From: from, To: to}}, ""); err != nil {
		t.Fatalf("WriteConfigOperation(%s → %s) error = %v", from, to, err)
	}
}

func watcherRefValue(t *testing.T, repository *gitstore.Repository, ref string) string {
	t.Helper()
	return watcherGit(t, repository.Root, "rev-parse", "--verify", ref)
}

func watcherGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimRight(string(output), "\r\n")
}

// A merge a watcher's synchronization made is made once, so its terminal is the
// one place it is said, and no later round says it again.
func TestWatcherReportsEachMergedDescriptionToItsTerminal(t *testing.T) {
	syncer := &fakeSyncer{
		origin:       true,
		taskWarnings: []core.Warning{core.DescriptionMergedWarning("WB-01K0M6B8A4FTT8C39MXXYTW7C1", "origin")},
	}
	directory, output := startWatcher(t, syncer, func(options *Options) {
		options.Interval = time.Hour
		options.Quiet = 10 * time.Millisecond
	})
	line := "workbook: " + core.WarningDescriptionMerged + ": task WB-01K0M6B8A4FTT8C39MXXYTW7C1: the description was changed"
	waitForOutput(t, output, line)

	syncer.setTaskWarnings(nil)
	nudge(t, directory)
	waitForPublished(t, syncer, 2)
	if got := strings.Count(output.String(), line); got != 1 {
		t.Fatalf("the merge was reported %d times, want once:\n%s", got, output.String())
	}
}

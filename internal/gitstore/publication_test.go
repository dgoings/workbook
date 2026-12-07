package gitstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/testrepo"
)

// repeatOperation makes the task's ref a commit that records the operation
// its tip already records: the tip's own tree, again, on top of the tip. A
// projection reads the repeat as a delivery it already applied, so nothing
// before the publication notices it.
func repeatOperation(t *testing.T, repo *Repository, taskID string) (tip, repeat string) {
	t.Helper()
	tip = refValue(t, repo, taskRefPrefix+taskID)
	tree := syncGit(t, repo.Root, "rev-parse", tip+"^{tree}")
	repeat = syncGit(t, repo.Root, "-c", "commit.gpgsign=false", "commit-tree", tree, "-p", tip, "-m", "workbook: repeated operation")
	syncGit(t, repo.Root, "update-ref", taskRefPrefix+taskID, repeat, tip)
	return tip, repeat
}

func requireRepeatNamed(t *testing.T, detail, tip, repeat string) {
	t.Helper()
	for _, want := range []string{"recorded by commit " + tip, "again by commit " + repeat, "workbook validate"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q lacks %q", detail, want)
		}
	}
}

// A history that records one operation ID twice reaches no remote by any
// publication path, and the task beside it is still published. Workbook does
// not write such a history; this is the check that holds whatever did.
func TestPublicationWithholdsAHistoryThatRecordsAnOperationTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, path := range []string{"Push", "PushTask", "Sync"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			repo, _, config := syncRepositories(t)
			repeated := createSyncTask(t, repo, config, "Repeated")
			updateSyncTask(t, repo, config, repeated.ID, "Repeated, edited")
			beside := createSyncTask(t, repo, config, "Beside")
			if _, err := repo.Push(ctx, config); err != nil {
				t.Fatal(err)
			}
			published := remoteRefValue(t, repo, taskRefPrefix+repeated.ID)
			updateSyncTask(t, repo, config, beside.ID, "Beside, edited")
			tip, repeat := repeatOperation(t, repo, repeated.ID)
			if _, err := syncService(repo, config).Show(ctx, repeated.ID); err != nil {
				t.Fatalf("the repeat no longer projects, so this test no longer reaches the publication check: %v", err)
			}

			switch path {
			case "Push":
				result, err := repo.Push(ctx, config)
				if err == nil {
					t.Fatalf("Push error = nil; result = %#v", result)
				}
				assertSyncOutcome(t, result, repeated.ID, SyncInvalid)
				assertSyncOutcome(t, result, beside.ID, SyncPublished)
				requireRepeatNamed(t, taskResult(t, result, repeated.ID).Detail, tip, repeat)
			case "PushTask":
				result, err := repo.PushTask(ctx, config, repeated.ID)
				if err == nil || !strings.Contains(err.Error(), "was not published") {
					t.Fatalf("PushTask = (%#v, %v), want it withheld", result, err)
				}
				requireRepeatNamed(t, result.Detail, tip, repeat)
				if _, err := repo.PushTask(ctx, config, beside.ID); err != nil {
					t.Fatal(err)
				}
			case "Sync":
				result, err := repo.Sync(ctx, config)
				if err == nil {
					t.Fatalf("Sync error = nil; result = %#v", result)
				}
				assertSyncOutcome(t, result.Push, repeated.ID, SyncInvalid)
				assertSyncOutcome(t, result.Push, beside.ID, SyncPublished)
				requireRepeatNamed(t, taskResult(t, result.Push, repeated.ID).Detail, tip, repeat)
			}
			if got := remoteRefValue(t, repo, taskRefPrefix+repeated.ID); got != published {
				t.Fatalf("%s published the repeated history: origin moved from %s to %s", path, published, got)
			}
			if got, want := remoteRefValue(t, repo, taskRefPrefix+beside.ID), refValue(t, repo, taskRefPrefix+beside.ID); got != want {
				t.Fatalf("%s did not publish the task beside it: origin %s, local %s", path, got, want)
			}
		})
	}
}

func taskResult(t *testing.T, result SyncResult, taskID string) SyncTaskResult {
	t.Helper()
	for _, item := range result.Tasks {
		if item.TaskID == taskID {
			return item
		}
	}
	t.Fatalf("result has no task %s: %#v", taskID, result)
	return SyncTaskResult{}
}

// A long-lived handle that published to origin before the move, as a running
// board's does, asks origin again before its next publication instead of
// trusting what it saw then, and publishes nothing to the marked old place.
func TestPushTaskOnAHandleThatPublishedBeforeTheMoveAsksAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMoveFixture(t, testrepo.FormatSHA1)
	task := createSyncTask(t, fixture.second, fixture.stale, "Published before the move")
	if _, err := fixture.second.PushTask(ctx, fixture.stale, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.first.MoveTasks(ctx, fixture.config, MoveTasksOptions{}); err != nil {
		t.Fatal(err)
	}
	before := syncGit(t, fixture.origin, "for-each-ref", "--format=%(refname) %(objectname)", taskRefPrefix)

	updateSyncTask(t, fixture.second, fixture.stale, task.ID, "Saved after the move")
	_, err := fixture.second.PushTask(ctx, fixture.stale, task.ID)
	refusal, found := core.TasksRemoteRefusalOf(err)
	if !found || refusal.Reason != core.TasksRemoteMoved {
		t.Fatalf("PushTask after the move = %v, want the moved refusal", err)
	}
	if after := syncGit(t, fixture.origin, "for-each-ref", "--format=%(refname) %(objectname)", taskRefPrefix); after != before {
		t.Fatalf("the handle published to the marked old place:\nbefore %s\nafter  %s", before, after)
	}
}

// The warning for a publication that could not be checked afterwards carries
// Git's reason, and no credential from any address in it: Git leaves the
// userinfo in some of its messages.
func TestPublicationUnconfirmedWarningCarriesNoCredential(t *testing.T) {
	t.Parallel()
	repo := &Repository{}
	repo.noteUnconfirmed("tasks", []string{"W-1"}, false, errors.New(
		"git ls-remote failed: error: no DAV locking support on https://reviewer:s3cr3t@git.example/team/tasks.git/"))
	warnings := repo.PublicationWarnings()
	if len(warnings) != 1 || warnings[0].Code != core.WarningPublicationUnconfirmed {
		t.Fatalf("warnings = %+v, want one unconfirmed publication", warnings)
	}
	message := warnings[0].Message
	if strings.Contains(message, "s3cr3t") || strings.Contains(message, "reviewer") {
		t.Fatalf("warning %q carries the credential", message)
	}
	if !strings.Contains(message, "no DAV locking support on https://git.example/team/tasks.git/") {
		t.Fatalf("warning %q lacks Git's reason", message)
	}
	if again := repo.PublicationWarnings(); len(again) != 0 {
		t.Fatalf("warnings asked for again = %+v, want none", again)
	}
}

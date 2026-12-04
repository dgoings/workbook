package perf

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The listing shim must pass a rev-list through unchanged and record what it
// was given and printed, counting neither -C's directory nor an option as a
// tip.
func TestListingShimRecordsWhatRevListWasAskedToList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	repository := filepath.Join(root, "repository")
	if err := runFixtureGitInRoot(ctx, repository, "init", "--quiet", repository); err != nil {
		t.Fatal(err)
	}
	var commits []string
	for range 3 {
		if err := runFixtureGit(ctx, "-C", repository, "-c", "user.name=B", "-c", "user.email=b@example.invalid",
			"commit", "--quiet", "--allow-empty", "-m", "c"); err != nil {
			t.Fatal(err)
		}
		head, err := fixtureRevision(ctx, repository, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		commits = append(commits, head)
	}
	shim, err := writeListingShim(filepath.Join(root, "shim"))
	if err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "listing.log")
	command := exec.Command(shim, "-C", repository, "rev-list", "--parents", "--stdin")
	command.Env = append(os.Environ(), "WORKBOOK_BENCH_REAL_GIT="+realGit, "WORKBOOK_BENCH_LISTING_LOG="+log)
	command.Stdin = strings.NewReader(commits[2] + "\n^" + commits[0] + "\n")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("shim rev-list: %v", err)
	}
	want := commits[2] + " " + commits[1] + "\n" + commits[1] + " " + commits[0] + "\n"
	if string(output) != want {
		t.Fatalf("shim output = %q, want Git's %q", output, want)
	}
	contents, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	listing, err := parseListingLog(bytes.NewReader(contents))
	if err != nil {
		t.Fatal(err)
	}
	if listing != (LongHistoryListing{RevListCalls: 1, Tips: 1, Exclusions: 1, ListedCommits: 2}) {
		t.Fatalf("listing = %+v from log %q, want one call of one tip and one exclusion listing two commits", listing, contents)
	}
}

package scripts_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The desktop app publishes two releases from one run: the versioned one, which
// is the record of what shipped, and desktop-latest, the rolling one the
// download links and the updater point at. Both have to end up holding the same
// build, and the rolling one must never move ahead of a versioned release that
// failed to publish.
func TestPublishDesktopReleaseCreatesTheVersionedReleaseThenTheRollingOne(t *testing.T) {
	t.Parallel()
	clone, remote := newDesktopReleaseRepository(t, "desktop-v0.6.0")
	distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)
	releasedCommit := gitOutput(t, clone, "rev-parse", "HEAD")

	output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, nil,
		"desktop-v0.6.0", distribution, "dgoings/workbook", "--bundles", "v0.6.0",
	)
	if err != nil {
		t.Fatalf("publish desktop release: %v\n%s", err, output)
	}

	log := readFakeGitHubLog(t, fakeGitHub)
	createLine := fakeGitHubLine(t, log, "release create desktop-v0.6.0")
	// Production mutation: creating the release without --verify-tag would
	// publish a tag GitHub invents on the spot, naming a commit nobody built;
	// creating it without --draft would publish it before the assets landed.
	for _, want := range []string{"--verify-tag", "--draft", "--title Workbench desktop-v0.6.0"} {
		if !strings.Contains(createLine, want) {
			t.Errorf("create line = %q, want it to contain %q", createLine, want)
		}
	}
	// The CLI the build bundles is otherwise unanswerable from the page.
	if !strings.Contains(createLine, "bundling Workbook v0.6.0") {
		t.Errorf("create line = %q, want the bundled CLI named in the notes", createLine)
	}
	editLine := fakeGitHubLine(t, log, "release edit desktop-v0.6.0")
	if !strings.Contains(editLine, "--draft=false") {
		t.Errorf("edit line = %q, want the draft published", editLine)
	}
	// Production mutation: refreshing the rolling release before the versioned
	// one is published would point every download at a draft.
	if strings.Index(log, "release create desktop-latest") < strings.Index(log, "release edit desktop-v0.6.0") {
		t.Errorf("rolling release was refreshed before the versioned one was published:\n%s", log)
	}
	// Production mutation: creating the rolling release without --verify-tag
	// would let GitHub invent desktop-latest on a commit of its own choosing
	// whenever the force-push of that tag had not landed.
	rollingCreateLine := fakeGitHubLine(t, log, "release create desktop-latest")
	if !strings.Contains(rollingCreateLine, "--verify-tag") {
		t.Errorf("rolling create line = %q, want --verify-tag", rollingCreateLine)
	}
	// Production mutation: leaving the rolling tag where it was would serve the
	// previous build from a release page announcing this one.
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != releasedCommit {
		t.Errorf("remote desktop-latest points at %s, want the released commit %s", got, releasedCommit)
	}
	for _, name := range desktopAssetNames() {
		for _, release := range []string{"desktop-v0.6.0", "desktop-latest"} {
			if _, statErr := os.Stat(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, release), name)); statErr != nil {
				t.Errorf("%s is missing from %s: %v", name, release, statErr)
			}
		}
	}
}

// desktop-latest is what the site's download links and every installed app's
// updater read, so a candidate publishes its own versioned release, flagged as
// a pre-release, and nothing else: moving the rolling release would hand an rc
// to everyone as a finished build.
func TestPublishDesktopReleaseLeavesTheRollingReleaseAloneForACandidate(t *testing.T) {
	t.Parallel()
	clone, remote := newReleaseRepository(t)
	runCommand(t, clone, nil, "git", "tag", "--annotate", "desktop-v0.7.2", "--message", "Workbench desktop-v0.7.2")
	commitFile(t, clone, "newer.txt", "newer work\n")
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "main")
	runCommand(t, clone, nil, "git", "tag", "--annotate", "desktop-v1.0.0-rc1", "--message", "Workbench desktop-v1.0.0-rc1")
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "refs/tags/desktop-v0.7.2", "refs/tags/desktop-v1.0.0-rc1")
	stableCommit := gitOutput(t, clone, "rev-parse", "desktop-v0.7.2^{commit}")
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	if output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, nil,
		"desktop-v0.7.2", writeDesktopFixture(t, "", desktopAssetNames()...), "dgoings/workbook",
	); err != nil {
		t.Fatalf("publish stable desktop release: %v\n%s", err, output)
	}
	rollingAssetBefore, err := os.ReadFile(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-latest"), "latest-mac.yml"))
	if err != nil {
		t.Fatalf("read rolling asset: %v", err)
	}
	logBefore := readFakeGitHubLog(t, fakeGitHub)

	// The candidate's build differs byte for byte, so an upload would show.
	candidate := t.TempDir()
	for _, name := range desktopAssetNames() {
		writeDesktopFile(t, candidate, name, name+" from desktop-v1.0.0-rc1\n")
	}
	// Twice: the first run creates the versioned release, and the second is
	// the dispatched rerun that found it already published.
	for run := 1; run <= 2; run++ {
		output, err := runPublishDesktopRelease(
			t, clone, fakeBin, fakeGitHub, nil,
			"desktop-v1.0.0-rc1", candidate, "dgoings/workbook",
		)
		if err != nil {
			t.Fatalf("publish desktop pre-release run %d: %v\n%s", run, err, output)
		}
		if !strings.Contains(output, "desktop-v1.0.0-rc1 is a pre-release; leaving desktop-latest on the newest stable release") {
			t.Errorf("run %d output = %q, want it to say why desktop-latest was left alone", run, output)
		}
	}

	log := strings.TrimPrefix(readFakeGitHubLog(t, fakeGitHub), logBefore)
	// Production mutation: refreshing the rolling release for a candidate, as
	// this script once did, serves the rc from every download link and to
	// every installed copy's update check.
	if strings.Contains(log, "desktop-latest") {
		t.Errorf("a candidate touched desktop-latest:\n%s", log)
	}
	if count := strings.Count(log, "release create desktop-v1.0.0-rc1 "); count != 1 {
		t.Errorf("versioned release create count = %d, want one; log:\n%s", count, log)
	}
	// The flag is stated when the draft is created and again when it is
	// published, because gh patches only the flags it is given.
	for _, prefix := range []string{
		"release create desktop-v1.0.0-rc1",
		"release edit desktop-v1.0.0-rc1",
	} {
		if line := fakeGitHubLine(t, log, prefix); !strings.Contains(line, "--prerelease") {
			t.Errorf("%q line = %q, want the pre-release flag", prefix, line)
		}
	}
	// No --bundles, so the notes say only what the release is.
	if createLine := fakeGitHubLine(t, log, "release create desktop-v1.0.0-rc1"); strings.Contains(createLine, "bundling") {
		t.Errorf("create line = %q, want no bundled CLI named without --bundles", createLine)
	}
	if state, readErr := os.ReadFile(fakeReleaseStatePath(fakeGitHub, "desktop-v1.0.0-rc1")); readErr != nil || strings.TrimSpace(string(state)) != "published" {
		t.Errorf("candidate release state = %q (%v), want published", state, readErr)
	}
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != stableCommit {
		t.Errorf("remote desktop-latest points at %s, want the stable release's commit %s", got, stableCommit)
	}
	rollingAssetAfter, err := os.ReadFile(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-latest"), "latest-mac.yml"))
	if err != nil {
		t.Fatalf("read rolling asset: %v", err)
	}
	if string(rollingAssetAfter) != string(rollingAssetBefore) {
		t.Errorf("desktop-latest asset changed from %q to %q", rollingAssetBefore, rollingAssetAfter)
	}
}

// A candidate that is the first desktop release of all still does not create
// the rolling release: an address nobody has been given yet must not start out
// serving an rc.
func TestPublishDesktopReleaseDoesNotCreateTheRollingReleaseForACandidate(t *testing.T) {
	t.Parallel()
	clone, remote := newDesktopReleaseRepository(t, "desktop-v0.6.0-rc1")
	distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	if output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, nil,
		"desktop-v0.6.0-rc1", distribution, "dgoings/workbook",
	); err != nil {
		t.Fatalf("publish desktop pre-release: %v\n%s", err, output)
	}

	if log := readFakeGitHubLog(t, fakeGitHub); strings.Contains(log, "desktop-latest") {
		t.Errorf("a candidate touched desktop-latest:\n%s", log)
	}
	if tags := gitOutput(t, remote, "tag", "--list", "desktop-latest"); tags != "" {
		t.Errorf("remote has a desktop-latest tag after a candidate: %q", tags)
	}
}

// The stable release that follows a candidate moves the rolling release as any
// newest stable release does, and clears the pre-release flag: a rolling
// release flagged by a candidate published before candidates stopped moving it
// would otherwise stay hidden behind "pre-release" for good.
func TestPublishDesktopReleaseMovesTheRollingReleaseForTheStableReleaseAfterACandidate(t *testing.T) {
	t.Parallel()
	clone, remote := newReleaseRepository(t)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	// Each release is tagged and published before the next exists, as they are
	// in life: the tags a run can see decide what it treats as the newest.
	for _, tag := range []string{"desktop-v0.7.2", "desktop-v1.0.0-rc1", "desktop-v1.0.0"} {
		commitFile(t, clone, tag+".txt", "work for "+tag+"\n")
		runCommand(t, clone, nil, "git", "tag", "--annotate", tag, "--message", "Workbench "+tag)
		runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "main", "refs/tags/"+tag)
		distribution := t.TempDir()
		for _, name := range desktopAssetNames() {
			writeDesktopFile(t, distribution, name, name+" from "+tag+"\n")
		}
		if output, err := runPublishDesktopRelease(
			t, clone, fakeBin, fakeGitHub, nil,
			tag, distribution, "dgoings/workbook",
		); err != nil {
			t.Fatalf("publish %s: %v\n%s", tag, err, output)
		}
	}
	stableCommit := gitOutput(t, clone, "rev-parse", "desktop-v1.0.0^{commit}")

	log := readFakeGitHubLog(t, fakeGitHub)
	rollingEditLine := fakeGitHubLine(t, log, "release edit desktop-latest")
	if !strings.Contains(rollingEditLine, "--prerelease=false") {
		t.Errorf("rolling edit line = %q, want the pre-release flag cleared for a stable release", rollingEditLine)
	}
	if !strings.Contains(rollingEditLine, "Rolling release; currently desktop-v1.0.0.") {
		t.Errorf("rolling edit line = %q, want the notes to name the current release", rollingEditLine)
	}
	if line := fakeGitHubLine(t, log, "release create desktop-v1.0.0 "); strings.Contains(line, "--prerelease") {
		t.Errorf("create line = %q, want no pre-release flag on a stable release", line)
	}
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != stableCommit {
		t.Errorf("remote desktop-latest points at %s, want the stable release's commit %s", got, stableCommit)
	}
	rollingAsset, err := os.ReadFile(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-latest"), "latest-mac.yml"))
	if err != nil {
		t.Fatalf("read rolling asset: %v", err)
	}
	if want := "latest-mac.yml from desktop-v1.0.0\n"; string(rollingAsset) != want {
		t.Errorf("desktop-latest asset = %q, want %q", rollingAsset, want)
	}
}

// The workflow can be rerun over the same artifacts, so an identical rerun has
// to be a no-op on the versioned release and still refresh the rolling one:
// re-creating the release would fail, and skipping the refresh would leave the
// rolling release behind after a transient failure part-way through.
func TestPublishDesktopReleaseRerunsWithIdenticalAssetsWithoutRecreatingTheRelease(t *testing.T) {
	t.Parallel()
	clone, remote := newDesktopReleaseRepository(t, "desktop-v0.6.0")
	distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)
	releasedCommit := gitOutput(t, clone, "rev-parse", "HEAD")

	for run := 0; run < 2; run++ {
		if output, err := runPublishDesktopRelease(
			t, clone, fakeBin, fakeGitHub, nil,
			"desktop-v0.6.0", distribution, "dgoings/workbook",
		); err != nil {
			t.Fatalf("publish desktop release run %d: %v\n%s", run+1, err, output)
		}
	}

	log := readFakeGitHubLog(t, fakeGitHub)
	// Production mutation: creating the versioned release on every run would
	// fail the rerun, and replacing its assets would change what someone has
	// already downloaded.
	if count := strings.Count(log, "release create desktop-v"); count != 1 {
		t.Errorf("versioned release create count = %d, want exactly one across two runs; log:\n%s", count, log)
	}
	if !strings.Contains(log, "release upload desktop-latest") {
		t.Errorf("gh log = %q, want the rolling release refreshed on the rerun", log)
	}
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != releasedCommit {
		t.Errorf("remote desktop-latest points at %s, want the released commit %s", got, releasedCommit)
	}
}

// Assets that differ from the published ones mean the rerun is not the same
// build. Uploading them would rewrite a release people have downloaded, so the
// run stops before touching anything.
func TestPublishDesktopReleaseRefusesARerunWithChangedAssets(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name        string
		tamper      func(t *testing.T, distribution string)
		wantMessage string
	}{{
		name: "changed bytes",
		tamper: func(t *testing.T, distribution string) {
			writeDesktopFile(t, distribution, "Workbench-arm64.dmg", "a different build\n")
		},
		wantMessage: "does not match existing release asset",
	}, {
		name: "an asset the release does not have",
		tamper: func(t *testing.T, distribution string) {
			writeDesktopFile(t, distribution, "Workbench-extra.dmg", "an asset the release does not have\n")
		},
		wantMessage: "existing release is missing asset Workbench-extra.dmg",
	}, {
		name: "an asset this build does not have",
		// A blockmap, so the rerun reaches the comparison at all: a required
		// name removed here is refused by the missing-asset gate first, which
		// is a different refusal covered on its own below.
		tamper: func(t *testing.T, distribution string) {
			if err := os.Remove(filepath.Join(distribution, "Workbench-arm64.dmg.blockmap")); err != nil {
				t.Fatalf("remove asset: %v", err)
			}
		},
		wantMessage: "existing release has unexpected asset Workbench-arm64.dmg.blockmap",
	}} {
		t.Run(testCase.name, func(t *testing.T) {
			clone, _ := newDesktopReleaseRepository(t, "desktop-v0.6.0")
			distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
			fakeBin, fakeGitHub := newFakeGitHubCLI(t)

			if output, err := runPublishDesktopRelease(
				t, clone, fakeBin, fakeGitHub, nil,
				"desktop-v0.6.0", distribution, "dgoings/workbook",
			); err != nil {
				t.Fatalf("publish desktop release: %v\n%s", err, output)
			}
			testCase.tamper(t, distribution)

			output, err := runPublishDesktopRelease(
				t, clone, fakeBin, fakeGitHub, nil,
				"desktop-v0.6.0", distribution, "dgoings/workbook",
			)
			if err == nil {
				t.Fatalf("mismatched rerun succeeded; output = %q", output)
			}
			if !strings.Contains(output, testCase.wantMessage) {
				t.Errorf("output = %q, want %q", output, testCase.wantMessage)
			}
			// Production mutation: a refusal that still refreshed the rolling
			// release would publish the very build it just rejected.
			if log := readFakeGitHubLog(t, fakeGitHub); strings.Contains(log, "release upload") {
				t.Errorf("mismatched rerun uploaded assets:\n%s", log)
			}
		})
	}
}

// Every installer and every manifest the app reads has to be in the build. A
// release missing one is a broken build, not a partial one, and finding that
// out after half the release is published leaves a page nobody can fix by
// rerunning.
//
// Production mutation: requiring the installers by kind rather than by name
// would accept a build that made one architecture and skipped the other, so
// every architecture is named here; and dropping latest-mac.yml would publish
// a release no installed Mac could update from, so the manifests are named too.
func TestPublishDesktopReleaseFailsBeforeGitHubWhenAPlatformIsMissing(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{
		"Workbench-arm64.dmg",
		"Workbench-x64.dmg",
		"Workbench-x86_64.AppImage",
		"Workbench-arm64.AppImage",
		"Workbench-amd64.deb",
		"Workbench-arm64.deb",
		"Workbench-Setup-x64.exe",
		"Workbench-Setup-arm64.exe",
		"latest-mac.yml",
		"latest-linux.yml",
		"latest.yml",
	} {
		t.Run("without "+missing, func(t *testing.T) {
			clone, _ := newDesktopReleaseRepository(t, "desktop-v0.6.0")
			names := make([]string, 0, len(desktopAssetNames()))
			for _, name := range desktopAssetNames() {
				if name != missing {
					names = append(names, name)
				}
			}
			distribution := writeDesktopFixture(t, "", names...)
			fakeBin, fakeGitHub := newFakeGitHubCLI(t)

			output, err := runPublishDesktopRelease(
				t, clone, fakeBin, fakeGitHub, nil,
				"desktop-v0.6.0", distribution, "dgoings/workbook",
			)
			if err == nil {
				t.Fatalf("publisher accepted a build without %s; output = %q", missing, output)
			}
			if !strings.Contains(output, "missing release asset "+missing) {
				t.Errorf("output = %q, want the missing asset %q named", output, missing)
			}
			// Production mutation: checking the assets after the release is
			// created leaves a draft behind for a build that can never ship.
			if _, statErr := os.Stat(filepath.Join(fakeGitHub, "commands.log")); !os.IsNotExist(statErr) {
				t.Errorf("publisher reached gh before failing on the missing asset: %v", statErr)
			}
		})
	}
}

// electron-builder writes its own debug log into the distribution directory.
// It is build output, not something anyone downloads, and uploading it would
// also leave the rerun check comparing against an asset the next build renames.
func TestPublishDesktopReleaseDoesNotUploadTheBuilderDebugLog(t *testing.T) {
	t.Parallel()
	clone, _ := newDesktopReleaseRepository(t, "desktop-v0.6.0")
	distribution := writeDesktopFixture(t, "", append(desktopAssetNames(), "builder-debug.yml")...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	if output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, nil,
		"desktop-v0.6.0", distribution, "dgoings/workbook",
	); err != nil {
		t.Fatalf("publish desktop release: %v\n%s", err, output)
	}

	for _, release := range []string{"desktop-v0.6.0", "desktop-latest"} {
		if _, statErr := os.Stat(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, release), "builder-debug.yml")); !os.IsNotExist(statErr) {
			t.Errorf("builder-debug.yml was uploaded to %s: %v", release, statErr)
		}
	}
	if log := readFakeGitHubLog(t, fakeGitHub); strings.Contains(log, "builder-debug.yml") {
		t.Errorf("gh log names the builder debug log:\n%s", log)
	}
	// The rest of the build still has to be there, so the exclusion is by name
	// rather than a rule that quietly drops the .yml update manifests too.
	if _, statErr := os.Stat(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-v0.6.0"), "latest-mac.yml")); statErr != nil {
		t.Errorf("latest-mac.yml was not uploaded: %v", statErr)
	}
}

// A run that cannot publish its own draft has published nothing, and it has to
// leave the world that way: a lingering draft blocks the rerun, and a rolling
// release refreshed from it would announce a release that does not exist.
func TestPublishDesktopReleaseRollsBackItsDraftWhenPublicationFails(t *testing.T) {
	t.Parallel()
	clone, remote := newDesktopReleaseRepository(t, "desktop-v0.6.0")
	distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, []string{"FAKE_GH_FAIL_PUBLISH=1"},
		"desktop-v0.6.0", distribution, "dgoings/workbook",
	)
	if err == nil {
		t.Fatalf("publisher succeeded despite a publication failure; output = %q", output)
	}

	log := readFakeGitHubLog(t, fakeGitHub)
	if !strings.Contains(log, "release delete desktop-v0.6.0 --repo dgoings/workbook --yes") {
		t.Errorf("publisher did not delete the draft it created:\n%s", log)
	}
	if _, statErr := os.Stat(fakeReleaseStatePath(fakeGitHub, "desktop-v0.6.0")); !os.IsNotExist(statErr) {
		t.Errorf("the new draft was not deleted during rollback: %v", statErr)
	}
	// Production mutation: refreshing the rolling release regardless of whether
	// the versioned one published would point every download at a release that
	// was just rolled back.
	if _, statErr := os.Stat(fakeReleaseStatePath(fakeGitHub, "desktop-latest")); !os.IsNotExist(statErr) {
		t.Errorf("the rolling release was created despite the publication failure: %v", statErr)
	}
	if tags := gitOutput(t, remote, "tag", "--list", "desktop-latest"); tags != "" {
		t.Errorf("remote rolling tag = %q, want it left alone after a failed publication", tags)
	}
}

// A failure in the rolling refresh comes after the versioned release is
// published, so there is nothing to roll back and the run has to say so. The
// old message said the rollback could not confirm a draft, which describes the
// opposite of what happened and sends whoever reads it looking for a draft that
// is not there.
func TestPublishDesktopReleaseReportsAPublishedReleaseWhenTheRollingRefreshFails(t *testing.T) {
	t.Parallel()
	clone, remote := newDesktopReleaseRepository(t, "desktop-v0.6.0")
	distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)
	releasedCommit := gitOutput(t, clone, "rev-parse", "HEAD")

	output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub,
		[]string{"FAKE_GH_FAIL_RELEASE=desktop-latest", "FAKE_GH_FAIL_OP=create"},
		"desktop-v0.6.0", distribution, "dgoings/workbook", "--bundles", "v0.6.0",
	)
	if err == nil {
		t.Fatalf("publisher succeeded despite a failed rolling refresh; output = %q", output)
	}

	// Production mutation: deleting the versioned release here, or reporting it
	// as an unconfirmed draft, would take a published release away from anyone
	// who had already downloaded it, or send its rescuer after the wrong thing.
	for _, want := range []string{
		"desktop-v0.6.0 is published and stays that way",
		"the desktop-latest tag already points at desktop-v0.6.0",
		"rerun this publication for desktop-v0.6.0",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output = %q, want it to contain %q", output, want)
		}
	}
	if strings.Contains(output, "could not confirm it is still a draft") {
		t.Errorf("output = %q, want no draft message for a published release", output)
	}
	if log := readFakeGitHubLog(t, fakeGitHub); strings.Contains(log, "release delete desktop-v0.6.0") {
		t.Errorf("publisher deleted the published versioned release:\n%s", log)
	}
	state, readErr := os.ReadFile(fakeReleaseStatePath(fakeGitHub, "desktop-v0.6.0"))
	if readErr != nil {
		t.Fatalf("read versioned release state: %v", readErr)
	}
	if strings.TrimSpace(string(state)) != "published" {
		t.Errorf("versioned release state = %q, want it left published", state)
	}

	// The rerun is the repair the message promises: it leaves the versioned
	// release alone and creates the rolling one it never got to.
	if output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, nil,
		"desktop-v0.6.0", distribution, "dgoings/workbook", "--bundles", "v0.6.0",
	); err != nil {
		t.Fatalf("rerun after a failed rolling refresh: %v\n%s", err, output)
	}
	log := readFakeGitHubLog(t, fakeGitHub)
	if count := strings.Count(log, "release create desktop-v0.6.0"); count != 1 {
		t.Errorf("versioned release create count = %d, want exactly one across both runs; log:\n%s", count, log)
	}
	if _, statErr := os.Stat(fakeReleaseStatePath(fakeGitHub, "desktop-latest")); statErr != nil {
		t.Errorf("the rerun did not create the rolling release: %v", statErr)
	}
	for _, name := range desktopAssetNames() {
		if _, statErr := os.Stat(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-latest"), name)); statErr != nil {
			t.Errorf("%s is missing from desktop-latest after the rerun: %v", name, statErr)
		}
	}
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != releasedCommit {
		t.Errorf("remote desktop-latest points at %s, want the released commit %s", got, releasedCommit)
	}
}

// desktop-latest is what the site's download links and every installed app's
// updater read, so an older desktop tag publishes its own versioned release
// and nothing else. A dispatched rerun of an older tag used to move it
// backward; so would a patch to an older line.
func TestPublishDesktopReleaseLeavesTheRollingReleaseAloneForAnOlderTag(t *testing.T) {
	t.Parallel()
	clone, remote := newReleaseRepository(t)
	runCommand(t, clone, nil, "git", "tag", "--annotate", "desktop-v0.5.2", "--message", "Workbench desktop-v0.5.2")
	commitFile(t, clone, "newer.txt", "newer work\n")
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "main")
	runCommand(t, clone, nil, "git", "tag", "--annotate", "desktop-v0.6.0", "--message", "Workbench desktop-v0.6.0")
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "refs/tags/desktop-v0.5.2", "refs/tags/desktop-v0.6.0")
	newestCommit := gitOutput(t, clone, "rev-parse", "desktop-v0.6.0^{commit}")
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	if output, err := runPublishDesktopRelease(
		t, clone, fakeBin, fakeGitHub, nil,
		"desktop-v0.6.0", writeDesktopFixture(t, "", desktopAssetNames()...), "dgoings/workbook",
	); err != nil {
		t.Fatalf("publish newest desktop release: %v\n%s", err, output)
	}
	rollingAssetBefore, err := os.ReadFile(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-latest"), "latest-mac.yml"))
	if err != nil {
		t.Fatalf("read rolling asset: %v", err)
	}
	logBefore := readFakeGitHubLog(t, fakeGitHub)

	// The older build differs byte for byte, so an upload would show.
	older := t.TempDir()
	for _, name := range desktopAssetNames() {
		writeDesktopFile(t, older, name, name+" from desktop-v0.5.2\n")
	}
	// Twice: the first run creates the versioned release, and the second is
	// the dispatched rerun that found it already published.
	for run := 1; run <= 2; run++ {
		output, err := runPublishDesktopRelease(
			t, clone, fakeBin, fakeGitHub, nil,
			"desktop-v0.5.2", older, "dgoings/workbook",
		)
		if err != nil {
			t.Fatalf("publish older desktop release run %d: %v\n%s", run, err, output)
		}
		if !strings.Contains(output, "desktop-v0.5.2 is older than desktop-v0.6.0") {
			t.Errorf("run %d output = %q, want it to say why desktop-latest was left alone", run, output)
		}
	}

	log := strings.TrimPrefix(readFakeGitHubLog(t, fakeGitHub), logBefore)
	if strings.Contains(log, "desktop-latest") {
		t.Errorf("an older desktop tag touched desktop-latest:\n%s", log)
	}
	if count := strings.Count(log, "release create desktop-v0.5.2 "); count != 1 {
		t.Errorf("versioned release create count = %d, want one; log:\n%s", count, log)
	}
	// GitHub marks a release Latest when it is published, and the CLI's and the
	// app's releases share one repository, so publishing the older draft through
	// a bare edit would take Latest off the newest release.
	publishEdit := "release edit desktop-v0.5.2 --repo dgoings/workbook --draft=false --latest=false"
	if count := strings.Count(log, publishEdit+"\n"); count != 1 {
		t.Errorf("publishing the older draft = %d calls of %q, want exactly one; log:\n%s", count, publishEdit, log)
	}
	if state, readErr := os.ReadFile(fakeReleaseStatePath(fakeGitHub, "desktop-v0.5.2")); readErr != nil || strings.TrimSpace(string(state)) != "published" {
		t.Errorf("older versioned release state = %q (%v), want published", state, readErr)
	}
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != newestCommit {
		t.Errorf("remote desktop-latest points at %s, want the newest release's commit %s", got, newestCommit)
	}
	rollingAssetAfter, err := os.ReadFile(filepath.Join(fakeReleaseAssetsPath(fakeGitHub, "desktop-latest"), "latest-mac.yml"))
	if err != nil {
		t.Fatalf("read rolling asset: %v", err)
	}
	if string(rollingAssetAfter) != string(rollingAssetBefore) {
		t.Errorf("desktop-latest asset changed from %q to %q", rollingAssetBefore, rollingAssetAfter)
	}
}

// The newest desktop tag publishes exactly as it always has. A newer CLI tag in
// the same repository belongs to the other sequence and must not hold the app's
// release off desktop-latest.
func TestPublishDesktopReleaseMakesTheSameCallsForTheNewestTag(t *testing.T) {
	t.Parallel()
	clone, remote := newReleaseRepository(t)
	runCommand(t, clone, nil, "git", "tag", "desktop-v0.5.2")
	runCommand(t, clone, nil, "git", "tag", "v0.9.0")
	commitFile(t, clone, "newer.txt", "newer work\n")
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "main")
	runCommand(t, clone, nil, "git", "tag", "--annotate", "desktop-v0.6.0", "--message", "Workbench desktop-v0.6.0")
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "refs/tags/desktop-v0.6.0")
	releasedCommit := gitOutput(t, clone, "rev-parse", "HEAD")
	distribution := writeDesktopFixture(t, "", desktopAssetNames()...)
	fakeBin, fakeGitHub := newFakeGitHubCLI(t)

	// Twice, so both the create and the refresh of desktop-latest are seen.
	for run := 1; run <= 2; run++ {
		if output, err := runPublishDesktopRelease(
			t, clone, fakeBin, fakeGitHub, nil,
			"desktop-v0.6.0", distribution, "dgoings/workbook", "--bundles", "v0.6.0",
		); err != nil {
			t.Fatalf("publish newest desktop release run %d: %v\n%s", run, err, output)
		}
	}

	// The asset arguments come from a glob whose order follows the shell's
	// collation, so they are checked as a set and stripped from each line; the
	// rest of every call is compared exactly.
	resolved, err := filepath.EvalSymlinks(distribution)
	if err != nil {
		t.Fatalf("resolve distribution: %v", err)
	}
	want := []string{
		"release view desktop-v0.6.0 --repo dgoings/workbook --json isDraft --jq .isDraft",
		"release create desktop-v0.6.0 <assets> --repo dgoings/workbook --verify-tag --draft --title Workbench desktop-v0.6.0 --notes Workbench desktop-v0.6.0, bundling Workbook v0.6.0.",
		"release edit desktop-v0.6.0 --repo dgoings/workbook --draft=false",
		"release view desktop-latest --repo dgoings/workbook",
		"release create desktop-latest <assets> --repo dgoings/workbook --verify-tag --title Workbench (latest) --notes Rolling release; currently desktop-v0.6.0.",
		"release view desktop-v0.6.0 --repo dgoings/workbook --json isDraft --jq .isDraft",
		"release download desktop-v0.6.0 --repo dgoings/workbook --dir <existing>",
		"release view desktop-latest --repo dgoings/workbook",
		"release upload desktop-latest <assets> --repo dgoings/workbook --clobber",
		"release edit desktop-latest --repo dgoings/workbook --notes Rolling release; currently desktop-v0.6.0. --prerelease=false",
	}
	lines := strings.Split(strings.TrimSpace(readFakeGitHubLog(t, fakeGitHub)), "\n")
	if len(lines) != len(want) {
		t.Fatalf("gh calls =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for index, line := range lines {
		got, assets := stripDesktopAssets(line, resolved)
		got = existingDirectory.ReplaceAllString(got, "--dir <existing>")
		if got != want[index] {
			t.Errorf("gh call %d = %q, want %q", index+1, got, want[index])
		}
		if strings.Contains(want[index], "<assets>") && len(assets) != len(desktopAssetNames()) {
			t.Errorf("gh call %d uploads %d assets, want %d: %v", index+1, len(assets), len(desktopAssetNames()), assets)
		}
	}
	if got := gitOutput(t, remote, "rev-parse", "desktop-latest^{commit}"); got != releasedCommit {
		t.Errorf("remote desktop-latest points at %s, want the released commit %s", got, releasedCommit)
	}
}

var existingDirectory = regexp.MustCompile(`--dir \S+`)

// stripDesktopAssets replaces the run of asset paths under distribution in a
// logged gh call with <assets>, returning the line and the names it removed.
func stripDesktopAssets(line, distribution string) (string, []string) {
	var kept, assets []string
	for _, field := range strings.Split(line, " ") {
		if strings.HasPrefix(field, distribution+string(filepath.Separator)) {
			if len(assets) == 0 {
				kept = append(kept, "<assets>")
			}
			assets = append(assets, filepath.Base(field))
			continue
		}
		kept = append(kept, field)
	}
	return strings.Join(kept, " "), assets
}

// desktopAssetNames lists dist/ as electron-builder 26 really leaves it for a
// build of all three platforms: every installer named from its own
// architecture, the macOS zips the updater downloads, the update manifests, and
// the blockmaps. The names are the real ones down to the last suffix, because
// the publisher requires most of them by exact name and the app's manifests
// point at them; a fixture that invented its own would agree with nothing.
func desktopAssetNames() []string {
	return []string{
		"Workbench-arm64.dmg",
		"Workbench-x64.dmg",
		"Workbench-arm64.dmg.blockmap",
		"Workbench-x64.dmg.blockmap",
		"Workbench-arm64.zip",
		"Workbench-x64.zip",
		"Workbench-arm64.zip.blockmap",
		"Workbench-x64.zip.blockmap",
		"Workbench-x86_64.AppImage",
		"Workbench-arm64.AppImage",
		"Workbench-amd64.deb",
		"Workbench-arm64.deb",
		"Workbench-Setup-x64.exe",
		"Workbench-Setup-arm64.exe",
		"Workbench-Setup-x64.exe.blockmap",
		"Workbench-Setup-arm64.exe.blockmap",
		"latest-mac.yml",
		"latest-linux.yml",
		"latest-linux-arm64.yml",
		"latest.yml",
	}
}

// writeDesktopFixture fills a distribution directory with one small file per
// name, each holding its own name so a swapped or rewritten asset is visible
// byte for byte. An empty directory means a fresh temporary one.
func writeDesktopFixture(t *testing.T, directory string, names ...string) string {
	t.Helper()
	if directory == "" {
		directory = t.TempDir()
	}
	for _, name := range names {
		writeDesktopFile(t, directory, name, name+" fixture\n")
	}
	return directory
}

func writeDesktopFile(t *testing.T, directory, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// newDesktopReleaseRepository builds the repository the workflow publishes
// from: a clone of a bare remote with the desktop tag already on HEAD, as the
// workflow's checkout of the pushed tag leaves it.
func newDesktopReleaseRepository(t *testing.T, tag string) (string, string) {
	t.Helper()
	clone, remote := newReleaseRepository(t)
	runCommand(t, clone, nil, "git", "tag", "--annotate", tag, "--message", "Workbench "+tag)
	runCommand(t, clone, nil, "git", "push", "--quiet", "origin", "refs/tags/"+tag)
	return clone, remote
}

// The script runs by absolute path so it finds its own siblings, with the
// fixture repository as its working directory so its git commands land there.
func runPublishDesktopRelease(
	t *testing.T,
	clone, fakeBin, fakeGitHub string,
	extraEnvironment []string,
	args ...string,
) (string, error) {
	t.Helper()
	environment := environmentWithValues(
		os.Environ(),
		append([]string{
			"PATH=" + fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
			"FAKE_GH_ROOT=" + fakeGitHub,
		}, extraEnvironment...)...,
	)
	return runReleaseScriptWithEnvironment(t, clone, "publish-desktop-release.sh", "", environment, args...)
}

// fakeGitHubLine returns the last logged gh invocation starting with prefix, so
// a test can assert on the flags of one command rather than on the whole log,
// where a flag another command carries would satisfy the check by accident.
func fakeGitHubLine(t *testing.T, log, prefix string) string {
	t.Helper()
	line := ""
	for _, candidate := range strings.Split(log, "\n") {
		if strings.HasPrefix(candidate, prefix) {
			line = candidate
		}
	}
	if line == "" {
		t.Fatalf("no gh command starting with %q in log:\n%s", prefix, log)
	}
	return line
}

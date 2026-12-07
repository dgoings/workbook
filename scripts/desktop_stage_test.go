package scripts_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
)

// The desktop app stages the CLI it bundles with this script. In-tree it builds
// from the checkout it sits in, so the shell and the CLI it ships cannot drift;
// WORKBOOK_REF still lets a release build name a tag without moving anyone's
// working tree.

func desktopStagePaths(t *testing.T) (string, string) {
	t.Helper()
	root, _ := paths(t)
	return root, filepath.Join(root, "desktop", "scripts", "build-workbook.sh")
}

func TestDesktopStageBuildsFromThisCheckout(t *testing.T) {
	t.Parallel()
	root, script := desktopStagePaths(t)
	output := t.TempDir()

	command := exec.Command(script, output)
	command.Dir = root
	command.Env = append(os.Environ(), "WORKBOOK_REPO=", "WORKBOOK_REF=")
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}

	binary := filepath.Join(output, "workbook")
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatalf("stat staged binary: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("staged binary mode = %v, want executable", info.Mode())
	}
	if _, err := os.Stat(filepath.Join(output, "WORKBOOK-LICENSE")); err != nil {
		t.Fatalf("stat staged license: %v", err)
	}
	if _, err := os.Stat(filepath.Join(output, "workbook-src")); !os.IsNotExist(err) {
		t.Fatalf("default stage cloned the checkout; want it to build in place (err=%v)", err)
	}

	// Stamped from this checkout, the way install.sh stamps a source build:
	// from the CLI's own v* tags, never the desktop app's desktop-v* ones.
	described := gitOutput(t, root, "describe", "--tags", "--match", "v*", "--always", "--dirty")
	version, err := exec.Command(binary, "version").Output()
	if err != nil {
		t.Fatalf("workbook version: %v", err)
	}
	if !strings.Contains(string(version), described) {
		t.Fatalf("workbook version = %q, want it to report %q", version, described)
	}
	if !strings.Contains(string(combined), "build-workbook: staged ") {
		t.Fatalf("stage output = %q, want the staged banner", combined)
	}
}

func TestDesktopStageBuildsANamedRefWithoutMovingTheWorkingTree(t *testing.T) {
	t.Parallel()
	root, script := desktopStagePaths(t)
	output := t.TempDir()

	head := gitOutput(t, root, "rev-parse", "HEAD")
	ref := gitOutput(t, root, "rev-parse", "HEAD~1")

	command := exec.Command(script, output)
	command.Dir = root
	command.Env = append(os.Environ(), "WORKBOOK_REPO=", "WORKBOOK_REF="+ref)
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}

	clone := filepath.Join(output, "workbook-src")
	if got := gitOutput(t, clone, "rev-parse", "HEAD"); got != ref {
		t.Fatalf("clone HEAD = %s, want the named ref %s", got, ref)
	}
	if got := gitOutput(t, root, "rev-parse", "HEAD"); got != head {
		t.Fatalf("working tree HEAD moved from %s to %s", head, got)
	}
	if _, err := os.Stat(filepath.Join(output, "workbook")); err != nil {
		t.Fatalf("stat staged binary: %v", err)
	}
	if !strings.Contains(string(combined), "build-workbook: cloning") {
		t.Fatalf("stage output = %q, want it to report the clone", combined)
	}
}

// The release build reuses a cached clone, and the desktop publisher moves the
// rolling desktop-latest tag on every desktop release. Fetching every tag is
// refused for that tag in any clone holding an older copy; the fetch then
// exits non-zero even though the tags it was after arrived, so the build must
// fetch only release tags. The script says so when a fetch fails.
func TestDesktopStageFetchesReleaseTagsDespiteAMovedDesktopLatest(t *testing.T) {
	t.Parallel()
	root, script := desktopStagePaths(t)
	output := t.TempDir()

	remote := filepath.Join(t.TempDir(), "remote.git")
	gitOutput(t, root, "clone", "--quiet", "--bare", root, remote)
	gitOutput(t, remote, "tag", "-f", "desktop-latest", "HEAD")

	// The cached clone from an earlier release job: it holds the old
	// desktop-latest and knows nothing of the release tag made since.
	clone := filepath.Join(output, "workbook-src")
	gitOutput(t, root, "clone", "--quiet", remote, clone)

	want := gitOutput(t, root, "rev-parse", "HEAD~1")
	gitOutput(t, remote, "tag", "-f", "desktop-latest", "HEAD~2")
	gitOutput(t, remote, "tag", "v9.9.9", want)

	command := exec.Command(script, output)
	command.Dir = root
	command.Env = append(os.Environ(), "WORKBOOK_REPO=", "WORKBOOK_REF=v9.9.9")
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}
	if strings.Contains(string(combined), "could not fetch") {
		t.Fatalf("stage output = %q, want the fetch to succeed with the moved desktop-latest left out", combined)
	}
	if got := gitOutput(t, clone, "rev-parse", "HEAD"); got != want {
		t.Fatalf("clone HEAD = %s, want the new release tag's commit %s", got, want)
	}
}

// A ref outside the v* release tags is still a valid ref, so a desktop-v* tag
// made since the cached clone was taken must keep resolving.
func TestDesktopStageResolvesADesktopTagMadeSinceTheClone(t *testing.T) {
	t.Parallel()
	root, script := desktopStagePaths(t)
	output := t.TempDir()

	remote := filepath.Join(t.TempDir(), "remote.git")
	gitOutput(t, root, "clone", "--quiet", "--bare", root, remote)
	clone := filepath.Join(output, "workbook-src")
	gitOutput(t, root, "clone", "--quiet", remote, clone)

	want := gitOutput(t, root, "rev-parse", "HEAD~1")
	gitOutput(t, remote, "tag", "desktop-v9.9.9", want)

	command := exec.Command(script, output)
	command.Dir = root
	command.Env = append(os.Environ(), "WORKBOOK_REPO=", "WORKBOOK_REF=desktop-v9.9.9")
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}
	if got := gitOutput(t, clone, "rev-parse", "HEAD"); got != want {
		t.Fatalf("clone HEAD = %s, want the desktop tag's commit %s", got, want)
	}
}

func TestDesktopStageUsesAGivenCheckoutAsItStands(t *testing.T) {
	t.Parallel()
	root, script := desktopStagePaths(t)
	output := t.TempDir()

	// A second checkout of this repository, detached at HEAD~1, is what a
	// developer pointing WORKBOOK_REPO at another clone looks like.
	other := filepath.Join(t.TempDir(), "other")
	gitOutput(t, root, "clone", "--quiet", root, other)
	older := gitOutput(t, root, "rev-parse", "HEAD~1")
	gitOutput(t, other, "checkout", "--quiet", "--detach", older)

	command := exec.Command(script, output)
	command.Dir = root
	command.Env = append(os.Environ(), "WORKBOOK_REPO="+other, "WORKBOOK_REF="+gitOutput(t, root, "rev-parse", "HEAD"))
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}
	if got := gitOutput(t, other, "rev-parse", "HEAD"); got != older {
		t.Fatalf("WORKBOOK_REPO checkout moved from %s to %s; the script must not change a working tree", older, got)
	}
	if !strings.Contains(string(combined), "using local checkout") {
		t.Fatalf("stage output = %q, want it to say the local checkout was used", combined)
	}
}

// goEnv reads one of the Go toolchain's own settings, which is what the script
// compares GOOS/GOARCH against to decide whether the binary it just built can
// run here.
func goEnv(t *testing.T, root string, name string) string {
	t.Helper()
	command := exec.Command("go", "env", name)
	command.Dir = root
	out, err := command.Output()
	if err != nil {
		t.Fatalf("go env %s: %v", name, err)
	}
	return strings.TrimSpace(string(out))
}

// stageForAnotherArchitecture runs the stage script for the host's OS on the
// architecture it is not, and checks what it staged and said, returning the
// staged binary's path.
//
// The workflow stages one CLI per target on one runner. A cross-compiled
// binary cannot run on the host, so the banner that prints its version has
// to be skipped rather than crash the stage.
func stageForAnotherArchitecture(t *testing.T, hostOS string, hostArch string, environment []string) string {
	t.Helper()
	root, script := desktopStagePaths(t)
	output := t.TempDir()
	otherArch := "arm64"
	if hostArch == "arm64" {
		otherArch = "amd64"
	}

	command := exec.Command(script, output)
	command.Dir = root
	command.Env = environmentWithValues(environment, "WORKBOOK_REPO=", "WORKBOOK_REF=", "GOOS=", "GOARCH="+otherArch)
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}
	binary := filepath.Join(output, "workbook")
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("stat staged binary: %v", err)
	}
	// Naming the target is the only evidence that the cross-compile branch ran.
	// A banner that ran the binary says "staged" too: the version it failed to
	// read is a command substitution inside echo's arguments, so the failure
	// prints to stderr, leaves the line empty, and does not even end the script.
	banner := "build-workbook: staged workbook for " + hostOS + "/" + otherArch
	if !strings.Contains(string(combined), banner) {
		t.Fatalf("stage output = %q, want %q", combined, banner)
	}
	return binary
}

func TestDesktopStageSkipsTheBannerForAnotherArchitecture(t *testing.T) {
	t.Parallel()
	// The host here is the one fakeGoForStage reports.
	binary := stageForAnotherArchitecture(t, "linux", "amd64", environmentWithFakeCLI(fakeGoForStage(t)))
	staged, err := os.ReadFile(binary)
	if err != nil {
		t.Fatalf("read staged binary: %v", err)
	}
	if got := string(staged); got != "/arm64" {
		t.Fatalf("staged workbook = %.40q, want the fake build's /arm64", got)
	}
}

func TestDesktopStageCrossCompilesAndSkipsTheBanner(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("cross-compiles the CLI for another architecture; skipped in -short mode")
	}
	root, _ := desktopStagePaths(t)
	stageForAnotherArchitecture(t, goEnv(t, root, "GOHOSTOS"), goEnv(t, root, "GOHOSTARCH"), os.Environ())
}

// fakeGoForStage stands in for the toolchain, so the stage script and the
// install.sh it calls run as written while nothing is compiled. It answers the
// two `go env` questions the script asks, and `go build` writes the target it
// was given to the -o path. Anything else fails the stage.
func fakeGoForStage(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	script := `#!/bin/sh
case "$1 ${2:-}" in
	"env GOHOSTOS") echo linux; exit 0 ;;
	"env GOHOSTARCH") echo amd64; exit 0 ;;
esac
if [ "$1" = build ]; then
	while [ "$#" -gt 1 ]; do
		if [ "$1" = -o ]; then
			printf '%s/%s' "${GOOS:-}" "${GOARCH:-}" > "$2"
			exit 0
		fi
		shift
	done
fi
echo "unsupported go invocation: $*" >&2
exit 2
`
	testenv.WriteExecutable(t, filepath.Join(directory, "go"), []byte(script))
	return directory
}

// stageForWindows runs the stage script for windows/amd64 and checks the name
// it staged under, returning the staged binary's contents.
func stageForWindows(t *testing.T, environment []string) []byte {
	t.Helper()
	root, script := desktopStagePaths(t)
	output := t.TempDir()
	command := exec.Command(script, output)
	command.Dir = root
	command.Env = environmentWithValues(environment, "WORKBOOK_REPO=", "WORKBOOK_REF=", "GOOS=windows", "GOARCH=amd64")
	combined, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, combined)
	}
	binary, err := os.ReadFile(filepath.Join(output, "workbook.exe"))
	if err != nil {
		t.Fatalf("read staged windows binary: %v\n%s", err, combined)
	}
	// The name is the whole point: a Windows build staged as `workbook` is what
	// the packaged app would fail to find.
	if _, err := os.Stat(filepath.Join(output, "workbook")); !os.IsNotExist(err) {
		t.Fatalf("stage also wrote a suffix-less workbook (err=%v)\n%s", err, combined)
	}
	return binary
}

func TestDesktopStageNamesAWindowsBinary(t *testing.T) {
	t.Parallel()
	staged := stageForWindows(t, environmentWithFakeCLI(fakeGoForStage(t)))
	// The fake writes the target it saw, so this fails if a real toolchain ran
	// or if GOOS never reached the build.
	if got := string(staged); got != "windows/amd64" {
		t.Fatalf("staged workbook.exe = %.40q, want the fake build's windows/amd64", got)
	}
}

func TestDesktopStageCrossCompilesAWindowsBinary(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("cross-compiles the CLI for Windows; skipped in -short mode")
	}
	staged := stageForWindows(t, os.Environ())
	if !bytes.HasPrefix(staged, []byte("MZ")) {
		t.Fatalf("staged workbook.exe starts %q, want a Windows executable", staged[:min(len(staged), 4)])
	}
}

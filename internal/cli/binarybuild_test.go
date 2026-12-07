package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// binaryRoot holds every Workbook binary this package compiles. TestMain puts
// it under the isolated home, so removing the home removes the binaries.
var binaryRoot string

// builtBinaries maps a build's key to the one build of it this test binary
// runs. Several tests want the same binary (the current tree, the v0.6.1 tag,
// this tree pinned to an older generation), and each used to compile its own;
// now the first caller compiles it and every later caller, including one that
// arrives while that build is still running, waits for and shares the result.
var (
	builtBinariesMu sync.Mutex
	builtBinaries   = map[string]func() (string, error){}
)

// sharedBinary returns the binary that build produces for key, running build at
// most once per test binary. build gets a fresh directory of its own under
// binaryRoot to stage source in and write the binary to. It must not take a
// *testing.T: the first caller's test may finish before a later caller reads
// the result, so a build reports failure as an error, which every caller then
// fails on.
//
// A shared binary is read-only to its callers: a test that needs to change one
// copies it first.
func sharedBinary(t *testing.T, key string, build func(directory string) (string, error)) string {
	t.Helper()
	if binaryRoot == "" || len(toolchainEnvironment) == 0 {
		t.Fatal("binaryRoot or toolchainEnvironment is empty; TestMain must set both before m.Run")
	}
	builtBinariesMu.Lock()
	once, ok := builtBinaries[key]
	if !ok {
		once = sync.OnceValues(func() (string, error) {
			directory := filepath.Join(binaryRoot, key)
			if err := os.MkdirAll(directory, 0o755); err != nil {
				return "", err
			}
			return build(directory)
		})
		builtBinaries[key] = once
	}
	builtBinariesMu.Unlock()
	binary, err := once()
	if err != nil {
		t.Fatalf("build the %s binary: %v", key, err)
	}
	return binary
}

// goBuildWorkbook compiles ./cmd/workbook from source into directory/bin/name,
// alone in that bin directory so a test can put the directory on PATH.
//
// A build of a staged or extracted tree passes -trimpath. That tree sits in a
// new temporary directory on every run, and without the flag the compiler
// records each file's absolute path, so the build cache keys every package on
// where the tree is and recompiles all of it even when not one byte changed.
// With it, the patched generations share every package they did not patch with
// each other and with the last run, and a second run of the extracted v0.6.1
// tag compiles nothing.
//
// The checkout's own build does not pass it. The checkout never moves, so it
// hits the cache either way, and without the flag it also shares the packages
// `go test` has just compiled for this test binary; with it, -trimpath being
// part of every package's cache key, a cold cache would compile the whole
// dependency graph once more before the first multi-process test could start.
//
// The toolchain runs with toolchainEnvironment, not os.Environ(): TestMain has
// already pointed HOME at a temporary directory, and the module and build
// caches would move with it.
func goBuildWorkbook(source, directory, name string, flags ...string) (string, error) {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(directory, "bin", name)
	arguments := append([]string{"build"}, flags...)
	arguments = append(arguments, "-o", binary, "./cmd/workbook")
	command := exec.Command("go", arguments...)
	command.Dir = source
	command.Env = toolchainEnvironment
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go %v: %v\n%s", arguments, err, output)
	}
	return binary, nil
}

// extractRevision writes revision's tree from the checkout at root into
// directory, the way a release archive would hold it.
func extractRevision(root, revision, directory string) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	archive := exec.Command("git", "-C", root, "archive", "--format=tar", revision)
	extract := exec.Command("tar", "-x", "-C", directory)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pipe git archive: %v", err)
	}
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		return fmt.Errorf("start tar: %v", err)
	}
	if err := archive.Run(); err != nil {
		_ = extract.Wait()
		return fmt.Errorf("git archive %s: %v", revision, err)
	}
	if err := extract.Wait(); err != nil {
		return fmt.Errorf("extract %s: %v", revision, err)
	}
	return nil
}

// Every caller of a key shares one build, however many ask and however they
// interleave, and a failed build fails every caller rather than being retried.
func TestSharedBinaryBuildsEachKeyOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	builds := map[string]int{}
	build := func(key string) func(string) (string, error) {
		return func(directory string) (string, error) {
			mu.Lock()
			builds[key]++
			mu.Unlock()
			if filepath.Base(directory) != key {
				return "", fmt.Errorf("build directory %s is not named for its key", directory)
			}
			return filepath.Join(directory, "bin", "workbook"), nil
		}
	}
	keys := []string{"once-test-a-" + t.Name(), "once-test-b-" + t.Name()}
	results := make([][]string, len(keys))
	for index := range results {
		results[index] = make([]string, 8)
	}
	var wait sync.WaitGroup
	for index, key := range keys {
		for caller := range results[index] {
			wait.Add(1)
			go func() {
				defer wait.Done()
				results[index][caller] = sharedBinary(t, key, build(key))
			}()
		}
	}
	wait.Wait()
	for index, key := range keys {
		if builds[key] != 1 {
			t.Fatalf("%s built %d times, want once", key, builds[key])
		}
		for _, got := range results[index] {
			if got != results[index][0] || got == "" {
				t.Fatalf("%s callers got %q, want one shared path", key, results[index])
			}
		}
	}
	if results[0][0] == results[1][0] {
		t.Fatalf("two keys share the path %s, want one binary each", results[0][0])
	}
}

package projection

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

const blockedRebuildCacheEnv = "WORKBOOK_TEST_BLOCKED_REBUILD_CACHE"

// blockingReadSource lists one task head and then never answers the read of
// it, so a rebuild stops part-way through, with its temporary database
// created and populated with the schema, until the process is killed.
type blockingReadSource struct {
	countingHeadSource
}

func (s *blockingReadSource) ReadTaskHeads(context.Context, core.ProjectConfig, []gitstore.TaskHead) ([]core.Snapshot, error) {
	fmt.Println("rebuild-blocked")
	time.Sleep(time.Hour)
	return nil, nil
}

// TestHelperBlockedRebuild is not a test: it is the child process the tests
// below kill. It runs only when they start it with the cache path in the
// environment.
func TestHelperBlockedRebuild(t *testing.T) {
	cachePath := os.Getenv(blockedRebuildCacheEnv)
	if cachePath == "" {
		return
	}
	source := &blockingReadSource{countingHeadSource{heads: []gitstore.TaskHead{{TaskID: "WB-BLOCKED", ObjectID: strings.Repeat("a", 40)}}}}
	store, err := openStore(context.Background(), source, testConfig(), cachePath)
	if err != nil {
		fmt.Println("open failed:", err)
		os.Exit(2)
	}
	_, err = store.Rebuild(context.Background())
	fmt.Println("rebuild returned:", err)
	os.Exit(2)
}

// startBlockedRebuild starts a child process whose rebuild of the cache at
// cachePath is stopped part-way, and returns once the rebuild is blocked.
func startBlockedRebuild(t *testing.T, cachePath string) *exec.Cmd {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestHelperBlockedRebuild$", "-test.count=1")
	command.Env = append(os.Environ(), blockedRebuildCacheEnv+"="+cachePath)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if line := scanner.Text(); strings.HasPrefix(line, "rebuild-") || strings.Contains(line, "failed") || strings.Contains(line, "returned") {
				ready <- line
				return
			}
		}
		ready <- "child exited before blocking"
	}()
	select {
	case line := <-ready:
		if line != "rebuild-blocked" {
			t.Fatalf("blocked rebuild child: %s", line)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("blocked rebuild child never reached the read")
	}
	return command
}

// temporaryCacheFiles lists everything in the cache directory a rebuild of
// cachePath leaves behind if it is killed: its temporary database, that
// database's journal, and the lock that marks it as in use.
func temporaryCacheFiles(t *testing.T, cachePath string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(cachePath))
	if err != nil {
		t.Fatal(err)
	}
	prefix := "." + filepath.Base(cachePath) + "-"
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

// A rebuild killed with SIGKILL runs no cleanup of its own, so the temporary
// database it was filling stays in the repository's Workbook directory: 51 of
// them after 150 kills when this was found. The next command to open the cache
// removes them.
func TestOpenRemovesTemporaryCacheOfAKilledRebuild(t *testing.T) {
	t.Parallel()
	cachePath := filepath.Join(t.TempDir(), cacheFilename)
	for range 3 {
		child := startBlockedRebuild(t, cachePath)
		if err := child.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = child.Wait()
	}
	if left := temporaryCacheFiles(t, cachePath); len(left) == 0 {
		t.Fatal("the killed rebuilds left no temporary file, so this test proves nothing")
	}

	store, err := openStore(context.Background(), &countingHeadSource{}, testConfig(), cachePath)
	if err != nil {
		t.Fatalf("openStore() error = %v", err)
	}
	defer store.Close()
	if left := temporaryCacheFiles(t, cachePath); len(left) != 0 {
		t.Fatalf("temporary cache files left after the next open: %v", left)
	}
}

// A rebuild still running in another process is not abandoned, however its
// files look: removing its temporary database would fail it at the rename.
func TestOpenKeepsTemporaryCacheOfARunningRebuild(t *testing.T) {
	t.Parallel()
	cachePath := filepath.Join(t.TempDir(), cacheFilename)
	child := startBlockedRebuild(t, cachePath)
	before := temporaryCacheFiles(t, cachePath)
	if len(before) == 0 {
		t.Fatal("the running rebuild has no temporary file, so this test proves nothing")
	}

	store, err := openStore(context.Background(), &countingHeadSource{}, testConfig(), cachePath)
	if err != nil {
		t.Fatalf("openStore() error = %v", err)
	}
	defer store.Close()
	for _, name := range before {
		if strings.HasSuffix(name, ".tmp") {
			if _, err := os.Stat(filepath.Join(filepath.Dir(cachePath), name)); err != nil {
				t.Fatalf("open removed %s of a rebuild still running: %v", name, err)
			}
		}
	}

	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	reopened, err := openStore(context.Background(), &countingHeadSource{}, testConfig(), cachePath)
	if err != nil {
		t.Fatalf("openStore(after kill) error = %v", err)
	}
	defer reopened.Close()
	if left := temporaryCacheFiles(t, cachePath); len(left) != 0 {
		t.Fatalf("temporary cache files left once the rebuild died: %v", left)
	}
}

// A temporary database from a release that wrote no lock beside it is removed
// once it is clearly not being written, and left alone while it is recent,
// since an older binary -- a sync watcher started before an upgrade -- may
// still be filling it.
func TestOpenRemovesOnlyStaleUnlockedTemporaryCaches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cachePath := filepath.Join(dir, cacheFilename)
	stale := filepath.Join(dir, "."+cacheFilename+"-111.tmp")
	staleJournal := stale + "-journal"
	recent := filepath.Join(dir, "."+cacheFilename+"-222.tmp")
	for _, path := range []string{stale, staleJournal, recent} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, path := range []string{stale, staleJournal} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	store, err := openStore(context.Background(), &countingHeadSource{}, testConfig(), cachePath)
	if err != nil {
		t.Fatalf("openStore() error = %v", err)
	}
	defer store.Close()
	if got, want := temporaryCacheFiles(t, cachePath), []string{filepath.Base(recent)}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("temporary cache files after open = %v, want %v", got, want)
	}
}

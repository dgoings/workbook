package perf

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// A tree another process keeps writing into for a while, as Git's detached
// maintenance writes into .git after a synchronizing command returns, is
// still removed.
func TestRemoveFixtureTreeOutlastsAWriter(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "fixture")
	objects := filepath.Join(root, ".git", "objects")
	if err := os.MkdirAll(objects, 0o755); err != nil {
		t.Fatal(err)
	}
	stop := time.Now().Add(300 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for index := 0; time.Now().Before(stop); index++ {
			// A file of its own each time, in a folder that is never made
			// again once the removal has taken it.
			_ = os.WriteFile(filepath.Join(objects, "maintenance-"+strconv.Itoa(index)), nil, 0o600)
		}
	}()
	err := removeFixtureTree(root)
	<-done
	if err != nil {
		t.Fatalf("removeFixtureTree() error = %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the fixture is still there: %v", err)
	}
}

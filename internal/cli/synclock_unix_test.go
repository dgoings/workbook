//go:build !windows

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A command that finds another synchronization of its clone in progress says
// on standard error what it is waiting for, keeps its JSON document clean, and
// runs once the other one finishes. The lock is held here the way another
// process holds it: an flock on the file.
func TestFetchSaysWhatItWaitsForOnStandardError(t *testing.T) {
	t.Parallel()
	first, second := cliSyncRepositories(t)
	cliCreateTask(t, first, "Fetched after the wait")
	if code, _, stderr := run(t, first, "push"); code != 0 {
		t.Fatalf("push = %d; stderr = %q", code, stderr)
	}
	directory := filepath.Join(second, ".git", "workbook")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(directory, "sync.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := &watcherOutput{}, &watcherOutput{}
	done := make(chan int, 1)
	go func() {
		done <- Run(context.Background(), []string{"fetch", "--json"}, second, strings.NewReader(""), stdout, stderr)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(stderr.String(), "workbook: waiting for another Workbook process to finish synchronizing") {
		if time.Now().After(deadline) {
			t.Fatalf("no waiting notice; stderr = %q", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case code := <-done:
		t.Fatalf("fetch exited %d while the lock was held", code)
	default:
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("fetch = %d; stderr = %q", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("fetch did not finish after the lock was released")
	}
	assertJSONResult(t, stdout.String(), "fetch")
	if strings.Contains(stdout.String(), "waiting") {
		t.Fatalf("the notice reached the JSON document: %q", stdout.String())
	}
	if got := strings.Count(stderr.String(), "\n"); got != 1 {
		t.Fatalf("stderr = %q, want only the notice", stderr.String())
	}
}

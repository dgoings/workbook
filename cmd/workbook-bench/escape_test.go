package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	escapeHelperPIDFile = "WORKBOOK_BENCH_ESCAPE_PID_FILE"
	escapeHelperParent  = "WORKBOOK_BENCH_ESCAPE_PARENT"
)

// TestEscapedDescendantHelper is not a test. Run by the script below with its
// environment set, it is a descendant that leaves the measured command's
// process group, as one forked while a group kill is in flight can on darwin,
// and keeps the output it inherited open until the test that started it ends.
func TestEscapedDescendantHelper(t *testing.T) {
	pidFile := os.Getenv(escapeHelperPIDFile)
	if pidFile == "" {
		return
	}
	parent, _ := strconv.Atoi(os.Getenv(escapeHelperParent))
	if err := syscall.Setpgid(0, 0); err != nil {
		os.Exit(1)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(1)
	}
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if parent <= 0 || syscall.Kill(parent, 0) != nil {
			break
		}
	}
	os.Exit(0)
}

// A metadata command that times out returns once the command itself is gone,
// even when a descendant that escaped the group kill still holds the output it
// inherited. Such a descendant used to hold the output pipe open, and the call
// waited out the whole drain delay for it: macOS CI reported 5.02s against a
// 20ms timeout, the 5s being commandWaitDelay.
func TestBenchmarkEnvironmentDoesNotWaitForAnEscapedDescendant(t *testing.T) {
	binaryDirectory := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "escaped.pid")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workbookPath := filepath.Join(binaryDirectory, "workbook")
	writeExecutableScript(t, filepath.Join(binaryDirectory, "git"),
		escapeHelperPIDFile+"='"+pidFile+"' "+escapeHelperParent+"="+strconv.Itoa(os.Getpid())+
			" '"+executable+"' -test.run='^TestEscapedDescendantHelper$' &\n"+
			"while [ ! -s '"+pidFile+"' ]; do :; done\n"+
			"exec /bin/sleep 30")
	writeExecutableScript(t, filepath.Join(binaryDirectory, "go"), "printf 'go version test\\n'")
	writeExecutableScript(t, workbookPath, "printf 'unused\\n'")
	t.Setenv("PATH", binaryDirectory)
	t.Cleanup(func() {
		if contents, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(contents))); err == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	const timeout = 3 * time.Second
	startedAt := time.Now()
	_, err = benchmarkEnvironment(context.Background(), workbookPath, timeout)
	elapsed := time.Since(startedAt)
	if err == nil || !strings.Contains(err.Error(), "timed out after 3s") {
		t.Fatalf("benchmarkEnvironment error = %v, want the git timeout", err)
	}
	if contents, _ := os.ReadFile(pidFile); len(contents) == 0 {
		t.Fatalf("the escaping descendant never started within %s; the case was not exercised", timeout)
	}
	// Waiting out the drain delay is the failure; anything well short of it
	// is load.
	if elapsed >= timeout+commandWaitDelay*3/4 {
		t.Fatalf("benchmarkEnvironment returned after %s, want it not to wait out the %s drain delay for an escaped descendant",
			elapsed, commandWaitDelay)
	}
}

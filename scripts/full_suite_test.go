package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
)

// fullSuiteFixture runs scripts/full-suite.sh against a fake `go` that records
// its `go test` arguments, prints one JSON event, and exits with
// FAKE_GO_TEST_STATUS; `go run` (the skipreport step) copies stdin through.
type fullSuiteFixture struct {
	root, script, bin, reports, lock, argsFile string
}

func newFullSuiteFixture(t *testing.T) fullSuiteFixture {
	t.Helper()
	root, _ := paths(t)
	directory := t.TempDir()
	f := fullSuiteFixture{
		root:     root,
		script:   filepath.Join(root, "scripts", "full-suite.sh"),
		bin:      filepath.Join(directory, "bin"),
		reports:  filepath.Join(directory, "reports"),
		lock:     filepath.Join(directory, "full-suite.lock"),
		argsFile: filepath.Join(directory, "go-test-args"),
	}
	if err := os.Mkdir(f.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := `#!/bin/sh
case $1 in
test)
	shift
	printf '%s\n' "$@" >"$FAKE_GO_ARGS"
	echo '{"Action":"pass","Package":"example","Elapsed":1}'
	exit "${FAKE_GO_TEST_STATUS:-0}"
	;;
run) cat ;;
*) exit 2 ;;
esac
`
	testenv.WriteExecutable(t, filepath.Join(f.bin, "go"), []byte(fake))
	return f
}

func (f fullSuiteFixture) run(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	command := exec.Command("/bin/sh", append([]string{f.script}, args...)...)
	command.Dir = f.root
	command.Env = append(os.Environ(),
		"PATH="+f.bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin",
		"WORKBOOK_TEST_REPORT_DIR="+f.reports,
		"WORKBOOK_FULL_SUITE_LOCK="+f.lock,
		"FAKE_GO_ARGS="+f.argsFile,
		"WORKBOOK_TEST_P=",
		"WORKBOOK_TEST_PARALLEL=",
	)
	command.Env = append(command.Env, env...)
	output, err := command.CombinedOutput()
	return string(output), err
}

func (f fullSuiteFixture) goTestArgs(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.argsFile)
	if err != nil {
		t.Fatalf("fake go test never ran: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// Mutation witness: dropping the caps, -count=1 (a cached result measures
// nothing), the report file, or the lock release breaks the documented
// one-run-at-a-time practice in AGENTS.md.
func TestFullSuiteRunsAtMeasuredCapsAndKeepsJSON(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	output, err := f.run(t, nil, "-run", "TestSync")
	if err != nil {
		t.Fatalf("full-suite.sh: %v\n%s", err, output)
	}
	got := strings.Join(f.goTestArgs(t), " ")
	want := "-p 2 -parallel 4 -count=1 -timeout 45m -json -run TestSync ./..."
	if got != want {
		t.Fatalf("go test args = %q, want %q", got, want)
	}
	reports, err := filepath.Glob(filepath.Join(f.reports, "*.json"))
	if err != nil || len(reports) != 1 {
		t.Fatalf("reports = %v (%v), want one JSON report", reports, err)
	}
	data, err := os.ReadFile(reports[0])
	if err != nil || !strings.Contains(string(data), `"Action":"pass"`) {
		t.Fatalf("report %s = %q (%v), want the go test -json stream", reports[0], data, err)
	}
	if !strings.Contains(output, reports[0]) {
		t.Fatalf("output does not name the report %s:\n%s", reports[0], output)
	}
	if _, err := os.Stat(f.lock); !os.IsNotExist(err) {
		t.Fatalf("lock %s left behind after the run (stat err %v)", f.lock, err)
	}
}

// Agents run the short suite through this script so that it is covered by the
// same one-run lock as a full run. Mutation witness: handling -short outside
// the lock, or not passing it to go test, fails here.
func TestFullSuiteShortRunTakesTheSameLock(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	output, err := f.run(t, nil, "-short")
	if err != nil {
		t.Fatalf("full-suite.sh -short: %v\n%s", err, output)
	}
	got := strings.Join(f.goTestArgs(t), " ")
	want := "-p 2 -parallel 4 -count=1 -timeout 45m -json -short ./..."
	if got != want {
		t.Fatalf("go test args = %q, want %q", got, want)
	}
	if !strings.Contains(output, "go test -p 2 -parallel 4 -short ./...") {
		t.Fatalf("output does not say this run is short:\n%s", output)
	}

	if err := os.Remove(f.argsFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.lock, 0o755); err != nil {
		t.Fatal(err)
	}
	// This test process is alive, so it stands in for a run in progress.
	holder := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(filepath.Join(f.lock, "pid"), []byte(holder+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err = f.run(t, nil, "-short")
	if err == nil || !strings.Contains(output, "another run (pid "+holder+")") {
		t.Fatalf("full-suite.sh -short beside a live holder: err %v, output:\n%s", err, output)
	}
	if _, statErr := os.Stat(f.argsFile); !os.IsNotExist(statErr) {
		t.Fatalf("go test ran despite the held lock")
	}
}

func TestFullSuiteCapsCanBeOverridden(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	if output, err := f.run(t, []string{"WORKBOOK_TEST_P=18", "WORKBOOK_TEST_PARALLEL=9"}); err != nil {
		t.Fatalf("full-suite.sh: %v\n%s", err, output)
	}
	got := strings.Join(f.goTestArgs(t)[:4], " ")
	if got != "-p 18 -parallel 9" {
		t.Fatalf("caps = %q, want the overrides", got)
	}
}

func TestFullSuiteExitsWithGoTestStatus(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	output, err := f.run(t, []string{"FAKE_GO_TEST_STATUS=3"})
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 3 {
		t.Fatalf("full-suite.sh err = %v, want exit 3 from go test\n%s", err, output)
	}
	if _, err := os.Stat(f.lock); !os.IsNotExist(err) {
		t.Fatalf("lock %s left behind after a failed run (stat err %v)", f.lock, err)
	}
}

func TestFullSuiteRefusesASecondRun(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	if err := os.Mkdir(f.lock, 0o755); err != nil {
		t.Fatal(err)
	}
	// This test process is alive, so it stands in for a run in progress.
	holder := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(filepath.Join(f.lock, "pid"), []byte(holder+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := f.run(t, nil)
	if err == nil {
		t.Fatalf("full-suite.sh ran beside a live holder:\n%s", output)
	}
	if !strings.Contains(output, "pid "+holder) {
		t.Fatalf("output does not name the holder %s:\n%s", holder, output)
	}
	if _, statErr := os.Stat(f.argsFile); !os.IsNotExist(statErr) {
		t.Fatalf("go test ran despite the held lock")
	}
	if _, statErr := os.Stat(filepath.Join(f.lock, "pid")); statErr != nil {
		t.Fatalf("refused run removed the holder's lock: %v", statErr)
	}
}

func TestFullSuiteTakesOverALockFromAGoneRun(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	gone := exec.Command("/bin/sh", "-c", "exit 0")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.lock, 0o755); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(gone.ProcessState.Pid())
	if err := os.WriteFile(filepath.Join(f.lock, "pid"), []byte(pid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := f.run(t, nil)
	if err != nil {
		t.Fatalf("full-suite.sh did not take over a stale lock: %v\n%s", err, output)
	}
	f.goTestArgs(t)
}

func TestFullSuiteRequiresGoInPath(t *testing.T) {
	t.Parallel()
	f := newFullSuiteFixture(t)
	output, err := f.run(t, []string{"PATH=" + t.TempDir()})
	if err == nil || !strings.Contains(output, "go is required") {
		t.Fatalf("full-suite.sh without go: err %v, output %q", err, output)
	}
}

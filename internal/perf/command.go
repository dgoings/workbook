package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// CommandSpec describes one bounded command measurement.
type CommandSpec struct {
	Binary      string
	Args        []string
	Directory   string
	Environment []string
	Timeout     time.Duration
}

// TraceCursor counts Git process starts written after it was opened or last
// read, so a server's shared Trace2 file can be sampled per request.
type TraceCursor struct {
	path   string
	offset int64
}

type traceEvent struct {
	Event string   `json:"event"`
	Argv  []string `json:"argv"`
	Name  string   `json:"name"`
}

// TraceCounts summarizes the Git work a Trace2 event file recorded since a
// cursor last read it. Commands tallies Trace2's own `cmd_name` events, which
// name the Git subcommand each process ran, so a caller can price a unit of work
// by the command that defines it rather than by a raw process total.
type TraceCounts struct {
	GitProcesses int
	Commands     map[string]int
}

// commandWaitDelay bounds how long a finished command's output may still be
// draining before os/exec abandons it. It is not a bound on the command. Buffers
// on Cmd.Stdout and Cmd.Stderr make os/exec give the child a pipe and copy it in
// a goroutine, and Cmd.Wait reaps the child first and only then waits this long
// for that goroutine to report that it has drained the pipe, returning
// ErrWaitDelay if it does not. On a healthy run the only thing this has to cover
// is getting the copying goroutine back onto a core after the child has already
// exited.
//
// It was 100ms, which made it a stopwatch rather than a guard. A command that
// wrote nothing, spawned nothing and exited cleanly was recorded as ExitCode -1
// with "exec: WaitDelay expired before I/O complete" whenever the machine was
// too busy to schedule the copier within a tenth of a second: an operator
// benchmarking on a loaded machine got a failed sample for a command that had
// succeeded, and a whole-tree test run hit the same thing. Five seconds is the
// number objectBatchWaitDelay already uses in internal/gitstore/batchstream.go
// for the same job. It costs nothing on a healthy run, where the copier has
// finished before Wait polls it and no timer is armed at all, and it still
// bounds the one case ReapProcessGroup documents this for: a command that exits
// leaving a descendant behind that holds the pipe open.
//
// The bounded commands in this package now write their output to files (see
// outputCapture), so no output pipe is left for a descendant to hold and the
// delay covers only a stdin copier, as runStorageGit's.
const commandWaitDelay = 5 * time.Second

// OpenTraceCursor opens a Trace2 event file and starts counting after its
// existing contents.
func OpenTraceCursor(path string) (*TraceCursor, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve Trace2 path: %w", err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("stat Trace2 path: %w", err)
	}
	return &TraceCursor{path: absPath, offset: info.Size()}, nil
}

// CountNewGitProcesses returns the number of Trace2 start events written
// since the cursor's last count.
func (cursor *TraceCursor) CountNewGitProcesses() (int, error) {
	counts, err := cursor.CountNew()
	return counts.GitProcesses, err
}

// CountNew returns the Git process starts and per-subcommand tallies written
// since the cursor's last count, and advances the cursor past them.
func (cursor *TraceCursor) CountNew() (TraceCounts, error) {
	counts := TraceCounts{Commands: map[string]int{}}
	file, err := os.Open(cursor.path)
	if err != nil {
		return TraceCounts{}, fmt.Errorf("open Trace2 event file: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return TraceCounts{}, fmt.Errorf("stat Trace2 event file: %w", err)
	}
	if info.Size() < cursor.offset {
		cursor.offset = 0
	}
	if _, err := file.Seek(cursor.offset, io.SeekStart); err != nil {
		return TraceCounts{}, fmt.Errorf("seek Trace2 event file: %w", err)
	}

	data, err := io.ReadAll(file)
	if err != nil {
		return TraceCounts{}, fmt.Errorf("read Trace2 event file: %w", err)
	}
	lastNewline := bytes.LastIndexByte(data, '\n')
	if lastNewline < 0 {
		return counts, nil
	}
	data = data[:lastNewline+1]
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var event traceEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return TraceCounts{}, fmt.Errorf("parse Trace2 event: %w", err)
		}
		switch {
		case event.Event == "start" && len(event.Argv) > 0:
			counts.GitProcesses++
		case event.Event == "cmd_name" && event.Name != "":
			counts.Commands[event.Name]++
		}
	}
	cursor.offset += int64(len(data))
	return counts, nil
}

// CommandMeasurement preserves a command's measurement and its output streams.
type CommandMeasurement struct {
	Sample Sample
	Stdout []byte
	Stderr []byte
	// GitCommands tallies the Trace2 cmd_name of every Git process the
	// measured command started, by subcommand. It is not part of Sample, so a
	// report carries it only where a family copies it out.
	GitCommands map[string]int
}

// MeasureCommandOutput runs a command under a fresh Trace2 event file and
// returns its elapsed runtime, exit outcome, Git process count, and output
// streams.
func MeasureCommandOutput(ctx context.Context, spec CommandSpec) CommandMeasurement {
	measurement := CommandMeasurement{Sample: Sample{ExitCode: -1}}
	traceFile, err := os.CreateTemp("", "workbook-git-trace-*.json")
	if err != nil {
		measurement.Sample.Error = fmt.Sprintf("create Trace2 event file: %v", err)
		return measurement
	}
	tracePath := traceFile.Name()
	traceFile.Close()
	defer os.Remove(tracePath)

	absTracePath, err := filepath.Abs(tracePath)
	if err != nil {
		measurement.Sample.Error = fmt.Sprintf("resolve Trace2 event file: %v", err)
		return measurement
	}
	cursor, err := OpenTraceCursor(absTracePath)
	if err != nil {
		measurement.Sample.Error = err.Error()
		return measurement
	}

	commandContext, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	command := exec.CommandContext(commandContext, spec.Binary, spec.Args...)
	command.Dir = spec.Directory
	command.Env = append(append(os.Environ(), spec.Environment...), "GIT_TRACE2_EVENT="+absTracePath)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	command.WaitDelay = commandWaitDelay
	capture, err := captureOutput(command, false)
	if err != nil {
		measurement.Sample.Error = err.Error()
		return measurement
	}
	defer capture.close()

	startedAt := time.Now()
	err = command.Run()
	measurement.Sample.Duration = time.Since(startedAt)
	// Reap only once the duration is stamped. This is a measurement harness, so
	// the kill(2) belongs to the harness rather than to the command it prices.
	ReapProcessGroup(command.Process)
	var readErr error
	measurement.Stdout, measurement.Stderr, readErr = capture.read()
	if err == nil {
		err = readErr
	}
	if err == nil {
		measurement.Sample.ExitCode = 0
	} else {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			measurement.Sample.ExitCode = exitError.ExitCode()
		}
		measurement.Sample.TimedOut = commandContext.Err() == context.DeadlineExceeded
		measurement.Sample.Error = stderrSummary(string(measurement.Stderr), err)
	}

	counts, traceErr := cursor.CountNew()
	if traceErr != nil {
		if measurement.Sample.Error == "" {
			measurement.Sample.Error = traceErr.Error()
		}
		return measurement
	}
	measurement.Sample.GitProcesses = counts.GitProcesses
	measurement.GitCommands = counts.Commands
	return measurement
}

// outputCapture holds a bounded command's output in files rather than pipes.
//
// A pipe is held open by every descendant that inherited it, and os/exec waits
// for the pipe as well as for the command. A descendant left behind by a
// command that exited on its own, or one that escaped the group kill — darwin
// can let one forked while the kill is in flight miss it — kept Run waiting out
// the whole commandWaitDelay after the command itself was dead, and then
// reported the command as failed with "exec: WaitDelay expired before I/O
// complete" whatever its exit status. A file is read once the command is
// waited on, whoever else still holds it, and ReapProcessGroup then ends any
// descendant left in the group. cmd/workbook-bench made the same change in
// its commandOutput.
type outputCapture struct {
	stdout, stderr *os.File
}

// captureOutput points command's output at fresh temporary files. With
// combined, both streams go to one file, as CombinedOutput would interleave
// them, and read returns it as stdout.
func captureOutput(command *exec.Cmd, combined bool) (*outputCapture, error) {
	stdout, err := os.CreateTemp("", "workbook-perf-stdout-")
	if err != nil {
		return nil, fmt.Errorf("capture output: %w", err)
	}
	capture := &outputCapture{stdout: stdout}
	if !combined {
		stderr, err := os.CreateTemp("", "workbook-perf-stderr-")
		if err != nil {
			capture.close()
			return nil, fmt.Errorf("capture output: %w", err)
		}
		capture.stderr = stderr
	}
	command.Stdout = capture.stdout
	command.Stderr = capture.stdout
	if capture.stderr != nil {
		command.Stderr = capture.stderr
	}
	return capture, nil
}

// read returns what the command wrote. It is called after the command was
// waited on.
func (capture *outputCapture) read() ([]byte, []byte, error) {
	stdout, err := os.ReadFile(capture.stdout.Name())
	if err != nil {
		return nil, nil, fmt.Errorf("read captured output: %w", err)
	}
	if capture.stderr == nil {
		return stdout, nil, nil
	}
	stderr, err := os.ReadFile(capture.stderr.Name())
	if err != nil {
		return stdout, nil, fmt.Errorf("read captured output: %w", err)
	}
	return stdout, stderr, nil
}

func (capture *outputCapture) close() {
	for _, file := range []*os.File{capture.stdout, capture.stderr} {
		if file != nil {
			file.Close()
			os.Remove(file.Name())
		}
	}
}

// MeasureCommand preserves the original sample-only measurement API.
func MeasureCommand(ctx context.Context, spec CommandSpec) Sample {
	return MeasureCommandOutput(ctx, spec).Sample
}

func stderrSummary(stderr string, commandErr error) string {
	for _, line := range strings.FieldsFunc(stderr, func(r rune) bool {
		return r == '\n' || r == '\r'
	}) {
		if summary := strings.TrimSpace(line); summary != "" {
			return summary
		}
	}
	return commandErr.Error()
}

package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A Chrome that never writes its DevTools port is not left to use up the
// page's deadline: it is killed at the launch deadline and started once more
// on an emptied profile, and the page is driven by the second one. This is
// what a loaded CI runner does now and then — several Chromes started
// together, and one of them never comes up.
func TestBrowserLaunchThatNeverComesUpIsStartedAgain(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	chrome := requireChrome(t)
	profile := browserProfile(t)
	var launches atomic.Int32
	stop, launched, _, err := startBrowser(profile, 15*time.Second, 2, func(arguments []string) *exec.Cmd {
		if launches.Add(1) == 1 {
			// Stands in for a Chrome that hangs before writing its port,
			// after it has left something in the profile.
			if err := os.WriteFile(filepath.Join(profile, "left-behind"), []byte("x"), 0o600); err != nil {
				t.Error(err)
			}
			return browserCommand(node, "-e", "setTimeout(() => {}, 120000)")
		}
		return browserCommand(chrome, arguments...)
	})
	if err != nil {
		t.Fatalf("the second launch did not bring Chrome up: %v", err)
	}
	t.Cleanup(stop)
	if got := launches.Load(); got != 2 || launched != 2 {
		t.Errorf("Chrome was launched %d times and startBrowser counted %d, want 2", got, launched)
	}
	if _, err := os.Stat(filepath.Join(profile, "left-behind")); !os.IsNotExist(err) {
		t.Errorf("the second launch was given the first one's profile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(profile, "DevToolsActivePort")); err != nil {
		t.Errorf("startBrowser returned before Chrome wrote its port: %v", err)
	}
}

// A Chrome that never comes up on any launch fails the test promptly with a
// message that says so, instead of a page deadline that names a page, and
// leaves no launch running.
func TestBrowserLaunchThatNeverComesUpFailsSayingSo(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	profile := browserProfile(t)
	var started []*exec.Cmd
	const deadline = time.Second
	begun := time.Now()
	_, _, _, err := startBrowser(profile, deadline, 2, func([]string) *exec.Cmd {
		command := browserCommand(node, "-e", "setTimeout(() => {}, 120000)")
		started = append(started, command)
		return command
	})
	elapsed := time.Since(begun)
	if err == nil {
		t.Fatal("a Chrome that never wrote its port was reported as started")
	}
	if !strings.Contains(err.Error(), "never wrote its DevTools port") || !strings.Contains(err.Error(), "2 launches") {
		t.Errorf("the failure does not say Chrome never came up on either launch: %v", err)
	}
	if elapsed > 2*deadline+10*time.Second {
		t.Errorf("giving up on two %s launches took %s", deadline, elapsed)
	}
	if len(started) != 2 {
		t.Fatalf("Chrome was launched %d times, want 2", len(started))
	}
	for i, command := range started {
		if command.ProcessState == nil {
			t.Errorf("launch %d was left running", i+1)
		}
	}
}

// The browser tests run half as many Chromes at once as the machine has CPUs,
// from one to four.
func TestBrowserSlotsFollowTheMachinesCPUs(t *testing.T) {
	t.Parallel()
	for cpus, want := range map[int]int{1: 1, 2: 1, 3: 2, 4: 2, 7: 4, 18: 4} {
		if got := browserSlotCount(cpus); got != want {
			t.Errorf("%d CPUs get %d browser slots, want %d", cpus, got, want)
		}
	}
}

func TestBrowserDriverTimeoutNamesItsLastStep(t *testing.T) {
	t.Parallel()
	for stderr, want := range map[string]string{
		"":                                      "none: it never reached Chrome",
		"step: find Chrome's page\n":            `"find Chrome's page"`,
		"step: a\nnoise\nstep: load http://x\n": `"load http://x"`,
	} {
		if got := lastDriverStep(stderr); got != want {
			t.Errorf("lastDriverStep(%q) = %s, want %s", stderr, got, want)
		}
	}
}

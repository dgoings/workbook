package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/testenv"
)

// A real browser, for the questions the Node harness cannot answer. That
// harness is a fake DOM with no layout engine, so it can say what the client
// built but not where any of it landed: whether the Save row is on the screen,
// or whether a sidebar scrolls. These tests serve the board from an httptest
// server, open it in headless Chrome at an exact viewport, and read the
// geometry back with a script evaluated in the page.
//
// Chrome is driven over the DevTools protocol from node, which the client
// tests already require, because --window-size alone does not decide the
// viewport: headless Chrome reserves part of the window, and a test of what
// fits in 1280x720 has to be looking at 1280x720.

// chromeCandidates are the names and install paths a Chrome or Chromium is
// found under, after WORKBOOK_TEST_CHROME.
func chromeCandidates() []string {
	candidates := []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"}
	switch runtime.GOOS {
	case "darwin":
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium")
	case "windows":
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LocalAppData")} {
			if root != "" {
				candidates = append(candidates, filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
	}
	return candidates
}

// requireChrome finds a Chrome to run, or records that this machine has none.
func requireChrome(t *testing.T) string {
	t.Helper()
	if configured := os.Getenv("WORKBOOK_TEST_CHROME"); configured != "" {
		return configured
	}
	for _, candidate := range chromeCandidates() {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	testenv.MissingCapability(t, "Chrome or Chromium is required to measure the board's layout in a real browser (set WORKBOOK_TEST_CHROME to its path)")
	return ""
}

// browserPage is one page load at one viewport.
type browserPage struct {
	Width, Height int
	// Path is the board address to open, such as /tasks/<id>.
	Path string
	// Setup, when set, is an expression evaluated in the page once it has
	// loaded and before Keys are pressed. It may be a promise.
	Setup string
	// Keys are pressed in order after Setup, as real key events, so a
	// control's built-in keyboard behavior runs the way it does for a reader.
	// Each is a key name the driver knows: ArrowLeft, ArrowRight, ArrowUp,
	// ArrowDown, Tab, Space or Enter.
	Keys []string
	// Script is an expression evaluated in the page once it has loaded, after
	// Setup and Keys. It may be a promise; what it resolves to is decoded into
	// the result.
	Script string
	// Screenshot, when set, is a file a PNG of the viewport is written to
	// after the script has run.
	Screenshot string
	// Phone loads the page the way a phone's own browser does: a mobile
	// viewport at a phone's pixel density, touch input instead of a mouse, and
	// a phone browser's user agent. It also gives the page's scripts real
	// touch input to call on, as touchInput (see phoneInput in the driver).
	Phone bool
	// BeforeLoad, when set, is a script run in every document the page loads,
	// before any of the page's own scripts: a place to watch for what the page
	// does from its first line, or to take something away from it.
	BeforeLoad string
	// Reload loads the page a second time, in the same browser and profile,
	// after Setup and Keys and before Script, so Script reads what a reader
	// coming back to the board finds.
	Reload bool
	// Typing gives the page's scripts the keyboard half of touchInput on a
	// desktop page: touchInput({ text }), touchInput({ key: "Enter" }) and
	// touchInput({ compose }), with no touch emulation and no phone viewport.
	// A phone page has it already.
	Typing bool
	// Manifest asks the browser for the page's web manifest before Script
	// runs, the way it does when a reader adds the page to a home screen, and
	// answers what it found beside the script's own result: the result is
	// then {"page": <the script's value>, "manifest": <Page.getAppManifest>}.
	Manifest bool
	// Opened, when set, follows a page that Script opens in a window of its
	// own. Script is then evaluated as if a reader's click ran it, so the
	// browser lets it open a window.
	Opened *openedPage
	// ColorScheme, when set to "light" or "dark", is the prefers-color-scheme
	// the page is shown with, in place of the machine's own setting.
	ColorScheme string
}

// openedPage is a window the page's script opened: Script is evaluated in it
// once its address holds URL, and Then is evaluated back in the first page
// after that. The result is then {"page": <Script's value>, "opened": <the
// opened page's value>, "then": <Then's value>}.
type openedPage struct {
	URL    string
	Script string
	Then   string
}

// browserSlots caps how many Chromes the package runs at once. The layout
// tests are parallel, and a dozen browsers starting together on a loaded
// machine is slow enough to look like a hang. The cap is half the machine's
// CPUs, from one to four: a three-CPU CI runner, which also runs every other
// package's tests beside these, gets two.
var browserSlots = make(chan struct{}, browserSlotCount(runtime.NumCPU()))

func browserSlotCount(cpus int) int {
	return min(max((cpus+1)/2, 1), 4)
}

// holdBrowserSlot waits for a turn to run a Chrome and returns the function
// that gives it back.
func holdBrowserSlot() (release func()) {
	browserSlots <- struct{}{}
	return func() { <-browserSlots }
}

// browserDeadline is how long one page load may take once Chrome is up,
// before the test gives up on it rather than waiting for the package timeout.
const browserDeadline = 60 * time.Second

// browserStartDeadline is how long one Chrome may take to write its DevTools
// port, and browserStartAttempts how many Chromes are tried before the test
// fails. A Chrome on an idle machine writes it in well under a second and on
// a heavily loaded one in a few; one that has not in 30 seconds has stalled,
// and a fresh one is started in its place rather than waited on further.
const (
	browserStartDeadline = 30 * time.Second
	browserStartAttempts = 2
)

// openInBrowser serves handler, loads page in headless Chrome, and decodes
// what the page's script resolved to into result.
func openInBrowser(t *testing.T, handler http.Handler, page browserPage, result any) {
	t.Helper()
	node := requireBrowserNode(t)
	chrome := requireChrome(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	release := holdBrowserSlot()
	output, times, err := driveBrowser(node, chrome, browserProfile(t), server.URL, page, browserDeadline)
	release()
	times.log(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output, result); err != nil {
		t.Fatalf("decode the page's answer %q: %v", strings.TrimSpace(string(output)), err)
	}
}

// browserProfile makes the directory one Chrome keeps its profile in. It is
// not t.TempDir, which fails the test when its one removal attempt does: on
// Linux, Chrome's helper processes outlive the killed browser for a moment
// and can still be writing into the profile, so the removal finds the
// directory "not empty". This one retries for a few seconds, and a directory
// that still will not go is logged rather than failing a test that passed.
func browserProfile(t *testing.T) string {
	t.Helper()
	profile, err := os.MkdirTemp("", "workbook-browser-profile-")
	if err != nil {
		t.Fatalf("make Chrome's profile directory: %v", err)
	}
	t.Cleanup(func() {
		var err error
		for attempt := 0; attempt < 50; attempt++ {
			if err = os.RemoveAll(profile); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("leave Chrome's profile directory %s behind: %v", profile, err)
	})
	return profile
}

// browserArguments are the arguments one Chrome is started with on profile.
func browserArguments(profile string) []string {
	arguments := []string{
		"--headless", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
		"--disable-extensions", "--disable-background-networking", "--disable-sync",
		// Without it, Chrome on macOS can ask the login keychain for its
		// storage key, which on a desktop is a dialog nobody is there to answer.
		"--use-mock-keychain",
		// A page another page opens takes the front, and Chrome then runs the
		// page behind it, or the one in front of a window it counts as
		// covered, at background priority. Beside a full test run on a small
		// machine that is next to no processor time: on the macOS runner a
		// page of one line took 28 s to answer and the opened body never did.
		"--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows",
		"--disable-background-timer-throttling",
		"--hide-scrollbars", "--remote-debugging-port=0", "--user-data-dir=" + profile,
		"--window-size=1920,1200", "about:blank",
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		// Chrome refuses to start its sandbox as root, which is how a CI
		// container usually runs.
		arguments = append([]string{"--no-sandbox"}, arguments...)
	}
	return arguments
}

// browserCommand is the one command a browser launch runs: Chrome, or in the
// launch tests a stand-in for a Chrome that never comes up. It runs in
// testProcessEnvironment, so the machine's proxy settings do not reach it.
func browserCommand(path string, arguments ...string) *exec.Cmd {
	command := exec.Command(path, arguments...)
	command.Env = testProcessEnvironment(os.Environ())
	return command
}

// browserTimes is how long one page load spent in each part, for the log a
// browser test leaves: CI runners differ by an order of magnitude in how long
// Chrome takes to come up, and that is not visible in a test's total.
type browserTimes struct {
	// Launch is from the first Chrome being started to one writing its
	// DevTools port, across Launches launches; zero when none came up.
	Launch   time.Duration
	Launches int
	// Driver is from Chrome being up to the driver finishing or being killed,
	// not counting the time Chrome takes to stop afterwards.
	Driver time.Duration
}

func (times browserTimes) log(t *testing.T) {
	t.Helper()
	if times.Launches == 0 {
		return
	}
	t.Logf("Chrome came up in %s (launch %d of %d); the driver ran for %s",
		times.Launch.Round(time.Millisecond), times.Launches, browserStartAttempts, times.Driver.Round(time.Millisecond))
}

// startBrowser starts a browser on profile with command and, once it has
// written its DevTools port, returns the function that stops it: that kills
// it and returns when it has exited. A launch that has not written the port
// within startDeadline, or that exits first, is killed and the next starts on
// an emptied profile, up to attempts launches. launches is how many were
// started and took how long the whole start took, from the first launch to the
// port. On an error no launch is left running.
func startBrowser(profile string, startDeadline time.Duration, attempts int, command func(arguments []string) *exec.Cmd) (stop func(), launches int, took time.Duration, err error) {
	launched, launches, took, err := startWatchedBrowser(profile, startDeadline, attempts, command)
	if err != nil {
		return nil, launches, took, err
	}
	return launched.stop, launches, took, nil
}

// launchedBrowser is a Chrome startWatchedBrowser has up: stop kills it and
// returns once it has exited, exited is closed when it exits, by itself or
// stopped, and said keeps the end of what it printed.
type launchedBrowser struct {
	stop   func()
	exited <-chan struct{}
	said   *boundedBuffer
}

// startWatchedBrowser is startBrowser, keeping hold of the Chrome's exit and
// output so that a driver that fails can say whether Chrome went away under
// it: a Chrome that crashed or was killed by the system is the machine's
// failure, not the page's.
func startWatchedBrowser(profile string, startDeadline time.Duration, attempts int, command func(arguments []string) *exec.Cmd) (browser *launchedBrowser, launches int, took time.Duration, err error) {
	portFile := filepath.Join(profile, "DevToolsActivePort")
	var failures []string
	begun := time.Now()
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			if err := emptyDirectory(profile); err != nil {
				return nil, attempt - 1, time.Since(begun), fmt.Errorf("empty Chrome's profile for another launch: %w", err)
			}
		}
		browser := command(browserArguments(profile))
		// Chrome's helper processes hold its output too, and can outlive it
		// for a moment; the wait for Chrome does not wait longer than this
		// for them.
		browser.WaitDelay = 2 * time.Second
		var stderr boundedBuffer
		browser.Stdout = &stderr
		browser.Stderr = &stderr
		if err := browser.Start(); err != nil {
			return nil, attempt, time.Since(begun), fmt.Errorf("start Chrome: %w", err)
		}
		exited := make(chan struct{})
		go func() {
			_ = browser.Wait()
			close(exited)
		}()
		started := time.Now()
		failure := ""
		for failure == "" {
			if port, err := os.ReadFile(portFile); err == nil && strings.TrimSpace(strings.SplitN(string(port), "\n", 2)[0]) != "" {
				return &launchedBrowser{
					stop: func() {
						_ = browser.Process.Kill()
						<-exited
					},
					exited: exited,
					said:   &stderr,
				}, attempt, time.Since(begun), nil
			}
			select {
			case <-exited:
				failure = fmt.Sprintf("exited after %s", time.Since(started).Round(time.Millisecond))
			case <-time.After(startDeadline - time.Since(started)):
				failure = fmt.Sprintf("was still silent after %s", startDeadline)
			case <-time.After(50 * time.Millisecond):
			}
		}
		_ = browser.Process.Kill()
		<-exited
		if output := strings.TrimSpace(stderr.String()); output != "" {
			failure += ": " + output
		}
		failures = append(failures, fmt.Sprintf("launch %d %s", attempt, failure))
	}
	return nil, attempts, time.Since(begun), fmt.Errorf("Chrome never wrote its DevTools port on any of %d launches:\n%s", attempts, strings.Join(failures, "\n"))
}

// emptyDirectory removes what is in directory and keeps the directory.
func emptyDirectory(directory string) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(directory, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// boundedBuffer keeps the last few kilobytes written to it: what a Chrome that
// failed to start printed, without holding all a chatty one says.
type boundedBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if extra := len(b.data) - 4096; extra > 0 {
		b.data = append(b.data[:0], b.data[extra:]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

// driverWaitDelay is how long the driver's pipes are waited on once it has
// been killed at its deadline, before its run is given up on regardless.
const driverWaitDelay = 5 * time.Second

// driveBrowser starts Chrome on profile, has the node driver load page from
// the server at base, and returns what the page's script resolved to as JSON,
// with how long Chrome took to come up and the driver took to run.
// Chrome's start has its own deadline and one more launch (see startBrowser);
// deadline is the driver's, and runs from when Chrome is up. Chrome has exited
// by the time it returns, whatever happened, and a driver still running at
// deadline is killed with it. The caller holds a browser slot.
func driveBrowser(node browserNode, chrome, profile, base string, page browserPage, deadline time.Duration) ([]byte, browserTimes, error) {
	var times browserTimes
	browser, launches, took, err := startWatchedBrowser(profile, browserStartDeadline, browserStartAttempts, func(arguments []string) *exec.Cmd {
		return browserCommand(chrome, arguments...)
	})
	if err != nil {
		return nil, times, fmt.Errorf("measure %s at %dx%d: %w", page.Path, page.Width, page.Height, err)
	}
	times.Launch, times.Launches = took, launches
	// Stopped before this returns, and so before the profile directory is
	// removed: Windows cannot remove it while Chrome still holds it open.
	defer browser.stop()

	request, err := json.Marshal(map[string]any{
		"portFile":    filepath.Join(profile, "DevToolsActivePort"),
		"url":         base + page.Path,
		"width":       page.Width,
		"height":      page.Height,
		"setup":       page.Setup,
		"keys":        page.Keys,
		"expression":  page.Script,
		"screenshot":  page.Screenshot,
		"phone":       page.Phone,
		"beforeLoad":  page.BeforeLoad,
		"reload":      page.Reload,
		"manifest":    page.Manifest,
		"opened":      page.Opened,
		"typing":      page.Typing,
		"colorScheme": page.ColorScheme,
	})
	if err != nil {
		return nil, times, err
	}
	driverStarted := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	// The flags the node's version needs come before "-", which reads the
	// program from stdin.
	command := exec.CommandContext(ctx, node.path, append(append([]string{}, node.flags...), "-")...)
	command.Stdin = strings.NewReader(devtoolsDriver)
	command.Env = testProcessEnvironment(os.Environ(), "WORKBOOK_BROWSER_REQUEST="+string(request))
	command.WaitDelay = driverWaitDelay
	var stderr boundedBuffer
	command.Stderr = &stderr
	output, err := command.Output()
	times.Driver = time.Since(driverStarted)
	steps, complaint := driverSteps(stderr.String())
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, times, fmt.Errorf("measure %s at %dx%d: the browser driver did not finish within %s, so it and Chrome were killed; its last step was %s, and it got as far as:\n%s",
			page.Path, page.Width, page.Height, deadline, lastDriverStep(stderr.String()), steps)
	}
	if err != nil {
		said := complaint
		// A driver that failed because Chrome went away fails a moment before
		// Chrome's exit can be collected, so it is given that moment.
		select {
		case <-browser.exited:
			said += fmt.Sprintf("\nChrome had exited by itself; its last words were:\n%s", browser.said.String())
		case <-time.After(2 * time.Second):
		}
		return nil, times, fmt.Errorf("measure %s at %dx%d: on node %s: %w\n%s", page.Path, page.Width, page.Height, node.version, err, said)
	}
	return output, times, nil
}

// A page the first one opens is listed at its address before its document
// arrives, and on a slow machine that gap is long. The driver waits for the
// document rather than evaluating in whatever is there: a script evaluated
// too early failed with "Cannot find default execution context" on one
// Chrome, and on another never answered, so the test ran to its deadline.
func TestBrowserDriverWaitsForAnOpenedPageThatArrivesSlowly(t *testing.T) {
	t.Parallel()
	node := requireBrowserNode(t)
	chrome := requireChrome(t)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/slow" {
			time.Sleep(750 * time.Millisecond)
			_, _ = response.Write([]byte("<!doctype html><title>slow</title><p id=\"said\">arrived</p>"))
			return
		}
		_, _ = response.Write([]byte("<!doctype html><title>opener</title>"))
	}))
	t.Cleanup(server.Close)
	release := holdBrowserSlot()
	defer release()
	output, times, err := driveBrowser(node, chrome, browserProfile(t), server.URL, browserPage{
		Width: 800, Height: 600, Path: "/",
		Script: `(() => { window.open("/slow", "_blank", "noopener"); return "opened"; })()`,
		Opened: &openedPage{URL: "/slow", Script: `document.getElementById("said").textContent`},
	}, browserDeadline)
	times.log(t)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Page   string `json:"page"`
		Opened string `json:"opened"`
	}
	if err := json.Unmarshal(output, &answer); err != nil {
		t.Fatalf("decode the driver's answer %q: %v", output, err)
	}
	if answer.Page != "opened" || answer.Opened != "arrived" {
		t.Errorf("the driver answered %+v, want the opener's \"opened\" and the slow page's \"arrived\"", answer)
	}
}

// driverSteps splits what the driver wrote to its standard error into the
// steps it logged and everything else, which is what it failed with.
func driverSteps(said string) (steps, complaint string) {
	var logged, rest []string
	for _, line := range strings.SplitAfter(said, "\n") {
		if strings.HasPrefix(line, "step: ") {
			logged = append(logged, line)
		} else {
			rest = append(rest, line)
		}
	}
	return strings.Join(logged, ""), strings.Join(rest, "")
}

// lastDriverStep is the last step the driver reported on stderr, without the
// time it was reported at, so a driver killed at its deadline says where it
// was.
func lastDriverStep(stderr string) string {
	last := "none: it never reached Chrome"
	for _, line := range strings.Split(stderr, "\n") {
		if step, found := strings.CutPrefix(line, "step: "); found {
			if elapsed, rest, timed := strings.Cut(step, " ms "); timed && elapsed != "" && strings.Trim(elapsed, "0123456789") == "" {
				step = rest
			}
			last = strconv.Quote(step)
		}
	}
	return last
}

// A page that never answers does not hold the test until the package times
// out: the driver is stopped at its deadline, the failure says so and names
// the step it was stopped in, and Chrome is gone by then rather than left
// running behind the test.
//
// Nothing here is a stopwatch on the machine. The deadline runs from when
// Chrome is up, so the time Chrome takes to start, which on a loaded macOS
// runner has been 18 to 77 seconds, is neither the driver's nor this test's to
// bound; startBrowser holds it to its own deadline. The driver's run is bounded
// by construction, by the context that kills it at deadline and the
// driverWaitDelay after that, and the limit below is that sum with a margin
// that is a hang guard, not a measurement. Which step the driver was in is
// whatever the machine's speed made it: the step is named either way.
func TestBrowserDriverStopsAPageThatNeverAnswersAtItsDeadline(t *testing.T) {
	t.Parallel()
	node := requireBrowserNode(t)
	chrome := requireChrome(t)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte("<!doctype html><title>silent</title>"))
	}))
	t.Cleanup(server.Close)
	profile := browserProfile(t)
	const deadline = 10 * time.Second
	release := holdBrowserSlot()
	_, times, err := driveBrowser(node, chrome, profile, server.URL, browserPage{
		Width: 800, Height: 600, Path: "/", Script: "new Promise(() => {})",
	}, deadline)
	release()
	times.log(t)
	if err == nil {
		t.Fatal("a page whose script never resolves was reported as answered")
	}
	if !strings.Contains(err.Error(), "did not finish within "+deadline.String()) {
		t.Fatalf("the failure does not name the deadline: %v", err)
	}
	if !namesADriverStep(err.Error()) {
		t.Errorf("the failure does not say where the driver stopped: %v", err)
	}
	if limit := deadline + driverWaitDelay + 30*time.Second; times.Driver > limit {
		t.Errorf("the driver ran for %s on a %s deadline; killing it at the deadline bounds that at %s plus the time to reap it", times.Driver, deadline, deadline+driverWaitDelay)
	}
	port, readErr := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
	if readErr != nil {
		t.Fatalf("Chrome never wrote its DevTools port, so this did not test a running browser: %v", readErr)
	}
	address := net.JoinHostPort("127.0.0.1", strings.TrimSpace(strings.SplitN(string(port), "\n", 2)[0]))
	if connection, dialErr := net.DialTimeout("tcp", address, time.Second); dialErr == nil {
		_ = connection.Close()
		t.Errorf("Chrome is still listening on %s after the driver gave up", address)
	}
}

// driverStepNames are the steps the driver names on stderr as it starts each one,
// in the order it takes them, except the steps that name what they load.
var driverStepNames = []string{
	"read Chrome's DevTools port", "find Chrome's page", "open the DevTools socket", "set up the page",
	"run the setup script", "reload the page", "run the page script", "take the screenshot",
}

// namesADriverStep reports whether a deadline failure says where the driver
// was: a step the driver takes, or that it had not reached Chrome at all.
func namesADriverStep(failure string) bool {
	_, step, found := strings.Cut(failure, "its last step was ")
	if !found {
		return false
	}
	if strings.HasPrefix(step, `"load `) || strings.HasPrefix(step, lastDriverStep("")) {
		return true
	}
	for _, name := range driverStepNames {
		if strings.HasPrefix(step, strconv.Quote(name)) {
			return true
		}
	}
	return false
}

// devtoolsDriver is the node program that drives Chrome: it finds the port
// Chrome wrote to its profile, sets the viewport, opens the page, evaluates
// the script, and prints its value as JSON. node has had a WebSocket client
// built in since version 22, and Node 20.10 to 21 have it behind
// --experimental-websocket, which driveBrowser passes them (see
// browserDriverFlags).
const devtoolsDriver = `
const fs = require("fs");
const request = JSON.parse(process.env.WORKBOOK_BROWSER_REQUEST);
// What the driver had done and when, for a run that is stopped at its
// deadline: the test's failure then names the step it never got past.
const driverStarted = Date.now();
const step = (what) => process.stderr.write("step: " + (Date.now() - driverStarted) + " ms " + what + "\n");
// What a phone page is given to touch with: touchInput({ x, y }) taps there,
// touchInput({ x, y, dx, dy, steps }) strokes from there by dx, dy, after
// holding still for press milliseconds when one is given,
// touchInput({ text }) types into the focused control as a phone's keyboard
// does, touchInput({ compose }) sets the text an input method is still
// composing in the focused control, the way a Japanese or Chinese keyboard
// shows a word before it is committed (a later { text } commits it), and
// touchInput({ key: "Enter" }) presses its Enter key, and
// touchInput({ viewport: { width, height } }) resizes the phone's screen
// without reloading the page, as a browser that hands an on-screen keyboard's
// height out of the layout does when the keyboard opens. Each resolves
// once the browser has taken every event of the gesture.
const phoneInput = ` + "`" + `
(() => {
  const waiting = new Map();
  let next = 0;
  window.__workbookTouched = (id, failure) => {
    const settle = waiting.get(id);
    waiting.delete(id);
    if (settle) settle(failure);
  };
  window.touchInput = (gesture) => new Promise((resolve, reject) => {
    const id = ++next;
    waiting.set(id, (failure) => failure ? reject(new Error(failure)) : resolve());
    window.__workbookTouch(JSON.stringify(Object.assign({ id }, gesture)));
  });
})();
` + "`" + `;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
// Finds the page another page opened, by its address, and evaluates
// opened.Script in it. The page is listed at its address before its document
// has arrived, and a script evaluated then runs in a document about to be
// thrown away, or in none: its answer is an error or never comes. So the
// document is asked for its address and state first, until it is the opened
// page's own and has loaded, and every question has a wait of its own.
async function evaluateInOpened(port, openerID, opened) {
  let found = null;
  for (let attempt = 0; attempt < 400 && !found; attempt++) {
    try {
      const targets = await (await fetch("http://127.0.0.1:" + port + "/json/list")).json();
      found = targets.find((candidate) => candidate.type === "page" && candidate.id !== openerID && candidate.url.includes(opened.URL));
    } catch (_) {}
    if (!found) await sleep(50);
  }
  if (!found) throw new Error("no page was opened at " + opened.URL);
  step("the opened page is listed");
  const socket = new WebSocket(found.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { socket.onopen = resolve; socket.onerror = () => reject(new Error("the opened page's DevTools socket did not open")); });
  step("the opened page's DevTools socket is open");
  const waiting = new Map();
  socket.onmessage = (event) => {
    const message = JSON.parse(event.data);
    const resolve = waiting.get(message.id);
    if (resolve) { waiting.delete(message.id); resolve(message); }
  };
  let nextID = 0;
  // Resolves to null when no answer came within the wait.
  const ask = (params, within) => new Promise((resolve) => {
    const id = ++nextID;
    const timer = setTimeout(() => { waiting.delete(id); resolve(null); }, within);
    waiting.set(id, (message) => { clearTimeout(timer); resolve(message); });
    socket.send(JSON.stringify({ id, method: "Runtime.evaluate", params }));
  });
  let state = "never answered";
  let ready = false;
  const giveUp = Date.now() + 30000;
  while (!ready && Date.now() < giveUp) {
    const message = await ask({ expression: "location.href + ' ' + document.readyState", returnByValue: true }, 2000);
    const before = state;
    if (!message) {
      state = "no answer within 2 s";
    } else if (message.error) {
      state = message.error.message;
    } else if (message.result.exceptionDetails) {
      state = message.result.exceptionDetails.text;
    } else {
      state = String(message.result.result.value);
      ready = state.includes(opened.URL) && state.endsWith(" complete");
    }
    if (state !== before) step("the opened page says: " + state);
    if (!ready) await sleep(50);
  }
  if (!ready) { socket.close(); throw new Error("the page opened at " + opened.URL + " did not finish loading within 30 s: " + state); }
  const message = await ask({ expression: opened.Script, awaitPromise: true, returnByValue: true }, 30000);
  socket.close();
  step("the opened page's script " + (message ? "answered" : "did not answer"));
  if (!message) throw new Error("the script in the page opened at " + opened.URL + " did not answer within 30 s");
  if (message.error) throw new Error(message.error.message);
  if (message.result.exceptionDetails) {
    const details = message.result.exceptionDetails;
    throw new Error((details.exception && details.exception.description) || details.text);
  }
  return message.result.result.value === undefined ? null : message.result.result.value;
}
(async () => {
  if (typeof WebSocket !== "function") throw new Error("this node has no WebSocket client; node 22 or later is needed, or node 20.10 or later run with --experimental-websocket");
  step("read Chrome's DevTools port");
  let port = "";
  for (let attempt = 0; attempt < 400 && !port; attempt++) {
    // The file is there before Chrome has written the port into it, so an
    // empty one is waited on like a missing one.
    try { port = fs.readFileSync(request.portFile, "utf8").split("\n")[0].trim(); } catch (_) {}
    if (!port) await sleep(50);
  }
  if (!port) throw new Error("Chrome never wrote " + request.portFile);
  step("Chrome wrote its DevTools port");
  step("find Chrome's page");
  let target = null;
  for (let attempt = 0; attempt < 100 && !target; attempt++) {
    try {
      const targets = await (await fetch("http://127.0.0.1:" + port + "/json/list")).json();
      target = targets.find((candidate) => candidate.type === "page");
    } catch (_) {}
    if (!target) await sleep(50);
  }
  if (!target) throw new Error("Chrome has no page to drive");
  step("open the DevTools socket");
  const socket = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { socket.onopen = resolve; socket.onerror = () => reject(new Error("the DevTools socket did not open")); });
  let next = 0;
  const pending = new Map();
  const waiters = [];
  // A socket Chrome closes leaves every answer below waiting for ever, and a
  // node with nothing left to wait for exits 0 having printed nothing. So a
  // close before the answer is written is reported as the failure it is.
  let answering = false;
  socket.onclose = (event) => {
    if (answering) return;
    process.stderr.write("Chrome closed the DevTools socket (code " + event.code + (event.reason ? ", " + event.reason : "") + ") before the page answered\n");
    process.exit(1);
  };
  socket.onmessage = (event) => {
    const message = JSON.parse(event.data);
    if (message.method === "Runtime.bindingCalled" && message.params.name === "__workbookTouch") {
      touch(JSON.parse(message.params.payload));
      return;
    }
    if (message.id && pending.has(message.id)) {
      const { resolve, reject } = pending.get(message.id);
      pending.delete(message.id);
      if (message.error) reject(new Error(message.error.message)); else resolve(message.result);
      return;
    }
    for (const waiter of waiters.splice(0)) {
      if (waiter.method === message.method) waiter.resolve(message.params); else waiters.push(waiter);
    }
  };
  const send = (method, params = {}) => new Promise((resolve, reject) => {
    const id = ++next;
    pending.set(id, { resolve, reject });
    socket.send(JSON.stringify({ id, method, params }));
  });
  const once = (method) => new Promise((resolve) => waiters.push({ method, resolve }));
  // Real touch input on a page's request: the page names a point, or a
  // stroke from one point to another, and the browser is handed the touch
  // events a finger would produce there — which is what decides whether a
  // stroke scrolls, drags or taps, and which no script can synthesize. The
  // page is told when the browser has taken all of them.
  async function touch(request) {
    let failure = "";
    try {
      if (typeof request.text === "string") {
        // What a phone's keyboard types into the focused control.
        await send("Input.insertText", { text: request.text });
        throw null;
      }
      if (typeof request.compose === "string") {
        await send("Input.imeSetComposition", {
          text: request.compose, selectionStart: request.compose.length, selectionEnd: request.compose.length
        });
        throw null;
      }
      if (request.viewport) {
        await send("Emulation.setDeviceMetricsOverride", { width: request.viewport.width, height: request.viewport.height, deviceScaleFactor: 3, mobile: true });
        throw null;
      }
      if (request.key === "Enter") {
        const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 };
        await send("Input.dispatchKeyEvent", Object.assign({ type: "keyDown", text: "\r" }, enter));
        await send("Input.dispatchKeyEvent", Object.assign({ type: "keyUp" }, enter));
        throw null;
      }
      const point = (x, y) => [{ x, y, radiusX: 4, radiusY: 4, force: 1, id: 1 }];
      await send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: point(request.x, request.y) });
      // A finger held still before it moves: the long press that arms a drag
      // where the page has made one possible.
      if (request.press) await sleep(request.press);
      const steps = request.steps || 0;
      for (let step = 1; step <= steps; step++) {
        await sleep(16);
        await send("Input.dispatchTouchEvent", {
          type: "touchMove",
          touchPoints: point(request.x + (request.dx || 0) * step / steps, request.y + (request.dy || 0) * step / steps)
        });
      }
      if (request.hold) await sleep(request.hold);
      await send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    } catch (error) {
      if (error !== null) failure = String(error && error.message || error);
    }
    await send("Runtime.evaluate", { expression: "window.__workbookTouched(" + JSON.stringify(request.id) + ", " + JSON.stringify(failure) + ")" });
  }
  step("set up the page");
  await send("Page.enable");
  await send("Emulation.setDeviceMetricsOverride", { width: request.width, height: request.height, deviceScaleFactor: request.phone ? 3 : 1, mobile: !!request.phone });
  if (request.phone) {
    await send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
    await send("Emulation.setUserAgentOverride", {
      userAgent: "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36",
      platform: "Linux armv8l"
    });
  }
  if (request.phone || request.typing) {
    await send("Runtime.enable");
    await send("Runtime.addBinding", { name: "__workbookTouch" });
    await send("Page.addScriptToEvaluateOnNewDocument", { source: phoneInput });
  }
  if (request.colorScheme) {
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: request.colorScheme }] });
  }
  if (request.beforeLoad) await send("Page.addScriptToEvaluateOnNewDocument", { source: request.beforeLoad });
  step("load " + request.url);
  const loaded = once("Page.loadEventFired");
  await send("Page.navigate", { url: request.url });
  await loaded;
  step("the page loaded");
  const evaluate = async (expression, userGesture = false) => {
    const evaluated = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true, userGesture });
    if (evaluated.exceptionDetails) {
      const details = evaluated.exceptionDetails;
      throw new Error((details.exception && details.exception.description) || details.text);
    }
    return evaluated;
  };
  if (request.setup) { step("run the setup script"); await evaluate(request.setup); }
  const keyCodes = { ArrowLeft: 37, ArrowUp: 38, ArrowRight: 39, ArrowDown: 40, Tab: 9, Space: 32, Enter: 13 };
  // Keys that type a character are sent as keyDown with their text, which is
  // what makes Chrome run the key's default action: a space toggles, and an
  // Enter submits the form its control sits in.
  const keyText = { Space: " ", Enter: "\r" };
  for (const key of request.keys || []) {
    if (!keyCodes[key]) throw new Error("the driver cannot press " + key);
    const name = key === "Space" ? " " : key;
    const event = { key: name, code: key, windowsVirtualKeyCode: keyCodes[key], nativeVirtualKeyCode: keyCodes[key] };
    if (keyText[key]) event.text = keyText[key];
    await send("Input.dispatchKeyEvent", Object.assign({ type: keyText[key] ? "keyDown" : "rawKeyDown" }, event));
    await send("Input.dispatchKeyEvent", Object.assign({ type: "keyUp" }, event));
  }
  if (request.reload) {
    step("reload the page");
    const reloaded = once("Page.loadEventFired");
    await send("Page.reload", {});
    await reloaded;
  }
  const manifest = request.manifest ? await send("Page.getAppManifest", {}) : null;
  step("run the page script");
  const evaluated = await evaluate(request.expression, !!request.opened);
  step("the page's script answered");
  if (request.screenshot) {
    step("take the screenshot");
    const shot = await send("Page.captureScreenshot", { format: "png" });
    fs.writeFileSync(request.screenshot, Buffer.from(shot.data, "base64"));
  }
  const value = evaluated.result.value === undefined ? null : evaluated.result.value;
  if (request.opened) {
    const valueOf = (result) => result.result.value === undefined ? null : result.result.value;
    const opened = await evaluateInOpened(port, target.id, request.opened);
    const then = request.opened.Then ? valueOf(await evaluate(request.opened.Then)) : null;
    answering = true;
    process.stdout.write(JSON.stringify({ page: value, opened, then }));
    socket.close();
    process.exit(0);
  }
  answering = true;
  process.stdout.write(JSON.stringify(request.manifest ? { page: value, manifest } : value));
  socket.close();
  process.exit(0);
})().catch((error) => { process.stderr.write(String(error && error.stack || error) + "\n"); process.exit(1); });
`

// pageGeometryHelpers is prepended to a page script: waitFor polls until a
// condition holds, for fifteen seconds unless the caller allows longer, and
// box reads an element's rectangle as plain numbers.
const pageGeometryHelpers = `
const waitFor = async (check, what, within = 15000) => {
  const deadline = Date.now() + within;
  while (!check()) {
    if (Date.now() > deadline) throw new Error("timed out waiting for " + what);
    await new Promise((resolve) => setTimeout(resolve, 25));
  }
};
const box = (element) => {
  const rect = element.getBoundingClientRect();
  return { top: rect.top, bottom: rect.bottom, left: rect.left, right: rect.right, height: rect.height };
};
`

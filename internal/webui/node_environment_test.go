package webui

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
)

// The environment a test's node, or a browser it starts, runs in. Every
// process this package starts goes through nodeCommandContext, driveBrowser
// or browserCommand (TestEveryClientProgramStartsBehindTheGuard holds it to
// that), and each of the three runs its process in testProcessEnvironment
// rather than in whatever the developer's shell or a sandbox happens to set.
//
// What it leaves out changes what node does without changing the code under
// test: a proxy variable sends node's fetch, and with it the browser driver's
// request for Chrome's DevTools targets, to a proxy that may not exist
// (NODE_USE_ENV_PROXY makes node honor HTTP_PROXY and HTTPS_PROXY at all), and
// NODE_OPTIONS can preload a module or switch a flag on in every node the
// tests start. A sandboxed agent's shell sets several of these.

// proxyVariables are the proxy settings node, Chrome and their libraries read,
// in either case. A name is compared without regard to case, since Windows
// reads its environment that way.
var proxyVariables = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "FTP_PROXY"}

// testProcessEnvironment is base without the proxy variables and without any
// NODE_ variable (NODE_OPTIONS, NODE_USE_ENV_PROXY, NODE_PATH and the rest),
// followed by extra. Everything else, PATH and HOME among it, is passed on.
func testProcessEnvironment(base []string, extra ...string) []string {
	kept := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if leftOutOfTestProcesses(name) {
			continue
		}
		kept = append(kept, entry)
	}
	return append(kept, extra...)
}

func leftOutOfTestProcesses(name string) bool {
	upper := strings.ToUpper(name)
	if strings.HasPrefix(upper, "NODE_") {
		return true
	}
	for _, proxy := range proxyVariables {
		if upper == proxy {
			return true
		}
	}
	return false
}

// browserNode is the node the DevTools driver runs on, and the flags that
// node needs for it.
type browserNode struct {
	path    string
	version string
	flags   []string
}

// browserDriverFlags says what a node of version (as `node --version` prints
// it) needs to run the DevTools driver, which talks to Chrome over the global
// WebSocket client: nothing from Node 22, where that client is on by default;
// --experimental-websocket on Node 20.10 to 21, which have it behind that
// flag; and ok is false for anything older, which has no client at all.
func browserDriverFlags(version string) (flags []string, ok bool) {
	major, minor, parsed := nodeMajorMinor(version)
	switch {
	case !parsed:
		return nil, false
	case major >= 22:
		return nil, true
	case major == 21 || (major == 20 && minor >= 10):
		return []string{"--experimental-websocket"}, true
	default:
		return nil, false
	}
}

// nodeMajorMinor reads the major and minor numbers from a version such as
// "v20.11.1".
func nodeMajorMinor(version string) (major, minor int, ok bool) {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(version), "v"), ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, majorErr := strconv.Atoi(parts[0])
	minor, minorErr := strconv.Atoi(parts[1])
	if majorErr != nil || minorErr != nil {
		return 0, 0, false
	}
	return major, minor, true
}

// nodeVersions caches `node --version` per binary, since every browser test
// asks.
var nodeVersions sync.Map // path -> func() (string, error)

func nodeVersion(node string) (string, error) {
	once, _ := nodeVersions.LoadOrStore(node, sync.OnceValues(func() (string, error) {
		command := exec.Command(node, "--version")
		command.Env = testProcessEnvironment(os.Environ())
		output, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("run %s --version: %w", node, err)
		}
		return strings.TrimSpace(string(output)), nil
	}))
	return once.(func() (string, error))()
}

// requireBrowserNode finds the node the browser tests drive Chrome from, with
// the flags its version needs, or records that this machine's node is too old
// to drive one.
func requireBrowserNode(t *testing.T) browserNode {
	t.Helper()
	node := requireNode(t)
	version, err := nodeVersion(node)
	if err != nil {
		t.Fatal(err)
	}
	flags, ok := browserDriverFlags(version)
	if !ok {
		testenv.MissingCapability(t, "the browser tests drive Chrome from node's WebSocket client, which needs Node 22 or later, or Node 20.10 or later (run with --experimental-websocket, which the tests pass themselves); %s is node %s", node, version)
	}
	return browserNode{path: node, version: version, flags: flags}
}

// Proxy settings and every NODE_ variable are left out of a test process's
// environment, in either case, and nothing else is.
func TestTestProcessEnvironmentLeavesOutProxyAndNodeSettings(t *testing.T) {
	t.Parallel()
	base := []string{
		"PATH=/usr/bin", "HOME=/home/someone", "NODE_OPTIONS=--require=/nowhere.js", "NODE_USE_ENV_PROXY=1",
		"node_options=--inspect", "HTTP_PROXY=http://proxy:1", "http_proxy=http://proxy:1", "HTTPS_PROXY=http://proxy:1",
		"https_proxy=http://proxy:1", "ALL_PROXY=socks5://proxy:1", "all_proxy=socks5://proxy:1", "NO_PROXY=", "no_proxy=localhost",
		"Https_Proxy=http://proxy:1", "NODEISH=kept", "WORKBOOK_TEST_CHROME=/chrome",
	}
	got := testProcessEnvironment(base, "WORKBOOK_BROWSER_REQUEST={}")
	want := []string{"PATH=/usr/bin", "HOME=/home/someone", "NODEISH=kept", "WORKBOOK_TEST_CHROME=/chrome", "WORKBOOK_BROWSER_REQUEST={}"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("testProcessEnvironment kept\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The driver needs node's WebSocket client: on by default from Node 22,
// behind a flag the harness passes on Node 20.10 to 21, and absent before.
func TestBrowserDriverFlagsFollowTheNodeVersion(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]string{
		"v26.14.0": "", "v25.8.2": "", "v22.0.0": "", "v22.12.0\n": "",
		"v21.0.0": "--experimental-websocket", "v20.10.0": "--experimental-websocket", "v20.19.5": "--experimental-websocket",
		"v20.9.0": "too old", "v18.20.4": "too old", "": "too old", "node": "too old", "vX.Y.Z": "too old",
	} {
		flags, ok := browserDriverFlags(version)
		got := strings.Join(flags, " ")
		if !ok {
			got = "too old"
		}
		if got != want {
			t.Errorf("browserDriverFlags(%q) = %q, want %q", version, got, want)
		}
	}
}

// A machine's proxy and node settings do not change what the node-driven tests
// find. A sandboxed agent's shell sets NODE_USE_ENV_PROXY with a proxy the
// tests cannot reach, which sent the browser driver's request for Chrome's
// targets to that proxy, and NODE_OPTIONS reaches every node a test starts.
// Here every one of them points somewhere that fails: a proxy on a port
// nothing listens on, nothing exempt from it, and a NODE_OPTIONS that preloads
// a module that does not exist, so a node that saw any of them would not even
// start. A client program, the board's find parity check and a page in Chrome
// all still answer, and a client program sees none of the variables.
//
// It is serial because it sets the process's environment; see main_test.go.
func TestNodeTestsIgnoreTheMachinesProxyAndNodeSettings(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := "http://" + listener.Addr().String()
	_ = listener.Close()
	for _, name := range proxyVariables {
		t.Setenv(name, proxy)
		t.Setenv(strings.ToLower(name), proxy)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("NODE_USE_ENV_PROXY", "1")
	t.Setenv("NODE_OPTIONS", "--require="+filepath.Join(t.TempDir(), "missing-preload.js"))

	node := requireNode(t)
	output, err := nodeCommand(node, `console.log(JSON.stringify(Object.keys(process.env).filter((name) => /^node_|_proxy$/i.test(name))));`).CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != "[]" {
		t.Errorf("a client program saw the machine's proxy or node settings: %v\n%s", err, output)
	}

	t.Run("find parity", checkBoardFindMatchesCoreMatcher)

	var answer string
	openInBrowser(t, http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte("<!doctype html><title>answered</title>"))
	}), browserPage{Width: 800, Height: 600, Path: "/", Script: "document.title"}, &answer)
	if answer != "answered" {
		t.Errorf("the page in Chrome answered %q, want %q", answer, "answered")
	}
}

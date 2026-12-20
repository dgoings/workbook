package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/testenv"
	"gopkg.in/yaml.v3"
)

type ciWorkflow struct {
	Name string `yaml:"name"`
	On   struct {
		Push struct {
			Branches []string `yaml:"branches"`
			Tags     []string `yaml:"tags"`
			// Paths and PathsIgnore have to stay empty; see
			// TestCIWorkflowGatesTheExpensiveStepsRatherThanTheJob.
			Paths       []string `yaml:"paths"`
			PathsIgnore []string `yaml:"paths-ignore"`
		} `yaml:"push"`
		PullRequest struct {
			Branches    []string `yaml:"branches"`
			Paths       []string `yaml:"paths"`
			PathsIgnore []string `yaml:"paths-ignore"`
		} `yaml:"pull_request"`
	} `yaml:"on"`
	Concurrency struct {
		Group string `yaml:"group"`
		// CancelInProgress is `any` because YAML reads a bare `true` as a bool
		// and a `${{ }}` expression as a string, and the difference is the
		// point of TestCIWorkflowNeverCancelsAPushVerification.
		CancelInProgress any `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]ciJob `yaml:"jobs"`
}

type ciJob struct {
	// Name is what each check run is called. The branch ruleset and
	// scripts/check-commit-verified.sh both read it.
	Name   string `yaml:"name"`
	RunsOn string `yaml:"runs-on"`
	// If carries the job-level condition, which has to stay empty: a job that
	// does not run reports no status, and these are required checks.
	If       string `yaml:"if"`
	Strategy struct {
		Matrix struct {
			OS []string `yaml:"os"`
			// Shard is "none" for the three entries above. Include adds the
			// entries that each run one part of the macOS suite; see
			// TestCIWorkflowRunsTheMacOSSuiteInPartsAfterTheMerge.
			Shard   []string `yaml:"shard"`
			Include string   `yaml:"include"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []ciStep `yaml:"steps"`
}

type ciStep struct {
	Name             string            `yaml:"name"`
	ID               string            `yaml:"id"`
	If               string            `yaml:"if"`
	Uses             string            `yaml:"uses"`
	Run              string            `yaml:"run"`
	WorkingDirectory string            `yaml:"working-directory"`
	With             map[string]any    `yaml:"with"`
	Env              map[string]string `yaml:"env"`
}

// steps returns the single verification job's steps, failing when the workflow
// does not describe one.
func (w ciWorkflow) job(t *testing.T) ciJob {
	t.Helper()
	if len(w.Jobs) != 1 {
		t.Fatalf("workflow defines %d jobs, want exactly one verification job", len(w.Jobs))
	}
	for _, job := range w.Jobs {
		return job
	}
	return ciJob{}
}

// commands concatenates every `run` script in the job, which is where the
// workflow's actual verification lives.
func (j ciJob) commands() string {
	var commands strings.Builder
	for _, step := range j.Steps {
		commands.WriteString(step.Run)
		commands.WriteString("\n")
	}
	return commands.String()
}

// Production mutation: a workflow that only fires on tags, like release.yml,
// leaves every pull request unverified, which is the gap this workflow closes.
func TestCIWorkflowRunsOnMainAndLineBranches(t *testing.T) {
	t.Parallel()
	workflow := readCIWorkflow(t)

	// A maintenance line is released from its own branch, and a release is cut
	// only from a commit Verify passed on, so pull requests into a line and
	// pushes to one have to run it too. Production mutation: leaving maint/v*
	// out makes check-commit-verified.sh refuse every backport.
	want := []string{"main", "maint/v*"}
	if got := workflow.On.Push.Branches; !slices.Equal(got, want) {
		t.Errorf("push branches = %v, want %v", got, want)
	}
	if got := workflow.On.Push.Tags; len(got) != 0 {
		t.Errorf("push tags = %v, want none; releases are the release workflow's job", got)
	}
	if got := workflow.On.PullRequest.Branches; !slices.Equal(got, want) {
		t.Errorf("pull_request branches = %v, want %v", got, want)
	}
}

// Production mutation: `cancel-in-progress: true` on a group keyed only by
// github.ref makes every push to main share one group, so each merge discards
// the previous merge's verification. That happened: of the six main pushes
// following this workflow's own merge, five were cancelled during "Set up job"
// having run no tests at all, and the one that survived failed -- proving main
// can break from a merge even when every pull request run was green, which is
// the entire reason the push trigger exists.
//
// Cancellation is not the only way a run is lost. GitHub also cancels a run
// left *pending* in a group when a newer run queues behind the same group, so
// pushes have to be keyed on the commit rather than merely opting out of
// cancel-in-progress.
func TestCIWorkflowNeverCancelsAPushVerification(t *testing.T) {
	t.Parallel()
	workflow := readCIWorkflow(t)
	group := workflow.Concurrency.Group

	if group == "" {
		t.Fatal("workflow declares no concurrency group")
	}
	// A group that does not vary per commit puts consecutive main pushes in
	// one group, where the newer run evicts the older one.
	if !strings.Contains(group, "github.sha") {
		t.Errorf("concurrency group %q does not vary per commit, so consecutive "+
			"pushes to main share a group and evict each other", group)
	}

	switch cancel := workflow.Concurrency.CancelInProgress.(type) {
	case nil:
	case bool:
		if cancel {
			t.Error("cancel-in-progress is unconditionally true, so a merge to " +
				"main cancels the previous merge's verification")
		}
	case string:
		// The only safe form is one that turns cancellation off for pushes,
		// which means deciding on the event.
		if !strings.Contains(cancel, "github.event_name") {
			t.Errorf("cancel-in-progress = %q, want an expression conditioned on "+
				"github.event_name so pushes are never cancelled", cancel)
		}
		if !strings.Contains(cancel, "pull_request") {
			t.Errorf("cancel-in-progress = %q, want cancellation limited to "+
				"pull_request events", cancel)
		}
	default:
		t.Errorf("cancel-in-progress has unexpected type %T (%v)", cancel, cancel)
	}
}

// Production mutation: dropping any of these three checks lets unformatted,
// suspect, or failing code reach main with a green tick.
func TestCIWorkflowRunsTestsVetAndFormatVerification(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)
	commands := job.commands()

	for _, want := range []string{"go test ./...", "go vet ./...", "gofmt -l ."} {
		if !strings.Contains(commands, want) {
			t.Errorf("workflow never runs %q:\n%s", want, commands)
		}
	}
	// gofmt reports unformatted files on stdout and still exits 0, so the
	// workflow has to inspect its output to fail.
	if !strings.Contains(commands, "unformatted") || !strings.Contains(commands, "exit 1") {
		t.Errorf("workflow does not fail on gofmt output:\n%s", commands)
	}
}

// Production mutation: without a provisioned node the 36 embedded client
// behavior tests skip and the package still reports ok.
func TestCIWorkflowProvisionsNodeAndFailsWhenCapabilitiesAreMissing(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)

	var setupNode ciStep
	for _, step := range job.Steps {
		if strings.HasPrefix(step.Uses, "actions/setup-node@") {
			setupNode = step
		}
	}
	if setupNode.Uses == "" {
		t.Fatal("workflow never provisions node with actions/setup-node")
	}
	if setupNode.With["node-version"] == nil {
		t.Errorf("actions/setup-node step does not pin a node-version: %+v", setupNode.With)
	}

	commands := job.commands()
	if !strings.Contains(commands, "scripts/check-ci-capabilities.sh") {
		t.Errorf("workflow does not run the capability preflight:\n%s", commands)
	}
	if _, err := os.Stat(filepath.Join(repositoryRootForCI(t), "scripts", "check-ci-capabilities.sh")); err != nil {
		t.Errorf("capability preflight is missing: %v", err)
	}

	var requirement string
	var found bool
	for _, step := range job.Steps {
		if value, ok := step.Env[testenv.RequireCapabilitiesVariable]; ok {
			requirement, found = value, true
		}
	}
	if !found || requirement == "" {
		t.Errorf("no step sets %s, so a missing capability would skip instead of failing",
			testenv.RequireCapabilitiesVariable)
	}
}

// Production mutation: without the variable the desktop layout comparison
// skips, and a phone rule written outside the phone query changes the desktop
// board with every check green. It ran nowhere but on a developer's machine
// until this was pinned.
func TestCIWorkflowComparesTheDesktopLayoutOnUbuntu(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)
	const variable = "WORKBOOK_TEST_DESKTOP_LAYOUT"
	_, test := ciWorkflowStep(t, job, "Test")
	if !strings.Contains(test.Run, "go test ./...") {
		t.Fatalf("the Test step no longer runs the suite:\n%s", test.Run)
	}
	want := "${{ matrix.os == 'ubuntu-24.04' && '1' || '' }}"
	if got, ok := test.Env[variable]; !ok || got != want {
		t.Errorf("the Test step sets %s to %q, want %q, so the desktop layout comparison runs on ubuntu-24.04", variable, got, want)
	}
	source, err := os.ReadFile(filepath.Join(repositoryRootForCI(t), "internal", "webui", "desktop_layout_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), `os.Getenv("`+variable+`")`) {
		t.Errorf("internal/webui/desktop_layout_test.go no longer reads %s, so setting it in CI runs nothing", variable)
	}
}

// Production mutation: losing the skip report, or the pipefail that preserves
// `go test`'s exit status through it, hides exactly the shrinking suite the
// report exists to expose.
func TestCIWorkflowReportsSkipsWithoutSwallowingTestFailures(t *testing.T) {
	t.Parallel()
	commands := readCIWorkflow(t).job(t).commands()

	for _, want := range []string{"-json", "./scripts/skipreport", "set -o pipefail"} {
		if !strings.Contains(commands, want) {
			t.Errorf("workflow test step is missing %q:\n%s", want, commands)
		}
	}
}

// Production mutation: verifying one operating system leaves the other
// published platform covered only by whichever machine a developer happens to
// use, which so far has been darwin/arm64 alone.
func TestCIWorkflowVerifiesBothPublishedPlatforms(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)

	if job.RunsOn != "${{ matrix.os }}" {
		t.Errorf("runs-on = %q, want the operating-system matrix", job.RunsOn)
	}
	for _, want := range []string{"ubuntu-24.04", "macos-15"} {
		if !containsString(job.Strategy.Matrix.OS, want) {
			t.Errorf("matrix os = %v, want an entry for %q", job.Strategy.Matrix.OS, want)
		}
	}
	// windows-2025 carries the desktop shell's checks and, separately, a
	// narrow `go build ./cmd/workbook` tripwire (see "Build the CLI"); it
	// still runs none of the shared format/vet/test verification named here.
	// See TestCIWorkflowGatesTheExpensiveStepsRatherThanTheJob for the
	// condition that keeps it out of those steps.
	for _, name := range expensiveCIWorkflowSteps {
		_, step := ciWorkflowStep(t, job, name)
		if strings.Contains(step.If, "windows-2025") {
			t.Errorf("Go step %q names windows-2025 (%q), but Workbook publishes no "+
				"Windows archive, so Windows must carry none of the shared "+
				"format/vet/test verification", name, step.If)
		}
	}
}

// Production mutation: until windows-2025 joined it, every entry in this matrix
// carried the whole Go verification by construction, so a runner that verified
// nothing was not a shape the workflow could take. It is now. A fourth entry
// added later and named by no step's condition would produce a green
// `Verify on <that runner>` that executed nothing at all -- and
// scripts/check-commit-verified.sh matches check runs by the `Verify on `
// prefix, so the release gate would count that empty run as a platform it had
// verified. Every runner in the matrix therefore has to be named by the
// condition of at least one gated step.
func TestCIWorkflowGivesEveryRunnerSomethingToVerify(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)

	var conditions strings.Builder
	for _, name := range append(append([]string{}, expensiveCIWorkflowSteps...), desktopCIWorkflowSteps...) {
		_, step := ciWorkflowStep(t, job, name)
		conditions.WriteString(step.If)
		conditions.WriteString("\n")
	}

	for _, operatingSystem := range job.Strategy.Matrix.OS {
		if !strings.Contains(conditions.String(), operatingSystem) {
			t.Errorf("matrix entry %q is named by no gated step's condition, so that runner "+
				"reports a green check having verified nothing:\n%s", operatingSystem, conditions.String())
		}
	}
}

// Production mutation: a floating action reference lets a third party change
// what runs in CI, and a floating runner label silently moves the platform.
func TestCIWorkflowPinsActionsAndRunners(t *testing.T) {
	t.Parallel()
	workflow := readCIWorkflow(t)
	job := workflow.job(t)
	pinned := regexp.MustCompile(`^[^@]+@[0-9a-f]{40}$`)

	for _, step := range job.Steps {
		if step.Uses == "" {
			continue
		}
		if !pinned.MatchString(step.Uses) {
			t.Errorf("step %q uses %q, want a full commit SHA", step.Name, step.Uses)
		}
	}
	contents := readCIWorkflowFile(t)
	for _, forbidden := range []string{"ubuntu-latest", "macos-latest", "windows-latest"} {
		if strings.Contains(contents, forbidden) {
			t.Errorf("workflow pins the moving runner label %q:\n%s", forbidden, contents)
		}
	}
}

func readCIWorkflow(t *testing.T) ciWorkflow {
	t.Helper()
	var workflow ciWorkflow
	if err := yaml.Unmarshal([]byte(readCIWorkflowFile(t)), &workflow); err != nil {
		t.Fatalf("parse CI workflow: %v", err)
	}
	return workflow
}

func readCIWorkflowFile(t *testing.T) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(repositoryRootForCI(t), ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read CI workflow: %v", err)
	}
	return string(contents)
}

func repositoryRootForCI(t *testing.T) string {
	t.Helper()
	root, _ := checkCapabilitiesPaths(t)
	return root
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// expensiveCIWorkflowSteps names the steps a site-only change has no reason to
// pay for: two toolchain installs, the capability preflight, and the three
// verification commands. Every other step in the job is cheap enough to run
// unconditionally, and the checkout has to, because the gate diffs the tree it
// produces.
var expensiveCIWorkflowSteps = []string{
	"Set up Go",
	"Set up Node",
	"Verify test capabilities",
	"Check formatting",
	"Vet",
	"Build every package on macOS",
	"Test",
	"Test one part of the suite on macOS",
}

// The platform clause each gated Go step carries after the decision. The matrix
// has an entry per runner, whose shard is "none", and on a push three more
// macos-15 entries that each run one part of the suite. So a step is one of
// four kinds: it runs wherever Go is verified, or only on the per-runner
// entries, or wherever tests run, or on exactly one side of the macOS split.
const (
	ciOnEveryGoEntry    = "(matrix.os == 'ubuntu-24.04' || matrix.os == 'macos-15')"
	ciOnTheRunnerEntry  = "matrix.shard == 'none' && (matrix.os == 'ubuntu-24.04' || matrix.os == 'macos-15')"
	ciWhereTestsRun     = "(matrix.os == 'ubuntu-24.04' || (matrix.os == 'macos-15' && matrix.shard != 'none'))"
	ciOnUbuntu          = "matrix.os == 'ubuntu-24.04'"
	ciOnTheMacOSEntry   = "matrix.os == 'macos-15' && matrix.shard == 'none'"
	ciOnAMacOSSuitePart = "matrix.os == 'macos-15' && matrix.shard != 'none'"
)

var ciWorkflowStepPlatforms = map[string]string{
	"Set up Go":                           ciOnEveryGoEntry,
	"Set up Node":                         ciWhereTestsRun,
	"Verify test capabilities":            ciWhereTestsRun,
	"Check formatting":                    ciOnTheRunnerEntry,
	"Vet":                                 ciOnTheRunnerEntry,
	"Build every package on macOS":        ciOnTheMacOSEntry,
	"Test":                                ciOnUbuntu,
	"Test one part of the suite on macOS": ciOnAMacOSSuitePart,
}

// Production mutation: filtering the triggers with paths-ignore, or hanging an
// `if:` on the job, stops `Verify on ubuntu-24.04` and `Verify on macos-15`
// from reporting at all. Both are required checks, so a site-only pull request
// would then sit blocked forever waiting for a status GitHub was never going to
// send -- a worse outcome than the wasted minutes the skip is meant to save.
// The job has to start and report on every event; only the steps inside it may
// be skipped.
func TestCIWorkflowGatesTheExpensiveStepsRatherThanTheJob(t *testing.T) {
	t.Parallel()
	workflow := readCIWorkflow(t)
	job := workflow.job(t)
	gate, decision := ciWorkflowGate(t, job)

	if job.If != "" {
		t.Errorf("job is conditional on %q, so a skipped run never reports the required checks", job.If)
	}
	for name, filter := range map[string][]string{
		"push paths":                workflow.On.Push.Paths,
		"push paths-ignore":         workflow.On.Push.PathsIgnore,
		"pull_request paths":        workflow.On.PullRequest.Paths,
		"pull_request paths-ignore": workflow.On.PullRequest.PathsIgnore,
	} {
		if len(filter) != 0 {
			t.Errorf("workflow filters its triggers with %s = %v, so a filtered change "+
				"produces no run and the required checks are never reported", name, filter)
		}
	}
	if gate.If != "" {
		t.Errorf("the deciding step is itself conditional on %q, so it cannot decide anything", gate.If)
	}

	gateIndex := -1
	for index, step := range job.Steps {
		if step.ID == gate.ID {
			gateIndex = index
		}
		// A gated checkout would leave the gate with no history to diff, and a
		// gated decision cannot be reached at all.
		if strings.HasPrefix(step.Uses, "actions/checkout@") && step.If != "" {
			t.Errorf("the checkout is conditional on %q, but the gate needs the "+
				"fetched history to compute a diff", step.If)
		}
	}

	// The condition is spelled out rather than merely searched for, because
	// GitHub's expression parser reads a hyphen as subtraction: an output named
	// `code-changed` would silently evaluate to nothing and skip every gated
	// step, including on a change to the Go program. The platform clause is
	// part of that same exact string for the same reason: Workbook publishes
	// darwin and linux archives, not windows, so these steps must name
	// ubuntu-24.04 and macos-15 positively rather than merely excluding
	// windows-2025 -- a third published platform added to the matrix later
	// should not silently inherit Go verification it was never asked to carry.
	// Which of the two each step names, and on which side of the macOS split,
	// is in ciWorkflowStepPlatforms.
	for _, name := range expensiveCIWorkflowSteps {
		index, step := ciWorkflowStep(t, job, name)
		platforms, ok := ciWorkflowStepPlatforms[name]
		if !ok {
			t.Fatalf("no platform clause is recorded for step %q", name)
		}
		want := "steps." + gate.ID + ".outputs." + decision + " == 'true' && " + platforms
		if step.If != want {
			t.Errorf("step %q is conditional on %q, want %q", name, step.If, want)
		}
		if index < gateIndex {
			t.Errorf("step %q runs before the deciding step, so its condition reads an "+
				"output that does not exist yet", name)
		}
	}
}

// Production mutation: widening the exemption to `**.md` or `docs/**` is the
// tempting next edit, because prose looks as inert as the site's HTML. It is
// not. The suite asserts on what README.md, CONTRIBUTING.md, docs/reference.md
// and docs/architecture.md say, so a documentation change that skipped it would
// land exactly the divergence those tests exist to catch. The static site, its
// Render blueprint, and the desktop app are the whole exemption from the Go
// verification, and nothing else in the repository may join them. The desktop
// app is exempt only because it has a verification of its own in the same job;
// see TestCIWorkflowChecksTheDesktopShellWhenItChanges.
func TestCIWorkflowExemptsOnlyTheSiteAndDesktopFromGoVerification(t *testing.T) {
	t.Parallel()
	gate, _ := ciWorkflowGate(t, readCIWorkflow(t).job(t))
	// Only the executable part is examined: the prose above it explains which
	// paths are deliberately absent, and naming them there is not exempting
	// them. Backslashes come out with the comments, because a path matched as a
	// pattern spells its dots `render\.yaml` and this is asking which files the
	// gate names, not how it spells them.
	script := strings.ReplaceAll(shellWithoutComments(gate.Run), `\`, "")

	for _, want := range []string{"site/", "render.yaml", "desktop/"} {
		if !strings.Contains(script, want) {
			t.Errorf("the gate never mentions %q, so it cannot recognise a change confined to it:\n%s", want, script)
		}
	}
	entries, err := os.ReadDir(repositoryRootForCI(t))
	if err != nil {
		t.Fatalf("read repository root: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		// Tooling directories are not part of the shipped tree and are named
		// nowhere in the gate; skipping them keeps the check to the paths a
		// contributor could plausibly want exempted.
		if strings.HasPrefix(name, ".") || name == "site" || name == "render.yaml" || name == "desktop" {
			continue
		}
		if strings.Contains(script, name) {
			t.Errorf("the gate names %q, which is neither the static site nor the desktop app; only "+
				"site/, render.yaml and desktop/ may skip the Go verification:\n%s", name, script)
		}
	}
}

// desktopCIWorkflowSteps names the steps that verify the desktop app: a Node
// toolchain, its dependencies, and the shell's own checks. They are gated on
// the desktop decision, not the Go one, so a change confined to desktop/ pays
// for these and nothing else, and a Go change pays for nothing here.
var desktopCIWorkflowSteps = []string{
	"Set up Node for the desktop app",
	"Install the desktop app's dependencies",
	"Check the desktop shell",
}

// Production mutation: exempting desktop/ from the Go verification without
// verifying it some other way lands desktop changes behind a green tick that
// checked nothing. The checks are the shell's own (`npm run check`), they run
// inside the single verification job so the required checks still report, and
// they run on the Ubuntu and Windows runners because the app ships installers
// for both and its tests do depend on the platform: the v0.6.0-rc2 release
// found nine node:test cases that only passed on a POSIX host, none of which
// any pull request had ever caught because the desktop checks had never run
// on Windows before that release tried to build one.
func TestCIWorkflowChecksTheDesktopShellWhenItChanges(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)
	gate, _ := ciWorkflowGate(t, job)
	desktop := ciWorkflowDesktopDecision(t, job, gate)
	if desktop == "" {
		t.Fatal("no step is conditional on a desktop decision of the deciding step")
	}
	want := "steps." + gate.ID + ".outputs." + desktop +
		" == 'true' && (matrix.os == 'ubuntu-24.04' || matrix.os == 'windows-2025')"

	// windows-2025 has to actually be in the matrix, or the condition above is
	// satisfied vacuously and the desktop checks never run there.
	if !containsString(job.Strategy.Matrix.OS, "windows-2025") {
		t.Errorf("matrix os = %v, want an entry for %q so the desktop checks run there",
			job.Strategy.Matrix.OS, "windows-2025")
	}

	gateIndex, _ := ciWorkflowStep(t, job, gate.Name)
	for _, name := range desktopCIWorkflowSteps {
		index, step := ciWorkflowStep(t, job, name)
		if step.If != want {
			t.Errorf("step %q is conditional on %q, want %q", name, step.If, want)
		}
		if index < gateIndex {
			t.Errorf("step %q runs before the deciding step, so its condition reads an "+
				"output that does not exist yet", name)
		}
	}

	_, setupNode := ciWorkflowStep(t, job, desktopCIWorkflowSteps[0])
	if !strings.HasPrefix(setupNode.Uses, "actions/setup-node@") || setupNode.With["node-version"] == nil {
		t.Errorf("the desktop Node step is %+v, want actions/setup-node with a pinned node-version", setupNode)
	}
	for _, name := range desktopCIWorkflowSteps[1:] {
		_, step := ciWorkflowStep(t, job, name)
		if step.WorkingDirectory != "desktop" {
			t.Errorf("step %q runs in %q, want the desktop directory", name, step.WorkingDirectory)
		}
	}
	_, install := ciWorkflowStep(t, job, desktopCIWorkflowSteps[1])
	if !strings.Contains(install.Run, "npm ci") {
		t.Errorf("the install step runs %q, want npm ci so the lockfile is honored", install.Run)
	}
	_, check := ciWorkflowStep(t, job, desktopCIWorkflowSteps[2])
	if !strings.Contains(check.Run, "npm run check") {
		t.Errorf("the check step runs %q, want the shell's own npm run check", check.Run)
	}
	// The Go verification stays gated on the Go decision alone: a desktop-only
	// change must not drag the matrix along.
	for _, name := range expensiveCIWorkflowSteps {
		_, step := ciWorkflowStep(t, job, name)
		if strings.Contains(step.If, desktop) {
			t.Errorf("Go step %q is conditional on the desktop decision (%q)", name, step.If)
		}
	}
}

// Production mutation: a gate that guesses wrong towards skipping puts a green
// tick on a commit no runner compiled, which is strictly worse than the waste
// it replaces. So every way of failing to establish a diff -- an event with no
// base commit, the all-zero commit a branch-creating push reports, a base that
// a force push removed from the history, an empty diff, an event this does not
// model -- has to resolve to running everything, and only a diff positively
// confined to site/, render.yaml and desktop/ may skip the Go verification.
// The desktop decision is the mirror image: it runs for any diff touching
// desktop/ and for every failure to establish a diff, and skips only when a
// diff positively avoids desktop/. Reading the script cannot show which way it
// falls, so the workflow's own script is executed here against a repository
// built to pose each question.
func TestCIWorkflowGateFailsOpen(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		testenv.MissingCapability(t, "bash is required to execute the CI workflow's gate script")
	}
	job := readCIWorkflow(t).job(t)
	gate, decision := ciWorkflowGate(t, job)
	desktop := ciWorkflowDesktopDecision(t, job, gate)
	script := filepath.Join(t.TempDir(), "gate.sh")
	testenv.WriteExecutable(t, script, []byte(gate.Run))
	repository, commits := ciWorkflowGateRepository(t)
	// Well-formed but absent, which is what a base commit looks like after the
	// branch carrying it was force-pushed away.
	absent := strings.Repeat("abcdef0123456789", 3)[:40]

	for _, testCase := range []struct {
		name        string
		event       string
		base        string
		head        string
		want        string
		wantDesktop string
	}{
		{
			name:  "a pull request touching only the site skips both verifications",
			event: "pull_request", base: commits["base"], head: commits["site"], want: "false", wantDesktop: "false",
		},
		{
			name:  "a pull request touching Go code runs the Go verification alone",
			event: "pull_request", base: commits["base"], head: commits["code"], want: "true", wantDesktop: "false",
		},
		{
			name:  "a pull request touching documentation runs the Go verification alone",
			event: "pull_request", base: commits["base"], head: commits["documentation"], want: "true", wantDesktop: "false",
		},
		{
			name:  "a pull request touching only the desktop app runs the desktop checks alone",
			event: "pull_request", base: commits["base"], head: commits["desktop"], want: "false", wantDesktop: "true",
		},
		{
			name:  "a pull request touching the desktop app and Go code runs both",
			event: "pull_request", base: commits["base"], head: commits["desktop-and-code"], want: "true", wantDesktop: "true",
		},
		{
			// The exemption is the site directory, not every path that starts
			// with those four letters.
			name:  "a pull request touching a file merely named like the site runs the Go verification",
			event: "pull_request", base: commits["base"], head: commits["site-adjacent"], want: "true", wantDesktop: "false",
		},
		{
			// Three-dot semantics: the branch is judged from where it left main,
			// so commits main gathered meanwhile -- already verified by their own
			// push runs -- are not read as this branch's work.
			name:  "a site-only pull request is judged from where it branched",
			event: "pull_request", base: commits["main-ahead"], head: commits["site"], want: "false", wantDesktop: "false",
		},
		{
			name:  "a push of a site-only commit skips both verifications",
			event: "push", base: commits["base"], head: commits["site"], want: "false", wantDesktop: "false",
		},
		{
			name:  "a push of a desktop-only commit runs the desktop checks alone",
			event: "push", base: commits["base"], head: commits["desktop"], want: "false", wantDesktop: "true",
		},
		{
			// Two-dot semantics for pushes: a force push replaces one state of the
			// branch with an unrelated one, and the tree that results is what has
			// to be verified, merge base or no merge base.
			name:  "a force push that rewrites code is verified",
			event: "push", base: commits["code"], head: commits["site"], want: "true", wantDesktop: "false",
		},
		{
			name:  "a push reporting the all-zero previous commit runs everything",
			event: "push", base: strings.Repeat("0", 40), head: commits["site"], want: "true", wantDesktop: "true",
		},
		{
			name:  "a pull request carrying no base commit runs everything",
			event: "pull_request", base: "", head: commits["site"], want: "true", wantDesktop: "true",
		},
		{
			name:  "a base commit missing from the history runs everything",
			event: "pull_request", base: absent, head: commits["site"], want: "true", wantDesktop: "true",
		},
		{
			name:  "an empty diff runs everything",
			event: "pull_request", base: commits["site"], head: commits["site"], want: "true", wantDesktop: "true",
		},
		{
			name:  "an event the gate does not model runs everything",
			event: "workflow_dispatch", base: commits["base"], head: commits["site"], want: "true", wantDesktop: "true",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			runCommand(t, repository, nil, "git", "-c", "advice.detachedHead=false",
				"checkout", "--quiet", testCase.head)

			got, log := runCIWorkflowGate(t, script, repository, testCase.event, testCase.base)
			if got[decision] != testCase.want {
				t.Errorf("gate decided %s=%q, want %q\n%s", decision, got[decision], testCase.want, log)
			}
			if got[desktop] != testCase.wantDesktop {
				t.Errorf("gate decided %s=%q, want %q\n%s", desktop, got[desktop], testCase.wantDesktop, log)
			}
		})
	}
}

// ciWorkflowGate returns the step that decides whether the verification runs --
// the one step writing to $GITHUB_OUTPUT -- along with the name of the output
// the rest of the job reads. Both are discovered rather than assumed, so the
// tests describe the arrangement instead of pinning one spelling of it.
func ciWorkflowGate(t *testing.T, job ciJob) (ciStep, string) {
	t.Helper()
	var deciding []ciStep
	for _, step := range job.Steps {
		if strings.Contains(step.Run, "GITHUB_OUTPUT") {
			deciding = append(deciding, step)
		}
	}
	if len(deciding) != 1 {
		t.Fatalf("%d steps write to $GITHUB_OUTPUT, want exactly one deciding step", len(deciding))
	}
	gate := deciding[0]
	if gate.ID == "" {
		t.Fatalf("the deciding step %q declares no id, so no other step can read its decision", gate.Name)
	}
	// Only underscores and alphanumerics, because that is all GitHub can
	// dereference in an expression without index syntax.
	reference := regexp.MustCompile(`steps\.` + regexp.QuoteMeta(gate.ID) + `\.outputs\.([A-Za-z0-9_]+)`)
	for _, step := range job.Steps {
		if match := reference.FindStringSubmatch(step.If); match != nil {
			return gate, match[1]
		}
	}
	t.Fatalf("no step is conditional on the decision of step %q, so nothing is gated", gate.ID)
	return ciStep{}, ""
}

// ciWorkflowDesktopDecision returns the name of the deciding step's second
// output, the one the desktop steps read. It is found from the check step's
// condition rather than assumed, like the Go decision, and is "" when no step
// reads a second output at all.
func ciWorkflowDesktopDecision(t *testing.T, job ciJob, gate ciStep) string {
	t.Helper()
	_, goDecision := ciWorkflowGate(t, job)
	reference := regexp.MustCompile(`steps\.` + regexp.QuoteMeta(gate.ID) + `\.outputs\.([A-Za-z0-9_]+)`)
	for _, step := range job.Steps {
		for _, match := range reference.FindAllStringSubmatch(step.If, -1) {
			if match[1] != goDecision {
				return match[1]
			}
		}
	}
	return ""
}

// ciWorkflowStep returns the named step and its position in the job.
func ciWorkflowStep(t *testing.T, job ciJob, name string) (int, ciStep) {
	t.Helper()
	for index, step := range job.Steps {
		if step.Name == name {
			return index, step
		}
	}
	t.Fatalf("workflow has no step named %q", name)
	return 0, ciStep{}
}

// shellWithoutComments drops the comment lines from a shell script, leaving the
// part that actually decides anything.
func shellWithoutComments(script string) string {
	var code strings.Builder
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		code.WriteString(line)
		code.WriteString("\n")
	}
	return code.String()
}

// ciWorkflowGateRepository builds a repository posing the questions the gate has
// to answer: a main branch that keeps moving, and branches off it that change
// only the site, only Go code, and only documentation.
func ciWorkflowGateRepository(t *testing.T) (string, map[string]string) {
	t.Helper()
	repository := t.TempDir()
	runCommand(t, repository, nil, "git", "init", "--quiet", "--initial-branch=main")
	runCommand(t, repository, nil, "git", "config", "user.name", "CI Workflow Test")
	runCommand(t, repository, nil, "git", "config", "user.email", "ci-workflow-test@example.com")

	commits := make(map[string]string, 5)
	commit := func(name string, files map[string]string) {
		for path, contents := range files {
			absolute := filepath.Join(repository, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
				t.Fatalf("create %s: %v", path, err)
			}
			if err := os.WriteFile(absolute, []byte(contents), 0o600); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}
		runCommand(t, repository, nil, "git", "add", "--all")
		runCommand(t, repository, nil, "git", "commit", "--quiet", "-m", name)
		commits[name] = gitOutput(t, repository, "rev-parse", "HEAD")
	}

	commit("base", map[string]string{
		"internal/cli/run.go":      "package cli\n",
		"docs/reference.md":        "# Reference\n",
		"site/index.html":          "<!doctype html>\n",
		"render.yaml":              "services: []\n",
		"sitemap.txt":              "/\n",
		"desktop/src/main/main.js": "'use strict'\n",
	})
	for _, branch := range []struct {
		name  string
		files map[string]string
	}{
		// A file whose name merely begins with "site" is not the site, and the
		// blueprint is exempt only at the root.
		{name: "site", files: map[string]string{
			"site/index.html": "<!doctype html>\n<title>Workbook</title>\n",
			"site/README.md":  "# Site\n",
			"render.yaml":     "services: [static]\n",
		}},
		{name: "site-adjacent", files: map[string]string{"sitemap.txt": "/\n/docs\n"}},
		{name: "code", files: map[string]string{"internal/cli/run.go": "package cli\n\nfunc Run() {}\n"}},
		{name: "documentation", files: map[string]string{"docs/reference.md": "# Reference\n\n## Commands\n"}},
		{name: "desktop", files: map[string]string{"desktop/src/main/main.js": "'use strict'\n\nconst x = 1\n"}},
		{name: "desktop-and-code", files: map[string]string{
			"desktop/src/main/main.js": "'use strict'\n\nconst y = 2\n",
			"internal/cli/run.go":      "package cli\n\nfunc Run() {}\n",
		}},
		{name: "main-ahead", files: map[string]string{"internal/cli/board.go": "package cli\n"}},
	} {
		runCommand(t, repository, nil, "git", "-c", "advice.detachedHead=false",
			"checkout", "--quiet", "-b", branch.name, commits["base"])
		commit(branch.name, branch.files)
	}
	return repository, commits
}

// runCIWorkflowGate executes the gate script the way a runner does, with the
// event's environment set and a fresh $GITHUB_OUTPUT, and returns every
// decision it recorded, by name, together with the log it printed.
func runCIWorkflowGate(t *testing.T, script, repository, event, base string) (map[string]string, string) {
	t.Helper()
	output := filepath.Join(t.TempDir(), "github-output")
	if err := os.WriteFile(output, nil, 0o600); err != nil {
		t.Fatalf("create the output file: %v", err)
	}
	// GitHub defines every declared environment variable, empty where the
	// expression resolved to nothing, so the unused one is set to "" rather
	// than left out.
	pullRequestBase, pushBefore := "", ""
	switch event {
	case "pull_request":
		pullRequestBase = base
	case "push":
		pushBefore = base
	}
	command := exec.Command("bash", script)
	command.Dir = repository
	command.Env = append(os.Environ(),
		"GITHUB_OUTPUT="+output,
		"EVENT_NAME="+event,
		"PULL_REQUEST_BASE_SHA="+pullRequestBase,
		"PUSH_BEFORE_SHA="+pushBefore,
	)
	log, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("the gate script failed, which would fail the whole job: %v\n%s", err, log)
	}

	recorded, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read the output file: %v", err)
	}
	decisions := make(map[string]string)
	for _, line := range strings.Split(string(recorded), "\n") {
		name, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		// Two values for one decision would leave the gated steps reading
		// whichever GitHub took last, which is not a thing worth guessing about
		// in a merge gate.
		if _, twice := decisions[name]; twice {
			t.Fatalf("gate recorded %s more than once (%q), want exactly one value\n%s", name, recorded, log)
		}
		decisions[name] = value
	}
	return decisions, string(log)
}

// ciMacOSSuiteLabel is the pull request label that asks for the macOS suite
// before the merge.
const ciMacOSSuiteLabel = "macos-tests"

// ciMacOSSuiteShards are the parts the macOS suite is split into, in the
// workflow's order.
var ciMacOSSuiteShards = []string{"cli", "storage", "other"}

// The macos-15 runner starts a process about five times slower than
// ubuntu-24.04 and has three cores, so the suite that takes Ubuntu ten minutes
// took it 25 to 55, and a pull request waited on that. The suite therefore
// runs on macOS after the merge, on the push, where a release still waits for
// it and a pull request does not, and in three parts so no one part is the
// whole wait.
//
// Production mutation: giving the parts a job of their own with an `if:` makes
// a pull request report one skipped check for them, and a name outside the
// `Verify on ` prefix hides them from scripts/check-commit-verified.sh, which
// would then cut a darwin release from a commit no macOS test ran on. They are
// matrix entries of the one job instead, present only when they run.
func TestCIWorkflowRunsTheMacOSSuiteInPartsAfterTheMerge(t *testing.T) {
	t.Parallel()
	job := readCIWorkflow(t).job(t)

	// The per-runner entries keep their names, which are the required checks.
	// A part's name only adds to one, so the release gate's prefix covers it.
	wantName := "Verify on ${{ matrix.os }}${{ matrix.shard != 'none' && format(' ({0} tests)', matrix.shard) || '' }}"
	if job.Name != wantName {
		t.Errorf("job name = %q, want %q", job.Name, wantName)
	}
	if got := job.Strategy.Matrix.Shard; !slices.Equal(got, []string{"none"}) {
		t.Errorf("matrix shard = %v, want [none]: the per-runner entries are not parts of the suite", got)
	}

	include := strings.Join(strings.Fields(job.Strategy.Matrix.Include), " ")
	var entries []string
	for _, shard := range ciMacOSSuiteShards {
		entries = append(entries, `{"os":"macos-15","shard":"`+shard+`"}`)
	}
	// Every event but a pull request runs the parts, so a push does, and so
	// does an event this workflow gains later. A pull request runs them only
	// when it carries the label, and otherwise adds no entry at all.
	wantInclude := "${{ fromJSON((github.event_name != 'pull_request' || " +
		"contains(github.event.pull_request.labels.*.name, '" + ciMacOSSuiteLabel + "')) && " +
		"'[" + strings.Join(entries, ",") + "]' || '[]') }}"
	if include != wantInclude {
		t.Errorf("matrix include = %q, want %q", include, wantInclude)
	}

	_, part := ciWorkflowStep(t, job, "Test one part of the suite on macOS")
	for _, want := range []string{
		`scripts/ci-shard-packages.sh "${SHARD}"`,
		"set -o pipefail",
		"-json",
		"./scripts/skipreport",
	} {
		if !strings.Contains(part.Run, want) {
			t.Errorf("the macOS part's test step is missing %q:\n%s", want, part.Run)
		}
	}
	if got := part.Env["SHARD"]; got != "${{ matrix.shard }}" {
		t.Errorf("the macOS part's test step sets SHARD to %q, want the matrix entry's shard", got)
	}
	if part.Env[testenv.RequireCapabilitiesVariable] == "" {
		t.Errorf("the macOS part's test step does not set %s, so a missing capability would skip instead of failing",
			testenv.RequireCapabilitiesVariable)
	}
	// The whole tree is tested in one piece only on Ubuntu; a part that also
	// ran `./...` would run the suite three times over.
	if strings.Contains(part.Run, "./...") {
		t.Errorf("the macOS part's test step names the whole tree:\n%s", part.Run)
	}

	// With no tests to wait for, the macos-15 entry still has to prove the
	// tree compiles for darwin, tests included, before a merge: vet type-checks
	// every package and its tests, and the build links what vet does not.
	_, build := ciWorkflowStep(t, job, "Build every package on macOS")
	if !strings.Contains(build.Run, "go build ./...") {
		t.Errorf("the macOS build step runs %q, want go build ./...", build.Run)
	}
}

// Production mutation: a package the split leaves out is tested on no macOS
// runner, with every check green, and a package in two parts is paid for
// twice. A package added later has to land in a part without anyone editing
// the workflow.
func TestCIShardPackagesSplitsEveryPackageIntoExactlyOnePart(t *testing.T) {
	t.Parallel()
	root := repositoryRootForCI(t)
	script := filepath.Join(root, "scripts", "ci-shard-packages.sh")

	list := exec.Command("go", "list", "./...")
	list.Dir = root
	output, err := list.Output()
	if err != nil {
		t.Fatalf("go list ./...: %v", err)
	}
	all := strings.Fields(string(output))
	if len(all) == 0 {
		t.Fatal("go list ./... named no package")
	}

	owner := make(map[string]string)
	for _, shard := range ciMacOSSuiteShards {
		// Run from elsewhere, as nothing promises the caller's directory.
		command := exec.Command(script, shard)
		command.Dir = t.TempDir()
		output, err := command.Output()
		if err != nil {
			t.Fatalf("%s %s: %v", script, shard, err)
		}
		packages := strings.Fields(string(output))
		if len(packages) == 0 {
			t.Errorf("part %q holds no package", shard)
		}
		for _, name := range packages {
			if previous, ok := owner[name]; ok {
				t.Errorf("package %s is in part %q and in part %q", name, previous, shard)
			}
			owner[name] = shard
		}
	}
	for _, name := range all {
		if _, ok := owner[name]; !ok {
			t.Errorf("package %s is in no part, so no macOS runner tests it", name)
		}
	}
	if len(owner) > len(all) {
		t.Errorf("the parts name %d packages, but the module has %d", len(owner), len(all))
	}

	// The three heaviest packages are what the split is for. Two of them in
	// one part would make that part the old wait again.
	for name, want := range map[string]string{
		"internal/cli":      "cli",
		"internal/gitstore": "storage",
		"internal/webui":    "other",
	} {
		var found bool
		for packageName, shard := range owner {
			if strings.HasSuffix(packageName, "/"+name) {
				found = true
				if shard != want {
					t.Errorf("%s is in part %q, want %q", name, shard, want)
				}
			}
		}
		if !found {
			t.Errorf("no part holds %s", name)
		}
	}
}

// Production mutation: a misspelled part that printed nothing would hand
// `go test` no package, and it would then test the directory it stood in.
func TestCIShardPackagesRefusesAPartItDoesNotKnow(t *testing.T) {
	t.Parallel()
	script := filepath.Join(repositoryRootForCI(t), "scripts", "ci-shard-packages.sh")

	for _, arguments := range [][]string{nil, {"none"}, {"cli", "storage"}} {
		output, err := exec.Command(script, arguments...).Output()
		if err == nil {
			t.Errorf("%s %v succeeded, want a refusal", script, arguments)
		}
		if len(output) != 0 {
			t.Errorf("%s %v printed %q on standard output, want nothing a caller could test", script, arguments, output)
		}
	}
}

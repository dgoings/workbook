package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/dgoings/workbook/internal/testenv"
)

type releaseWorkflow struct {
	Name string `yaml:"name"`
	On   struct {
		Push struct {
			Tags []string `yaml:"tags"`
		} `yaml:"push"`
		PullRequest struct {
			Types []string `yaml:"types"`
		} `yaml:"pull_request"`
		// WorkflowCall and WorkflowDispatch are `any` because both are valid as
		// an empty mapping, and only their presence is asserted here.
		WorkflowCall     any `yaml:"workflow_call"`
		WorkflowDispatch any `yaml:"workflow_dispatch"`
	} `yaml:"on"`
	Concurrency struct {
		Group string `yaml:"group"`
		// CancelInProgress is `any` so an absent key stays distinguishable from
		// an explicit false; a missing one would otherwise read as the safe
		// value and the assertion would pass on a workflow that never set it.
		CancelInProgress any `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]releaseJob `yaml:"jobs"`
}

type releaseJob struct {
	Name string `yaml:"name"`
	If   string `yaml:"if"`
	Uses string `yaml:"uses"`
	// Needs and Environment are `any` because each is valid as a scalar or as a
	// collection, and an absent Environment has to stay distinguishable from an
	// empty one.
	Needs       any               `yaml:"needs"`
	Environment any               `yaml:"environment"`
	Permissions map[string]string `yaml:"permissions"`
	// Concurrency is a job's own group, which narrows the workflow's. Its
	// CancelInProgress is `any` for the same reason the workflow's is: an absent
	// key must not read as the safe value.
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress any    `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Strategy struct {
		Matrix struct {
			OS []string `yaml:"os"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	With struct {
		Tag string `yaml:"tag"`
		// Verified is `any` so a job that does not pass it stays
		// distinguishable from one that passes false.
		Verified any `yaml:"verified"`
	} `yaml:"with"`
	// Secrets is what a calling job passes to the workflow it calls.
	Secrets map[string]string `yaml:"secrets"`
	// Outputs is what a job hands the jobs that need it.
	Outputs map[string]string `yaml:"outputs"`
	Steps   []releaseStep     `yaml:"steps"`
}

type releaseStep struct {
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With struct {
		FetchDepth any    `yaml:"fetch-depth"`
		Ref        string `yaml:"ref"`
	} `yaml:"with"`
}

// A tag pushed with the default GITHUB_TOKEN does not create a new workflow
// run. Without the workflow_call trigger the two cut workflows would tag a
// commit and publish nothing, silently.
func TestReleaseWorkflowIsReachableByTagPushAndByCall(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release.yml")

	if !containsString(workflow.On.Push.Tags, "v*") {
		t.Errorf("push tags = %v, want a v* tag trigger for locally pushed tags", workflow.On.Push.Tags)
	}
	if workflow.On.WorkflowCall == nil {
		t.Error("release workflow has no workflow_call trigger, so a workflow-pushed tag would publish nothing")
	}
}

// A called run's github.ref is the caller's branch. Grouping on it would put
// every called release in one group named for main, so a release would queue
// behind an unrelated one.
func TestReleaseWorkflowGroupsConcurrencyByTag(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release.yml")

	if !strings.Contains(workflow.Concurrency.Group, "inputs.tag") {
		t.Errorf("concurrency group = %q, want it keyed on the release tag", workflow.Concurrency.Group)
	}
}

// Production mutation: publishing the caller's branch rather than the tag would
// build archives from whatever main happened to contain.
func TestReleaseWorkflowChecksOutTheTagItPublishes(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release.yml")
	job, ok := workflow.Jobs["release"]
	if !ok {
		t.Fatalf("release workflow jobs = %v, want a release job", keysOf(workflow.Jobs))
	}

	var checkout releaseStep
	for _, step := range job.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			checkout = step
			break
		}
	}
	if checkout.Uses == "" {
		t.Fatal("release job never checks out a ref")
	}
	if !strings.Contains(checkout.With.Ref, "inputs.tag") {
		t.Errorf("checkout ref = %q, want the called tag to win over the pushed ref", checkout.With.Ref)
	}
}

// Both cut workflows have to reach publication by calling the release workflow.
// Relying on their tag push to trigger it is the failure this design exists to
// avoid, and it fails silently rather than loudly.
func TestCutWorkflowsCallTheReleaseWorkflow(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cut-release.yml", "release-pr.yml"} {
		t.Run(name, func(t *testing.T) {
			workflow := readReleaseWorkflow(t, name)
			publish, ok := workflow.Jobs["publish"]
			if !ok {
				t.Fatalf("%s jobs = %v, want a publish job", name, keysOf(workflow.Jobs))
			}
			if publish.Uses != "./.github/workflows/release.yml" {
				t.Errorf("publish job uses %q, want the reusable release workflow", publish.Uses)
			}
			if publish.Needs == nil {
				t.Error("publish job does not wait for the tag to be pushed")
			}
			if got := publish.Permissions["contents"]; got != "write" {
				t.Errorf("publish job contents permission = %q, want write so the called workflow can publish", got)
			}
		})
	}
}

// Production mutation: cutting on any closed pull request would release work
// from every pull request someone abandoned, and dropping the repository guard
// would let a fork's pull request reach a job holding write permission.
func TestReleasePullRequestCutIsGuarded(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release-pr.yml")
	cut, ok := workflow.Jobs["cut"]
	if !ok {
		t.Fatalf("release-pr jobs = %v, want a cut job", keysOf(workflow.Jobs))
	}

	for _, guard := range []string{
		"github.event.pull_request.merged == true",
		"(github.event.pull_request.base.ref == 'main' || startsWith(github.event.pull_request.base.ref, 'maint/v'))",
		"github.event.pull_request.head.repo.full_name == github.repository",
	} {
		if !strings.Contains(cut.If, guard) {
			t.Errorf("cut job condition %q is missing the guard %q", cut.If, guard)
		}
	}
}

// Releases are cut from main or from a maint/vX.Y line branch, and from
// nothing else. The dispatch path refuses any other branch before it checks
// anything out, and the step is run here rather than read.
func TestCutReleaseWorkflowRefusesABranchReleasesAreNotCutFrom(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "cut-release.yml")
	tag, ok := workflow.Jobs["tag"]
	if !ok {
		t.Fatalf("cut-release jobs = %v, want a tag job", keysOf(workflow.Jobs))
	}
	if len(tag.Steps) == 0 || !strings.Contains(tag.Steps[0].Run, "GITHUB_REF") {
		t.Fatal("the tag job's first step does not check the branch it was run on")
	}
	refusal := tag.Steps[0]
	if refusal.If != "" {
		t.Errorf("branch refusal is conditional on %q; it has to run on every branch", refusal.If)
	}
	for _, testCase := range []struct {
		ref      string
		wantFail bool
	}{
		{ref: "refs/heads/main"},
		{ref: "refs/heads/maint/v0.5"},
		// plan-release.sh holds the line's name to its grammar; this step only
		// keeps every other branch out.
		{ref: "refs/heads/feature", wantFail: true},
		{ref: "refs/heads/release/v0.6.1", wantFail: true},
		{ref: "refs/heads/mainline", wantFail: true},
		{ref: "refs/tags/v0.6.0", wantFail: true},
	} {
		t.Run(testCase.ref, func(t *testing.T) {
			command := exec.Command("bash", "-e", "-o", "pipefail", "-c", refusal.Run)
			command.Env = append(os.Environ(), "GITHUB_REF="+testCase.ref)
			output, err := command.CombinedOutput()
			if testCase.wantFail && err == nil {
				t.Errorf("step accepted %s:\n%s", testCase.ref, output)
			}
			if !testCase.wantFail && err != nil {
				t.Errorf("step refused %s: %v\n%s", testCase.ref, err, output)
			}
		})
	}
}

// The planner is what knows a line's rules: its previous release is the line's
// newest, and only a patch to the line is cut there. Every call from a cut
// workflow therefore names the branch the release is being cut on.
func TestCutWorkflowsPlanOnTheBranchBeingCut(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		workflow, job, branch string
	}{
		{workflow: "cut-release.yml", job: "tag", branch: "GITHUB_REF_NAME"},
		{workflow: "release-pr.yml", job: "validate", branch: "branch"},
		{workflow: "release-pr.yml", job: "cut", branch: "BASE_REF"},
	} {
		t.Run(testCase.workflow+"/"+testCase.job, func(t *testing.T) {
			workflow := readReleaseWorkflow(t, testCase.workflow)
			job, ok := workflow.Jobs[testCase.job]
			if !ok {
				t.Fatalf("%s jobs = %v, want a %s job", testCase.workflow, keysOf(workflow.Jobs), testCase.job)
			}
			var planned bool
			for _, step := range job.Steps {
				if !strings.Contains(step.Run, "plan-release.sh") {
					continue
				}
				planned = true
				if !strings.Contains(step.Run, `--branch "${`+testCase.branch+`}"`) {
					t.Errorf("step %q plans without --branch \"${%s}\":\n%s", step.Name, testCase.branch, step.Run)
				}
			}
			if !planned {
				t.Errorf("%s job %q never plans the release", testCase.workflow, testCase.job)
			}
		})
	}

	// A release label on a pull request into anything other than a line is
	// validated as main's, as it always was; merging one cuts nothing.
	workflow := readReleaseWorkflow(t, "release-pr.yml")
	validate := workflow.Jobs["validate"]
	for _, step := range validate.Steps {
		if !strings.Contains(step.Run, "plan-release.sh") {
			continue
		}
		if got := step.Env["BASE_REF"]; got != "${{ github.event.pull_request.base.ref }}" {
			t.Errorf("validate step BASE_REF = %q, want the pull request's base", got)
		}
	}
	cut := workflow.Jobs["cut"]
	for _, step := range cut.Steps {
		if strings.Contains(step.Run, "plan-release.sh") {
			if got := step.Env["BASE_REF"]; got != "${{ github.event.pull_request.base.ref }}" {
				t.Errorf("cut step BASE_REF = %q, want the pull request's base", got)
			}
		}
	}
}

// The validate job's choice of branch is a few lines of shell, run here for
// each base a pull request can have.
func TestReleasePullRequestValidationPlansOnTheBaseLine(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release-pr.yml")
	var run string
	for _, step := range workflow.Jobs["validate"].Steps {
		if strings.Contains(step.Run, "plan-release.sh") {
			run = step.Run
		}
	}
	if run == "" {
		t.Fatal("validate job never plans the release")
	}
	for _, testCase := range []struct{ base, want string }{
		{base: "main", want: "main"},
		{base: "maint/v0.5", want: "maint/v0.5"},
		{base: "feature/stacked", want: "main"},
	} {
		t.Run(testCase.base, func(t *testing.T) {
			root := t.TempDir()
			scriptsDirectory := filepath.Join(root, "scripts")
			if err := os.MkdirAll(scriptsDirectory, 0o755); err != nil {
				t.Fatalf("create scripts directory: %v", err)
			}
			// The bump label script answers patch, and the planner stub reports
			// the branch it was given as the version it planned.
			stubs := map[string]string{
				"release-bump-label.sh": "#!/bin/sh\ncat >/dev/null\necho patch\n",
				"plan-release.sh":       "#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do if [ \"$1\" = --branch ]; then echo \"$2\"; exit 0; fi; shift; done\necho none\n",
			}
			for name, contents := range stubs {
				testenv.WriteExecutable(t, filepath.Join(scriptsDirectory, name), []byte(contents))
			}
			command := exec.Command("bash", "-e", "-o", "pipefail", "-c", run)
			command.Dir = root
			command.Env = append(os.Environ(), "BASE_REF="+testCase.base, `LABELS=["release:patch"]`, "GITHUB_REPOSITORY=dgoings/workbook")
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("validate step: %v\n%s", err, output)
			}
			if !strings.Contains(string(output), "would cut v"+testCase.want+".") {
				t.Errorf("output = %q, want the plan made on %s", output, testCase.want)
			}
		})
	}
}

// Most merges are not releases, and a runner started only to report that it has
// nothing to do is a cost paid on every one of them. The label is checked in the
// condition so the job never starts, and again in the step because the condition
// matches a substring and cannot enforce the exactly-one-label rule.
func TestReleasePullRequestCutSkipsMergesWithNoReleaseLabel(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release-pr.yml")
	cut, ok := workflow.Jobs["cut"]
	if !ok {
		t.Fatalf("release-pr jobs = %v, want a cut job", keysOf(workflow.Jobs))
	}

	if !strings.Contains(cut.If, "labels") || !strings.Contains(cut.If, "release:") {
		t.Errorf("cut job condition %q does not gate on a release label", cut.If)
	}
	// The strict rule stays in the script: the condition cannot tell one release
	// label from two, and picking between two would cut a release of a size
	// nobody asked for.
	var checksLabelInStep bool
	for _, step := range cut.Steps {
		if strings.Contains(step.Run, "release-bump-label.sh") {
			checksLabelInStep = true
		}
	}
	if !checksLabelInStep {
		t.Error("cut job relies on its condition alone to choose a bump kind")
	}
}

// The check runs on every pull request so it can be marked required. Restricting
// it to labelled ones would leave every ordinary pull request waiting on a check
// that never reports.
func TestReleasePullRequestValidationRunsOnEveryPullRequest(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release-pr.yml")
	validate, ok := workflow.Jobs["validate"]
	if !ok {
		t.Fatalf("release-pr jobs = %v, want a validate job", keysOf(workflow.Jobs))
	}

	if strings.Contains(validate.If, "labels") {
		t.Errorf("validate condition %q filters on labels, so unlabelled pull requests never report", validate.If)
	}
	if got := validate.Permissions["contents"]; got != "read" {
		t.Errorf("validate job contents permission = %q, want read", got)
	}
	for _, action := range []string{"labeled", "unlabeled", "synchronize"} {
		if !containsString(workflow.On.PullRequest.Types, action) {
			t.Errorf("pull_request types = %v, want %q so the check reruns when it changes", workflow.On.PullRequest.Types, action)
		}
	}
}

// Resolving the next version and reading the changelog both need the full tag
// list, which the default shallow checkout does not carry. A shallow clone would
// find no previous release and restart numbering from zero.
func TestCutWorkflowsCheckOutTheFullTagHistory(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cut-release.yml", "release-pr.yml"} {
		t.Run(name, func(t *testing.T) {
			workflow := readReleaseWorkflow(t, name)
			for jobName, job := range workflow.Jobs {
				for _, step := range job.Steps {
					if !strings.HasPrefix(step.Uses, "actions/checkout@") {
						continue
					}
					if depth, ok := step.With.FetchDepth.(int); !ok || depth != 0 {
						t.Errorf("job %q checkout fetch-depth = %v, want 0 for the full tag list", jobName, step.With.FetchDepth)
					}
				}
			}
		})
	}
}

// A tag outlives the run that created it and versions only order forward, so a
// commit that fails its tests burns its version number. Both cut paths have to
// require that CI already passed before they create one.
func TestCutWorkflowsGateOnAVerifiedCommit(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		workflow string
		job      string
		// The commit each path can actually gate on: main's tip for a dispatch,
		// and the reviewed head for a merge, whose own merge-commit run has only
		// just been queued.
		commit string
	}{
		{workflow: "cut-release.yml", job: "tag", commit: "GITHUB_SHA"},
		{workflow: "release-pr.yml", job: "cut", commit: "REVIEWED_SHA"},
	} {
		t.Run(testCase.workflow, func(t *testing.T) {
			workflow := readReleaseWorkflow(t, testCase.workflow)
			job, ok := workflow.Jobs[testCase.job]
			if !ok {
				t.Fatalf("%s jobs = %v, want a %s job", testCase.workflow, keysOf(workflow.Jobs), testCase.job)
			}

			var gated bool
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "check-commit-verified.sh") {
					gated = true
					if !strings.Contains(step.Run, testCase.commit) {
						t.Errorf("gate runs %q, want it to check ${%s}", step.Run, testCase.commit)
					}
				}
			}
			if !gated {
				t.Errorf("%s job %q creates a tag without requiring a verified commit", testCase.workflow, testCase.job)
			}
			// Reading check runs needs its own scope; without it the gate fails
			// on permissions rather than on the commit's actual state.
			if got := job.Permissions["checks"]; got != "read" {
				t.Errorf("job %q checks permission = %q, want read", testCase.job, got)
			}
		})
	}
}

// Both paths make the same decision, and making it in one place is what keeps
// the pull request check and the post-merge cut from drifting apart.
func TestCutWorkflowsPlanThroughOneScript(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cut-release.yml", "release-pr.yml"} {
		t.Run(name, func(t *testing.T) {
			contents := readReleaseWorkflowFile(t, name)
			if !strings.Contains(contents, "plan-release.sh") {
				t.Errorf("%s does not plan the release through plan-release.sh", name)
			}
			// Calling the pieces directly would skip the unpublished-previous
			// check that plan-release.sh threads between them.
			for _, bypassed := range []string{"resolve-release-version.sh", "check-release-changelog.sh"} {
				if strings.Contains(contents, bypassed) {
					t.Errorf("%s calls %s directly, bypassing plan-release.sh", name, bypassed)
				}
			}
		})
	}
}

// Production mutation: a floating action reference lets a third party change
// what runs in a job holding write permission and the tap credential.
func TestReleaseWorkflowsPinActionsAndRunners(t *testing.T) {
	t.Parallel()
	pinned := regexp.MustCompile(`^[^@]+@[0-9a-f]{40}$`)

	for _, name := range []string{"release.yml", "desktop-release.yml", "cut-release.yml", "release-pr.yml"} {
		t.Run(name, func(t *testing.T) {
			workflow := readReleaseWorkflow(t, name)
			for jobName, job := range workflow.Jobs {
				for _, step := range job.Steps {
					if step.Uses == "" {
						continue
					}
					if !pinned.MatchString(step.Uses) {
						t.Errorf("job %q step %q uses %q, want a full commit SHA", jobName, step.Name, step.Uses)
					}
				}
			}
			contents := readReleaseWorkflowFile(t, name)
			for _, forbidden := range []string{"ubuntu-latest", "macos-latest", "windows-latest"} {
				if strings.Contains(contents, forbidden) {
					t.Errorf("%s pins the moving runner label %q", name, forbidden)
				}
			}
		})
	}
}

// The scripts the workflows call have to exist and be executable, since a typo
// in a run step is only discovered when a release is attempted.
func TestReleaseWorkflowsCallScriptsThatExist(t *testing.T) {
	t.Parallel()
	root, _ := renderFormulaPaths(t)
	referenced := regexp.MustCompile(`scripts/[a-z-]+\.sh`)

	for _, name := range []string{"release.yml", "desktop-release.yml", "cut-release.yml", "release-pr.yml"} {
		t.Run(name, func(t *testing.T) {
			contents := readReleaseWorkflowFile(t, name)
			matches := referenced.FindAllString(contents, -1)
			if len(matches) == 0 {
				t.Fatalf("%s references no scripts", name)
			}
			for _, match := range matches {
				// The desktop workflow stages the CLI by running the app's own
				// script from working-directory desktop, so a reference resolves
				// against either scripts directory. A typo still fails, because
				// it exists in neither.
				info, err := os.Stat(filepath.Join(root, match))
				if err != nil {
					info, err = os.Stat(filepath.Join(root, "desktop", match))
				}
				if err != nil {
					t.Errorf("%s calls %s, which exists in neither scripts directory: %v", name, match, err)
					continue
				}
				if info.Mode()&0o111 == 0 {
					t.Errorf("%s calls %s, which is not executable", name, match)
				}
			}
		})
	}
}

// The desktop workflow is reached the same three ways the CLI's is: a tag
// pushed by a person, a call from the cascade (a tag pushed with the default
// token starts no run), and a dispatch naming an existing tag to republish. A
// pull_request trigger would hand a contributor's branch a run ending in a job
// that holds write permission.
func TestDesktopReleaseWorkflowIsReachableByTagCallAndDispatch(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "desktop-release.yml")

	if len(workflow.On.Push.Tags) != 1 || workflow.On.Push.Tags[0] != "desktop-v*" {
		t.Errorf("push tags = %v, want exactly the desktop-v* sequence", workflow.On.Push.Tags)
	}
	if workflow.On.WorkflowCall == nil {
		t.Error("desktop release workflow has no workflow_call trigger, so the cascade's tag would publish nothing")
	}
	if workflow.On.WorkflowDispatch == nil {
		t.Error("desktop release workflow has no workflow_dispatch trigger, so a failed publication could not be rerun")
	}
	if strings.Contains(readReleaseWorkflowFile(t, "desktop-release.yml"), "pull_request") {
		t.Error("desktop release workflow mentions pull_request, which must never reach a job holding write permission")
	}
}

// Production mutation: publishing the caller's branch rather than the tag would
// package whatever main happened to contain and publish it under the tag's name.
func TestDesktopReleaseWorkflowChecksOutTheTagItPublishes(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "desktop-release.yml")

	var checkouts int
	for jobName, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if !strings.HasPrefix(step.Uses, "actions/checkout@") {
				continue
			}
			checkouts++
			if !strings.Contains(step.With.Ref, "inputs.tag") {
				t.Errorf("job %q checkout ref = %q, want the called tag to win over the pushed ref", jobName, step.With.Ref)
			}
		}
	}
	if checkouts == 0 {
		t.Fatal("desktop release workflow never checks out a ref")
	}
}

// A called run's github.ref is the caller's branch, so grouping on it would put
// every cascaded desktop release in one group named for main. Cancelling is
// worse still: a publication interrupted part way can leave desktop-latest
// serving half of one build and half of another.
func TestDesktopReleaseWorkflowGroupsConcurrencyByTag(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "desktop-release.yml")

	if !strings.Contains(workflow.Concurrency.Group, "inputs.tag") {
		t.Errorf("concurrency group = %q, want it keyed on the desktop tag", workflow.Concurrency.Group)
	}
	if cancel, ok := workflow.Concurrency.CancelInProgress.(bool); !ok || cancel {
		t.Errorf("cancel-in-progress = %v, want an explicit false so a publication is never interrupted", workflow.Concurrency.CancelInProgress)
	}

	// Production mutation: the per-tag group keeps two runs of one release
	// apart and nothing else, while desktop-latest is one tag and one release
	// for the whole repository. Without a global group on the publishing job,
	// two different desktop tags publishing at once would each move that tag
	// and each replace its assets.
	publish, ok := workflow.Jobs["publish"]
	if !ok {
		t.Fatalf("desktop-release jobs = %v, want a publish job", keysOf(workflow.Jobs))
	}
	if publish.Concurrency.Group != "desktop-latest" {
		t.Errorf("publish job concurrency group = %q, want desktop-latest", publish.Concurrency.Group)
	}
	if cancel, ok := publish.Concurrency.CancelInProgress.(bool); !ok || cancel {
		t.Errorf("publish job cancel-in-progress = %v, want an explicit false so a publication is never interrupted", publish.Concurrency.CancelInProgress)
	}
}

// Each installer can only be built on its own platform: electron-builder makes
// a DMG on macOS, an AppImage and a deb on Linux, and an NSIS installer on
// Windows. A missing platform is a release publish-desktop-release.sh refuses
// outright, so all three runners are named, and each is pinned rather than a
// moving label that could change what a release was built on.
func TestDesktopReleaseWorkflowBuildsOnPinnedRunnersPerPlatform(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "desktop-release.yml")
	build, ok := workflow.Jobs["build"]
	if !ok {
		t.Fatalf("desktop-release jobs = %v, want a build job", keysOf(workflow.Jobs))
	}

	want := []string{"macos-15", "ubuntu-24.04", "windows-2025"}
	if len(build.Strategy.Matrix.OS) != len(want) {
		t.Fatalf("build matrix os = %v, want %v", build.Strategy.Matrix.OS, want)
	}
	for index, runner := range want {
		if build.Strategy.Matrix.OS[index] != runner {
			t.Errorf("build matrix os = %v, want %v", build.Strategy.Matrix.OS, want)
			break
		}
	}
}

// Every CLI release reaches desktop users, which is what the cascade is for:
// without it the app would keep bundling whichever CLI its last hand-cut
// release happened to carry. The tag is pushed and the desktop workflow called
// directly, because a tag pushed with the default token starts no run.
func TestReleaseWorkflowCascadesIntoADesktopRelease(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release.yml")

	var tagJobName string
	var tagJob releaseJob
	for name, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "plan-desktop-release.sh") {
				tagJobName, tagJob = name, job
			}
		}
	}
	if tagJobName == "" {
		t.Fatalf("release workflow jobs = %v, want one planning a desktop tag", keysOf(workflow.Jobs))
	}

	if !containsString(needsNames(tagJob.Needs), "release") {
		t.Errorf("job %q needs = %v, want it to wait for the CLI release it bundles", tagJobName, tagJob.Needs)
	}
	if got := tagJob.Permissions["contents"]; got != "write" {
		t.Errorf("job %q contents permission = %q, want write so it can push the tag", tagJobName, got)
	}
	// The release job's environment approval already gated this run. A second
	// one here would park the cascade waiting on a reviewer who has approved.
	if tagJob.Environment != nil {
		t.Errorf("job %q environment = %v, want none; the release job's approval covers this run", tagJobName, tagJob.Environment)
	}
	var pushes bool
	for _, step := range tagJob.Steps {
		if strings.Contains(step.Run, "git tag") && strings.Contains(step.Run, "git push") {
			pushes = true
		}
	}
	if !pushes {
		t.Errorf("job %q plans a desktop tag without creating and pushing one", tagJobName)
	}

	var publishName string
	var publish releaseJob
	for name, job := range workflow.Jobs {
		if job.Uses == "./.github/workflows/desktop-release.yml" {
			publishName, publish = name, job
		}
	}
	if publishName == "" {
		t.Fatalf("release workflow jobs = %v, want one calling the desktop release workflow", keysOf(workflow.Jobs))
	}
	if !containsString(needsNames(publish.Needs), tagJobName) {
		t.Errorf("job %q needs = %v, want it to wait for %q to push the tag", publishName, publish.Needs, tagJobName)
	}
	if !strings.Contains(publish.With.Tag, tagJobName) {
		t.Errorf("job %q passes tag %q, want the tag %q planned", publishName, publish.With.Tag, tagJobName)
	}
	if publish.Environment != nil {
		t.Errorf("job %q environment = %v, want none; the release job's approval covers this run", publishName, publish.Environment)
	}
}

// Only the newest release cascades into a desktop one. An older patch is a
// quiet release, and a desktop build for it would either be refused by the
// planner, failing the run after the CLI release published, or move
// desktop-latest backward. The decision is made once, in the release job, and
// the desktop-tag job is skipped on it, which skips the desktop publication
// that needs it too.
func TestReleaseWorkflowCascadesOnlyTheNewestRelease(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release.yml")
	release, ok := workflow.Jobs["release"]
	if !ok {
		t.Fatalf("release workflow jobs = %v, want a release job", keysOf(workflow.Jobs))
	}

	var decision releaseStep
	for _, step := range release.Steps {
		if strings.Contains(step.Run, "release-is-newest.sh") {
			decision = step
		}
	}
	if decision.Run == "" {
		t.Fatal("release job never asks whether its release is the newest")
	}
	if decision.ID == "" {
		t.Fatalf("step %q has no id, so its answer cannot leave the job", decision.Name)
	}
	if !strings.Contains(decision.Run, "RELEASE_TAG") {
		t.Errorf("step %q runs %q, want it to ask about the release tag", decision.Name, decision.Run)
	}
	// The step is run, not read: exit 1 is the answer "older", and anything else
	// is a question that could not be answered, which has to fail the run rather
	// than read as either answer. GitHub runs a step under bash -e -o pipefail.
	//
	// It asks twice. The plain question decides Latest and the tap; the one
	// --with-candidates also counts a newer candidate, which already cascaded
	// into a desktop candidate the planner would refuse to follow.
	for _, test := range []struct {
		name string
		// The stub's exit status for the plain question and for the one asked
		// --with-candidates.
		stubStatus, candidateStatus string
		wantFail                    bool
		wantOutput                  string
		wantNotice                  bool
		// wantNamed is the newer tag the notice has to name.
		wantNamed string
	}{
		{name: "newest", stubStatus: "0", candidateStatus: "0", wantOutput: "newest=true\ndesktop=true\n"},
		{name: "newest behind a candidate", stubStatus: "0", candidateStatus: "1", wantOutput: "newest=true\ndesktop=false\n", wantNotice: true, wantNamed: "v0.9.0-rc1"},
		{name: "older", stubStatus: "1", candidateStatus: "1", wantOutput: "newest=false\ndesktop=false\n", wantNotice: true, wantNamed: "v0.9.0"},
		{name: "unanswerable", stubStatus: "2", candidateStatus: "0", wantFail: true},
		{name: "unexpected", stubStatus: "127", candidateStatus: "0", wantFail: true},
		{name: "candidates unanswerable", stubStatus: "0", candidateStatus: "2", wantFail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			scriptsDirectory := filepath.Join(root, "scripts")
			if err := os.MkdirAll(scriptsDirectory, 0o755); err != nil {
				t.Fatalf("create scripts directory: %v", err)
			}
			stub := "#!/bin/sh\nstatus=" + test.stubStatus + "\nnewer=v0.9.0\n" +
				"if [ \"$1\" = --with-candidates ]; then status=" + test.candidateStatus + "; newer=v0.9.0-rc1; shift; fi\n" +
				"if [ \"$#\" -ne 1 ] || [ \"$1\" != v0.5.2 ]; then echo \"unexpected arguments $*\" >&2; exit 64; fi\n" +
				"if [ \"${status}\" -eq 1 ]; then echo \"${newer}\"; fi\nexit \"${status}\"\n"
			testenv.WriteExecutable(t, filepath.Join(scriptsDirectory, "release-is-newest.sh"), []byte(stub))
			outputPath := filepath.Join(root, "github-output")
			if err := os.WriteFile(outputPath, nil, 0o644); err != nil {
				t.Fatalf("create GITHUB_OUTPUT: %v", err)
			}
			command := exec.Command("bash", "-e", "-o", "pipefail", "-c", decision.Run)
			command.Dir = root
			command.Env = append(os.Environ(), "RELEASE_TAG=v0.5.2", "GITHUB_OUTPUT="+outputPath)
			stdout, runErr := command.CombinedOutput()
			recorded, err := os.ReadFile(outputPath)
			if err != nil {
				t.Fatalf("read GITHUB_OUTPUT: %v", err)
			}
			if test.wantFail {
				if runErr == nil {
					t.Errorf("step succeeded when the question was unanswerable; output %q, recorded %q", stdout, recorded)
				}
				if len(recorded) != 0 {
					t.Errorf("step recorded %q for a question it could not answer", recorded)
				}
				return
			}
			if runErr != nil {
				t.Fatalf("step failed: %v\n%s", runErr, stdout)
			}
			if string(recorded) != test.wantOutput {
				t.Errorf("recorded outputs = %q, want %q", recorded, test.wantOutput)
			}
			// The skip is visible on the run's summary, not only in a job nobody
			// opens.
			if hasNotice := strings.Contains(string(stdout), "::notice"); hasNotice != test.wantNotice {
				t.Errorf("notice present = %v, want %v; output %q", hasNotice, test.wantNotice, stdout)
			}
			if test.wantNotice && !strings.Contains(string(stdout), test.wantNamed) {
				t.Errorf("notice %q does not name the newer tag %s", stdout, test.wantNamed)
			}
		})
	}
	for _, output := range []string{"newest", "desktop"} {
		if got, want := release.Outputs[output], "${{ steps."+decision.ID+".outputs."+output+" }}"; got != want {
			t.Errorf("release job output %s = %q, want %q", output, got, want)
		}
	}

	tag, ok := workflow.Jobs["desktop-tag"]
	if !ok {
		t.Fatalf("release workflow jobs = %v, want a desktop-tag job", keysOf(workflow.Jobs))
	}
	// Production mutation: dropping the gate cascades an older patch, or a
	// patch behind a newer candidate, into the desktop planner, which refuses
	// it and fails the run.
	for _, guard := range []string{
		"needs.release.outputs.desktop == 'true'",
	} {
		if !strings.Contains(tag.If, guard) {
			t.Errorf("desktop-tag condition %q is missing the guard %q", tag.If, guard)
		}
	}
	// A status function in the condition would replace the implicit success()
	// and let the cascade run after a failed release job.
	for _, override := range []string{"always()", "failure()", "cancelled()"} {
		if strings.Contains(tag.If, override) {
			t.Errorf("desktop-tag condition %q contains %s, so it no longer waits for a successful release", tag.If, override)
		}
	}
}

// A tag that is not on a branch releases are published from is refused before
// anything is built, and the check needs the remote's branches and every tag,
// which only a full-depth checkout carries.
func TestReleaseWorkflowValidatesTheTagIsOnASupportedBranch(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "release.yml")
	release, ok := workflow.Jobs["release"]
	if !ok {
		t.Fatalf("release workflow jobs = %v, want a release job", keysOf(workflow.Jobs))
	}

	branchCheck, build, publish := -1, -1, -1
	for index, step := range release.Steps {
		switch {
		case strings.Contains(step.Run, "validate-release-branch.sh"):
			branchCheck = index
			if !strings.Contains(step.Run, "RELEASE_TAG") {
				t.Errorf("step %q runs %q, want it to check the release tag", step.Name, step.Run)
			}
		case strings.Contains(step.Run, "scripts/release.sh"):
			build = index
		case strings.Contains(step.Run, "publish-release.sh"):
			publish = index
		}
		if strings.HasPrefix(step.Uses, "actions/checkout@") && strings.Contains(step.With.Ref, "inputs.tag") {
			if depth, ok := step.With.FetchDepth.(int); !ok || depth != 0 {
				t.Errorf("release checkout fetch-depth = %v, want 0 for the remote's branches and every tag", step.With.FetchDepth)
			}
		}
	}
	if branchCheck < 0 {
		t.Fatal("release job never checks the tag is on a supported branch")
	}
	if build < 0 || publish < 0 {
		t.Fatalf("release job steps build at %d and publish at %d, want both", build, publish)
	}
	if branchCheck > build || branchCheck > publish {
		t.Errorf("branch check is step %d, after the build (%d) or the publication (%d)", branchCheck, build, publish)
	}
}

// publish-desktop-release.sh reads every desktop tag to decide whether it may
// move desktop-latest, and a shallow checkout would show it none newer.
func TestDesktopReleaseWorkflowPublishesFromAFullTagList(t *testing.T) {
	t.Parallel()
	workflow := readReleaseWorkflow(t, "desktop-release.yml")
	publish, ok := workflow.Jobs["publish"]
	if !ok {
		t.Fatalf("desktop-release jobs = %v, want a publish job", keysOf(workflow.Jobs))
	}
	var checkouts int
	for _, step := range publish.Steps {
		if !strings.HasPrefix(step.Uses, "actions/checkout@") {
			continue
		}
		checkouts++
		if depth, ok := step.With.FetchDepth.(int); !ok || depth != 0 {
			t.Errorf("publish checkout fetch-depth = %v, want 0 for every desktop tag", step.With.FetchDepth)
		}
	}
	if checkouts == 0 {
		t.Fatal("desktop publish job never checks out the tag")
	}
}

// The secrets electron-builder signs and notarizes the Mac build with, under
// the names it reads them by.
var macSigningSecrets = []string{"CSC_LINK", "CSC_KEY_PASSWORD", "APPLE_ID", "APPLE_APP_SPECIFIC_PASSWORD", "APPLE_TEAM_ID"}

// A missing secret does not fail a release: the Mac build quietly degrades to
// ad-hoc signed and unnotarized, which is exactly what this guards against. A
// called workflow sees only the secrets its caller passes, so every hop from
// the cut workflows through release.yml to the desktop build has to hand them
// on, and the desktop workflow has to give them to the Package step.
func TestMacSigningSecretsReachTheDesktopPackageStep(t *testing.T) {
	t.Parallel()

	desktop := readReleaseWorkflow(t, "desktop-release.yml")
	var packageStep *releaseStep
	for index, step := range desktop.Jobs["build"].Steps {
		if step.Name == "Package" {
			packageStep = &desktop.Jobs["build"].Steps[index]
		}
	}
	if packageStep == nil {
		t.Fatal("desktop-release build job has no Package step")
	}
	for _, name := range macSigningSecrets {
		value := packageStep.Env[name]
		if !strings.Contains(value, "secrets."+name) {
			t.Errorf("Package step env %s = %q, want it read from secrets.%s", name, value, name)
		}
		// Production mutation: the Windows build reads CSC_LINK too and would
		// sign its installer with the Apple certificate.
		if !strings.Contains(value, "startsWith(matrix.os, 'macos-')") {
			t.Errorf("Package step env %s = %q, want it limited to the macOS runner", name, value)
		}
	}

	// Production mutation: a release cut by merging a release pull request
	// reaches this job through the cascade with the caller's event, so
	// GITHUB_BASE_REF is set and electron-builder's isPullRequest() is true.
	// Without CSC_FOR_PULL_REQUEST its isSignAllowed() skips signing and that
	// release ships ad-hoc, silently.
	if value := packageStep.Env["CSC_FOR_PULL_REQUEST"]; value != "${{ startsWith(matrix.os, 'macos-') && 'true' || '' }}" {
		t.Errorf("Package step env CSC_FOR_PULL_REQUEST = %q, want 'true' on the macOS runner", value)
	}

	// Production mutation: a missing secret arrives as an empty string, which
	// electron-builder on macOS tries to import as a certificate, and an empty
	// CSC_FOR_PULL_REQUEST counts as true. Each empty value has to be unset.
	unsetLoop := `for name in ` + strings.Join(append(append([]string{}, macSigningSecrets...), "CSC_FOR_PULL_REQUEST"), " ") + `; do
  if [ -z "${!name}" ]; then unset "${name}"; fi
done`
	unsetIndex := strings.Index(packageStep.Run, unsetLoop)
	if unsetIndex < 0 {
		t.Errorf("Package step does not unset empty signing variables with:\n%s\nrun:\n%s", unsetLoop, packageStep.Run)
	}

	// Production mutation: a certificate without notarization credentials
	// would ship a signed, unnotarized app that Gatekeeper refuses elsewhere;
	// electron-builder only warns, so the step has to refuse it, after the
	// empty values are gone.
	partial := `if [ -n "${CSC_LINK:-}" ] && [ -z "${APPLE_ID:-}" ]; then`
	partialIndex := strings.Index(packageStep.Run, partial)
	if partialIndex < 0 {
		t.Errorf("Package step does not refuse CSC_LINK without APPLE_ID; want %q in run:\n%s", partial, packageStep.Run)
	} else {
		if !strings.Contains(packageStep.Run[partialIndex:], "exit 1") {
			t.Errorf("Package step's CSC_LINK without APPLE_ID check does not exit 1:\n%s", packageStep.Run)
		}
		if unsetIndex >= 0 && partialIndex < unsetIndex {
			t.Errorf("Package step checks CSC_LINK without APPLE_ID before unsetting empty values:\n%s", packageStep.Run)
		}
	}

	for _, name := range []string{"desktop-release.yml", "release.yml"} {
		declared := workflowCallSecrets(t, name)
		for _, secret := range macSigningSecrets {
			if _, ok := declared[secret]; !ok {
				t.Errorf("%s workflow_call does not declare secret %s, so a caller cannot pass it", name, secret)
			}
		}
	}

	callers := map[string]string{
		"release.yml":     "./.github/workflows/desktop-release.yml",
		"cut-release.yml": "./.github/workflows/release.yml",
		"release-pr.yml":  "./.github/workflows/release.yml",
	}
	for name, callee := range callers {
		workflow := readReleaseWorkflow(t, name)
		var calls int
		for jobName, job := range workflow.Jobs {
			if job.Uses != callee {
				continue
			}
			calls++
			for _, secret := range macSigningSecrets {
				if got := job.Secrets[secret]; got != "${{ secrets."+secret+" }}" {
					t.Errorf("%s job %q passes %s = %q, want ${{ secrets.%s }}", name, jobName, secret, got, secret)
				}
			}
		}
		if calls == 0 {
			t.Errorf("%s has no job calling %s", name, callee)
		}
	}
}

// workflowCallSecrets is the set of secrets a workflow's workflow_call trigger
// declares.
func workflowCallSecrets(t *testing.T, name string) map[string]any {
	t.Helper()
	var document struct {
		On struct {
			WorkflowCall struct {
				Secrets map[string]any `yaml:"secrets"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(readReleaseWorkflowFile(t, name)), &document); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return document.On.WorkflowCall.Secrets
}

func readReleaseWorkflow(t *testing.T, name string) releaseWorkflow {
	t.Helper()
	var workflow releaseWorkflow
	if err := yaml.Unmarshal([]byte(readReleaseWorkflowFile(t, name)), &workflow); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return workflow
}

func readReleaseWorkflowFile(t *testing.T, name string) string {
	t.Helper()
	root, _ := renderFormulaPaths(t)
	contents, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(contents)
}

// needs is a scalar for one dependency and a sequence for several, and a job
// that waits on the wrong thing is exactly the failure these tests exist to
// catch, so both shapes are read here rather than one of them assumed.
func needsNames(needs any) []string {
	switch value := needs.(type) {
	case string:
		return []string{value}
	case []any:
		names := make([]string, 0, len(value))
		for _, item := range value {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}

func keysOf(jobs map[string]releaseJob) []string {
	names := make([]string, 0, len(jobs))
	for name := range jobs {
		names = append(names, name)
	}
	return names
}

// The release job and a cut from a checkout run the same tree CI does, so they
// need the per-package limit CI gives it. Production mutation: a bare
// `go test ./...` falls back to Go's ten minutes, which internal/cli outruns on
// a hosted runner while the rest of the tree runs beside it. v1.0.0-rc1 was
// tagged and then died there, on a commit CI had passed.
func TestReleasePathsRunTheSuiteWithTheTimeoutCIUses(t *testing.T) {
	t.Parallel()
	timeoutFlag := regexp.MustCompile(`-timeout ([0-9a-z]+)`)
	wholeTree := regexp.MustCompile(`go test \./\.\.\.[^\n]*`)

	ciCommands := wholeTree.FindAllString(readCIWorkflowFile(t), -1)
	want := ""
	for _, command := range ciCommands {
		match := timeoutFlag.FindStringSubmatch(command)
		if match == nil {
			continue
		}
		if want != "" && match[1] != want {
			t.Fatalf("ci.yml runs the tree with two timeouts, %s and %s", want, match[1])
		}
		want = match[1]
	}
	if want == "" {
		t.Fatalf("ci.yml runs the tree with no -timeout; commands: %q", ciCommands)
	}

	cutRelease, err := os.ReadFile(filepath.Join(repositoryRootForCI(t), "scripts", "cut-release.sh"))
	if err != nil {
		t.Fatalf("read cut-release.sh: %v", err)
	}
	for name, text := range map[string]string{
		"release.yml":    readReleaseWorkflowFile(t, "release.yml"),
		"cut-release.sh": string(cutRelease),
	} {
		commands := wholeTree.FindAllString(text, -1)
		if len(commands) == 0 {
			t.Errorf("%s no longer runs go test ./..., so this test guards nothing", name)
		}
		for _, command := range commands {
			match := timeoutFlag.FindStringSubmatch(command)
			if match == nil || match[1] != want {
				t.Errorf("%s runs %q, want it to carry -timeout %s as ci.yml does", name, command, want)
			}
		}
	}
}

// The release job runs the suite unless its caller says CI verified the tagged
// commit, and only the dispatched cut can say so: it tags the commit its gate
// checked. A merged release pull request tags the merge commit after checking
// the reviewed head, and a pushed tag has no caller at all. Production
// mutations: dropping the condition runs the suite twice for every dispatched
// cut, and passing verified from release-pr.yml publishes a merge commit
// nothing tested.
func TestReleaseSkipsTheSuiteOnlyForACommitItsCallerVerified(t *testing.T) {
	t.Parallel()

	var release struct {
		On struct {
			WorkflowCall struct {
				Inputs map[string]struct {
					Type     string `yaml:"type"`
					Required bool   `yaml:"required"`
					Default  any    `yaml:"default"`
				} `yaml:"inputs"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(readReleaseWorkflowFile(t, "release.yml")), &release); err != nil {
		t.Fatalf("parse release.yml: %v", err)
	}
	input, ok := release.On.WorkflowCall.Inputs["verified"]
	if !ok {
		t.Fatalf("release.yml takes no verified input")
	}
	if input.Type != "boolean" || input.Required || input.Default != false {
		t.Errorf("verified input = %+v, want an optional boolean that defaults to false", input)
	}

	var test *releaseStep
	steps := readReleaseWorkflow(t, "release.yml").Jobs["release"].Steps
	for index := range steps {
		if strings.Contains(steps[index].Run, "go test ./...") {
			if test != nil {
				t.Fatalf("release.yml runs the suite in more than one step")
			}
			test = &steps[index]
		}
	}
	if test == nil {
		t.Fatalf("release.yml no longer runs go test ./... for a tag nobody verified")
	}
	if got, want := test.If, "${{ !inputs.verified }}"; got != want {
		t.Errorf("the %s step runs if %q, want %q", test.Name, got, want)
	}

	cut := readReleaseWorkflow(t, "cut-release.yml")
	if got := cut.Jobs["publish"].With.Verified; got != true {
		t.Errorf("cut-release.yml passes verified = %v, want true: its tag job checked the commit it tagged", got)
	}
	// The claim rests on the gate and the tag naming one commit: the gate
	// reads GITHUB_SHA, and the checkout the tag is made in names no other ref.
	for _, step := range cut.Jobs["tag"].Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") && step.With.Ref != "" {
			t.Errorf("cut-release.yml tags a checkout of %q, so the commit its gate verified is not the one tagged", step.With.Ref)
		}
	}

	pullRequest := readReleaseWorkflow(t, "release-pr.yml")
	if got := pullRequest.Jobs["publish"].With.Verified; got != nil {
		t.Errorf("release-pr.yml passes verified = %v, want it unset: its gate checked the reviewed head, not the merge commit it tagged", got)
	}
}

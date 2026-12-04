package perf

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

// The long-history family measures one change to a record whose history is
// long: a relic and a task of LongHistoryCommits commits each. The index reads
// only the commits it has not seen, so what it asks Git to list is reported
// beside the time, from one more change made after the timed samples and
// indexed with Git behind a counting wrapper.

const (
	// LongHistoryRelicScenario changes the long relic's title and times the
	// relic list that indexes the change.
	LongHistoryRelicScenario = "relic-change-long-history"
	// LongHistoryTaskScenario appends one operation to the long task and
	// times the task list that indexes it.
	LongHistoryTaskScenario = "task-change-long-history"

	// LongHistoryCommits is the number of commits each long record has before
	// the first sample.
	LongHistoryCommits = 1000

	LongHistoryFormat  = "workbook.long-history"
	LongHistoryVersion = 1

	longHistorySurface = "repository"
)

// LongHistoryScenarioNames returns the long-history family in registry order.
func LongHistoryScenarioNames() []string {
	return []string{LongHistoryRelicScenario, LongHistoryTaskScenario}
}

// IsLongHistoryScenario reports whether name belongs to the long-history
// family.
func IsLongHistoryScenario(name string) bool {
	return name == LongHistoryRelicScenario || name == LongHistoryTaskScenario
}

// LongHistoryListing is what Git was asked to list for one change to a long
// record: the rev-list processes the index started, the tips and exclusions it
// gave them, and the commits they printed.
type LongHistoryListing struct {
	Scenario       string `json:"scenario"`
	HistoryCommits int    `json:"historyCommits"`
	RevListCalls   int    `json:"revListCalls"`
	Tips           int    `json:"tips"`
	Exclusions     int    `json:"exclusions"`
	ListedCommits  int    `json:"listedCommits"`
}

// LongHistoryReport is the versioned listing block written next to the
// scenario results.
type LongHistoryReport struct {
	Format   string               `json:"format"`
	Version  int                  `json:"version"`
	Listings []LongHistoryListing `json:"listings"`
}

// RunLongHistoryScenarios builds one repository holding a relic and a task of
// LongHistoryCommits commits each, then measures the selected scenarios. Each
// sample makes one change outside the timing and times the command that
// indexes it.
func RunLongHistoryScenarios(ctx context.Context, spec RunSpec, fixtureRoot string, selected []string) ([]ScenarioResult, LongHistoryReport, error) {
	report := LongHistoryReport{Format: LongHistoryFormat, Version: LongHistoryVersion}
	if spec.WorkbookBinary == "" {
		return nil, report, fmt.Errorf("workbook binary is required")
	}
	if spec.Samples < 1 {
		return nil, report, fmt.Errorf("samples must be positive")
	}
	if spec.CommandTimeout <= 0 {
		return nil, report, fmt.Errorf("command timeout must be positive")
	}
	if err := requireFixtureTimeout(&spec); err != nil {
		return nil, report, err
	}
	bench, err := buildLongHistoryFixture(ctx, spec, fixtureRoot)
	if err != nil {
		return nil, report, err
	}
	var results []ScenarioResult
	for _, name := range LongHistoryScenarioNames() {
		if !slices.Contains(selected, name) {
			continue
		}
		result, listing, err := bench.measure(ctx, name)
		if err != nil {
			return nil, report, fmt.Errorf("%s: %w", name, err)
		}
		results = append(results, result)
		report.Listings = append(report.Listings, listing)
	}
	return results, report, nil
}

type longHistoryBench struct {
	spec     RunSpec
	fixture  Fixture
	taskID   string
	relicID  string
	service  core.RelicService
	changes  int
	shimPath string
}

// buildLongHistoryFixture writes the task through the fixture's fast import
// and the relic through the relic service, one title change a commit, then
// indexes both once so that every sample's index has a last indexed commit.
func buildLongHistoryFixture(ctx context.Context, spec RunSpec, root string) (*longHistoryBench, error) {
	fixtureContext, cancel := context.WithTimeout(ctx, spec.FixtureTimeout)
	defer cancel()
	fixture, err := BuildFixture(fixtureContext, filepath.Join(root, "repository"), FixtureSpec{
		TotalTasks: 1, ActiveTasks: 1, OperationsPerTask: LongHistoryCommits,
		ObjectFormat: spec.Fixture.ObjectFormat,
	})
	if err != nil {
		return nil, fmt.Errorf("build long-history task fixture: %w", err)
	}
	repository, err := gitstore.Open(fixtureContext, fixture.Root)
	if err != nil {
		return nil, err
	}
	bench := &longHistoryBench{
		spec: spec, fixture: fixture, taskID: fixture.ActiveTaskIDs[0],
		service: core.RelicService{
			Config: fixture.Config,
			Reader: repository,
			Writer: repository,
			Tasks:  repository,
			IDs:    core.CryptoULIDSource{Now: time.Now},
			Actor:  benchmarkActorID,
		},
	}
	created, err := bench.service.Create(fixtureContext, core.RelicCreateInput{
		Title: "Long history relic",
		Type:  "note",
		Parts: []core.RelicPartInput{{Type: relicFixturePartType, Body: &core.RelicBodyInput{Format: relicFixtureBodyFormat, Content: []byte("Long history\n")}}},
	})
	if err != nil {
		return nil, fmt.Errorf("create the long-history relic: %w", err)
	}
	bench.relicID = created.Relic.ID
	for range LongHistoryCommits - 1 {
		if err := bench.changeRelic(fixtureContext); err != nil {
			return nil, err
		}
	}
	shim, err := writeListingShim(filepath.Join(root, "listing-shim"))
	if err != nil {
		return nil, err
	}
	bench.shimPath = shim
	for _, args := range [][]string{{"list", "--json"}, {"relic", "list", "--json"}} {
		settle := CommandSpec{Binary: spec.WorkbookBinary, Args: args, Directory: fixture.Root, Timeout: spec.CommandTimeout}
		if err := requireSuccessfulSetup("long-history settle", runValidationSetupCommand(ctx, settle)); err != nil {
			return nil, err
		}
	}
	return bench, nil
}

func (b *longHistoryBench) changeRelic(ctx context.Context) error {
	b.changes++
	if _, err := b.service.Update(ctx, b.relicID, []core.RelicEdit{{
		Kind: core.RelicEditTitle, Title: fmt.Sprintf("Long history relic, change %d", b.changes),
	}}); err != nil {
		return fmt.Errorf("change the long-history relic: %w", err)
	}
	return nil
}

func (b *longHistoryBench) changeTask(ctx context.Context) error {
	b.changes++
	return mutateProjectionRefreshHeads(ctx, b.fixture.Root, b.fixture.Config, []string{b.taskID}, b.changes)
}

// measure times spec.Samples changes of the scenario's record, then makes one
// more and indexes it through the listing shim.
func (b *longHistoryBench) measure(ctx context.Context, name string) (ScenarioResult, LongHistoryListing, error) {
	change, args := b.changeRelic, []string{"relic", "list", "--json"}
	if name == LongHistoryTaskScenario {
		change, args = b.changeTask, []string{"list", "--json"}
	}
	command := CommandSpec{Binary: b.spec.WorkbookBinary, Args: args, Directory: b.fixture.Root, Timeout: b.spec.CommandTimeout}
	result := ScenarioResult{Name: name, Surface: longHistorySurface}
	changeWithin := func() error {
		changeContext, cancel := context.WithTimeout(ctx, b.spec.FixtureTimeout)
		defer cancel()
		return change(changeContext)
	}
	for range b.spec.Samples {
		if err := changeWithin(); err != nil {
			return ScenarioResult{}, LongHistoryListing{}, err
		}
		measurement := MeasureCommandOutput(ctx, command)
		result.Samples = append(result.Samples, measurement.Sample)
	}
	result.Summary = Summarize(result.Samples)

	if err := changeWithin(); err != nil {
		return ScenarioResult{}, LongHistoryListing{}, err
	}
	history, err := b.historyCommits(ctx, name)
	if err != nil {
		return ScenarioResult{}, LongHistoryListing{}, err
	}
	listing, err := b.probe(ctx, command)
	if err != nil {
		return ScenarioResult{}, LongHistoryListing{}, err
	}
	listing.Scenario, listing.HistoryCommits = name, history
	return result, listing, nil
}

// historyCommits counts the commits of the scenario's record, untimed.
func (b *longHistoryBench) historyCommits(ctx context.Context, name string) (int, error) {
	ref := taskRefName(b.taskID)
	if name == LongHistoryRelicScenario {
		ref = "refs/workbook/relics/" + b.relicID
	}
	output, err := runFixtureGitOutput(ctx, b.fixture.Root, nil, "rev-list", "--count", ref)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(output)))
}

// probe runs command with Git behind the listing shim and totals what every
// rev-list it started was given and printed.
func (b *longHistoryBench) probe(ctx context.Context, command CommandSpec) (LongHistoryListing, error) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		return LongHistoryListing{}, fmt.Errorf("find git: %w", err)
	}
	log := filepath.Join(filepath.Dir(b.shimPath), fmt.Sprintf("listing-%d.log", b.changes))
	command.Environment = append(command.Environment,
		"PATH="+filepath.Dir(b.shimPath)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"WORKBOOK_BENCH_REAL_GIT="+realGit,
		"WORKBOOK_BENCH_LISTING_LOG="+log,
	)
	if err := requireSuccessfulSetup("long-history listing probe", runValidationSetupCommand(ctx, command)); err != nil {
		return LongHistoryListing{}, err
	}
	file, err := os.Open(log)
	if os.IsNotExist(err) {
		return LongHistoryListing{}, nil
	}
	if err != nil {
		return LongHistoryListing{}, err
	}
	defer file.Close()
	return parseListingLog(file)
}

// parseListingLog totals the shim's records, one rev-list a line: the tips it
// was given, the exclusions, and the commits it printed.
func parseListingLog(log io.Reader) (LongHistoryListing, error) {
	var listing LongHistoryListing
	scanner := bufio.NewScanner(log)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 3 {
			return LongHistoryListing{}, fmt.Errorf("listing log line %q has %d fields, want 3", scanner.Text(), len(fields))
		}
		var counts [3]int
		for index, field := range fields {
			count, err := strconv.Atoi(field)
			if err != nil {
				return LongHistoryListing{}, fmt.Errorf("listing log line %q: %w", scanner.Text(), err)
			}
			counts[index] = count
		}
		listing.RevListCalls++
		listing.Tips += counts[0]
		listing.Exclusions += counts[1]
		listing.ListedCommits += counts[2]
	}
	return listing, scanner.Err()
}

// listingShimScript stands in for git on PATH. A rev-list is run with its
// standard input and output held in files so that it can record, on one line
// of the log, the tips it was given, the exclusions, and the commits it
// printed. Revisions named on the command line count with those on standard
// input; the values of -C and -c are not revisions. Every other command goes
// straight to Git.
const listingShimScript = `#!/bin/sh
for argument do
	if [ "$argument" = rev-list ]; then
		work=$(mktemp -d) || exit 1
		: >"$work/in"
		case " $* " in
		*" --stdin "*) cat >"$work/in" ;;
		esac
		"$WORKBOOK_BENCH_REAL_GIT" "$@" <"$work/in" >"$work/out"
		status=$?
		skip=
		for named do
			if [ -n "$skip" ]; then
				skip=
				continue
			fi
			case "$named" in
			-C | -c) skip=1 ;;
			rev-list | -* | *=*) ;;
			*) printf '%s\n' "$named" >>"$work/in" ;;
			esac
		done
		tips=$(grep -c '^[^^-]' "$work/in")
		exclusions=$(grep -c '^\^' "$work/in")
		listed=$(grep -c . "$work/out")
		echo "$tips $exclusions $listed" >>"$WORKBOOK_BENCH_LISTING_LOG"
		cat "$work/out"
		rm -rf "$work"
		exit $status
	fi
done
exec "$WORKBOOK_BENCH_REAL_GIT" "$@"
`

// writeListingShim writes the shim as git in directory and returns its path.
// It is written and closed before it is made executable, so no process forked
// meanwhile holds it open for writing.
func writeListingShim(directory string) (string, error) {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return "", fmt.Errorf("create listing shim directory: %w", err)
	}
	path := filepath.Join(directory, "git")
	if err := os.WriteFile(path, []byte(listingShimScript), 0o644); err != nil {
		return "", fmt.Errorf("write listing shim: %w", err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		return "", fmt.Errorf("make listing shim executable: %w", err)
	}
	return path, nil
}

func (r LongHistoryReport) writeMarkdown(w io.Writer) error {
	if _, err := fmt.Fprintln(w, "\n## Long histories\n\nWhat Git was asked to list for one more change, after the timed samples."); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "\n| Scenario | History commits | rev-list processes | Tips | Exclusions | Commits listed |\n| --- | ---: | ---: | ---: | ---: | ---: |"); err != nil {
		return err
	}
	for _, listing := range r.Listings {
		if _, err := fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %d |\n", listing.Scenario, listing.HistoryCommits,
			listing.RevListCalls, listing.Tips, listing.Exclusions, listing.ListedCommits); err != nil {
			return err
		}
	}
	return nil
}

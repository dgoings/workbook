package perf

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

// The loose-checkout comparison times a synchronizing task command in a
// checkout written to since its last pack, without relics and with them.
//
// Both sides start from the same task fixture, packed with git pack-refs
// --all and git gc. The side with relics then has relics written to it the
// way `workbook relic create` writes them, a title and a type each, one
// commit per relic: their objects are loose files, as Workbook leaves them,
// and their refs are packed, as a relic command packs them. Git reads every
// ref a checkout holds, and the commit at its tip, when it fetches and when it
// pushes, and a loose commit costs more to read than a packed one; this is
// what that costs a task command. Git's automatic maintenance, which the
// synchronization's fetch lets run, packs a checkout only once it holds more
// than gc.auto loose objects (about 6,700 by default), and the report gives
// each side's count so the reader can tell whether it did.
//
// Origin's refs are packed on both sides, as a hosted or maintained origin
// keeps them, so that the difference is the checkout's and not origin's: the
// task comparison above already reports a loose origin.
//
// Each sample runs in a fresh copy, so each times the synchronization that
// first finds the relics loose, the one whose fetch lets Git's automatic
// maintenance start; that maintenance detaches and runs beside the rest of the
// command. The comparison is therefore made a second time on copies of both
// templates after `git maintenance run --auto` was run on each in the
// foreground: the checkout as that first synchronization's maintenance leaves
// it, which is what every later synchronizing command finds. What the
// maintenance does depends on the installed Git, so the report gives the loose
// count it left.

// relicLooseCheckoutScenario is the synchronizing task command the
// comparison times.
const relicLooseCheckoutScenario = "cli-update-autosync"

// RelicLooseCheckout is the loose-checkout comparison of one run.
type RelicLooseCheckout struct {
	Scenario string `json:"scenario"`
	// Relics is how many relics the side with relics was given after its
	// pack.
	Relics int `json:"relics"`
	// LooseObjectsWithout and LooseObjectsWith are git count-objects' loose
	// object count of each side before its samples.
	LooseObjectsWithout int `json:"looseObjectsWithout"`
	LooseObjectsWith    int `json:"looseObjectsWith"`
	// Comparison times the first synchronization after the relics were
	// written; AfterMaintenance times it after Git's automatic maintenance
	// ran on both sides, which left LooseObjectsAfterMaintenance on the side
	// with relics.
	Comparison                   RelicTaskComparison `json:"comparison"`
	LooseObjectsAfterMaintenance int                 `json:"looseObjectsAfterMaintenance"`
	AfterMaintenance             RelicTaskComparison `json:"afterMaintenance"`
}

// RunRelicLooseCheckout measures the loose-checkout comparison and nothing
// else: it builds the task fixture, not the relic fixture, and writes
// spec.Relics.Relics relics to one side. The report it returns holds the
// comparison and the fixture steps it took.
func RunRelicLooseCheckout(ctx context.Context, spec RelicRunSpec, root string) (*RelicBenchmarkReport, error) {
	return runRelicLooseCheckout(ctx, spec, root, relicDependencies{measureCommand: MeasureCommandOutput})
}

func runRelicLooseCheckout(ctx context.Context, spec RelicRunSpec, root string, dependencies relicDependencies) (*RelicBenchmarkReport, error) {
	bench, err := newRelicBench(ctx, spec, root, dependencies)
	if err != nil {
		return nil, err
	}
	bench.report.LooseCheckoutOnly = true
	for _, step := range []func() error{bench.buildPlainTemplate, bench.measureLooseCheckout} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	return bench.report, nil
}

// measureLooseCheckout writes the relics to a copy of the plain template and
// times the scenario on copies of each.
func (b *relicBench) measureLooseCheckout() error {
	spec := b.run.spec
	template := filepath.Join(b.root, "loose-checkout-template-with")
	fixture := b.plainFixture
	fixture.Root = template
	loose := RelicLooseCheckout{Scenario: relicLooseCheckoutScenario, Relics: spec.Relics.Relics}
	if err := b.stage("loose-checkout-template-with", func(ctx context.Context) (err error) {
		if err := os.CopyFS(template, os.DirFS(b.plainTemplate)); err != nil {
			return err
		}
		if err := writeLooseCheckoutRelics(ctx, fixture, spec.Relics); err != nil {
			return err
		}
		if loose.LooseObjectsWithout, err = countLooseObjects(ctx, spec.FixtureTimeout, b.plainTemplate); err != nil {
			return err
		}
		loose.LooseObjectsWith, err = countLooseObjects(ctx, spec.FixtureTimeout, template)
		return err
	}); err != nil {
		return err
	}
	comparisons, err := b.compareTaskScenariosOnce("loose-checkout", []string{relicLooseCheckoutScenario}, true, template, fixture)
	if err != nil {
		return err
	}
	loose.Comparison = comparisons[0]

	// The same comparison once Git's automatic maintenance has run on both
	// sides. The plain template is maintained in place: nothing after this
	// reads it, and it was just packed, so the maintenance finds nothing to do
	// there unless the installed Git does something on every run.
	maintained := filepath.Join(b.root, "loose-checkout-template-maintained")
	maintainedFixture := b.plainFixture
	maintainedFixture.Root = maintained
	if err := b.stage("loose-checkout-maintenance", func(ctx context.Context) (err error) {
		if err := os.CopyFS(maintained, os.DirFS(template)); err != nil {
			return err
		}
		for _, root := range []string{b.plainTemplate, maintained} {
			if err := runAutomaticMaintenance(ctx, spec.FixtureTimeout, root); err != nil {
				return err
			}
		}
		loose.LooseObjectsAfterMaintenance, err = countLooseObjects(ctx, spec.FixtureTimeout, maintained)
		return err
	}); err != nil {
		return err
	}
	comparisons, err = b.compareTaskScenariosOnce("loose-checkout-maintained", []string{relicLooseCheckoutScenario}, true,
		maintained, maintainedFixture)
	if err != nil {
		return err
	}
	loose.AfterMaintenance = comparisons[0]
	b.report.LooseCheckout = &loose
	return nil
}

// runAutomaticMaintenance runs in root what a fetch's automatic maintenance
// runs, `git maintenance run --auto`, in the foreground, so it has finished
// when this returns.
func runAutomaticMaintenance(ctx context.Context, timeout time.Duration, root string) error {
	_, _, err := runRepositoryGit(ctx, timeout, root,
		"-c", "maintenance.autoDetach=false", "-c", "gc.autoDetach=false", "maintenance", "run", "--auto", "--quiet")
	return err
}

// writeLooseCheckoutRelics writes spec.Relics relics to fixture's repository
// through the relic service, each with a title and a type and no part, and
// then packs the relic refs, as a relic command ends.
func writeLooseCheckoutRelics(ctx context.Context, fixture Fixture, spec RelicFixtureSpec) error {
	repository, err := gitstore.Open(ctx, fixture.Root)
	if err != nil {
		return err
	}
	ids := &fixtureIDs{entropy: rand.New(rand.NewSource(spec.Seed)), nextAt: relicFixtureOrigin}
	service := core.RelicService{
		Config: fixture.Config,
		Reader: repository,
		Writer: repository,
		Tasks:  repository,
		IDs:    core.IDSourceFunc(ids.next),
		Now:    func() time.Time { return relicFixtureOrigin },
		Actor:  benchmarkActorID,
	}
	for index := range spec.Relics {
		if _, err := service.Create(ctx, core.RelicCreateInput{
			Title: fmt.Sprintf("Loose checkout relic %04d", index),
			Type:  relicFixtureTypes[index%len(relicFixtureTypes)],
		}); err != nil {
			return fmt.Errorf("create loose checkout relic %d: %w", index, err)
		}
	}
	repository.PackMovedRelicRefs(ctx)
	refs, _, err := runRepositoryGit(ctx, time.Minute, fixture.Root, "for-each-ref", "--format=%(refname)", relicRefPrefix)
	if err != nil {
		return err
	}
	if got := len(strings.Fields(string(refs))); got != spec.Relics {
		return fmt.Errorf("the loose checkout holds %d relic refs, want %d", got, spec.Relics)
	}
	return nil
}

// countLooseObjects returns git count-objects' count of loose objects in the
// repository at root.
func countLooseObjects(ctx context.Context, timeout time.Duration, root string) (int, error) {
	output, _, err := runRepositoryGit(ctx, timeout, root, "count-objects", "-v")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(output), "\n") {
		if value, found := strings.CutPrefix(line, "count: "); found {
			return strconv.Atoi(strings.TrimSpace(value))
		}
	}
	return 0, fmt.Errorf("git count-objects -v printed no count: %q", output)
}

// writeRelicLooseCheckoutMarkdown writes the loose-checkout comparison.
func writeRelicLooseCheckoutMarkdown(out *strings.Builder, loose *RelicLooseCheckout) {
	if loose == nil {
		return
	}
	fmt.Fprintf(out, "\nA synchronizing task command in a checkout written to since its last pack. Both sides are copies of the task fixture after `git pack-refs --all` and `git gc`; the side with relics was then given %d relics, each written as `workbook relic create` writes one, so their objects are loose and their refs packed. Origin's refs are packed on both sides. Loose objects before the samples: %d without, %d with. Git's automatic maintenance packs a checkout once it holds more than `gc.auto` loose objects, about 6,700 by default.\n",
		loose.Relics, loose.LooseObjectsWithout, loose.LooseObjectsWith)
	fmt.Fprintf(out, "The second row times the same command after `git maintenance run --auto` was run on both sides, as the first synchronization's fetch starts it; it left %d loose objects on the side with relics.\n",
		loose.LooseObjectsAfterMaintenance)
	fmt.Fprintln(out, "\n| Loose checkout | Median without (ms) | Median with (ms) | With / without | P95 Git processes without | P95 Git processes with |")
	fmt.Fprintln(out, "| --- | ---: | ---: | ---: | ---: | ---: |")
	row := func(label string, comparison RelicTaskComparison) {
		without, with := comparison.Without, comparison.With
		gap := 0.0
		if without.MedianMilliseconds > 0 {
			gap = 100 * (with.MedianMilliseconds - without.MedianMilliseconds) / without.MedianMilliseconds
		}
		fmt.Fprintf(out, "| %s, %d relics %s | %.2f | %.2f | %+.1f %% | %d | %d |\n", loose.Scenario, loose.Relics, label,
			without.MedianMilliseconds, with.MedianMilliseconds, gap, without.P95GitProcesses, with.P95GitProcesses)
	}
	row("written since the pack", loose.Comparison)
	row("after the maintenance", loose.AfterMaintenance)
}

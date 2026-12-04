package perf

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Mutation witness: a comparison whose relic side is packed, holds no relics,
// or measures something other than a synchronizing task command would report
// a gap that says nothing about a checkout written to since its last pack.
func TestRelicLooseCheckoutComparesASynchronizingCommand(t *testing.T) {
	t.Parallel()
	relics := SmokeRelicFixtureSpec()
	spec := RelicRunSpec{
		RunSpec: RunSpec{
			WorkbookBinary: buildWorkbookBinary(t),
			Fixture:        relics.TaskFixture("sha1"),
			Samples:        1,
			CommandTimeout: 120 * time.Second,
		},
		Relics: relics,
	}
	report, err := RunRelicLooseCheckout(context.Background(), spec, filepath.Join(t.TempDir(), "relics"))
	if err != nil {
		t.Fatalf("RunRelicLooseCheckout() error = %v", err)
	}
	loose := report.LooseCheckout
	if !report.LooseCheckoutOnly || loose == nil {
		t.Fatalf("report = %+v, want the loose-checkout comparison alone", report)
	}
	if loose.Scenario != "cli-update-autosync" || loose.Relics != relics.Relics {
		t.Fatalf("comparison = %s with %d relics, want cli-update-autosync with %d", loose.Scenario, loose.Relics, relics.Relics)
	}
	// A relic create writes about four objects, and the plain side was just
	// packed.
	if loose.LooseObjectsWithout != 0 || loose.LooseObjectsWith < 3*relics.Relics {
		t.Fatalf("loose objects = %d without and %d with, want none and at least %d", loose.LooseObjectsWithout, loose.LooseObjectsWith, 3*relics.Relics)
	}
	for _, summary := range []Summary{loose.Comparison.Without, loose.Comparison.With, loose.AfterMaintenance.Without, loose.AfterMaintenance.With} {
		if summary.Completed != 1 || summary.MedianMilliseconds <= 0 || summary.P95GitProcesses < 1 {
			t.Fatalf("summary = %+v, want one completed sample that ran Git", summary)
		}
	}
	for _, stage := range []string{"task-template-without", "loose-checkout-template-with", "loose-checkout-without", "loose-checkout-with",
		"loose-checkout-maintenance", "loose-checkout-maintained-without", "loose-checkout-maintained-with"} {
		if _, found := report.FixtureMilliseconds[stage]; !found {
			t.Fatalf("fixture steps %v lack %s", report.FixtureMilliseconds, stage)
		}
	}

	var markdown strings.Builder
	if err := writeRelicMarkdown(&markdown, report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(markdown.String(), "| cli-update-autosync, 20 relics written since the pack | ") ||
		!strings.Contains(markdown.String(), "| cli-update-autosync, 20 relics after the maintenance | ") ||
		strings.Contains(markdown.String(), "Reorder pattern") {
		t.Fatalf("Markdown is not the comparison alone:\n%s", markdown.String())
	}
}

// The full run's report ends with the comparison when it has one.
func TestRelicMarkdownEndsWithTheLooseCheckout(t *testing.T) {
	t.Parallel()
	report := &RelicBenchmarkReport{Fixture: SmokeRelicFixtureSpec(), LooseCheckout: &RelicLooseCheckout{
		Scenario: "cli-update-autosync", Relics: 1000, LooseObjectsWith: 4100,
		Comparison: RelicTaskComparison{
			Name:    "cli-update-autosync",
			Without: Summary{MedianMilliseconds: 500, P95GitProcesses: 30},
			With:    Summary{MedianMilliseconds: 550, P95GitProcesses: 30},
		},
		AfterMaintenance: RelicTaskComparison{
			Name:    "cli-update-autosync",
			Without: Summary{MedianMilliseconds: 500, P95GitProcesses: 30},
			With:    Summary{MedianMilliseconds: 510, P95GitProcesses: 30},
		},
	}}
	var markdown strings.Builder
	if err := writeRelicMarkdown(&markdown, report); err != nil {
		t.Fatal(err)
	}
	want := "| cli-update-autosync, 1000 relics written since the pack | 500.00 | 550.00 | +10.0 % | 30 | 30 |\n" +
		"| cli-update-autosync, 1000 relics after the maintenance | 500.00 | 510.00 | +2.0 % | 30 | 30 |\n"
	if !strings.HasSuffix(markdown.String(), want) || !strings.Contains(markdown.String(), "Reorder pattern") {
		t.Fatalf("Markdown does not end with %q:\n%s", want, markdown.String())
	}
}

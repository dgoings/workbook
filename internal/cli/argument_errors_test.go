package cli

import (
	"strings"
	"testing"
)

// TestArgumentErrorsPrintTheCommandsOwnUsage checks that a command line put
// together wrongly is followed by the usage of the command that was run, not
// the list of every command.
func TestArgumentErrorsPrintTheCommandsOwnUsage(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	relicUpdate := "Usage: workbook relic update <relic> [--title <title>]"
	for _, test := range []struct {
		args    []string
		message string
		usage   string
	}{
		{
			args:    []string{"relic", "update", "X", "--link", "WB-1", "--rel", "a", "--rel", "b"},
			message: "relic update accepts --rel once after each --link",
			usage:   relicUpdate,
		},
		{
			args:    []string{"relic", "update", "X", "--link", "WB-1"},
			message: "relic update --link requires --rel <rel>",
			usage:   relicUpdate,
		},
		{
			args:    []string{"relic", "update", "X", "--link", "WB-1", "--rel", "relates-to", "--from", "--no-sync"},
			message: "relic update --from requires a value",
			usage:   relicUpdate,
		},
		{
			args:  []string{"relic", "list", "--no-sync"},
			usage: "Usage: workbook relic list ",
		},
		{
			args:  []string{"list", "--bogus"},
			usage: "Usage: workbook list ",
		},
		{
			args:  []string{"relic", "bogus"},
			usage: "Usage: workbook relic <command> [options]",
		},
	} {
		code, stdout, stderr := run(t, repository, test.args...)
		if code != 2 || stdout != "" {
			t.Errorf("%q = (%d, %q, %q), want exit 2 and no output", test.args, code, stdout, stderr)
			continue
		}
		assertHumanError(t, stderr, test.message)
		if !strings.Contains(stderr, "\n"+test.usage) {
			t.Errorf("%q stderr = %q, want the usage %q", test.args, stderr, test.usage)
		}
		if strings.Contains(stderr, "Usage: workbook <command> [arguments]") {
			t.Errorf("%q stderr = %q, want the command's own usage, not every command's", test.args, stderr)
		}
	}
}

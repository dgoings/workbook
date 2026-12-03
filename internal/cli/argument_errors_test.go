package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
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

// TestEveryCommandNamesTheOptionItRefuses runs every command in the command
// table with an option it does not have and, for each option that takes a
// value, with the value left out. Each refusal names the option and exits 2,
// in text and in the JSON error envelope alike.
func TestEveryCommandNamesTheOptionItRefuses(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	type invocation struct {
		target []string
		schema commandMetadata
	}
	var invocations []invocation
	for _, name := range commandOrder {
		schema := commandSchemas[name]
		if len(schema.Subcommands) == 0 {
			invocations = append(invocations, invocation{[]string{name}, schema})
			continue
		}
		for _, subcommand := range schema.SubcommandOrder {
			invocations = append(invocations, invocation{[]string{name, subcommand}, schema.Subcommands[subcommand]})
		}
	}

	refuses := func(t *testing.T, args []string, option string, jsonMode bool) {
		t.Helper()
		if jsonMode {
			args = append(append([]string(nil), args[:len(args)-1]...), "--json", args[len(args)-1])
		}
		code, stdout, stderr := run(t, repository, args...)
		if code != 2 || stdout != "" {
			t.Errorf("%q = (%d, %q, %q), want exit 2 and no output", args, code, stdout, stderr)
			return
		}
		message := stderr
		if jsonMode {
			assertJSONError(t, stderr, core.CategoryInvocation, "")
			var document errorDocument
			if err := json.Unmarshal([]byte(stderr), &document); err != nil {
				t.Fatalf("decode %q: %v", stderr, err)
			}
			message = document.Error.Message
		} else {
			assertHumanError(t, stderr, "")
		}
		if !strings.Contains(message, option) || strings.Contains(message, "invalid ") {
			t.Errorf("%q error = %q, want a sentence naming %s", args, message, option)
		}
	}

	for _, command := range invocations {
		args := append([]string(nil), command.target...)
		for _, positional := range command.schema.Positionals {
			switch {
			case strings.HasPrefix(positional, "["):
			case positional == "<shell>":
				args = append(args, "bash")
			default:
				args = append(args, "x")
			}
		}
		_, hasJSON := command.schema.optionKind("json")
		for _, jsonMode := range []bool{false, true} {
			if jsonMode && !hasJSON {
				continue
			}
			refuses(t, append(append([]string(nil), args...), "--no-such-option"), `"--no-such-option"`, jsonMode)
			for _, option := range command.schema.Options {
				if option.Kind != stringFlag {
					continue
				}
				refuses(t, append(append([]string(nil), args...), "--"+option.Name), "--"+option.Name+" requires a value", jsonMode)
			}
		}
	}
}

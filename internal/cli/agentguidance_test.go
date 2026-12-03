package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/agentdocs"
	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/skills"
)

// guidanceCommandViolations checks every `workbook ...` invocation in the
// code of a Markdown text against the command schemas: each inline code span
// and each line of a fenced block. An invocation must name a command that
// exists, and a subcommand when its command has them; every --option given in
// the same span or line must be one that command takes, whether written
// --name or -name. `help`, and --help or -h right after `workbook` or after a
// command path the schemas know, are allowed. Prose outside code is not
// checked.
//
// Each violation names the line the code starts on and the invocation.
func guidanceCommandViolations(text string) []string {
	var violations []string
	for _, unit := range guidanceCodeUnits(text) {
		for _, invocation := range guidanceInvocations(unit.code) {
			if reason := guidanceInvocationViolation(invocation); reason != "" {
				violations = append(violations, fmt.Sprintf("line %d: `%s`: %s", unit.line, strings.Join(invocation, " "), reason))
			}
		}
	}
	return violations
}

// guidanceCode is one piece of code in a Markdown text, the line it starts on,
// and whether it is a line of a fenced block rather than an inline span.
type guidanceCode struct {
	line   int
	code   string
	fenced bool
}

// guidanceCodeUnits returns each line of every fenced block and every inline
// code span outside them. A span may run over several lines, as Markdown
// allows within a paragraph; a run of backticks with no closing run before the
// paragraph ends is literal text.
func guidanceCodeUnits(text string) []guidanceCode {
	var units []guidanceCode
	lines := strings.Split(text, "\n")
	var prose strings.Builder
	proseStart := 1
	flush := func() {
		units = append(units, guidanceCodeSpans(prose.String(), proseStart)...)
		prose.Reset()
	}
	fence := ""
	for index, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
				proseStart = index + 2
				continue
			}
			units = append(units, guidanceCode{line: index + 1, code: line, fenced: true})
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			flush()
			marker := trimmed[:1]
			fence = strings.Repeat(marker, len(trimmed)-len(strings.TrimLeft(trimmed, marker)))
			continue
		}
		if prose.Len() == 0 {
			proseStart = index + 1
		}
		prose.WriteString(line)
		prose.WriteString("\n")
	}
	flush()
	return units
}

// guidanceCodeSpans returns the inline code spans of prose that starts on
// line first.
func guidanceCodeSpans(prose string, first int) []guidanceCode {
	var spans []guidanceCode
	for offset := 0; offset < len(prose); {
		if prose[offset] != '`' {
			offset++
			continue
		}
		run := len(prose[offset:]) - len(strings.TrimLeft(prose[offset:], "`"))
		opener := prose[offset : offset+run]
		rest := prose[offset+run:]
		end := -1
		for search := 0; search < len(rest); {
			found := strings.Index(rest[search:], opener)
			if found < 0 {
				break
			}
			found += search
			after := len(rest[found:]) - len(strings.TrimLeft(rest[found:], "`"))
			if after == run {
				end = found
				break
			}
			search = found + after
		}
		if end < 0 || strings.Contains(rest[:end], "\n\n") {
			offset += run
			continue
		}
		spans = append(spans, guidanceCode{
			line: first + strings.Count(prose[:offset], "\n"),
			code: strings.ReplaceAll(rest[:end], "\n", " "),
		})
		offset += run + end + run
	}
	return spans
}

// guidanceInvocations splits code into the `workbook` invocations it holds,
// each the words after `workbook` up to the end of the code, a shell operator,
// a shell comment, or a word that ends in a comma, as prose quoted in code
// does. A command substitution inside an invocation, such as
// `--set notes="$(head -c 4 file)"`, is a value, so its words are left out.
func guidanceInvocations(code string) [][]string {
	var invocations [][]string
	var current []string
	inside := false
	depth := 0
	end := func() {
		if inside {
			invocations = append(invocations, current)
		}
		inside, current = false, nil
	}
	for _, word := range strings.Fields(code) {
		if depth > 0 {
			depth = max(0, depth+strings.Count(word, "$(")-strings.Count(word, ")"))
			continue
		}
		switch {
		case strings.HasPrefix(word, "#"):
			end()
			return invocations
		case guidanceShellOperator(word):
			end()
		case strings.TrimLeft(word, `"'$(`) == "workbook":
			end()
			inside, current = true, []string{}
		case inside:
			current = append(current, word)
			if strings.Contains(word, "$(") {
				depth = max(0, strings.Count(word, "$(")-strings.Count(word, ")"))
			} else if strings.HasSuffix(word, ",") {
				end()
			}
		}
	}
	end()
	return invocations
}

func guidanceShellOperator(word string) bool {
	switch word {
	case "|", "||", "&&", ";", ">", ">>", "<", "2>", "2>&1":
		return true
	}
	return false
}

var guidanceOptionName = regexp.MustCompile(`^(--?)([a-zA-Z][a-zA-Z0-9-]*)`)

// guidanceHelp reports whether word asks for help, as --help and -h do.
func guidanceHelp(word string) bool {
	return word == "--help" || word == "-h"
}

// guidanceInvocationViolation says what is wrong with one invocation, the
// words after `workbook`, or returns "" when nothing is.
func guidanceInvocationViolation(words []string) string {
	if len(words) > 0 && guidanceHelp(words[0]) {
		return ""
	}
	// The command path is the longest run of leading words the schemas know.
	var path []string
	var metadata commandMetadata
	rest := words
	for len(rest) > 0 {
		// A command quoted in a message, as `run "workbook validate" for
		// details` does, carries the punctuation around it.
		word := strings.TrimRight(rest[0], `"'),.:;`)
		if strings.HasPrefix(word, "-") || strings.HasPrefix(word, "<") || strings.HasPrefix(word, "[") {
			break
		}
		next, exists := commandMetadataFor(append(append([]string{}, path...), word))
		if !exists {
			switch {
			case len(path) == 0 && word == "help":
				return ""
			case len(path) == 0:
				return fmt.Sprintf("there is no command %q", word)
			case len(metadata.Subcommands) > 0:
				return fmt.Sprintf("%q has no subcommand %q", strings.Join(path, " "), word)
			}
			break
		}
		path, metadata, rest = append(path, word), next, rest[1:]
		if len(metadata.Subcommands) == 0 {
			break
		}
	}
	if len(path) == 0 {
		for _, word := range rest {
			if match := guidanceOptionName.FindStringSubmatch(word); match != nil && !guidanceHelp(word) {
				return fmt.Sprintf("%s names no command", word)
			}
		}
		return ""
	}
	if len(metadata.Subcommands) > 0 {
		switch {
		case len(rest) > 0 && guidanceHelp(rest[0]):
			return ""
		case len(rest) > 0 && strings.HasPrefix(rest[0], "<"):
			// A placeholder stands for any subcommand, so an option any of
			// them takes may follow it.
			metadata, rest = subcommandUnion(metadata), rest[1:]
		default:
			return fmt.Sprintf("%q needs one of its subcommands: %s", strings.Join(path, " "), strings.Join(metadata.SubcommandOrder, ", "))
		}
	}
	for _, word := range rest {
		match := guidanceOptionName.FindStringSubmatch(word)
		if match == nil || guidanceHelp(word) {
			continue
		}
		if _, exists := metadata.optionKind(match[2]); !exists {
			return fmt.Sprintf("%q takes no %s%s", strings.Join(path, " "), match[1], match[2])
		}
	}
	return ""
}

func TestGuidanceScannerReportsUnbuiltCommands(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"Compare with `workbook relic frobnicate <relic>`.",
		"Read it with `workbook relic show <relic> --made-up`.",
		"Every relic command is `workbook relic`.",
		"List them with `workbook widget list`.",
		"```sh\nworkbook relic show <relic>#<part> --pointer <path> --json\n```",
		"Run `workbook relic update <relic>\n--part <part> --body-file <file> --made-up --json`.",
		"```sh\ngit cat-file -p HEAD | workbook relic create --from-file - --template\n```",
		// Help is allowed only once the command path resolves.
		"Ask with `workbook frobnicate --help`.",
		"Ask with `workbook relic frobnicate -h`.",
		"Ask with `workbook frobnicate show --help`.",
		// A short option is held to the command's options too.
		"Read it with `workbook relic show <relic> -x`.",
		"Read it with `workbook show <id> -Z --json`.",
	} {
		if violations := guidanceCommandViolations(text); len(violations) != 1 {
			t.Errorf("guidanceCommandViolations(%q) = %q, want one violation", text, violations)
		}
	}

	guidelines := agentdocs.RenderGuidelines(core.ProjectConfig{ProjectID: "01KY8964C8TQVBKVACB45DYTNY", Key: "WB"},
		core.Vocabulary{}, core.PriorityVocabulary{}, core.KeySet{}, nil)
	block := relicGuidanceBlock(t, guidelines)
	if len(block) != 4 {
		t.Fatalf("relic guidance block = %q, want four lines", block)
	}
	if violations := guidanceCommandViolations("```sh\n" + strings.Join(block, "\n") + "\n```\n"); len(violations) != 0 {
		t.Errorf("the relic guidance block has violations: %q", violations)
	}
	for _, text := range []string{
		"Use the `workbook` CLI, `workbook help relic` or `workbook relic --help`.",
		"Run `workbook update <id> --status <status> --assign self\n--json` first.",
		"`refs/workbook/relics/` and `.workbook/config.json` are not commands.",
		"Ask with `workbook -h`, `workbook show <id> -h` or `workbook relic <command> --help`.",
		"Set it with `workbook update <id> --due +3d  # then list --overdue`.",
		"Fill it with `workbook relic update <relic> --set notes=\"$(head -c 4 file | tr a b)\" --json`.",
		"The board logs `workbook serve: skipped parked ref <ref>`.",
	} {
		if violations := guidanceCommandViolations(text); len(violations) != 0 {
			t.Errorf("guidanceCommandViolations(%q) = %q, want none", text, violations)
		}
	}
	if got := guidanceCommandViolations("one\n\ntwo `workbook relic frobnicate`"); len(got) != 1 || !strings.HasPrefix(got[0], "line 3: `relic frobnicate`") {
		t.Errorf("violation = %q, want it to name line 3 and the invocation", got)
	}
}

func TestAgentGuidanceUsesOnlyImplementedCommandsAndOptions(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"guidelines": agentdocs.RenderGuidelines(core.ProjectConfig{ProjectID: "01KY8964C8TQVBKVACB45DYTNY", Key: "WB"},
			core.DefaultVocabulary(), core.PriorityVocabulary{}, core.KeySet{}, nil),
		"skill":     skills.SkillMarkdown,
		"reference": agentdocs.RenderReference(),
	} {
		for _, violation := range guidanceCommandViolations(text) {
			t.Errorf("%s: %s", name, violation)
		}
	}
}

// relicGuidanceBlock returns the lines of the fenced block in the guidelines'
// Relics section.
func relicGuidanceBlock(t *testing.T, guidelines string) []string {
	t.Helper()
	start := strings.Index(guidelines, "\n## Relics\n")
	if start < 0 {
		t.Fatalf("guidelines have no Relics section:\n%s", guidelines)
	}
	section := guidelines[start:]
	open := strings.Index(section, "```sh\n")
	if open < 0 {
		t.Fatalf("Relics section has no sh block:\n%s", section)
	}
	block := section[open+len("```sh\n"):]
	return strings.Split(strings.TrimSuffix(block[:strings.Index(block, "```")], "\n"), "\n")
}

// guidanceSamples marshals one value of each result the agent guidance
// describes, every member it names filled in, so a path the guidance names can
// be resolved from the root it starts at. A path resolves only along the
// members the code marshals today: renaming a JSON tag breaks the path.
func guidanceSamples(t *testing.T) map[string]any {
	t.Helper()
	text, version, notText := "one\n", "01M87F0T8ZACFWH3F27EK4CYVH", "AP8="
	relicID := "WB-R-01M87F0SQYHP3HCR4QEN3RTVEX"
	values := map[string]any{
		"show": ResultEnvelope{
			Format: "workbook.result", Version: 1, Command: "show",
			Data: core.TaskDetail{
				Task: core.Task{ID: "WB-01M87F0T8ZACFWH3F27EK4CYVH", TaskData: core.TaskData{
					Title: "Implement compaction", Dependencies: []string{"WB-01M87F0SQYHP3HCR4QEN3RTVEX"},
				}},
				Relics: []core.TaskRelicLink{{Relic: relicID, Part: version, Link: version, Rel: "implemented-by", Retired: true}},
			},
			Conflict: []core.Conflict{{
				TaskID: "WB-01M87F0T8ZACFWH3F27EK4CYVH", Type: core.ConflictDescription,
				Description: &core.DescriptionConflict{Base: "a", Ours: "b", Theirs: "c"},
			}},
			RelicConflict: []core.RelicConflict{{
				RelicID: relicID, Type: core.RelicConflictBody, Part: version,
				Body: &core.RelicBodyConflict{
					Reason: core.RelicMergeOverlap,
					Base:   &core.RelicBodyVersion{Version: version, Bytes: 4, Object: "a", Text: &text},
					Ours:   core.RelicBodyVersion{Version: version, Bytes: 4, Object: "b", Text: &text},
					Theirs: core.RelicBodyVersion{Version: version, Bytes: 4, Object: "c", Text: &text},
				},
				ParkedRef: "refs/workbook/reconciled-relics/" + relicID + "/1",
				Unapplied: []core.RelicUnappliedOperation{{OperationID: version, Operation: "title.set", Commit: "d"}},
			}},
			Sync: &syncReport{Enabled: true, Status: "completed"},
		},
		"relic show": ResultEnvelope{Format: "workbook.result", Version: 1, Command: "relic show", Data: core.RelicDocument{
			Format: core.RelicDocumentFormat, Version: 1,
			Parts: []core.RelicDocumentPart{
				{ID: version, Type: "section", Body: &core.RelicDocumentBody{Version: version, Bytes: 4, Text: &text}},
				{ID: version, Type: "section", Body: &core.RelicDocumentBody{Version: version, Bytes: 2, Base64: &notText}},
			},
			LinkedFrom: []core.RelicIncomingLink{{Relic: relicID, Link: version, Rel: "derived-from"}},
		}},
		"error": ErrorEnvelope{Format: "workbook.error", Version: 1, Error: ErrorBody{Category: core.CategoryValidation, Message: "no"}},
	}
	samples := make(map[string]any, len(values))
	for root, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		samples[root] = decoded
	}
	return samples
}

// guidancePathResolves reports whether path names a member of node. Members
// are separated by dots, and a member written `name[]` is a list some element
// of which holds the rest of the path.
func guidancePathResolves(node any, path string) bool {
	if path == "" {
		return true
	}
	segment, rest, _ := strings.Cut(path, ".")
	name, list := strings.CutSuffix(segment, "[]")
	object, ok := node.(map[string]any)
	if !ok {
		return false
	}
	child, exists := object[name]
	if !exists {
		return false
	}
	if !list {
		return guidancePathResolves(child, rest)
	}
	items, ok := child.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if guidancePathResolves(item, rest) {
			return true
		}
	}
	return false
}

// guidanceJSONMissing returns the first member of example, a JSON example the
// guidance shows, that sample does not have at the same place, or "" when it
// has them all. Values are not compared, only the members that hold them.
func guidanceJSONMissing(example, sample any, at string) string {
	switch typed := example.(type) {
	case map[string]any:
		object, ok := sample.(map[string]any)
		if !ok {
			return at
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value, exists := object[key]
			if !exists {
				return at + "." + key
			}
			if missing := guidanceJSONMissing(typed[key], value, at+"."+key); missing != "" {
				return missing
			}
		}
	case []any:
		items, ok := sample.([]any)
		if !ok || len(items) == 0 {
			return at + "[]"
		}
		for _, item := range typed {
			if missing := guidanceJSONMissing(item, items[0], at+"[]"); missing != "" {
				return missing
			}
		}
	}
	return ""
}

// guidanceMember is one JSON member the agent guidance names: the text that
// names it, and the path it means from one of the guidanceSamples roots.
type guidanceMember struct {
	named string
	root  string
	path  string
}

// Both the guidelines and the skill name these members.
var guidanceSharedMembers = []guidanceMember{
	{"`data.id`", "show", "data.id"},
	{"`data.relics`", "show", "data.relics"},
	{"`data.parts[0].body.text`", "relic show", "data.parts[].body.text"},
	{"`data.parts[0].body.version`", "relic show", "data.parts[].body.version"},
	{"`relicConflict`", "show", "relicConflict"},
	{"an entry of `type` `body`", "show", "relicConflict[].type"},
	{"`body` carries `reason`", "show", "relicConflict[].body.reason"},
	{"`base` (the text the save started from)", "show", "relicConflict[].body.base.text"},
	{"`ours` (the saved text)", "show", "relicConflict[].body.ours.text"},
	{"`theirs` (the text that stands)", "show", "relicConflict[].body.theirs.text"},
	{"`--base` set to its `version`", "show", "relicConflict[].body.theirs.version"},
	{"`parkedRef`", "show", "relicConflict[].parkedRef"},
	{"`unapplied`", "show", "relicConflict[].unapplied"},
	{"`conflict` list", "show", "conflict"},
	{"`base`, `ours` and `theirs`", "show", "conflict[].description.base"},
	{"`base`, `ours` and `theirs`", "show", "conflict[].description.ours"},
	{"`base`, `ours` and `theirs`", "show", "conflict[].description.theirs"},
	{"`sync` member", "show", "sync"},
}

// guidanceDocumentMembers lists, for each document, the members only it names.
var guidanceDocumentMembers = map[string][]guidanceMember{
	"guidelines": {
		{`{"format":"workbook.result","version":1,"command":...,"data":...}`, "show", "format"},
		{`{"format":"workbook.result","version":1,"command":...,"data":...}`, "show", "version"},
		{`{"format":"workbook.result","version":1,"command":...,"data":...}`, "show", "command"},
		{`{"format":"workbook.result","version":1,"command":...,"data":...}`, "show", "data"},
		{"`\"format\":\"workbook.error\"`", "error", "format"},
		{"`error.category`", "error", "error.category"},
		{"`data.parts[0].body.base64`", "relic show", "data.parts[].body.base64"},
		{"the `relic`, the `part` it links from", "show", "data.relics[].relic"},
		{"the `relic`, the `part` it links from", "show", "data.relics[].part"},
		{"and the `rel`", "show", "data.relics[].rel"},
		{"`retired` set to `true`", "show", "data.relics[].retired"},
		{"`data.linkedFrom`", "relic show", "data.linkedFrom"},
		{"a `type` of `description`", "show", "conflict[].type"},
	},
	"skill": {
		{"`data.title`", "show", "data.title"},
		{"`data.dependencies`", "show", "data.dependencies"},
		{"A `null` `data`", "show", "data"},
		{"an entry with no `part`", "show", "data.relics[].part"},
		{"(`base64` when it is not text)", "relic show", "data.parts[].body.base64"},
		{"`status` is `completed`", "show", "sync.status"},
	},
}

var guidanceMemberPath = regexp.MustCompile(`^(data|error)[.\[]`)

// Every JSON member the guidelines and the skill name resolves, from the root
// of the result it belongs to, against what the code marshals: a renamed member
// breaks its path. Every `data.` or `error.` path either document names, and
// every JSON example it shows, is held to the same rule.
func TestAgentGuidanceNamesRealJSONMembers(t *testing.T) {
	t.Parallel()
	samples := guidanceSamples(t)
	documents := map[string]string{
		"guidelines": agentdocs.RenderGuidelines(core.ProjectConfig{ProjectID: "01KY8964C8TQVBKVACB45DYTNY", Key: "WB"},
			core.DefaultVocabulary(), core.PriorityVocabulary{}, core.KeySet{}, nil),
		"skill": skills.SkillMarkdown,
	}
	relicConflict := samples["show"].(map[string]any)["relicConflict"].([]any)[0]
	for name, document := range documents {
		collapsed := strings.Join(strings.Fields(document), " ")
		members := append(append([]guidanceMember{}, guidanceSharedMembers...), guidanceDocumentMembers[name]...)
		named := map[string]bool{}
		for _, member := range members {
			named[member.named] = true
			if !strings.Contains(collapsed, member.named) {
				t.Errorf("%s does not say %q", name, member.named)
			}
			if !guidancePathResolves(samples[member.root], member.path) {
				t.Errorf("%s names %q, but the %s result has no member %s", name, member.named, member.root, member.path)
			}
		}
		for _, unit := range guidanceCodeUnits(document) {
			if guidanceMemberPath.MatchString(unit.code) && !named["`"+unit.code+"`"] {
				t.Errorf("%s line %d names %q, which this test does not resolve", name, unit.line, unit.code)
			}
		}
		examples := 0
		for _, block := range strings.Split(document, "```json\n")[1:] {
			block = block[:strings.Index(block, "```")]
			var example any
			if err := json.Unmarshal([]byte(block), &example); err != nil {
				t.Errorf("%s has a JSON example that does not parse: %v\n%s", name, err, block)
				continue
			}
			examples++
			if missing := guidanceJSONMissing(example, relicConflict, "relicConflict[]"); missing != "" {
				t.Errorf("%s shows a relicConflict entry with %s, which the code does not marshal", name, missing)
			}
		}
		if examples == 0 {
			t.Errorf("%s shows no relicConflict entry", name)
		}
	}
}

// The guidelines' own command block, run in order with its placeholders filled
// in, finds the relic linked to a task, reads one part, and saves an edit to
// it; the same save from the version it replaced is then refused.
func TestGuidelinesRelicWorkflowRunsAsWritten(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	task := cliCreateTask(t, repository, "Implement compaction")
	relicID := mustCreateRelic(t, repository, "Archive plan", "--type", "paper").Relic.ID
	one := filepath.Join(t.TempDir(), "one.md")
	if err := os.WriteFile(one, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	added := mustUpdateRelic(t, repository, relicID, "--add-part", "--part-type", "section", "--body-file", one)
	partID := added.Parts[0].ID
	mustUpdateRelic(t, repository, relicID, "--link", task.ID, "--from", partID, "--rel", "implemented-by")
	two := filepath.Join(t.TempDir(), "two.md")
	if err := os.WriteFile(two, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	guidelines := agentdocs.RenderGuidelines(core.ProjectConfig{ProjectID: "01KY8964C8TQVBKVACB45DYTNY", Key: "WB"},
		core.Vocabulary{}, core.PriorityVocabulary{}, core.KeySet{}, nil)
	block := relicGuidanceBlock(t, guidelines)
	if len(block) != 4 {
		t.Fatalf("relic guidance block = %q, want four lines", block)
	}
	values := map[string]string{"<task>": task.ID, "<relic>": relicID, "<part>": partID, "<file>": two}
	command := func(line string) []string {
		words := strings.Fields(line)
		if words[0] != "workbook" {
			t.Fatalf("guidance line %q does not start with workbook", line)
		}
		args := make([]string, 0, len(words)-1)
		for _, word := range words[1:] {
			for placeholder, value := range values {
				word = strings.ReplaceAll(word, placeholder, value)
			}
			if strings.Contains(word, "<") {
				t.Fatalf("guidance line %q has a placeholder left in %q", line, word)
			}
			args = append(args, word)
		}
		return args
	}
	mustSucceed := func(line string) resultDocument {
		t.Helper()
		args := command(line)
		code, stdout, stderr := run(t, repository, args...)
		if code != 0 {
			t.Fatalf("%v = (%d, %q, %q)", args, code, stdout, stderr)
		}
		return assertJSONResult(t, stdout, strings.Join(args[:guidanceCommandWords(args)], " "))
	}
	readPart := func() core.RelicDocumentBody {
		t.Helper()
		var shown core.RelicDocument
		if err := json.Unmarshal(mustSucceed(block[2]).Data, &shown); err != nil {
			t.Fatal(err)
		}
		if len(shown.Parts) != 1 || shown.Parts[0].Body == nil || shown.Parts[0].Body.Text == nil {
			t.Fatalf("relic show part = %s", mustJSON(t, shown))
		}
		return *shown.Parts[0].Body
	}

	var detail core.TaskDetail
	if err := json.Unmarshal(mustSucceed(block[0]).Data, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Relics) != 1 || detail.Relics[0].Relic != relicID || detail.Relics[0].Part != partID || detail.Relics[0].Rel != "implemented-by" {
		t.Fatalf("show data.relics = %s, want the link from %s#%s", mustJSON(t, detail.Relics), relicID, partID)
	}
	var listed []core.RelicSummary
	if err := json.Unmarshal(mustSucceed(block[1]).Data, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != relicID {
		t.Fatalf("relic list --linked-to = %s, want %s", mustJSON(t, listed), relicID)
	}
	first := readPart()
	if *first.Text != "one\n" {
		t.Fatalf("body = %q, want %q", *first.Text, "one\n")
	}
	values["<version>"] = first.Version
	mustSucceed(block[3])
	second := readPart()
	if *second.Text != "two\n" || second.Version == first.Version {
		t.Fatalf("body after the save = %q at %s, want %q at a new version", *second.Text, second.Version, "two\n")
	}

	// The identical save again starts from the version it replaced. Both
	// saves made the same change, so it merges to the text that stands and
	// records nothing: a retried save is safe.
	var again struct {
		Changed bool `json:"changed"`
	}
	if err := json.Unmarshal(mustSucceed(block[3]).Data, &again); err != nil {
		t.Fatal(err)
	}
	if again.Changed {
		t.Fatalf("%v again reported a change, want none", command(block[3]))
	}
	if body := readPart(); *body.Text != "two\n" || body.Version != second.Version {
		t.Fatalf("body after the repeated save = %q at %s, want %q still at %s", *body.Text, body.Version, "two\n", second.Version)
	}
}

// guidanceCommandWords counts the leading words of args that name the command,
// as the result envelope's command member spells it.
func guidanceCommandWords(args []string) int {
	if args[0] == "relic" {
		return 2
	}
	return 1
}

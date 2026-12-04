package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

// relicSubcommands lists the verbs, for the error a bare `workbook relic`
// produces. It is derived from the help schema so a verb cannot be added
// without the refusal learning about it.
func relicSubcommands() []string {
	return commandSchemas["relic"].SubcommandOrder
}

func relicCommandList() string {
	return "the subcommands are " + strings.Join(relicSubcommands(), ", ")
}

func runRelic(ctx context.Context, args []string, cwd string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || !isRequiredFirstArgument(args[0]) {
		return core.Errorf(core.CategoryInvocation, "relic takes a subcommand; %s", relicCommandList())
	}
	subcommand, args := args[0], args[1:]
	switch subcommand {
	case "create":
		return runRelicCreate(ctx, args, cwd, stdin, stdout, stderr)
	case "list":
		return runRelicList(ctx, args, cwd, stdout, stderr)
	case "show":
		return runRelicShow(ctx, args, cwd, stdout, stderr)
	case "diff":
		return runRelicDiff(ctx, args, cwd, stdout, stderr)
	case "update":
		return runRelicUpdate(ctx, args, cwd, stdout, stderr)
	case "migrate":
		return runRelicMigrate(ctx, args, cwd, stdout, stderr)
	case "delete":
		return runRelicSetMark(ctx, "delete", args, cwd, stdout, stderr)
	case "restore":
		return runRelicSetMark(ctx, "restore", args, cwd, stdout, stderr)
	case "retire":
		return runRelicSetMark(ctx, "retire", args, cwd, stdout, stderr)
	case "unretire":
		return runRelicSetMark(ctx, "unretire", args, cwd, stdout, stderr)
	case "export":
		return runRelicExport(ctx, args, cwd, stdout, stderr)
	default:
		return core.Errorf(core.CategoryInvocation, "unknown relic command %q; %s", subcommand, relicCommandList())
	}
}

// openRelicServiceFor opens the repository and a relic service whose Reader is
// that repository, and returns the repository too, for a caller that puts
// another reader in front of it.
func openRelicServiceFor(ctx context.Context, cwd string, stderr io.Writer, withActor bool) (core.RelicService, *gitstore.Repository, error) {
	repository, config, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return core.RelicService{}, nil, err
	}
	var actor string
	if withActor {
		actor, err = repository.Actor(ctx)
		if err != nil {
			return core.RelicService{}, nil, err
		}
	}
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return core.RelicService{}, nil, err
	}
	return newRelicService(repository, config, state.Keys, state.Schemas, actor), repository, nil
}

func runRelicCreate(ctx context.Context, args []string, cwd string, stdin io.Reader, stdout, stderr io.Writer) error {
	title, titleGiven := "", false
	if len(args) > 0 && isRequiredFirstArgument(args[0]) {
		title, titleGiven, args = args[0], true, args[1:]
	}
	flags := newFlagSet("relic", "create")
	relicType := flags.String("type", "", "relic type, such as spec or plan")
	var properties []relicPropertyOption
	flags.Var(relicPropertyFlag{"set", &properties}, "set", "set a property to text")
	flags.Var(relicPropertyFlag{"set-json", &properties}, "set-json", "set a property to a JSON value")
	fromFile := flags.String("from-file", "", "create from a whole relic in one JSON document (- reads standard input)")
	noSync := flags.Bool("no-sync", false, "skip synchronizing refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	typed := map[string]bool{}
	flags.Visit(func(visited *flag.Flag) { typed[visited.Name] = true })
	typeGiven := typed["type"]

	var input core.RelicCreateInput
	if typed["from-file"] {
		if len(properties) > 0 {
			return core.Errorf(core.CategoryInvocation,
				"relic create --from-file takes its properties from the document; leave out --set and --set-json")
		}
		document, err := readRelicDocument(*fromFile, stdin)
		if err != nil {
			return err
		}
		input, err = core.RelicCreateInputFromDocument(document)
		if err != nil {
			return err
		}
		// Without this the refusal is the type rule's, about a type "" that
		// nobody gave.
		if input.Type == "" && !typeGiven {
			return core.Errorf(core.CategoryValidation,
				"the relic document has no type; add a \"type\" member to it, or pass --type <type>, such as spec or plan")
		}
	} else {
		if !titleGiven {
			return core.Errorf(core.CategoryInvocation,
				"relic create needs a title and --type, or --from-file <file>")
		}
		if !typeGiven {
			return core.Errorf(core.CategoryInvocation,
				"relic create needs --type <type>, such as spec or plan, or --from-file <file>")
		}
		values, err := relicCreateProperties(properties)
		if err != nil {
			return err
		}
		input.Properties = values
	}
	if titleGiven {
		input.Title = title
	}
	if typeGiven {
		input.Type = *relicType
	}

	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutateRelic(ctx, "", func(ctx context.Context, service core.RelicService) (core.RelicMutationResult, error) {
		return service.Create(ctx, input)
	})
	return writeRelicMutationOutcome(stdout, stderr, "relic create", session, result, err, *jsonMode)
}

// relicPropertyOption is one --set or --set-json as typed.
type relicPropertyOption struct{ option, typed string }

// relicPropertyFlag collects --set and --set-json into one list, which keeps
// the order they were given in. What each holds is judged after the whole
// command line has been read.
type relicPropertyFlag struct {
	option string
	given  *[]relicPropertyOption
}

func (f relicPropertyFlag) String() string { return "" }

func (f relicPropertyFlag) Set(typed string) error {
	*f.given = append(*f.given, relicPropertyOption{f.option, typed})
	return nil
}

// relicCreateProperties turns relic create's --set and --set-json into the
// properties of the new relic, split and encoded as relic update does it. A
// property named twice is refused as relic update refuses it, and before any
// value on the command line is judged.
func relicCreateProperties(options []relicPropertyOption) (map[string]json.RawMessage, error) {
	if len(options) == 0 {
		return nil, nil
	}
	names, texts := make([]string, len(options)), make([]string, len(options))
	seen := make(map[string]bool, len(options))
	for index, option := range options {
		name, text, err := splitRelicNameValue("relic create", option.option, option.typed)
		if err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, core.Errorf(core.CategoryValidation,
				"relic create sets property %s twice; name a property once", relicUpdateTyped(name))
		}
		names[index], texts[index], seen[name] = name, text, true
	}
	properties := make(map[string]json.RawMessage, len(options))
	for index, option := range options {
		value, err := relicUpdateStoredValue(option.option, names[index], texts[index])
		if err != nil {
			return nil, err
		}
		properties[names[index]] = value
	}
	return properties, nil
}

// maxRelicDocumentBytes is the largest workbook.relic document relic create
// --from-file reads, counted without the white space between values: the
// bytes json.Compact would keep. It is an input limit, not part of the stored
// format. It holds the export of a relic of ordinary text at the stored limits
// with room to spare:
//
//	16 MiB of live bodies, which a document may carry as base64  22.4 MiB
//	2,000 live parts with 16 KiB of fields each                 31.3 MiB
//	64 KiB of properties                                         0.1 MiB
//
// which is under 54 MiB before the document's own punctuation and its links.
// The export's indentation is not counted. Stored values are measured with
// their escapes, so the fields and properties cannot grow on the way out. A
// text body can: it is a JSON string, where relic export writes '<', '>' and
// '&' as themselves (see writeRelicExport) but a quote, a backslash, a tab or
// a line break takes two bytes, every other control character six, and U+2028
// or U+2029 six for its three. A relic whose bodies are mostly such
// characters, or one over a total after two clones merged, can export to a
// document over this limit, which --from-file then refuses with exit 5 like
// any other.
const maxRelicDocumentBytes = 64 * 1024 * 1024

// maxRelicDocumentRawBytes is the most --from-file reads with the white space
// counted, 2 GiB, so input that never ends is refused even when it is only
// white space, which would never fill maxRelicDocumentBytes. Memory is held to
// maxRelicDocumentBytes whatever this is; it bounds only the time spent
// reading. It is a fixed multiple of maxRelicDocumentBytes chosen to hold the
// export of every relic within the stored limits. relic export indents by two
// spaces, so a line of it is at most 72 spaces deep: four levels of document
// above a field or property value, and 32 inside it. The leanest lines it
// writes are a list of one-item lists, such as [[1],[1]], nested near that
// depth, where the four bytes "[1]," take three lines and about 55 times their
// size. Only fields and properties nest, and they hold at most 31.4 MiB of a
// document, so such an export is under 1.8 GiB; bodies and the rest of the
// document add little indentation.
const maxRelicDocumentRawBytes = 32 * maxRelicDocumentBytes

// readRelicDocument reads and decodes the workbook.relic document at path, or
// on standard input for "-", through readCompactRelicDocument, so input that
// never ends is refused after a bounded read.
func readRelicDocument(path string, stdin io.Reader) (core.RelicDocument, error) {
	source, reader := "standard input", stdin
	if path != "-" {
		source = singleLine(path)
		file, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			return core.RelicDocument{}, core.Wrap(core.CategoryNotFound, "cannot read "+source, err)
		}
		if err != nil {
			return core.RelicDocument{}, core.Wrap(core.CategoryOperational, "cannot read "+source, err)
		}
		defer file.Close()
		reader = file
	}
	content, size, err := readCompactRelicDocument(reader, maxRelicDocumentBytes, maxRelicDocumentRawBytes)
	if err != nil {
		if path == "-" {
			return core.RelicDocument{}, core.Wrap(core.CategoryOperational, "cannot read the relic document from standard input", err)
		}
		return core.RelicDocument{}, core.Wrap(core.CategoryOperational, "cannot read "+source, err)
	}
	switch size {
	case relicDocumentOverLimit:
		return core.RelicDocument{}, core.Errorf(core.CategoryValidation,
			"the relic document from %s is more than %d bytes; the limit is %d bytes, counted without the white space between values",
			source, maxRelicDocumentBytes, maxRelicDocumentBytes)
	case relicDocumentOverRawLimit:
		return core.RelicDocument{}, core.Errorf(core.CategoryValidation,
			"the relic document from %s is more than %d bytes with its white space; the limit is %d bytes with white space between values and %d bytes without it",
			source, int64(maxRelicDocumentRawBytes), int64(maxRelicDocumentRawBytes), maxRelicDocumentBytes)
	}
	return core.DecodeRelicDocument(content)
}

// relicDocumentSize is what readCompactRelicDocument found of a document's
// size.
type relicDocumentSize int

const (
	relicDocumentFits relicDocumentSize = iota
	// relicDocumentOverLimit is more than the limit of bytes kept.
	relicDocumentOverLimit
	// relicDocumentOverRawLimit is more than the limit of bytes read.
	relicDocumentOverRawLimit
)

// readCompactRelicDocument reads a JSON document and keeps it without the
// white space between values: a space, tab, line feed or carriage return
// outside a string. Every byte of a string is kept, and a backslash's next
// byte is never taken for a closing quote. It reads at most one byte more
// than limit kept, or one byte more than rawLimit read, which is enough to know
// a document is too large, and returns what it kept so far with the size it
// found. Memory is held to limit however much white space the input holds.
//
// It does not check the document. Input that is not JSON stays as invalid as
// it was, so the checks after it refuse it in the same words: white space
// between two bytes that could run together into one token, as in "[1 2]" or
// "tru e", is kept as one space. The checks report a place in the document
// by its path, never by a byte offset or a line, so the white space they no
// longer see does not change what they say.
func readCompactRelicDocument(reader io.Reader, limit, rawLimit int64) ([]byte, relicDocumentSize, error) {
	var content []byte
	input := io.LimitReader(reader, rawLimit+1)
	buffer := make([]byte, 64*1024)
	var read int64
	// gap is white space seen since the last byte kept, and word that the
	// last byte kept outside a string could run on into the next one.
	inString, escaped, gap, word := false, false, false, false
	for {
		count, err := input.Read(buffer)
		read += int64(count)
		for _, b := range buffer[:count] {
			switch {
			case inString:
				if escaped {
					escaped = false
				} else if b == '\\' {
					escaped = true
				} else if b == '"' {
					inString = false
				}
			case b == ' ' || b == '\t' || b == '\n' || b == '\r':
				gap = true
				continue
			case b == '"':
				inString, word = true, false
			case b == '{' || b == '}' || b == '[' || b == ']' || b == ',' || b == ':':
				word = false
			default:
				if word && gap {
					if content = append(content, ' '); int64(len(content)) > limit {
						return content, relicDocumentOverLimit, nil
					}
				}
				word = true
			}
			gap = false
			content = append(content, b)
			if int64(len(content)) > limit {
				return content, relicDocumentOverLimit, nil
			}
		}
		if read > rawLimit {
			return content, relicDocumentOverRawLimit, nil
		}
		if err == io.EOF {
			return content, relicDocumentFits, nil
		}
		if err != nil {
			return nil, relicDocumentFits, err
		}
	}
}

func runRelicList(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("relic", "list")
	relicType := flags.String("type", "", "show only relics of this type")
	all := flags.Bool("all", false, "include retired and deleted relics, each marked")
	retired := flags.Bool("retired", false, "include retired relics, each marked retired")
	linkedTo := flags.String("linked-to", "", "show only relics that link to this task, relic or part")
	behind := flags.Bool("behind", false, "show only relics behind their type's newest schema version")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	service, release, err := openRelicReadService(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	defer release()
	filter := core.RelicListFilter{
		Type: *relicType, IncludeDeleted: *all, IncludeRetired: *retired || *all, Behind: *behind,
	}
	if flagGiven(flags, "linked-to") {
		return runRelicListLinkedTo(ctx, service, *linkedTo, filter, *jsonMode, stdout, stderr)
	}
	summaries, unread, err := service.ListReadable(ctx, filter)
	if err != nil {
		return err
	}
	var newer []string
	for _, summary := range summaries {
		if summary.NewerWriter {
			newer = append(newer, summary.ID)
		}
	}
	warnings := append(newerWriterRelicWarnings(newer), unreadRelicWarnings(unread)...)
	if *jsonMode {
		writeResultWithWarnings(stdout, "relic list", summaries, warnings)
		return nil
	}
	writeRelicList(stdout, summaries, false)
	writeWarnings(stderr, warnings)
	return nil
}

func runRelicShow(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	values, args, err := requiredArguments("relic show", []string{"<relic>[#<part>]"}, args)
	if err != nil {
		return err
	}
	flags := newFlagSet("relic", "show")
	bodies := flags.Bool("body", false, "include body text")
	removed := flags.Bool("removed", false, "include removed parts")
	history := flags.Bool("history", false, "list this relic's changes, or one part's")
	limit := flags.String("limit", "", "show this many recent changes")
	all := flags.Bool("all", false, "show every change")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	address := values[0]
	window, err := relicHistoryRequest(flags, *history, *bodies, *removed, *all, *limit)
	if err != nil {
		return err
	}
	if *history {
		return runRelicHistory(ctx, address, cwd, window, *jsonMode, stdout, stderr)
	}
	service, release, err := openRelicReadService(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	defer release()
	document, err := service.Show(ctx, address, core.RelicShowOptions{Bodies: *bodies, Removed: *removed})
	if err != nil {
		return err
	}
	var warnings []core.Warning
	if document.NewerWriter {
		warnings = append(warnings, newerWriterRelicWarnings([]string{document.ID})...)
	}
	for _, warning := range document.Warnings {
		warnings = append(warnings, core.Warning{Code: warning.Code, Message: singleLine(warning.Message)})
	}
	if *jsonMode {
		writeResultWithWarnings(stdout, "relic show", document, warnings)
		return nil
	}
	defer writeWarnings(stderr, warnings)
	if _, _, addressesPart, _ := core.ParsePartAddress(address); addressesPart && *bodies {
		return writeRelicPartBody(stdout, document, writerIsTerminal(stdout))
	}
	writeRelicDocument(stdout, document, *bodies)
	return nil
}

// writeRelicPartBody writes the one part's body, and nothing else.
//
// Into a file or a pipe it writes the body exactly as stored, which is what a
// redirect needs. On a terminal it writes what the whole relic's view writes
// of the same body: each line through singleLine, so nothing the body holds
// can move the cursor, color the screen or retitle the window. A body is
// written by whoever can change the relic, and this is the command a person
// is told to run to read one. A body that is not UTF-8 text is not written to
// a terminal at all.
func writeRelicPartBody(stdout io.Writer, document core.RelicDocument, terminal bool) error {
	part := document.Parts[0]
	if part.Dropped != nil {
		return core.Errorf(core.CategoryNotFound, "%s", core.RelicStubMessage(document.ID, part.ID, *part.Dropped))
	}
	if part.Body == nil {
		return core.Errorf(core.CategoryNotFound, "part %s has no body", part.ID)
	}
	var content []byte
	switch {
	case part.Body.Text != nil:
		content = []byte(*part.Body.Text)
	case part.Body.Base64 != nil:
		decoded, err := base64.StdEncoding.DecodeString(*part.Body.Base64)
		if err != nil {
			return core.Wrap(core.CategoryCorruptData, "the body of part "+part.ID+" cannot be decoded", err)
		}
		content = decoded
	}
	if !terminal {
		_, err := stdout.Write(content)
		return err
	}
	if part.Body.Text == nil {
		_, err := fmt.Fprintf(stdout, "The body of part %s is not text (%d bytes), so it is not shown on a terminal; send the output to a file or a pipe to write its bytes.\n",
			part.ID, len(content))
		return err
	}
	if len(content) == 0 {
		return nil
	}
	shown := core.DisplayText(string(content))
	if !strings.HasSuffix(shown, "\n") {
		shown += "\n"
	}
	_, err := io.WriteString(stdout, shown)
	return err
}

// runRelicSetMark is delete, restore, retire and unretire, which set one of a
// relic's two marks or take it off.
func runRelicSetMark(ctx context.Context, verb string, args []string, cwd string, stdout, stderr io.Writer) error {
	command := "relic " + verb
	values, args, err := requiredArguments(command, []string{"<relic>"}, args)
	if err != nil {
		return err
	}
	flags := newFlagSet("relic", verb)
	noSync := flags.Bool("no-sync", false, "skip synchronizing refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutateRelic(ctx, values[0], func(ctx context.Context, service core.RelicService) (core.RelicMutationResult, error) {
		change := map[string]func(context.Context, string) (core.RelicMutationResult, error){
			"delete": service.Delete, "restore": service.Restore,
			"retire": service.Retire, "unretire": service.Unretire,
		}[verb]
		return change(ctx, values[0])
	})
	return writeRelicMutationOutcome(stdout, stderr, command, session, result, err, *jsonMode)
}

func runRelicMigrate(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	values, args, err := requiredArguments("relic migrate", []string{"<relic>"}, args)
	if err != nil {
		return err
	}
	flags := newFlagSet("relic", "migrate")
	target := flags.String("to", "", "the schema version to move to: N, <type>, <type>@N or a built-in schema's name")
	noSync := flags.Bool("no-sync", false, "skip synchronizing refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if !flagGiven(flags, "to") {
		return core.Errorf(core.CategoryInvocation,
			"relic migrate needs --to <target>: N for version N of the relic's type, <type> for that type's newest version, <type>@N, or a built-in schema's name")
	}
	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutateRelic(ctx, values[0], func(ctx context.Context, service core.RelicService) (core.RelicMutationResult, error) {
		return service.Migrate(ctx, values[0], *target)
	})
	return writeRelicMutationOutcome(stdout, stderr, "relic migrate", session, result, err, *jsonMode)
}

func runRelicExport(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	values, args, err := requiredArguments("relic export", []string{"<relic>"}, args)
	if err != nil {
		return err
	}
	flags := newFlagSet("relic", "export")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	service, release, err := openRelicReadService(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	defer release()
	document, err := service.Export(ctx, values[0])
	if err != nil {
		return err
	}
	if *jsonMode {
		writeResult(stdout, "relic export", document)
		return nil
	}
	return writeRelicExport(stdout, document)
}

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dgoings/workbook/internal/core"
)

// relicUpdateRequest is what a relic update command line asks for.
type relicUpdateRequest struct {
	Relic string
	Edits []core.RelicEdit
	JSON  bool
	// NoSync is --no-sync: the command records its change here and neither
	// fetches nor publishes.
	NoSync bool
	// PartRelics holds the relic side of each part option given as
	// <relic>#<part>. Either side may be a prefix, so only a look at the
	// repository can say whether one names the relic being changed; the
	// command checks.
	PartRelics []relicUpdatePartRelic
}

// relicUpdatePartRelic is the relic side of a part address, with the option
// it was given to, for a refusal that names both.
type relicUpdatePartRelic struct {
	Option string
	Relic  string
}

// relicUpdateGroup is one option that starts a group: the edit the group
// becomes and the part options that may follow it. Every other option with a
// value belongs to the relic and may appear anywhere.
type relicUpdateGroup struct {
	option string
	kind   core.RelicEditKind
	takes  []string
}

// relicUpdateGroupList holds every group option, in the order help lists them.
// relicUpdateGroups and relicUpdateGroupOrder are built from it.
var relicUpdateGroupList = []relicUpdateGroup{
	{"add-part", core.RelicEditAddPart, []string{"part-type", "field", "field-json", "body-file", "body-format", "before", "after"}},
	{"part", core.RelicEditPart, []string{"field", "field-json", "clear-field", "body-file", "body-format", "base"}},
	{"move-part", core.RelicEditMovePart, []string{"before", "after"}},
	{"remove-part", core.RelicEditRemovePart, nil},
	{"restore-part", core.RelicEditRestorePart, nil},
	{"link", core.RelicEditAddLink, []string{"from", "rel", "pointer"}},
	{"unlink", core.RelicEditRemoveLink, nil},
}

// relicUpdateGroups finds a group by the option that starts it.
var relicUpdateGroups = func() map[string]relicUpdateGroup {
	groups := make(map[string]relicUpdateGroup, len(relicUpdateGroupList))
	for _, group := range relicUpdateGroupList {
		groups[group.option] = group
	}
	return groups
}()

// relicUpdateGroupOrder lists the group options in the order help does, for
// a message that names the ones a part option may follow.
var relicUpdateGroupOrder = func() []string {
	order := make([]string, 0, len(relicUpdateGroupList))
	for _, group := range relicUpdateGroupList {
		order = append(order, group.option)
	}
	return order
}()

// relicUpdateGroupSubject is what the group an option belongs to is about, "part"
// or "link", for a refusal that says so.
func relicUpdateGroupSubject(option string) string {
	if option == "link" || slices.Contains(relicUpdateGroups["link"].takes, option) {
		return "link"
	}
	return "part"
}

// relicUpdateEchoLimit is the longest thing typed that a refusal repeats. It
// is also longer than any ID: the longest thing that names a relic, a part or
// a body version is a part address, a relic ID and a part ID around a '#'.
const relicUpdateEchoLimit = 100

// relicBodyFilePathLimit is the longest --body-file path that is looked at.
// No system this runs on opens a longer one.
const relicBodyFilePathLimit = 4096

// relicUpdateChange is one change as it was typed, before any value in it is
// judged or any file read: an option of the relic, or the option that starts
// a group together with the part options given after it.
type relicUpdateChange struct {
	option string // title, set, set-json, clear, or the option that starts a group
	name   string // the property, or the part the group is about
	value  string // the title, or the property's value as typed
	// fields holds a group's --field, --field-json and --clear-field options
	// in the order given. once holds its other options, each of which a group
	// takes one of.
	fields []relicUpdateField
	once   map[string]string
}

type relicUpdateField struct{ option, name, value string }

// parseRelicUpdateArgs keeps the order of the arguments, which flag.FlagSet
// does not: --add-part, --part, --move-part, --remove-part and --restore-part
// each start a group that the part options after it belong to, and every
// change becomes one edit, in the order given.
//
// A command line that is put together wrongly is refused as an invocation
// error before any value on it is judged and before readFile is called, so
// exit 2 always means nothing was looked at.
func parseRelicUpdateArgs(args []string, readFile func(string) ([]byte, error)) (relicUpdateRequest, error) {
	values, args, err := requiredArguments("relic update", []string{"<relic>"}, args)
	if err != nil {
		return relicUpdateRequest{}, err
	}
	changes, jsonMode, noSync, err := splitRelicUpdateArgs(args)
	if err != nil {
		return relicUpdateRequest{}, err
	}
	if len(changes) == 0 {
		return relicUpdateRequest{}, core.Errorf(core.CategoryInvocation, "relic update needs at least one change")
	}
	for _, change := range changes {
		if err := change.check(); err != nil {
			return relicUpdateRequest{}, err
		}
	}

	request := relicUpdateRequest{Relic: values[0], JSON: jsonMode, NoSync: noSync}
	if err := checkRelicUpdateID("<relic>", request.Relic); err != nil {
		return relicUpdateRequest{}, err
	}
	for _, change := range changes {
		edit, partRelics, err := change.edit(readFile)
		if err != nil {
			return relicUpdateRequest{}, err
		}
		request.Edits = append(request.Edits, edit)
		request.PartRelics = append(request.PartRelics, partRelics...)
	}
	return request, nil
}

// splitRelicUpdateArgs walks the arguments after the relic once, sorting each
// option into the change it belongs to. The schema says which options take a
// value; one that does takes the next argument whatever it looks like, as the
// flag package has it, unless that argument is an option relic update has.
func splitRelicUpdateArgs(args []string) (changes []relicUpdateChange, jsonMode, noSync bool, err error) {
	schema, exists := commandMetadataFor([]string{"relic", "update"})
	if !exists {
		panic("missing flag schema for relic update")
	}
	group := -1 // the index in changes of the group the part options now belong to
	titled := false
	for index := 0; index < len(args); index++ {
		name, value, hasValue, isFlag := splitFlag(args[index])
		if !isFlag {
			// A bare -- ends the options, and relic update takes nothing after them.
			if args[index] == "--" && index == len(args)-1 {
				break
			}
			return nil, false, false, core.Errorf(core.CategoryInvocation, "relic update accepts no additional positional arguments")
		}
		kind, known := schema.optionKind(name)
		if !known {
			return nil, false, false, core.Errorf(core.CategoryInvocation, "relic update has no option %s", relicUpdateTyped("--"+name))
		}

		if kind == boolFlag {
			if name == "json" || name == "no-sync" {
				set := true
				if hasValue {
					if set, err = strconv.ParseBool(value); err != nil {
						return nil, false, false, core.Errorf(core.CategoryInvocation, "relic update --%s=<value> takes true or false", name)
					}
				}
				if name == "json" {
					jsonMode = set
				} else {
					noSync = set
				}
				continue
			}
			// --add-part. A value on it is most likely the type, put where
			// none goes.
			if hasValue {
				return nil, false, false, core.Errorf(core.CategoryInvocation,
					"relic update --add-part takes no value; give the part's type with --part-type <type>")
			}
			changes = append(changes, relicUpdateChange{option: name})
			group = len(changes) - 1
			continue
		}

		if !hasValue {
			// An option relic update knows is never taken as a value: in
			// `--from --no-sync` the part was left out, and taking --no-sync
			// for it would report a part that does not exist.
			if index+1 >= len(args) || isRelicUpdateOption(schema, args[index+1]) {
				return nil, false, false, core.Errorf(core.CategoryInvocation, "relic update --%s requires a value", name)
			}
			index++
			value = args[index]
		}
		switch name {
		case "title":
			if titled {
				return nil, false, false, core.Errorf(core.CategoryInvocation, "relic update accepts --title once")
			}
			titled = true
			changes = append(changes, relicUpdateChange{option: name, value: value})
		case "set", "set-json":
			property, text, err := splitRelicNameValue("relic update", name, value)
			if err != nil {
				return nil, false, false, err
			}
			changes = append(changes, relicUpdateChange{option: name, name: property, value: text})
		case "clear":
			changes = append(changes, relicUpdateChange{option: name, name: value})
		default:
			if _, starts := relicUpdateGroups[name]; starts {
				changes = append(changes, relicUpdateChange{option: name, name: value})
				group = len(changes) - 1
				continue
			}
			if group < 0 {
				return nil, false, false, core.Errorf(core.CategoryInvocation,
					"relic update --%s applies to one %s; give it after %s", name, relicUpdateGroupSubject(name), relicUpdateGroupsTaking(name))
			}
			if err := changes[group].add(name, value); err != nil {
				return nil, false, false, err
			}
		}
	}
	return changes, jsonMode, noSync, nil
}

// isRelicUpdateOption reports whether argument is an option relic update
// has, with or without a value after an '='.
func isRelicUpdateOption(schema commandMetadata, argument string) bool {
	name, _, _, isFlag := splitFlag(argument)
	if !isFlag {
		return false
	}
	_, known := schema.optionKind(name)
	return known
}

// relicUpdateGroupsTaking names the group options a part option may follow,
// as "--add-part or --part".
func relicUpdateGroupsTaking(option string) string {
	var groups []string
	for _, group := range relicUpdateGroupOrder {
		if slices.Contains(relicUpdateGroups[group].takes, option) {
			groups = append(groups, "--"+group)
		}
	}
	return strings.Join(groups, " or ")
}

// splitRelicNameValue splits what --set, --set-json, --field and --field-json
// take at its first '=', so a value may hold more of them. command is the one
// the option was given to, for the refusal.
func splitRelicNameValue(command, option, typed string) (name, value string, err error) {
	name, value, found := strings.Cut(typed, "=")
	if !found {
		form := "<name>=<value>"
		if strings.HasSuffix(option, "-json") {
			form = "<name>=<json>"
		}
		return "", "", core.Errorf(core.CategoryInvocation, "%s --%s takes %s", command, option, form)
	}
	return name, value, nil
}

// add gives a group one of the part options typed after it.
func (change *relicUpdateChange) add(option, value string) error {
	if !slices.Contains(relicUpdateGroups[change.option].takes, option) {
		return core.Errorf(core.CategoryInvocation, "relic update --%s does not apply to --%s; give it after %s",
			option, change.option, relicUpdateGroupsTaking(option))
	}
	switch option {
	case "field", "field-json":
		name, text, err := splitRelicNameValue("relic update", option, value)
		if err != nil {
			return err
		}
		change.fields = append(change.fields, relicUpdateField{option: option, name: name, value: text})
		return nil
	case "clear-field":
		change.fields = append(change.fields, relicUpdateField{option: option, name: value})
		return nil
	}
	// Each of the rest says one thing about the part. A second one is far more
	// likely a group that was not started than a wish to have the first ignored.
	if _, given := change.once[option]; given {
		return core.Errorf(core.CategoryInvocation,
			"relic update accepts --%s once after each --%s; start another group for another %s",
			option, change.option, relicUpdateGroupSubject(change.option))
	}
	if change.once == nil {
		change.once = map[string]string{}
	}
	change.once[option] = value
	return nil
}

// check refuses a group that is missing something or holds an option that
// needs another. The service ignores what does not apply to an edit's kind and
// reads an empty anchor as none, so these are refused here or not at all.
func (change relicUpdateChange) check() error {
	file, hasFile := change.once["body-file"]
	for _, option := range []string{"body-format", "base"} {
		if _, given := change.once[option]; given && !hasFile {
			return core.Errorf(core.CategoryInvocation,
				"relic update --%s requires --body-file after the same --%s", option, change.option)
		}
	}
	switch {
	case hasFile && file == "":
		return core.Errorf(core.CategoryInvocation, "relic update --body-file requires a file")
	case hasFile && file == "-":
		return core.Errorf(core.CategoryInvocation, "relic update --body-file takes a file; it does not read standard input")
	}
	for _, option := range []string{"before", "after", "from"} {
		if anchor, given := change.once[option]; given && anchor == "" {
			return core.Errorf(core.CategoryInvocation, "relic update --%s requires a part", option)
		}
	}

	_, hasBefore := change.once["before"]
	_, hasAfter := change.once["after"]
	if hasBefore && hasAfter {
		return core.Errorf(core.CategoryInvocation,
			"relic update --%s accepts --before or --after, not both", change.option)
	}
	switch change.option {
	case "add-part":
		if _, given := change.once["part-type"]; !given {
			return core.Errorf(core.CategoryInvocation, "relic update --add-part requires --part-type <type>")
		}
	case "part":
		if len(change.fields) == 0 && !hasFile {
			return core.Errorf(core.CategoryInvocation,
				"relic update --part needs a change after it: --field, --field-json, --clear-field or --body-file")
		}
	case "link":
		if _, given := change.once["rel"]; !given {
			return core.Errorf(core.CategoryInvocation, "relic update --link requires --rel <rel>, such as implemented-by")
		}
	case "move-part":
		if !hasBefore && !hasAfter {
			return core.Errorf(core.CategoryInvocation, "relic update --move-part requires --before <part> or --after <part>")
		}
	}
	return nil
}

// edit turns a checked change into the edit the service applies, reading the
// values it holds. partRelics holds the relic side of each part option the
// change gives as <relic>#<part>.
func (change relicUpdateChange) edit(readFile func(string) ([]byte, error)) (edit core.RelicEdit, partRelics []relicUpdatePartRelic, err error) {
	switch change.option {
	case "title":
		return core.RelicEdit{Kind: core.RelicEditTitle, Title: change.value}, nil, nil
	case "set", "set-json":
		value, err := relicUpdateStoredValue(change.option, change.name, change.value)
		if err != nil {
			return core.RelicEdit{}, nil, err
		}
		return core.RelicEdit{Kind: core.RelicEditSetProperty, Name: change.name, Value: value}, nil, nil
	case "clear":
		return core.RelicEdit{Kind: core.RelicEditClearProperty, Name: change.name}, nil, nil
	case "link":
		for _, typed := range [][2]string{{"--link", change.name}, {"--from", change.once["from"]}} {
			if err := checkRelicUpdateID(typed[0], typed[1]); err != nil {
				return core.RelicEdit{}, nil, err
			}
		}
		edit := core.RelicEdit{Kind: core.RelicEditAddLink, Target: change.name, From: change.once["from"], Rel: change.once["rel"]}
		if typed, given := change.once["pointer"]; given {
			pointer, err := core.CanonicalRelicLinkPointer([]byte(typed))
			if err != nil {
				return core.RelicEdit{}, nil, core.Errorf(core.CategoryValidation, "relic update --pointer: %s", err.Error())
			}
			edit.Pointer = pointer
		}
		return edit, nil, nil
	case "unlink":
		if err := checkRelicUpdateID("--unlink", change.name); err != nil {
			return core.RelicEdit{}, nil, err
		}
		return core.RelicEdit{Kind: core.RelicEditRemoveLink, Link: change.name}, nil, nil
	}

	if change.option != "add-part" {
		if err := checkRelicUpdateID("--"+change.option, change.name); err != nil {
			return core.RelicEdit{}, nil, err
		}
	}
	for _, option := range []string{"base", "before", "after"} {
		if err := checkRelicUpdateID("--"+option, change.once[option]); err != nil {
			return core.RelicEdit{}, nil, err
		}
	}
	edit = core.RelicEdit{
		Kind:     relicUpdateGroups[change.option].kind,
		Part:     change.name,
		PartType: change.once["part-type"],
		Base:     change.once["base"],
		Before:   change.once["before"],
		After:    change.once["after"],
	}
	// Every option that names a part takes a part address too.
	addressed := []struct {
		option string
		part   *string
	}{{change.option, &edit.Part}, {"before", &edit.Before}, {"after", &edit.After}}
	for _, typed := range addressed {
		if typed.option == "add-part" {
			continue
		}
		relic, part, isAddress := strings.Cut(*typed.part, "#")
		if !isAddress {
			continue
		}
		if relic == "" || part == "" || strings.Contains(part, "#") {
			return core.RelicEdit{}, nil, core.Errorf(core.CategoryValidation,
				"relic update --%s takes a part ID, or a part address written <relic>#<part>", typed.option)
		}
		*typed.part = part
		partRelics = append(partRelics, relicUpdatePartRelic{Option: typed.option, Relic: relic})
	}
	for _, field := range change.fields {
		fieldEdit := core.RelicFieldEdit{Name: field.name, Clear: field.option == "clear-field"}
		if !fieldEdit.Clear {
			if fieldEdit.Value, err = relicUpdateStoredValue(field.option, field.name, field.value); err != nil {
				return core.RelicEdit{}, nil, err
			}
		}
		edit.Fields = append(edit.Fields, fieldEdit)
	}
	if file, given := change.once["body-file"]; given {
		if len(file) > relicBodyFilePathLimit {
			return core.RelicEdit{}, nil, core.Errorf(core.CategoryValidation,
				"the --body-file path is %d bytes long; the limit is %d bytes", len(file), relicBodyFilePathLimit)
		}
		// --body-format is a label asked for, and an empty one asks for none,
		// so a file whose ending is no label can still be saved. Without it
		// the label comes from the file's ending, but only for a body that has
		// none to keep: a new part's body here, and for --part the relic
		// decides, from the file's name, once it knows whether the part has a
		// body. A save over a body is never relabeled by the name of the file
		// it was edited in.
		format, labeled := change.once["body-format"]
		switch {
		case labeled:
		case change.option == "part":
			edit.BodyFile = filepath.Base(file)
		default:
			if format, err = core.BodyFormatFromFileName(filepath.Base(file)); err != nil {
				return core.RelicEdit{}, nil, err
			}
		}
		content, err := readFile(file)
		if err != nil {
			return core.RelicEdit{}, nil, err
		}
		edit.Body = &core.RelicBodyInput{Format: format, Content: content}
	}
	return edit, partRelics, nil
}

// relicUpdateStoredValue returns a property or field value in its stored
// form: text as a JSON string for --set and --field, and any JSON value for
// --set-json and --field-json.
func relicUpdateStoredValue(option, name, typed string) (json.RawMessage, error) {
	if strings.HasSuffix(option, "-json") {
		value, err := core.CanonicalRelicValue([]byte(typed))
		if err != nil {
			return nil, core.Errorf(core.CategoryValidation, "--%s %s: %s", option, relicUpdateTyped(name), err.Error())
		}
		return value, nil
	}
	// json.Marshal would store a replacement character in place of each byte
	// that is not UTF-8, which is not the text that was given.
	if !utf8.ValidString(typed) {
		return nil, core.Errorf(core.CategoryValidation, "--%s %s: the value must be valid UTF-8", option, relicUpdateTyped(name))
	}
	value, err := json.Marshal(typed)
	if err != nil {
		return nil, core.Wrap(core.CategoryValidation, "--"+option+" "+relicUpdateTyped(name)+": the value cannot be encoded", err)
	}
	return value, nil
}

// checkRelicUpdateID refuses a relic, part or body version too long to be
// one. It is refused here because the service's refusal of an ID that matches
// nothing repeats what was typed, however long.
func checkRelicUpdateID(what, typed string) error {
	if len(typed) > relicUpdateEchoLimit {
		return core.Errorf(core.CategoryValidation, "the %s given is %d bytes long; no ID is longer than %d bytes",
			what, len(typed), relicUpdateEchoLimit)
	}
	return nil
}

// relicUpdateTyped quotes something typed on the command line for a refusal,
// or gives only its size when it is too long to repeat.
func relicUpdateTyped(text string) string {
	if len(text) > relicUpdateEchoLimit {
		return fmt.Sprintf("(%d bytes long)", len(text))
	}
	return strconv.Quote(text)
}

// readRelicBodyFile reads what --body-file names. Only a regular file is read,
// and one over the body limit is refused from its size alone, for the reasons
// readAttachmentFile gives: the limit core holds a body to is asked of bytes
// already in memory.
func readRelicBodyFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		// Said in full, because only an operational error is shown with its cause.
		return nil, core.Errorf(core.CategoryNotFound, "the body file %s does not exist", singleLine(path))
	}
	if err != nil {
		return nil, core.Wrap(core.CategoryOperational, "cannot read the body file "+singleLine(path), err)
	}
	if !info.Mode().IsRegular() {
		return nil, core.Errorf(core.CategoryValidation, "the body file %s is %s",
			singleLine(path), describeIrregularFile(info.Mode()))
	}
	if info.Size() > core.MaxRelicBodyBytes {
		return nil, core.Errorf(core.CategoryValidation, "the body file %s is %d bytes; the limit is %d bytes",
			singleLine(path), info.Size(), core.MaxRelicBodyBytes)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, core.Wrap(core.CategoryOperational, "cannot read the body file "+singleLine(path), err)
	}
	return content, nil
}

// checkRelicUpdatePartRelics refuses a part address whose relic side is not
// the relic the command changes, before anything is written.
func checkRelicUpdatePartRelics(ctx context.Context, service core.RelicService, request relicUpdateRequest) error {
	if len(request.PartRelics) == 0 {
		return nil
	}
	heads, err := service.Reader.ListRelicHeads(ctx, service.Config)
	if err != nil {
		return err
	}
	changed, err := core.ResolveRelicPrefix(heads, request.Relic)
	if err != nil {
		return err
	}
	for _, address := range request.PartRelics {
		named, err := core.ResolveRelicPrefix(heads, address.Relic)
		if err != nil {
			return err
		}
		if named.RelicID != changed.RelicID {
			return core.Errorf(core.CategoryValidation,
				"--%s names a part of relic %s, but this command changes relic %s; one command changes one relic",
				address.Option, named.RelicID, changed.RelicID)
		}
	}
	return nil
}

func runRelicUpdate(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	request, err := parseRelicUpdateArgs(args, readRelicBodyFile)
	if err != nil {
		return err
	}
	session, err := openTaskSession(ctx, cwd, request.NoSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutateRelic(ctx, request.Relic, func(ctx context.Context, service core.RelicService) (core.RelicMutationResult, error) {
		if err := checkRelicUpdatePartRelics(ctx, service, request); err != nil {
			return core.RelicMutationResult{}, err
		}
		// A save from an older version reads the part's history, through the
		// index when it holds the chain. The index is brought up to the relic
		// refs only then, after the fetch.
		service.HistoryReader = session.store.RelicReader()
		return service.Update(ctx, request.Relic, request.Edits)
	})
	// A save the update could not merge is a relic conflict of its own, which
	// the envelope carries as a fetch's are.
	var failure core.RelicConflictFailure
	if errors.As(err, &failure) {
		session.relicConflicts = append(session.relicConflicts, failure.Conflicts...)
	}
	return writeRelicMutationOutcome(stdout, stderr, "relic update", session, result, err, request.JSON)
}

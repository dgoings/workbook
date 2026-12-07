package agentdocs

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/skills"
)

// GuidelinesPath is the project-relative location of the managed guidelines.
const GuidelinesPath = ".workbook/guidelines.md"

// RelicTypeRules is what the guidelines say about one relic type that has a
// schema, saved by the project or built in: its newest version and that
// version's rules.
type RelicTypeRules struct {
	Type    string
	Version int
	// BuiltIn is the version's name when the type's newest version is one
	// Workbook ships, such as workbook:spec:1, and empty for a version the
	// project saved. A built-in has no number, so Version is 0 then.
	BuiltIn string
	Summary core.RelicSchemaSummary
	// Unreadable marks a version whose stored schema could not be read, which
	// the guidelines say instead of listing rules. Summary is then empty.
	Unreadable bool
}

// RenderGuidelines produces the managed guidelines body for a project. Every
// canonical value comes from the same definitions the CLI validates against, so
// there is no second list to maintain.
//
// The statuses come from the project's own vocabulary rather than from the
// built-in one, which is what makes these guidelines true for a project that
// renamed a column. The zero vocabulary means "this caller configured none" and
// renders core.LegacyVocabulary, exactly as core.Service reads it, so a project
// with no configuration ledger still gets the six statuses it is using rather
// than the five this build would mint a new project with.
//
// The priorities come from the project's own priority vocabulary the same
// way, so a project that configured its own gets its own "Priorities" table
// rather than the built-in high/medium/low every project used to be
// documented as having regardless of what it actually configured. The heading
// says "Priorities" rather than "Canonical priorities" for the reason the
// statuses one says "Statuses": there is no canonical set any more to
// distinguish a project's own from.
// The zero PriorityVocabulary needs no substitution here the way the zero
// Vocabulary above does: PriorityVocabulary.Definitions() already reads its
// own zero value as "this caller configured none" and substitutes the
// built-in three itself.
//
// The zero KeySet is substituted the way the zero Vocabulary is, for the same
// reason: a caller that read no configuration ledger is a project that has
// recorded no key change, and that project is using its founding key alone,
// active and current.
//
// relicTypes lists the relic types that have a schema, sorted by type, the
// built-in ones included. With none, the guidelines name no relic type and
// carry no recipe.
func RenderGuidelines(
	project core.ProjectConfig,
	vocabulary core.Vocabulary,
	priorities core.PriorityVocabulary,
	keys core.KeySet,
	relicTypes []RelicTypeRules,
) string {
	if vocabulary.IsZero() {
		vocabulary = core.LegacyVocabulary()
	}
	if keys.IsZero() {
		keys = core.FoundingKeySet(project.Key)
	}
	definitions := vocabulary.Definitions()
	var builder strings.Builder

	builder.WriteString("# Workbook guidelines\n\n")
	builder.WriteString("Workbook tracks this project's tasks in Git refs under `refs/workbook/tasks/`\n")
	builder.WriteString("and its relics under `refs/workbook/relics/`.\n")
	builder.WriteString("Use the `workbook` CLI as the task-state boundary. Never edit Workbook refs,\n")
	builder.WriteString("the SQLite projection, or `.workbook/config.json` directly.\n\n")

	builder.WriteString("## This project\n\n")
	builder.WriteString("| Setting | Value |\n| --- | --- |\n")
	builder.WriteString("| Project ID | `" + project.ProjectID + "` |\n")
	builder.WriteString("| Task ID prefix | `" + keys.Current() + "-` |\n\n")
	builder.WriteString("A task ID is `<KEY>-<ULID>`. A project may have more than one key, so IDs in\n")
	builder.WriteString("one project can carry different prefixes; all of them are this project's.\n")
	builder.WriteString("`workbook create --key <KEY>` mints a task under another of this project's\n")
	builder.WriteString("active keys; without it, a task is minted under the current key.\n\n")

	builder.WriteString("## Statuses\n\n")
	builder.WriteString("This project's statuses, in order. Pass the machine value, never the display\n")
	builder.WriteString("label.\n\n")
	builder.WriteString("| # | Machine value | Display label | Tags |\n| --- | --- | --- | --- |\n")
	for index, definition := range definitions {
		builder.WriteString("| " + strconv.Itoa(index+1) +
			" | `" + string(definition.Status) + "` | " + tableCell(definition.Label) +
			" | " + renderStatusTags(definition.Tags) + " |\n")
	}
	builder.WriteString("\n")
	builder.WriteString(displayLabelWarning(definitions))
	builder.WriteString("A display label is rejected as a validation error.\n\n")
	builder.WriteString("A tag is a job the machine gives a status, not a description of its name:\n\n")
	builder.WriteString("| Tag | What it makes Workbook do |\n| --- | --- |\n")
	// Driven by the tag set core defines, so a tag added there and left
	// undescribed here renders an empty cell the pinned test fails on.
	for _, tag := range core.StatusTags() {
		builder.WriteString("| `" + string(tag) + "` | " + statusTagMeaning(tag) + " |\n")
	}
	builder.WriteString("\nA status carrying no tag is an ordinary column: work rests there and nothing\n")
	builder.WriteString("else follows from it.\n\n")
	builder.WriteString("These statuses belong to this project and another project's are different, so\n")
	builder.WriteString("read them here or with `workbook status list --json` rather than assuming the\n")
	builder.WriteString("ones you have seen elsewhere. This section is rewritten whenever they change.\n\n")

	builder.WriteString("## Priorities\n\n")
	builder.WriteString("This project's priorities, most urgent first. Pass the machine value, never\n")
	builder.WriteString("the display label.\n\n")
	builder.WriteString("| # | Machine value | Display label | Tags |\n| --- | --- | --- | --- |\n")
	priorityDefinitions := priorities.Definitions()
	for index, definition := range priorityDefinitions {
		builder.WriteString("| " + strconv.Itoa(index+1) +
			" | `" + string(definition.Priority) + "` | " + tableCell(definition.Label) +
			" | " + renderPriorityTags(definition.Tags) + " |\n")
	}
	builder.WriteString("\n")
	builder.WriteString("| Tag | What it makes Workbook do |\n| --- | --- |\n")
	// Driven by the tag set core defines, for the same reason the status tag
	// table above is: a tag added there and left undescribed here renders an
	// empty cell the pinned test fails on.
	for _, tag := range core.PriorityTags() {
		builder.WriteString("| `" + string(tag) + "` | " + priorityTagMeaning(tag) + " |\n")
	}
	builder.WriteString("\nA priority carrying no tag is an ordinary level of urgency: its position in\n")
	builder.WriteString("the table is the whole of what it means.\n\n")
	builder.WriteString("These priorities belong to this project and another project's are different,\n")
	builder.WriteString("so read them here or with `workbook priority list --json` rather than assuming\n")
	builder.WriteString("the ones you have seen elsewhere. This section is rewritten whenever they\n")
	builder.WriteString("change.\n\n")

	builder.WriteString("## Task lifecycle\n\n")
	// Every sentence here is read off the tags rather than off a status name,
	// because a project may call these columns anything. Markdown joins the
	// lines into one paragraph, which is what lets each sentence be composed
	// from a list whose length nobody knows in advance.
	builder.WriteString(defaultStatusSentence(vocabulary))
	builder.WriteString(taggedStatusSentence(definitions, core.StatusTagNext,
		"`workbook next` claims from %s.\n",
		"No status is tagged `next`, so `workbook next` never returns a task.\n"))
	builder.WriteString(taggedStatusSentence(definitions, core.StatusTagDone,
		"A dependency is satisfied once it reaches %s.\n",
		"No status is tagged `done`, so no dependency is ever satisfied.\n"))
	builder.WriteString("\n")
	builder.WriteString("1. Select work with `workbook next --claim --json`, which picks the next\n")
	builder.WriteString("   eligible task and assigns it to you in one command, or read a known task\n")
	builder.WriteString("   with `workbook show <id> --json`. Keep the full ID from `data.id`.\n")
	builder.WriteString("2. Take it up with `workbook update <id> --status <status> --assign self\n")
	builder.WriteString("   --json` before editing files, naming the status this project uses for\n")
	builder.WriteString("   work under way. Both changes are recorded as one, so neither lands\n")
	builder.WriteString("   without the other.\n")
	builder.WriteString("3. Move it along the statuses above as the work progresses, including the\n")
	builder.WriteString("   one this project uses for review, and into a status tagged `done` only\n")
	builder.WriteString("   after the work is accepted and merged.\n")
	builder.WriteString("4. Give it back with `workbook update <id> --unassign self` if you stop\n")
	builder.WriteString("   without finishing.\n\n")

	builder.WriteString("## Assignments say who is responsible\n\n")
	builder.WriteString("An assignment is `self`, an email address, or either followed by `/label`\n")
	builder.WriteString("naming one agent of that identity — `--assign self/impl-1`. It blocks\n")
	builder.WriteString("nothing and expires never, and only the identity it names or whoever\n")
	builder.WriteString("recorded it may take it away.\n\n")
	builder.WriteString("`workbook next` skips tasks another identity is assigned to and you are\n")
	builder.WriteString("not, so a fleet does not hand two agents the same work; `--any` offers the\n")
	builder.WriteString("whole eligible set. A task you already hold is still offered to you, and\n")
	builder.WriteString("claiming it again records nothing.\n\n")
	builder.WriteString("`workbook update <id> --assign self` exits 10 when somebody else holds\n")
	builder.WriteString("that task and you do not, and records nothing: pick another task, or pass\n")
	builder.WriteString("`--force` to work on it alongside them deliberately. `workbook next\n")
	builder.WriteString("--claim` never exits 10 — it has already skipped what somebody else holds\n")
	builder.WriteString("— and answers a fully claimed board with a null `data` and a\n")
	builder.WriteString("`next-held-by-others` warning instead.\n\n")
	builder.WriteString("An `assignment-shared` warning means you hold the task together with\n")
	builder.WriteString("somebody else, either because you forced it or because two claims raced\n")
	builder.WriteString("and both were kept. The work was recorded; decide with the other party\n")
	builder.WriteString("rather than removing their assignment, which Workbook refuses anyway.\n\n")

	builder.WriteString(relicGuidelines(keys, relicTypes))

	builder.WriteString("## Machine-readable output\n\n")
	builder.WriteString("Every command accepts `--json` except `serve`. Success is a single compact\n")
	builder.WriteString("line: `{\"format\":\"workbook.result\",\"version\":1,\"command\":...,\"data\":...}`.\n")
	builder.WriteString("Failure uses `\"format\":\"workbook.error\"` with an `error.category` field.\n")
	builder.WriteString("Check the result of every mutation; do not assume it succeeded.\n\n")

	builder.WriteString("## Exit codes\n\n")
	builder.WriteString("| Code | Category | What to do |\n| --- | --- | --- |\n")
	builder.WriteString("| 0 | success | nothing |\n")
	for _, category := range []struct {
		category core.Category
		remedy   string
	}{
		{core.CategoryOperational, "read the message; the environment or remote is at fault"},
		{core.CategoryInvocation, "fix the command line"},
		{core.CategoryNotInitialized, "run `workbook setup`"},
		{core.CategoryNotFound, "use an existing task or relic ID"},
		{core.CategoryValidation, "change the input; it fails the same way on every retry"},
		{core.CategoryStaleWrite, "retry the identical command; it will probably succeed. A relic save refused for its `--base` needs a fresh read first"},
		{core.CategoryCorruptData, "read the message; repair or rebuild before continuing"},
		{core.CategoryConflict, "read the envelope's `conflict` list (`relicConflict` for a relic), change the input, then retry; a `comment-removed` entry alone never causes it"},
		{core.CategoryAssigned, "somebody else holds that task; pick another one, or `--force` to share it"},
	} {
		builder.WriteString("| " + strconv.Itoa(core.ExitCode(core.Errorf(category.category, "x"))) +
			" | `" + string(category.category) + "` | " + category.remedy + " |\n")
	}
	builder.WriteString("\n")

	builder.WriteString("## Publication is automatic\n\n")
	builder.WriteString("Commands that create or update a task fetch shared task refs from the\n")
	builder.WriteString("project's tasks remote (`origin` unless configured), apply the change to the\n")
	builder.WriteString("refreshed tip, then publish the single ref they changed. `workbook next`\n")
	builder.WriteString("fetches before answering. A repository with no such remote synchronizes\n")
	builder.WriteString("nothing.\n\n")
	builder.WriteString("Disable it for one command with `--no-sync`, for this project with\n")
	builder.WriteString("`workbook config set auto-sync false`, or for every project with\n")
	builder.WriteString("`\"autoSync\": false` in the user configuration's `preferences` block. A project\n")
	builder.WriteString("policy outranks a user preference; `--no-sync` outranks both.\n")
	builder.WriteString("`workbook config show` reports the resolved policy and which layer decided it.\n")
	builder.WriteString("Record a project policy with that command rather than editing\n")
	builder.WriteString("`.workbook/config.json`.\n\n")
	builder.WriteString("The `sync` member of a result envelope reports what happened. A `failed`\n")
	builder.WriteString("status still means the change was recorded locally and the command exits 0.\n")
	builder.WriteString("Local work that the tasks remote does not have is replayed onto the fetched tip and\n")
	builder.WriteString("published, so a divergent task needs no separate reconciliation step.\n\n")
	builder.WriteString("## Conflicts\n\n")
	builder.WriteString("Concurrent edits to different fields are applied silently. Exactly three\n")
	builder.WriteString("situations stop a replay and exit `8`: both sides changed the same lines of a\n")
	builder.WriteString("description (or the two edits cannot be merged), a replayed dependency would\n")
	builder.WriteString("close a cycle, and the tasks remote tombstoned a task a local operation still\n")
	builder.WriteString("edits.\n\n")
	builder.WriteString("They are reported in the result envelope's `conflict` list, which names each\n")
	builder.WriteString("task and a `type` of `description`, `dependency-cycle`, or `tombstone`. The\n")
	builder.WriteString("task ref stops at the last operation that replayed cleanly, everything up to\n")
	builder.WriteString("that point is published, and the remaining local operations are dropped.\n")
	builder.WriteString("Resolve one by reading the reported values and running the ordinary command\n")
	builder.WriteString("again; there is no reconcile or continue command. A conflict on one task\n")
	builder.WriteString("never blocks a command that touches a different task.\n\n")
	builder.WriteString("A description both sides changed on different lines is merged and is not a\n")
	builder.WriteString("conflict. The warning `description-merged` says it happened; you have nothing\n")
	builder.WriteString("to do, and `workbook show <id> --history` shows the merge.\n\n")
	builder.WriteString("A `description` conflict therefore means the two\n")
	builder.WriteString("edits changed the same or adjacent lines, or could not be merged otherwise.\n")
	builder.WriteString("Its `base`, `ours` and `theirs` are the three texts, and `theirs` stands. When\n")
	builder.WriteString("the intent is clear, combine your edit with `theirs` and save the result with\n")
	builder.WriteString("`workbook update <id> --description <text>`; otherwise show the user both\n")
	builder.WriteString("versions and ask.\n\n")
	builder.WriteString("The `conflict` list can also hold a `comment-removed` entry, which is a\n")
	builder.WriteString("report, not a stop: a local edit of a comment the tasks remote removed was\n")
	builder.WriteString("dropped, because a removal stands. It never refuses a command and never exits\n")
	builder.WriteString("`8` by itself; the command's own change is recorded and published as usual.\n")
	builder.WriteString("It carries the dropped text and the parked ref under `refs/workbook/reconciled/`\n")
	builder.WriteString("that keeps it on this clone. Add the text again as a new comment if it is\n")
	builder.WriteString("still wanted.\n\n")
	builder.WriteString("A running watcher does remember conflicts between invocations, because it\n")
	builder.WriteString("meets them with nobody present and a stopped replay leaves nothing for the\n")
	builder.WriteString("next fetch to find. It reports each one to its own terminal, gates the next\n")
	builder.WriteString("mutation of that task, and forgets it once reported or once the task moves\n")
	builder.WriteString("on, so the retry behaves exactly as it does without one. A `comment-removed`\n")
	builder.WriteString("report it holds gates nothing: the next command on that task proceeds and\n")
	builder.WriteString("carries it once.\n\n")
	builder.WriteString("`workbook fetch`, `workbook push`, and `workbook sync` remain available for\n")
	builder.WriteString("explicit whole-project synchronization.\n\n")
	builder.WriteString("## Continuous synchronization\n\n")
	builder.WriteString("`workbook sync --watch` runs in the foreground and keeps this clone current.\n")
	builder.WriteString("While one runs, a mutation writes locally, hands publication to it, and\n")
	builder.WriteString("reports a `sync` status of `deferred` instead of fetching and pushing\n")
	builder.WriteString("itself, which is roughly 500 ms and 16 Git processes cheaper. `workbook\n")
	builder.WriteString("serve` runs the same loop, so the board reflects other clones' work.\n\n")
	builder.WriteString("It is an optimization and never a requirement. With no watcher running, or\n")
	builder.WriteString("one that is stale or whose last synchronization failed, commands\n")
	builder.WriteString("synchronize inline exactly as before. `deferred` is best-effort: the local\n")
	builder.WriteString("write is durable and publication follows within milliseconds, but a watcher\n")
	builder.WriteString("killed in that window leaves the work local until `workbook push` runs.\n")
	builder.WriteString("`workbook sync --status` reports whether one is running and what it last\n")
	builder.WriteString("did.\n\n")

	builder.WriteString("---\n\n")
	builder.WriteString("This file is generated by Workbook. Edits are reported as local\n")
	builder.WriteString("modifications and preserved. Refresh it with `workbook docs update`, and\n")
	builder.WriteString("check it with `workbook docs status`.\n")

	return builder.String()
}

// relicGuidelines renders the Relics section: what a relic is, the commands
// that find the relics linked to a task, read one part and save an edit to it,
// and what to do when that save meets another edit. The IDs are shown under
// the project's current key, the one a new relic is minted under.
//
// The fenced block is run as written by TestGuidelinesRelicWorkflowRunsAsWritten
// in internal/cli, and every command and option in it is held to the command
// schemas there, so the block cannot name a command or an option that does not
// exist.
//
// The section ends with the default link relationships, a recipe for each of
// spec and plan that still uses its built-in schema, and the list of relic
// types that have a schema.
func relicGuidelines(keys core.KeySet, relicTypes []RelicTypeRules) string {
	key := keys.Current()
	return "## Relics\n\n" +
		"A relic holds a spec, a plan, a decision record or similar material that is\n" +
		"longer or more structured than a task. It is made of typed parts, each with\n" +
		"fields and an optional body. A relic ID is `" + key + "-R-<ULID>` and a task ID\n" +
		"`" + key + "-<ULID>`. A part is addressed as `<relic>#<part>`, and any unambiguous\n" +
		"prefix of either ID works. Parts added by one command start alike, so a\n" +
		"part prefix may need 16 characters or more. `workbook next`, `workbook list`\n" +
		"and the board `workbook serve` runs never return relics.\n\n" +
		"Read the relics linked to a task, one part at a time, and save an edit\n" +
		"naming the version you read:\n\n" +
		"```sh\n" +
		"workbook show <task> --json\n" +
		"workbook relic list --linked-to <task> --json\n" +
		"workbook relic show <relic>#<part> --body --json\n" +
		"workbook relic update <relic> --part <part> --body-file <file> --base <version> --json\n" +
		"```\n\n" +
		"`workbook show` lists the task's links in `data.relics`: each entry names\n" +
		"the `relic`, the `part` it links from (absent for a link from the whole\n" +
		"relic) and the `rel`, such as `implemented-by`. `workbook relic list\n" +
		"--linked-to` lists the same relics, without retired ones unless `--retired`\n" +
		"is given. `workbook relic show` with a part and\n" +
		"`--body` carries the body at `data.parts[0].body.text`, or at\n" +
		"`data.parts[0].body.base64` when it is not text, and its version at\n" +
		"`data.parts[0].body.version`.\n\n" +
		"`workbook relic retire <relic>` marks a relic that is no longer in use, and\n" +
		"`workbook relic unretire <relic>` takes the mark off; do either only when\n" +
		"asked. A retired relic can still be read and changed. `workbook relic list`\n" +
		"leaves it out, and its entry in `data.relics` has `retired` set to `true`.\n\n" +
		"To see what links to a part, run `workbook relic list --linked-to\n" +
		"<relic>#<part> --json`; `workbook relic show` of that part lists each link\n" +
		"in `data.linkedFrom`.\n\n" +
		"Task commands and the relic read commands (`workbook relic list`,\n" +
		"`workbook relic show`, `workbook relic export`) do not fetch relics, so\n" +
		"they show the relics this checkout holds. Run `workbook sync` or\n" +
		"`workbook fetch` first to get the latest relics.\n\n" +
		"To save, write the whole new body to a file and pass the version you read\n" +
		"as `--base`. Two edits to one body that changed different lines are\n" +
		"merged, both when your `--base` is an older version and when a sync meets\n" +
		"another clone's save. You have nothing to do then; the warning\n" +
		"`relic-body-merged` says it happened. A save repeated from the version it\n" +
		"replaced records nothing for the body and exits 0, so a retried save is safe;\n" +
		"if the body was saved again in between, the repeat is merged or refused like\n" +
		"any older save.\n\n" +
		"Edits to the same or adjacent lines, and a few other cases, are not merged.\n" +
		"`workbook relic update` or the sync then exits 8 and reports each such part in\n" +
		"the result envelope's `relicConflict` list: an entry of `type` `body` whose\n" +
		"`body` carries `reason`, `base` (the text the save started from), `ours` (the\n" +
		"saved text) and `theirs` (the text that stands), such as:\n\n" +
		"```json\n" +
		"{\"type\":\"body\",\"part\":\"<part>\",\"body\":{\"reason\":\"overlap\",\"base\":{\"text\":\"Run it.\\n\"},\"ours\":{\"text\":\"Run it by hand.\\n\"},\"theirs\":{\"version\":\"<version>\",\"text\":\"Run it nightly.\\n\"}}}\n" +
		"```\n\n" +
		"`base` is absent when the part had no body there, or a compaction dropped that\n" +
		"version. A sync keeps your text at `parkedRef` and still applies your other\n" +
		"changes to the relic. `unapplied` lists your later saves of the same part,\n" +
		"which were not applied either; the text of `ours` already holds them. A\n" +
		"`relic update` that could not merge your file keeps nothing. When a relic change\n" +
		"exits 8 this way, it recorded nothing, its other changes included; make it\n" +
		"again after you resolve the body.\n\n" +
		"When your intent is clear, combine your edit with the text of `theirs` and save\n" +
		"with `--base` set to its `version`. Otherwise show the user both versions and\n" +
		"ask; never save over text you have not read. A `--base` that is not a version of\n" +
		"the part, or none for a part with a body, exits 6 (`stale-write`) and writes\n" +
		"nothing; read the part again, because repeating the command fails the same way.\n\n" +
		"To see what changed since the version you passed as `--base`, run\n" +
		"`workbook relic diff <relic>#<part> <version> --json` with that version.\n\n" +
		"For other edits (the title, a property or field, or adding, moving,\n" +
		"removing or restoring a part), run `workbook relic update --help`; for\n" +
		"export, see `workbook relic --help`.\n\n" +
		linkRelationshipGuidelines() +
		relicRecipeGuidelines(relicTypes) +
		relicTypeGuidelines(relicTypes)
}

// linkRelationshipGuidelines lists the relationship names every relic may give
// a new link, which are Workbook's own and the same in every project.
func linkRelationshipGuidelines() string {
	var builder strings.Builder
	builder.WriteString("### Link relationships\n\n")
	builder.WriteString("A link's `--rel` must be one of these, or one the relic's schema adds in\n")
	builder.WriteString("`links.relationships`; a link made earlier with another name stays readable.\n\n")
	builder.WriteString("| Name | Read as |\n| --- | --- |\n")
	for _, relationship := range core.DefaultRelicRelationships {
		builder.WriteString("| `" + relationship.Name + "` | " + tableCell(relationship.Meaning) + " |\n")
	}
	builder.WriteString("\n")
	return builder.String()
}

// relicRecipes are the commands that write a relic under each built-in schema
// an agent is likeliest to be asked for, in the order they are listed. The
// text is written for the built-in schemas, so a type whose newest version is
// the project's own gets none.
//
// Every line is run as written, its placeholders filled in, by
// TestGuidelinesRecipeWritesConformingSpecAndPlan in internal/cli. A
// placeholder that may hold spaces is quoted.
var relicRecipes = []struct{ relicType, text string }{
	{"spec", "To write a spec:\n\n" +
		"```sh\n" +
		"workbook relic create \"<title>\" --type spec --set status=draft --json\n" +
		"workbook relic update <relic> --add-part --part-type section --field \"title=<title>\" --body-file <file.md> --json\n" +
		"workbook relic update <relic> --add-part --part-type decision --field \"title=<question>\" --field \"chosen=<choice>\" --field status=proposed --body-file <file.md> --json\n" +
		"workbook relic update <relic> --add-part --part-type open-question --field \"title=<question>\" --body-file <file.md> --json\n" +
		"workbook relic update <relic> --link <task> --from <part> --rel implemented-by --json\n" +
		"```\n\n" +
		"Every part needs `title`; bodies are optional Markdown. Set `status` (`draft`,\n" +
		"`approved` or `superseded`) with `workbook relic update <relic> --set\n" +
		"status=approved`. A relic created before the defaults names no schema, and\n" +
		"`workbook relic migrate <relic> --to spec` adopts the default.\n\n"},
	{"plan", "To write a plan:\n\n" +
		"```sh\n" +
		"workbook relic create \"<title>\" --type plan --set status=draft --json\n" +
		"workbook relic update <relic> --add-part --part-type section --field \"title=<title>\" --body-file <file.md> --json\n" +
		"workbook relic update <relic> --add-part --part-type step --field \"title=<title>\" --field-json 'needs=[\"<title>\"]' --body-file <file.md> --json\n" +
		"workbook relic update <relic> --link <task> --from <part> --rel implemented-by --json\n" +
		"```\n\n" +
		"Every part needs `title`; bodies are optional Markdown. A step's `needs` lists\n" +
		"the titles of the steps it needs first; leave it out when there are none. Set\n" +
		"`status` (`draft`, `approved`, `in-progress` or `done`) with `workbook relic\n" +
		"update <relic> --set status=approved`. A relic created before the defaults names\n" +
		"no schema, and `workbook relic migrate <relic> --to plan` adopts the default.\n\n"},
}

// relicRecipeGuidelines renders the recipes of the types whose newest version
// is a built-in. It is empty when none is.
func relicRecipeGuidelines(relicTypes []RelicTypeRules) string {
	var recipes strings.Builder
	for _, recipe := range relicRecipes {
		for _, rules := range relicTypes {
			if rules.Type == recipe.relicType && rules.BuiltIn != "" {
				recipes.WriteString(recipe.text)
			}
		}
	}
	if recipes.Len() == 0 {
		return ""
	}
	return "### Writing a spec or a plan\n\n" + recipes.String()
}

// relicTypeGuidelines lists the relic types that have a schema, the project's
// own or a built-in, with what a save is checked for. It is empty when the
// caller names none.
//
// Everything a schema says is written by whoever can push the shared settings,
// so each such value passes through authoredText and sits inside a list item
// that Workbook opens, where it can start no line, heading or paragraph of its
// own.
func relicTypeGuidelines(relicTypes []RelicTypeRules) string {
	if len(relicTypes) == 0 {
		return ""
	}
	var builder strings.Builder
	builder.WriteString("### This project's relic types\n\n")
	builder.WriteString("A relic save is checked against the schema version the relic names, and a\n")
	builder.WriteString("refusal names the rule it broke. `workbook relic migrate <relic> --to <target>`\n")
	builder.WriteString("moves a relic to a newer version (`<target>` is a number, a type, `<type>@<n>`\n")
	builder.WriteString("or a built-in name), and `workbook relic list --behind` lists the relics\n")
	builder.WriteString("behind. Each type below shows its newest version;\n")
	builder.WriteString("`workbook schema show <type> --json` gives the full rules.\n\n")
	for _, rules := range relicTypes {
		builder.WriteString("- " + schemaName(rules.Type) + ", ")
		if rules.BuiltIn != "" {
			builder.WriteString("built-in " + schemaName(rules.BuiltIn))
		} else {
			builder.WriteString("version " + strconv.Itoa(rules.Version))
		}
		if rules.Unreadable {
			builder.WriteString(": schema unreadable; run `workbook schema show <type>` for the reason, then `workbook sync`\n")
			continue
		}
		builder.WriteString("\n")
		if title := authoredText(rules.Summary.Title); title != "" {
			builder.WriteString("  - Title: " + title + "\n")
		}
		if description := authoredText(rules.Summary.Description); description != "" {
			builder.WriteString("  - Description: " + description + "\n")
		}
		if len(rules.Summary.Required) > 0 {
			properties := make([]string, 0, len(rules.Summary.Required))
			for _, property := range rules.Summary.Required {
				rendered := schemaName(property.Name)
				rendered += allowedRule(property)
				properties = append(properties, rendered)
			}
			builder.WriteString("  - Required properties: " + strings.Join(properties, ", ") + "\n")
		}
		if len(rules.Summary.Optional) > 0 {
			builder.WriteString("  - Optional properties: " + schemaNames(rules.Summary.Optional) + "\n")
		}
		for _, part := range rules.Summary.Parts {
			builder.WriteString("  - Part " + schemaName(part.Type) + ": ")
			if len(part.RequiredFields) > 0 {
				builder.WriteString("required fields " + schemaNames(part.RequiredFields) + "; ")
			}
			builder.WriteString(partBodyRule(part) + "\n")
		}
		if beyond := othersRule(rules.Summary); beyond != "" {
			builder.WriteString("  - Beyond those listed: " + beyond + "\n")
		}
	}
	builder.WriteString("\n")
	return builder.String()
}

// allowedRule says which values an enum allows a property, and is empty with
// no enum. A value that is not text is marked JSON and needs --set-json,
// since --set would store it as text.
func allowedRule(property core.RelicSchemaPropertySummary) string {
	var values []string
	for _, text := range property.Allowed {
		values = append(values, schemaName(text))
	}
	for _, value := range property.AllowedJSON {
		values = append(values, "JSON "+schemaName(value))
	}
	if len(values) == 0 {
		return ""
	}
	note := ""
	if len(property.AllowedJSON) > 0 {
		note = "; set a JSON value with `--set-json`"
	}
	return " (one of " + strings.Join(values, ", ") + note + ")"
}

// othersRule says whether a type allows part types and properties beyond
// those listed, for each the summary carries, and is empty when it carries
// neither.
func othersRule(summary core.RelicSchemaSummary) string {
	var rules []string
	for _, others := range []struct {
		noun  string
		value core.RelicSchemaOthers
	}{{"part types", summary.OtherParts}, {"properties", summary.OtherProperties}} {
		switch others.value {
		case core.RelicSchemaOthersAllowed:
			rules = append(rules, others.noun+" others allowed")
		case core.RelicSchemaOthersRefused:
			rules = append(rules, others.noun+" no others")
		}
	}
	return strings.Join(rules, "; ")
}

// partBodyRule says whether a part of a type takes a body, and in which
// formats.
func partBodyRule(part core.RelicSchemaPartSummary) string {
	if part.Body == "none" {
		return "no body"
	}
	rule := "body " + authoredText(part.Body)
	if len(part.BodyFormats) > 0 {
		rule += " (" + schemaNames(part.BodyFormats) + ")"
	}
	return rule
}

// schemaName renders a name or an allowed value from a schema as a code span.
// One with nothing to show is written as an empty string, because an empty code
// span is two literal backticks.
func schemaName(value string) string {
	text := authoredText(value)
	if text == "" {
		return `""`
	}
	return codeSpan(text)
}

func schemaNames(values []string) string {
	rendered := make([]string, len(values))
	for index, value := range values {
		rendered[index] = schemaName(value)
	}
	return strings.Join(rendered, ", ")
}

// authoredText renders a value somebody wrote for prose inside a generated
// file.
//
// A display label is written by whoever can push to the shared configuration
// ref, which makes it untrusted text. core.DisplayLine collapses the control
// runes and newlines, and the managed block's markers are neutralized here as
// well as in the block format itself: a label carrying the end marker would
// otherwise terminate the block early, and the file would read as somebody's
// local edit in every clone forever. Document.managedBody is the layer that
// makes that impossible for any body; this is the layer that keeps the
// guidelines' own untrusted values from ever reaching it.
func authoredText(value string) string {
	return neutralizeMarkers(core.DisplayLine(value))
}

// tableCell renders an authored value inside a Markdown table cell. A pipe is
// escaped because a pipe is what ends a cell: a label of `a | b` would
// otherwise silently add a column to the table and shift every value in the row.
func tableCell(value string) string {
	return strings.ReplaceAll(authoredText(value), "|", `\|`)
}

// codeSpan renders an authored value as a Markdown code span.
//
// The fence is as long as it has to be, which is CommonMark's own rule: a code
// span may contain a run of backticks shorter than its delimiter, and a value
// beginning or ending with one needs a space of padding to keep it. A label of
// `a` would otherwise close the span it was put in and leave the sentence
// around it rendered as code.
func codeSpan(value string) string {
	fence := "`"
	for strings.Contains(value, fence) {
		fence += "`"
	}
	padding := ""
	if strings.HasPrefix(value, "`") || strings.HasSuffix(value, "`") {
		padding = " "
	}
	return fence + padding + value + padding + fence
}

// renderStatusTags renders a status's tag set for the table, saying "none"
// where there is nothing rather than leaving a cell a reader has to interpret.
// It is the word `workbook status list` prints for the same set, so the two
// surfaces read alike.
func renderStatusTags(tags []core.StatusTag) string {
	if len(tags) == 0 {
		return "none"
	}
	rendered := make([]string, 0, len(tags))
	for _, tag := range tags {
		rendered = append(rendered, "`"+string(tag)+"`")
	}
	return strings.Join(rendered, ", ")
}

// statusTagMeaning says what a tag makes Workbook do, phrased for the agent
// reading these guidelines rather than for the person configuring them.
//
// The switch is exhaustive over core.StatusTags by construction: the table
// above iterates that list, so a tag added to core and not described here
// renders an empty cell, which the pinned rendering test fails on.
func statusTagMeaning(tag core.StatusTag) string {
	switch tag {
	case core.StatusTagDefault:
		return "A task created without `--status` lands here. Exactly one status carries it."
	case core.StatusTagNext:
		return "`workbook next` may return a task sitting here."
	case core.StatusTagDone:
		return "A dependency sitting here is satisfied, so the work waiting on it can be claimed."
	default:
		return ""
	}
}

// renderPriorityTags renders a priority's tag set for the table, saying "none"
// where there is nothing, exactly as renderStatusTags does for a status.
func renderPriorityTags(tags []core.PriorityTag) string {
	if len(tags) == 0 {
		return "none"
	}
	rendered := make([]string, 0, len(tags))
	for _, tag := range tags {
		rendered = append(rendered, "`"+string(tag)+"`")
	}
	return strings.Join(rendered, ", ")
}

// priorityTagMeaning says what a priority's tag makes Workbook do, phrased for
// the agent reading these guidelines.
//
// The switch is exhaustive over core.PriorityTags by construction, the same way
// statusTagMeaning is: the table above iterates that list, so a tag added to
// core and not described here renders an empty cell the pinned rendering test
// fails on.
func priorityTagMeaning(tag core.PriorityTag) string {
	switch tag {
	case core.PriorityTagDefault:
		return "A task created without `--priority` lands here. Exactly one priority carries it."
	default:
		return ""
	}
}

// displayLabelWarning shows the mistake this project's own labels invite.
//
// Multi-word labels are preferred as the example because they are where the
// mistake actually happens — nobody types `--status Backlog` as often as they
// type `--status In Progress` — and a project whose labels are all single words
// gets the first label that differs from its token instead. A project whose
// labels are exactly their tokens has no trap to warn about, so it gets no
// example.
func displayLabelWarning(definitions []core.StatusDefinition) string {
	var candidates []core.StatusDefinition
	for _, definition := range definitions {
		if strings.Contains(definition.Label, " ") {
			candidates = append(candidates, definition)
		}
	}
	if len(candidates) == 0 {
		for _, definition := range definitions {
			if definition.Label != string(definition.Status) {
				candidates = append(candidates, definition)
			}
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	warning := "Write `--status " + string(candidates[0].Status) + "`, not " +
		codeSpan(authoredText(candidates[0].Label)) + ".\n"
	if len(candidates) == 1 {
		return warning
	}
	rest := make([]string, 0, len(candidates)-1)
	for _, definition := range candidates[1:] {
		rest = append(rest, "`"+string(definition.Status)+"`")
	}
	return warning + "The same applies to " + joinPhrases(rest, "and") + ".\n"
}

// defaultStatusSentence says where a new task lands, or that nowhere does.
//
// The second case is reachable without anybody authoring it: a folded
// configuration can arrive from a peer with no default at all, and guidelines
// that claimed one would send an agent looking for a column that does not
// exist.
func defaultStatusSentence(vocabulary core.Vocabulary) string {
	status := vocabulary.Default()
	if status == "" {
		return "No status is tagged `default`, so a new task has nowhere to land.\n"
	}
	return "New tasks land in `" + string(status) + "`.\n"
}

// taggedStatusSentence renders one tag-derived sentence, naming every status
// that carries the tag, and says what is true instead when none does.
func taggedStatusSentence(
	definitions []core.StatusDefinition,
	tag core.StatusTag,
	sentence, none string,
) string {
	var names []string
	for _, definition := range definitions {
		if definition.HasTag(tag) {
			names = append(names, "`"+string(definition.Status)+"`")
		}
	}
	if len(names) == 0 {
		return none
	}
	return fmt.Sprintf(sentence, joinPhrases(names, "or"))
}

// joinPhrases joins rendered names into a readable list, with the serial comma
// the rest of this documentation uses.
func joinPhrases(names []string, conjunction string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " " + conjunction + " " + names[1]
	default:
		return strings.Join(names[:len(names)-1], ", ") + ", " + conjunction + " " + names[len(names)-1]
	}
}

// RenderReference produces the managed block added to agent documentation
// files such as AGENTS.md and CLAUDE.md.
func RenderReference() string {
	return "## Workbook\n\n" +
		"This project tracks tasks with the Workbook CLI. Read\n" +
		"[`" + GuidelinesPath + "`](" + GuidelinesPath + ") for agent workflows and the\n" +
		"canonical machine values this project accepts, such as `in-progress` rather\n" +
		"than the `In Progress` display label.\n\n" +
		"Refresh this section with `workbook docs update`.\n"
}

// skillDocument builds the managed skill from the canonical definition,
// keeping its YAML frontmatter ahead of the managed block so that skill
// discovery still finds it on line one.
func skillDocument(generator string) (Document, error) {
	preamble, body, err := splitFrontmatter(skills.SkillMarkdown)
	if err != nil {
		return Document{}, err
	}
	return Document{Generator: generator, Preamble: preamble, Body: body}, nil
}

func splitFrontmatter(contents string) (string, string, error) {
	const delimiter = "---\n"
	if !strings.HasPrefix(contents, delimiter) {
		return "", "", core.Errorf(core.CategoryCorruptData, "embedded skill is missing YAML frontmatter")
	}
	rest := contents[len(delimiter):]
	end := strings.Index(rest, "\n"+delimiter)
	if end < 0 {
		return "", "", core.Errorf(core.CategoryCorruptData, "embedded skill has unterminated YAML frontmatter")
	}
	boundary := len(delimiter) + end + 1 + len(delimiter)
	return contents[:boundary], strings.TrimLeft(contents[boundary:], "\n"), nil
}

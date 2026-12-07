package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/dgoings/workbook/internal/agentdocs"
	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/release"
	"github.com/dgoings/workbook/internal/userconfig"
)

type setupResult struct {
	Repository string            `json:"repository"`
	ProjectID  string            `json:"projectId"`
	Key        string            `json:"key"`
	TaskCount  int               `json:"taskCount"`
	UserConfig setupUserConfig   `json:"userConfig"`
	Config     setupConfigResult `json:"config"`
	Identity   setupIdentity     `json:"identity"`
	Docs       *agentdocs.Report `json:"docs,omitempty"`
	Sync       setupSyncResult   `json:"sync"`
	TasksOnly  *setupTasksOnly   `json:"tasksOnly,omitempty"`
	// TasksRemote is present only for a project whose settings name a remote
	// other than origin for its tasks: what this run did about it.
	TasksRemote *gitstore.TasksRemoteSetup `json:"tasksRemote,omitempty"`
}

// setupTasksOnly reports a run in a tasks-only folder: one holding a project's
// Workbook refs and none of its code. It is absent from the report of a setup
// run in a clone of the code.
type setupTasksOnly struct {
	// Remote is the origin URL the folder synchronizes with.
	Remote string `json:"remote"`
	// Initialized reports that this run made the folder a Git folder.
	Initialized bool `json:"initialized"`
	// Changed names each Git setting this run wrote. A run in a folder that
	// was already set up reports an empty list.
	Changed []string `json:"changed"`
	// restored names the settings in Changed that held a different value
	// before this run, as opposed to being absent. Only the text output tells
	// the two apart.
	restored []string
	// Actor is the address later edits in this folder are recorded under, or
	// empty when none is configured. Setup records nothing itself, so it
	// needs none; every command that edits a task does.
	Actor string `json:"actor"`
	// Unavailable lists the commands that refuse in a tasks-only folder
	// because what they do needs the project's code.
	Unavailable []string `json:"unavailable"`
	// MovedFrom is the address this run repointed the folder from, because
	// the project's tasks moved from there to Remote. It is absent otherwise.
	MovedFrom string `json:"movedFrom,omitempty"`
}

// tasksOnlyUnavailableCommands are the commands a tasks-only folder refuses.
// Agent documentation and the skill are written for people working in the
// code, and the managed pre-push hook runs when somebody pushes code.
var tasksOnlyUnavailableCommands = []string{"docs", "hooks"}

// setupIdentity reports which record answered the question "which project is
// this". Joining an existing project and minting a new one look identical in a
// result that reports only the ID, and they are the two outcomes a user most
// needs to tell apart.
type setupIdentity struct {
	Source    string `json:"source"`
	Minted    bool   `json:"minted"`
	Published bool   `json:"published"`
}

// setupIdentityDescription renders the identity source for a human.
func setupIdentityDescription(identity setupIdentity) string {
	switch identity.Source {
	case "ref":
		return "adopted from the published project identity"
	case "file":
		if identity.Published {
			return "adopted from .workbook/config.json and published"
		}
		return "adopted from .workbook/config.json"
	case "guard":
		return "recovered from this repository's private guard and published"
	case "mint":
		return "minted and published"
	default:
		return identity.Source
	}
}

// setupConfigResult reports the project document version and whether this run
// upgraded it, because an upgrade is a tracked-file change to commit and makes
// the project unreadable to older Workbook versions.
type setupConfigResult struct {
	Version  int  `json:"version"`
	Upgraded bool `json:"upgraded"`
}

type setupUserConfig struct {
	Path    string `json:"path"`
	Created bool   `json:"created"`
}

type setupSyncResult struct {
	Status string                  `json:"status"`
	Detail string                  `json:"detail,omitempty"`
	Result *gitstore.SyncRunResult `json:"result,omitempty"`
}

// runSetup bootstraps Workbook in a clone: create or validate project
// identity, install managed agent documentation, and synchronize shared task
// refs with origin.
//
// The project key is asked for only when a project is about to be minted. A
// clone joining a project that exists, locally or on origin, takes that
// project's key, and --key is then a claim that has to agree with it. A new
// project is asked only when stdin and stdout are both terminals and --json
// was not passed, with a key derived from the directory name as the answer
// Enter gives; any other run takes that derived key without asking. Ctrl-D or
// Ctrl-C at the prompt ends setup with nothing created.
func runSetup(ctx context.Context, args []string, cwd string, stdin io.Reader, stdout io.Writer) error {
	flags := newFlagSet("setup")
	key := flags.String("key", "", "project key for a new project")
	noDocs := flags.Bool("no-docs", false, "skip managed agent documentation")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	skillDir := flags.String("skill-dir", "", "install the Workbook skill here")
	noSkill := flags.Bool("no-skill", false, "leave the Workbook skill alone")
	force := flags.Bool("force", false, "overwrite locally modified managed documentation")
	tasksOnlyURL := flags.String("tasks-only", "", "set up an empty folder that holds only this remote's tasks")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if err := validateSkillFlags(*skillDir, *noSkill); err != nil {
		return err
	}
	// An absent --key means "no request"; --key '' is a request for the empty
	// string, which is not a key. Only the flag set can tell the two apart, and
	// the difference has to be settled before the repository is touched so a
	// refusal leaves nothing behind.
	keyRequested := false
	tasksOnlyRequested := false
	flags.Visit(func(item *flag.Flag) {
		switch item.Name {
		case "key":
			keyRequested = true
		case "tasks-only":
			tasksOnlyRequested = true
		}
	})
	if keyRequested && *key == "" {
		return core.ValidateProjectKey("")
	}
	if tasksOnlyRequested && strings.TrimSpace(*tasksOnlyURL) == "" {
		return core.Errorf(core.CategoryInvocation, "--tasks-only needs the URL of the project's remote")
	}

	var tasksOnly *gitstore.TasksOnlyFolder
	if tasksOnlyRequested {
		if err := validateTasksOnlyFlags(*noSync, *skillDir, *force); err != nil {
			return err
		}
		prepared, err := gitstore.PrepareTasksOnlyFolder(ctx, cwd, *tasksOnlyURL, *key)
		if err != nil {
			return err
		}
		tasksOnly = &prepared
	}

	repository, err := gitstore.Open(ctx, cwd)
	if err != nil {
		return err
	}
	repository.Now = recordedNow
	if tasksOnly == nil {
		// A plain `workbook setup` in a tasks-only folder is still a tasks-only
		// setup. The marker in the folder's own Git settings says so, and the
		// run restores any of those settings somebody changed, so the one
		// bootstrap command never leaves the folder able to fetch code.
		marked, err := repository.TasksOnly(ctx)
		if err != nil {
			return err
		}
		if marked {
			if err := validateTasksOnlyFlags(*noSync, *skillDir, *force); err != nil {
				return err
			}
			restored, err := repository.RestoreTasksOnlySettings(ctx)
			if err != nil {
				return err
			}
			tasksOnly = &restored
		}
	}
	if tasksOnly != nil {
		// Agent documentation and the skill are written for people working in
		// the code, which this folder does not hold.
		*noDocs = true
	}
	// A project whose settings name a tasks remote gets it added here, the
	// one place Workbook adds a remote, and it is asked before anything else
	// so a checkout without access to it stops with a sentence saying so.
	var tasksRemote *gitstore.TasksRemoteSetup
	if tasksOnly == nil {
		tasksRemote, err = repository.EnsureTasksRemote(ctx)
		if err != nil {
			return err
		}
		if tasksRemote != nil && !*noSync {
			if err := repository.CheckDistinctTasksRemote(ctx); err != nil {
				return err
			}
			if _, err := repository.ProbeTasksRemote(ctx); err != nil {
				return err
			}
			if err := repository.CheckMoveDone(ctx); err != nil {
				return err
			}
		}
		// A place the tasks came back to, origin among them, is checked by
		// the synchronization below before it publishes anything.
		repository.RequireFinishedMove()
	}
	// A checkout that predates the project's Workbook adoption carries no
	// tracked configuration, so Init alone would mint a second identity for a
	// project origin already has. Ask origin first; --no-sync keeps bootstrap
	// fully local.
	if !*noSync {
		if _, _, err := repository.AdoptOriginProject(ctx, *key); err != nil {
			return err
		}
	}
	// Only a project about to be minted needs a key; origin has been asked by
	// now, so a repository still without an identity is genuinely new. A
	// tasks-only folder never mints: it exists to show a project origin
	// already has, and adoption above has either joined that project or
	// refused.
	if *key == "" && tasksOnly == nil {
		known, err := repository.HasProjectIdentity(ctx)
		if err != nil {
			return err
		}
		if !known {
			suggested := core.DeriveProjectKey(repository.Root)
			if !*jsonMode && interactiveTerminal(stdin, stdout) {
				chosen, err := promptProjectKey(ctx, stdin, stdout, suggested)
				if err != nil {
					return err
				}
				*key = chosen
			} else {
				*key = suggested
			}
		}
	}
	config, minted, err := repository.Init(ctx, *key, core.CryptoULIDSource{Now: recordedNow})
	if err != nil {
		return err
	}
	if err := seedMintedStatuses(ctx, repository, config, minted, *noSync); err != nil {
		return err
	}

	upgraded, err := repository.UpgradeConfig(ctx)
	if err != nil {
		return err
	}
	if upgraded {
		config, err = repository.LoadConfig()
		if err != nil {
			return err
		}
	}

	user, created, err := userconfig.Ensure()
	if err != nil {
		return err
	}
	configPath, err := userconfig.Path()
	if err != nil {
		return err
	}

	result := setupResult{
		Repository:  repository.Root,
		ProjectID:   config.ProjectID,
		Key:         config.Key,
		UserConfig:  setupUserConfig{Path: configPath, Created: created},
		Config:      setupConfigResult{Version: config.Version, Upgraded: upgraded},
		TasksRemote: tasksRemote,
	}
	if tasksOnly != nil {
		// Repository.Actor answers with the address every edit is recorded
		// under, and fails when there is none. Setup records nothing, so it
		// reports the gap rather than failing on it.
		actor, actorErr := repository.Actor(ctx)
		if actorErr != nil {
			actor = ""
		}
		result.TasksOnly = &setupTasksOnly{
			Remote:      tasksOnly.Remote,
			Initialized: tasksOnly.Initialized,
			Changed:     tasksOnly.Changed,
			restored:    tasksOnly.Restored,
			Actor:       actor,
			Unavailable: append([]string(nil), tasksOnlyUnavailableCommands...),
			MovedFrom:   tasksOnly.MovedFrom,
		}
	}
	if origin, known := repository.IdentityOrigin(); known {
		result.Identity = setupIdentity{
			Source:    origin.Source,
			Minted:    origin.Minted,
			Published: origin.Published,
		}
	}

	// The statuses and priorities the guidelines document are the ones this
	// clone holds now, which for a project joining an existing one are the
	// built-in defaults until the fetch below delivers the ledger. That is
	// corrected after the sync rather than before it, because documentation has
	// to be installed even when origin is unreachable.
	//
	// Both halves come from the one read, and both are passed: a run that let
	// the priorities default would install high/medium/low over the priorities
	// this project named, which is what `workbook setup` on a configured
	// project would then do to it every time.
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return err
	}
	relicTypes, err := guidelinesRelicTypes(ctx, repository, config, state.Schemas)
	if err != nil {
		return err
	}
	docsOptions := agentdocs.Options{
		Root:       repository.Root,
		Project:    config,
		Vocabulary: state.Vocabulary,
		Priorities: state.Priorities,
		Keys:       state.Keys,
		RelicTypes: relicTypes,
		User:       user,
		Generator:  release.Version,
		Force:      *force,
		SkillDir:   *skillDir,
		SkipSkill:  *noSkill,
	}
	if !*noDocs {
		report, err := agentdocs.Apply(docsOptions)
		if err != nil {
			return err
		}
		result.Docs = &report
	}

	// A conflict is not a bootstrap failure: the fetch completed, refs
	// advanced, and the report is what the caller needs. Setup finishes and
	// hands the conflict list back with exit 8, the same as every other command
	// whose fetch could not finish a replay.
	var syncErr error
	result.Sync, syncErr = setupSync(ctx, repository, config, *noSync)
	if syncErr != nil && core.CategoryOf(syncErr) != core.CategoryConflict {
		return syncErr
	}
	if syncErr == nil && tasksOnly != nil && tasksOnly.MovedFrom != "" {
		// The repoint is finished once the new place holds the folder's
		// edits; until then a rerun reports movedFrom again.
		if err := repository.FinishTasksOnlyRepoint(ctx); err != nil {
			return err
		}
	}
	var conflicts []core.Conflict
	var configConflicts []core.ConfigConflict
	var relicConflicts []core.RelicConflict
	var relicWarnings []core.Warning
	if result.Sync.Result != nil {
		conflicts = result.Sync.Result.Fetch.Conflicts
		configConflicts = result.Sync.Result.Fetch.ConfigConflicts
		relicConflicts, relicWarnings = relicReport(ctx, repository, result.Sync.Result.Fetch)
	}
	if result.Docs != nil {
		if err := refreshFetchedGuidelines(ctx, repository, config, docsOptions, state.Head, result.Docs); err != nil {
			return err
		}
	}

	tasks, err := repository.List(ctx, config)
	if err != nil {
		return err
	}
	result.TaskCount = len(tasks)

	// The key a new task would get, which is what somebody reading this report
	// needs. It is the founding key for every project that has not moved it, and
	// it is read after the synchronization above rather than before it, because a
	// clone joining a project that changed its current key learns that from the
	// fetch this run just made.
	post, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return err
	}
	result.Key = post.Keys.Current()

	if *jsonMode {
		writeSyncPhaseResultWithConfig(stdout, "setup", result, conflicts, configConflicts, relicConflicts, relicWarnings, true,
			func(io.Writer) {})
		return syncErr
	}
	fmt.Fprintf(stdout, "Repository:\t%s\n", result.Repository)
	if result.TasksOnly != nil {
		fmt.Fprintf(stdout, "Mode:\ttasks-only\t(%s)\n", tasksOnlyModeDescription(*result.TasksOnly))
		fmt.Fprintf(stdout, "Remote:\t%s\n", result.TasksOnly.Remote)
	}
	if result.TasksRemote != nil {
		fmt.Fprintf(stdout, "Tasks remote:\t%s\t%s\t(%s)\n", result.TasksRemote.Name, result.TasksRemote.URL,
			tasksRemoteSetupDescription(*result.TasksRemote))
	}
	fmt.Fprintf(stdout, "Project ID:\t%s\t(%s)\n", result.ProjectID, setupIdentityDescription(result.Identity))
	fmt.Fprintf(stdout, "Key:\t%s\n", result.Key)
	suffix := ""
	if result.UserConfig.Created {
		suffix = "\t(created)"
	}
	fmt.Fprintf(stdout, "Config:\t%s%s\n", result.UserConfig.Path, suffix)
	if result.Config.Upgraded {
		// A tasks-only folder commits nothing, so the file is not one to commit.
		if result.TasksOnly != nil {
			fmt.Fprintf(stdout, "Project:\tupgraded to version %d\t(older Workbook versions cannot read it)\n", result.Config.Version)
		} else {
			fmt.Fprintf(stdout, "Project:\tupgraded to version %d\t(commit it; older Workbook versions cannot read it)\n", result.Config.Version)
		}
	}
	switch {
	case result.Docs != nil:
		for _, artifact := range result.Docs.Artifacts {
			fmt.Fprintf(stdout, "Docs:\t%s\t%s\n", artifact.Path, artifactAction(artifact))
		}
	case result.TasksOnly != nil:
		fmt.Fprintf(stdout, "Docs:\tskipped\t(tasks-only folder)\n")
	default:
		fmt.Fprintf(stdout, "Docs:\tskipped\n")
	}
	fmt.Fprintf(stdout, "Sync:\t%s", result.Sync.Status)
	if result.Sync.Detail != "" {
		fmt.Fprintf(stdout, "\t%s", result.Sync.Detail)
	}
	fmt.Fprintln(stdout)
	// setup is the one bootstrap command a fresh clone runs, so it is where a
	// person first meets an origin holding a ref this build cannot read. The run
	// completed despite it, and without this the report reached only a caller
	// who asked for JSON. The fetch phase is the whole report: the push phase of
	// a run repeats nothing about origin's namespace.
	if result.Sync.Result != nil {
		writeIgnoredRefs(stdout, result.Sync.Result.Remote, result.Sync.Result.Fetch.Ignored)
		// Bootstrap is where a remote that will not take the identity ref has to
		// be heard: everything downstream assumes task refs on origin have an
		// identity beside them.
		if result.Sync.Result.Identity != nil {
			if detail, found := result.Sync.Result.Identity.Warning(); found {
				fmt.Fprintf(stdout, "Identity:\t%s\n", detail)
			}
		}
		// The same holds for the configuration ledger: a clone that joins a
		// project whose statuses this remote will not hand over renders columns
		// nothing explains.
		if result.Sync.Result.Config != nil {
			if detail, found := result.Sync.Result.Config.Warning(); found {
				fmt.Fprintf(stdout, "Config:\t%s\n", detail)
			}
		}
	}
	fmt.Fprintf(stdout, "Tasks:\t%d\n", result.TaskCount)
	if result.TasksOnly != nil {
		if result.TasksOnly.Actor == "" {
			fmt.Fprintf(stdout, "Author:\tnone configured\t(set one with `git config user.email <address>` in this folder, or name the person each command acts for with WORKBOOK_ACTOR, before editing tasks)\n")
		} else {
			fmt.Fprintf(stdout, "Author:\t%s\n", result.TasksOnly.Actor)
		}
		fmt.Fprintf(stdout, "Unavailable:\t%s\t(they need the project's code)\n", strings.Join(result.TasksOnly.Unavailable, ", "))
	}
	writeConflicts(stdout, conflicts)
	writeConfigConflicts(stdout, configConflicts)
	writeRelicConflicts(stdout, relicConflicts)
	// Setup has no standard error of its own: everything it has to say about
	// the synchronization is a line of its report.
	for _, warning := range relicWarnings {
		fmt.Fprintf(stdout, "Warning:\t%s\n", singleLine(warning.Message))
	}
	return syncErr
}

// validateTasksOnlyFlags refuses the setup flags that mean nothing, or the
// wrong thing, in a tasks-only folder.
//
// --no-sync is refused because a tasks-only folder joins a project origin
// already has and never mints one, so a setup that may not ask origin has
// nothing it could do. --skill-dir and --force are about agent documentation,
// which a tasks-only folder does not install. --no-docs and --no-skill already
// describe what a tasks-only setup does, so they are accepted.
func validateTasksOnlyFlags(noSync bool, skillDir string, force bool) error {
	switch {
	case noSync:
		return core.Errorf(core.CategoryInvocation, "cannot use --no-sync in a tasks-only folder; it joins a project origin already has")
	case skillDir != "":
		return core.Errorf(core.CategoryInvocation, "cannot use --skill-dir in a tasks-only folder; it installs no agent documentation or skill")
	case force:
		return core.Errorf(core.CategoryInvocation, "cannot use --force in a tasks-only folder; it installs no agent documentation")
	}
	return nil
}

// tasksOnlyModeDescription says in a few words what this run did to the
// folder, so a rerun that changed nothing reads that way.
func tasksOnlyModeDescription(report setupTasksOnly) string {
	switch {
	case report.MovedFrom != "":
		return "repointed from " + report.MovedFrom + ", which the tasks moved away from; edits saved here are published to the new place"
	case report.Initialized:
		return "created; branches and code are never fetched"
	case len(report.Changed) > 0:
		restored := make(map[string]bool, len(report.restored))
		for _, name := range report.restored {
			restored[name] = true
		}
		var set, put []string
		for _, name := range report.Changed {
			if restored[name] {
				put = append(put, name)
			} else {
				set = append(set, name)
			}
		}
		var parts []string
		if len(set) > 0 {
			parts = append(parts, "set "+strings.Join(set, ", "))
		}
		if len(put) > 0 {
			parts = append(parts, "restored "+strings.Join(put, ", "))
		}
		return strings.Join(parts, "; ")
	default:
		return "already set up; nothing changed"
	}
}

// seedMintedStatuses records this build's default statuses for a project that
// has no statuses recorded anywhere and no work that any statuses could be
// about.
//
// `blocked` left the default set once dependencies said what a task is waiting
// on, so a project minted today has five statuses — but a project that already
// had tasks was using six, and it keeps using them until a person runs `workbook
// status delete blocked --into backlog`. Recording the choice in the ledger
// rather than leaving it to a fallback is what makes it survive the next
// release: a genesis names the statuses, so no later build has to guess which
// era this project started in.
//
// The gate is emptiness rather than "this run minted the identity", and that
// distinction is the repair. A genesis write that failed after Init minted, or a
// ledger ref lost afterwards, leaves a project this build created reverted to
// the pre-ledger six with nothing able to put it back — while a task-less,
// unconfigured project is safe to seed no matter who created it or when, because
// there is no board to re-columnize and no recorded decision to overrule.
//
// Task refs are checked on both sides. A repository holding tasks is an existing
// project whatever its identity records say, and so is one whose tasks live only
// on origin — a fresh clone that has not fetched yet looks empty locally, and
// seeding five statuses under it would both drop a column its teammates draw and
// start a second configuration root. Origin's ledger is checked for the same
// reason: two roots is a situation the project can be spared entirely by not
// creating the second one.
//
// `--no-sync` cannot ask origin, so it falls back to the narrower local
// evidence: seed only what this run itself minted. That is the same bargain
// --no-sync makes everywhere else — bootstrap fully locally, and accept that
// what origin holds is unknown until something synchronizes.
func seedMintedStatuses(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	minted bool,
	noSync bool,
) error {
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return err
	}
	if state.Seeded {
		return nil
	}
	heads, err := repository.ListTaskHeads(ctx, config)
	if err != nil {
		return err
	}
	if len(heads) > 0 {
		return nil
	}
	if noSync {
		if !minted {
			return nil
		}
	} else {
		empty, err := repository.OriginHasNoWorkbookHistory(ctx)
		if err != nil {
			// An origin this run cannot reach is reported by the synchronization
			// stage a moment later. It is not this decision's to fail on, and it
			// is not evidence of an empty project either, so the project stays on
			// the fallback and a later setup seeds it once origin can be read.
			return nil
		}
		if !empty {
			return nil
		}
	}
	_, err = repository.MintConfigLedger(ctx, config, core.CryptoULIDSource{Now: recordedNow})
	return err
}

// refreshFetchedGuidelines rewrites the guidelines when the fetch delivered a
// configuration ledger the installed rendering did not know about.
//
// A clone joining a project that renamed its columns is the case this exists
// for: setup installs documentation before it fetches, so without this the very
// first thing a fresh clone reads about its statuses would be the built-in six.
// It replaces the guidelines entry in the report rather than appending one, so
// the run still reports one line per managed file.
//
// A refusal here is reported like any other, because it cannot be the ordinary
// one. Apply ran moments ago in the same command and setup returned its error
// if it was blocked, so the file this reads is one Workbook has just written:
// stale or current, never modified. Anything else means the file changed under
// the command, which is worth hearing about rather than swallowing.
func refreshFetchedGuidelines(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	options agentdocs.Options,
	installedHead string,
	report *agentdocs.Report,
) error {
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return err
	}
	if state.Head == installedHead {
		return nil
	}
	options.Vocabulary = state.Vocabulary
	// The priorities travel with the statuses, from the same read and for the
	// same reason: the fetch delivered one ledger, and a refresh that carried
	// only half of it would hand a fresh clone a file naming the built-in three
	// over the priorities the project it just joined actually configured.
	options.Priorities = state.Priorities
	// And the keys, for the same reason again: a clone joining a project that
	// moved its current key learns that from this fetch, and a refresh that left
	// this half behind would document the founding key over the one new tasks
	// actually mint under.
	options.Keys = state.Keys
	// And the relic types, whose schemas the fetch may have delivered.
	options.RelicTypes, err = guidelinesRelicTypes(ctx, repository, config, state.Schemas)
	if err != nil {
		return err
	}
	refreshed, err := agentdocs.ApplyGuidelines(options)
	if err != nil {
		return err
	}
	for _, artifact := range refreshed.Artifacts {
		for index, existing := range report.Artifacts {
			if existing.Path == artifact.Path {
				report.Artifacts[index] = artifact
			}
		}
	}
	return nil
}

// setupSync synchronizes shared task refs unless it was skipped or the
// repository has no origin. A clone without a remote is the solo local
// workflow, not an error.
func setupSync(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	skip bool,
) (setupSyncResult, error) {
	if skip {
		return setupSyncResult{Status: "skipped", Detail: "--no-sync"}, nil
	}
	if !repository.HasTasksRemote(ctx) {
		return setupSyncResult{Status: "skipped", Detail: "no " + repository.TasksRemoteName() + " remote configured"}, nil
	}
	run, err := repository.Sync(ctx, config)
	repository.PackMovedRelicRefs(ctx)
	// Re-running setup on a clone that already has a projection can adopt a
	// teammate's compaction like any sync. Setup reports one detail and no
	// warnings, so a cache that could not take the move is said there.
	unsettled := settleFetchedHistories(ctx, repository, config, run.Fetch)
	if err != nil {
		status := "failed"
		if core.CategoryOf(err) == core.CategoryConflict {
			status = "conflicted"
		}
		return setupSyncResult{Status: status, Detail: err.Error(), Result: &run}, err
	}
	completed := setupSyncResult{Status: "completed", Result: &run}
	if len(unsettled) > 0 {
		completed.Detail = unsettled[0].Message
	}
	return completed, nil
}

// runDocs manages the agent documentation Workbook generates for a project.
func runDocs(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	subcommand, args, err := requiredFirstArgument("docs", "docs command", args)
	if err != nil {
		return err
	}
	switch subcommand {
	case "install", "update", "status", "remove":
	default:
		return core.Errorf(core.CategoryInvocation, "unknown docs command %q", subcommand)
	}

	flags := newFlagSet("docs", subcommand)
	var create stringListValue
	if subcommand == "install" {
		flags.Var(&create, "create", "also create this documentation target")
	}
	skillDir := flags.String("skill-dir", "", "install the Workbook skill here")
	noSkill := flags.Bool("no-skill", false, "leave the Workbook skill alone")
	var force *bool
	if subcommand != "status" {
		force = flags.Bool("force", false, "overwrite locally modified files")
	}
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if err := validateSkillFlags(*skillDir, *noSkill); err != nil {
		return err
	}

	repository, config, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	if tasksOnly, err := repository.TasksOnly(ctx); err != nil {
		return err
	} else if tasksOnly {
		return gitstore.TasksOnlyUnavailable("workbook docs",
			"agent documentation and the skill are written for people working in the code, which this folder does not hold")
	}
	user, err := userconfig.Load()
	if err != nil {
		return err
	}

	// Read locally, like every other documentation operation: `workbook docs`
	// renders what this clone knows and never fetches to find out. One read
	// answers for both halves of the document, so the statuses `docs status`
	// compares against and the priorities it compares against cannot come from
	// two different tips — and `docs update` writes back exactly what `docs
	// status` measured, rather than replacing a project's own priorities with
	// the built-in three and then calling that current.
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return err
	}

	relicTypes, err := guidelinesRelicTypes(ctx, repository, config, state.Schemas)
	if err != nil {
		return err
	}

	options := agentdocs.Options{
		Root:       repository.Root,
		Project:    config,
		Vocabulary: state.Vocabulary,
		Priorities: state.Priorities,
		Keys:       state.Keys,
		RelicTypes: relicTypes,
		User:       user,
		Generator:  release.Version,
		Create:     create.values,
		SkillDir:   *skillDir,
		SkipSkill:  *noSkill,
	}
	if force != nil {
		options.Force = *force
	}

	var report agentdocs.Report
	switch subcommand {
	case "status":
		report, err = agentdocs.Status(options)
	case "remove":
		report, err = agentdocs.Remove(options)
	default:
		report, err = agentdocs.Apply(options)
	}
	if err != nil {
		return err
	}

	command := "docs " + subcommand
	if *jsonMode {
		writeResult(stdout, command, report)
		return nil
	}
	for _, artifact := range report.Artifacts {
		if subcommand == "status" {
			fmt.Fprintf(stdout, "%s\t%s\n", artifact.Path, artifact.State)
			continue
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", artifact.Path, artifact.State, artifactAction(artifact))
	}
	return nil
}

// validateSkillFlags rejects the contradictory combination rather than
// silently letting one flag win.
func validateSkillFlags(skillDir string, noSkill bool) error {
	if skillDir != "" && noSkill {
		return core.Errorf(core.CategoryInvocation, "cannot use --skill-dir with --no-skill")
	}
	return nil
}

// artifactAction says what an operation did to one managed file.
//
// An untouched absent file is its own answer rather than "unchanged": a project
// with no guidelines block reading "unchanged" beside the path would say the
// file is already current, which is the opposite of what it means. The JSON
// report has carried the distinction all along in `state`.
func artifactAction(artifact agentdocs.Artifact) string {
	switch {
	case artifact.Written:
		return "written"
	case artifact.State == agentdocs.StateAbsent:
		return "not installed"
	default:
		return "unchanged"
	}
}

// tasksRemoteSetupDescription says where the tasks remote's address came from.
func tasksRemoteSetupDescription(setup gitstore.TasksRemoteSetup) string {
	if setup.Status == "added" {
		return "added from .workbook/config.json"
	}
	if setup.SettingsURL != "" && setup.SettingsURL != setup.URL {
		return "this checkout's own address, kept; the settings give " + setup.SettingsURL
	}
	return "already added"
}

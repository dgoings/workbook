package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/historyvalidation"
	"github.com/dgoings/workbook/internal/projection"
	"github.com/dgoings/workbook/internal/release"
	"github.com/dgoings/workbook/internal/syncloop"
	"github.com/dgoings/workbook/internal/webui"
)

// watcherProbeDeadline bounds every exchange with a watcher. It is short on
// purpose: a command consults one to save roughly half a second, so a slow
// answer is worth abandoning for the inline path rather than waiting on.
//
// It is a variable only so the package's tests can widen it: the tests that
// prove a hand-off happened run an in-process fake watcher beside hundreds of
// parallel tests, and on a saturated CI runner that fake missed fifty
// milliseconds through scheduling alone, which turned a hand-off test into
// an inline publish. Nothing outside TestMain assigns it.
var watcherProbeDeadline = 50 * time.Millisecond

type rebuildResult struct {
	TaskCount  int    `json:"taskCount"`
	RelicCount int    `json:"relicCount"`
	CachePath  string `json:"cachePath"`
	// UnindexedRelics is each relic the rebuild could not index, in relic ID
	// order; it is empty, never absent, when every relic was indexed.
	UnindexedRelics []unindexedRelic `json:"unindexedRelics"`
}

// unindexedRelic is a relic rebuild left out of the cache: its ID, the error
// category, and the reason, without the relic's ID repeated.
type unindexedRelic struct {
	ID       string        `json:"id"`
	Category core.Category `json:"category"`
	Reason   string        `json:"reason"`
}

type helpRequest struct {
	Target []string
}

func Run(ctx context.Context, args []string, cwd string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWithEnvironment(ctx, os.LookupEnv, args, cwd, stdin, stdout, stderr)
}

// runWithEnvironment is Run with the process environment as a parameter, so the
// tests that set WORKBOOK_ACTOR can run beside the hundreds that do not without
// any of them touching the real environment.
func runWithEnvironment(
	ctx context.Context,
	lookupEnv func(string) (string, bool),
	args []string,
	cwd string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	help, handled, helpErr := parseHelpRequest(args)
	if handled {
		if helpErr == nil {
			projectKey := defaultHelpProjectKey
			if len(help.Target) > 0 && help.Target[0] == "relic" {
				projectKey = helpKeyAt(ctx, cwd)
			}
			helpErr = renderCommandHelpFor(stdout, help.Target, projectKey)
		}
		if helpErr != nil {
			writeError(stderr, helpErr, false)
			return core.ExitCode(helpErr)
		}
		return 0
	}

	jsonMode := requestedJSON(args)
	if len(args) == 0 {
		err := core.Errorf(core.CategoryInvocation, "a command is required")
		writeError(stderr, err, false)
		return core.ExitCode(err)
	}

	command := args[0]
	commandArgs := args[1:]
	// A command that does not exist is the first thing wrong with any
	// invocation of it, so it is reported before anything about the
	// environment that command would have run under: somebody who mistyped
	// `udpate` needs to hear that, not that WORKBOOK_ACTOR is unusable.
	if _, known := commandSchemas[command]; !known {
		err := unknownCommandError(command)
		writeError(stderr, err, jsonMode)
		return core.ExitCode(err)
	}
	// version records nothing, like help above, so neither is refused over a
	// time it would never have used.
	if command != "version" {
		if _, _, err := recordedTime(); err != nil {
			writeError(stderr, err, jsonMode)
			return core.ExitCode(err)
		}
	}
	// Who is acting, settled once for the whole command and carried on its
	// context, which is where everything that records an edit reads it from.
	// A value that is set and unusable stops the command here, before anything
	// is read or written: an edit recorded under the checkout's own name instead
	// of the one somebody asked for would be wrong without saying so. Only the
	// two commands that never open a repository are spared it.
	if command != "version" && command != "completion" {
		actorCtx, err := core.WithEnvironmentActor(ctx, lookupEnv)
		if err != nil {
			writeError(stderr, err, jsonMode)
			return core.ExitCode(err)
		}
		ctx = actorCtx
	}
	// A command that fails after its fetch merged something still says so;
	// see fetchWarnings. The board's own fetches are its to report.
	var pending *fetchWarnings
	if command != "serve" {
		ctx, pending = withFetchWarnings(ctx)
	}
	var err error
	switch command {
	case "setup":
		err = runSetup(ctx, commandArgs, cwd, stdin, stdout)
	case "create":
		err = runCreate(ctx, commandArgs, cwd, stdout, stderr)
	case "list":
		err = runList(ctx, commandArgs, cwd, stdout, stderr)
	case "show":
		err = runShow(ctx, commandArgs, cwd, stdout, stderr)
	case "update":
		err = runUpdate(ctx, commandArgs, cwd, stdout, stderr)
	case "delete":
		err = runDelete(ctx, commandArgs, cwd, stdout, stderr)
	case "restore":
		err = runRestore(ctx, commandArgs, cwd, stdout, stderr)
	case "move":
		err = runMove(ctx, commandArgs, cwd, stdout, stderr)
	case "depend":
		err = runDepend(ctx, commandArgs, cwd, stdout, stderr)
	case "free":
		err = runFree(ctx, commandArgs, cwd, stdout, stderr)
	case "next":
		err = runNext(ctx, commandArgs, cwd, stdout, stderr)
	case "rebuild":
		err = runRebuild(ctx, commandArgs, cwd, stdout, stderr)
	case "validate":
		err = runValidate(ctx, commandArgs, cwd, stdout, stderr)
	case "compact":
		err = runCompact(ctx, commandArgs, cwd, stdout, stderr)
	case "move-tasks":
		err = runMoveTasks(ctx, commandArgs, cwd, stdout, stderr)
	case "reset":
		err = runReset(ctx, commandArgs, cwd, stdout, stderr)
	case "version":
		err = runVersion(commandArgs, stdout)
	case "fetch":
		err = runFetch(ctx, commandArgs, cwd, stdout, stderr)
	case "push":
		err = runPush(ctx, commandArgs, cwd, stdout, stderr)
	case "sync":
		err = runSync(ctx, commandArgs, cwd, stdout, stderr)
	case "relic":
		err = runRelic(ctx, commandArgs, cwd, stdin, stdout, stderr)
	case "schema":
		err = runSchema(ctx, commandArgs, cwd, stdin, stdout, stderr)
	case "status":
		err = runStatus(ctx, commandArgs, cwd, stdout, stderr)
	case "priority":
		err = runPriority(ctx, commandArgs, cwd, stdout, stderr)
	case "key":
		err = runKey(ctx, commandArgs, cwd, stdout, stderr)
	case "config":
		err = runConfig(ctx, commandArgs, cwd, stdout, stderr)
	case "docs":
		err = runDocs(ctx, commandArgs, cwd, stdout, stderr)
	case "hooks":
		err = runHooks(ctx, commandArgs, cwd, stdout, stderr)
	case "serve":
		err = runServeWithEnvironment(ctx, lookupEnv, net.Listen, commandArgs, cwd, stdout, stderr)
	case "completion":
		err = runCompletion(commandArgs, stdout)
	default:
		err = unknownCommandError(command)
	}
	if err != nil {
		if pending != nil {
			pending.writeUnsaid(stderr, jsonMode)
		}
		writeCommandError(stderr, err, jsonMode, args)
		return core.ExitCode(err)
	}
	return 0
}

// removedCommands holds a sentence for each command a release took away, said
// after the unknown-command error so a person or a script still using one
// hears where its job went rather than wondering whether the name was
// mistyped. The command itself stays unknown: it is refused exactly as any
// other unknown name is, with the same exit code and usage.
var removedCommands = map[string]string{
	"board": "It was removed; `workbook serve` opens the board in a browser.",
}

// unknownCommandError is the refusal for a command name Workbook does not
// have, naming where a removed command's job went when the name is one.
func unknownCommandError(command string) error {
	if pointer, removed := removedCommands[command]; removed {
		return core.Errorf(core.CategoryInvocation, "unknown command %q. %s", command, pointer)
	}
	return core.Errorf(core.CategoryInvocation, "unknown command %q", command)
}

func runVersion(args []string, stdout io.Writer) error {
	flags := newFlagSet("version")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *jsonMode {
		writeResult(stdout, "version", release.Current())
		return nil
	}
	metadata := release.Current()
	fmt.Fprintf(stdout, "workbook %s (%s)\n", metadata.Version, metadata.Commit)
	return nil
}

func parseHelpRequest(args []string) (helpRequest, bool, error) {
	if len(args) == 0 {
		return helpRequest{}, true, nil
	}
	if args[0] == "-h" || args[0] == "--help" {
		if len(args) == 1 {
			return helpRequest{}, true, nil
		}
		return helpRequest{}, true, core.Errorf(core.CategoryInvocation, "global help accepts no additional arguments")
	}
	if args[0] == "help" {
		return parseExplicitHelpRequest(args[1:])
	}

	if _, exists := commandSchemas[args[0]]; !exists {
		return helpRequest{}, false, nil
	}
	if len(args) >= 2 && (args[1] == "-h" || args[1] == "--help") {
		if len(args) != 2 {
			return helpRequest{}, true, core.Errorf(core.CategoryInvocation, "%s help accepts no additional arguments", args[0])
		}
		return helpRequest{Target: args[:1]}, true, nil
	}
	if len(args) >= 3 && (args[2] == "-h" || args[2] == "--help") {
		if _, exists := commandMetadataFor(args[:2]); exists {
			if len(args) != 3 {
				return helpRequest{}, true, core.Errorf(core.CategoryInvocation, "%s %s help accepts no additional arguments", args[0], args[1])
			}
			return helpRequest{Target: args[:2]}, true, nil
		}
	}
	if hasLocalHelpAlias(args) {
		return helpRequest{}, true, core.Errorf(core.CategoryInvocation, "%s help accepts no additional arguments", args[0])
	}
	return helpRequest{}, false, nil
}

func hasLocalHelpAlias(args []string) bool {
	metadata, optionArgs, exists := commandInvocationMetadata(args)
	if !exists {
		return false
	}
	for index := 0; index < len(optionArgs); index++ {
		argument := optionArgs[index]
		if argument == "--" {
			return false
		}
		name, _, hasValue, isFlag := splitFlag(argument)
		if !isFlag {
			return false
		}
		if name == "h" || name == "help" {
			return true
		}
		kind, known := metadata.optionKind(name)
		if !known {
			return false
		}
		if !hasValue {
			index += optionValueCount(kind)
		}
	}
	return false
}

func parseExplicitHelpRequest(args []string) (helpRequest, bool, error) {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return helpRequest{}, true, core.Errorf(core.CategoryInvocation, "help accepts no flags")
		}
	}
	switch len(args) {
	case 0:
		return helpRequest{}, true, nil
	case 1:
		return helpRequest{Target: args}, true, nil
	case 2:
		if _, exists := commandMetadataFor(args); exists {
			return helpRequest{Target: args}, true, nil
		}
	}
	return helpRequest{}, true, core.Errorf(core.CategoryInvocation, "help accepts a command or one of its subcommands")
}

func runFetch(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("fetch")
	remote := flags.String("remote", "", "fetch from this Git remote instead of the project's tasks remote")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	repository, config, err := openRepositoryFor(ctx, cwd, stderr, *remote, true)
	if err != nil {
		return err
	}
	result, syncErr := repository.Fetch(ctx, config)
	repository.PackMovedRelicRefs(ctx)
	warnings := settleFetchedHistories(ctx, repository, config, result)
	warnings = append(warnings, fetchSharingWarnings(ctx, repository, config, &result)...)
	relicConflicts, relicWarnings := relicReport(ctx, repository, result)
	writeSyncPhaseResultWithConfig(stdout, "fetch", result, result.Conflicts, result.ConfigConflicts, relicConflicts,
		withRelicWarnings(warnings, relicWarnings), *jsonMode,
		func(output io.Writer) {
			writeSyncResult(output, result)
			writeConfigWarning(stderr, result.Config)
			writeWarnings(stderr, warnings)
			writeRelicWarnings(stderr, relicWarnings)
		})
	return syncErr
}

// fetchSharingWarnings answers the claim contract for the commands that
// synchronize and nothing else.
//
// `workbook sync` after a rejected push is the ordinary way a claimant's work
// reaches origin, and it is therefore the ordinary place to learn that the claim
// landed beside somebody else's.
//
// Everything it needs — the projection, the vocabulary and the acting identity —
// is opened only when the fetch actually replayed something, which a
// steady-state synchronization never does. That gate is why the whole feature
// costs a synchronization that reconciles nothing exactly nothing, and it is
// load-bearing: `internal/perf` prices `sync` in Git processes and holds it to a
// budget this would otherwise blow.
//
// A clone with no configured identity, or one whose projection will not open,
// is answered with silence rather than with a failure: this is a remark beside a
// synchronization that succeeded, and nothing about it is worth failing over.
func fetchSharingWarnings(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	fetched *gitstore.SyncResult,
) []core.Warning {
	replayed := false
	for _, entry := range fetched.Tasks {
		if replayedByFetch(entry.Status) {
			replayed = true
			break
		}
	}
	if !replayed {
		return nil
	}
	actor, err := repository.Actor(ctx)
	if err != nil || strings.TrimSpace(actor) == "" {
		return nil
	}
	store, releaseProjection, err := openProjection(ctx, repository, config)
	if err != nil {
		return nil
	}
	defer releaseProjection()
	// All three configured sections, from one read, exactly as the service
	// constructors above open on them. Reading the statuses alone left this
	// service deciding which task IDs are this project's from the founding key
	// in the identity record, so on a project that has added a key the warning
	// beside a replayed task under that key had to be read out of a service
	// that does not think the task is ours.
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return nil
	}
	service := core.Service{
		Config:     config,
		Vocabulary: state.Vocabulary,
		Priorities: state.Priorities,
		Keys:       state.Keys,
		Reader:     store,
		History:    store,
		IDs:        core.CryptoULIDSource{Now: recordedNow},
		Now:        recordedNow,
		Actor:      actor,
	}
	return reconciledSharingWarnings(ctx, service, fetched, "")
}

func runPush(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("push")
	remote := flags.String("remote", "", "push to this Git remote instead of the project's tasks remote")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	repository, config, err := openRepositoryFor(ctx, cwd, stderr, *remote, true)
	if err != nil {
		return letCodePushContinue(ctx, nil, err, stderr)
	}
	result, syncErr := repository.Push(ctx, config)
	warnings := repository.PublicationWarnings()
	if *jsonMode {
		writeResultWithWarnings(stdout, "push", result, warnings)
	} else {
		writeSyncResult(stdout, result)
		writeIdentityWarning(stderr, result.Identity)
		writeConfigWarning(stderr, result.Config)
		writeWarnings(stderr, warnings)
	}
	return letCodePushContinue(ctx, repository, syncErr, stderr)
}

// prePushHookActive reports a `workbook push` run by the managed pre-push
// hook, which sets this before it runs it (gitstore.managedPrePushHook).
func prePushHookActive() bool { return os.Getenv("WORKBOOK_PRE_PUSH_ACTIVE") == "1" }

// letCodePushContinue turns a refusal about where the tasks live into a
// notice when the managed pre-push hook ran this push. A hook is never needed
// for correctness, and a code push must not fail because this checkout has
// not picked up a move, has no access to the tasks repository, or publishes
// to a place the tasks have left: the tasks stay recorded here either way, and
// the notice says what to run. Every other failure still stops the hook, as
// it always has.
func letCodePushContinue(ctx context.Context, repository *gitstore.Repository, err error, stderr io.Writer) error {
	if err == nil || !prePushHookActive() {
		return err
	}
	refusal, found := core.TasksRemoteRefusalOf(err)
	if !found && repository != nil && core.CategoryOf(err) == core.CategoryOperational &&
		repository.TasksRemoteName() != core.DefaultTasksRemote {
		// A tasks repository this checkout cannot reach fails the push with
		// Git's own words; the probe says which repository and what access.
		if _, probeErr := repository.ProbeTasksRemote(ctx); probeErr != nil {
			if probed, ok := core.TasksRemoteRefusalOf(probeErr); ok {
				err, refusal, found = probeErr, probed, true
			}
		}
	}
	if !found {
		return err
	}
	switch refusal.Reason {
	case core.TasksRemoteMoved, core.TasksRemoteMissing, core.TasksRemoteNotRead, core.TasksRemoteUnreachable,
		core.TasksRemoteNotMoved, core.TasksRemotePublishedAfterMove:
	default:
		return err
	}
	fmt.Fprintf(stderr, "workbook: %s\n", err.Error())
	next := "the tasks were not published"
	if refusal.Command != "" {
		next += "; run " + refusal.Command + ", then workbook push"
	}
	fmt.Fprintf(stderr, "workbook: the code push goes ahead; %s\n", next)
	return nil
}

func runSync(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("sync")
	jsonMode := flags.Bool("json", false, "emit JSON")
	watch := flags.Bool("watch", false, "synchronize continuously until interrupted")
	interval := flags.String("interval", "", "time between synchronizations while watching")
	status := flags.Bool("status", false, "report whether a watcher is running for this repository")
	remote := flags.String("remote", "", "synchronize with this Git remote instead of the project's tasks remote")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *watch && *status {
		return core.Errorf(core.CategoryInvocation, "sync accepts --watch or --status, not both")
	}
	if *interval != "" && !*watch {
		return core.Errorf(core.CategoryInvocation, "sync --interval requires --watch")
	}
	if *remote != "" && (*watch || *status) {
		return core.Errorf(core.CategoryInvocation,
			"sync --remote synchronizes once; a watcher always uses the project's tasks remote")
	}
	repository, config, err := openRepositoryFor(ctx, cwd, stderr, *remote, true)
	if err != nil {
		return err
	}
	if *status {
		return runSyncStatus(repository, stdout, *jsonMode)
	}
	if *watch {
		return runSyncWatch(ctx, repository, config, *interval, stdout, stderr, *jsonMode)
	}

	result, syncErr := repository.Sync(ctx, config)
	repository.PackMovedRelicRefs(ctx)
	warnings := settleFetchedHistories(ctx, repository, config, result.Fetch)
	warnings = append(warnings, fetchSharingWarnings(ctx, repository, config, &result.Fetch)...)
	warnings = append(warnings, repository.PublicationWarnings()...)
	relicConflicts, relicWarnings := relicReport(ctx, repository, result.Fetch)
	writeSyncPhaseResultWithConfig(stdout, "sync", result, result.Fetch.Conflicts, result.Fetch.ConfigConflicts,
		relicConflicts, withRelicWarnings(warnings, relicWarnings), *jsonMode,
		func(output io.Writer) {
			writeSyncRunResult(output, result)
			writeIdentityWarning(stderr, result.Identity)
			writeConfigWarning(stderr, result.Config)
			writeWarnings(stderr, warnings)
			writeRelicWarnings(stderr, relicWarnings)
		})
	return syncErr
}

// watcherStatusResult reports what `sync --status` found. It answers even when
// no watcher is running, because "nothing is running" is the ordinary state and
// a caller has to be able to tell it from a failure to look.
type watcherStatusResult struct {
	Running    bool            `json:"running"`
	PID        int             `json:"pid,omitempty"`
	IntervalMS int64           `json:"intervalMs,omitempty"`
	LastSyncAt string          `json:"lastSyncAt,omitempty"`
	LastSyncOK bool            `json:"lastSyncOk,omitempty"`
	LastError  string          `json:"lastSyncError,omitempty"`
	Conflicts  []core.Conflict `json:"conflicts,omitempty"`
	// RelicConflicts are the relic conflicts the watcher holds, in the shape a
	// command's relicConflict list gives them. The watcher keeps no body text
	// and the status reads none, so a body conflict names each version's blob
	// and size without its text; a relic command on that relic shows the
	// texts.
	RelicConflicts []core.RelicConflict `json:"relicConflicts,omitempty"`
	// IgnoredRefs carries what the watcher's last synchronization skipped under
	// origin's task namespace, so asking a watcher what it has been doing
	// reports it the same way a foreground fetch does.
	IgnoredRefs []gitstore.IgnoredRef `json:"ignoredRefs,omitempty"`
}

func runSyncStatus(repository *gitstore.Repository, stdout io.Writer, jsonMode bool) error {
	result := watcherStatusResult{}
	client, err := syncloop.Dial(repository.CommonGitDir, watcherProbeDeadline)
	if err == nil {
		defer client.Close()
		if status, statusErr := client.Status(); statusErr == nil {
			result.Running = true
			result.PID = status.PID
			result.IntervalMS = status.IntervalMS
			result.LastSyncAt = status.LastSyncAt.Format(time.RFC3339)
			result.LastSyncOK = status.LastSyncOK
			result.LastError = status.LastError
			result.IgnoredRefs = status.IgnoredRefs
			for _, entry := range status.Conflicts {
				result.Conflicts = append(result.Conflicts, entry.Conflict)
			}
			for _, entry := range status.RelicConflicts {
				result.RelicConflicts = append(result.RelicConflicts, entry.RelicConflict)
			}
			// The comment-removed reports it holds for the next command on
			// their task are listed too, by their type.
			for _, entry := range status.Notices {
				result.Conflicts = append(result.Conflicts, entry.Conflict)
			}
		}
	}

	if jsonMode {
		writeResult(stdout, "sync", result)
		return nil
	}
	if !result.Running {
		fmt.Fprintln(stdout, "No sync watcher is running for this repository.")
		return nil
	}
	fmt.Fprintf(stdout, "Sync watcher running (pid %d), every %s.\n", result.PID, time.Duration(result.IntervalMS)*time.Millisecond)
	if result.LastSyncOK {
		fmt.Fprintf(stdout, "Last synchronized %s.\n", result.LastSyncAt)
	} else {
		fmt.Fprintf(stdout, "Last synchronization failed: %s\n", result.LastError)
	}
	// What the watcher skipped is reported the way a foreground fetch reports
	// it, because asking a watcher what it has been doing is the only way to
	// hear about a poisoned namespace nobody was present for.
	// A watcher synchronizes with the project's tasks remote, which this
	// handle names too. Its status carries the refs it skipped but no remote.
	writeIgnoredRefs(stdout, repository.TasksRemoteName(), result.IgnoredRefs)
	if len(result.Conflicts) > 0 {
		writeConflicts(stdout, result.Conflicts)
	}
	writeRelicConflicts(stdout, result.RelicConflicts)
	return nil
}

// parseSyncInterval validates a --interval value. It lives apart from
// runSyncWatch so the check can be tested without starting a watcher.
func parseSyncInterval(interval string) (time.Duration, error) {
	parsed, err := parseDuration(interval)
	if errors.Is(err, errNonPositiveDuration) {
		return 0, core.Errorf(core.CategoryInvocation, "sync --interval must be positive")
	}
	if err != nil {
		return 0, core.Wrap(core.CategoryInvocation, "sync --interval must be a duration such as 5s", err)
	}
	return parsed, nil
}

func runSyncWatch(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	interval string,
	stdout, stderr io.Writer,
	jsonMode bool,
) error {
	every := syncloop.DefaultInterval
	if interval != "" {
		parsed, err := parseSyncInterval(interval)
		if err != nil {
			return err
		}
		every = parsed
	}
	// Closed when the watcher returns, not when it starts: syncloop.Run reads
	// and writes this projection for the life of the process.
	store, releaseProjection, err := openLongLivedProjection(ctx, repository, config, stderr)
	if err != nil {
		return err
	}
	defer releaseProjection()

	// The watcher reports to stderr, leaving stdout free for the terminating
	// result. --json changes only that final document, not the running report.
	err = syncloop.Run(ctx, syncloop.Options{
		CommonGitDir: repository.CommonGitDir,
		Repository:   repository,
		Config:       config,
		Projection:   store,
		Interval:     every,
		Stderr:       stderr,
	})
	if errors.Is(err, syncloop.ErrWatcherLive) {
		return core.Errorf(core.CategoryOperational, "a sync watcher is already running for this repository")
	}
	if err != nil {
		return err
	}
	if jsonMode {
		writeResult(stdout, "sync", watcherStoppedResult{Stopped: true})
	} else {
		fmt.Fprintln(stdout, "Sync watcher stopped.")
	}
	return nil
}

type watcherStoppedResult struct {
	Stopped bool `json:"stopped"`
}

func runHooks(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	subcommand, args, err := requiredFirstArgument("hooks", "hook command", args)
	if err != nil {
		return err
	}
	if subcommand != "install" {
		return core.Errorf(core.CategoryInvocation, "unknown hooks command %q", subcommand)
	}
	flags := newFlagSet("hooks", subcommand)
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	repository, _, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	if tasksOnly, err := repository.TasksOnly(ctx); err != nil {
		return err
	} else if tasksOnly {
		return gitstore.TasksOnlyUnavailable("workbook hooks install",
			"the managed pre-push hook runs when somebody pushes code, and nobody pushes code from this folder")
	}
	result, err := repository.InstallHooks(ctx)
	if err != nil {
		return err
	}
	if *jsonMode {
		writeResult(stdout, "hooks install", result)
	} else {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", result.Hook, result.Status, result.Path)
	}
	return nil
}

func runCreate(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	title, args, err := requiredFirstArgument("create", "title", args)
	if err != nil {
		return err
	}
	flags := newFlagSet("create")
	description := flags.String("description", "", "task description")
	status := flags.String("status", "", "task status")
	priority := flags.String("priority", "", "task priority")
	key := flags.String("key", "", "mint the task under this key")
	due := flags.String("due", "", "due date: YYYY-MM-DD, today, tomorrow, or +Nd")
	var labels stringListValue
	flags.Var(&labels, "label", "task label")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}

	if strings.TrimSpace(title) == "" {
		return core.Errorf(core.CategoryValidation, "title is required")
	}
	// Resolved before anything is opened, against the day the change is
	// recorded on — today, or WORKBOOK_NOW's day when a migration sets it: the
	// operation records only the absolute date, and the confirmation names it.
	dueDate, changes, err := createDue(flags, *due)
	if err != nil {
		return err
	}
	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutate(ctx, "", func(ctx context.Context) (core.MutationResult, error) {
		return session.service.CreateMutation(ctx, core.CreateInput{
			Title:       title,
			Description: *description,
			Status:      core.Status(*status),
			Priority:    core.Priority(*priority),
			Labels:      labels.values,
			Key:         namedProjectKey(*key),
			Due:         dueDate,
		})
	})
	return writeThreadMutationOutcome(stdout, stderr, "create", session, result, err, *jsonMode, changes)
}

// createDue resolves create's --due, when it was given, and the line the
// confirmation reports it with.
func createDue(flags *commandFlagSet, value string) (string, []core.FieldChange, error) {
	if !flagGiven(flags, "due") {
		return "", nil, nil
	}
	resolved, err := core.ResolveDueDate(value, recordedToday())
	if err != nil {
		return "", nil, err
	}
	return resolved, []core.FieldChange{{Field: "due", Kind: core.ChangeSet, To: resolved}}, nil
}

// flagGiven reports whether a flag was given at all, empty value included.
func flagGiven(flags *commandFlagSet, name string) bool {
	given := false
	flags.Visit(func(visited *flag.Flag) {
		if visited.Name == name {
			given = true
		}
	})
	return given
}

func runList(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("list")
	status := flags.String("status", "", "task status")
	priority := flags.String("priority", "", "task priority")
	key := flags.String("key", "", "only tasks whose ID carries this key")
	label := flags.String("label", "", "task label")
	find := flags.String("find", "", "only tasks whose title or description contains every word, or whose ID one starts")
	all := flags.Bool("all", false, "include tombstoned tasks")
	overdue := flags.Bool("overdue", false, "only overdue tasks")
	dueBefore := flags.String("due-before", "", "only tasks due before this date")
	order := flags.String("sort", "", "order the list: due")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	// A string flag parsed by hand, as runNext's --limit is, so flags.go keeps
	// declaring it as a `<text>` string option and the refusal names the
	// command rather than the flag package. flags.Visit checks whether --find
	// was given at all, for the same reason runNext's does: --find= would
	// otherwise slip past as "not given" rather than "given, empty".
	found := false
	flags.Visit(func(visited *flag.Flag) {
		if visited.Name == "find" {
			found = true
		}
	})
	if found && len(core.FindTerms(*find)) == 0 {
		return core.Errorf(core.CategoryInvocation, "list --find needs at least one word")
	}

	service, releaseProjection, err := openReadService(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	defer releaseProjection()
	filter := core.ListFilter{Label: *label, Find: *find, All: *all, Key: namedProjectKey(*key),
		Overdue: *overdue, Sort: core.ListSort(*order)}
	if flagGiven(flags, "sort") && filter.Sort == core.ListSortBoard {
		return core.Errorf(core.CategoryInvocation, "list --sort needs an order: due")
	}
	// --due-before takes every form --due does, resolved against this
	// machine's real today, as overdue is, so `--due-before +7d` is the coming
	// week. It is a reading, so WORKBOOK_NOW does not move it.
	if flagGiven(flags, "due-before") {
		resolved, err := core.ResolveDueDate(*dueBefore, time.Now())
		if err != nil {
			return err
		}
		filter.DueBefore = resolved
	}
	if *status != "" {
		value := core.Status(*status)
		filter.Status = &value
	}
	if *priority != "" {
		value := core.Priority(*priority)
		filter.Priority = &value
	}
	tasks, err := service.List(ctx, filter)
	if err != nil {
		return err
	}
	warnings := append(statusFilterWarnings(service, filter), priorityFilterWarnings(service, filter)...)
	warnings = append(warnings, newerWriterWarnings(tasks)...)
	damaged, err := damagedTaskWarnings(ctx, service.Reader, service.Config)
	if err != nil {
		return err
	}
	warnings = append(warnings, damaged...)
	if *jsonMode {
		writeResultWithWarnings(stdout, "list", tasks, warnings)
	} else {
		if err := writeList(stdout, tasks); err != nil {
			return core.Wrap(core.CategoryOperational, "render list", err)
		}
		writeWarnings(stderr, warnings)
	}
	return nil
}

// statusFilterWarnings says what a status filter turned out to select, when
// that is not what the caller typed.
//
// A filter that resolves to nothing never reaches here: List refuses it, so
// that caller is told by an error naming the value rather than by a warning
// over an empty table nobody could tell from an empty column. What is left is
// the forwarded case, where tasks did come back but are not stored under the
// value that was asked for, and only a warning can say so.
func statusFilterWarnings(service core.Service, filter core.ListFilter) []core.Warning {
	if filter.Status == nil {
		return nil
	}
	resolution := service.ResolveStatusFilter(*filter.Status)
	if !resolution.Forwarded {
		return nil
	}
	// The verb belongs to the one hop it describes, and the end of the chain
	// gets its own clause; see statusChainClause. Pairing the first hop's verb
	// with the last hop's destination reported a rename that never happened.
	return []core.Warning{{
		Code: core.WarningStatusFilter,
		Message: fmt.Sprintf("no status %q in this project's vocabulary; it was %s %q%s, and %q is what was listed",
			resolution.Requested, forwardingVerb(resolution.Operation), resolution.Via,
			statusChainClause(resolution.Via, resolution.Resolved), resolution.Resolved),
	}}
}

// forwardingVerb names how a status or priority stopped being live, in the
// voice a message about the value somebody typed reads in.
func forwardingVerb(operation core.ConfigOperationType) string {
	if operation == core.ConfigStatusRemove || operation == core.ConfigPriorityRemove {
		return "removed into"
	}
	return "renamed to"
}

// priorityFilterWarnings says what a priority filter turned out to select,
// when that is not what the caller typed. It reads exactly like
// statusFilterWarnings: a filter that resolves to nothing never reaches here,
// because List refuses it before runList gets to warnings, so this only ever
// reports the forwarded case — a filter that had to be resolved through a
// rename or a removal.
func priorityFilterWarnings(service core.Service, filter core.ListFilter) []core.Warning {
	if filter.Priority == nil {
		return nil
	}
	resolution := service.ResolvePriorityFilter(*filter.Priority)
	if !resolution.Forwarded {
		return nil
	}
	// The verb belongs to the one hop it describes, and the end of the chain
	// gets its own clause; see priorityChainClause. Pairing the first hop's
	// verb with the last hop's destination reported a rename that never
	// happened.
	return []core.Warning{{
		Code: core.WarningPriorityFilter,
		Message: fmt.Sprintf("no priority %q in this project's vocabulary; it was %s %q%s, and %q is what was listed",
			resolution.Requested, forwardingVerb(resolution.Operation), resolution.Via,
			priorityChainClause(resolution.Via, resolution.Resolved), resolution.Resolved),
	}}
}

// priorityChainClause is statusChainClause's mirror for priorities: it says
// where a chain ends when that is not where its first hop went, for the same
// reason statusChainClause exists — Forwarding answers about one hop only, so
// pairing that hop's verb with the chain's final destination would describe a
// change nobody made.
func priorityChainClause(via, resolved core.Priority) string {
	if resolved == "" || resolved == via {
		return ""
	}
	return fmt.Sprintf(", which now resolves to %q", resolved)
}

func runShow(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	id, args, err := requiredFirstArgument("show", "task ID", args)
	if err != nil {
		return err
	}
	compare, args, comparing, err := takePairOption("show", "compare", args)
	if err != nil {
		return err
	}
	flags := newFlagSet("show")
	history := flags.Bool("history", false, "list this task's changes")
	limit := flags.String("limit", "", "show this many recent changes")
	all := flags.Bool("all", false, "show every change")
	getAttachment := flags.String("get-attachment", "", "write this attachment's bytes")
	out := flags.String("out", "", "write the attachment to this file")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	attachment, writingAttachment, err := validateAttachmentOutput(flags, comparing, *getAttachment, *out)
	if err != nil {
		return err
	}
	if writingAttachment {
		return runShowAttachment(ctx, cwd, id, attachment, stdout, stderr)
	}

	options := core.ShowOptions{History: *history, All: *all}
	if comparing {
		options.Compare = &core.ComparePoints{From: compare[0], To: compare[1]}
	}
	if *limit != "" {
		parsed, err := strconv.Atoi(*limit)
		if err != nil || parsed < 1 {
			return core.Errorf(core.CategoryInvocation, "show --limit must be a positive whole number")
		}
		options.Limit = parsed
	}
	if err := validateHistoryOptions(flags, options); err != nil {
		return err
	}

	service, releaseProjection, err := openReadServiceAsReader(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	defer releaseProjection()
	detail, err := service.ShowDetail(ctx, id, options)
	if err != nil {
		return err
	}
	warnings := newerWriterTaskWarnings(detail.Task)
	relics, relicWarnings, err := taskRelicLinks(ctx, service, detail.Task.ID)
	if err != nil {
		return err
	}
	detail.Relics = relics
	warnings = append(warnings, relicWarnings...)
	damaged, err := damagedTaskWarnings(ctx, service.Reader, service.Config)
	if err != nil {
		return err
	}
	warnings = append(warnings, damaged...)
	if *jsonMode {
		writeResultWithWarnings(stdout, "show", detail, warnings)
	} else {
		writeShowDetail(stdout, detail)
		writeWarnings(stderr, warnings)
	}
	return nil
}

// validateHistoryOptions rejects windowing flags that would silently do
// nothing, so a caller who asked for ten changes and got a plain task never has
// to wonder which flag it ignored.
func validateHistoryOptions(flags *commandFlagSet, options core.ShowOptions) error {
	if options.History {
		if options.Limit > 0 && options.All {
			return core.Errorf(core.CategoryInvocation, "cannot use --limit with --all")
		}
		return nil
	}
	var offending error
	flags.Visit(func(visited *flag.Flag) {
		if visited.Name == "limit" || visited.Name == "all" {
			offending = core.Errorf(core.CategoryInvocation, "show --%s requires --history", visited.Name)
		}
	})
	return offending
}

func runUpdate(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	id, args, err := requiredFirstArgument("update", "task ID", args)
	if err != nil {
		return err
	}
	flags := newFlagSet("update")
	title := flags.String("title", "", "task title")
	description := flags.String("description", "", "task description")
	status := flags.String("status", "", "task status")
	priority := flags.String("priority", "", "task priority")
	var labels stringListValue
	flags.Var(&labels, "label", "replacement task label")
	clearLabels := flags.Bool("clear-labels", false, "replace labels with an empty set")
	due := flags.String("due", "", "due date: YYYY-MM-DD, today, tomorrow, or +Nd")
	clearDue := flags.Bool("clear-due", false, "remove the due date")
	thread := registerThreadFlags(flags)
	var assign stringListValue
	flags.Var(&assign, "assign", "assign to self, an email, or either with /label")
	var unassign stringListValue
	flags.Var(&unassign, "unassign", "withdraw that assignment")
	force := flags.Bool("force", false, "assign beside an assignment somebody else holds")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if labels.set && *clearLabels {
		return core.Errorf(core.CategoryInvocation, "cannot use --label with --clear-labels")
	}
	dueGiven := flagGiven(flags, "due")
	if dueGiven && *clearDue {
		return core.Errorf(core.CategoryInvocation, "cannot use --due with --clear-due")
	}
	request, err := thread.read(flags)
	if err != nil {
		return err
	}
	assignment, err := assignmentIntent(assign, unassign, *force)
	if err != nil {
		return err
	}

	input := core.UpdateInput{}
	flags.Visit(func(visited *flag.Flag) {
		switch visited.Name {
		case "title":
			input.Title = title
		case "description":
			input.Description = description
		case "status":
			value := core.Status(*status)
			input.Status = &value
		case "priority":
			value := core.Priority(*priority)
			input.Priority = &value
		}
	})
	if labels.set {
		input.Labels = &labels.values
	} else if *clearLabels {
		empty := []string{}
		input.Labels = &empty
	}
	// Resolved before the repository is opened, against the day the change is
	// recorded on, as create's is, so the operation records only an absolute
	// date.
	if dueGiven {
		resolved, err := core.ResolveDueDate(*due, recordedToday())
		if err != nil {
			return err
		}
		input.Due = &resolved
	} else if *clearDue {
		cleared := ""
		input.Due = &cleared
	}

	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	// The assignment is resolved out here, because `self` is a question about
	// this repository's identity rather than about the task: the session knows
	// the answer as soon as it is open, and nothing the fetch brings down can
	// change it.
	if assignment != nil {
		change, err := assignment.change(session.service.ActorFor(ctx))
		if err != nil {
			return err
		}
		input.Assignments = []core.AssignmentChange{change}
	}
	// The thread intents are resolved inside the mutation rather than before
	// it, so the identifiers a caller typed are matched against the thread the
	// pack will actually apply to — the one the session's fetch just settled —
	// and so that what the outcome reports having removed is what was there.
	var changes []core.FieldChange
	result, err := session.mutate(ctx, id, func(ctx context.Context) (core.MutationResult, error) {
		resolved, described, err := request.resolve(ctx, session.service, id)
		if err != nil {
			return core.MutationResult{}, err
		}
		changes = described
		input.Comments = resolved.comments
		input.Attachments = resolved.attachments
		// The confirmation names the date the update resolved to, and what it
		// replaced, the way the change log will.
		if input.Due != nil {
			before, err := session.service.Show(ctx, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			if before.Due != *input.Due {
				changes = append(changes, core.FieldChange{Field: "due", Kind: core.ChangeSet, From: before.Due, To: *input.Due})
			}
		}
		return session.service.UpdateMutation(ctx, id, input)
	})
	if err != nil {
		err = assignmentRefusal(err, "assign it to yourself beside them with --force, or pick another task")
	} else {
		result.Warnings = append(result.Warnings, assignmentSharingWarnings(result)...)
		result.Warnings = append(result.Warnings,
			reconciledSharingWarnings(ctx, session.service, session.fetched, reportedSharing(result))...)
	}
	return writeThreadMutationOutcome(stdout, stderr, "update", session, result, err, *jsonMode, changes)
}

// assignmentRequest is what the command line asked about assignment, before the
// acting identity is known. `self` cannot be resolved until a session has one,
// and the flags are parsed before a repository is opened.
type assignmentRequest struct {
	// who is the value as typed: self, an email address, or either followed by
	// /label.
	who string
	// remove turns the request into a withdrawal.
	remove bool
	// force records the assignment beside an assignment somebody else holds
	// rather than refusing.
	force bool
}

// selfAssignee is the word an agent uses instead of spelling out an identity it
// would only get wrong. It is not a valid principal — no at sign — so it can
// never collide with a real address.
const selfAssignee = "self"

// assignmentIntent reads the assignment flags, refusing the combinations that
// have no single meaning.
//
// One assignment per invocation, and never an addition and a withdrawal
// together. Both restrictions exist because the alternative is a command whose
// outcome depends on the order two flags were typed in: assignments are a set,
// so `--unassign self/impl-1 --assign self/impl-1` has no defensible answer,
// and a caller who means to hand work over says so in two commands that each
// report what they did. Nothing is lost — both are one pack either way — and a
// person who really wants several assignments runs the verb several times.
func assignmentIntent(assign, unassign stringListValue, force bool) (*assignmentRequest, error) {
	switch {
	case assign.set && unassign.set:
		return nil, core.Errorf(core.CategoryInvocation, "update accepts --assign or --unassign, not both")
	case len(assign.values) > 1:
		return nil, core.Errorf(core.CategoryInvocation, "update accepts --assign once")
	case len(unassign.values) > 1:
		return nil, core.Errorf(core.CategoryInvocation, "update accepts --unassign once")
	case force && !assign.set:
		return nil, core.Errorf(core.CategoryInvocation, "update --force requires --assign")
	case assign.set:
		return newAssignmentRequest(assign.values[0], false, force)
	case unassign.set:
		return newAssignmentRequest(unassign.values[0], true, false)
	default:
		return nil, nil
	}
}

// newAssignmentRequest refuses an empty value here rather than deeper, so that
// a flag typed with nothing after it is answered as the argument error it is,
// before a repository is opened and while the message can still name the flag.
func newAssignmentRequest(who string, remove, force bool) (*assignmentRequest, error) {
	if strings.TrimSpace(who) == "" {
		return nil, core.Errorf(core.CategoryInvocation, "update assignment must not be blank")
	}
	return &assignmentRequest{who: who, remove: remove, force: force}, nil
}

// change resolves the request against the acting identity.
//
// `self` is expanded here rather than left to core, because the label form has
// to be assembled: `self/impl-1` is this repository's `user.email` followed by
// that agent's label, and core is handed the finished value. A bare `self`
// still becomes the empty value core reads as "the acting identity", so a clone
// with no configured identity meets core's own refusal, which explains why an
// assignment needs one.
func (request assignmentRequest) change(actor string) (core.AssignmentChange, error) {
	change := core.AssignmentChange{Remove: request.remove, OnlyIfUnheld: !request.remove && !request.force}
	who := request.who
	switch {
	case who == selfAssignee:
		return change, nil
	case strings.HasPrefix(who, selfAssignee+"/"):
		if strings.TrimSpace(actor) == "" {
			return core.AssignmentChange{}, core.Errorf(
				core.CategoryValidation,
				"cannot resolve %q: this repository has no configured identity",
				who,
			)
		}
		change.To = actor + strings.TrimPrefix(who, selfAssignee)
		return change, nil
	default:
		change.To = who
		return change, nil
	}
}

// assignmentRefusal restates core's claim refusal in the command line's voice.
//
// Core names the task and everybody who already holds it, which is the part
// only it can know; only the command line knows which flag proceeds anyway, and
// a refusal an agent meets has to say what to do next rather than only what
// went wrong. Every other failure is passed through untouched.
func assignmentRefusal(err error, advice string) error {
	var typed *core.Error
	if !errors.As(err, &typed) || typed.Category != core.CategoryAssigned {
		return err
	}
	return core.Errorf(core.CategoryAssigned, "%s; %s", typed.Message, advice)
}

// assignmentSharingWarnings says that a recorded assignment landed beside
// somebody else's.
//
// It is a warning rather than a refusal because the assignment is recorded:
// either --force asked for exactly this, or the fetch this command ran first
// brought down a claim that the caller then joined, which the design calls a
// spike and a meaningful outcome rather than an error. Saying nothing would
// leave an agent believing it holds the task alone.
func assignmentSharingWarnings(result core.MutationResult) []core.Warning {
	if len(result.Others) == 0 {
		return nil
	}
	return []core.Warning{sharedAssignmentWarning(result.Task.ID, result.Others)}
}

// reportedSharing names the task a mutation's own result already spoke about,
// so the reconcile pass does not say it twice — and names nothing when the
// result had nothing to say.
//
// The distinction is the whole of it. `Others` is populated only by an update
// that carried an assignment, so a command that changed something else entirely
// reports no sharing at all, and treating its task as already-reported silenced
// both channels at once. The command that closed that hole is the ordinary one:
// `update <id> --status in-progress` is what the documentation tells an agent
// to run after claiming, so it is exactly the command most likely to be the one
// performing the reconcile — on precisely the task whose claim lost the race,
// which no later command would ever mention, because by then there is nothing
// left to reconcile.
func reportedSharing(result core.MutationResult) string {
	if len(result.Others) == 0 {
		return ""
	}
	return result.Task.ID
}

// sharedAssignment adds the warning the command line prints when an assignment
// lands beside somebody else's, so a reader assigning from the board hears what
// an agent assigning from a terminal hears.
//
// It is the same channel and the same words: the board draws a mutation's
// warnings under the panel the change was made in, and this is the one warning
// an assignment can produce. Others is populated only by a mutation that carried
// an assignment, so a result with nothing to say is returned untouched.
func sharedAssignment(result core.MutationResult) core.MutationResult {
	if len(result.Others) == 0 {
		return result
	}
	result.Warnings = append(result.Warnings, sharedAssignmentWarning(result.Task.ID, result.Others))
	return result
}

func sharedAssignmentWarning(taskID string, others []core.Assignment) core.Warning {
	held := make([]string, 0, len(others))
	for _, assignment := range others {
		held = append(held, singleLine(assignment.Value()))
	}
	return core.Warning{
		Code:    core.WarningAssignmentShared,
		Message: "task " + taskID + " is also assigned to " + strings.Join(held, ", "),
	}
}

// replayedByFetch reports that a fetch replayed this clone's own operations onto
// origin's tip, which is the one outcome that can turn a claim into a shared
// one behind the claimant's back.
//
// It is deliberately narrower than "the fetch moved this task". A fast-forward
// carries no local work: nothing of this clone's was rebased, and the assignment
// that arrived is somebody else's news, told by the next command that reads the
// task. A reconcile is the design's own sentence — the push lost, reconcile
// replays, and the post-replay state shows the other assignment — and it is also
// what keeps this off the hot path, since a steady-state synchronization
// reconciles nothing and therefore asks nothing. Adopting a teammate's
// checkpoint with local operations replayed onto it is the same replay.
func replayedByFetch(status gitstore.SyncStatus) bool {
	return status == gitstore.SyncReconciled || status == gitstore.SyncAdoptedReplayed
}

// reconciledSharingWarnings names the tasks this identity turns out to share,
// among the ones a fetch just moved.
//
// This is the half of the claim contract no single command can answer for
// itself. A claim that loses the push race is durable locally and replayed onto
// origin's tip by the next fetch, and that fetch is the first moment this clone
// can see the assignment that beat it. The mutation that recorded the claim
// cannot say so — when it ran, the other assignment did not exist here — so the
// synchronization that reconciles it does, and the contract holds whichever of
// the two the claimant is looking at.
//
// The scope is deliberately narrow. Only tasks this fetch moved, and only where
// this identity holds the task and another principal does too: a shared task
// nobody touched is not news, a fetch that changed nothing says nothing, and a
// task whose sharing the caller's own result already reported is skipped rather
// than reported twice.
//
// A task the fetch moved but the projection cannot serve is passed over in
// silence. Whatever is wrong with it is reported by the phase that met it, and a
// second complaint about an assignment nobody could read would only crowd out
// the first.
func reconciledSharingWarnings(
	ctx context.Context,
	service core.Service,
	fetched *gitstore.SyncResult,
	reported string,
) []core.Warning {
	actor := service.ActorFor(ctx)
	if fetched == nil || strings.TrimSpace(actor) == "" {
		return nil
	}
	var warnings []core.Warning
	for _, entry := range fetched.Tasks {
		if !replayedByFetch(entry.Status) || entry.TaskID == reported {
			continue
		}
		task, err := service.Show(ctx, entry.TaskID)
		if err != nil {
			continue
		}
		if !core.HeldBy(task.Assignments, actor) {
			continue
		}
		others := core.AssignmentsHeldByOthers(task.Assignments, actor)
		if len(others) == 0 {
			continue
		}
		warnings = append(warnings, sharedAssignmentWarning(task.ID, others))
	}
	return warnings
}

func runDelete(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	id, args, err := requiredFirstArgument("delete", "task ID", args)
	if err != nil {
		return err
	}
	flags := newFlagSet("delete")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}

	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutate(ctx, id, func(ctx context.Context) (core.MutationResult, error) {
		return session.service.DeleteMutation(ctx, id, core.DeleteInput{})
	})
	return writeMutationOutcome(stdout, stderr, "delete", session, result, err, *jsonMode)
}

func runRestore(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	id, args, err := requiredFirstArgument("restore", "task ID", args)
	if err != nil {
		return err
	}
	flags := newFlagSet("restore")
	into := flags.String("into", "", "restore into this status")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	destination, err := restoreInto(flags, *into)
	if err != nil {
		return err
	}

	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutate(ctx, id, func(ctx context.Context) (core.MutationResult, error) {
		return session.service.RestoreMutation(ctx, id, core.RestoreInput{Into: destination})
	})
	return writeMutationOutcome(stdout, stderr, "restore", session, result, err, *jsonMode)
}

// restoreInto reads --into, refusing an empty one.
//
// Core reads an empty destination as "none named", so an explicitly blank
// --into that reached it would restore the task into the status it was deleted
// from and say nothing about the flag the caller typed.
func restoreInto(flags *commandFlagSet, value string) (core.Status, error) {
	var offending error
	flags.Visit(func(visited *flag.Flag) {
		if visited.Name == "into" && value == "" {
			offending = core.Errorf(core.CategoryInvocation, "restore --into requires a status")
		}
	})
	return core.Status(value), offending
}

func runMove(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	id, args, err := requiredFirstArgument("move", "task ID", args)
	if err != nil {
		return err
	}
	flags := newFlagSet("move")
	before := flags.String("before", "", "move before task ID")
	after := flags.String("after", "", "move after task ID")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if (*before == "") == (*after == "") {
		return core.Errorf(core.CategoryInvocation, "move requires exactly one of --before or --after")
	}
	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutate(ctx, id, func(ctx context.Context) (core.MutationResult, error) {
		return session.service.MoveMutation(ctx, id, core.MoveInput{Before: *before, After: *after})
	})
	return writeMutationOutcome(stdout, stderr, "move", session, result, err, *jsonMode)
}

func runDepend(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	return runDependencyMutation(ctx, "depend", args, cwd, stdout, stderr)
}

func runFree(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	return runDependencyMutation(ctx, "free", args, cwd, stdout, stderr)
}

func runDependencyMutation(ctx context.Context, command string, args []string, cwd string, stdout, stderr io.Writer) error {
	ids, args, err := requiredArguments(command, []string{"task ID", "dependency task ID"}, args)
	if err != nil {
		return err
	}
	flags := newFlagSet(command)
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	session, err := openTaskSession(ctx, cwd, *noSync, true, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	result, err := session.mutate(ctx, ids[0], func(ctx context.Context) (core.MutationResult, error) {
		if command == "depend" {
			return session.service.DependMutation(ctx, ids[0], ids[1])
		}
		return session.service.FreeMutation(ctx, ids[0], ids[1])
	})
	return writeMutationOutcome(stdout, stderr, command, session, result, err, *jsonMode)
}

func runNext(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("next")
	any := flags.Bool("any", false, "include tasks somebody else is assigned to")
	claim := flags.Bool("claim", false, "assign the chosen task to yourself and publish it")
	limitText := flags.String("limit", "", "offer up to this many eligible tasks, in next's order")
	noSync := flags.Bool("no-sync", false, "skip synchronizing task refs with the tasks remote (origin unless configured)")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *any && *claim {
		// Claiming a task another principal holds is exactly what the claim
		// path refuses, so the two flags together describe a command that would
		// pick a task only to refuse to record it.
		return core.Errorf(core.CategoryInvocation, "next accepts --any or --claim, not both")
	}
	// A string flag parsed by hand, as runShow's --limit and runKeyLog's --limit
	// are, so flags.go keeps declaring it as a `<n>` string option and the
	// refusal names the command rather than the flag package. flags.Visit checks
	// whether --limit was given at all, for the same reason runKeyLog's does:
	// --limit= would otherwise slip past as "not given".
	limited := false
	flags.Visit(func(visited *flag.Flag) {
		if visited.Name == "limit" {
			limited = true
		}
	})
	if limited && *claim {
		// A claim takes one task; a list of candidates is a different question.
		return core.Errorf(core.CategoryInvocation, "next accepts --limit or --claim, not both")
	}
	limit := 0
	if limited {
		parsed, err := strconv.Atoi(*limitText)
		if err != nil || parsed < 1 {
			return core.Errorf(core.CategoryInvocation, "next --limit must be at least 1")
		}
		limit = parsed
	}
	// A claim writes, so it needs the writer half of the session and an acting
	// identity. A plain `next` still opens read-only and reads the identity out
	// of the repository for the skip alone: making the answer to "what should I
	// work on" depend on a configured `user.email` would be a regression for
	// every clone that has never needed one.
	session, err := openTaskSession(ctx, cwd, *noSync, *claim, stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	if !*claim {
		session.service.Actor, _ = session.repository.Actor(ctx)
	}
	options := core.NextOptions{IncludeHeldByOthers: *any}
	if *claim {
		return runNextClaim(ctx, session, options, stdout, stderr, *jsonMode)
	}

	if err := session.fetchBefore(ctx); err != nil {
		return err
	}
	if err := session.refreshConfiguration(ctx); err != nil {
		return err
	}
	if options.Exclude, err = session.stuckTasks(ctx); err != nil {
		return err
	}
	if limited {
		return writeNextCandidates(ctx, session, options, limit, stdout, stderr, *jsonMode)
	}
	task, err := session.service.Next(ctx, options)
	if err != nil {
		return err
	}
	// Selecting work succeeds even when some other task needs a decision, so
	// the conflicts are reported without failing the command. An agent that
	// only wants the next task is not the caller who must resolve them.
	var warnings []core.Warning
	if task != nil {
		warnings = newerWriterTaskWarnings(*task)
	} else {
		skipped, err := session.skippedHeldTasks(ctx, options)
		if err != nil {
			return err
		}
		warnings = skipped
	}
	// A `next` that fetched is also the command that reconciled, so it carries
	// the claim contract's other half: an agent that asks what to do after
	// losing a push race learns here that the task it claimed is shared.
	warnings = append(warnings, reconciledSharingWarnings(ctx, session.service, session.fetched, "")...)
	damaged, err := damagedTaskWarnings(ctx, session.service.Reader, session.config)
	if err != nil {
		return err
	}
	warnings = append(warnings, damaged...)
	if *jsonMode {
		writeSyncedResult(stdout, "next", task, &session.report, session.conflicts, warnings)
		return nil
	}
	if task == nil {
		fmt.Fprintln(stdout, "No eligible task.")
	} else {
		writeShow(stdout, *task)
	}
	writeConflicts(stdout, session.conflicts)
	writeRelicConflicts(stdout, session.relicConflicts)
	writeWarnings(stderr, warnings)
	writeRelicWarnings(stderr, session.relicWarnings)
	return nil
}

// writeNextCandidates answers `next --limit`: the first n candidates in next's
// order and the size of the whole set. The warnings follow the plain command:
// a newer-writer warning per task offered, the held-by-others explanation when
// nothing is, and the reconciled-sharing report either way.
func writeNextCandidates(
	ctx context.Context,
	session *taskSession,
	options core.NextOptions,
	limit int,
	stdout, stderr io.Writer,
	jsonMode bool,
) error {
	candidates, err := session.service.NextCandidates(ctx, options)
	if err != nil {
		return err
	}
	offered := candidates
	if len(offered) > limit {
		offered = offered[:limit]
	}
	var warnings []core.Warning
	if len(candidates) == 0 {
		skipped, err := session.skippedHeldTasks(ctx, options)
		if err != nil {
			return err
		}
		warnings = skipped
	} else {
		for _, task := range offered {
			warnings = append(warnings, newerWriterTaskWarnings(task)...)
		}
	}
	warnings = append(warnings, reconciledSharingWarnings(ctx, session.service, session.fetched, "")...)
	damaged, err := damagedTaskWarnings(ctx, session.service.Reader, session.config)
	if err != nil {
		return err
	}
	warnings = append(warnings, damaged...)
	document := nextCandidatesDocument{Tasks: offered, Eligible: len(candidates)}
	if jsonMode {
		writeSyncedResult(stdout, "next", document, &session.report, session.conflicts, warnings)
		return nil
	}
	if len(offered) == 0 {
		fmt.Fprintln(stdout, "No eligible task.")
	} else if err := writeList(stdout, offered); err != nil {
		return err
	}
	writeConflicts(stdout, session.conflicts)
	writeRelicConflicts(stdout, session.relicConflicts)
	writeWarnings(stderr, warnings)
	writeRelicWarnings(stderr, session.relicWarnings)
	return nil
}

// skippedHeldTasks explains an empty answer that the skip produced.
//
// "No eligible task" and "every eligible task is somebody else's" are different
// answers, and a caller that cannot tell them apart concludes the board is
// empty when it is merely busy. The second selection runs only when the first
// found nothing, and only against the local projection this command has already
// read, so the ordinary answer costs nothing.
func (session *taskSession) skippedHeldTasks(ctx context.Context, options core.NextOptions) ([]core.Warning, error) {
	if options.IncludeHeldByOthers {
		return nil, nil
	}
	held, err := session.service.Next(ctx, core.NextOptions{IncludeHeldByOthers: true})
	if err != nil || held == nil {
		return nil, err
	}
	return []core.Warning{{
		Code:    core.WarningNextHeldByOthers,
		Message: "every eligible task is assigned to somebody else; run `workbook next --any` to see them",
	}}, nil
}

// runNextClaim picks the task next would pick and assigns it in one stroke.
//
// It is one synchronous fetch, select, append and push, because that is what
// makes the claim mean anything: an agent that selected a task in one command
// and assigned it in another would publish its claim seconds after a second
// agent selected the same task.
//
// The claim asks for the gate, and in this command the gate is a guarantee
// rather than a reported outcome. The selection has already excluded every task
// another identity holds and this one does not, and the two ask the same
// question of the same list — see core.HeldOnlyByOthers — so a refusal here
// would mean the task gained that holder between the selection and the write,
// which within one command means another process on this clone. That is why
// neither the help nor the README offers exit 10 as something `next --claim`
// answers with, and why the gate is still asked for: it is what makes "this
// command never takes work somebody else is doing" true rather than merely
// likely.
//
// The window it cannot close is between this write and its push. A claim that
// loses that race is recorded, replayed onto origin's tip by the next fetch, and
// reported by the synchronization that replays it; see
// reconciledSharingWarnings.
func runNextClaim(
	ctx context.Context,
	session *taskSession,
	options core.NextOptions,
	stdout, stderr io.Writer,
	jsonMode bool,
) error {
	var chosen *core.Task
	result, err := session.mutate(ctx, "", func(ctx context.Context) (core.MutationResult, error) {
		// A task its compaction left stuck is never offered: mutate cannot
		// refuse it, because which task it is was not known when the command
		// started, and refusing it here would stop the claim rather than move
		// on to the next task.
		stuck, err := session.stuckTasks(ctx)
		if err != nil {
			return core.MutationResult{}, err
		}
		options.Exclude = stuck
		task, err := session.service.Next(ctx, options)
		if err != nil {
			return core.MutationResult{}, err
		}
		if task == nil {
			return core.MutationResult{}, errNothingToClaim
		}
		chosen = task
		// mutate cannot check this task against the fetch's conflicts, because
		// which task it is was not known when the command started. A task whose
		// local operations could not be replayed is left exactly where the fetch
		// put it rather than being claimed on top of a history that dropped
		// them.
		session.deliverNotice(ctx, task.ID)
		if conflict := session.conflictFor(ctx, task.ID); conflict != nil {
			session.ackNotice()
			return core.MutationResult{}, session.refuseConflict(*conflict)
		}
		return session.service.UpdateMutation(ctx, task.ID, core.UpdateInput{
			Assignments: []core.AssignmentChange{{OnlyIfUnheld: true}},
		})
	})
	switch {
	case errors.Is(err, errNothingToClaim):
		return writeNothingClaimed(ctx, session, options, stdout, stderr, jsonMode)
	case err != nil:
		err = assignmentRefusal(err, "it was claimed while this command ran and nothing was recorded; ask for another task")
		return writeMutationOutcome(stdout, stderr, "next", session, result, err, jsonMode)
	}
	result.Warnings = append(result.Warnings, assignmentSharingWarnings(result)...)
	result.Warnings = append(result.Warnings,
		reconciledSharingWarnings(ctx, session.service, session.fetched, result.Task.ID)...)
	if chosen != nil {
		result.Warnings = append(result.Warnings, newerWriterTaskWarnings(*chosen)...)
	}
	// The claim is recorded by now, so damage it could not report is left
	// unsaid rather than turned into a failure of a claim that succeeded.
	if damaged, err := damagedTaskWarnings(ctx, session.service.Reader, session.config); err == nil {
		result.Warnings = append(result.Warnings, damaged...)
	}
	writeMutationResult(stdout, stderr, "next", result, &session.report, session.conflicts, jsonMode)
	return nil
}

// errNothingToClaim reports that the selection inside a claim found nothing,
// which is an ordinary answer rather than a failure: `next --claim` on a board
// with nothing eligible has to report the same "nothing to do" a plain `next`
// reports, and exit zero.
var errNothingToClaim = errors.New("no eligible task to claim")

func writeNothingClaimed(
	ctx context.Context,
	session *taskSession,
	options core.NextOptions,
	stdout, stderr io.Writer,
	jsonMode bool,
) error {
	warnings, err := session.skippedHeldTasks(ctx, options)
	if err != nil {
		return err
	}
	if jsonMode {
		writeSyncedResult(stdout, "next", nil, &session.report, session.conflicts, warnings)
		return nil
	}
	fmt.Fprintln(stdout, "No eligible task.")
	writeConflicts(stdout, session.conflicts)
	writeRelicConflicts(stdout, session.relicConflicts)
	writeWarnings(stderr, warnings)
	writeRelicWarnings(stderr, session.relicWarnings)
	return nil
}

func runRebuild(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("rebuild")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	repository, config, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	store, releaseProjection, err := openProjection(ctx, repository, config)
	if err != nil {
		return err
	}
	defer releaseProjection()
	counts, err := store.RebuildWithRelics(ctx)
	if err != nil {
		return err
	}
	result := rebuildResult{
		TaskCount: counts.Tasks, RelicCount: counts.Relics, CachePath: store.CachePath(),
		UnindexedRelics: []unindexedRelic{},
	}
	for _, relic := range counts.Unindexed {
		// Each refusal names the relic first, which its line already does.
		reason := strings.TrimPrefix(relic.Err.Error(), "relic "+relic.ID+": ")
		reason = singleLine(strings.TrimPrefix(reason, "relic "+relic.ID+" "))
		result.UnindexedRelics = append(result.UnindexedRelics,
			unindexedRelic{ID: relic.ID, Category: core.CategoryOf(relic.Err), Reason: reason})
	}
	warnings, err := damagedTaskWarnings(ctx, store, config)
	if err != nil {
		return err
	}
	if *jsonMode {
		writeResultWithWarnings(stdout, "rebuild", result, warnings)
		return nil
	}
	fmt.Fprintf(stdout, "Rebuilt %d task(s) and %d relic(s) at %s.\n", result.TaskCount, result.RelicCount, result.CachePath)
	if len(result.UnindexedRelics) > 0 {
		fmt.Fprintf(stdout, "%d relic(s) were not indexed and are read from Git instead:\n", len(result.UnindexedRelics))
		for _, relic := range result.UnindexedRelics {
			fmt.Fprintf(stdout, "\t%s\t%s\n", singleLine(relic.ID), relic.Reason)
		}
	}
	writeWarnings(stderr, warnings)
	return nil
}

func runValidate(ctx context.Context, args []string, cwd string, stdout, stderr io.Writer) error {
	flags := newFlagSet("validate")
	full := flags.Bool("full", false, "bypass cached validation results")
	jsonMode := flags.Bool("json", false, "emit JSON")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	repository, config, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	validator, err := historyvalidation.Open(ctx, repository, config)
	if err != nil {
		return err
	}
	defer validator.Close()
	result, validateErr := validator.Validate(ctx, *full)
	if *jsonMode {
		writeResult(stdout, "validate", result)
	} else {
		writeValidationResult(stdout, result)
	}
	return validateErr
}

func writeValidationResult(output io.Writer, result historyvalidation.Result) {
	fmt.Fprintf(output, "Validated %d task(s): %d commit(s) checked, %d cache hit(s); %d valid, %d invalid, %d pending.\n",
		result.TaskCount, result.CommitsChecked, result.CacheHits, result.Valid, result.Invalid, result.Pending)
	// The newer-writer count is printed only when there is one, so the summary
	// a healthy project prints is the line it has always printed.
	if result.NewerWriter > 0 {
		fmt.Fprintf(output, "%d task(s) were written by a newer workbook and could not be checked.\n", result.NewerWriter)
	}
	for _, failure := range result.Failures {
		// A newer-writer entry is not an invalid one, and saying "Invalid"
		// about it would undo the whole distinction the category draws.
		label := "Invalid"
		if core.Category(failure.Category) == core.CategoryNewerWriter {
			label = "Newer"
		}
		fmt.Fprintf(output, "%s %s at %s [%s]: %s\n", label, failure.TaskID, failure.Commit, failure.Category, failure.Message)
	}
	if result.Config != nil {
		verdict := "valid"
		newerLedger := result.Config.Failure != nil &&
			core.Category(result.Config.Failure.Category) == core.CategoryNewerWriter
		if !result.Config.Valid {
			verdict = "invalid"
			if newerLedger {
				verdict = "written by a newer workbook"
			}
		}
		fmt.Fprintf(output, "Configuration ledger: %d commit(s) checked; %s.\n", result.Config.CommitsChecked, verdict)
		if result.Config.Failure != nil {
			label := "Invalid"
			if newerLedger {
				label = "Newer"
			}
			fmt.Fprintf(output, "%s configuration at %s [%s]: %s\n",
				label, result.Config.Failure.Commit, result.Config.Failure.Category, result.Config.Failure.Message)
		}
	}
	// The relic summary is printed only for a repository that holds a relic,
	// so one that holds none prints what it always printed.
	if result.Relics != nil {
		fmt.Fprintf(output, "Validated %d relic(s): %d commit(s) checked; %d valid, %d invalid.\n",
			result.Relics.RelicCount, result.Relics.CommitsChecked, result.Relics.Valid, result.Relics.Invalid)
		if result.Relics.NewerWriter > 0 {
			fmt.Fprintf(output, "%d relic(s) were written by a newer workbook and could not be checked.\n", result.Relics.NewerWriter)
		}
		for _, failure := range result.Relics.Failures {
			label := "Invalid"
			if core.Category(failure.Category) == core.CategoryNewerWriter {
				label = "Newer"
			}
			fmt.Fprintf(output, "%s %s at %s [%s]: %s\n", label, failure.RelicID, failure.Commit, failure.Category,
				relicFailureCause(failure))
		}
	}
	// Advisories are printed after the verdict and never change it: they
	// describe a state everybody wrote deliberately and nobody can be blamed
	// for, which is the whole reason they are not failures.
	for _, advisory := range result.Advisories {
		fmt.Fprintf(output, "Advisory:\t%s\t%s\n", advisory.Code, advisory.Message)
	}
}

// relicFailureCause is a relic failure's message without the relic and the
// commit it opens with. A message names both so that it stands alone, in JSON
// and from the commands that read one relic; validate's text line has just
// named both itself.
func relicFailureCause(failure historyvalidation.RelicFailure) string {
	cause := strings.TrimPrefix(failure.Message, "relic "+failure.RelicID+": ")
	return strings.TrimPrefix(cause, "commit "+failure.Commit+": ")
}

// defaultServeAddr is where the board prefers to live, so the common
// single-project setup keeps a stable, bookmarkable URL. The port is a
// preference rather than a contract: when nobody passed --addr and another
// process already holds it — a second project's board on the same machine is
// an expected setup — serve falls back to an OS-assigned port instead of
// dying. An explicit --addr is a contract and never falls back.
const defaultServeAddr = "127.0.0.1:7331"

// openBoardListenerWith binds the board's listener. The fallback triggers only
// for an unchosen default address that is already in use; every other bind
// failure, such as permission denied on a privileged port, stays a loud
// operational error because moving to another port would not cure it. The bind
// itself is a parameter so a test can present outcomes a test process cannot
// provoke for real, that permission denial among them.
//
// The second result reports whether the returned listener is the fallback, so
// the caller states a decision this function already made rather than
// re-deriving it. Comparing the requested and bound addresses would agree
// today only because the one address that can move is the literal
// defaultServeAddr, which binds to itself; the comparison would start lying
// the moment a name that resolves elsewhere, such as a "localhost:7331" bound
// as "127.0.0.1:7331", could reach the fallback path.
func openBoardListenerWith(listen func(network, address string) (net.Listener, error), addr string, explicit bool) (net.Listener, bool, error) {
	listener, err := listen("tcp", addr)
	if err == nil {
		return listener, false, nil
	}
	if explicit || !errors.Is(err, syscall.EADDRINUSE) {
		return nil, false, core.Wrap(core.CategoryOperational, "open board listener", err)
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, false, core.Wrap(core.CategoryOperational, "open board listener", err)
	}
	// Port 0 hands the choice to the OS, and the caller prints the resolved
	// address, so the user learns where the board actually is.
	fallback, fallbackErr := listen("tcp", net.JoinHostPort(host, "0"))
	if fallbackErr != nil {
		return nil, false, core.Wrap(core.CategoryOperational, "open board listener", fallbackErr)
	}
	return fallback, true, nil
}

func runServe(ctx context.Context, args []string, cwd string, stdout io.Writer, stderr io.Writer) error {
	return runServeWith(ctx, net.Listen, args, cwd, stdout, stderr)
}

// noServeEnvironment is an environment that sets none of serve's variables,
// which is what every test that calls runServe or runServeWith means: the
// board as it is started with no hosting options at all.
func noServeEnvironment(string) (string, bool) { return "", false }

// runServeWith takes the bind as a parameter for the same reason
// openBoardListenerWith does, one step further out: whether serve announces a
// collision depends on what the bind did, and a test cannot ask the OS for the
// interesting answers. Binding the real default port would make the
// no-collision case race every other board on the machine, so a test that
// wants a free 127.0.0.1:7331 says so here instead.
func runServeWith(ctx context.Context, listen func(network, address string) (net.Listener, error), args []string, cwd string, stdout io.Writer, stderr io.Writer) error {
	return runServeWithEnvironment(ctx, noServeEnvironment, listen, args, cwd, stdout, stderr)
}

// runServeWithEnvironment is runServeWith reading serve's two hosting
// variables from lookupEnv, as Run does from the process environment.
func runServeWithEnvironment(
	ctx context.Context,
	lookupEnv func(string) (string, bool),
	listen func(network, address string) (net.Listener, error),
	args []string,
	cwd string,
	stdout io.Writer,
	stderr io.Writer,
) error {
	flags := newFlagSet("serve")
	addr := flags.String("addr", defaultServeAddr, "listener address (default "+defaultServeAddr+", or a free port when that one is taken)")
	publicURL := flags.String("public-url", "", "the https address people open the board at, behind a sign-in proxy")
	actorHeader := flags.String("actor-header", "", "the request header the sign-in proxy names each person in")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	// Settled before anything is opened, so a mistyped option costs nothing
	// and never leaves a board running without what its deployer asked for.
	hosting, err := readServeHosting(flags, *publicURL, *actorHeader, lookupEnv)
	if err != nil {
		return err
	}
	if hosting.actorHeader != "" {
		// The header names the person on every request. It is the seam the
		// tests' own resolvers use, and a resolver already on the context —
		// only ever a test's — is replaced rather than consulted.
		ctx = withRequestActor(ctx, actorFromHeader(hosting.actorHeader))
	}
	// One writer for everything serve says on standard error from here on, so
	// a hosted board's log lines and the sync loop's lines arrive whole.
	stderr = &syncWriter{writer: stderr}
	// An address the user typed is a contract; the default is a preference.
	addrChosen := false
	flags.Visit(func(visited *flag.Flag) {
		if visited.Name == "addr" {
			addrChosen = true
		}
	})

	service, repository, store, releaseProjection, err := openServiceParts(ctx, cwd, stderr)
	if err != nil {
		return err
	}
	// Deferred first, so it runs last: the board's sync loop below reads this
	// projection until watcher.stop returns, and the server's handlers read it
	// until webui.Serve returns. The store outlives everything it is handed to
	// and is closed once the server is down.
	defer releaseProjection()
	publisher := &boardPublisher{repository: repository, config: service.Config, log: stderr}
	// The relic schema listing of each configuration tip a request has read,
	// by that tip, for the relic reads below: the state a request carries names
	// the tip and not the listing. A commit's listing never changes, so one
	// kept here is never out of date.
	var relicSchemas sync.Map
	// Every request reads the project's statuses again rather than reusing the
	// ones this process opened with.
	//
	// A board is open for hours, and a teammate's `workbook status add` reaches
	// this checkout on the next fetch. A snapshot taken here would keep drawing
	// the old columns until somebody restarted serve — and, worse, would keep
	// refusing writes into a column the page had started drawing, because the
	// service's own membership check reads the same value. So both halves move
	// together: the resolver below draws the columns, and `current` gives every
	// mutation a service that agrees with them. LoadVocabularyState is the read
	// that skips the repository's memo, which exists for one-shot commands.
	//
	// Once per request, though, not once per consumer. A route that has already
	// resolved carries the answer on its context, and `current` takes it from
	// there: /api/tasks needs the vocabulary twice — for the head it reports and
	// for the tasks it lists — and reading the ledger twice cost the poll route
	// most of its latency and opened a window where the two halves of one
	// response disagreed about which vocabulary they came from.
	readVocabulary := func(requestContext context.Context) (webui.VocabularyState, error) {
		state, err := repository.LoadVocabularyState(requestContext, service.Config)
		if err != nil {
			return webui.VocabularyState{}, err
		}
		// And the store's own key memo is brought up to this read, which is the
		// third part of the same refresh and the one nothing else can do.
		//
		// The set that every ref listing and every write boundary classifies
		// names against is memoized for the life of the opened repository, and
		// dropped where this process moves the ledger. A teammate's `workbook
		// key add` moves nothing here, so a board that had answered one task
		// request went on classifying against the set that request loaded — and
		// a task under the new key is not another project's ref to this handle,
		// it is a task ref with an invalid ID. The poll and the page answered
		// 500, and the board's own create was refused, until serve restarted.
		//
		// The reload is explicit because a long-lived handle's is: the fetch
		// stage does exactly this for exactly this reason, and says so. It costs
		// no Git process — the head below is this read's own, and a head that
		// has not moved is a string comparison.
		repository.ForgetKeySetUnlessAt(state.Head)
		relicSchemas.Store(state.Head, state.Schemas)
		return webui.VocabularyState{
			Vocabulary: state.Vocabulary,
			Head:       state.Head,
			Display:    state.Display,
			Priorities: state.Priorities,
			// And this project's keys from the same read, for the reason every
			// other section travels in this state: a board open for hours meets
			// a teammate's `workbook key add`, and a set read once at startup
			// would go on offering a key chooser the project had moved off and a
			// default it no longer mints under.
			Keys: state.Keys,
		}, nil
	}
	current := func(requestContext context.Context) (core.Service, error) {
		state, carried := webui.VocabularyFrom(requestContext)
		if !carried {
			read, err := readVocabulary(requestContext)
			if err != nil {
				return core.Service{}, err
			}
			state = read
		}
		fresh := service
		fresh.Vocabulary = state.Vocabulary
		// And the priorities from the same read, for the reason the statuses
		// are re-read at all. A service refreshed in one half would author
		// against priorities that read was already past: it would sort the
		// board's cards in an order nobody configured, land a new task on a
		// default somebody replaced, and refuse a priority a teammate added an
		// hour ago. The single-command paths refresh both together and say so;
		// see taskSession.refreshConfiguration.
		fresh.Priorities = state.Priorities
		// And the keys from the same read, for the same reason again. This is
		// the half that decides where a new task goes: a service left holding
		// the set this process opened with would mint a task under a key the
		// project retired at lunchtime, and refuse the key the board had just
		// offered the reader. The single-command paths refresh all three
		// together; see taskSession.refreshConfiguration.
		fresh.Keys = state.Keys
		return fresh, nil
	}
	// relicReads is current for a relic read: a service built for one request,
	// under the keys and relic schemas of the configuration that request
	// resolved, reading through the index. It has no actor, since the board
	// changes no relic, and it synchronizes nothing.
	relicReads := func(requestContext context.Context) (core.RelicService, error) {
		state, carried := webui.VocabularyFrom(requestContext)
		if !carried {
			read, err := readVocabulary(requestContext)
			if err != nil {
				return core.RelicService{}, err
			}
			state = read
		}
		// readVocabulary kept the listing before it returned the state.
		kept, _ := relicSchemas.Load(state.Head)
		schemas, _ := kept.(core.RelicSchemaListing)
		reader := newRelicService(repository, service.Config, state.Keys, schemas, "")
		return relicReadServiceOver(reader, store, repository), nil
	}
	// writerFor is current for a mutation of one existing task: a task its
	// compaction left stuck is refused here in the words the command line
	// uses, since the board's writes go through the service and the board's
	// publisher rather than through taskSession.mutate. See refuseStuckTask.
	writerFor := func(requestContext context.Context, id string) (core.Service, error) {
		writer, err := current(requestContext)
		if err != nil {
			return core.Service{}, err
		}
		if err := refuseStuckTask(requestContext, repository, writer, id); err != nil {
			return core.Service{}, err
		}
		return writer, nil
	}
	// The board's status administration goes through the verb family's own
	// planners, so what it refuses and what it records are what `workbook
	// status` refuses and records. Only the write's surroundings differ; see
	// boardVocabulary.apply.
	statuses := &boardVocabulary{
		repository: repository,
		config:     service.Config,
		publisher:  publisher,
		service: func(vocabulary core.Vocabulary) core.Service {
			reader := service
			reader.Vocabulary = vocabulary
			return reader
		},
	}
	// The board's priority administration goes through the priority verb
	// family's own planners, for the reason its status administration goes
	// through the status ones. It is a second writer rather than a member of the
	// one above because the two sections of the ledger are authored by two
	// families of planners; see boardPriorities.
	priorities := &boardPriorities{
		repository: repository,
		config:     service.Config,
		publisher:  publisher,
		service: func(vocabulary core.PriorityVocabulary) core.Service {
			reader := service
			reader.Priorities = vocabulary
			return reader
		},
	}
	// The board's key administration goes through the key verb family's own
	// planners, for the reason its status and priority administration go through
	// theirs: what the page refuses and what it records are what `workbook key`
	// refuses and records.
	keys := &boardKeys{repository: repository, config: service.Config, publisher: publisher}
	// The board's display settings go through a writer of their own rather than
	// through the status planners, because a save is not a status change: what it
	// records is the difference between what it proposes and what the ledger
	// already holds, which is a question only the settings themselves have.
	display := &boardDisplay{
		repository: repository,
		config:     service.Config,
		publisher:  publisher,
	}
	// The relic schemas go through the schema commands' own code, for the
	// reason the statuses go through the status verbs'. A save's count of the
	// relics now behind it is the one `workbook relic list --behind` would
	// give, read through the index under the configuration the save left.
	schemas := &boardSchemas{
		repository: repository,
		config:     service.Config,
		publisher:  publisher,
		behind: func(requestContext context.Context, state gitstore.VocabularyState, relicType string) (int, error) {
			reader := relicReadServiceOver(newRelicService(repository, service.Config, state.Keys, state.Schemas, ""), store, repository)
			behind, err := reader.List(requestContext, core.RelicListFilter{Type: relicType, Behind: true})
			return len(behind), err
		},
	}
	unreadable := &unreadableParkedLog{out: stderr}
	options := webui.Options{
		Vocabulary:    readVocabulary,
		AddStatus:     statuses.add,
		EditStatus:    statuses.edit,
		RemoveStatus:  statuses.remove,
		ReorderStatus: statuses.reorder,
		// The six priority mutations, each adapting the writer's answer to the
		// board's envelope. The adapter exists because the two envelopes price a
		// change differently and must: a status change reports how many tasks
		// became claimable where they landed, and no priority change ever makes
		// a task claimable, so a priority answer that carried the member would
		// carry a permanent zero. See boardPriorityAnswer.
		AddPriority: func(requestContext context.Context, addition webui.VocabularyPriorityAddition) (webui.VocabularyPriorityMutation, error) {
			return boardPriorityAnswer(priorities.add(requestContext, boardPriorityAddition{
				priorityAddition: priorityAddition{
					Priority: addition.Priority,
					Label:    addition.Label,
					Before:   addition.Before,
					After:    addition.After,
				},
				ExpectedHead: addition.ExpectedHead,
			}))
		},
		EditPriority: func(requestContext context.Context, priority core.Priority, change webui.VocabularyPriorityEdit) (webui.VocabularyPriorityMutation, error) {
			return boardPriorityAnswer(priorities.edit(requestContext, priority, boardPriorityEdit{
				Name:         change.Name,
				Label:        change.Label,
				ExpectedHead: change.ExpectedHead,
			}))
		},
		RemovePriority: func(requestContext context.Context, priority core.Priority, removal webui.VocabularyPriorityRemoval) (webui.VocabularyPriorityMutation, error) {
			return boardPriorityAnswer(priorities.remove(requestContext, priority, boardPriorityRemoval{
				Into:         removal.Into,
				ExpectedHead: removal.ExpectedHead,
			}))
		},
		MovePriority: func(requestContext context.Context, priority core.Priority, move webui.VocabularyPriorityMove) (webui.VocabularyPriorityMutation, error) {
			return boardPriorityAnswer(priorities.move(requestContext, priority, boardPriorityMove{
				Before:       move.Before,
				After:        move.After,
				ExpectedHead: move.ExpectedHead,
			}))
		},
		SetDefaultPriority: func(requestContext context.Context, priority core.Priority, change webui.VocabularyPriorityDefault) (webui.VocabularyPriorityMutation, error) {
			return boardPriorityAnswer(priorities.setDefault(requestContext, priority, boardPriorityDefault{
				ExpectedHead: change.ExpectedHead,
			}))
		},
		RecolorPriority: func(requestContext context.Context, priority core.Priority, change webui.VocabularyPriorityRecolor) (webui.VocabularyPriorityMutation, error) {
			return boardPriorityAnswer(priorities.recolor(requestContext, priority, boardPriorityRecolor{
				Color:        change.Color,
				ExpectedHead: change.ExpectedHead,
			}))
		},
		// The two key mutations, each adapting the writer's answer to the
		// board's envelope, the way the priority mutations above do. See
		// boardKeyAnswer for why the adaptation is written out rather than
		// replaced by one shared type.
		AddKey: func(requestContext context.Context, addition webui.VocabularyKeyAddition) (webui.VocabularyKeyMutation, error) {
			return boardKeyAnswer(keys.add(requestContext, boardKeyAddition{
				Key:          addition.Key,
				Current:      addition.Current,
				ExpectedHead: addition.ExpectedHead,
			}))
		},
		EditKey: func(requestContext context.Context, key string, change webui.VocabularyKeyEdit) (webui.VocabularyKeyMutation, error) {
			return boardKeyAnswer(keys.edit(requestContext, key, boardKeyEdit{
				Current:      change.Current,
				Retire:       change.Retire,
				Reactivate:   change.Reactivate,
				ExpectedHead: change.ExpectedHead,
			}))
		},
		SetDisplay: display.set,
		// The relic schema reads and the save, which the settings page's
		// Relics sub-page drives.
		ListRelicSchemas: schemas.list,
		ShowRelicSchema:  schemas.show,
		SaveRelicSchema:  schemas.save,
		// Which checkout this board is serving, as its header's eyebrow names
		// it. A value rather than a reader: `serve` is bound to one worktree for
		// its whole life, and a checkout that moved out from under it has taken
		// every other answer with it.
		RepoName:  filepath.Base(repository.Root),
		ProjectID: service.Config.ProjectID,
		List: func(requestContext context.Context) ([]core.Task, error) {
			reader, err := current(requestContext)
			if err != nil {
				return nil, err
			}
			return reader.List(requestContext, core.ListFilter{All: true})
		},
		Create: func(requestContext context.Context, input core.CreateInput) (core.MutationResult, error) {
			writer, err := current(requestContext)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.CreateMutation(requestContext, input)
			return publisher.publish(requestContext, result, err)
		},
		Update: func(requestContext context.Context, id string, input core.UpdateInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.UpdateMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		UpdateStatus: func(requestContext context.Context, id string, status core.Status, expectedHead string) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.UpdateMutation(requestContext, id, core.UpdateInput{Status: &status, ExpectedHead: expectedHead})
			return publisher.publish(requestContext, result, err)
		},
		Position: func(requestContext context.Context, id string, input core.PlaceInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.PlaceMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		Delete: func(requestContext context.Context, id string, input core.DeleteInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.DeleteMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		Restore: func(requestContext context.Context, id string, input core.RestoreInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.RestoreMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		// The thread mutations go through core's single-intent doors, which build
		// the same UpdateInput `workbook update --comment` builds, so the board
		// and the command line write one pack shape and share one refusal
		// surface.
		AddComment: func(requestContext context.Context, id string, input core.CommentAddInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.CommentAddMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		EditComment: func(requestContext context.Context, id string, input core.CommentEditInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.CommentEditMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		RemoveComment: func(requestContext context.Context, id string, input core.CommentRemoveInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.CommentRemoveMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		// The board's assignments go through core's own single-intent doors, so
		// what they record and what they refuse are what `workbook update
		// --assign` records and refuses from this same worktree.
		//
		// Identity is what makes that true rather than merely similar: it is
		// this checkout's configured `user.email`, the identity every mutation
		// through this server already carries, and it is handed to the board so
		// the page can say whose assignment it is about to make before anybody
		// has typed anything. A checkout with none configured leaves it empty,
		// and the board draws no assignment control at all — which is the honest
		// answer, because core refuses to record an assignment with no creator.
		// It is the fallback only: a request whose context names a person (see
		// actingAs) is answered for that person, by the board and by core alike.
		Identity: service.Actor,
		Assign: func(requestContext context.Context, id string, input core.AssignInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.AssignMutation(requestContext, id, input)
			return publisher.publish(requestContext, sharedAssignment(result), err)
		},
		Unassign: func(requestContext context.Context, id string, input core.UnassignInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.UnassignMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		AddAttachment: func(requestContext context.Context, id string, input core.AttachmentAddInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.AttachmentAddMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		RemoveAttachment: func(requestContext context.Context, id string, input core.AttachmentRemoveInput) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.AttachmentRemoveMutation(requestContext, id, input)
			return publisher.publish(requestContext, result, err)
		},
		// An attachment is found on the task that holds it, because that is
		// where it lives: the checkpoint materializes the list, so this is one
		// task read and a lookup in a slice rather than a second index. A task
		// that has no such attachment reports it the way an unknown task does.
		Attachment: func(requestContext context.Context, id, attachmentID string) (core.Attachment, error) {
			reader, err := current(requestContext)
			if err != nil {
				return core.Attachment{}, err
			}
			task, err := reader.Show(requestContext, id)
			if err != nil {
				return core.Attachment{}, err
			}
			for _, attachment := range task.Attachments {
				if attachment.ID == attachmentID {
					return attachment, nil
				}
			}
			return core.Attachment{}, core.Errorf(core.CategoryNotFound,
				"task %s has no attachment %s", task.ID, attachmentID)
		},
		AttachmentContent: func(requestContext context.Context, attachment core.Attachment) ([]byte, error) {
			reader, err := current(requestContext)
			if err != nil {
				return nil, err
			}
			return reader.AttachmentContent(requestContext, attachment)
		},
		Depend: func(requestContext context.Context, id, dependency string) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.DependMutation(requestContext, id, dependency)
			return publisher.publish(requestContext, result, err)
		},
		Free: func(requestContext context.Context, id, dependency string) (core.MutationResult, error) {
			writer, err := writerFor(requestContext, id)
			if err != nil {
				return core.MutationResult{}, err
			}
			result, err := writer.FreeMutation(requestContext, id, dependency)
			return publisher.publish(requestContext, result, err)
		},
		// The task page reads its thread's removals, and who may edit each
		// comment, from the task as `workbook show` reads it. The request's
		// context carries the person, so ShowDetail answers for them.
		Detail: func(requestContext context.Context, id string) (core.TaskDetail, error) {
			reader, err := current(requestContext)
			if err != nil {
				return core.TaskDetail{}, err
			}
			return reader.ShowDetail(requestContext, id, core.ShowOptions{})
		},
		// The board's detail view shows history by default and derives a status
		// lane that reaches back to the task's creation, so it reads the whole
		// chain rather than the CLI's ten-change default window.
		History: func(requestContext context.Context, id string) (core.TaskDetail, error) {
			reader, err := current(requestContext)
			if err != nil {
				return core.TaskDetail{}, err
			}
			return reader.ShowDetail(requestContext, id, core.ShowOptions{History: true, All: true})
		},
		SyncState:   publisher.state,
		SetSyncMode: publisher.setMode,
		// The relic reads. Each only reads, through the local index.
		ListRelics: func(requestContext context.Context) ([]core.RelicSummary, error) {
			reader, err := relicReads(requestContext)
			if err != nil {
				return nil, err
			}
			return reader.List(requestContext, core.RelicListFilter{IncludeDeleted: true, IncludeRetired: true})
		},
		ShowRelic: func(requestContext context.Context, id string, removed bool) (core.RelicDocument, error) {
			reader, err := relicReads(requestContext)
			if err != nil {
				return core.RelicDocument{}, err
			}
			return reader.Show(requestContext, id, core.RelicShowOptions{Removed: removed})
		},
		RelicPart: func(requestContext context.Context, relicID, partID string) (core.RelicPartView, error) {
			reader, err := relicReads(requestContext)
			if err != nil {
				return core.RelicPartView{}, err
			}
			return reader.ShowPart(requestContext, relicID+"#"+partID)
		},
		RelicHistory: func(requestContext context.Context, address string, window core.RelicHistoryOptions) (core.RelicHistory, error) {
			reader, err := relicReads(requestContext)
			if err != nil {
				return core.RelicHistory{}, err
			}
			return reader.History(requestContext, address, window)
		},
		RelicDiff: func(requestContext context.Context, address string, versions []string, diffOptions core.RelicDiffOptions) (core.RelicDiff, error) {
			reader, err := relicReads(requestContext)
			if err != nil {
				return core.RelicDiff{}, err
			}
			return reader.Diff(requestContext, address, versions, diffOptions)
		},
		// The links relics have to a task, as `workbook show` lists them. The
		// task is found first, so an ID that names none is not found rather
		// than answered as a task nothing links to. It is found as a relic
		// read finds one, from Git when the index cannot answer.
		TaskRelics: func(requestContext context.Context, taskID string) (string, []core.TaskRelicLink, []core.Warning, error) {
			reader, err := current(requestContext)
			if err != nil {
				return "", nil, nil, err
			}
			finder := reader
			finder.Reader = indexedTaskReader{index: store, repository: repository}
			task, err := finder.Show(requestContext, taskID)
			if err != nil {
				return "", nil, nil, err
			}
			links, warnings, err := taskRelicLinks(requestContext, reader, task.ID)
			return task.ID, links, warnings, err
		},
		// The edits this folder's sync set aside on a conflict, read from the
		// parked refs on every request so they outlive the process, and shown
		// to everyone who opens the board. The command line has no view of
		// them; on a board nobody else would ever see them. A parked ref that
		// cannot be read is left out of the answer, and named in the server's
		// log once, since the answer may be going to somebody else's browser.
		SetAside: func(requestContext context.Context, heads map[string]string) (map[string][]core.SetAsideEdit, error) {
			report, err := repository.SetAsideEdits(requestContext, service.Config, heads)
			if err != nil {
				return nil, err
			}
			unreadable.note(report.Unreadable)
			return report.Edits, nil
		},
		DismissSetAside: func(requestContext context.Context, taskID, parkedRef, parked string) error {
			return repository.DismissSetAside(requestContext, service.Config, taskID, parkedRef, parked)
		},
		// A board opened at a public address is answering people other than
		// whoever runs it, so its answers keep the server's own detail to the
		// server's log. One started without --public-url answers exactly as a
		// person's own board always has.
		Hosted:    hosting.public != nil,
		ServerLog: stderr,
	}
	if change, ok := ctx.Value(boardOptionsKey{}).(func(*webui.Options)); ok {
		change(&options)
	}
	handler := webui.NewHandler(options)
	listener, fellBack, err := openBoardListenerWith(listen, *addr, addrChosen)
	if err != nil {
		return err
	}
	// The reason precedes the banner rather than replacing it: the banner is the
	// line other tools scan for — the benchmark harness waits on its exact
	// prefix — and the address a person copies, so a fallback adds a line
	// instead of reshaping one.
	if fellBack {
		fmt.Fprintln(stderr, boardFallbackNotice(*addr, listener.Addr().String()))
	}
	fmt.Fprintf(stderr, "Workbook board: http://%s\n", listener.Addr())
	if warning := boardExposureWarning(listener.Addr().String()); warning != "" {
		fmt.Fprintln(stderr, warning)
	}
	if hosting.public != nil {
		fmt.Fprintf(stderr, "Public address: %s\n", hosting.public.Origin())
	}
	if hosting.actorHeader != "" {
		fmt.Fprintf(stderr, "Each request's person: the %s header\n", hosting.actorHeader)
	}
	if warning := boardActorHeaderWarning(listener.Addr().String(), hosting.actorHeader); warning != "" {
		fmt.Fprintln(stderr, warning)
	}

	// The board polls its own API once a second, so a loop running here is all
	// it takes for a teammate's change to appear: no new endpoint, no client
	// change, and no server-sent events.
	watcher := serveWatcher(ctx, repository, service.Config, store, stderr)
	defer watcher.stop()

	// webui.Serve refuses foreign Host headers, cross-origin requests, and
	// mutations that do not declare JSON. That guard is the board's only access
	// control, and a non-loopback bind is what the warning above is about.
	if err := webui.ServeWith(ctx, listener, actingAs(ctx, handler), webui.ServeOptions{Public: hosting.public}); err != nil {
		return core.Wrap(core.CategoryOperational, "serve board", err)
	}
	return nil
}

// actingAs hands every request the person it acts for.
//
// A request's context is the HTTP server's, not the command's, so an actor
// WORKBOOK_ACTOR put on the command's context would otherwise stop at the
// first request, and every route would answer for the checkout's own identity
// instead. Everything a request decides by identity reads it from the
// request's context — the operation's actor and the assignee `self` through
// core.Service.ActorFor, the board's "yours" and "may remove" through the
// handler's assignIdentity — and the commit behind an edit names that
// operation's actor, so one name on the request's context is all it takes.
//
// That makes this the one place a request's person is decided. Without
// --actor-header it is the person serve was started as, for every request. A
// requestActor on serve's context (see withRequestActor) names a person per
// request instead, falling back to that one when it names nobody, or refuses
// the request outright; a name it gives that is not a usable actor is refused
// with a 400 before any route runs, never replaced by another.
func actingAs(ctx context.Context, next http.Handler) http.Handler {
	actor, asserted := core.ActorFrom(ctx)
	resolve, perRequest := ctx.Value(requestActorKey{}).(requestActor)
	if !asserted && !perRequest {
		return next
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		name, named := actor, asserted
		if perRequest {
			given, err := resolve(request)
			var refusal *requestRefusal
			if errors.As(err, &refusal) {
				webui.WriteRefusal(writer, request, refusal.status, refusal.category, refusal.message)
				return
			}
			if given != "" {
				name, named = given, true
			}
		}
		if !named {
			next.ServeHTTP(writer, request)
			return
		}
		requestContext, err := core.WithActor(request.Context(), name)
		if err != nil {
			// Never recorded and never replaced by the server's own name: the
			// request is answered in the board's own error document instead.
			webui.WriteRefusal(writer, request, http.StatusBadRequest, core.CategoryValidation, err.Error())
			return
		}
		next.ServeHTTP(writer, request.WithContext(requestContext))
	})
}

// requestActor names the person one board request acts for. An empty name
// with no error names nobody, and the request falls back to the person serve
// was started as; a *requestRefusal is the answer a request gets instead of
// being served at all.
type requestActor func(*http.Request) (string, error)

type requestActorKey struct{}

// withRequestActor gives serve a per-request person. `--actor-header` sets one
// that reads each request's person from the header a sign-in proxy sets (see
// actorFromHeader), and the tests that prove two people can be served at once
// set their own.
func withRequestActor(ctx context.Context, resolve requestActor) context.Context {
	return context.WithValue(ctx, requestActorKey{}, resolve)
}

type boardOptionsKey struct{}

// withBoardOptions lets a test change the options serve builds its board from,
// just before the board is built. Only tests set one.
func withBoardOptions(ctx context.Context, change func(*webui.Options)) context.Context {
	return context.WithValue(ctx, boardOptionsKey{}, change)
}

// boardPriorityAnswer carries a priority writer's result across to the board's
// own envelope, and it exists for one member.
//
// The two envelopes are otherwise the same three facts — the configuration as
// it now stands, what the change cost, and what could not be done about the
// generated guidelines. What differs is the price: a status change reports how
// many of the tasks it moved became eligible for `workbook next`, and no
// priority change ever makes a task eligible for anything, because eligibility
// is decided by a status's tags and a task's dependencies. Widening the shared
// envelope to fit both would put `"claimableAfter": 0` in every priority answer
// this project will ever record.
//
// It takes the writer's error as its second argument so a caller is one
// expression rather than four lines of the same check, and so there is no path
// where a failed change is adapted into an answer.
func boardPriorityAnswer(mutation boardPriorityMutation, err error) (webui.VocabularyPriorityMutation, error) {
	if err != nil {
		return webui.VocabularyPriorityMutation{}, err
	}
	return webui.VocabularyPriorityMutation{
		State:    mutation.State,
		Tasks:    webui.VocabularyPriorityTaskCounts{Affected: mutation.Tasks.Affected},
		Warnings: mutation.Warnings,
	}, nil
}

// boardKeyAnswer carries a key writer's result across to the board's own
// envelope.
//
// Both of these envelopes are the same two facts — the configuration as it now
// stands, and what could not be done about the generated guidelines — and
// neither prices anything, because a key change moves no task: a task ID is a
// permanent name and the key it carries is part of it. So this adapter is two
// field copies where boardPriorityAnswer is three, and it is written out rather
// than replaced by one shared type for the reason that one is: webui owns the
// shape it answers with, and the day these two part company should be a compile
// error here rather than a silent change to an HTTP contract.
//
// It takes the writer's error as its second argument so a caller is one
// expression rather than four lines of the same check, and so there is no path
// where a failed change is adapted into an answer.
func boardKeyAnswer(mutation boardKeyMutation, err error) (webui.VocabularyKeyMutation, error) {
	if err != nil {
		return webui.VocabularyKeyMutation{}, err
	}
	return webui.VocabularyKeyMutation{State: mutation.State, Warnings: mutation.Warnings}, nil
}

// boardFallbackNotice says why the board is not at the address the user
// expects it at.
//
// The move itself is deliberate and usually dull: a second project's board on
// the same machine should start rather than die. What the move must not be is
// silent, because a squatter that binds the default port to serve a look-alike
// board is indistinguishable from that dull case once the real board is quietly
// somewhere else — the habitual bookmark still answers, with someone else's
// page. Naming the collision costs one line and makes a squat something the
// person who started the board can notice.
func boardFallbackNotice(requested string, bound string) string {
	return fmt.Sprintf(
		"%s is in use; serving on http://%s instead. If you did not start another board, check what is holding that address.",
		requested, bound)
}

// boardExposureWarning names what a board off this machine gives away.
//
// The board has no accounts, no tokens, and no authorization: whoever opens the
// port reads every task and writes changes that publish to the project's
// origin. The same-origin guard stops a browser on another site from acting for
// a person at this machine; it cannot tell a teammate from a stranger on the
// same network. A non-loopback bind is therefore a deliberate exposure and is
// said out loud rather than left to be discovered.
//
// A wildcard bind gives away more than network reach, and gets a second
// sentence for it. The guard pins the Host header to the address the listener
// reports, which a wildcard bind does not have, so it falls back to the port
// alone. Any page on the web can then point its own DNS name at this machine
// and hold same-origin read and write on the board through the browser of
// whoever opens it — an exposure that does not need the attacker on the
// network at all. Naming the fix in the same breath keeps the warning
// actionable rather than merely alarming.
func boardExposureWarning(address string) string {
	if webui.BoundToLoopback(address) {
		return ""
	}
	warning := fmt.Sprintf(
		"Warning: the board at %s is reachable beyond this machine and has no authentication. Anyone who can open that address can read and change every task.",
		address,
	)
	if webui.BoundToWildcard(address) {
		warning += " A wildcard bind also cannot pin the Host header, so any page on the web can point its own name at this machine and read and change tasks through the browser of whoever opens it. Bind the one address you mean instead."
	}
	return warning
}

// boardPublisher publishes what a web mutation wrote.
//
// It hands the change to a watcher rather than fetching and pushing inline.
// Inline would put two network round trips inside every request — roughly
// 530 ms and 16 Git processes on the measured CLI path — which is the latency
// the board's optimistic rendering exists to hide.
type boardPublisher struct {
	repository *gitstore.Repository
	config     core.ProjectConfig
	// log is the server's log, for what no response carries. A nil log, which
	// only a test leaves, says nothing.
	log io.Writer
	// inline shifts the board to attempting the push itself and answering
	// afterwards, rather than handing the change to a watcher. It does not make
	// publication a condition of success: publish below still turns a failed
	// push into a warning, so neither mode lets a response promise that origin
	// has the change. It lives in memory for the life of this server: it is a
	// preference about how this board behaves, not a project setting, and
	// `workbook config set auto-sync` already means something different.
	inline atomic.Bool
}

// state reports what the board will do with the next mutation. The watcher is
// probed rather than remembered, so the indicator describes the next mutation
// instead of a cached opinion that may have gone stale.
func (p *boardPublisher) state(ctx context.Context) webui.SyncState {
	if !p.repository.HasTasksRemote(ctx) {
		return webui.SyncState{
			Mode:   p.mode(),
			Reason: webui.SyncReasonNoOrigin,
			Detail: "no " + p.repository.TasksRemoteName() + " is configured, so nothing is published",
		}
	}
	// "answering" rather than "running", because a watcher that is running and
	// whose last synchronization failed is disqualified here too: saying nothing
	// is running would be a claim about the reader's terminal this probe cannot
	// make, and the mode is what the sentence is really about.
	if watching := p.watcherAnswers(); !watching {
		return webui.SyncState{
			Mode:   p.mode(),
			Reason: webui.SyncReasonNoWatcher,
			Detail: "no watcher is answering, so changes publish inline",
		}
	}
	return webui.SyncState{Mode: p.mode(), Watcher: true}
}

func (p *boardPublisher) mode() string {
	if p.inline.Load() {
		return webui.SyncModeInline
	}
	return webui.SyncModeDeferred
}

func (p *boardPublisher) setMode(ctx context.Context, mode string) (webui.SyncState, error) {
	switch mode {
	case webui.SyncModeDeferred:
		p.inline.Store(false)
	case webui.SyncModeInline:
		p.inline.Store(true)
	default:
		return webui.SyncState{}, core.Errorf(
			core.CategoryValidation,
			"publication mode must be %q or %q",
			webui.SyncModeDeferred, webui.SyncModeInline,
		)
	}
	return p.state(ctx), nil
}

func (p *boardPublisher) watcherAnswers() bool {
	client, err := syncloop.Dial(p.repository.CommonGitDir, watcherProbeDeadline)
	if err != nil {
		return false
	}
	defer client.Close()
	status, err := client.Status()
	return err == nil && status.Trustworthy(time.Now())
}

// publish takes a mutation's result and error so a handler closure can wrap its
// service call in one expression.
//
// It never turns a successful write into a failed request. The local commit is
// the durable result, and refusing to acknowledge recorded work because the
// network is unavailable would defeat the local-first design.
func (p *boardPublisher) publish(
	ctx context.Context,
	result core.MutationResult,
	err error,
) (core.MutationResult, error) {
	if err != nil {
		return result, err
	}
	if !p.repository.HasTasksRemote(ctx) {
		return result, nil
	}
	if !p.inline.Load() {
		// A watcher handed this change after a move would be refused in its
		// own log while the page said nothing, so this checkout's copy of the
		// remote's identity ref, which the watcher keeps current, is read
		// again first: a local read, never a network one (CheckRemoteNotMoved).
		if movedErr := p.repository.CheckRemoteNotMoved(ctx); movedErr != nil {
			result.Warnings = append(result.Warnings, publicationWarning(movedErr))
			return result, nil
		}
		if p.handOff(result.Task.ID) {
			return result, nil
		}
	}
	if _, pushErr := p.repository.PushTask(ctx, p.config, result.Task.ID); pushErr != nil {
		result.Warnings = append(result.Warnings, publicationWarning(pushErr))
	}
	result.Warnings = append(result.Warnings, p.repository.PublicationWarnings()...)
	return result, nil
}

// publicationWarning is the warning beside a recorded change whose
// publication failed. A refusal because the tasks moved gets its own code, so
// a hosted board can say so without disclosing the server's paths.
func publicationWarning(err error) core.Warning {
	if refusal, found := core.TasksRemoteRefusalOf(err); found &&
		(refusal.Reason == core.TasksRemoteMoved || refusal.Reason == core.TasksRemotePublishedAfterMove) {
		return core.Warning{
			Code:    core.WarningTasksMoved,
			Message: "the change was recorded locally, but this project's tasks have moved: " + err.Error(),
		}
	}
	return core.Warning{
		Code:    core.WarningAutoSync,
		Message: "the change was recorded locally, but publishing it failed: " + err.Error(),
	}
}

// publishConfig sends the configuration ledger a status change just moved.
//
// It is publish for the change that has no task ref: the same hand-off to a
// watcher, the same fallback to pushing inline when none answers, and the same
// treatment of a rejection as a warning beside a recorded change rather than as
// a failed request. The nudge carries no task ID because there is no task — a
// watcher's nudge wakes its loop, which synchronizes everything this clone
// holds, so the ledger rides that just as a task would.
//
// A refusal by origin is read out of the result rather than out of an error,
// because that is where publication puts it: the ledger's publication carves out
// a refusal deliberately — the change is durable locally and the next fetch
// replays it — and reports the state through the result instead. A caller that
// only checked the error would answer a reader that their column change was
// published when origin never took it, which is exactly the silence the
// carve-out was written to avoid. The detail is the sentence the CLI prints for
// the same condition.
func (p *boardPublisher) publishConfig(ctx context.Context) []core.Warning {
	if !p.repository.HasTasksRemote(ctx) {
		return nil
	}
	if !p.inline.Load() {
		if movedErr := p.repository.CheckRemoteNotMoved(ctx); movedErr != nil {
			return []core.Warning{publicationWarning(movedErr)}
		}
		if p.handOff("") {
			return nil
		}
	}
	published, err := p.repository.PushConfig(ctx, p.config)
	if err != nil {
		return []core.Warning{publicationWarning(err)}
	}
	if published == nil {
		return nil
	}
	if detail, unsettled := published.Warning(); unsettled {
		return []core.Warning{{
			Code:    core.WarningAutoSync,
			Message: "the change was recorded locally, but " + detail,
		}}
	}
	return nil
}

// handOff reports whether a trustworthy watcher accepted the change.
//
// The socket is dialed rather than the in-process loop being called directly,
// because `serve` runs no loop of its own when an external watcher already owns
// the repository. Dialing covers both, and reuses the path the CLI exercises.
//
// An untrustworthy watcher is refused for the same reason the CLI refuses one:
// a watcher whose last synchronization failed knows origin is unreachable, and
// accepting its receipt would swallow the warning that says so.
//
// The watcher answers one request per connection, so the status and the nudge
// are asked on two, as the CLI's probe and nudge are.
func (p *boardPublisher) handOff(taskID string) bool {
	client, err := syncloop.Dial(p.repository.CommonGitDir, watcherProbeDeadline)
	if err != nil {
		return false
	}
	status, err := client.Status()
	_ = client.Close()
	if err != nil || !status.Trustworthy(time.Now()) {
		return false
	}
	client, err = syncloop.Dial(p.repository.CommonGitDir, watcherProbeDeadline)
	if err != nil {
		return false
	}
	defer client.Close()
	return client.Nudge(taskID) == nil
}

// serveWatcher runs a sync loop alongside the board.
//
// Whoever binds the socket owns the loop. A board that finds an external
// watcher already answering runs none and retries each interval, so the two
// never both fetch, the board still starts, and a watcher's death is picked up
// within one interval.
func serveWatcher(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	store *projection.Store,
	stderr io.Writer,
) *boardWatcher {
	watcher := &boardWatcher{finished: make(chan struct{})}
	go func() {
		defer close(watcher.finished)
		for ctx.Err() == nil {
			err := syncloop.Run(ctx, syncloop.Options{
				CommonGitDir: repository.CommonGitDir,
				Repository:   repository,
				Config:       config,
				Projection:   store,
				Stderr:       stderr,
			})
			if !errors.Is(err, syncloop.ErrWatcherLive) {
				if err != nil && ctx.Err() == nil {
					fmt.Fprintf(stderr, "workbook: board synchronization stopped: %s\n", err)
				}
				return
			}
			watcher.announceExternal(stderr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(syncloop.DefaultInterval):
			}
		}
	}()
	return watcher
}

type boardWatcher struct {
	finished chan struct{}
	once     sync.Once
}

func (w *boardWatcher) announceExternal(stderr io.Writer) {
	w.once.Do(func() {
		fmt.Fprintln(stderr, "Workbook board: an external sync watcher owns this repository; not starting a second one.")
	})
}

// stop waits for the loop to finish, including its final synchronization, so
// the board's shutdown does not race publication. The loop and the HTTP drain
// run concurrently rather than in series, so shutdown stays inside one budget.
func (w *boardWatcher) stop() {
	select {
	case <-w.finished:
	case <-time.After(syncloop.DefaultShutdown + time.Second):
	}
}

// openProjection opens this repository's projection cache together with the
// release that closes it.
//
// Every site in this package opens the cache through here rather than calling
// projection.Open itself, because the handle has to be given back: database/sql
// starts a connectionOpener goroutine per *sql.DB and only Close stops it, so a
// process that runs command after command in itself — `workbook serve`, the
// sync watcher, this package's own test binary — accumulates one goroutine per
// command otherwise. A one-shot command leaks it only until it exits, which is
// why this went unnoticed; the long-lived callers are the ones it costs.
//
// The release is returned rather than deferred here because the caller decides
// when the store stops being used: a command closes it as it returns, and
// `serve` holds one open for the life of the server.
func openProjection(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
) (*projection.Store, func(), error) {
	store, err := projection.Open(ctx, repository, config)
	if err != nil {
		return nil, nil, err
	}
	// The close is discarded rather than reported: a command has already
	// written its result by the time this runs and is about to exit, so a cache
	// that will not close is neither actionable nor visible to anybody. The two
	// paths that hold a store for the life of a process say so instead; see
	// openLongLivedProjection.
	return store, func() { _ = store.Close() }, nil
}

// openReadProjection is openProjection for a command that only reads tasks.
// When this checkout's cache folder cannot be written, it reads through a
// cache of its own in a temporary folder, built from the task refs and removed
// by the release, and says so once on stderr. The answer is the one the shared
// cache gives; stdout, JSON included, is unchanged. A command that writes
// opens the shared cache through openProjection and fails as it did.
func openReadProjection(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	stderr io.Writer,
) (*projection.Store, func(), error) {
	store, unwritable, err := projection.OpenForReading(ctx, repository, config)
	if err != nil {
		return nil, nil, err
	}
	if unwritable != "" {
		fmt.Fprintf(stderr, "workbook: the projection cache folder %s cannot be written, so the cache is not in use; this read answers from Git\n", unwritable)
	}
	return store, func() { _ = store.Close() }, nil
}

// openLongLivedProjection is openProjection for the two paths that keep one
// store for the whole life of a process — `workbook serve` and the sync
// watcher.
//
// It differs in one thing: its release reports a close it could not do. Those
// two close as a long-running process shuts down rather than as a command
// returns, so there is a reader still there to tell, and a projection cache
// that refuses to close is worth one line to them.
func openLongLivedProjection(
	ctx context.Context,
	repository *gitstore.Repository,
	config core.ProjectConfig,
	stderr io.Writer,
) (*projection.Store, func(), error) {
	// The release openProjection hands back is the silent one, replaced here
	// rather than wrapped, so there is still exactly one projection.Open in
	// this package.
	store, _, err := openProjection(ctx, repository, config)
	if err != nil {
		return nil, nil, err
	}
	return store, func() {
		if closeErr := store.Close(); closeErr != nil {
			fmt.Fprintf(stderr, "workbook: could not close the projection cache: %s\n", closeErr)
		}
	}, nil
}

// openServiceParts also returns the repository and projection the service was
// built on, so a long-running command can share them with a sync loop instead
// of opening a second projection handle on the same cache file, and the release
// that closes that projection.
//
// Its one caller outside the tests is `workbook serve`, which holds that
// projection for the life of the server, so the release is the reporting one;
// see openLongLivedProjection.
func openServiceParts(
	ctx context.Context,
	cwd string,
	stderr io.Writer,
) (core.Service, *gitstore.Repository, *projection.Store, func(), error) {
	repository, config, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return core.Service{}, nil, nil, nil, err
	}
	actor, err := repository.Actor(ctx)
	if err != nil {
		return core.Service{}, nil, nil, nil, err
	}
	// The project's own statuses and priorities, not the built-in defaults.
	// This is what turns the per-project vocabularies on for real: every
	// projected task resolves its stored status and its stored priority through
	// the configured forwarding chains, every mutation settles a stale token
	// against them, and the board's columns and priority order are the
	// project's own.
	//
	// Both from one read, for the reason gitstore.VocabularyState exists: a
	// caller answered from either side of a fetch would draw one board out of
	// two configurations.
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return core.Service{}, nil, nil, nil, err
	}
	// Opened last, after everything else that can fail, so no error path
	// between here and the return leaves a projection nobody holds the release
	// for.
	store, release, err := openLongLivedProjection(ctx, repository, config, stderr)
	if err != nil {
		return core.Service{}, nil, nil, nil, err
	}
	return core.Service{
		Config:     config,
		Vocabulary: state.Vocabulary,
		Priorities: state.Priorities,
		// And the keys, from the same read, so every surface this constructor
		// serves — `serve` included — mints under the key the ledger names and
		// decides which task IDs are this project's from the set rather than
		// from the founding key in the identity.
		Keys:   state.Keys,
		Reader: store,
		Writer: repository,
		Blobs:  repository,
		// The read half of the same store, beside the write half above. The one
		// long-running caller of this constructor is `serve`, whose attachment
		// download route serves an attachment's bytes through
		// Service.AttachmentContent; without this the board could stage an
		// attachment it could never hand back, answering every download with
		// "attachment blob reader is not configured". The read-only service the
		// one-shot commands open has carried it since `show --get-attachment`
		// shipped.
		BlobReads:  repository,
		Projection: store,
		History:    store,
		IDs:        core.CryptoULIDSource{Now: recordedNow},
		Now:        recordedNow,
		Actor:      actor,
	}, repository, store, release, nil
}

// openReadService also returns the release that closes the projection the
// service reads through; see openProjection.
func openReadService(ctx context.Context, cwd string, stderr io.Writer) (core.Service, func(), error) {
	service, _, release, err := openReadServiceWithRepository(ctx, cwd, stderr)
	return service, release, err
}

// openReadServiceAsReader is a read service that also knows who is reading:
// the person WORKBOOK_ACTOR names, or else this checkout's `user.email`.
//
// Only `show` asks, because only `show` answers a question about the reader —
// which comments they may edit — and the checkout's identity costs a Git
// call the other reads have no use for. A checkout with no identity reads as
// nobody, who may edit nothing; that is the answer the write service would
// give, since it refuses to record anything without one.
func openReadServiceAsReader(ctx context.Context, cwd string, stderr io.Writer) (core.Service, func(), error) {
	service, repository, release, err := openReadServiceWithRepository(ctx, cwd, stderr)
	if err != nil {
		return core.Service{}, nil, err
	}
	if actor, err := repository.Actor(ctx); err == nil {
		service.Actor = actor
	}
	return service, release, nil
}

func openReadServiceWithRepository(ctx context.Context, cwd string, stderr io.Writer) (core.Service, *gitstore.Repository, func(), error) {
	repository, config, err := openRepository(ctx, cwd, stderr)
	if err != nil {
		return core.Service{}, nil, nil, err
	}
	// Both configured vocabularies, from one read, exactly as the write
	// service above opens on both. A read service that loaded only the statuses
	// would refuse `list --priority` for a priority the project configured and
	// sort every task it did list against a vocabulary the project does not
	// use.
	state, err := repository.LoadVocabularyState(ctx, config)
	if err != nil {
		return core.Service{}, nil, nil, err
	}
	// Opened last, after the read above that can fail, for the reason
	// openServiceParts opens it last.
	store, release, err := openReadProjection(ctx, repository, config, stderr)
	if err != nil {
		return core.Service{}, nil, nil, err
	}
	return core.Service{
		Config:     config,
		Vocabulary: state.Vocabulary,
		Priorities: state.Priorities,
		// And the keys, for the reason the two vocabularies are here: a read
		// service without them would refuse `list --key` for a key the project
		// configured, and resolve a prefix against the founding key alone.
		Keys:    state.Keys,
		Reader:  store,
		History: store,
		// A read service reads attachments too: their bytes are Git objects
		// rather than projection rows, and serving one is a read like any
		// other. It is the read half alone — nothing here may write.
		BlobReads: repository,
		IDs:       core.CryptoULIDSource{Now: recordedNow},
		Now:       recordedNow,
	}, repository, release, nil
}

// openRepository opens the repository a command runs against and loads its
// configuration.
//
// It is also the one place a command reports identity drift. Resolving the
// canonical identity can find an advisory record missing or a private guard
// that had to be repaired; none of that stops the command, and none of it
// should be silent either. Every command funnels through here, so saying it
// once here says it once per command.
func openRepository(ctx context.Context, cwd string, stderr io.Writer) (*gitstore.Repository, core.ProjectConfig, error) {
	return openRepositoryFor(ctx, cwd, stderr, "", true)
}

// openRepositoryFor opens the project, and refuses it until `workbook setup`
// has run again when the project's tasks remote says so (see
// gitstore.CheckTasksRemote). remote, from fetch, push and sync --remote,
// points the handle at another remote, and skips that check: naming the
// remote is how a checkout reads a remote it has not set up.
//
// check is false only for the commands that are how a checkout gets out of
// those states: the settings commands and move-tasks. Setup opens the
// repository itself.
func openRepositoryFor(ctx context.Context, cwd string, stderr io.Writer, remote string, check bool) (*gitstore.Repository, core.ProjectConfig, error) {
	repository, err := gitstore.Open(ctx, cwd)
	if err != nil {
		return nil, core.ProjectConfig{}, err
	}
	repository.Now = recordedNow
	repository.SyncNotices = stderr
	config, err := repository.LoadConfig()
	if err != nil {
		return nil, core.ProjectConfig{}, err
	}
	if drift, found := repository.IdentityDrift(); found && stderr != nil {
		fmt.Fprintf(stderr, "workbook: warning: %s\n", drift.Detail)
	}
	if remote != "" {
		if err := repository.UseRemote(ctx, remote); err != nil {
			return nil, core.ProjectConfig{}, err
		}
		return repository, config, nil
	}
	if check {
		if err := repository.CheckTasksRemote(ctx); err != nil {
			return nil, core.ProjectConfig{}, err
		}
	}
	return repository, config, nil
}

// unreadableParkedLog names each parked ref the board skipped because it
// cannot be read, once for each commit the ref holds, so a board polling every
// second does not repeat it, nor does a task whose tip moves and changes the
// reason's wording.
//
// It remembers only the refs the latest listing reported unreadable: one it
// no longer reports, because somebody dismissed or removed it, it became
// readable, or its task is gone from the board after a reset, is forgotten,
// so the record is never larger than the refs it describes. The board always
// lists every task it shows, so a ref is not forgotten merely because a
// listing left its task out. A ref forgotten and met unreadable again is
// named again.
type unreadableParkedLog struct {
	mu  sync.Mutex
	out io.Writer
	// logged holds, by parked ref name, the task and the commit it was
	// logged for.
	logged map[string]gitstore.UnreadableParkedRef
}

// note logs what refs names that has not been logged, and forgets what was
// logged that refs no longer names.
func (log *unreadableParkedLog) note(refs []gitstore.UnreadableParkedRef) {
	if log.out == nil {
		return
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.logged == nil {
		if len(refs) == 0 {
			return
		}
		log.logged = make(map[string]gitstore.UnreadableParkedRef)
	}
	current := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		current[ref.Ref] = struct{}{}
		if logged, done := log.logged[ref.Ref]; done && logged.Commit == ref.Commit {
			continue
		}
		log.logged[ref.Ref] = ref
		fmt.Fprintf(log.out, "workbook serve: skipped parked ref %s (commit %s) of %s, which cannot be shown as set-aside edits: %s\n",
			ref.Ref, ref.Commit, ref.TaskID, ref.Reason)
	}
	for name := range log.logged {
		if _, still := current[name]; !still {
			delete(log.logged, name)
		}
	}
}

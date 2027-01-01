# Contributing to Workbook

Workbook is developed on a trunk: features merge to `main` continuously, and
releases are periodic version bumps. Pull requests are welcome — build from
source, make the full test suite pass, and describe what the change does and
why. [AGENTS.md](AGENTS.md) records the architectural invariants and testing
expectations every change is held to; they apply to human contributors just as
much as to coding agents.

## Building from source

A Go toolchain (1.26 or newer) and Git are the only requirements:

```sh
./scripts/install.sh            # builds and installs ~/.local/bin/workbook
./scripts/install.sh ~/bin wb   # or pick your own destination and name
```

## Building the desktop app

The desktop app under `desktop/` needs Node 22 as well as Go and Git:

```sh
cd desktop
npm ci
npm run stage      # builds the CLI from this checkout into desktop/build
npm start          # runs the shell against the staged CLI, or the installed one without a stage
npm run check      # the shell's own checks; see desktop/README.md
npm run dist       # packages macOS arm64; see desktop/README.md for the others
```

`npm run stage` delegates to `scripts/install.sh`, so the bundled binary is
stamped like any source build. Nothing under `desktop/` is Go: `gofmt`,
`go vet` and `go test ./...` do not see it, and `scripts/desktop_stage_test.go`
is what exercises the stage script from the Go suite. After `WORKBOOK_REF`
staging, `desktop/build/workbook-src` is a full checkout that `gofmt -l .`
will walk (the Go tools skip it as a nested module); it is ignored by git and
never created in CI.

## Setting up a development environment

Working on Workbook with Workbook needs a build that survives a broken working
tree. `scripts/setup-dev-env.sh` installs both builds into separate directories
under separate names, so neither can shadow or overwrite the other:

```sh
./scripts/setup-dev-env.sh
```

| Build | Name | Default location | Source |
| --- | --- | --- | --- |
| published | `workbook` | Homebrew prefix, or `$HOME/.local/share/workbook/stable/bin` | the tap, or the newest release tag |
| working tree | `workbook-dev` | `$HOME/.local/share/workbook/dev/bin` | the current checkout |

The published build comes from `brew install dgoings/tap/workbook` wherever
Homebrew is installed. Without Homebrew the script builds the newest release tag
instead, in a detached worktree that leaves the checkout untouched. Both routes
produce a `workbook` to fall back on when `workbook-dev` breaks; a source-built
fallback reports a leading `v`, as any source build does.

The script adds both directories to the detected shell profiles inside a marked
block that later runs replace rather than duplicate, and prints the `PATH`
export needed by the current shell. It ends by reporting the resolved path and
reported version of each build.

Useful options:

```sh
./scripts/setup-dev-env.sh --dev-only                  # rebuild the working tree alone
./scripts/setup-dev-env.sh --stable-method source      # skip Homebrew entirely
./scripts/setup-dev-env.sh --stable-version v0.2.0     # pin the fallback release
./scripts/setup-dev-env.sh --no-profile                # leave shell profiles alone
```

`WORKBOOK_STABLE_PREFIX`, `WORKBOOK_DEV_PREFIX`, and `WORKBOOK_SETUP_PROFILE`
override the install prefixes and the profile that is updated. Run
`workbook-dev setup` afterwards to bootstrap the clone.

### Remote agent sessions

`.claude/hooks/session-start.sh` runs the same setup for Claude Code on the web.
It is registered as a `SessionStart` hook in `.claude/settings.json` and does
nothing outside a remote session, so local checkouts keep their own shell
profile and install locations. In a remote session it warms the Go module and
build caches, installs `workbook-dev` and then `workbook`, adds both install
directories to `PATH` for the session, and runs `workbook-dev setup` to
bootstrap the clone. The working-tree build is installed first, and a failure to
build the published release is reported rather than fatal, so a session always
ends up with a CLI.

Use help to discover commands and their options:

## Working on the web board

The page `workbook serve` draws is one HTML document and one Go
`html/template`, but its source is split by concern into files under
`internal/webui/assets/`:

- `page/` holds the markup: `card.html` is the card template every column
  renders, `head.html` the document head, `body.html` the server-rendered
  body, and `tail.html` the closing tags.
- `style/` holds the one stylesheet, in cascade order: `theme.css` declares
  the color tokens a project may override, then `chrome.css` (header, filter
  row, switches, notices), `config.css`, `board.css`, `task.css`,
  `markdown.css`, `layout.css` (width and motion queries) and `dark.css`.
- `script/` holds the one client script, which is a single function from the
  first line of `boot.js` (page elements and shared state) to the last line
  of `events.js` (document listeners and the poll). The files between are
  named for what they draw or do: `cards.js`, `filters.js`, `task-form.js`,
  `mutations.js` (the optimistic queue), `config-statuses.js`,
  `config-priorities.js`, `config-keys.js`, `config-display.js`, `drag.js`,
  `render.js` and so on.

`pageFragments` in `internal/webui/page.go` lists every file in the order
they are joined. The handler joins their text and parses the result once, so
the page served is the same bytes one file would produce and html/template
escapes each piece in the context it lands in after the join. That is why a
fragment is usually not valid on its own: `head.html` opens the `<style>`
element the `style/` files fill, and a script file is a run of statements
inside that one function.

To add a fragment, create the file and name it in `pageFragments` at the place
its text belongs. Cut only between whole top-level CSS rules, elements, or
script statements. A file that is not listed, or a listed file that is
missing, fails the `internal/webui` tests and stops `workbook serve` as it
starts, before it listens, and `TestPageFragmentsMatchAssetsDirectory` also
catches a file `go:embed` would leave out, such as one whose name begins with
`_`. No build step or bundler is involved; Go embeds the files as they
are.

## Continuous integration

`.github/workflows/ci.yml` runs on every push to `main` and every pull request
against it, and the same for a `maint/vX.Y` line branch, since a patch to an
older line is released only from a commit this workflow verified. The Go
verification runs on `ubuntu-24.04` and `macos-15`, because Workbook publishes
darwin and linux archives. On every event `ubuntu-24.04` verifies
formatting with `gofmt -l .`, runs `go vet ./...`, and runs `go test ./...`,
and `macos-15` verifies formatting, runs `go vet ./...` and runs
`go build ./...`. The macOS tests run after the merge; see
[The macOS suite](#the-macos-suite) below.
`ubuntu-24.04` also cross-compiles the CLI for Windows
(`GOOS=windows GOARCH=amd64 go build ./cmd/workbook`): the whole tree does not
compile for Windows -- `internal/perf` uses Unix process control -- but the
CLI itself does and must keep doing so, since the desktop app's Windows
installer bundles it, and this step catches a commit that breaks that without
waiting for the Windows runner below.

A third runner, `windows-2025`, is in the matrix for the desktop app; see
below. It also runs a native `go build ./cmd/workbook`, which is the only Go
verification it gets today: `go build ./...`, `go vet ./...` and
`go test ./...` do not work there until `internal/perf` is behind a build tag
and the Unix-only tests are guarded, a deliberately separate piece of work.

The one change that does not pay for all of that is a change to the marketing
site. Nothing builds `site/` or `render.yaml`, no package embeds them, and no
test reads them, so a step after the checkout diffs the change and skips the
toolchain installs, the capability preflight and the three verification
commands when every changed file is one of those two paths. The triggers stay
unfiltered on purpose: `Verify on ubuntu-24.04` and `Verify on macos-15` are
required checks, and `paths-ignore` would keep the run from starting at all,
leaving a site-only pull request waiting forever on a status GitHub was never
going to send. The gate fails open, so an event it does not model, a base
commit that is missing or all zeros, a force push, a failed diff, or an empty
diff all verify everything. Documentation is not exempt, because the suite
asserts on what these guides say.

The desktop app under `desktop/` is the other exemption, with a different
answer. The Go program cannot see a change confined to it, so such a change
skips the Go matrix by the same gate; but the app is not inert, so the gate's
second decision, `desktop_changed`, runs the shell's own checks instead:
`npm ci` and `npm run check` in `desktop/`, on the Ubuntu and Windows
runners. The app ships a Windows installer, and the v0.6.0-rc2 release was
the first time the desktop tests ever ran on Windows, where nine of them
failed on POSIX assumptions the checks had never been asked to prove wrong
before. A change touching both `desktop/` and the Go program runs both;
every uncertainty runs both. The stage script that builds the CLI the app
bundles is covered by the Go suite through `scripts/desktop_stage_test.go`.

### The macOS suite

A pull request does not wait for the tests on macOS. `Verify on macos-15`
formats, vets and builds, which takes a couple of minutes and proves the tree
compiles for darwin, tests included. The tests themselves run on the push that
follows the merge, to `main` or to a line branch, as three more `macos-15`
matrix entries that each test one part of the suite at the same time:

| Check | Packages |
| --- | --- |
| `Verify on macos-15 (cli tests)` | `internal/cli` |
| `Verify on macos-15 (storage tests)` | `internal/gitstore`, `internal/projection`, `internal/perf`, `scripts` |
| `Verify on macos-15 (other tests)` | every other package |

`scripts/ci-shard-packages.sh <part>` prints a part's packages, and "other" is
whatever the first two leave, so a new package needs no edit there. A release
still waits for all three: `scripts/check-commit-verified.sh` requires every
check run named `Verify on ` to have succeeded, and these are named that.

The reason is the runner, not the tests. Starting a process costs about five
times more on `macos-15` than on `ubuntu-24.04`, the suite starts some 220,000
`git` processes, and the runner has three cores with none idle. Measured from
2026-12-06 to 2026-12-08, the Test step took 17 to 35 minutes there on
`maint/v0.7` and 45 to 56 on `main`, against 7 to 18 on Ubuntu, and a macOS job
waited up to 39 minutes more for a runner, because an account gets five macOS
jobs at once. Of 60 runs, 11 failed on macOS where Ubuntu passed, each on one
test's timing and none on a defect in the program.

What this gives up: a break that only macOS shows is found after its merge, on
the push's run, not before. `main` or the line is then red until it is fixed,
and no release can be cut from it meanwhile. When a pull request changes
something that may differ on macOS, such as file system or process handling,
ask for the tests before the merge by giving it the `macos-tests` label. The
label is read when a run starts, so open the pull request with it, or add it
and then push a commit; rerunning an earlier run does not see it.

Splitting the suite does not make the runner faster. It gives each part three
cores of its own, so a push starts four macOS jobs where an account runs five
at once, and a burst of merges still queues.

`Verify on windows-2025` reports like the other two, but it is not yet in the
branch ruleset, so today it blocks a release rather than a merge:
`scripts/check-commit-verified.sh` requires every `Verify on ` check run to
have succeeded before a release is cut, while a merge waits only on the two
required checks. Adding it to the ruleset is a repository setting, not
something this workflow can assert, and until that happens a Windows-only
desktop regression can reach `main` behind a green tick.

A suite that skips is the failure this workflow is built to prevent. The
embedded web board tests execute the rendered client with `node`, its layout
tests measure the board in headless Chrome or Chromium (found on `PATH`, in
the macOS application bundles, or at `WORKBOOK_TEST_CHROME`), and the
cross-object-format tests need a Git that can create SHA-256 repositories;
without any of these, those tests skip and the package still reports `ok`. Four
things stop that:

- `scripts/check-ci-capabilities.sh` runs before the suite and fails, naming
  the tool, when node, Chrome or SHA-256 Git support is absent.
- `WORKBOOK_TEST_REQUIRE_CAPABILITIES=1` turns a missing capability into a test
  failure. Tests report one through `internal/testenv.MissingCapability`
  instead of `t.Skip`, which skips locally and fails wherever the variable is
  set.
- A guard test in `internal/testenv` parses the module's Go sources — test
  files and the helper packages that take a `*testing.T` — and fails when a
  function probes for a tool with `exec.LookPath` and then calls a bare
  `t.Skip`. The variable above cannot see such a skip at all, and the report
  below lists it without failing the run, so nothing else makes it fatal. A
  function that skips for an unrelated reason is named in that test's
  `bareSkipExceptions` list with the reason, and an entry that stops matching
  fails as stale.
- `scripts/skipreport` reads `go test -json`, replays the readable output, and
  writes every skip and every missing-capability failure to the job summary, so
  a shrinking suite is visible rather than green.

The browser tests drive Chrome from `node` over the DevTools protocol, through
node's built-in WebSocket client. That needs Node 22 or later, or Node 20.10 or
later, on which the harness passes `--experimental-websocket` itself; nothing
needs setting by hand. An older `node` is reported as a missing capability
naming the version it found. Every `node` and Chrome the `internal/webui` tests
start runs without the machine's proxy settings (`HTTP_PROXY`, `HTTPS_PROXY`,
`ALL_PROXY`, `NO_PROXY` and `FTP_PROXY`, in either case) and without any `NODE_`
variable, `NODE_OPTIONS` and `NODE_USE_ENV_PROXY` among them, so a sandbox or a
shell that sets them does not change a result. Each browser test logs how long
Chrome took to come up and how long the driver ran, which is where to look when
a runner's browser tests slow down. CI sets up Node 22.

`TestBrowserDesktopLayoutMatchesTheRecording` holds the desktop board to the
recording in `internal/webui/testdata/desktop-layout` and runs only where
`WORKBOOK_TEST_DESKTOP_LAYOUT` is set. CI sets it on `ubuntu-24.04`. To run it
locally, and to record it again after changing the desktop layout on purpose,
see the comment at the top of `internal/webui/desktop_layout_test.go`.

Run the same report locally:

```sh
set -o pipefail
go test ./... -json | go run ./scripts/skipreport
```

### Running tests locally

A bare `go test ./...` passes with no flags. The slowest package under
whole-tree contention is `internal/cli`, at about 450 seconds on an 18-core
dev laptop when last measured (2026-12-06) — inside Go's 600-second
per-package default, if not by much — and it finishes in about 130 seconds
run alone; the difference is the rest of the tree, which keeps every
core saturated for most of the run. The whole tree finished in about 7m30s on
the same laptop; see Running the full suite locally below for running it
beside other work. Because the machine stays saturated, size a new
test's timeout as a hang guard in the tens of seconds rather than a
stopwatch tuned against a quiet machine, and do not expect a package's own
serial list to buy a quiet machine across packages — it orders only that
package's tests against each other, not against the other six packages
running at the same time.

`internal/cli`, `internal/gitstore`, `internal/projection`, `internal/webui`,
`scripts`, `internal/perf`, and `internal/release` run their tests in parallel. `go test
./internal/cli/` needs no flags and no slicing: it finishes in about two
minutes on an 18-core dev laptop when run alone. `go test
./internal/gitstore/` finishes in about a minute, the same way. A new test in
any of the seven packages starts with `t.Parallel()` as its first statement.
One that must stay serial — because it calls `t.Setenv` or otherwise touches
process-wide state — is listed instead, with its reason, in the comment block
at the top of that package's `main_test.go`. `internal/perf`'s list also
holds tests that measure narrow timing windows and are kept serial on
purpose, so that at least their own package's fixture builds are not running
beside them.

`internal/cli`, `internal/gitstore`, and `internal/projection` copy an
initialized project template minted once, in their `TestMain`, rather than
minting one per test; every copy shares the template's project ID. A test
whose subject is the minting itself, or that needs a second, distinct
project, calls that package's fresh-mint helper instead:
`freshlyInitializedRepository(t)` in `internal/cli`; in `internal/gitstore`,
`mintWriteRepository` for the initialized-project fixture (the write
template's minted counterpart, used by the test that pins the copy against a
fresh mint) or `mintedSyncRepositories(t)` for the bare-origin-and-two-clones
fixture; and `mintWorkbookTemplate` in `internal/projection`.
`internal/testrepo.InitAt` is the one place the init sequence — `git init`
and the test identity — lives; `testrepo.New` calls it too, so a repository
built inside a test and any package's template are initialized by the same
code.

A test that writes a script or fake binary and then runs it — a fake `git`,
a stub `gh`, a hook — writes it with `testenv.WriteExecutable(t, path,
contents)`, or `testenv.WriteFile` in a helper with no `*testing.T`, never
`os.WriteFile`. On Linux, a parallel test that forks while the file is still
open for writing hands the descriptor to its child, and running the file
then fails with `text file busy` until that child execs; macOS never shows
it. The helper holds `syscall.ForkLock` while the file is open, which no
fork can run alongside. A guard test in `internal/testenv` fails on an
`os.WriteFile` or `os.OpenFile` in any source that imports `testing` when
the mode is a constant expression with an execute bit that it can fold: a
literal such as `0o755`, `os.ModePerm` or `fs.ModePerm`, a constant
declared in the same file, a conversion such as `fs.FileMode(...)`, or
these combined with bitwise operators. It does not follow a mode held in a
variable, a constant declared in another file, or a `Chmod` after the
write; review still has to catch those.

CI still runs the tree with `-timeout 75m` as margin, in the `Test` step of
`.github/workflows/ci.yml` and in each macOS part. The limit is for each
package, and `internal/cli` took between 40 and 55 minutes on the macOS
runner while every other package ran beside it. The release workflow's `Test`
step and `scripts/cut-release.sh` run the tree with the same limit, and a test
in `scripts/` holds the three together: on a hosted Ubuntu runner
`internal/cli` takes longer than Go's ten minutes, so a release run with a bare
`go test ./...` fails after its tag has been pushed. The release workflow runs
that step only for a commit its caller has not verified, as What the workflow
publishes below describes.

### Running the full suite locally

Run one test suite per machine at a time. `go test` runs up to GOMAXPROCS
packages at once and each package up to GOMAXPROCS tests at once, and most
tests start `git`, `go build` or a server, so a second suite beside the first
multiplies the load rather than adding to it: on 2026-12-02 an agent's full
run sat beside another agent's `go test -short ./internal/cli/...` at a load
average of about 48 on 18 cores and took more than 30 minutes. Prefer CI on the
pull request, or a cloud sandbox, for the full suite.

When a suite has to run on a laptop that is also doing other work, use the
wrapper, for the short suite as well as the full one:

```sh
scripts/full-suite.sh                      # -p 2 -parallel 4, whole tree
scripts/full-suite.sh -short               # the short suite, same caps and lock
scripts/full-suite.sh -run TestSync        # extra go test flags
WORKBOOK_TEST_P=4 WORKBOOK_TEST_PARALLEL=4 scripts/full-suite.sh
```

It runs `go test -p 2 -parallel 4 -count=1 -timeout 45m -json ./...`, replays
the readable output and the skip report through `scripts/skipreport` as CI
does, and writes the JSON stream to `test-reports/<UTC time>-<commit>.json`
(ignored by Git; `WORKBOOK_TEST_REPORT_DIR` moves it), so a slow run leaves
per-test timings to read afterwards. As in CI, a test skipped for a missing
capability makes the run exit non-zero even though `go test` passed. It takes a
lock in `$TMPDIR` first: a second run started while one is going, short or full,
exits at once and names the process holding it, and a lock whose process is gone
is taken over. The lock is in `$TMPDIR`, so it covers one user's runs, not other
accounts on the machine.

The caps were measured on 2026-12-06 on the 18-core, 64 GB M5 Pro dev laptop,
at commit `080bb23e` of `maint/v0.7`, one run at a time with a warm build
cache and `-count=1`. "Probe" is the time for a fixed single-threaded job
(hashing 300 MB with `shasum`) run every five seconds alongside the suite. It
takes 0.34s on the idle machine and stands in for how sluggish the laptop felt:

| `-p` / `-parallel` | Wall time | Mean / peak load | Probe median / p90 | Failures |
| --- | --- | --- | --- | --- |
| 18 / 18 (default) | 7m30s | 47 / 89 | 2.5s / 8.6s | none |
| 4 / 8 | 7m42s | 30 / 49 | 0.86s / 5.6s | `TestObserveWatcherWindowMeasuresARunningDaemon` |
| 4 / 4 | 9m40s | 19 / 39 | 0.44s / 1.65s | none |
| 2 / 4 | 11m07s | 11 / 20 | 0.43s / 0.53s | none |
| 2 / 4 via `scripts/full-suite.sh` | 10m04s | 12 / 18 | 0.44s / 0.67s | none |

`-p 2 -parallel 4` costs three to four minutes over the uncapped run and keeps
the machine close to idle responsiveness; `-p 4 -parallel 8` buys almost no
wall time over 4 / 4 and was loaded enough to fail an `internal/perf` timing
test. `internal/cli` is the critical path at every setting: 7m29s uncapped,
8m23s to 9m38s capped. That is why a capped run needs a `-timeout` longer than
Go's 10-minute default, and why the wrapper passes CI's 45 minutes. Remeasure
before changing the caps, and record the new table here.

## Releasing

Workbook is developed on a trunk. Features merge to `main` continuously, and a
release is a periodic version bump that gathers whatever has landed since the
last tag. Merging does not publish anything, so work can accumulate on `main`
until a group of it is worth releasing.

Every release is a version tag on `main`, except a patch to a minor version
`main` has moved past, which is a tag on that line's `maint/vX.Y` branch; see
Patch releases to an older line below. Three things can create one, and all
three end in the same publication.

### A release pull request

The usual path. Open a pull request that adds a `CHANGELOG.md` entry describing
the release, and label it `release:patch`, `release:minor`, or `release:major`.
Merging it cuts the release.

Work that needs prose may write it as it lands, under an `## Unreleased`
heading, rather than reconstructing it later from a pile of merged pull
requests. The release pull request then retitles that heading to the version
being cut. Leave it as `## Unreleased` until then: the check below reads the
highest-versioned `## vX.Y.Z` heading, wherever it sits in the file, and
refuses a label that disagrees with it, so an early version heading would block
every patch release until that version was cut. A heading for a version no
newer than the previous release counts as no entry at all, which is what lets a
patch to an older line forward-port its entry into this file without blocking
the next release.

```markdown
## v0.5.0 — 2026-08-08

### Added
- board reconcile rendering
```

The label and the changelog heading are two independent statements of the same
intent, and the release proceeds only when they agree. A changelog edit carrying
no label releases nothing, so an erroneous edit to the file is inert. A
`release:minor` or `release:major` label must be backed by an entry for the
version it implies. `release:patch` may be cut without one, for a fix that does
not warrant prose.

The entry is published as the release notes, so the check also holds its lead,
the prose between the heading and the first `### ` section, to 15 non-blank
lines. Keep the lead a short summary of the release, and write each change as a
bullet under a section, whether it lands under `## Unreleased` as it is merged
or in the release pull request. A paragraph added to the lead with each merged
change is how v0.7.0's notes came to open with 270 lines of prose.

Raising `SupportedFormatGeneration` implies at least `release:minor`. It
withdraws a capability from clones already in the field: they keep fetching,
keep reading, and keep publishing their own tasks, but they can no longer
change the configuration of a project that uses one of the new operations,
because folding that change would need rules an older build does not have.
`release:patch` is described above as a fix that does not warrant prose, and a
withdrawn capability always warrants prose. v0.5.1 shipped generation 2 as a
patch, and its changelog never mentioned the bump, even though the commit that
raised the constant (`cacaa1c`) wrote a full account of what it costs a team —
a cost that never reached anyone reading the release. This rule exists so it
does not happen again.

The check runs on the pull request itself, so a disagreement blocks the merge
rather than failing after it. It runs again against the merged commit before
tagging, because another release landing in between changes which version comes
next.

The three labels have to exist on the repository before this works:

```sh
gh label create release:patch --description "Merging cuts a patch release"
gh label create release:minor --description "Merging cuts a minor release"
gh label create release:major --description "Merging cuts a major release"
```

### The Actions button

For a patch that needs no prose, run **Cut Release** from the Actions tab, or:

```sh
gh workflow run cut-release.yml -f bump=patch
```

Pick `patch`, `minor`, or `major` and the version is computed from the newest
tag; fill in the optional exact version to override it. A pre-release is cut
here too, by giving the exact version in the form `0.6.0-rc1`; see Pre-releases
below. The same changelog rule applies, so a `minor` or `major` cut this way
still needs an entry. Releases are cut from `main`, or from a `maint/vX.Y` line
branch where only a patch to that line is cut, and a run on any other branch is
refused.

### From a checkout

```sh
./scripts/cut-release.sh 0.3.0
```

It refuses to publish anything until the release is one that can be reproduced:
the version is `MAJOR.MINOR.PATCH`, or `MAJOR.MINOR.PATCH-rcN` for a
pre-release, and orders after the latest release, `HEAD` is on `main` with
nothing uncommitted, `main` matches the remote, and the tag is unused both
locally and on the remote. It then runs `go test ./...`, creates the annotated
tag, and pushes only that tag.

It fetches only `main` and the `v*` release tags, so a stale copy of the
rolling `desktop-latest` tag does not get in the way. A release tag whose
remote and local copies differ is refused by name rather than overwritten,
since a published release tag never moves.

Check a release without publishing it with `--dry-run`, which runs every check
and stops before tagging:

```sh
./scripts/cut-release.sh 0.3.0 --dry-run
```

`--skip-tests` skips the test run, and `--remote` and `--branch` override the
`origin` and `main` defaults. With `--branch maint/vX.Y` it cuts a patch to that
line, refusing any version off the line or a pre-release, and follows the
line's newest release rather than the newest there is. On `main` it refuses a
version on a line that has its own `maint/vX.Y` branch on the remote. This path
does not
consult the changelog: it takes an exact version and trusts the person typing
it.

### Pre-releases

A pre-release is a version such as `v0.6.0-rc1`: the next version with `-rcN`
after it, where N counts from 1 with no leading zero. That is the only
pre-release form. Only an exact version cuts one, from the Actions button or
from a checkout; a bump label or a bump kind can only ever name a stable
version, so the release pull request path never produces one by accident. A
pre-release has to order after every existing tag, stable or pre-release, so
`0.6.0-rc2` follows `0.6.0-rc1`, and `0.6.0-rc1` cannot be cut once `v0.6.0`
exists.

It publishes the same four archives and checksums, on a GitHub release flagged
as a pre-release, with the `## Unreleased` section of the changelog as its notes
when there is one. It does not touch the Homebrew tap, so `brew upgrade` never
serves a pre-release. The desktop pre-release it cascades into leaves
`desktop-latest` alone in the same way, as Desktop releases below describes, so
the site's download links and an installed Workbench never serve one either. A pre-release needs no changelog entry of its own and the
entry check is not run, so leave `## Unreleased` where it is: it is what the
pre-release publishes as its notes.

The next stable release ignores pre-release tags when it computes its version,
so after `v0.6.0-rc2` a `release:minor` merge still cuts `v0.6.0` from `v0.5.1`,
and a `release:patch` still cuts `v0.5.2`.

### What the workflow publishes

A version tag such as `v0.1.0` runs the release workflow. It revalidates the
SemVer tag, publishes the four archives and checksums to GitHub Releases, and,
for the newest stable release, updates the `dgoings/homebrew-tap` formula from
those generated checksums; a pre-release leaves the tap alone, as Pre-releases
above describes, and so does an older release, as Only the newest release
moves below describes. The protected release environment exposes a credential
scoped only to that tap repository after validation. New assets are staged in a
draft, the tap update is pushed first, and the draft is published last. A rerun
verifies existing assets byte-for-byte and never overwrites them; a failed final
publication reverts the tap update a stable release made and removes only a
draft created by that run.

The release notes are the `CHANGELOG.md` entry when the version has one, and
generated from the commit log when it does not. GitHub does not document which
earlier tag generated notes start from when it is told none, so a stable
release names it with `--notes-start-tag`: the newest stable release before it
on its own line, or, for the first release of a line, the newest stable release
before it of all. `v0.5.2` cut after `v0.6.0` starts at `v0.5.1`, and `v0.6.0`
starts at the newest 0.5 release, never at its own candidate. The first release
of all, and every pre-release, leaves the start to GitHub.

Before building anything, the workflow checks that the tag sits on a branch
releases are published from, with `scripts/validate-release-branch.sh`: the
tag's commit has to be reachable from `main` on the remote, or, for a stable
`vX.Y.Z`, from that line's `maint/vX.Y` branch on the remote, and must not
already contain a higher stable release. A tag on an unmerged branch, a tag on
another line's branch, an older version tagged on newer code, or a tag on
`main` for a line that has its own `maint/vX.Y` branch publishes nothing.

The workflow runs the test suite once for each commit it publishes, and does
not repeat a run CI has already made. Which entrance the tag came through
decides it:

| Entrance | What was checked before the tag | Suite in the release job |
| --- | --- | --- |
| Cut Release workflow | every `Verify on ` check run passed on the tagged commit | skipped |
| Merged release pull request | every `Verify on ` check run passed on the reviewed head; the tag is on the merge commit | runs |
| Tag pushed from a checkout | `scripts/cut-release.sh` ran the suite on that machine, unless `--skip-tests` | runs |

The Cut Release workflow passes the release workflow `verified: true`, and the
`Test` step is skipped for it. Nothing else may pass it: the input says the
caller required CI to pass on the exact commit the tag names.

### Only the newest release moves

Latest on the Releases page, the Homebrew tap, the desktop download links and
the desktop app's updater all point at one release, and only the newest release
moves them. `scripts/release-is-newest.sh` decides, comparing the tag with the
other tags of its own sequence (`v*` for the CLI, `desktop-v*` for the app). A
stable release is the newest when no stable tag orders after it; a candidate
that is out does not count against it, so `v0.6.1` cut while `v0.7.0-rc1` is
out is still the newest. A pre-release is the newest when no tag at all orders
after it. The answer comes from the version, never from the branch a tag is
on: a patch cut from `maint/v0.6` while `main` holds only unreleased 0.7 work is
the newest release and publishes like any other.

The desktop cascade asks one question more. A candidate cascades into a desktop
candidate, so the newest stable release behind a newer candidate — `v0.6.1`
while `v0.7.0-rc1` is out — still moves Latest and the tap but cuts no desktop
release: its desktop tag would order behind `desktop-v0.7.0-rc1`, which the
planner refuses. `scripts/release-is-newest.sh --with-candidates` counts the
candidates too, and the run's summary says in a notice why the cascade was
skipped.

An older stable release — a rerun of a superseded one, or a patch to a line
`main` has moved past — is a quiet release. It is published to GitHub Releases
with its archives and notes, but with `--latest=false`; it leaves the Homebrew
tap alone; and it cascades into no desktop release, which the run's summary
says in a notice. An older desktop tag, cut by hand or rerun, is published the
same way: with `--latest=false`, leaving `desktop-latest` where it is. The tap is also never moved below the version its formula
already serves, whatever the tags say. The newest release publishes exactly as
it always did, and GitHub marks it Latest by default. A pre-release keeps its
own rules either way: never Latest, never the tap, never `desktop-latest`.

What is guaranteed, and what is not: the comparison reads the tags in the run's
own checkout, taken at full depth when the job starts. Against every tag pushed
before that, an older release never moves Latest, the tap, the cascade or
`desktop-latest` backward, and a checkout that does not carry the release's own
tag stops the run before anything is published rather than guess. Two CLI
releases publishing at the same moment are not ordered against each other, so
a tag pushed while another release is mid-run is best-effort; the tap push
still refuses to land over a formula it did not start from. The desktop
publication is not exposed to that: its publish job checks out inside the
global `desktop-latest` concurrency group, so it sees every desktop tag pushed
before it began publishing.

A tag pushed by a workflow using the default `GITHUB_TOKEN` does not start
another workflow run, so the two automated paths push their tag and then call
the release workflow directly. A tag pushed from a checkout starts it through
the `push` trigger as before. Publication has one implementation and three
entrances.

### Desktop releases

The desktop app carries its own tag sequence, `desktop-vX.Y.Z`, beside the
CLI's `vX.Y.Z`. They are separate because the app can ship a fix of its own
without a CLI release behind it, and one sequence would make every such fix
claim a CLI version that published nothing.

Every newest CLI release still cascades into a desktop one; an older one does
not, and neither does the newest one behind a newer candidate, as Only the
newest release moves above describes, and the `desktop-tag` and
`desktop-publish` jobs are skipped. After the release job publishes,
`desktop-tag` plans the companion tag with
`scripts/plan-desktop-release.sh` and pushes it, and `desktop-publish` calls
the desktop workflow with it. The two jobs sit inside the release run, so the
one environment approval already given covers them; and the tag is pushed and
the workflow called directly, for the same reason the cut workflows do it — a
tag pushed with the default token starts no run.

The cascade takes the CLI's own number, so `v0.6.0` becomes `desktop-v0.6.0`.
That works while the two sequences agree, and they stay equal until a
desktop-only release is cut. Once the newest desktop tag no longer orders
before the CLI's number, the planner refuses rather than invent a bump the app
did not ask for: it exits naming the manual cut instead, which fails the
`desktop-tag` job and leaves the CLI release published and whole. Cut the
desktop release by hand and the sequences are back in step.

A desktop release builds on all three runners, because each installer can only
be made on its own platform. Each build stages the newest CLI release reachable
from the released commit — which is the release just published when a CLI
release cascaded into this one, and the last CLI release when the desktop tag
was cut by hand, since a desktop-only tag has no CLI release of its own. It is
built for every architecture that runner's bundles cover, so the app ships the
CLI it was released with rather than whatever the host had, and the package's
version is stamped from the tag. The checked-in version stays `0.0.0`; the tag
is the one statement of what shipped.

It publishes two releases from that one build. The versioned one, such as
`desktop-v0.6.0`, is the record of what shipped, and is written once: a rerun
verifies the existing assets byte-for-byte and refuses to replace them. The
rolling `desktop-latest` is the fixed address the download links and the app's
updater point at, so it is moved to the new commit and its assets replaced on
every stable release whose tag is the newest stable desktop tag, including a
rerun that created nothing. An older desktop tag — a dispatched rerun of a superseded
release, say — publishes its versioned release with `--latest=false`, so it
does not take Latest from the newest release either, and leaves `desktop-latest`
on the newest one. Both carry the macOS
disk images and zips, the Linux AppImage and deb, the Windows installer, and
electron-builder's update manifests and blockmaps, which the updater reads.

To cut a desktop-only release, tag `main` and push it yourself:

```sh
git tag --annotate desktop-v0.6.1 --message "Workbench desktop-v0.6.1"
git push origin refs/tags/desktop-v0.6.1
```

A tag pushed by a person does start a run, so that push is the whole cut.

To publish an existing tag again — a run that died after tagging, or one whose
upload failed — run **Desktop Release** from the Actions tab and give it the
tag, or:

```sh
gh workflow run desktop-release.yml -f tag=desktop-v0.6.1
```

A rerun builds the tag as it was, so a fix that has landed on `main` since needs
a new tag, or a new candidate, before it can reach anyone. This is the same rule
the CLI's releases follow: a rerun republishes, it never rebuilds from something
newer.

A desktop pre-release is a `desktop-vX.Y.Z-rcN` tag. A CLI pre-release cascades
into one, and one can be cut by hand the same way a stable desktop release is.
Its versioned release, flagged as a pre-release, is all it publishes. It never
moves `desktop-latest`, however new it is, for the reason a CLI pre-release
leaves the Homebrew tap alone: the site's download links and every installed
copy's update check read that address, and a candidate is for the people who
went looking for one. They download it from the versioned release's own page,
such as `desktop-v1.0.0-rc1`, and the site links there while a candidate is
out.

An installed candidate reads `desktop-latest` like any other copy. It is
offered the stable release once that ships, because that orders after every
candidate of its version, and it is never offered the older stable release
`desktop-latest` holds until then. It is not told about a later candidate:
`rc2` is another download from its own release page.

### Patch releases to an older line

A fix normally ships in the next release from `main`. When someone on an older
release needs one without taking the next minor version — `main` already holds
0.6 work, say, and a 0.5 user needs a fix — it ships as a patch to that line
instead, cut from a `maint/vX.Y` branch. The trunk stays the trunk: a line
branch is created on demand from the release being patched, the first time
one is needed, and it never merges back into `main`.

1. Start the line, once:

   ```sh
   ./scripts/start-release-line.sh 0.5 --push
   ```

   It creates `maint/v0.5` at the newest stable `v0.5.*` tag and, with
   `--push`, pushes it; without `--push` the branch stays local and the push
   command is printed. It never creates a tag. It refuses when the branch
   already exists in the clone or on the remote, when the line has no stable
   release (a candidate does not start one), and when `main` has nothing since
   that release, since then the patch is cut from `main` as usual.

   From then on `main` releases nothing on the line's minor: the line cuts its
   patches, and `plan-release.sh`, `cut-release.sh` and the release workflow's
   branch check all refuse a version or tag on it from `main`. This matters
   for a line started for the newest minor, `maint/v0.6` while `main` holds 0.7
   work: a `release:patch` merged into `main` would otherwise cut `v0.6.2` with
   the 0.7 work in it, and the line's `v0.6.3` would then become the newest
   release without that work and take Latest and the tap back to it. `main`'s
   next release is a minor or major.

   A branch takes its workflows and release scripts from the release it starts
   at, and GitHub runs the branch's pushes, **Cut Release** runs and tags from
   that tree. A release cut before release lines existed, any tag without
   `scripts/start-release-line.sh` in it (`v0.6.0` and every release before
   it), cannot release from a line: its CI does not run on the branch, neither
   cut workflow accepts it, and its release workflow publishes any tag as the
   newest, so a patch tagged there would take Latest and the Homebrew tap
   backward and start a desktop release. The script refuses such a release
   unless given `--bootstrap`. With it, the line's first pull request has to
   bring `main`'s `.github/workflows/` and `scripts/` onto the line, with
   whatever their tests need from `main`, carrying no release label; GitHub
   runs a pull request's workflows from its own merge result, so Verify and the
   label check run on it. Push no tag on the line, by hand or otherwise, until
   that pull request has merged.

2. Land the fix on `main` first, in an ordinary pull request, so the next
   release from `main` carries it too.

3. Cherry-pick it onto the line in a pull request whose base is `maint/v0.5`:

   ```sh
   git switch --create backport/the-fix origin/maint/v0.5
   git cherry-pick -x <commit>
   ```

   Pick the fix's own commits; a pull request merged into `main` with a merge
   commit is picked with `git cherry-pick -x -m 1 <merge>`. Drop any hunk that
   adds to `main`'s `## Unreleased` changelog section: that prose describes
   `main`'s next release, not the line's.

   If the fix deserves prose, add its entry to the line's `CHANGELOG.md` as
   `## v0.5.2 — 2026-10-12`. Label the pull request `release:patch`: a line
   cuts patches only, so `release:minor` and `release:major` are refused on it.
   Once the line carries the tooling, CI verifies it as it would a pull request
   into `main`, and the label check plans it on the line, following the newest
   `v0.5.*` release and refusing any version off the line.

4. Merge it. That cuts `v0.5.2` from the merge commit on `maint/v0.5`, the way
   merging a release pull request into `main` cuts main's release. The other
   two paths work on a line as well: **Cut Release** run on the line's branch,

   ```sh
   gh workflow run cut-release.yml --ref maint/v0.5 -f bump=patch
   ```

   or `./scripts/cut-release.sh 0.5.2 --branch maint/v0.5` from a checkout of
   it. A line cuts no pre-releases on any path.

5. Forward-port the changelog entry, if there was one, in a follow-up pull
   request into `main` carrying no release label. Copy the `## v0.5.2` entry
   into `main`'s `CHANGELOG.md` in version order — below `## v0.6.0`, above
   `## v0.5.1` — so the file records every release, and leave `main`'s
   `## Unreleased` section alone. The release check reads the highest-versioned
   heading and treats one no newer than the previous release as no entry, so
   the forward-ported entry never stands in for main's next release or blocks
   it.

What users see depends only on the version. A patch to a line with a newer
release above it, `v0.5.2` after `v0.6.0`, is a quiet release, as Only the
newest release moves describes: it is on the Releases page with its archives
and notes, but Latest, the Homebrew tap, `desktop-latest`, the site's download
links and the desktop app's updater all stay on the newest release, and no
desktop release is built for it. Someone staying on 0.5 takes the patch from
its release page, or builds the tag from source. A patch on a line that is
still the newest release — `maint/v0.6` while `main` holds only unreleased 0.7
work — is the newest release and publishes like any other.

The branch protection a line needs is a repository setting, set once by an
administrator, which no workflow can assert:

- Add `refs/heads/maint/v*` to the targets of the **Validate all PRs** ruleset,
  so a line branch gets what `main` gets: no deletion, no force push, a pull
  request for every change, and the required checks `Validate release label
  and changelog` and the `Verify on` matrix.
- That ruleset enforces its required checks when a matching branch is created,
  and a release commit never carries `Validate release label and changelog`,
  which runs on pull requests only. So pushing a new `maint/vX.Y` takes the
  ruleset's bypass, which only repository administrators have:
  `start-release-line.sh --push` is run by an administrator, or the branch is
  created from the GitHub interface by one. Turning on "Do not enforce on
  create" for its required checks would lift that for every branch it covers.
- The **Release Tags** ruleset on `refs/tags/v*` needs no change. It restricts
  deleting, updating and force-pushing `v*` tags, not creating them, so the cut
  workflows can push a line's new tag as they push `main`'s.

### When a release fails

A tag has to exist before a release can be published against it, so both
automated paths push one and then build. A run that dies after that leaves the
tag behind, and because versions only order forward, that number cannot be
released again while the tag stands.

Two things narrow this. Both cut paths refuse to tag a commit CI has not already
verified, which removes the likeliest cause: the dispatch path checks the tip of
`main`, and the merge path checks the pull request's reviewed head, the commit
that gated the merge. And `publish-release.sh` already unwinds its own work,
reverting the tap commit and deleting only a draft that run created.

What is left is the tag. Delete it and the version is free again:

```sh
./scripts/delete-release-tag.sh 0.5.0
```

It removes the tag on the remote first and then locally, and refuses outright if
the tag has a published release, because Homebrew resolves its download URLs
through the tag and deleting a live one breaks every install that followed it.
`--dry-run` reports what it would do, `--delete-draft` also clears a draft left
behind by the failed run, and `--force` overrides the published-release refusal.

Either repair is fine: delete the tag and cut the same version again, or move on
to the next version and delete the skipped tag so it stops standing in for a
release that never existed.

The one case worth knowing about is a release whose CHANGELOG entry was already
written. Once `v0.5.0` is tagged, the newest entry naming `v0.5.0` looks exactly
like the ordinary "the last release's entry, untouched" state, and a retry would
otherwise cut `v0.5.1` with generated notes and strand that entry describing a
release nobody can download. The cut checks whether the previous tag actually
published, so it stops and names both repairs instead:

```
the newest CHANGELOG entry describes v0.5.0, whose tag exists but published no release.
  Either delete that tag and cut v0.5.0 again:
      scripts/delete-release-tag.sh 0.5.0
  or retitle the entry to the version being cut now, v0.5.1.
```

This source repository intentionally does not track an installable
`Formula/workbook.rb` with placeholder checksums. The workflow renders the real
formula directly into the tap from the built artifacts.

### Release artifacts

`scripts/release.sh <version> <output-dir>` creates macOS and Linux archives for
Apple Silicon and Intel plus a sorted `checksums.txt` file. The four archives
match the platform blocks in the published Homebrew formula, which serves
`darwin` and `linux` on `arm64` and `amd64`. Each archive contains only
the `workbook` executable. The script cross-compiles with the requested version
and the current Git commit injected into `workbook version`; source builds
report `dev` and `unknown` instead. Release versions must use the exact
`MAJOR.MINOR.PATCH` form without leading zeroes, or `MAJOR.MINOR.PATCH-rcN` for
a pre-release.

The rendered formula declares no `version`. Homebrew derives one from the URL of
whichever platform block it selects, by matching
`github.com/.+/releases/download/v<version>/`, and a `version` that agrees with
what Homebrew already scans fails `brew audit` as redundant. Both the host and
the release-tag segment are part of that rule, so the download URLs are what
make the published version correct: served from another host, or without the
tag segment, Homebrew falls back to filename heuristics that read
`workbook_0.3.0_linux_amd64.tar.gz` as version `64`. Keep the version in the
release-tag path when changing where archives are published.


# Workbench

Workbook's desktop app. Point it at a folder, pick which repositories to
import, and get one window with every project's board in a sidebar.

Workbook is repository-native: each project's tasks live in that repository's
`refs/workbook/*`, and `workbook serve` binds one board to one checkout.
Workbench does not change that. It discovers repositories, bootstraps the ones
you choose, and runs a real board per project behind a single window.

It lives in this repository so the shell and the CLI it ships are one thing:
the app is built from the same checkout as the CLI it bundles, and there is no
pinned revision to keep in step.

## Running it

```
cd desktop
npm install
npm start
```

A development run drives the CLI staged under `build/` by `npm run stage` when
there is one, and otherwise whatever `workbook` is installed on the machine
(see "Finding the workbook binary" below). `npm run dev` also opens the
shell's developer tools.

## The sidebar

The sidebar collapses to a narrow rail, with the chevron in its header or Cmd+B
(see Keyboard shortcuts). The chord works from a board too, not only from the
shell. The choice is remembered across launches. The rail keeps every route it
had: the import glyph, and each project as its key with its status dot, with the
name, path and status on the tile's tooltip.

A project's key, in the sidebar, the rail, the menu and the Next view, is the
one it mints new tasks under now. A project can add keys and move the current
one (`workbook key current`, or the board's Keys section), so the app reads the
current key from each repository with `workbook key list --no-counts` rather
than keeping the key it was imported under: when a board starts, when a project
is opened, when the window comes back into focus, and after a board changes a
key. That read skips counting the project's tasks, and at most four
repositories are read at once. A repository that cannot be read keeps the last
key it showed.

On macOS and Windows the window has no separate title bar: its top row is the
sidebar's head, which holds the wordmark and the chevron level with the window
controls, and the showing board's own header. With no board showing, as on the
import and Next views, a band as tall as that row runs across the top of the
main column in the header's place, and the view's heading below it drags too.
Drag the window by any of them, from anywhere that is not a control or a
notice. On macOS the traffic lights sit at the left of
that row; on Windows the window controls sit at its right end, over the board's
header, which keeps its switches clear of them, or over the empty band when no
board shows. Linux keeps its native title bar.

With two or more projects imported, a Next entry sits above them. It shows what
each project would hand out next — the top of its Ready work, unblocked and not
already somebody else's, exactly as `workbook next` decides it — with one
number for how many per project. The list refreshes every five seconds while it
is showing, and a row opens that task on its board. It is the view the app
opens on when there is more than one project.

### Order and categories

Projects can be dragged into any order, and grouped under categories: named
groups, one level deep, that fold to hide their projects. The `+` beside
Projects adds a category at the bottom and opens its name for typing; a
double-click anywhere on its header (other than its buttons), or the pencil
that shows on hover, renames it, with Enter or clicking elsewhere in the
sidebar to save and Escape to cancel. Drag a project into a category, out of
it, or between categories, and drag a category by its header to move it among
the top-level rows; a project dropped on a folded category goes in at its end.
Removing a category asks once, then puts its projects back at the top level
where the category stood, so nothing is lost.

The sidebar's order is the one every numbered or listed thing follows: Cmd+1
to Cmd+9 and Previous/Next Project count down the sidebar, including projects
in a folded category, so folding never renumbers anything, and the Next view
lists projects in the same order. A drag asks the main process, which saves the
new order in `registry.json` and announces it; the sidebar and the menu redraw
from that answer together, so what is drawn and what the shortcuts count never
disagree. A registry from a build before categories opens with every project at
the top level in import order, a forgotten project leaves its category, and a
newly imported one lands at the bottom. In the rail a category is a thin divider
labeled with a fold chevron and its initials (its tooltip is Expand or Collapse
and the name); clicking the label (a target at least 24px square), or pressing
Enter or Space on it, folds and unfolds the category just as the sidebar's
chevron (also a 24px target, around the smaller glyph) does, so a folded
category's projects are reachable without expanding the sidebar. Nothing drags
in the rail, and renaming or removing a category waits for the expanded
sidebar.

### Removing a project

Every project row has a remove control, a `×` that shows on hover or keyboard
focus like a category's, at the row's right end. It asks once, in the row
("Remove project?", Yes or No), and a click anywhere else puts the question
away. From the keyboard the question takes the focus on No, Escape answers No,
and the focus goes back to the `×`; after a removal it moves to the
neighboring row. A removal that fails, of a project or a category, says so
under the list. Removing a project drops Workbench's entry for it and its place in the
sidebar or its category, stops its board server and closes its board, and
renumbers Cmd+1 to Cmd+9 and the menu's project items. **It never touches the
repository**: the checkout, its `refs/workbook/*` and its
`.workbook/config.json` stay exactly as they were, so importing the same
repository again brings the project back, at the bottom of the sidebar, as a
new entry, and the Import view offers it again without a Rescan. If the
removed project was showing, the one below it opens, or the
one above when it was last, or the Import view when none is left. A second
click, or a removal of a project already gone, does nothing.

A project whose repository is not where Workbench has it (deleted, moved, no
longer a Git repository, or on a drive that is not connected) is drawn with a
warning-colored dot and a muted, italic name, and its tooltip says where Workbench looked, as in
"Repository not found at /path". Selecting it shows that message in place of
the board, with **Look again** and **Remove from Workbench**, rather than a
board that fails to start; no board server is spawned for it. Workbench looks
with two cheap file checks (the folder, then a `.git` in it) when a board
starts, when a project is opened, when a board stops on its own and when the
window comes back into focus, with no background polling. A check that takes
longer than a few seconds, as on a network drive that has stopped answering,
counts as present rather than missing, and the board start goes on to report
whatever the real problem is. It never removes a
missing project by itself: a drive that is unmounted comes back, and the
project is unmarked the next time Workbench looks.

## Keyboard shortcuts

Every shortcut is an application-menu item, so it works from the shell and
from any board, and the menu bar shows the chord beside the action. Cmd is
Ctrl on Windows and Linux.

| Chord | Does |
| --- | --- |
| Cmd+1 … Cmd+9 | Open the first to ninth project in sidebar order |
| Cmd+Option+Up / Down | Previous / next project; from Next or Import, the last / first. On Windows and Linux this is Ctrl+Alt+Up/Down; some European layouts treat this as AltGr. |
| Cmd+0 | The Next view (with two or more projects) |
| Cmd+Shift+I on macOS, Ctrl+Shift+O elsewhere | Import repositories. Ctrl+Shift+I is the devtools chord on Windows and Linux, so Import steps aside there. |
| Cmd+B | Show or hide the sidebar |
| Cmd+Shift+D | Toggle dark mode; when the result matches the system, the app follows the system |
| Cmd+N | New task on the active board |
| Cmd+F | Search the active board |
| Cmd+, | The active project's configuration page, on a board you can administer |
| Cmd+[ / Cmd+] | Back / forward in the active board. Windows and Linux match these keys by physical position, so on a layout where `[` and `]` need AltGr the chord lands elsewhere or cannot be typed at all. |
| Cmd+R | Reload the active board |

## Checks

```
npm run check
```

`check-styles.js` verifies every class the renderer applies has a rule (a
modifier built from data in a template literal assigned to `className`, such
as `next-row__priority--${task.priority}`, is checked by its static part
ending in `--`, which a rule for any longer class that starts with it
satisfies; a template literal passed to `classList.add` is not seen at all,
so assign it through `className`),
`check-shell.js` verifies every source file parses, every export is defined,
the renderer references only element ids that exist, the channels each
preload invokes, sends and listens for are the channels the main process
handles and sends, and each preload `main.js` names actually loads — under
the sandbox its view has, so a sandboxed preload that requires anything but
`electron`, `events`, `timers` or `url`, or uses `__dirname`, fails here rather
than in the app. A view's preload has to be written as
`path.join(__dirname, '..', 'preload', '<name>.js')` for the check to read it,
and one written any other way fails it rather than going unchecked — and
`check-preload-inline.js` verifies the board preload's copy of
`runBoardCommand` is still the one in `src/preload/boardcommand.js`. They are
cheap and each catches a mistake this project has actually made.

That last one guards a deliberate duplicate. The board view keeps Electron's
renderer sandbox — it is the one view that renders text out of a repository —
and a sandboxed preload cannot require a file beside it, so `board.js` carries
its own copy of `runBoardCommand` between `// boardcommand:begin` and
`// boardcommand:end`. `boardcommand.js` stays the source of truth and the
tested one: edit it, then run `npm run sync:boardcommand` to copy it across.

That one command also runs the tests, which is why it is the only one listed:
CI runs `npm run check` and nothing else for the desktop app, so anything
outside it would never run. `npm test` on its own is Node's runner over `test/`
when you want the tests without the linters — it covers the main-process
modules that can be exercised without Electron: the registry's stored state and
the PATH install's copy, block writer, profile targets and Windows registry
edit. Every case runs against a temporary directory, so no test reads or writes
your real HOME, your profiles, or the app's userData, and nothing in the suite
launches Electron. A test that needs to know how the stylesheet treats an
element, such as whether the category toggle, in the rail and in the expanded
sidebar, is displayed, visible, takes the pointer, and asks for at least 24px
square, runs `styles.css` against `index.html` through
`test/support/cascade.js`: a small cascade, not a browser, that resolves
selectors, specificity, `!important`, inheritance and each `@media` condition on
and off, and throws on any selector or length it cannot evaluate rather than
treating it as no match. It reads declarations, not layout: a rule that clips,
scales or moves the toggle off screen is not seen, so that is checked by
measuring the running app.

## Building

```
npm run dist         # macOS arm64
npm run dist:mac     # macOS, arm64 + x64
npm run dist:linux   # Linux, x64 + arm64 (AppImage + deb)
npm run dist:win     # Windows, x64 + arm64 (NSIS)
```

Windows ships one installer per architecture, `Workbench-Setup-x64.exe` and
`Workbench-Setup-arm64.exe`, and no combined one: `buildUniversalInstaller` is
off, because a third installer carrying both would double the download for
everyone to spare one choice.

Each build:

1. **Staging** builds the Workbook CLI from this checkout with the repository's
   own `scripts/install.sh` rather than calling `go build` here, so the binary
   is stamped exactly as an official source install is: `-trimpath`, with
   version and commit from `git describe`. Requires Go and Git.

   There is one CLI per target, not one for all of them: `GOOS` and `GOARCH`
   reach `go build` through `install.sh`, so
   `GOOS=windows GOARCH=arm64 scripts/build-workbook.sh build/windows-arm64`
   stages that target's CLI beside the others, under `build/<goos>-<goarch>/`.
   The binary is named from `GOOS` — `workbook.exe` for Windows — and the
   banner that prints its version is skipped for a target that is not the host,
   which cannot be run to ask it.

   The Mac builds stage both architectures this way with `npm run stage:mac`,
   because they package both. `npm run stage` stages only the host's, under
   `build/`; that is the one a development run (`npm start`) uses.
2. **`electron-builder`** packages the app, and its `afterPack` hook puts the
   CLI matching that bundle's own platform and architecture into `Resources/`:
   from `build/<goos>-<goarch>/` when one was staged there, and otherwise from
   `build/`, the host-only stage. The hook does this rather than
   electron-builder's `extraResources`, which copies one named file into every
   bundle and so gave both architectures of a Mac build the host's binary.

   On macOS the hook then settles how the bundle is signed, after the copy,
   since the resources are part of what gets signed. electron-builder signs
   after the hook returns, and does so itself whenever it finds a Developer ID
   Application identity: the one the release workflow imports from `CSC_LINK`,
   or one in your login keychain. It signs every binary in the bundle, the
   bundled CLI included, with the hardened runtime and the entitlements in
   `assets/entitlements.mac.plist` and `assets/entitlements.mac.inherit.plist`,
   and when the `APPLE_*` credentials under Releasing are set it notarizes the
   app and staples the ticket before the DMG and ZIP are built. In that case
   the hook only writes a `SIGNED` marker into `Resources/`, which the app
   reads to know it can update in place.

   With no identity (none in the keychain, or
   `CSC_IDENTITY_AUTO_DISCOVERY=false`) electron-builder signs nothing, and the
   hook ad-hoc signs the bundle instead and writes no marker. That has to
   happen *during* packaging too: signing the leftover `.app` afterwards fixes
   nothing, because the DMG and ZIP were already built from the unsigned
   bundle, and macOS on Apple Silicon refuses to launch an arm64 bundle whose
   signature repackaging invalidated. The hook decides which case it is in the
   way electron-builder will, with electron-builder's own identity lookup.

   A certificate in `CSC_LINK` that yields no identity electron-builder will
   sign with (expired, revoked, or exported without its private key) stops the
   build instead: that is a release meant to be signed, not the degrade.

   `npm run dist:linux` and `npm run dist:win` expect to run on a host of that
   platform, which is how the release workflow runs them. Building one from a
   Mac needs its targets staged into `build/<goos>-<goarch>/` first: otherwise
   the Windows build stops on a missing `workbook.exe`, and the Linux one would
   take the host-only stage.

So installing the app installs a matching Workbook. There is no separate CLI
install step, and no dependency on what happens to be on the machine.

### Building against another revision

`scripts/build-workbook.sh` takes two overrides:

- `WORKBOOK_REPO=<path>` builds from that checkout exactly as it stands. The
  script never changes the checked-out revision of a working tree.
- `WORKBOOK_REF=<ref>` builds that ref instead of the working tree. With no
  `WORKBOOK_REPO`, this checkout is cloned into `build/workbook-src` and the ref
  is checked out there. This is how a release build names a tag.

The script also takes an output directory as its one argument, which is how
the repository's test suite keeps its builds out of the tree.

### Overridden dependencies

`package.json` carries npm `overrides` for three packages. `electron-builder`
26 and `electron-updater` 6 ask for each in a range that holds no release with
the fixes for its open security advisories, so npm cannot reach a fixed one
without being told to.

| Override | Asked for by | Why |
| --- | --- | --- |
| `tar` to `^8.2.1` | `app-builder-lib` (`^7.5.7`) and `node-gyp` (`^7.5.4`) | All but one of the fixes were released in 8.x only. |
| `minimatch@9` and `minimatch@10` to `^11.0.8` | `@electron/universal` and `app-builder-lib` | The fixes were released in 11.x only. |
| `semver@7` to `^7.8.6` | `electron-updater` and `app-builder-lib`, which both pin `~7.7.3` | The fix is in 7.8.6. `electron-updater` ships inside the app. |

A key with a version, such as `minimatch@9`, overrides only a request for that
major version. The `minimatch` 3 and 5 and the `semver` 5 and 6 that other
packages need are left alone.

`tar` 8 needs Node 22 or later, which is what CI and the release workflow run.

Remove an override once the package that asks for the old range asks for a
fixed one. `electron-builder` 27 and `electron-updater` 7 do for all three, and
both were still alpha releases in January 2027. The `tar` override has to stay
after that until `@electron/rebuild` takes `node-gyp` 13. After changing an
override, `npm audit` should report nothing, and a packaged build should still
start and find an update.

## Releasing

Desktop releases are cut from this repository under `desktop-vX.Y.Z` tags,
separately from the CLI's `vX.Y.Z` releases, and a rolling `desktop-latest`
release carries the newest stable release's installers at a fixed address,
which is the address the download links and the update checks below are pinned
to. A pre-release such as `desktop-v1.0.0-rc1` is published on its own release
page and leaves that address alone.

`.github/workflows/desktop-release.yml` does this. A pushed `desktop-v*` tag
builds on a macOS, a Linux and a Windows runner, because each installer can
only be made on its own platform; each build stages the newest CLI release
reachable from the released commit — the one just published when a CLI release
cascaded into this, and the last CLI release when the desktop tag was cut by
hand — for every architecture its bundles cover, and stamps the package's
version from the tag. The version checked in here stays `0.0.0`: the tag says
what shipped, so nothing has to be bumped in git.

Every newest CLI release cascades into a desktop one; a patch to an older line,
or a release behind a newer candidate, does not. A desktop-only release is cut
by pushing a `desktop-vX.Y.Z` tag on `main` yourself. CONTRIBUTING's
"Desktop releases" has both paths, and what the two releases each hold.

The macOS build signs and notarizes with five repository secrets, which the
workflow hands to electron-builder under the names it reads, on the macOS
runner only:

| Secret | What it is |
| --- | --- |
| `CSC_LINK` | The Developer ID Application certificate and its private key, as a base64-encoded `.p12`. |
| `CSC_KEY_PASSWORD` | The password that `.p12` was exported with. |
| `APPLE_ID` | The Apple Account of the developer team, for notarization. |
| `APPLE_APP_SPECIFIC_PASSWORD` | An app-specific password generated for that account. |
| `APPLE_TEAM_ID` | The team's ten-character ID. |

The cut workflows and `release.yml` pass all five down the cascade explicitly,
since a called workflow sees no secret its caller does not hand it. The
Package step also sets `CSC_FOR_PULL_REQUEST`: a release cut by merging a
release pull request reaches it with that pull request's event, which
electron-builder would otherwise take for an untrusted build and leave
unsigned. The job only ever builds a release tag, so signing there is safe.

None of the five is required: without them the Mac build is ad-hoc signed and
unnotarized, and installs its updates by DMG, as a local build does. That is a
degrade, not a failure, so a release whose Mac build log says `ad-hoc signing`
shipped without them. Half of them is a failure: `CSC_LINK` without `APPLE_ID`
stops the Package step, because the result would be signed but unnotarized,
and Gatekeeper would refuse it on every other Mac.

## Updating

Every release publishes on the `latest` channel, pre-release or not. JSON has
no comments, so the reason for `detectUpdateChannel: false` in `package.json`
lives here: electron-builder otherwise reads the channel out of the version, so
a `0.6.0-rc1` build would write `rc1-mac.yml` and no `latest-mac.yml` at all,
and would look for `rc1-mac.yml` when it checks for an update. The update check
reads whatever `desktop-latest` currently holds, which is the newest stable
release and its `latest-mac.yml`, so a candidate would find nothing there and
would never be offered the stable release that follows it.

A candidate is never what `desktop-latest` holds, so the site link and the
update check of every installed copy stay on the newest stable release. A
candidate that checks finds an older version there until its stable release
ships, and is offered nothing: the check only ever offers a version newer than
the one running.

**Windows and macOS releases** use electron-updater's native flow: download in
the background, install on restart. On macOS that is Squirrel.Mac installing
the release's ZIP over the running app, which it does only when both carry the
same Developer ID signature, and every release built with the signing secrets
does, whichever way it was cut. A release that shipped ad-hoc would strand
every signed install: its updater would download the release and offer a
restart, and the restart would do nothing. That is why the workflow refuses a
certificate it finds no usable identity in, or one without notarization
credentials, rather than shipping such a release.

**A Mac build without an identity does not.** One packaged locally with no
Developer ID, or by the workflow with the signing secrets missing, carries an
ad-hoc signature instead, and Squirrel.Mac silently refuses to install over a
bundle it cannot verify: `quitAndInstall` returns having done nothing, and the
user believes they upgraded. So such a build never calls it. It downloads the
DMG itself and opens it in Finder for a drag into Applications, which is what
the user did to install in the first place. The app tells the two kinds apart
by the `SIGNED` marker the packaging hook leaves in `Resources/` only for an
identity-signed build.

A local build signed with a Mac Developer certificate, or with another team's
Developer ID, gets the marker too and takes the in-place path, but it will not
update from this project's releases: they carry a different signature, and
Squirrel.Mac refuses them.

Checks run once on launch and log what they find. There is no update action in
the shell yet: when one returns it will live in the native application menu
rather than on the shell page. The menu also reaches a user who is looking at a
board rather than at the sidebar.

A release is signed with a Developer ID and notarized, so Gatekeeper opens it
like any other downloaded app. A local build without an identity is only
ad-hoc signed and unnotarized, and a copy of it moved to another Mac needs
opening once from the Finder context menu.

## Finding the workbook binary

An explicit override first, then **the build bundled in the app**, then a
build staged under `build/`, then `PATH`, then `~/.local/bin`, `~/go/bin`,
`/opt/homebrew/bin`, `/usr/local/bin`.

The bundled build wins because the app ships it: that makes an install
self-contained, and makes the app's behavior a property of the app rather than
of the host, which is what makes a bug report reproducible. A development run
(`npm start`) has no bundled copy, so it takes the staged build next: "stage,
then start" tests the shell against the CLI from this checkout, which is what
a change to both sides needs. The rest are fallbacks for a run with no stage.

This does mean a packaged app and your terminal can drive different builds if
your installed CLI is older. The version line in the sidebar names the build in
use on its tooltip: bundled or installed, and the path it was found at.

## Putting workbook on your PATH

On launch the app copies its bundled `workbook` into a directory it owns and
appends that directory to your PATH, so the CLI the app ships is also the CLI
you can type. The copy is kept current by content — size, then a sha256 of both
files, never the mtime, which travels with a download and says nothing — so an
app update replaces it and an unchanged launch writes nothing at all.

Where the copy lives:

| Platform | Directory |
| --- | --- |
| macOS | `~/Library/Application Support/Workbench/bin` |
| Windows | `%LOCALAPPDATA%\Workbench\bin`, or `~\AppData\Local\Workbench\bin` when `LOCALAPPDATA` is unset |
| Linux | `$XDG_DATA_HOME/workbench/bin`, or `~/.local/share/workbench/bin` |

On macOS and Linux the directory is added by a marked block written into every
one of `~/.bashrc`, `~/.zshrc` and `~/.profile` that exists — and into
`~/.profile`, created, if none of them does. The markers are the app's own, not
the ones `scripts/setup-dev-env.sh` writes, so a profile can carry both blocks
and neither will delete the other:

```sh
# >>> workbench app PATH >>>
case ":${PATH}:" in
	*':/Users/you/Library/Application Support/Workbench/bin:'*) ;;
	*) PATH="${PATH}:"'/Users/you/Library/Application Support/Workbench/bin' ;;
esac
export PATH
# <<< workbench app PATH <<<
```

The directory is in *single* quotes, and `${PATH}` alone is left expanding.
Double quotes would still run a `$(…)` or a backtick inside the directory name
the moment the profile was sourced; single quotes make it one literal word.

fish is not POSIX — `PATH="${PATH}:x"` is a syntax error there — so
`~/.config/fish/config.fish` gets the same thing in fish's own syntax:

```fish
# >>> workbench app PATH >>>
if not contains '/Users/you/Library/Application Support/Workbench/bin' $PATH
    set -gx PATH $PATH '/Users/you/Library/Application Support/Workbench/bin'
end
# <<< workbench app PATH <<<
```

That file is only written when fish is indicated — `~/.config/fish` already
exists, or `$SHELL` ends in `fish`. The app does not invent a fish
configuration for someone who does not use fish. On Windows there are no
profiles: the user PATH in `HKCU\Environment` is edited instead, with `reg add`
rather than `setx`, which truncates a PATH longer than 1024 characters.

A profile that is a symlink is followed, and the real file behind it is the one
edited. That is very often a dotfiles repository — `~/.zshrc` and
`~/.config/fish/config.fish` are symlinks into one on this project's own
machine — so the block can turn up as an uncommitted change in a repository
you track, rather than in your home directory. The startup log names the
resolved path for each file it wrote, so it says which file to go and look at.

**A shell already running does not see any of this.** On macOS and Linux, open
a new terminal once. **On Windows a new terminal is not enough:** `reg add`
changes the stored user PATH but cannot broadcast the `WM_SETTINGCHANGE` that
tells running processes to re-read it, so Explorer keeps handing every terminal
it launches the environment it cached — sign out and back in, or restart
Explorer. The app says which of the two you need, once — on the first launch
that puts the directory on your PATH without a single failure. A launch that
managed some of your profiles and not others stays quiet and logs what it could
not write, since a notice about PATH would be false for the shell it missed and
there is no second one to correct it.

The directory is *appended*, not prepended, which is the one difference from
`setup-dev-env.sh`. An existing `workbook` earlier on your PATH — a Homebrew
install, a `go install` build in `~/go/bin` — therefore keeps winning, and this
never silently takes over a CLI you manage yourself.

To undo it: delete the marked block from each profile it is in (on Windows,
remove the directory from your user PATH), and delete the directory. Nothing
else refers to it — but the next launch of a packaged app puts both back, since
undoing it by hand looks exactly like a machine that has never had it. To undo
it and keep it undone, set `WORKBENCH_SKIP_PATH_SETUP` as well.

A development run does nothing at all: `npm start` has no bundled binary under
`process.resourcesPath` to copy, so the install skips, and your own profiles are
left alone. `WORKBENCH_SKIP_PATH_SETUP=1` turns the whole thing off explicitly,
for a packaged app as well — but it is read from *the app's own* environment,
and a macOS app launched from the Finder or the Dock inherits nothing from your
shell rc: exporting it in `~/.zshrc` has no effect on the app you double-click.
Launch the app from a terminal that has it set, or set it for the login session
with `launchctl setenv WORKBENCH_SKIP_PATH_SETUP 1`.

Failures never block startup. A read-only `.zshrc` costs you that one profile,
not the binary copy and not the window: every step's failure is collected, the
rest still runs, and what went wrong is logged.

## How the boards run

Each imported project gets its own `workbook serve` child process, supervised
by `src/main/supervisor.js` and started when the app launches or the project
is imported — not when its board is first opened — so every project's
five-second synchronization loop runs for as long as the app does. Opening a
board gives the project its own `WebContentsView` loading that server's real
address. That is what keeps Workbook's same-origin guard
satisfied: the Host header names the address the listener bound, and the
Origin the board sees is its own. A proxy or an iframe would break one or
both, and the board's `frame-ancestors 'none'` rules the iframe out anyway.

Views are kept warm so switching back does not reload the board or lose an
open task form; memory grows with the number of boards opened in a session.
Board servers are recorded in `running-boards.json` and any left by a run that
ended without warning, a crash or a Force Quit, are stopped at the next start,
since no in-process handler can cover a SIGKILL.

The boards draw their own dark mode, and the choice is theirs. The Dark Mode
switch on any board sets the whole window: a small preload in each board view
reports the click to the main process, which repaints the shell and tells
every other board to align by clicking its own switch. The board's rule that
choosing the scheme your system already shows means "follow the system" is
kept, so that state is reachable the way it always was, and a board opened
later starts in the current mode. The shell has no appearance control of its
own.

## Importing

**Adopt, don't re-setup.** A repository that already carries a Workbook
identity is registered from that identity and `setup` is never run: its key
cannot be changed, and `setup` also rewrites the managed agent documentation
in the checkout, which adding a repository to a list should not do to a
checkout you configured yourself. Only a repository with no identity yet is
bootstrapped, with `--no-sync`, so importing never pushes anything.

**Project keys are collected up front.** A key is minted once and cannot be
changed afterwards without deleting `refs/workbook/project` and
`refs/workbook/config` and removing `.git/workbook` and `.workbook` by hand.
The wizard suggests one per repository, validates it against Workbook's own
`^[A-Z][A-Z0-9]{1,9}$`, and lets you edit it before anything is written.

## Platform support

| | Status |
| --- | --- |
| macOS (arm64, x64) | Builds. Signed with Developer ID and notarized in releases; ad-hoc when no identity is available. |
| Linux (x64, arm64) | Builds as AppImage and deb. |
| Windows (x64, arm64) | Builds one NSIS installer per architecture, and no combined one; unsigned until the publish workflow adds Azure Trusted Signing. |

## Known gaps

- The bundled binary is built at package time and does not update afterwards;
  a newer Workbook means a newer app.
- Building requires Go and this checkout. There is no fallback to downloading
  a released CLI.
- Projects can be removed from Workbench but not renamed from the UI.
- Workbook's CLI JSON envelope and HTTP routes are not versioned as a public
  contract, so a change to either can break this; living in the same
  repository is what keeps them in step.

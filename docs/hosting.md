# Hosting the board

This guide puts one Workbook board on the internet for a small team, behind a
sign-in page, so that each person's edits are recorded under their own email
address. It is written for somebody doing this for the first time. It uses:

- a Linux machine that keeps its disk across restarts;
- a [tasks-only folder](reference.md#tasks-only-folders) holding the project's
  tasks and none of its code;
- a GitHub deploy key with write access, so the board can publish, on a
  repository that holds the tasks and nothing else if you follow
  [Keep the tasks in their own repository](#keep-the-tasks-in-their-own-repository);
- `workbook serve` listening on this machine only;
- [Cloudflare Tunnel](https://developers.cloudflare.com/tunnel/), so nothing
  on the machine has to accept connections from the internet;
- [Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/access-controls/policies/)
  with one-time PIN sign-in: each person types their email address and gets a
  code by email.

Cloudflare's dashboard and plans change. Each step below names the Cloudflare
or GitHub page it follows, so you can check it against what you see. Read
[What to know before you invite anyone](#what-to-know-before-you-invite-anyone)
before you share the address.

## What you need

- A Linux machine with a disk that survives a restart, such as a small virtual
  machine with an ordinary persistent disk, and a shell on it with `sudo`.
- Git 2.29 or later on it. Ubuntu 24.04 ships Git 2.43.
- The project's repository on GitHub, already holding a Workbook project: any
  clone that has run `workbook setup` and `workbook sync` has published one.
- A domain on Cloudflare. Tunnel publishes an application under a domain you
  have [added to Cloudflare](https://developers.cloudflare.com/fundamentals/manage-domains/add-site/).
- A Cloudflare Zero Trust organization. Check the current plan limits, including
  how many people the Free plan admits
  ([plans](https://www.cloudflare.com/plans/zero-trust-services/)). A person
  takes a seat the first time they sign in, and once every seat is taken,
  anybody new who signs in is blocked
  ([seat management](https://developers.cloudflare.com/cloudflare-one/team-and-resources/users/seat-management/)).

The examples use `tasks.example.com` for the board's address,
`OWNER/REPO` for the repository that holds the tasks, and `board@example.com`
for the server's own address. Replace each with yours. If the project keeps its
tasks in their own repository, `OWNER/REPO` is that one, never the code's.

## Keep the tasks in their own repository

A deploy key with write access opens its whole repository, not only Workbook's
refs (see [The server's key opens the whole repository](#the-servers-key-opens-the-whole-repository)).
If the tasks live in the code's repository, the board's key can push to the
code. Moving them to a repository of their own first leaves the key nothing
else to open. It is optional, and done once, from a clone of the code, by
somebody who can push to both repositories:

1. Create an empty private repository on GitHub, such as `OWNER/REPO-tasks`.
2. Once every teammate runs a Workbook version with this command, in the
   clone of the code:

   ```sh
   workbook config set tasks-remote tasks --url git@github.com:OWNER/REPO-tasks.git
   workbook move-tasks
   git add .workbook/config.json
   git commit -m "Keep tasks in their own repository"
   git push
   ```

3. Everyone else pulls that commit and runs `workbook setup`, which adds the
   `tasks` remote to their clone. Until they do, their task commands refuse and
   say so; nothing is lost.

`move-tasks` copies every task, marks the code repository as the place the
tasks moved away from, and checks that the new repository holds every task and
relic of this project's the old one did. If it stops partway, run it again; a move back stopped partway
leaves both repositories refusing every publication until it is run again,
from any clone. The old repository keeps its copy. To remove that copy, once
the last `move-tasks` below has run, give that run `--clean-up` or run
`workbook reset --remote origin`; only the marker saying where the tasks went
stays, and, with `--clean-up`, any other project's task and relic refs (see [Cleaning up after a move](reference.md#cleaning-up-after-a-move)). Commit and push the setting
after `move-tasks` finishes, as above; committing it first is safe too, since
a teammate who pulls it before the move ran is refused and publishes nothing
until the move has run. Tell the team before you move, and run `workbook move-tasks` once more
after everyone has pulled: an edit somebody published in the moment of the
move waits on the old repository until then. If such an edit conflicts with
what happened to its task at the new repository, the command reports it to
whoever runs it, in the clone they run it from, by task title and ID, and keeps
its text in that clone; nobody else is told. The tasks can be moved back the
same way, later, to the code repository (`workbook config unset tasks-remote`,
then `workbook move-tasks`) or to any repository they left. The full
procedure, what it guarantees and what it does not, is in
[A tasks remote other than origin](reference.md#a-tasks-remote-other-than-origin).

The tasks repository must be a repository of its own, never a mirror: not one
GitHub or another host keeps updated from the code repository, and not one a
job pushes the code to with `git push --mirror`. Each update would delete or
overwrite the tasks' refs, because the code repository does not have them.
`move-tasks` refuses a repository holding branches unless given
`--allow-branches`, and a mirror holds branches; do not pass the flag for one.

If a board already serves a tasks-only folder set up from the code's address,
its saves are refused once the move is made: each is kept in the folder and
answered with a warning that the tasks moved. Repoint the folder, as
[Updating and retiring](#updating-and-retiring) shows; its refusal names the
command.

A teammate without access to the tasks repository can still clone and push the
code. Their `workbook setup` says which repository it could not read and that
reading the tasks needs read access to it and changing them push access.
Workbook's optional pre-push hook, which publishes tasks on every code push,
says the tasks were not published and lets the code push through.

## 1. Install Workbook

The board needs a Workbook release whose `workbook serve --help` lists
`--public-url` and `--actor-header`, and whose `workbook setup --help` lists
`--tasks-only`. v0.7.0 is the first release that has them.

Install it in `/usr/local/bin`, where the service below runs it from and where
`sudo` finds it. Both ways below need Git, SSH and curl; on Ubuntu or Debian:

```sh
sudo apt-get install -y git openssh-client curl ca-certificates
```

From a release:

```sh
version=X.Y.Z          # the release, without its leading v
arch=$(dpkg --print-architecture)   # amd64 or arm64
cd "$(mktemp -d)"
curl -fsSLO "https://github.com/dgoings/workbook/releases/download/v${version}/workbook_${version}_linux_${arch}.tar.gz"
curl -fsSLO "https://github.com/dgoings/workbook/releases/download/v${version}/checksums.txt"
sha256sum --check --ignore-missing checksums.txt
tar -xzf "workbook_${version}_linux_${arch}.tar.gz" workbook
sudo install -m 0755 workbook /usr/local/bin/workbook
```

`sha256sum` must print `OK` for the archive before you go on.

From source, with Go 1.26 or later from [go.dev/dl](https://go.dev/dl/)
(Ubuntu 24.04's own `golang` package is older):

```sh
git clone https://github.com/dgoings/workbook.git
cd workbook
./scripts/install.sh "$PWD/bin"
sudo install -m 0755 bin/workbook /usr/local/bin/workbook
```

`scripts/install.sh` builds into the folder it is given; it prints an
`export PATH=…` line when that folder is not on your `PATH`, which you can
ignore here. Build as yourself and copy the result, rather than running the
script with `sudo`, because `sudo` usually does not find Go.

## 2. A user and a folder for the board

Run the board as its own system user, so its key and its folder belong to
nothing else:

```sh
sudo useradd --system --create-home --home-dir /var/lib/workbook --shell /usr/sbin/nologin workbook
sudo -u workbook workbook version
```

The second command must print the version you installed. If it says the
command was not found, `workbook` is not in `/usr/local/bin`.

## 3. A deploy key with write access

The board publishes every change to the repository, so it needs a key that can
push. A [deploy key](https://docs.github.com/en/authentication/connecting-to-github-with-ssh/managing-deploy-keys#deploy-keys)
is an SSH key attached to one repository rather than to a person.

Make the key on the server, with no passphrase so the service can use it
unattended:

```sh
sudo -u workbook mkdir -p -m 700 /var/lib/workbook/.ssh
sudo -u workbook ssh-keygen -t ed25519 -N "" -C "workbook board" \
  -f /var/lib/workbook/.ssh/board_deploy_key
sudo cat /var/lib/workbook/.ssh/board_deploy_key.pub
```

On GitHub, open the repository that holds the tasks, then its **Settings**,
then **Deploy keys**, then **Add deploy key**. Give it a title, paste the public key, select **Allow
write access**, and select **Add key**.

Tell SSH to use that key for GitHub, and record GitHub's host key:

```sh
sudo -u workbook tee /var/lib/workbook/.ssh/config >/dev/null <<'EOF'
Host github.com
  IdentityFile /var/lib/workbook/.ssh/board_deploy_key
  IdentitiesOnly yes
EOF
sudo -u workbook ssh -T git@github.com
```

The first connection asks whether to trust GitHub's host key. Answer yes only
if the fingerprint it shows is one of
[GitHub's published fingerprints](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/githubs-ssh-key-fingerprints).

Read [The server's key opens the whole repository](#the-servers-key-opens-the-whole-repository)
before you go on.

## 4. The tasks-only folder

```sh
sudo -u workbook -H sh -c '
  mkdir /var/lib/workbook/board && cd /var/lib/workbook/board &&
  workbook setup --tasks-only git@github.com:OWNER/REPO.git &&
  git config user.email board@example.com
'
```

The address is the repository that holds the tasks: the tasks repository if
you followed [Keep the tasks in their own repository](#keep-the-tasks-in-their-own-repository),
otherwise the code's. A tasks-only folder set up from the code's address is
refused after the move, and the refusal names the one command that points it at
the new address; see [Updating and retiring](#updating-and-retiring).

The folder holds the project's Workbook refs and none of its code. The
`user.email` is the server's own name. With the setup below, people's edits
are recorded under their own names, not this one, but `workbook serve` still
needs a name of its own to start.

## 5. Run the board as a service

Write `/etc/systemd/system/workbook-board.service`:

```ini
[Unit]
Description=Workbook board
After=network-online.target
Wants=network-online.target

[Service]
User=workbook
WorkingDirectory=/var/lib/workbook/board
Environment=WORKBOOK_SERVE_PUBLIC_URL=https://tasks.example.com
Environment=WORKBOOK_SERVE_ACTOR_HEADER=Cf-Access-Authenticated-User-Email
ExecStart=/usr/local/bin/workbook serve --addr 127.0.0.1:7331
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

`ExecStart` names `/usr/local/bin/workbook`, where step 1 installed it.
Then:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now workbook-board
sudo journalctl -u workbook-board -n 20
```

The log should show:

```text
Workbook board: http://127.0.0.1:7331
Public address: https://tasks.example.com
Each request's person: the Cf-Access-Authenticated-User-Email header
Workbook sync watcher: 5s interval, socket /tmp/workbook-…/wb-….sock
```

The last line is the board's background sync starting.

`--addr 127.0.0.1:7331` is what keeps the board unreachable from anywhere but
this machine. Do not change it to `0.0.0.0`. See
[The board trusts the name header](#the-board-trusts-the-name-header).

The board is already refusing every request that does not carry the header,
except its health check:

```sh
curl -s http://127.0.0.1:7331/healthz   # answers
curl -s http://127.0.0.1:7331/api/tasks # refused with 401
```

## 6. An Access application with one-time PIN sign-in

Create the sign-in before the tunnel's route, so the board is never on the
internet without it. Cloudflare's guide says the same: a published application
with no Access application in front of it is available to anyone
([self-hosted applications](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/)).

Turn on one-time PIN sign-in. New Zero Trust organizations no longer add it on
their own ([one-time PIN login](https://developers.cloudflare.com/cloudflare-one/integrations/identity-providers/one-time-pin/)):

1. In the Cloudflare dashboard, go to **Zero Trust** > **Integrations** >
   **Identity providers**.
2. Under **Your identity providers**, select **Add new identity provider**.
3. Select **One-time PIN**.

Then create the application
([self-hosted applications](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/)):

1. Go to **Zero Trust** > **Access controls** > **Applications**, and select
   **Create new application**.
2. Select **Self-hosted and private**, then **Add public hostname**, and enter
   `tasks.example.com`.
3. Under **Access policies**, create a policy with the action **Allow**. Put
   each teammate's email address in an **Include** rule with the selector
   **Emails**, and add a **Require** rule with the selector **Login methods**
   set to **One-time PIN**. Include rules are joined by OR, so a login method
   placed in Include would let in anybody who signs in that way
   ([common policies](https://developers.cloudflare.com/cloudflare-one/access-controls/policies/common-policies/)).
4. Under the authentication settings, select **One-time PIN** as the identity
   provider.
5. Choose a **Session Duration**, and select **Create**.

Every Access application denies by default: only somebody an Allow policy
names gets a code. A blocked address is told a code was sent and gets none
([one-time PIN login](https://developers.cloudflare.com/cloudflare-one/integrations/identity-providers/one-time-pin/)).
A code expires ten minutes after it is requested.

Copy the application's **Application Audience (AUD) Tag**: edit the
application and find it under **Additional settings**
([get your AUD tag](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/#get-your-aud-tag)).
You need it in the next step, with your team name.

## 7. A Cloudflare Tunnel

Create a remotely managed tunnel and install `cloudflared` as a service
([create a tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/get-started/create-remote-tunnel/)):

1. In the Cloudflare dashboard, go to **Networking** > **Tunnels**, and select
   **Create a tunnel**.
2. Name it, such as `workbook-board`, and select **Create Tunnel**.
3. Choose your server's operating system, copy the installation command the
   dashboard shows, and run it on the server. It installs `cloudflared` and
   runs it as a system service with the tunnel's token (`sudo cloudflared
   service install <token>`).
4. Wait for the tunnel to connect, and select **Continue**.

Publish the board through it:

1. On the tunnel's **Routes** tab, select **Add route**, then **Published
   application**.
2. Enter the subdomain `tasks` and choose your domain.
3. For **Service URL**, enter `http://127.0.0.1:7331`. Use the address rather
   than `localhost`, which can resolve to the IPv6 loopback the board does not
   listen on.
4. Expand **Additional application settings**, find **Access**, and turn on
   **Protect with Access**. Enter your team name and the AUD tag you copied.
   `cloudflared` then checks the signed token Access attaches to every request
   and refuses a request without a valid one before it reaches the board
   ([origin parameters: access](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/#access)).
5. Select **Add route**.

Open `https://tasks.example.com`. You should see Cloudflare's sign-in page,
then, after the code, the board. Make a change, and its history names you:

```sh
workbook show <task-id> --history
```

## 8. Check what the example promises

Run these before you invite anyone.

From another machine, the board's port does not answer:

```sh
curl -m 5 http://<server-address>:7331/healthz   # must fail to connect
```

On the server, the board listens on the loopback address only:

```sh
sudo ss -ltnp | grep 7331   # shows 127.0.0.1:7331 and nothing else
```

Signed in, you cannot name somebody else. Copy the `CF_Authorization` cookie
from your browser's developer tools after signing in, and send the header
yourself:

```sh
curl -s https://tasks.example.com/api/tasks \
  --cookie "CF_Authorization=<your cookie>" \
  -H "Cf-Access-Authenticated-User-Email: someone-else@example.com" | head -c 300
```

The board must either refuse it with `400` because the header arrived twice,
or answer as you. Then create a task the same way, with
`-X POST -H "Content-Type: application/json" -H "Origin: https://tasks.example.com" --data '{"title":"Header check"}'`,
and check that its history names you and not `someone-else@example.com`.
Delete the task afterwards. If it names somebody else, Access passed your
header through: do not use the board this way, and stop the service until you
know why. Cloudflare's documentation does not say what Access does with an
email header a visitor sends, which is why this check is here.

## On a phone

Open `https://tasks.example.com` in the phone's browser and sign in as on any
other machine; the board lays itself out for the screen (see
[On a phone](reference.md#on-a-phone)). Adding it to the home screen gives a
shortcut with the Workbench icon and the project's name. The board's manifest
asks for it to open in an ordinary browser tab. In Chrome on Android choose
"Create shortcut" rather than "Install app": the shortcut opens in a Chrome
tab, using the sign-in Chrome already has, and when that sign-in expires it
shows the Access sign-in page like any other visit.

On an iPhone or iPad from iOS and iPadOS 26 the phone decides instead: a site
added to the Home Screen opens as a web app of its own, whatever its manifest
says, unless "Open as Web App" is switched off in the Add to Home Screen sheet,
where it starts on. A web app has its own window and keeps its own cookies,
starting from the ones Safari had when it was added, so once its Access
sign-in expires it has to sign in again inside the web app, and signing in in
Safari does not help it. Tell readers to switch "Open as Web App" off when they
add the board; the shortcut then opens it in the browser, signed in as the
browser is. None of this has been tried on a real phone.

The page asks for the manifest that names the shortcut with the browser's
cookies, so the manifest reaches the board through Access the way the page
does. Without the sign-in, Access would answer that request with its sign-in
page and the browser would have no manifest. That much is checked in Chrome,
behind a proxy that refuses any request without its cookie: the manifest and
both icons arrived signed in. It has not been checked on a real phone, where
the home screen may fetch the icon itself. If a shortcut shows a letter or a
screenshot instead of the icon, the phone asked for the icon without the
sign-in, and the shortcut still opens the board.

## What to know before you invite anyone

### The server's key opens the whole repository

GitHub says a deploy key with write access can do what an organization member
with admin access, or a collaborator on a personal repository, can do
([deploy keys](https://docs.github.com/en/authentication/connecting-to-github-with-ssh/managing-deploy-keys#deploy-keys)).
It is not limited to Workbook's refs. Whoever reads
`/var/lib/workbook/.ssh/board_deploy_key` can push to every branch and tag of
that repository, from anywhere, until the key is removed. The key has no
passphrase and no expiry date. Keep the machine's other users and services away
from that folder, and remove the key on GitHub the day the board is retired.

The exposure comes from the tasks living in the same repository as the code.
[Keeping them in a repository of their own](#keep-the-tasks-in-their-own-repository),
which holds tasks and nothing else, leaves the key nothing else to open. GitHub
attaches a deploy key to one repository and refuses to add the same key to a
second ([Key already in use](https://docs.github.com/en/authentication/troubleshooting-ssh/error-key-already-in-use)).
To confirm from the server what the key opens:

```sh
sudo -u workbook ssh -T git@github.com
sudo -u workbook git ls-remote git@github.com:OWNER/REPO-tasks.git refs/workbook/project
sudo -u workbook git ls-remote git@github.com:OWNER/REPO.git
```

The first greets the key by the repository it is attached to, `Hi
OWNER/REPO-tasks!`, rather than by a person's name. The second prints one line.
The third, the code's repository, must fail with `Repository not found` or
`Permission denied`; if it lists the code's branches, the key opens the code
too. The key still opens everything in the tasks repository, so anything else
kept there is as exposed as the tasks.

### The board trusts the name header

The board takes each person's name from the `Cf-Access-Authenticated-User-Email`
header and does not check that the request came through Access. Cloudflare's
own guidance is to validate the signed `Cf-Access-Jwt-Assertion` token rather
than trust an unverified email header
([identity-gated edge](https://developers.cloudflare.com/reference-architecture/design-guides/identity-gated-edge/)).
This version does not. Anybody who can reach the board's port without going
through Access can send the header and act as anyone.

The example closes that two ways. The board listens on `127.0.0.1`, so only
programs on the server can reach it, and `cloudflared` runs on the same
machine. **Protect with Access** makes `cloudflared` itself refuse a request
without a valid Access token. Step 8 shows how to check both. It follows that
everybody with a shell on the server can act as anyone on the board.
`workbook serve` prints a warning when the header is on and it listens beyond
the machine.

### A proxy name must equal `user.email` exactly

The board records the name exactly as Access sends it, case included. A person
who also works from their own clone is the same person to Workbook only if
their `user.email` there is the address they sign in with, in the same case:
`Sam@example.com` and `sam@example.com` are two people. A comment they wrote in
one place is not theirs to edit in the other, and an assignment held under one
is not withdrawn by the other. Ask everybody to sign in with the address their
`git config user.email` prints.

### A save and its publication are a moment apart

When the board answers a save, the change is written on the server's disk. It
reaches GitHub a moment later, normally within a few seconds, when the board's
background sync publishes it. Until then it exists only on the server. A
machine that loses its disk in that moment loses that change, and nobody else
has it.

That is why this guide asks for a machine that keeps its disk. A host that
wipes the disk on every restart or deploy, such as a container with no
persistent volume, loses every change not yet published each time it restarts,
and starts the next time from whatever GitHub holds. Use a virtual machine with
an ordinary disk, or give the container a persistent volume for
`/var/lib/workbook`.

### A removed or edited comment's text stays in the history

Removing a comment hides it from the thread, and editing one shows the new
text, but the task's history keeps every earlier version. Anybody who can open
the board can read it, and so can anybody with a clone. Nothing on the board
erases text once it was saved.

### The server's log holds what answers leave out

Because the board is started with a public address, it keeps Git's output, the
server's folder and the remote's address out of what it answers. A person
whose change hit a server problem sees a short sentence and a reference such
as `3f9a02c41b7e`, and the server's log has the whole message under it:

```sh
sudo journalctl -u workbook-board | grep 3f9a02c41b7e
```

The log also has a line for each failure of the board's background sync, the
round every few seconds that fetches and publishes. It prints Git's own
message once when a failure starts, again only when the message changes, and
once when a round succeeds again:

```text
workbook: background sync failed: git push failed: … fatal: Could not read from remote repository.
workbook: background sync is working again
```

So a board that has stopped publishing says so once, not every few seconds,
and a single line after it says it recovered. Before it prints, Workbook
removes the user name and password from the remote's address, and from every
address Git is configured to rewrite it to, as
[the reference](reference.md#what-anyone-who-can-open-the-board-can-do-and-see)
details. It does not remove a token placed in an address's path or query
string, such as `https://git.example/repo.git?access_token=<token>`, or
anything a credential helper, a hook or the remote itself prints; such a token
is written to the log as it is. Give the server its credential by an SSH key
or a credential helper, as this guide does, and the line holds none.

A push GitHub refuses, such as one a branch rule or a server hook turns down,
is a failure too. Its line names up to three refused tasks with Git's own
short reason for each, and counts the rest:

```text
workbook: background sync failed: 1 task ref(s) were rejected by origin: WB-01K… [remote rejected] (hook declined)
```

Git's reason is its summary. Whatever the hook itself printed is not in the
line. Two more kinds of line belong
here: `workbook: conflict on <task>: …` when the sync sets an edit aside (see
[Edits the board's sync sets aside](#edits-the-boards-sync-sets-aside)), and
`workbook serve: <person> dismissed the set-aside edits of <task> held at <ref>
(commit <commit>)` when somebody dismisses one.

Whoever can read that log can read those details: on most systems, root and
members of the `adm` or `systemd-journal` groups.

### Edits the board's sync sets aside

Sometimes a change saved on the board and a change on its way to GitHub from
somebody's clone cannot both stand: the same description rewritten two ways,
an edit to a task the other side deleted, or a dependency that would close a
loop with one the other side added. Whichever reaches GitHub first wins. When
the clone's wins, the board's background sync keeps it, and sets aside the
board's edit, and every later edit to the same task saved on the board before
the sync ran, rather than apply them over it. Nothing is lost at that moment:
the set-aside edits are kept in the server's folder.

Everybody who opens the board sees them, and goes on seeing them after the
service restarts:

- The task's card says **1 edit set aside**, or how many.
- The task's page shows a notice above the form: who made each set-aside edit
  and when, which field it changed, and the text it would have saved, with a
  **Copy text** button beside a description, a merged one included, or a
  comment.

To deal with one, either:

- copy back what should be kept and save it. Once the task carries what an
  edit would have done, the board stops showing that edit; or
- select **Dismiss this edit** (or **Dismiss these edits**) once nobody needs
  them. Anybody signed in can dismiss, and the log records who did.

The board stops showing an edit by itself only in these cases:

- Any change other than a new comment stops showing once the task holds what
  it would have done: the same description, the same label added, the same
  person assigned. It also stays settled when the task held that after the
  edit was set aside and somebody changed it again since — but only when the
  board can tell where the task stood when the edit was set aside, which it
  can when an earlier edit of the same sync went through. When it cannot tell,
  the edit shows again once the value changes. A value the task held only
  before the edit was set aside never counts.
- A comment stops showing once the same person posts the same text again. The
  same text from anybody else does not count. On a task that has been compacted
  since, a set-aside comment stays until someone dismisses it.
- An edit that went through after all, such as one the sync replayed in a later
  round, stops showing.

Nothing else settles an edit, however close the task's text comes to it.
Dismiss is the way to clear everything else, such as an edit somebody decided
against, or one that shows again after it was dealt with.

Set-aside edits are never dropped by themselves. The server keeps a copy each
time its sync rearranges a task's history, including the many times nothing
was set aside; it removes those settled copies itself, keeping the three
newest per task, but it never removes a copy that holds an edit the board
shows. When another clone compacts the task and the board adopts that
compaction, the board keeps every copy that still holds such an edit. Only
Dismiss removes one, and a person running `workbook compact` or `workbook
compact --adopt <task> --discard-local` by hand in the server's own folder,
which drops all of a task's copies after saving them to the backup bundle that
command writes, unless told `--no-backup`.

A copy the board cannot read, such as one whose objects are missing, is
skipped: the board shows everything else, and the log gets one line naming it
and saying why, the first time the board meets it:

```text
workbook serve: skipped parked ref refs/workbook/reconciled/WB-01K…/0 (commit …) of WB-01K…, which cannot be shown as set-aside edits: its commit … is not in this clone
```

The command line has no way to list or dismiss set-aside edits; a person
working from their own clone is told of a conflict once, when their own sync
meets it.

### Do not name a service account with an ordinary word

Workbook removes credentials from Git's messages before showing them. When a
remote's address carries a user name and no password, as in
`https://<user>@host/OWNER/REPO.git`, a user name of eight characters or more
is removed wherever it appears in Git's output, because such a user name is
often the token itself. A user name like `taskboard` would therefore be
blanked from every message that mentions the word. This guide's SSH address,
`git@github.com:OWNER/REPO.git`, carries no such user name. If you use an
address that does, give it a name that never appears as an ordinary word.

### Invisible characters are drawn as the board's docs describe

A title or a file name can carry characters that draw as nothing, or that
reverse the text after them. The board draws direction overrides and isolates,
control characters and the Hangul fillers U+3164 and U+115F as spaces, and in
file names it draws every blank-looking filler as one space, as
[the reference](reference.md#local-web-board) describes. It leaves three
direction marks in place (U+200E, U+200F and U+061C), because Hebrew and
Arabic writers rely on them; marks placed between digits can still make
`10.99` read `99.10`. Read an amount or a date that matters with
`workbook show`, which prints the marks as spaces.

### The board has no per-person limit

Nothing in the board counts what one signed-in person sends: how many tasks,
comments or attachments, or how fast. One person, or one script with their
session, can fill the server's disk and the repository, and can stall the
board for everyone, by flooding it with requests or by holding many slow
connections open. These are the limits the board itself has, each per request
or per task, never per person:

- A request's headers must arrive within 10 seconds, the whole request within
  30 seconds, and an idle connection is closed after 2 minutes. There is no
  limit on how long an answer may take to send, because a save may wait on a
  push to GitHub.
- A request body may be 1 MiB, except an attachment upload, which may be about
  1.4 MiB because the file travels base64-encoded.
- One attached file may be 1 MiB, a task's live attached files 10 MiB together,
  and a task 50 attachments, 500 comments of up to 16 KiB each, and a
  description of up to 64 KiB.

These are the limits Cloudflare applies on the Free plan, which are all there
is in front of the board:

- An upload may be 100 MB
  ([upload limits](https://developers.cloudflare.com/cache/concepts/default-cache-behavior/#upload-limits)).
  The board's own ceilings are far below that, so this never decides anything.
- Cloudflare waits 125 seconds for the board to answer before it answers `524`
  ([connection limits](https://developers.cloudflare.com/fundamentals/reference/connection-limits/)).
- A Free plan zone can have one rate limiting rule. It counts requests by IP
  address only, over 10 seconds, and blocks for 10 seconds
  ([rate limiting rules](https://developers.cloudflare.com/waf/rate-limiting-rules/#availability)).
  Counting by a header or a cookie, which is what would count per person,
  needs an Enterprise plan.

So on the Free plan you can limit an address, not a person. If you add that
one rule, match only the writes, such as requests whose path starts with
`/api/` and whose method is not `GET`, and set a threshold well above what a
person clicking produces. The board's page polls once a second, so a rule that
counts reads will block people for doing nothing. People behind one office's
network share an address and share the limit, and one person on several
networks gets the limit several times. When the board's page is refused with
`429` and a `Retry-After` header, it waits as long as the header says before
trying again. Beyond that, the remedy for somebody abusing the board is to
remove them from the Access policy and, if they filled the repository, to
compact or restore it by hand.

### Everyone signed in can do everything

The board has no roles. Everybody the Access policy lets in can, among other
things:

- delete any task, and restore it;
- remove anybody's comment and anybody's attachment (only a comment's author
  can edit it);
- assign anybody to any task;
- add, rename, reorder and remove statuses and priorities, rename and recolor
  the board, and add project keys or change which one new tasks are numbered
  under (a key cannot be renamed);
- dismiss edits the sync set aside, which deletes the server's copy of them;
- flip the board's **Push** switch, which decides for everybody whether a save
  waits for its push to GitHub or leaves it to the background sync, until the
  service restarts.

The changes to tasks and to the board's configuration are recorded in the
repository, under the name of whoever made them. A dismissal is not: it
deletes the server's copy and leaves a line in the server's log naming who did
it, and nothing in the repository. The **Push** switch records nothing at all. The
[reference](reference.md#what-anyone-who-can-open-the-board-can-do-and-see)
lists all of it. Let in only people you would trust with all of it.

### Running the command line beside the board

The board already synchronizes the folder every few seconds, so there is no
need to run `workbook sync` in it. Running commands there anyway is safe but
can be refused while the board is in the middle of its own sync. In a test of
80 rounds, each running a board edit, a command-line edit and a `workbook sync`
in the server's folder at once, plus an edit and sync from another clone, 10 of
the 320 were refused and nothing was lost: every one of the 238 accepted
changes reached the remote, and the refused ones wrote nothing. The refusals
were:

- `workbook sync`: `canonical task refs changed during fetch` (exit `6`). Git's
  own message beneath it reads `cannot lock ref … reference already exists`,
  because the board fetched the same task first.
- `workbook sync`: `1 task ref(s) were rejected by origin: <task> [rejected]
  (fetch first)` (exit `1`), because the board published first. The next sync replays the change.
- `workbook create`: `cannot refresh projection cache after a concurrent
  update` (exit `1`). Nothing was recorded.

Run the command again. Prefer the board, or your own clone, for edits.

## A bare repository you host yourself

This section is for a team whose tasks live in a bare Git repository it runs
itself: on a server reached over SSH, on a shared disk, or behind
`git daemon`. GitHub and other hosting services run their own maintenance and
none of this applies to them.

### What to configure

Check the Git version on the server, the one that receives pushes
(`git --version` as the user that owns the repository).

- **Git 2.54.0 or 2.54.1: upgrade to 2.55.0 or later.** If you cannot, turn off
  background maintenance in the repository:

  ```sh
  git -C /srv/git/tasks.git config maintenance.autoDetach false
  git -C /srv/git/tasks.git config gc.autoDetach false
  ```

  Each push then waits while the automatic maintenance it starts finishes,
  instead of leaving it running in the background.
- **Any version:** do not set `gc.pruneExpire` to `now`, and do not run
  `git gc --prune=now`, `git prune` or `git prune --expire=now` on the
  repository while anybody can push to it. Leave automatic maintenance on
  otherwise.
- **Optional, any version:** `git -C /srv/git/tasks.git config
  receive.unpackLimit 1` stores every push as a pack instead of loose objects.
  Git keeps a pack it is receiving with a `.keep` file until the push has moved
  its refs, so this protects a push from a prune with no grace period. It costs
  one small pack per push, which the next automatic maintenance folds together.

### A self-hosted origin keeps its refs loose

A bare repository you host yourself, such as one on a server reached over
SSH, keeps each ref a push creates or moves as a file of its own until a
`git gc` runs there, by hand or automatically after a push once enough loose
objects have collected, or until somebody runs `git pack-refs --all` there.
Every push makes that repository list every ref it holds, so with many
relics, each one a ref, every push from the board and from every clone
takes longer while those refs are loose. Workbook packs its relic refs in
the checkouts it runs in (see [Relic refs](architecture.md#relic-refs)), and
lets Git's automatic maintenance pack a checkout's objects (see
[Git's automatic maintenance](reference.md#gits-automatic-maintenance)), but
never touches a remote's. Run, now and then, in the bare repository:

```sh
git pack-refs --all
```

### Why: a task ref on a missing commit

Two ways for Git on the server to delete a commit a task ref still names are
known. Workbook cannot cause it on its own: Git refuses a push whose ref would
name an object the repository lacks.

**Git 2.54's automatic maintenance.** Since Git 2.54, every push the server
receives starts `git maintenance run --auto` in the background, using the
geometric strategy: `git repack -d -l --cruft --write-midx` (cruft packs and a
multi-pack-index), or `git repack -d -l --geometric=2 --write-midx`. Only one
maintenance run is meant to work at a time, under `objects/maintenance.lock`,
but in Git 2.54.0 and 2.54.1 the process that goes to the background no longer
holds that lock: the parent removes it as it exits. So when pushes arrive close
together, each starts a repack while others are still running, and several
`repack -d` runs delete packs in the same repository at once. Git 2.55.0 fixed
this ("`git maintenance` that goes background did not use the lockfile to
prevent multiple maintenance processes from running at the same time").

Several clones, boards and sync watchers pushing small changes often is
exactly the load that makes this likely. Measured on Linux, with each Git built
from source and the repository at its defaults, twelve processes each pushing
200 single-commit changes to their own task refs at once:

| Git on the server | Remotes left with a ref on a missing commit |
| --- | --- |
| 2.54.0 | 4 of 4 runs, each with 1 to 3 refs on a missing commit, and other refs built on a lost commit missing it below their tip |
| 2.54.0, `maintenance.autoDetach` and `gc.autoDetach` false | 0 of 3 |
| 2.56.1 (the fix), with 2.54's repack threshold `maintenance.geometric-repack.auto=100` | 0 of 3 |
| 2.47.3 (gc strategy) | 0 of 3 |

The broken remotes held cruft packs and a multi-pack-index, as the damaged
remote that first showed this did. Floods driven by Workbook itself (two
worktrees of one repository, a sync watcher and a second clone, 180 to 600
tasks each) push less often; in 12 such runs on Git 2.54.0 none broke, but at
Git's default thresholds they ran up to three repacks at once, the condition
the measured damage needs. Which interleaving
of the concurrent repacks deletes the commit is not pinned down; the
measurements show that removing the concurrency removes the damage.

Workbook's own pushes also start no automatic maintenance in the clone they
run from, so a watcher and commands pushing from one repository do not set off
the same race there. The one fetch each synchronization runs still lets Git
check for maintenance in the clone (see
[Git's automatic maintenance](reference.md#gits-automatic-maintenance)); on Git
2.54.0 or 2.54.1, set `maintenance.autoDetach false` in a clone a watcher or
the board synchronizes from, or upgrade. Your own Git commands still run
maintenance as configured.

**A prune with no grace period.** A push stores its objects first and moves its
refs afterwards. In between, the new commit is in the repository but no ref
reaches it yet, so it looks unreachable. A prune with no grace period that runs
in that moment deletes it, and the ref then moves onto a commit the repository
no longer holds:

```text
push stores commit C (loose)   ->   prune --expire=now deletes C   ->   push moves refs/workbook/tasks/WB-… to C
```

Workbook pushes a few objects at a time, far below Git's default
`receive.unpackLimit` of 100, so its pushes arrive as loose objects, which are
the ones a prune deletes. Git's default grace period of two weeks keeps such a
commit. `TestRemotePruneDuringPushLeavesTaskRefOnMissingCommit` in
`internal/gitstore` reproduces this every time by running the prune from a
`reference-transaction` hook, which Git runs in exactly that moment. This is
one way the damage can happen; it is not what damaged the remote that first
showed it, whose layout fits Git 2.54's maintenance instead.

### How to tell it has happened

Every clone's `workbook sync` and `workbook fetch` fail (exit `1`) with:

```text
fatal: git upload-pack: not our ref <commit>
fatal: remote error: upload-pack: not our ref <commit>
```

`workbook push` fails for any task it has to publish, even one the remote has
never seen, with `[remote rejected] (missing necessary objects)`: Git checks
every ref before it accepts a push. A push with nothing to publish succeeds.

On the server, `git fsck` names every broken ref and commit:

```sh
git -C /srv/git/tasks.git fsck --connectivity-only
# error: refs/workbook/tasks/WB-…: invalid sha1 pointer <commit>
# broken link from commit <a> to commit <commit>
```

### How to repair it

A lost commit is usually the last change pushed to that task, though Git 2.54's
maintenance can also lose one further back in its history. Any clone that
fetched or wrote the task since that change holds it. Find one:
`git cat-file -e <commit>` succeeds in it. Then, from that clone, for each
broken ref:

```sh
git push origin --delete refs/workbook/tasks/WB-…
workbook sync
```

Use the remote that holds the tasks if it is not `origin`. The deletion needs
no objects, so Git accepts it, and the sync then publishes the task again from
the clone's own copy, with every commit the remote lacks. Pushing the commit to
any other ref does not work: the remote still lists the broken ref, so the
clone assumes the remote has the commit, sends nothing, and the remote rejects
the push with `missing necessary objects`. Other clones need nothing; their
next sync fetches the task again.

If no clone holds the commit, the change it recorded is lost. Delete the ref
the same way from the clone with the newest copy of the task and run
`workbook sync` there; the task comes back as that clone last saw it. If two
refs are broken, repair each the same way before syncing.

## Updating and retiring

To update Workbook, install the new version and restart the service with
`sudo systemctl restart workbook-board`. On a stop, `workbook serve` finishes
its last synchronization before it exits, so changes saved just before the
restart are published.

After the tasks move to a repository of their own, a board on a tasks-only
folder set up from the code's address keeps saving each edit in the folder and
publishes none of them; each save is answered with a warning that the tasks
moved, and the board's log says so once. Once it has, repoint the folder:

```sh
sudo systemctl stop workbook-board
# On GitHub: delete the deploy key from the code repository, then add the same
# public key to the tasks repository with Allow write access, as in step 3.
sudo -u workbook -H sh -c '
  cd /var/lib/workbook/board &&
  workbook setup --tasks-only git@github.com:OWNER/REPO-tasks.git
'
sudo systemctl start workbook-board
```

Stopping first lets the board finish its last synchronization and keeps it
from publishing while the folder changes. The key moves rather than being
added twice, because GitHub attaches a deploy key to one repository only, and
the code repository is the one it should no longer open. Setup accepts the new
address because the code repository's marker names it: the folder already
holds the marker, since the board's log reported it. Setup points the folder at
the new address, reads the tasks from there, publishes the edits the folder
kept, and is safe to run again; any other address is refused.

The same holds for every later move, back to the code repository included:
the board's refusal names the place the tasks are now, following the markers
however many moves away it is, and setup accepts that address, or any address
on the way there, in the same folder. Move the deploy key to the repository the
command names, as above.

To retire the board, stop and disable the service, delete the tunnel and the
Access application in the Cloudflare dashboard, and remove the deploy key in
the repository's settings on GitHub.

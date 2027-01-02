# Getting started

From zero to a working agentic wiki in a few minutes: one local server running
as a native service, one KB, your agents (Claude Code in this walkthrough —
OpenCode, Codex CLI, Kiro, Antigravity, Crush, GitHub Copilot (CLI, VS Code), Pi and Cline work the same way).
Two commands: install the binary, then `cartographer setup`.

You need **git** 2.43 or later (the installers print a warning, without failing, when it is missing: `winget install --id Git.Git -e` on Windows, `xcode-select --install` on macOS), and an empty git repository you own to be the first KB's
remote — a KB is a git repository, and that remote is what makes it durable and
syncable (D134). `sops` is needed only if the KB will hold encrypted values, and
Go 1.26+ only for the from-source install. What each installation method puts on
the machine, and how to remove it, is in §What gets installed and §How to remove it below.

## 1. Install the binary

```bash
# macOS (Homebrew)
brew install beppetemp/tap/cartographer

# Windows (PowerShell; per-user, no administrator rights)
irm https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.ps1 | iex

# Linux / macOS without Homebrew (curl or wget; 32-bit ARM needs ARMv7)
curl -fsSL https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.sh | sh

# From source (Go 1.26+)
go install github.com/BeppeTemp/cartographer/cmd/cartographer@latest
```

`cartographer` is a single binary: it is Meridian, the MCP server (`serve`), and Compass, the
multi-provider client (`connect` / `status` / `sync`); run with no arguments in a
terminal it prints a short status, then the usage.

The installers verify the download against the release's `sha256sums.txt` and stop
without it. For a stronger proof that an asset was built by this repository's release
workflow, with the `gh` CLI: `gh attestation verify <file> --repo BeppeTemp/cartographer`
(optional; [D1022](decisions/D1022-releases-carry-build-provenance.md)).

If an **agent** is performing the installation on your behalf, it follows the
imperative [agent-driven installation runbook](agent-install.md) instead of this
human walkthrough — a repository link is all it needs to start, and it will ask
you for the KB remote itself.

### Windows

`install.ps1` is the Windows counterpart of `install.sh`, with the same contract:
the newest release, verified against `sha256sums.txt` (a missing or wrong
checksum is a stop), installed into `%LOCALAPPDATA%\Cartographer\bin` and added
to the **user** `PATH` — no administrator rights, nothing outside your profile
([D252](decisions/D252-windows-installs-through-install-ps1-not-winget.md)).
Piped through `iex` it runs in your own shell, so `cartographer` works on the
next line; other already-open windows see it only once reopened. It runs under
Windows PowerShell 5.1 and PowerShell 7 alike.

`update` and `uninstall` go through the same script:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.ps1))) update
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.ps1))) uninstall
```

- **An update needs no service stop.** Windows refuses to overwrite a running
  executable but allows renaming it, so the script moves the old
  `cartographer.exe` aside, puts the new one in its place and runs
  `cartographer upgrade-repair`, which restarts the native service on it.
- **`uninstall` refuses while the Scheduled Tasks are registered** and names the
  teardown to run first, with the binary still in place: `cartographer
  disconnect`, `cartographer service sync-timer uninstall`, `cartographer service
  tray uninstall`, `cartographer service uninstall`. `-BinaryOnly` deletes the binary anyway. Your KBs are git
  repositories in the data directory: nothing here deletes them.
- `CARTOGRAPHER_INSTALL_DIR` picks another directory; `GITHUB_TOKEN` avoids the
  API rate limit.

## Join your team's server

A server that already exists needs no local service, no KB and no `setup`. You
need its URL and, unless it is a private-network one, a token from its operator.

1. Install the binary (§1); git 2.43 or later is needed here too.
2. Put the token in an environment variable that your agent's own process also
   sees (here `KB_TOKEN`): the MCP entry refers to the variable, not the value.
3. Connect the agent, then restart it:

```bash
cartographer connect claude --server-url https://kb.example.com/mcp --auth --token-env KB_TOKEN --kb kb-a
```

`--kb all` follows the server: you receive the KBs mounted later too. When the
server mounts several KBs and there is no `--kb`, the command stops and lists
them. A server without a token is a private-network one: leave out `--auth` and
`--token-env`. `cartographer status` proves the connection. No local service is
installed. On macOS and Windows `connect` also installs the status icon (Linux has
none); `--no-tray` leaves it out. The token stays in your variable, and `connect`
copies it to `~/.cartographer-token` (mode `0600`) for unattended syncs.

## 2. Set up Meridian, the first KB and your agents

This is for a server on this machine; to use one that already exists, see
§Join your team's server.

```bash
cartographer setup
```

`setup` is a short interview followed by a plan you approve before anything
changes:

1. **Where the first KB lives.** Paste the git remote. An **empty** repository
   gets a new KB created and pushed to it; a repository that already holds a
   Cartographer KB is mounted instead — setup tells them apart by asking the
   remote itself (`git ls-remote`), which also proves this machine's
   credentials work *before* anything is installed. Leave it blank for a
   local-only trial KB (not backed up, never synced), which it asks you to
   confirm (D134).
2. **Which agents.** Every agent client detected on the machine is proposed;
   narrow the list if you want.
3. **The plan**, one line per step, each saying whether it will run or is
   already done. Confirm, and setup runs it: the native service (launchd on
   macOS, a systemd user unit on Linux, a per-user Scheduled Task on Windows —
   none needs administrator rights) listening on `127.0.0.1:39273`, the KB, the
   agent configuration, then a health check. It ends on the Atlas URL and on
   the one thing left to you: restarting your agent sessions.

> **A team KB you can read but not push to.** Setup proves that the remote
> answers and that your credentials reach it, not that you may push to its
> branch. A forge checks a protected branch only when a push really arrives
> (`git push --dry-run` never reaches that check), so setup cannot ask ahead
> without a forge token. On GitLab a `Developer` on a protected default branch
> mounts the KB, the agent writes, and the first push is refused:
> `cartographer status` and `sync_status` say the branch is protected, the
> commits stay on this machine, and the push fails until the cause is lifted: the
> server asks again once an hour (D903). Ask for the
> `Maintainer` role or for Developers to be allowed to push to that branch, or
> use the KB as a read-only reference.

A step that fails stops setup with its cause; fix it and run `cartographer
setup` again — finished steps are skipped. For a scripted or agent-driven
install, every answer is a flag:

```bash
cartographer setup --remote git@github.com:you/wiki.git --agents claude --yes
cartographer setup --no-remote --name trial --agents claude --yes
cartographer setup --remote <url> --dry-run      # print the plan, change nothing
```

> On Linux with systemd the unit is a **user** unit, so it stops when you log out and does not
> come back on boot unless lingering is enabled for your account:
> `loginctl enable-linger <user>` — setup prints this when it applies. Where there is no
> systemd, setup uses `cron` instead (started at boot and checked every 5 minutes, no logout
> problem, `crond` must be running); with neither, it stops before changing anything and
> prints the manual route ([Hosts without a service manager](deployment.md)).

### Step by step, instead

`setup` only chains existing commands, and each one stays available:

```bash
cartographer service install                               # the native service
cartographer kb create my-kb --remote <git-remote-url> --restart   # a KB in an empty repository (or one holding only a forge's initial commit)
cartographer kb clone <git-remote-url> --restart           # …or mount one that already exists
cartographer kb clone <git-remote-url> --tree              # …or that KB and the ones it groups
cartographer connect claude                                # one agent client
```

`kb create` scaffolds the KB in the service's data dir: a git repository with
`data/index.md` and `data/log.md`, plus a local search index under
`.cartographer/` (never committed), pushed to `--remote`, which becomes its
`origin` (`--no-remote` for a throwaway local trial). A forge's boilerplate README in that
repository is replaced by a short generated one (`--readme keep` leaves it). `--branch <name>` makes the KB live on that branch instead of the remote's default one. `--restart` makes the
running server pick it up. `connect` registers the `cartographer` MCP server in
the client's configuration (`~/.claude.json` for Claude Code), materializes the
bundled skills and writes a managed instructions block so the agent knows the
wiki exists; `cartographer connect` with no arguments opens an interactive form,
`cartographer status` checks for drift, `cartographer sync` re-aligns. Every
write from now on will be one git commit — the KB is a plain folder of Markdown
you can open in any editor or in Obsidian.

> **Running it by hand instead.** For development you can skip the service and
> run a one-off server on a KB of your choice:
> `cartographer kb create my-kb --no-remote --data ~` then
> `cartographer serve --kb ~/my-kb --http 127.0.0.1:39273` (`serve` never creates
> a KB, and off-loopback it refuses to start without a token). The service path
> above is the one to use daily.

## 3. First session

**Restart Claude Code first.** The MCP tools and the provisioned skills are
loaded at session start, so a session that was already open when you ran
`setup` sees none of them — the same closing step the agent runbook makes
explicit. In the new session, ask something that produces knowledge worth
keeping, for example:

> Explore this repository and write a concept page about its architecture
> in the wiki. Close the session with a log entry.

Behind the scenes the agent will call the MCP tools: `atlas_overview` to
orient itself, `map_create` / `concept_write` to create the page,
`log_append` to journal the session. Next session, ask it something related —
it will `search` and `concept_read` its way back to what it wrote, and build
on it. That accumulation is the whole point.

## 4. Look at what happened

```bash
cd ~/cartographer-data/my-kb   # the service's data dir
git log --oneline              # one commit per write operation, revertible
ls data/                       # plain Markdown with YAML frontmatter
```

Or open the Atlas in a browser — `cartographer service status` prints its
address on the `ui:` line (by default `http://127.0.0.1:39273/ui/`): the graph
of the KB, each concept with its links, and the lint findings, read-only. You
can also ask the agent: `kb_status` returns the link to the KB in the Atlas as
`ui_url` when the service serves it on a loopback or wildcard address (the
default) and the agent runs on the same machine as Meridian.

Nothing is opaque: the KB is the files, git is the history, and any write the
agent made can be reviewed or reverted with ordinary git.

## What gets installed

- **The binary**, `cartographer` — in Homebrew's prefix (`brew`), in
  `%LOCALAPPDATA%\Cartographer\bin`, added to the **user** `PATH`
  (`install.ps1`: nothing is written outside your user profile), in
  `/usr/local/bin` or, when that is not writable, `~/.local/bin` (`install.sh`),
  or in `$GOBIN`/`$GOPATH/bin` (`go install`).
- **A native per-user service**, if you run `cartographer service install`:
  `~/Library/LaunchAgents/com.cartographer.serve.plist` on macOS,
  `~/.config/systemd/user/cartographer.service` on Linux (a crontab block where there is
  no systemd), or the Scheduled Task
  `\Cartographer\Serve` on Windows, listening on `127.0.0.1:39273`. Its config is
  generated at `~/.config/cartographer/server.yaml` — on Windows
  `%APPDATA%\cartographer\server.yaml`, with the log at
  `%LOCALAPPDATA%\cartographer\Logs\server.log`. None of the three needs
  administrator rights. `service install` also starts **the status icon**
  (`cartographer tray`, a notification-area icon on Windows, a menu-bar item on
  macOS; none on Linux) at every logon, as `com.cartographer.tray` or the task
  `\Cartographer\Tray`; on Windows 11 it first appears in the overflow (^) menu
  until you pin it. `--no-tray`, or `cartographer service tray uninstall`, opts
  out and is remembered. A machine that only runs `cartographer connect` to a
  remote server gets the status icon too, showing that server: `connect` installs
  it (`connect --no-tray` skips it) and the last `disconnect` removes it. The service is **optional** — a stdio-only setup
  (`serve --kb <path>`) is a legitimate way to run (`deployment.md` §Example: stdio) and installs none of this.
- **A data directory**, `~/cartographer-data` by default, holding the cloned KBs.
- **The files Cartographer keeps for itself.** In `$HOME`: `.cartographer.yaml`,
  `.cartographer-state.json`, `.cartographer-machine.json`,
  `.cartographer-sync.lock.json`, `.cartographer-client.lock`,
  `.cartographer-created.json`, `.cartographer-usage-scan` with
  `.cartographer-usage-scan.lock`, `.cartographer-sync-stamp` and one
  `.cartographer-sync-stamp-<client>` for each client that syncs at session start,
  and with `--auth` `.cartographer-token`, a copy of the token with mode `0600`,
  plus `.cartographer-token.<name>` (same mode) for each server after the first.
  `.cartographer.yaml.bak-<version>` keeps the original of a rewritten file (the
  first `sync` of 0.34 writes one), `.cartographer.yaml.bak-pre-machine` (`0600`,
  may hold a token) the one from before `.cartographer-machine.json`, and
  `.cartographer-state.json.bak` an unreadable state that was replaced. Also the
  folders `.cartographer-backups` (copies of edited artifacts) and
  `.cartographer/run` (files of a `cartographer run`).
  In the configuration folder (`~/.config/cartographer/`): `workspace-derived.json`,
  `workspace-consent.json`, `repos.json`, `service.env` (`0600`, the service's
  proxy variables, which may hold credentials; in `%APPDATA%\cartographer\` on
  Windows) and, on Linux with no systemd, `cron/`. The `server.yaml.bak-*` copies
  of a rewritten server config stand beside `server.yaml` (on Windows in
  `%APPDATA%\cartographer\`).
  In the user cache folder (`~/.cache/cartographer/` on Linux,
  `~/Library/Caches/cartographer/` on macOS, `%LOCALAPPDATA%\cartographer\` on
  Windows): `update-check.json` (with `.pending` and `.failed` beside it),
  `server-update-check.json` (a server with no data directory), `plugin-check.json`
  and `plugins/`. `~/.local/state/cartographer/` (moved by an absolute
  `XDG_STATE_HOME`) holds the cron backend's pidfile, lock, stop marker and logs;
  for other service backends, only the marker of a binary switch. On macOS a
  service logs in `~/Library/Logs/cartographer/`. The status icon keeps
  `~/Library/Application Support/cartographer/tray.lock` on macOS. On Windows,
  `%LOCALAPPDATA%\cartographer\` also holds `tasks\*.xml`, `Logs\`,
  `tray-announced\` and, for a server in WSL, `wsl-server.json`.
  For what stays after a disconnect see
  [`configurator.md`](configurator.md#cartographer-disconnect-providerall).
- **Writes into your agent clients' own configuration** under `$HOME`, and only
  when you run `cartographer connect` — never before. Each destination path is
  listed in [`sync.md`](sync.md) §Kind × provider matrix. A sync timer
  (`com.cartographer.sync` / `cartographer-sync.timer`) is installed by `setup`
  and `connect` for clients that have no session-start hook, or one that fires
  only in some sessions (Kiro); `setup` shows it in its plan, and
  `cartographer service sync-timer uninstall` opts out for good.

### Upgrades

Upgrades of a native local install repair themselves: `install.sh update` and
`install.ps1 update` restart the running service on the new binary and
re-synchronize the configured providers in place; `brew upgrade` runs no
Cartographer code, so there the next `cartographer sync` — the session-start
hook, the scheduled task, or a manual run — replaces a service still running the
previous build of this same binary (a service running another binary is left alone, and sync names
`cartographer upgrade-repair`). On Windows the update lands even while the service is running
from the file it replaces (see [Windows](#windows) above).

You hear about a new release from your agent: at session start it is told once,
with the upgrade command for your install channel, and offers to run it
(`cartographer update check` asks directly). `cartographer reconnect` is the
explicit rebuild for what an incremental sync cannot see. Only already-open agent
sessions need restarting. Details → [`deployment.md`](deployment.md) §Upgrades,
schema migration, and repo growth.

### How to remove it

`install.sh uninstall` and `install.ps1 uninstall` remove the **binary only**.
Both refuse to run while the native service or the sync timer is still
installed, and name the teardown that has to come first:

```bash
cartographer disconnect                      # removes what was materialized into your agents
cartographer service sync-timer uninstall
cartographer service uninstall
curl -fsSL https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.sh | sh -s -- uninstall
```

On Windows the same three commands come first, then the `uninstall` shown under
[Windows](#windows). `brew uninstall` checks nothing: run the three commands
before it.

Your KBs are git repositories in the data directory: nothing above deletes them,
and removing `~/cartographer-data` is a deliberate, separate act.

## Where to go next

- Multiple KBs, token auth, running in k8s →
  [`deployment.md`](deployment.md)
- The full MCP tool API → [`control-plane.md`](control-plane.md)
- How the KB is structured (atlas / map / journal, OKF) →
  [`data-plane.md`](data-plane.md)
- Connecting other agents and keeping them in sync →
  [`configurator.md`](configurator.md) and [`sync.md`](sync.md)
- Authoring the KB's own skills, subagents, hooks and MCP descriptors → the
  bundled `cartographer-kb-create` skill's `references/artifacts.md`
- Keeping encrypted values the KB can resolve → the same skill's
  `references/secrets.md`
- Importing an existing wiki or docs folder → the bundled `cartographer-kb-import` skill
- Absorbing one new document, transcript, ticket or thread into existing pages → the bundled
  `cartographer-kb-ingest` skill (a campaign of many sources: `cartographer-kb-ingest-plan`)
- Giving a new or imported KB its first structure (Maps, Journals, concept
  boundaries) → worth doing with the strongest reasoning model you have; both
  skills suggest it once, before modeling starts, and a faster model is fine
  for routine maintenance afterwards

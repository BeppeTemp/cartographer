# Compass: the multi-provider client

The `cartographer` binary bundles, besides Meridian (`serve`), the Compass subcommands that
connect a machine to a Cartographer server: `agents` (discovery), `connect`
(configures + materializes provisioning artifacts — skills, agents, hooks, instructions,
mcp — D69), `disconnect` (disconnects, the inverse of `connect`), `status` (drift, with per-kind
counts), `sync` (realigns), `resolve` (resolves a `{{repo:}}`/`{{path:}}` placeholder, D75). Invoked
with no arguments in a terminal it prints a short status, then the usage.

Compass **always talks to Meridian over HTTP** (the `sync_pull` tool): there is no
stdio transport on the client side, nor a separate binary — see
[the Compass decision records](decisions.md#client-configurator) for the
rationale. Generating the MCP config files (`internal/configurator`) and the
materialization logic (`internal/provisioning` for the apply half, `internal/provisioning/contract` for the manifest) are the same used server-side by
`sync_check`/`sync_pull` (`docs/sync.md`).

## Subcommands

### Discovery, version and output formats

Root help groups commands into Get started (`help`, `setup`, `version`, `update`, `docs`), Compass, Meridian, Surveyor, Knowledge base and
Diagnostics. `cartographer version` and `cartographer --version` are aliases;
the help of root, `paths`, `kb`, `client` and `workspace` (`help`, `-h` or
`--help` as the only argument) and of `service` (`-h` or `--help` only) writes to
stdout and exits 0, with no client config needed; `-h`/`--help` anywhere in the arguments of
`agents`, `status`, `approve`, `config`, `mcp`, `update`, `client`, `workspace`, `resolve` and
`service sync-timer` does the same, and no subcommand, at any depth (`surveyor`, `surveyor source test`, `kb secrets`, every `plugin <sub>`, `docs export`), answers help with an `Error:` line or exit 2 (`TestEveryCommandHelpIsASuccess` walks the tree from the usage text); no argument outside a terminal
prints the usage on stdout and exits 0, and an unknown subcommand fails on
stderr with exit 2.
Unknown commands only offer a correction for one command within edit distance two.

`agents`, `status`, and `service status` accept `--output table|json` (table is
the default). JSON is written only to stdout and uses schema
`cartographer.status/v1`: it includes the schema version, effective server URL,
client/server facts, provider states and artifact counts; when relevant it also
contains native-service facts. State and error `code` fields are stable for
automation; a wrapped low-level `cause` is retained in JSON only. `status`
keeps exit 0 for in-sync, 1 for drift and 2 for configuration or operational
errors. For each connected provider whose managed instructions block is over 16 KiB (about 4k
tokens, bytes/4, approximate; [D1182](decisions/D1182-the-managed-block-is-brief-by-default.md)) `status`
prints `[<provider>] instructions block <size> KiB (~<n>k tokens, approximate) over 16 KiB: <the three
largest KBs>; <the remedy>` and `sync` prints the same line after its report. The remedy follows the heaviest
cause in the block, never a fixed list: the curated text of the named KBs (`block: full` or `rules: locked`:
drop it from that KB's `instructions.md`, `kb_guide` serves it), their skill lists (trim the skills those KBs
offer), or else the routing sentences of the many KBs bound there (bind fewer KBs to that folder or provider,
e.g. `connect --workspace <repo> --kb <kb>`). The regions and the one reach line (below) are counted apart: "the N KBs bound here" counts regions only, and when the block has the line the remedy adds ", plus one line of B bytes for the M KBs reached read-only", which is taken out of the part it compares (the line is not something to unbind); JSON carries it additively as
`instructions_blocks` (path, bytes, approx tokens, threshold, over, largest KBs, regions, curated and skills bytes, the KBs holding them, `reach_kbs` and `reach_bytes` of the reach line) on each provider, schema
unchanged. It informs and changes neither the state nor the exit code, and a block that was not written
is not measured. `service status` retains 0 running, 3 stopped (on every platform, a Windows task left `Disabled` or `Ready` by `stop` included) and 4 not installed. When the OS refuses the health probe's connection (`EPERM`/`EACCES`, `WSAEACCES`: an agent's sandbox without network access) the check is skipped, not failed: `health: not checked (the connection to <addr> was denied by the OS: is this command running in a sandbox without network access?)`, JSON `health_checked: false` with `health_skip_reason: connection_denied` (#2165; `no_health_listener` when TLS is on and `tls.health_addr` is off). The commands that would act on a missing server take no action on a denied probe and say so: `connect` does not offer the service install, `upgrade-repair` and `service restart --wait` do not restart, `setup` stops before changing anything, `doctor` reports the server as not checked, and the cron start and the Windows install refuse as for a busy address.

The managed instructions block names **at most 50 KBs**, in the order it renders them, and then one sentence saying how many more KBs are bound and how to reach them (`kb_guide` with `kb: <name>`, or a tool called without `kb`, which is refused with the names): the block does not grow with the number of KBs, and a KB left out of the text is still bound and reachable. The block keeps the first 50 regions in its own order (a KB after its ancestors, locked KBs first, so a cut can separate a KB from an ancestor named only by pointer); a held KB's region (a KB the server could not mount, carried from the block on disk) is always kept and never counted. The cap is fixed, not a setting (D2685; the guide of `initialize` has the same one); a block of 50 KBs or fewer is byte for byte what it was, so a deployment below the cap sees no rewrite, and one above it sees the block change once at the next `sync`.

### `cartographer hook write-findings [--channel stderr|context|copilot]` (internal)

Not in the usage text. The logic of the client-generated `cartographer-write-findings` hook
([D353](decisions/D353-write-findings-hook.md), `docs/sync.md` §Layer 1): reads a Claude Code, Codex, Copilot (CLI, VS Code), Pi or OpenCode 2.x
`PostToolUse` payload on stdin and looks in `tool_response` (the result object, a content-block
array, or JSON in a `text` block, or a string of several JSON values as OpenCode joins them; `supersede` appends `findings:` as plain text) for a `findings`
array or `results[].findings` (`concept_batch`). With at least one finding it writes a fixed English
message (a header with the count, up to 10 `<check> <path>: <message>` lines, `+N more`, and the
instruction to fix them: nothing accepts a finding, D907; a finding wrong for a page that is right as written is a check defect, reported in the session log and never closed by removing evidence, as kb-doctor step 6 says). `--channel stderr` (default, Claude Code) writes it to stderr
and exits 2; `--channel context` (Codex, [D361](decisions/D361-codex-write-findings-context.md))
prints `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"<message>"}}` on
stdout and exits 0, never 2; `--channel copilot` (Copilot CLI, D676) prints
`{"additionalContext":"<message>"}` on stdout and exits 0, reading Copilot's camelCase payload
(`toolName`, `toolResult.textResultForLlm`, the tool named `<server>-<tool>`). Anything else (no findings, an unknown shape, a parse error, a panic,
an unknown flag or channel) is silent exit 0; with the stderr channel stdout is always empty. A wrong
subcommand name exits 2. `tool_name` may be `mcp__<server>__<tool>`, `<server>_<tool>` (OpenCode, [D362](decisions/D362-opencode-write-findings-plugin.md)), `<server>-<tool>` (Copilot) or the bare tool name.

### `cartographer hook dispatch --provider cline --event <Event>` (internal)

Not in the usage text. The logic behind the dispatcher files Cartographer will own in Cline's hooks folder: reads
Cline's hook payload on stdin (`taskId`, `workspaceRoots`, `preToolUse`, `postToolUse`, `userPromptSubmit`) and runs the
Cartographer hooks of the event found under `~/.cline/cartographer-hooks/*/hook.json`. `TaskStart` runs the `SessionStart`
hooks, once per task (a 12 h marker in a private per-user directory of the temp dir); a tool named `<server>__<tool>` reaches them as
`mcp__<server>__<tool>`; a `matcher` applies to `PreToolUse` and `PostToolUse` only. It prints one line of ASCII JSON with the three fields Cline reads, `cancel`, `contextModification`
and `errorMessage` (`{}` when there is nothing to say): `PreToolUse` exit 2 sets `cancel` (Cline stops the whole task),
`PostToolUse` exit 2 with stderr and `SessionStart`/`UserPromptSubmit` stdout become `contextModification`. It always exits 0:
an unknown provider, event or flag, a bad payload and a panic are all `{}`. `docs/harnesses.md` §cline has the contract.

### `cartographer update check|notice`

Tells an agent, and its user, that a newer release exists
([D254](decisions/D254-agents-are-told-when-cartographer-is-out-of-date.md)). The source is the
GitHub release list (`/releases?per_page=100`, up to three pages while the newest releases are candidates or drafts, which includes the pre-releases every 0.x tag is;
the newest one that is not a draft and has a version tag without a pre-release suffix wins: a
release candidate `v<next>-rc.<YYYYMMDD>.<n>` is never offered, whatever its GitHub flag, D1192),
cached for 24 h in `<user cache dir>/cartographer/update-check.json`. A lookup times out after 3 s
(one deadline for the whole lookup, every page and the channel check) and any failure means "unknown": with no cache nothing is printed, with a stale cache the session-start check still announces the cached newer version, and the session-start check does not ask again for an hour (`update-check.json.failed`; `update check` always asks). A `dev` build never checks.
A newer release is announced only once the channel the binary came from can install it
([D1351](decisions/D1351-update-check-waits-for-the-channel.md)): `homebrew` when the tap's cask
names that version, `install.sh` / `install.ps1` when the release carries this platform's binary and
`sha256sums.txt`; `go-install` and unknown ask for nothing more. Until then nothing is printed and
no release is cached; the not-yet-installable tag is remembered for an hour (`update-check.json.pending`), so session starts do not re-ask, while `update check` always asks and prints `latest vX (not yet installable through <channel>)`. A current binary makes no extra request.
`CARTOGRAPHER_NO_UPDATE_CHECK=1` or `update_check: false` (below) turns it off, the requests to the installed plugins' git sources included;
`CARTOGRAPHER_UPDATE_API_URL` and `CARTOGRAPHER_UPDATE_CASK_URL` exist for tests only.

| Command | Effect |
|---|---|
| `update check [--output table\|json]` | Refreshes regardless of the cache age, prints current, latest, channel and command. Always exit 0 (2 on usage errors). When the refresh failed and the answer is the cached one, the line says `(cached <date>; refresh failed: …)` and JSON carries `error`. JSON: `{current, latest, available, kind, channel, command, error, plugins}`, additive. It also asks the git source of every enabled plugin and prints one `plugin` line each ([plugins-updates](plugins-updates.md)) |
| `update notice [--channel text\|antigravity]` | What the session-start hook runs. Prints **nothing** unless an update exists, then one paragraph for the agent: the versions, the upgrade command, and the instruction to tell the user once and run it only on consent. A second paragraph does the same for the installed plugins whose source has something newer, naming at most three. `--channel antigravity` outputs protojson (`injectSteps`, or `{}` when up to date). Always exit 0 |

The command depends on the channel the running binary came from: `homebrew` (Caskroom, or the
`/opt/homebrew/bin`/`/usr/local/bin` symlink into it) → `brew upgrade --cask beppetemp/tap/cartographer`;
`install.sh` (`/usr/local/bin` or `~/.local/bin` as a plain file, or `CARTOGRAPHER_INSTALL_DIR`) →
`curl … install.sh | sh -s -- update`; `install.ps1` (`%LOCALAPPDATA%\Cartographer\bin`) → the
`install.ps1 … update` one-liner; `go-install` (`GOBIN`/`GOPATH/bin`) →
`go install …@<latest>`. `container` (`/.dockerenv`) and `unknown` get no command: the notice
names the image tag or the releases page.

Compass **never installs a release by itself** (D906): there is no auto-patch, only this notice and the
command above. A file that still says `update.policy: auto-patch` loads with a warning, and the
realignment turns it into `update_check: true`.

### `cartographer setup`

The first-run path in one command (D253): the native service, the first KB and the agent
clients, then a health check. It adds no behaviour of its own — each step is the existing command
(`service install`/`start`, `kb create`/`kb clone` with `--restart`, `connect --no-input`) — and it
decides every step **before** running any:

| Step | Decided from | Already done when |
|---|---|---|
| server | `service status` | installed and running (installed but stopped → `service start`) |
| KB | `--remote`, `--no-remote`, or the interview; `git ls-remote <url>` | a KB in the data dir has that origin (trailing `/` and `.git` ignored) |
| auth check | an unauthenticated `GET /mcp` on the service (skipped when the client config already sends a token) | answers anything but 401 |
| agents | `--agents`, else every detected client | never skipped: `connect` is idempotent and re-syncs |
| verify | `/health` through `service status` | — |

- **The remote decides create vs clone.** An empty `ls-remote` answer means an empty repository:
  `kb create <name> --remote <url>`; refs on exactly one branch are fetched shallowly into a temporary directory and, when that branch is only a forge's initial commit (`gitx.ForgeInitialized`), planned as create too, the plan line saying the commit is adopted (D710); any other ref means content: `kb clone <url> <name>` — which, for a repository holding only a forge's initial commit (README/LICENSE/.gitignore), answers with `kb create <name> --remote <url>` instead, since that adopts it (D710). A README.md of that commit is replaced by a short generated one (a new commit on top, the forge's commit stays) only when it is a known forge boilerplate (the title and at most a description line of GitHub/Gitea/Forgejo, GitLab's "Getting started" template); any other README is kept and a hint names `--readme generate`, which replaces it whatever it holds, while `--readme keep` never replaces it (D1071). `kb create --branch X` (with `--remote`) makes `X` the KB's branch: it writes `branch: X` in `settings.yaml`, pushes the default branch carrying it, then creates and pushes `X` and leaves the clone on it; `kb clone --branch X` is per server instead: it checks `X` out and adds a `kbs[]` entry with `branch: X` to the server config (D1093). On a repository that already has history, `kb create --branch X` (X absent on the remote) creates the KB as an orphan branch `X` with no shared history, pushes only `X` (a plain push, the default branch is never touched), leaves the clone on it and records `kbs[].branch: X` in the server config, which must exist; an existing `X` is refused, and without `--branch` the refusal names it as a way out (D1412). `kb clone --branch X` mounts it even though the default branch holds no KB, and `kb clone` without `--branch` on such a repository lists the branches that do (D1412); `setup`/`connect` route any remote with refs to `kb clone` and have no `--branch`. The name is
  `--name`, else the repository name. The same probe proves the remote is reachable with this
  machine's credentials, under the non-interactive git environment of `kb clone` (no prompts,
  SSH batch mode, host keys never auto-accepted — D173); a failure exits 2 **before anything is
  written**, with the remedy for the recognised git errors. A second probe, `git push --dry-run` of a
  throw-away commit to a branch that does not exist (`gitx.ProbePushAccess`), asks whether those credentials may
  *push*: a read-only token or deploy key exits 2 at once with the same remedy, instead of failing at the first write. Only a real refusal (the verdicts `kb clone` and `doctor` share) stops setup: a remote that stopped answering, a deadline or a failure that says nothing about the credential is a `Note:` on stderr and setup goes on, and Ctrl-C prints `push check interrupted — nothing was changed` and exits 1, like setup's other cancellations. The same probe runs after `kb clone` and in `doctor` (below), with the server's credentials for the KB (its `<kb>.token`/`<kb>.ssh`, else `default.*`, in the credentials directory), not only the machine's; the rest of the environment (`GIT_SSH_COMMAND`, `SSH_AUTH_SOCK`, proxies) is the one of the shell running `kb clone` or `doctor`, not the service's.
  It sees access only; a repository rule or required signature shows at the first real push.
- **The KB's initial commit is authored by the operator (D904, D156).** `kb create` (so `setup`'s KB
  step) creates the repository first and then asks git who the operator is there, so a global identity
  and an `includeIf gitdir:` for the data dir both apply; the author is also the committer. Only a
  machine with no identity gets Meridian's `Cartographer <cartographer@host>`, and with `--remote`
  the command warns before committing (it does not stop), naming that author and both routes: a global
  `user.name`/`user.email`, or an identity for the KBs only, which takes the same `Name <email>` in three
  places: an `includeIf "gitdir/i:<data dir>/"` in the global git config, `git.identities.default` in Meridian
  file, `knowledge_bases.default.identity` in `.cartographer.yaml`. A first push the remote refuses is classified like
  Meridian's sync does: a refused author names that author and the identity to set (with Meridian
  identity, `commit --amend --reset-author --no-edit` re-authors the kept scaffold), a protected branch
  says so only when the remote's reason names one, any other decline by the remote's own rules quotes the reason and names `kb reauthor` and the branch protection (D100011) (a bare decline over commits with the fallback identity and none configured is worded as an inferred
  identity refusal naming the protected branch as the other cause, as the sync does, #2158; there the block keeps the re-authoring lines), a protected branch the remote's reason names also drops the re-authoring lines from the closing `Finish it with:` block, which offers the push alone (#2880), and only otherwise the hint is about authentication.
- **Workspace.** `--workspace <repo>` is passed through to `connect --workspace` (D193): the KBs are confined to that repository instead of every directory.
- **A KB that groups others** (`contains`, [deployment.md §Example: native local service](deployment.md#example-native-local-service-launchdsystemdcronscheduled-task-auth-off-single-client)). When the remote is a KB to clone, or a mounted one whose tree was never listed, the probe also reads its `contains` (a read that fails says nothing). On a terminal setup asks `This KB groups N other KB(s); look for them? [Y/n]`; otherwise, or with `--yes`, it prints the `kb clone <url> --tree` command. Yes, or `--tree`, makes the KB step `kb clone --tree`, which lists the KBs and asks its own questions; the plan and `--dry-run` say so. With `--yes` or no terminal it gets `--yes`, which accepts the KBs of the root's group only. Its exit 3 does not stop setup. The agents with no binding are bound to the root alone. `--workspace <folder>` also gets the KBs below the root, read-only (`workspace bind --subtree`, after `connect`; a binding the folder already had is left as it is); without it, the last lines give the command.
- **Plugins.** `--plugin <source>` (repeatable; a git URL, optionally `@<ref>`, or a folder) installs a plugin
  before the agents are detected, and `--approve-plugins` approves the ones installed by this run after printing
  what each runs; without it nothing is approved ([plugins.md §Onboarding](plugins.md#onboarding-setup-and-connect)).
  A plugin may bring the agent client `setup` then connects.
- **KB binding (D190).** `--kb` is passed through. Without it: one KB binds itself; agents that
  already carry a binding keep it; a KB this run adds next to existing ones is bound alone (the
  narrowest choice); otherwise, with two or more KBs and nothing to go on, an interactive run
  asks with the same picker as `connect` and a non-interactive one exits 2 naming `--kb`. The picker
  has one extra choice, "all of them, and the ones mounted later", which records `kbs: all` (the
  provider follows the server); ticking every KB records the list. The plan says what will be bound: `every mounted KB, and the ones mounted later` for `--kb all`, the one KB's name with `(one added later needs ...)` when it binds itself, and `every mounted KB` only when none is known. With `--workspace` the folder's binding is a list that follows nothing: `--kb all` reads `every KB mounted now`, and both forms name `cartographer workspace bind` and say that it replaces the folder's binding.
- **Refusals, all before any change:** no `git` on `PATH` (2.43 or later is required, D2038); a client already pointed at a
  non-loopback server (setup provisions a local one — `connect` is the command for a remote
  server); no remote and no mounted KB in a non-interactive run; no agent detected and none named.
- **A service that demands a token stops setup before `connect` (D268).** The agents setup
  configures reach the local server with no token, so a service answering 401 would fail them one
  by one (`sync_pull: … unauthorized (401)`). That happens when a `CARTOGRAPHER_TOKENS` exported
  for another server reaches the service's environment under a `server.yaml` without `auth.mode`
  under a `server.yaml` that does not pin it; a config `service install` generates pins `mode: "off"` for a
  loopback address (D268). The error names the variable (saying whether it is set in the current shell,
  and `CARTOGRAPHER_AUTH` if that forces auth on), the config file to add `auth: {mode: "off"}`
  to, and `service restart`; exit 1, and the rerun resumes at the agents.
- **Bindings and the server URL.** A KB this run adds is bound only to the agents that have no binding yet
  (two `connect` runs: the unbound ones get `--kb <new>`, the bound ones are connected without `--kb`, so
  `connect` does not reset what they have); the plan names what each agent receives. When Compass has no
  URL yet setup passes `--server-url` for the local service's own address (a service installed with
  `--http` on another port included); a loopback client URL on a different port than the service is a
  plan-time refusal (exit 2, nothing changed). The plugins step writes the client config with that address as `servers[].url` when no config file exists yet (`seedSetupServerURL`), even when the agents step is skipped.
- **Service backend (D1682).** The plan line names how Meridian is kept: `systemd`, `launchd` and
  the Scheduled Task say "starts at login, no admin rights"; `cron` says "starts at boot, checked every
  5 minutes". A server already answering a well-formed `/health` on the configured address (the default
  one when there is no config yet) is **kept** even with no installed service ("already answering ...
  not managed by Cartographer"); anything else on the port is not one of ours and falls through to the
  install, which fails at bind with Meridian's own message. With no systemd user manager, no usable
  `crontab` and no answering server, the plan fails: exit 2, nothing created, the message gives the
  manual route (`service install --config-only`, then `serve --config ... &` hooked into the init, then
  `setup` again). A kept hand-started server cannot be restarted by setup: after a KB create or clone
  setup stops with exit 1 asking for a restart by hand. The failure hint names only commands that
  work on the backend (the cron log paths, not `journalctl`).
- **Readiness.** Before the agents step setup waits (up to 5 minutes, a first clone of a large KB takes that
  long) until `/health` stops reporting `bootstrapping` — a server answers 200 while it clones — and the
  verify step uses the same condition, so "set up" is never printed over a server still loading its KBs.
- **Interactive** (a TTY, no `--no-input`): asks for the remote when none is mounted — blank means
  a local-only KB, confirmed explicitly (D134) — then which of the detected agents to connect, prints
  the plan and asks `Proceed? [Y/n]` (skipped by `--yes`). `--dry-run` prints the plan and exits 0.
- **Exit codes:** 0 set up; 3 every step ran but an agent is partially or not connected because a destination is a symlink, or a client config file is not valid JSON or TOML, or a client config file was changed by another process while it was being updated twice in a row (the line says to run again; nothing was written), or because the KB holds a skill or hook whose file path the client refuses (`connect`'s exit 3: setup names the agents and what was skipped instead of "Cartographer is set up."; its closing line gives the symlink / `allow_symlinks` hint only when a symlink refusal happened; a client config file that is not valid JSON or TOML has its own line naming the file and saying to fix it or move it aside, in `connect`, `sync`, `disconnect` and `reconnect` alike (`disconnect` and `reconnect` keep that provider connected), for a refused artifact says the KB holds an artifact this client refuses, for a copy that could not be written says so, for an MCP entry refused for a corrupted marker block says to fix the markers by hand (as the status line of `connect` does), and gives no advice for an unknown cause); 1 a step failed (whatever code the step itself returned: the service and the KB may exist by then) or the operator cancelled; 2 usage, preflight or
  choice error (nothing changed). A failed step prints `Setup stopped at …`; a rerun skips what is
  done. On Linux a freshly installed user unit without lingering gets the `loginctl enable-linger`
  hint (systemd only: cron has no logout problem). The run ends on the Atlas URL and on restarting the agent sessions.

```bash
cartographer setup                                                  # interview, plan, confirm
cartographer setup --remote git@github.com:me/wiki.git --agents claude --yes --no-input
cartographer setup --no-remote --name trial --agents codex --yes    # local-only KB
cartographer setup --remote <url> --dry-run                          # the plan, nothing changed
```

The install scripts end a first install on `Next: cartographer setup`. The Homebrew cask cannot
tell a first install from an upgrade, and its caveat names both: `First install: cartographer
setup`, and for an upgrade that the next `cartographer sync` restarts a service running this same binary on the
new version, and that a service running another binary is switched only by `cartographer
upgrade-repair` (sync prints a line naming it, D1321). Bare `cartographer` prints the same hint on its `next` line while a loopback server has no service
behind it or answers with no KB mounted.

### `cartographer agents`

Lists the supported providers, whether they are installed on the machine and whether they are
connected (recorded in the Compass state file `.cartographer-state.json`, beside the machine-wide `~/.cartographer.yaml`).

`internal/agents.Detect` probes, in this order, and stops at the first match; the heuristic that
matched is reported in the DETECTION column, and as `detected_by` in JSON
([D224](decisions/D224-detection-records-which-heuristic-matched.md)):

1. `binary` — any of the provider's binaries in `PATH` (Kiro ships as `kiro` from the IDE and `kiro-cli`
   standalone). On Windows `exec.LookPath` honours `PATHEXT`, so this is where a client installed
   normally is found;
2. `config-dir` — a known configuration directory under the home directory (`~/.copilot` is also what
   detects VS Code's Copilot harness, which creates it on first use; no VS Code directory is probed,
   [D1864](decisions/D1864-copilot-vscode-client.md));
3. `env-config-dir` — a configuration directory anchored at an environment variable, for a location no home-relative
   path can express — today `%APPDATA%\opencode`. An entry whose variable is unset is skipped, so
   declaring one costs nothing on a platform that does not define it;
4. `app-dir` — an application-installation directory declared for this GOOS. Only a confirmed location is
   declared: `/Applications/Kiro.app` and `/Applications/Antigravity.app` on darwin, nothing on
   Windows, where the CLI on `PATH` is the detection that matters and an unverified install path
   would only invent evidence ([D216](decisions/D216-the-client-half-reaches-parity-on-windows.md)).

```bash
cartographer agents
```

```
PROVIDER   INSTALLED  CONNECTED  DETECTION   EVIDENCE
claude     yes        no         config-dir  /Users/u/.claude
codex      yes        yes        binary      /opt/homebrew/bin/codex
kiro       no         no         -           -
fork-cli (plugin team, base crush)  yes  no  binary  /usr/local/bin/fork-cli
```

A provider a plugin declares (`providers/<id>.yaml`, [plugins.md §Providers](plugins.md#providers)) is listed after
the built-ins, its PROVIDER cell labelled `<id> (plugin <name>, base <base>)`. It is probed as its base is (a binary
is looked up under the base's name) and one whose plugin is not active is never reported installed.
A connected provider of a plugin that is out of range, not fetched or modified is not registered: `status` lists it as `[<provider>] skipped: <reason>` (JSON: `state: "skipped"` and `skipped`, additive) rather than leaving it out ([plugins.md](plugins.md)).

An artifact the client leaves out for a requirement it does not meet (an unset `env:NAME`, another `os:`, a program not on `PATH` (`bin:NAME`)) is shown by `status` as the same `[<provider>] skipped: <artifact> requires ...` line `sync` prints; it is not drift and the exit code does not change, and the JSON snapshot does not carry it ([sync.md](sync.md) `requires`).

A cell the resolver left out (a symlink not listed under `providers.<provider>.allow_symlinks`, a path outside its root) is not silent: `sync` and `connect` print `[<provider>] warning: cell left out: <reason>` once per run, `status` prints it under the provider's row, and `doctor` reports a `plugin-provider` warning ([plugins.md §Resolving](plugins.md#resolving)).

The distinction the column carries is the one `INSTALLED` cannot: `binary` is a client that is
on the machine now, while `config-dir`, `env-config-dir` and `app-dir` are
directories, which a client that was removed leaves behind. `INSTALLED` — and therefore which
providers a bare `connect` or `connect all` targets — is unchanged: it is still true for any
match ([#305](https://github.com/BeppeTemp/cartographer/issues/305)).

### `cartographer connect [provider|all]`

To a local server without authentication, `connect` also writes the user's git identity (`git config user.name`/`user.email`)
into `git.identities.default` of the server file when it has none, and prints the missing identity when there is no real
one (`status` prints it too): see `deployment.md` (D1974).

**Windows with WSL** (`deployment.md` §Windows with WSL). Each side's `connect` provisions only its own home: the Windows binary `%USERPROFILE%`, the WSL binary the distro's `$HOME`. On Windows, after a connect to a loopback server that answered, with no WSL marker and no native `\Cartographer\Serve` task, the running distro whose `cartographer service status` exits 0 is recorded in the marker (`server: WSL distro <d>`); only running distros are asked, a machine without WSL, one with no running distro and one with a marker already set hear nothing, and any other exit that records nothing prints one stderr line `note: WSL server owner not recorded: <reason>` (native Serve task registered; `<distro>: service status failed (<error>)`; marker not written; wsl listing failed). When the loopback server does not answer and a distro has cartographer, the native install is not offered: the hint is `cartographer service install --wsl <d>`. With the marker set, an explicit `http://[::1]:<port>` URL is refused (exit 2): WSL forwards `127.0.0.1`, not `[::1]`. In WSL with Windows interop, a connect ends with one line pointing the Windows agents at `cartographer connect` in PowerShell; it never runs the Windows binary.

Generates the MCP config (HTTP transport only), materializes artifacts via `sync_pull` (the full
kind×provider matrix is in `sync.md` §Kind × provider matrix; combinations with no known
destination go to `unsupported` and are filtered upstream), and writes/updates `.cartographer.yaml`. If the
server is unreachable, the MCP configs and `.cartographer.yaml` are still written; materialization
is **deferred** (warning, exit 0) — it must be completed with `cartographer sync` once the
server is up. A transport failure (dial, DNS, timeout) defers as "server unreachable"; an `https://` URL a plain-HTTP server answers is not unreachable: `connect`, `sync`, `status` and `doctor` say the server speaks plain HTTP on that port and name the `http://` URL to use; any other answer that is not a rejection (a 404 or 5xx from `/health`) also defers, worded "Meridian did not serve the skills", and probe messages say "Meridian answered but the probe failed" for it; a server that answers 401/403 fails `connect` (exit 2) naming the rejected token and where it came from, and a signature error fails it naming the KB, in both cases without saving `.cartographer.yaml` (#1299). A provider whose destination the symlink guard refuses ends `partially connected` or `not connected` and `connect` exits 3 ([§Symlinked config files and directories are refused unless listed](#symlinked-config-files-and-directories-are-refused-unless-listed)). Materialized hooks are also **automatically registered** in the
provider's native mechanism (`settings.json` / `config.toml` / JS plugin — `sync.md` §Agents and
hooks); `connect`/`sync` print an info line for each one. `connect`, `sync` and `upgrade-repair` also remove the
scheduled headless doctor job an earlier release installed, printing one line when there was one:
Cartographer never starts an agent by itself (D704), except a Surveyor the operator has configured and deployed (D1258, [the Surveyor](deployment.md#the-surveyor-a-third-role)). `sync` matters after a Homebrew upgrade, which
runs neither of the others; `doctor run|schedule|unschedule|status` fail as unknown arguments.

**Token file (D699).** With `servers[].auth: true` and a `servers[].token: ${NAME}` reference (the default is `${CARTOGRAPHER_TOKENS}`),
`connect` (so `reconnect` and `setup`) also copies the token to a `.cartographer-token` file next to `.cartographer.yaml` (`0600`, atomic, never through a symlink), because the sync
timer runs without a login shell's exports. The environment variable stays the source
whenever it is set; rotate it and run `cartographer reconnect` to refresh the copy. A file readable by group or
others is refused (`chmod 600` fixes it). `disconnect` removes it with the last provider; `reconnect` keeps it.
The file is what an unattended run reads when the variable is absent. A **literal** `token: <value>` needs
no copy and no variable: `.cartographer.yaml` is then written with mode `0600` and `connect` writes no
token file; the agents' MCP entries can only name a variable, so they reference `$CARTOGRAPHER_TOKENS`
and never carry the literal (nor does any provider file). A literal token therefore reaches the agents only if
`$CARTOGRAPHER_TOKENS` is exported in the environment that starts them, and `connect` and `sync` print a warning
saying so; for agents that should work without it, use a `${NAME}` reference. A token is never put on a command line (`--token-env` takes a variable name,
no flag takes a value) and never printed.

**Where the token goes.** Every client request that carries the bearer token (MCP calls, the usage, settings and heartbeat reports, `reindex`, `kb repair`, `kb secrets`, the Surveyor's ping, the stdio bridge's forwards) is preceded, once per client, by an anonymous `GET /health` that must answer as a Cartographer server (`status` `ok` and a `version`; a bootstrapping server counts); otherwise the request is not sent and fails with "does not answer as a Cartographer server". The check sits in the client where the `Authorization` header is set (`MCPClient`, `Bridge.authorize`), so a new caller cannot skip it. It is not authentication: any listener can forge that shape. The trust in the destination is the configured `server_url`; the check only stops the token going to a program that merely holds the port.

**Multi-KB servers (D92).** One entry per KB holds only for a server with no `routed_path` in `/health` (§One routed entry). `connect` reads `GET /health` before emitting MCP
configuration: anonymously first, then with the token once that answer is a Cartographer server's (`version` present), never before, and with no redirect followed (a scoped token sees only the KBs it reads, D1096; a listener that is not a server, or a proxy that refuses the anonymous `/health`, never receives the token). With one mounted KB (or an older single-KB server that omits
`kbs`) it keeps the compatible single entry, `<server_name>`, pointed at the
bare `/mcp` URL. With two or more KBs it writes one entry per KB, named
`<server_name>-<kb>` and pointed at `/mcp?kb=<kb>`, and records that KB list in
`.cartographer-state.json` (`known_kbs`). `sync` repeats the enumeration: it adds new
entries, removes entries for disappeared KBs, and performs the bare↔suffixed
rename on one-to-many transitions. If Meridian cannot be reached, it leaves
the MCP entries and `known_kbs` untouched and warns; run `sync` again once it is
up.

**Kiro subagents (D195).** Kiro receives KB subagents as JSON configs in
`~/.kiro/agents/` (and `.kiro/agents/` in workspace scope), which `kiro-cli agent
list` reports as Global/Workspace and the built-in agent delegates to through its
`use_subagent` tool, selecting by `description`.

**Kiro hooks (D300).** KB hooks and the bootstrap hook reach Kiro as entries of
`~/.kiro/hooks/cartographer.json`, a standalone hook file Cartographer owns whole,
with their files in `~/.kiro/hooks/cartographer/<name>/`. They fire only in
`kiro-cli chat --v3 --tui`, so `status` reports `hook n/m (fires in kiro-cli chat --v3
--tui only)`. `connect`, `status` and `doctor` keep advising the scheduled timer for
Kiro, naming that limit rather than calling it hookless; `status` stops repeating it once
`connect` or `reconnect` has shown it (D320, `sync.md` §Detection and triggers). Nothing is written into a
Kiro agent config and `chat.defaultAgent` is never set (`interoperability.md` §Kiro
hooks).

**Read-only profile (D1184).** `connect <provider> --access read-min` writes that provider's entry as `<server>/mcp/routed[?kbs=…]&access=read-min&provisioned=1`: the connection is read-only and lists a minimal tool set instead of the full one, for an agent that only reads (`control-plane.md` §MCP API). The value is saved in `providers.<provider>.access` with `providers.<provider>.tools: minimal` for the providers of that run, which is not a KB binding (the provider keeps receiving the KBs it received), and a later bare `connect` or `sync` keeps it; clearing it is editing the keys out of `.cartographer.yaml`, then `sync`. Two refusals name the fix: a server with no routed endpoint (or that did not answer), and a provider with a workspace binding, whose bridge does not carry the profile (`workspace unbind` it first). A provider that has the profile never gets the bridge: `workspace bind` refuses it, and bindings it gains otherwise (derived ones) are ignored, with a warning from `sync`, while it keeps its HTTP entry. The interactive form does not offer it.

**Workspace scope (D193).** `cartographer workspace bind <provider> <path> --kb <name>…` moves a
provider from one machine-wide catalogue to one projection per bound repository: the KBs land in
that repository's own project-local directories and nothing KB-sourced is written under `$HOME`. `connect --workspace <repo>` makes the same choice at connect time, which is the only moment
it is free — a provider-global connect materializes every selected KB into `$HOME` first, and moving
them afterwards is a migration. `workspace unbind` removes the declaration and the next `sync`
prunes what was projected there (`workspace unbind <provider> --all` removes every explicit binding of the provider and returns it to the global scope even when KB-derived bindings exist; a single-path unbind of the last explicit binding keeps the scope while derived ones remain and prints a note); a path never bound for that provider is an error (exit 1). `workspace bind` refuses a provider that is not connected (`<provider> is not connected`, exit 2, as `client bind` does), dedupes `--kb` and,
like `client bind`, refuses a KB Meridian does not mount when Meridian answers with its list (exit 2); with Meridian unreachable it warns and binds. For Codex, `workspace bind codex <path> --kb <name>… --trust` also records the
folder as trusted in `~/.codex/config.toml`, so the projection is not born `inactive` (one explicit, narrow
write; without the flag `bind` prints the line to add; `unbind` and a derived binding never touch it; refusal
cases and the exact rules in `sync.md` §Workspace scope, [D1074](decisions/D1074-workspace-bind-codex-trust.md)). Binding `$HOME` itself is allowed, but warns on stderr that everything the KB distributes then reaches every session of the provider (exit 0, binding saved). A binding also scopes the **tools** in every client, with no file
written into the workspace: `sync` writes the provider's global MCP entry as a local stdio bridge,
`cartographer mcp --provider <p> [--dir <folder>]` (the folder defaults to the working directory), which serves only the KBs of the folder the session runs in. With several servers it sends each call to the KB's server with that server's token alone, after its own `/health` check, merges their tool lists and instructions, requires `kb` when the session spans servers, and refuses a bare name two servers serve
(deepest binding wins; an unbound folder, `$HOME` included, gets the provider's default set
**read-only** and no KB artifact (D1018), or read-write when `unbound_access` (`defaults.unbound_access` or the provider's own) says `write` (#1356, still no artifact); `--no-kb` means no KB, never every KB). `knowledge_bases.<kb>.access: read` holds in every folder: the bridge carries it (D1409). It is a scope filter, not a security boundary: hard isolation needs a per-workspace
token (D44/D45). Artifacts stay opt-in per scope (above). `workspace resolve [<path>] [--provider <p>]` shows which
binding wins for a folder (for one provider, or each; a `cli`-mode provider is labelled `MCP mode: cli`, since `cartographer call` runs the bridge for it and its bindings narrow it), says when it is derived from a KB's `paths.yaml` (D1019), and, for one that no binding covers, prints `access: read-only (default)`, `access: read-only (unbound_access)` or `access: read-write (unbound_access)`; the transversal KBs of a workspace-scope provider (`client kb --transversal`, `docs/sync.md`) come on their own `+ <kb> read-only (transversal)` line. `workspace unbind` on a binding derived from a KB's `paths.yaml` only prints the note and exits 1: it saves nothing. `--instructions local|tracked|none` (default `local`, stored on the binding; any other value is a usage error, exit 2) says where the instructions block of the folder goes (`sync.md` §Workspace scope); a re-bind without the flag stores `local` again and the bind prints the old and new mode and the file the block leaves. `connect --workspace` keeps the mode of a folder already bound. `status` and `workspace list` show `local` and `none`; the printed `workspace bind` commands carry a mode other than `local`; `doctor` reports `instructions_tracked` for a tracked file that holds the block, with the command that takes it out or how to remove it by hand. A derived binding applies only after `workspace accept <path> [--kb <kb>[,<kb>...]]` (or `workspace accept --all-pending`, never implied): the consent is recorded for the declaring KB, the path and the clone's remote in `workspace-consent.json`, `accept` records only the KBs and dependencies a sync listed (`not accepted: <kb> … newly pending` otherwise); `workspace reject <path>` forgets it (files already projected stay, no longer updated; a clone whose origin stops matching the declared remote is unbound and its projected files pruned, as before), and `workspace list` and `status` list the pending ones with the KBs that would come along by lineage and the accept command (`docs/sync.md`, D2585). `workspace bind --kb` with no value, and a provider name `list` or `resolve --provider` does not know, are usage errors (exit 2). So is `workspace accept` with no path, or with both a path and `--all-pending`: it prints its own two forms, not the whole `workspace` usage. `workspace bind … --worktrees` records the opt-in to the repository's linked git worktrees on the binding (`worktrees: true`; a rebind without the flag turns it off; the bind prints `(and its linked worktrees)`, `workspace list` shows `[worktrees]`); `sync` then projects into each linked worktree, prunes the vanished ones silently and `status` lists them (`docs/sync.md`, the Linked git worktrees paragraph). `workspace bind … --no-lineage` or `--exclude <kb>[,<kb>...]` opts the binding out of the KBs its own KBs depend on (lineage, `docs/sync.md`): the first follows no relation, the second leaves the named KBs out (a name the server does not mount is refused like a `--kb` one) and removes nothing the binding names itself; a rebind without them turns them off, `--exclude` naming a KB also given to `--kb` and `--no-lineage` with `--no-kb` are usage errors (exit 2); `--exclude` also keeps a declared trade or transversal KB out of the folder, so it is accepted with `--no-lineage` and with `--no-kb` (a closed folder still receives trade artifacts), and `workspace resolve` prints `withheld here: trade-kb (trade)` for each such KB (the provider's user-level block still names such a KB: the folder's managed block carries one line telling the agent to ignore it there, an instruction and not enforcement, `docs/sync.md`), and the bind line adds `(and core-kb by lineage)` when the stored lineage knows it, else `lineage is computed by sync`. Every `workspace bind` command `status`, `doctor` and the Codex trust hint print names the own KBs only and repeats the options. `workspace list` and `resolve` name each lineage KB with the KB it came from (`+ core-kb (lineage of client-kb)`, `lineage: core-kb from client-kb (opt out: …)`), and `[no lineage]` / `[exclude core-kb]` mark a binding that carries them. `workspace bind … --subtree` records `subtree: true` on the binding (a rebind without the flag turns it off; with `--no-kb` it is a usage error, exit 2): the folder's session also reads, read-only, the KBs its own KBs contain as sync last stored them, with no artifact and no instruction (`docs/sync.md`); the bind line adds `(and N KBs by subtree, read-only: …)` or `subtree is computed by sync`, `workspace list` shows `[subtree]` and `+ client-kb (subtree of team-kb)`, `workspace resolve` names them on a `+ client-kb read-only (subtree…)` line, and the printed `workspace bind` commands repeat the flag. `workspace bind … --isolated` records `isolated: true`: the folder gets the binding's own KBs only, with no lineage, subtree, trade or transversal KB and no skill projected from an ancestor, and the bridge asks the server for an isolated session (`isolated=1`) and serves no tool until the server confirms it (an older server serves none: upgrade it). Isolation is not an access control: it narrows what the server says, not what the token can do (D2769). It excludes `--no-lineage`, `--exclude`, `--subtree` and `--no-kb` (usage errors, exit 2) and is refused (exit 2, with the reason and the remedy) for a provider that does not use the bridge, one with an access profile or with no routed endpoint recorded by `sync`, since its HTTP entry would give the folder the provider's whole set; an isolated binding found in that state anyway is reported by `sync`, `status` and `doctor` as `isolation not enforced: <provider> does not use the bridge (…)`, a warning that changes no exit code. The folder's managed block starts with one line naming the own KBs (`This folder uses only …`), kept in a tracked file too; the provider's user-level block is not per folder and still holds a trade or transversal KB's instructions, which that line tells the agent to ignore there (an instruction, not enforcement). `workspace list` shows `[isolated]`, `workspace resolve` says what the folder gets, and a rebind without the flag turns it off; an older client ignores the key. In a folder with several bindings (a client that sends roots) the strictest wins: one isolated binding makes the whole session isolated, and the own KBs of the other bindings stay while their lineage, subtree, trade and transversal KBs go. `workspace list` shows the bindings, with `[gone]` next to a
directory that is not there any more and `[derived: paths.yaml of kb-a]` next to one a KB's declared repository implies, then the declared repositories with no local clone (D737, `sync.md` §Workspace scope). `status` and `sync` check the bound remote first: a bound directory the process cannot read is reported as `bound directory cannot be read` with the fix (on macOS grant the process access, Files and Folders or Full Disk Access; elsewhere check the directory's permissions), never as `git remote changed` (#2105). The probe waits at most 10 s (then 500 ms once one has timed out), so a read that never answers is reported as `no answer after …` (on macOS a privacy prompt may be waiting; elsewhere an unreachable network or removable mount) rather than holding `sync` (#2866); a workspace so reported is left out of every later step of `sync`, the instructions-size measurement included (#2873); `status` stops at the unreadable projection and reports it as drift with the cause, so it passes no skip list to that measurement. Limits: the bridge opens no
server-push stream; if `cartographer` is not on `PATH` when `sync` runs, the provider keeps its HTTP
entry with a warning; a client with `roots` in an unbound folder gets a handshake naming no KB.

**`cartographer mcp --url <url> [--token-env <VAR>] [--kb <kb>[,<kb>…]]` (the bridge with no client config).** The flags and variables of `cartographer call` (§`cartographer call` (no MCP), "With no client config") start the bridge with a fixed scope: `--kb` or every KB the token reads, no `--provider`, no plugin, and the server's operating guide in `initialize` (no managed instructions block exists there, so the `provisioned` marker is not sent, D1097). In a fixed-scope run a bad flag, an unreachable server or a server that is not routed exits 2 before the first protocol line; with a config the start-up fails on none of these and each request reports a server that is down or not routed; a config that records no routed path tries the `/health` discovery once at start-up, bounded at 10 s. With a config and `--provider` the run is as before, and `--kb` only narrows.

**`cartographer mcp exec [<server>/]<kb>/<slug>`.** (The target binding below applies from 0.30.1: an older client launches whatever the descriptor resolves to.) Starts the approved `mcp/<slug>.json` of a KB, asking only that KB's server (of several servers, a bare `<kb>` that two list is refused before any request), with its `${VAR}`,
`${secret:<concept>#NAME}` and `${keychain:<service>/<account>}` references resolved into the child's environment: it reads the descriptor and each
secret from Meridian (`secret_resolve` with `reveal`, so an `rw` token that allows secrets (on a `kind: client` token, `secrets: allow`); every start is a
reveal, asking `secret_resolve` with `targets: true` so each name comes with its target in the same read), refuses a descriptor that is not approved or changed since, or that cites a `{{repo:…}}`/`{{path:…}}` placeholder in `command`, `args` or `env_literal` that does not resolve here or resolves to another path than the approved one (the descriptor's own KB resolves it, from the KB's `sync_pull`; the descriptor and that `paths.yaml` are read from the server, but no secret is read before the check passes, and a `paths.yaml` that cannot be read is named in the refusal; the message names the placeholder, the old and the new path and the approve command), or whose `${secret:}` references point at other targets than the approved ones (`secret references changed; approve again`; an approval made before the binding existed says `approved before secret references were bound`) and a server that does not answer targets (`update the server`; a token narrowed to Maps, journals or types fails the resolution with `needs_whole_kb`, since it needs an unscoped rw rule on the whole KB; [D2491](decisions/D2491-secret-ref-binding.md)), and replaces itself with the command
(Windows: a parent that kills the child on interrupt, ends it with the launcher through a job object, and returns its exit code). Nothing is cached: an unreachable
server stops with one line on stderr and starts nothing. stdout is the server's. An `http` descriptor is bridged: stdin/stdout stay the client's, each JSON-RPC line is POSTed to the
URL with the resolved headers (session id and protocol version echoed, JSON or SSE answers one line each, DELETE on EOF), a
transport error on a request becomes a JSON-RPC error (-32000) free of any header value, and so does an answer that is empty, cut, over 16 MiB or not a JSON-RPC response (it names the HTTP status and the media type, never the body; a response with a null id gives that error with the server's message). Only JSON-RPC 2.0 is written to stdout, redirects and plain `http://` to a
non-loopback host are refused. Exit codes: 2 for a usage error or a ref that is not `[<server>/]<kb>/<slug>`, 1 for everything else (not approved, server unreachable, secret refused, cannot start). A `${keychain:}` reference is read on this machine by the system tool, by absolute path (macOS `/usr/bin/security find-generic-password -s <service> -a <account> -w`; Linux `secret-tool lookup service <service> account <account>`, found only in `/usr/bin`, `/usr/local/bin` or `/bin`, never through `PATH`), with an environment of `HOME`, `USER`, `LOGNAME`, `LANG` (and on Linux `DBUS_SESSION_BUS_ADDRESS`, `XDG_RUNTIME_DIR`) and never the token variable; it is stopped after 10 seconds. The reader's stderr is never echoed: a missing tool, a failing status, a timeout or an empty value is an error that names `service/account`, never the value. On any other OS (Windows included) the launch fails with `keychain references are not supported on <os> yet`, before a secret is read; an approval is not refused there ([D2771](decisions/D2771-personal-secret.md)). The launcher keeps the Cartographer token variable for its own calls: the child does not inherit it and a `${...}` naming it is refused; a variable the descriptor sets replaces the inherited one. `sync` writes this entry as below ([D2037](decisions/D2037-mcp-secret-launcher.md)).

**What a client gets for a KB `mcp` descriptor.** "native" is the client's own entry with its `${VAR}` syntax,
"launcher" is `<absolute cartographer> mcp exec <kb>/<slug>` as a stdio entry (no secret, header or URL in the file),
"bridge" the same entry for an `http` descriptor the client cannot give headers to. `${secret:}` always uses the launcher.

| Client | http + `${VAR}` header | http + secret | stdio + `${VAR}` | stdio + secret |
|---|---|---|---|---|
| Claude Code, OpenCode, Antigravity, Crush, Copilot, Pi | native | launcher (bridge) | native | launcher |
| Codex | native (`Authorization: Bearer` only, others dropped with a warning) | launcher (bridge) | native | launcher (`env_vars` lists the token and `${VAR}` names) |
| Kiro, Cline (`SupportsMCPHeaders` false) | bridge | bridge | native | launcher |

The entry names the binary that wrote it. Without a `cartographer` command on `PATH` a descriptor that needs the launcher is skipped with a warning, and so is a descriptor of a plugin (a non-KB source) that needs it: the launcher reads `mcp/<slug>.json` of a KB, which a plugin has none of.

**`cartographer mcp probe [--json] [--timeout <d>] ([<server>/]<kb>/<slug> | <slug>)` (diagnose an MCP descriptor).** For an approved MCP descriptor it reports, without a client, the transport and target, the `${VAR}` references unset or empty in the shell that runs it (a client started from another shell or the dock may see another environment; `${secret:...}` is the launcher's, never listed) and, for an `http` descriptor, a DNS + TCP + TLS dial with a 15 s limit that classifies the failure (`dns`, `refused`, `timeout`, `tls_unknown_authority` with the hint to serve the full chain or set `NODE_EXTRA_CA_CERTS`, `tls_other`). When those pass it runs the session: it resolves the descriptor exactly as `mcp exec` does (`mcpexec.Resolve`: the descriptor read from the server, the approval checked, its placeholders resolved (one that does not resolve is reported as the session's failure), `${VAR}` and `${secret:...}` expanded, in this process), starts the command or reaches the URL with the resolved headers, runs `initialize` and `tools/list` within `--timeout` (default 20 s) and prints the protocol, the server and the first 10 tool names. A stdio child that exits before answering reports the last 20 lines of its stderr, with every resolved value replaced by `<redacted>`. A network or TLS fault met by the session keeps its class (exit `4`/`5`). A bare `<slug>` works when one KB ships it. Values are never printed. With a per-KB `server_url` (`/mcp/<kb>`) the probe pulls only that KB and appends no `?kb=`. Exit codes: `0` ok, `1` the server is not usable (the descriptor cannot be resolved, `initialize` or `tools/list` failed, the child died), `2` usage error, descriptor not found, ambiguous or not approved, `3` unresolved `${VAR}`, `4` network (DNS, refused, timeout), `5` TLS. A descriptor with `requires: <label>` whose host did not answer (dns, refused, timeout) reads `needs <label>: <host> did not answer` and sets `needs` in `--json`. `--json` prints one stable object. Why: [D2042](decisions/D2042-mcp-probe-and-requires.md).

**`cartographer call` (no MCP).** For an agent that has a shell but cannot use MCP,
`cartographer call --provider <p> <tool> [key=value…] [--json '<object>'|-]` sends one stateless
`tools/call` and exits; `--list` prints `name<TAB>first sentence` per tool, `--describe <tool>` the
description and input schema (`--describe a,b` several tools at once: one JSON array in the order asked,
one `tools/list`; an empty, repeated or unknown name is exit 2 with nothing on stdout). `--describe` also finds the
advanced tools `--list` does not show ([control-plane](control-plane.md), marked **[A]**), against a server of this
version or later. It drives the same bridge as `cartographer mcp`, so the scope is
identical: the provider plus the working directory (`--dir` overrides it), with the unbound read-only
default and `knowledge_bases` access. A value that parses as JSON (`limit=5`, `ids=["a"]`, `title="2026"`)
is passed typed, anything else as a string, then retyped by the tool's input schema (one `tools/list`,
fetched when the call has `key=value` words, again with the advanced tools when the
name is not in it): a `string` property keeps the raw text (`query=2026`,
`query=null`), an `array` property wraps a value that is not an array (`where=status=open`); a key the
schema does not declare, or a bridge that cannot list tools, keeps the parsed value. `--json` takes an
object (`-` reads stdin, 16 MiB) and stays verbatim; a key given twice, in pairs or with `--json`, is a
usage error. No other client-side validation: Meridian's own error is what the agent reads. An unknown
`--provider` and a `--dir` that is not a directory are refused before the bridge starts (exit 2).
Flags: `--output text|json` (`json` is the raw MCP result),
`--timeout` (default 5m, bounds the whole invocation), `--verbose` (print the bridge log on success too). With several servers in the file, `call` and `watch` use the one that serves the named KB (`<server>/<kb>` names it; with no KB, or a bare name several serve, the first that fits; a tool that writes refuses instead, asking for `kb=` or naming each spelling), with its token only, and say `server: <name>` on stderr; a `--batch` without `--kb` does so line by line, naming each server once. `kb repair`, `kb secrets init` and `reindex` take `--server <name>` and otherwise follow the KB they name.

**With no client config.** `call` also runs with no `.cartographer.yaml` and no `--provider`, for a CI
job or a script: `cartographer call --url <url> [--token-env <VAR>] [--kb <kb>[,<kb>…]] <tool> …`. The
server is `--url`, or `CARTOGRAPHER_SERVER_URL` when no config file exists; the precedence is flags,
then environment, then config, with one exception: the environment URL is ignored when a config file
exists (it seeds a first `connect` only, D64), so a different server there needs `--url`. In this
fixed-scope run the config is not read at all, so a broken file never blocks it. `--kb` names the KBs
(else every KB the token reads), read-write as far as the token's rights allow, and takes no `all`.
`--token-env <VAR>` names the variable that holds the bearer token and is the only way one is sent: a
token flag does not exist, a value that is not a variable name is refused without being echoed, an
empty variable is an error, and `CARTOGRAPHER_TOKENS` is never read implicitly (on the server it is the
whole token table). A 401 with no token says to pass `--token-env <VAR>`. An unset `--token-env` variable says the flag takes the NAME of a variable and, when the argument is 24 characters or more, that it looks like a token value (never printed); `connect` says the same before it runs. `--ca-file` and
`--allow-insecure-http` (or `CARTOGRAPHER_CA_FILE`, `CARTOGRAPHER_ALLOW_INSECURE_HTTP=1`) are as for
`connect`; the https rule is the same, and `--url` with a `kb` query parameter or a password is refused.
The routed endpoint is learned from `/health` when the config records none (this also serves a
hand-written config), in memory. With a config, `--token-env`, `--ca-file` and `--allow-insecure-http`
apply to that run only, and `--kb` only narrows the folder's KBs: a name outside them is exit 2 naming
the folder's KBs, and the read-only default, an `access: read` KB, a trade or transversal KB and an
exclusion all stay. Nothing is written in either mode: no config, state, token file, provisioning or lock;
no plugin is loaded in a fixed-scope run. No server anywhere and no `--provider` prints the usage; a
`--provider` with no server is `no server: pass --url, set CARTOGRAPHER_SERVER_URL, or run cartographer connect` (exit 2).

`--instructions` prints what the server sends an MCP client at `initialize` (`result.instructions`;
`--output json` the raw result). The bridge normally declares its session provisioned, and the server
then withholds the operating guide (D1097); this mode asks for it (`Bridge.Guide`), as a client with no
managed instructions block would. An empty guide is exit 2; a folder bound to no KB prints the bridge's
own answer.

`--batch -` runs many requests through one bridge: JSON lines on stdin (`{"tool": "<name>", "arguments":
{...}, "id": <any>}`; `arguments` and `id` optional, any other key is an error), one JSON result per
non-empty line on stdout, in input order and as soon as each is ready. Arguments are sent verbatim (no
`key=value` words, no schema fetch). Requests run one at a time, so a write is seen by the read after
it; a result line has `line` (1-based, blank lines count), `id` (echoed), `tool`, `ok` and `text`
(`--output json`: `result`) or `error` = `{code, message}`, `code` being the exit class a single call
would have (1 the tool or its arguments, 2 anything else). A failing or malformed line yields its error
and the batch continues; the exit code is the worst class among the lines, 2 also when the batch stopped
early (a line over 16 MiB, `--timeout` or an interrupt: the line in flight and the next one read get a
code-2 result, the rest of the input is not read). An input with no request is exit 2 and starts no
bridge. Scope, token, author rule and plugin tools are those of a single call; a plugin's tools work in a
batch. `--batch` excludes a tool, `--json`, `--list`, `--describe` and `--instructions`.

| Exit | Meaning | Output |
|---|---|---|
| 0 | the tool succeeded | text content on stdout |
| 1 | the tool returned `isError`, or Meridian answered "invalid params" (JSON-RPC -32602 for a bad argument) | its text on stderr, nothing on stdout |
| 2 | usage, no client configuration, unusable token, no KB in scope, transport, server too old for read-only, HTTP 401, any other JSON-RPC error (an unknown tool included), timeout | `Error: …` on stderr |

**`cartographer docs` (the documentation of this version).** The binary embeds the documentation of its own
commit as a KB (`README.md`, `CONTRIBUTING.md`, `docs/**`; generated by `internal/docskb`, name
`cartographer-docs`). `cartographer docs <tool> [key=value…] [--json '<object>'|-]`, `--list`,
`--describe <tool>[,<tool>…]` and `--batch -` behave as in `cartographer call` (same typing of
`key=value` words, same `--output`, `--timeout`, `--verbose` and exit codes 0, 1, 2), but the tools are the
nine of the read-min profile (D1184) run in this process: no provider, `--dir`, server, network, client
configuration or mount, and a write tool is refused `read_only_profile`. The start is
`cartographer docs graph_context query="<question>"`, then `cartographer docs concept_read id=<id>`; with no
argument it prints that usage (exit 0). It is not write-free like `call`: the KB opens on a directory and the
tools keep state beside it, so each invocation materializes the tree in a private `cartographer-docs-*`
directory under the OS temp directory (never `$HOME`; works with a read-only one), removed on exit;
leftovers of a killed process older than 24 h are swept by age. `cartographer docs export <dir>` writes the
KB tree into a missing or empty directory (exit 0, prints the file count; a non-empty directory is exit 2).
Links to code in the generated pages point at the repository at the build's release tag, or `main` for a
build that is not one.

`--batch`: the worst class among the lines; the per-line codes are in the result lines.

**The command writes no file anywhere** (no cache, log, lock or audit file, `$TMPDIR` included; a batch and `--instructions` too) and
works with a read-only `$HOME`: it only reads the client configuration and the token. The bundled
`cartographer-cli` skill, which teaches this command, is filtered out of every provider's manifest
client-side unless the provider reaches Cartographer through the command; no built-in provider does
today.

**From a script or a job.** `call --batch -` is the client for code that reads or writes a KB without an
agent: no JSON-RPC, no `initialize`, no session header to handle, the token read from the client
configuration, the scope and the author rule of the bridge. What it needs is a connected client, so a job
runs `connect` once with a token of its own (§Headless hosts, CI and agent containers); the provider
named there is the one every `call` names, and `connect` also writes that provider's files, which a job
that runs no agent ignores. A hand-written `.cartographer.yaml` is not enough: the bridge reads the
server's routed endpoint from the state `connect` records, and fails without it (`sync` does not record the endpoint for a client with no agent connected). The KB is the `kb`
argument of each line, as on any routed connection, and a write is authored as the client's identity for the
KB (`knowledge_bases.<kb>.identity`) or the git user of the folder; without either, as the KB's
`git.identities`, else the token's `id`. Two shapes:

```bash
# one shot: todo.json is [{"id": ..., "hash": ...}]; one result line per request, in order
jq -c '.[] | {tool: "concept_patch", id: .id, arguments: {kb: "kb-a", id: .id, if_match: .hash, frontmatter: {status: "done"}}}' todo.json \
  | cartographer call --provider codex --batch - --output json > results.jsonl
```

```python
# a long-running process: one bridge, a request written, its line read back
p = subprocess.Popen(["cartographer", "call", "--provider", "codex", "--batch", "-", "--output", "json",
                      "--timeout", "8h"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
def call(tool, args, rid):
    p.stdin.write(json.dumps({"tool": tool, "arguments": args, "id": rid}) + "\n"); p.stdin.flush()
    return json.loads(p.stdout.readline())   # {"line", "id", "tool", "ok", "result" | "error"}
```

Results come back one line per request as soon as each is ready, so the second shape works as a
coprocess; `--timeout` bounds the whole invocation (5 minutes by default), so a long-lived one sets it.
With `--output json` a line's `result` is the raw MCP result: the tool's answer is the text of its
`content`, JSON for the tools that answer JSON. A failing line does not stop the others: check `ok` on
each and the exit code at the end.

**`cartographer watch --kb <kb>` (follow a KB live).** One line per changed concept, from the KB's event
stream, with the server and token of `cartographer call`: [api](api.md) §Following a KB from a shell.

Existing configurations are untouched: the scope is per provider, absent means the historical global
catalogue, and no upgrade changes it. Full rules, the project-local destination matrix, the
repository-hygiene guarantees and the providers that cannot be scoped at all → `sync.md`
§Workspace scope.

**One routed entry (D187, D288).** When `/health` reports `routed_path` (every server since D288),
the KB is no longer part of the entry name: Compass writes **one** entry per provider,
`<server_name>`, pointed at `/mcp/routed`. The provider's binding travels in the URL: an explicit
binding writes `?kbs=<bound KBs, sorted, comma-joined>`, which Meridian turns into that connection's
KB set (two or more KBs: `kb` is a required enum in every schema; exactly one: no `kb` argument at
all); the default binding, every KB Meridian mounts, writes no `kbs`, so a KB added later reaches the
provider without a rewrite. Every routed entry ends with `provisioned=1` (`/mcp/routed?provisioned=1`,
`/mcp/routed?kbs=kb-a,work-kb&provisioned=1`; D1097): Compass has the managed block, so Meridian sends
it no operating guide in `initialize`. The marker is always written, a server that predates it ignores it,
and `mcpbridge` adds it to the URL it forwards to. One `sync` adds it to an entry written before. A bound name Meridian no longer mounts is left out of the URL (Meridian
refuses an unknown name), and a provider bound only to vanished KBs gets no entry, the same declaration
as an explicit empty binding. `kbs` only narrows, never widens: the per-KB authorization still runs at
the target, and with `auth: false` the binding is advisory, since the agent client can edit its own URL.
The generated instructions block names the bare tools and says to pass `kb: "<name>"` where a tool
takes a `kb` argument, which is true for both shapes. The topology is persisted in
`.cartographer-state.json` (`server_mount_mode`, `server_routed_path`) so `doctor` and `status` can derive
the expected entries offline.

**`sync` heals a topology change; no reconnect is needed.** A client whose state predates D288 holds
per-KB entries (`<server_name>-<kb> → /mcp?kb=<kb>`). The next `cartographer sync` removes every name the
client may have owned (the bare name and one per known KB, including unbound ones) and writes the single
routed entry, so one sync leaves exactly one entry per provider and no orphan. `cartographer status`
reports `mount mode changed: …` and names `cartographer sync` until then. Against a server that does
**not** report `routed_path` (pre-D288) Compass keeps the historical per-KB shape, with the two
warnings below.

**Kiro and flat tool namespaces (D102), pre-D288 servers only.** Kiro's MCP tool namespace is flat
across servers: writing 2+ MCP entries for `kiro` against a server that does not route leaves only one
KB's tools reachable in a Kiro session unless that server mounts the others with a `tool_prefix`.
`connect`/`sync` warn on stderr in that case and read each KB's effective `tool_prefix` from `/health`.
Against a D288 server the warning never fires: one entry cannot collide with itself.

**Antigravity and the 64-character tool identifier (D201), pre-D288 servers only.** Antigravity shows
each tool as `mcp_<server>_<tool>` and drops any identifier over 64 characters, silently.
`connect`/`sync` compute the longest identifier each Antigravity entry would produce (entry name, the
KB's effective `tool_prefix` from `/health`, the longest tool name) and warn on stderr when it exceeds
the limit. A routed entry carries unprefixed tools and is checked with no prefix; without `/health`
facts the check stays silent.

**Prefix discovery (D120), pre-D288 servers only.** Every client-owned direct tool call (manifest pull
during `sync`, remote `reindex`) qualifies the tool name with the prefix the
server advertises for that KB in `/health`, never one re-derived locally from the KB name. A D288 server
advertises none, so the tool names are bare.

```bash
cartographer connect                                   # all agents detected on the machine
cartographer connect claude                             # Claude Code only
cartographer connect --agents claude,codex              # selected subset
cartographer connect opencode --server-url http://cartographer.example.com/mcp --auth
cartographer connect claude --pin-key homelab=0123...  # pin a KB Ed25519 public key
cartographer connect all --dry-run
```

The provider (and, for `kb` subcommands, the KB name) may be written before, between or after the flags
(`connect claude --kb all`, `connect --kb all claude`); a second positional is a usage error naming it
(exit 2), never ignored. A `--server-url` ending in `/mcp/<segment>` that fails `/health` with 404 is answered with a hint that the server URL is the one ending in `/mcp`.

Before anything is written, `connect` checks the URL against the server it reached (#2195): a `/mcp/<kb>` naming a KB the server does not mount, a path that does not end in `/mcp` (or `/mcp/routed`, or a mounted `/mcp/<kb>`), or a trailing slash is refused, naming the KBs the server mounts (for `/mcp/<kb>/` it suggests the same URL without the slash). A `--server-url` carrying a `?kb=` query parameter is refused before anything is written, because the KB is chosen with `--kb <name>` or `/mcp/<name>` and a second one meets the one every request adds (#2217). `/mcp/routed` takes the KB as a tool argument, never as `?kb=`. With `--kb all --auth` on a server that does not list its KBs without a valid token, `connect` probes the token on its own and names a refused or unset one before writing. A 401/403 while reading the KB list is reported as a rejected token, with the real flags: `--auth` sends the token, read from the variable `--token-env` names (default `CARTOGRAPHER_TOKENS`); there is no `--token` flag. `connect` saves `.cartographer.yaml` before it writes the first provider file, so one that fails part-way (a config directory that is not writable) leaves the client config, names what may be written and says to run `connect --agents a,b` again to finish (`disconnect --agents a,b` undoes it). A client config file that already exists and is not valid is refused for its provider alone (`configurator.ErrUnusableConfig`, a per-provider refusal like a symlinked destination: the others are still written and `connect` and `sync` exit 3), with `fix it, or move it aside`, never delete it (it may hold more than our entry, as Claude Code's `.claude.json` does): JSON for the JSON ones, TOML (a line-level syntax check, not a decoder) for Codex's `config.toml`. A valid file that a client saves while we merge into it is merged again once from the new bytes; one that changes under two merges is refused the same way (`configurator.ErrConfigChanged`, exit 3, "changed by another process while it was being updated: run the command again"; a file that reads as empty or half written, or differently, a few milliseconds later counts as changed too, never as invalid), also on `disconnect`, which exits 1 for it like for every provider it keeps connected (§disconnect), where `connect` and `sync` exit 3. A UTF-8 byte order mark at the start of a JSON config is accepted and written back. A temp file a killed atomic write left beside a client file or `.cartographer.yaml` (`.<name>.cartographer-tmp-*`, `<name>.tmp-*`) is removed on the next write once it is an hour old. URLs are written with a plain `&` in every JSON config, the form `sync` keeps.

| Flag | Default | Description |
|------|---------|-------------|
| (positional) | `all` | `claude` \| `opencode` \| `codex` \| `kiro` \| `antigravity` \| `crush` \| `copilot` \| `pi` \| `cline` \| `all` (all detected agents) |
| `--agents` | *(unset)* | Comma-separated subset (`claude,codex`); cannot be combined with the positional provider |
| `--kb` | *(unset)* | Which KBs this client may receive (repeatable, or comma-separated). `all` records `kbs: all` for each target provider instead of the names mounted now: the provider receives every KB the server mounts, resolved like a provider with no binding, and `--kb all` over an existing list replaces it. To switch the other way run `client bind <provider> <kb>[,<kb>...]`; to switch a list to `all` without the network, `client bind <provider> --all`, or edit the file to `kbs: all`. A connect without `--kb` leaves a provider holding `all` as it is. With `--workspace`, `all` binds the folder to the KBs mounted now and prints a note, because a workspace binding never follows the server (the provider's own binding is not changed). Required on a **first** connect against a server mounting two or more KBs — see below (D190) |
| `--no-lineage`, `--exclude <kb>[,<kb>...]` | *(unset)* | With `--kb <names>`: opt the provider out of the KBs the named ones depend on (lineage, `docs/sync.md`): the first follows no relation, the second leaves the named KBs out; a name the server lists as not mounted is refused like a `--kb` one (`KB x in --exclude`). They are stored with the binding and replace it whole, so a connect repeating `--kb` without them turns them off. Without `--kb`, with `--kb all`, together, or naming a KB also given to `--kb` they are a usage error (exit 2) |
| `--server-url`, `--server-name <name>` | `http://127.0.0.1:39273/mcp`, the first server | Cartographer server URL, and the entry of `servers:` that it, `--auth`, `--token-env`, `--ca-file` and `--allow-insecure-http` apply to. A name not listed is added (`added server <name> (<url>)`; it needs `--server-url`), a listed one is updated. With no name, the first: `--server-url` moves it while it is the only one, and is refused with several when it differs. With two or more, `--kb` is about that server only (what the provider had from the others stays), the list is validated before it is saved, and a sync then writes the entries and artifacts. A server being added is asked only with its variable, in a dry run too: a file under its name is not read. A token file left under the name being added goes only once the entry is accepted, so a refused entry changes no file; its removal is named with the path and, when the server has authentication on, the variable to set — never the token. While a listed server still reads that file (a rename the config has not saved yet: `Config.TokenFileFrom` still points at the old name), the command is refused, naming the file and the server that reads it, and says to run `cartographer sync` and repeat. With authentication off a stale copy goes too, and is named the same way; no file, no line |
| `--auth` | `false` | Enables the Bearer header in generated configs |
| `--token-env` | `CARTOGRAPHER_TOKENS` | Name of the env var holding the Bearer token; written as `token: ${NAME}`. Anything that is not a variable name (`$NAME`, `my-token`, a pasted token) is refused (exit 2), here and in the form |
| `--dry-run` | `false` | Prints what would be written, in the conditional (`would write`, `would connect`), and writes nothing ([D147](decisions/D147-every-reported-write-is-observed-never-intended.md)) |
| `--allow-insecure-http` | `false` | Accepts a plain `http://` server URL that is not loopback and records `servers[].allow_insecure_http: true`; without it `connect` refuses such a URL (§Transport security, D1023) |
| `--ca-file <path>` | — | PEM file of the private CA that signed an `https://` server's certificate; records `servers[].ca_file`, kept by a re-run without the flag, `reconnect` and `sync`. `CARTOGRAPHER_CA_FILE` overrides it for one run. The CA is accepted for the server host only, in addition to the system roots; each server host:port keeps its own CA (a config without `ca_file`, a workspace's, clears none; `example.com` and `example.com:443` are one host), an unreadable file or one with no certificate stops the command naming the file and where its path came from (the key or the variable), never read as a missing config, and an unknown-authority failure says to pass `--ca-file` or set `CARTOGRAPHER_CA_FILE`; `doctor` warns when it has expired |
| `--no-tray` | `false` | Does not install the status icon and remembers it (`tray_opt_out`) until `service tray install`; an installed tray is removed. Without it, `connect` installs the tray on macOS and Windows (below) |
| `--pin-key` | *(repeatable)* | Pins `KB=PUBLIC_KEY` for Ed25519-verified provisioning artifacts; existing pins are preserved |
| `--unpin-key` | *(repeatable)* | Removes the pinned keys of a KB from `.cartographer.yaml`; applied before `--pin-key` (so both replace a pin), and a KB with no pin is an error. A pin that does not verify Meridian's artifacts fails `connect` with a signature error (exit 2, nothing written: the manifest is fetched and verified before the agents' MCP entries, the bootstrap hook or `.cartographer.yaml` are touched, and the same holds for a rejected token), not a "server unreachable" deferral; a server that is down still defers and writes |
| `--no-input` | `false` | Never opens the interactive form, even in a TTY |
| `--workspace` | *(unset)* | Projects the selected KBs into this repository instead of the global catalogue (D193) |
| `--plugin` | *(repeatable)* | Installs a plugin (git URL`[@ref]` or folder) before the agents are resolved; it is not approved by this flag |
| `--approve-plugins` | `false` | Approves the plugins installed by this run, after printing what each one runs; the flag is the consent, the printed block its record |
| `--auto-trust` | `false` | Accepted and ignored, with a warning (D906) |

**An unloadable `.cartographer.yaml` is never replaced** (D1514). `reindex`, `kb repair`, `reconnect`, `client` and `usage` print that error too, instead of "no client config found" or a silent fallback to the local default server. `connect` and `disconnect` fall back to the defaults only when the file does not exist. Any other `Load` error (malformed YAML, a rejected `providers.<p>.access`, `config_dirs` outside claude, an unreadable file) stops the command before any write, naming the file and the error (`fix it, or move <path> aside`); `Save` itself refuses to replace an existing file it cannot parse. `status` and `doctor` print the same error instead of sending the operator to `connect`. `approve` prints it the same way, and `status` prints each pending artifact once with `approve: cartographer approve <kind> <name> --kb <kb>` naming the real kind, name and KB of each one (`cartographer plugin approve <plugin>` for a plugin's); a name, plugin or KB that is not made of letters, digits, `.`, `_` and `-` (it comes from a KB: a shell would read it) gets a description of the artifact and no command. The same holds for every other approve command the client prints for such a name: the `held` line of `status` and of `sync` (and the `approve` field of `--output json`, empty then), the `mcp probe` not-approved error, the `needs approval` reason of the MCP table, the per-KB line `sync` prints when a KB is added, the MCP line of `approve --pending`, and the errors of `mcp serve`. A word that starts with `-` is not a plain word either. The `paths set` hints of `paths suggest` and `resolve` follow the same rule for a placeholder key (letters, digits, `.`, `_`, `-`, `:` and `/`): any other key gets a description and no command. A command that carries a local value (a KB path, a branch name, a suggested path) quotes it for the shell of the OS; on Windows it is not printed, and the step is described instead, when the value holds a quote (`'` or U+2018 to U+201B), `"`, `&`, `|`, `` ` ``, `$`, `;`, `,`, `<`, `>`, `^` or a line break. A word is left bare only when made of letters, digits, `.`, `_`, `/`, `:` and `-`.

### Transport security (D1023)

The bearer token and the responses must not cross the network in clear. Every
client request goes through `client.CheckServerURL`: `https://` is always
accepted; `http://` only when the host is loopback (`localhost`, or an IP for
which `net.ParseIP(host).IsLoopback()` holds: `127.0.0.0/8`, `::1`, IPv4-mapped
`::ffff:127.0.0.1`; a name such as `127.0.0.1.example.com` is not); any other
scheme is refused. The check is in the Compass transport, so `connect`, `sync`,
`status`, `doctor`, `kb repair`, `kb reauthor`, `kb secrets init`, `reindex`, the usage sync and the stdio bridge
all obey it, and `connect` and `sync` fail before writing anything.

The explicit opt-in is the `servers[].allow_insecure_http: true` key, set by
`connect --allow-insecure-http` (re-run `connect` with the same flags; it only
adds the key), or `CARTOGRAPHER_ALLOW_INSECURE_HTTP=1` for one run. A machine
already connected to a plain-http remote is refused at its next `sync` with an
error that names both fixes. Nothing upgrades `http` to `https` by itself.

`knowledge_bases.<kb>.signing_keys` in `.cartographer.yaml` stores public-key pins per KB. Pins are
operator-supplied and are never learned from `sync_pull`; multiple pins permit
key rotation. Pin the new key, switch the Meridian signer, then remove the old
pin after all clients have synchronized. An artifact signed by a key that no pin of its KB matches (none pinned, or
a signer switched before its key was pinned) fails the sync with `unknown signing key for KB "<kb>" (key ID <id>, …)`
and the command that fixes it, `cartographer connect <provider> --pin-key <kb>=<public key>`: `<provider>` is an agent
already connected (with none named, `connect` targets every detected agent), and `<kb>` is filled in only when the name
the server sent holds only letters, digits, `-` and `_`. The key ID is the SHA-256 of the public key, not what
`--pin-key` takes, which is the 64-hexadecimal-character Ed25519 public key from the KB's operator.

If no provider is detected and no explicit name is passed, the command exits with an error
(exit 1) without writing anything.

**Interactive form (TTY, D49+D64+D86).** With no form flags and in a TTY, the connect form
opens (`connectform.go`): each field shows a contextual hint below it when focused
("Token env var" is the **name** of the environment variable holding the bearer token — the token
itself is not entered here, the form saves only the name; with Auth off the field is rendered secondary and the hint says it is
ignored). In the `connect` form, one checkbox per provider is pre-selected from the
installed-agent set; select one or more with Space or Enter. The Server URL prefill follows the precedence existing `.cartographer.yaml` >
`CARTOGRAPHER_SERVER_URL` (client env) > `http://127.0.0.1:39273/mcp` — the loopback literal the local service listens on, never `localhost`, which Windows resolves to `::1` first, where nothing listens (D231). A `.cartographer.yaml` still carrying the old default `http://localhost:39273/...` is read back on `127.0.0.1` (path kept), so the next `connect` or `sync` rewrites every client's MCP entry; any other URL is left as written. On submit a **probe** runs
(`client.Health`, `GET /health`, 5s timeout, anonymous first and then with the token from env, only if Auth is enabled and the anonymous answer is a Cartographer server's) before writing
any file: a reachable server with no mounted KB explains the `kb create` then service-restart path;
otherwise on failure the form is re-shown with the entered values and an inline error
(distinguishing a 401 "token rejected" from a network error), with an override available — in CLI a
`y/N` prompt "proceed anyway?". A failed `doConnect` also re-shows the form populated (connect is idempotent: no
`disconnect` is needed to retry).

**Placeholder step (TTY, D262).** After the first materialization, when some `{{repo:…}}`/`{{path:…}}`
key the bound KBs cite did not resolve on this machine, a TTY `connect` (no `--no-input`, no
`--dry-run`) opens a second step (`pathsform.go`, a separate step like the KB choice because the keys
are only known after the pull): one row per unresolved key, with its KBs, the `description` its KB's
`paths.yaml` declares (D263), the reason, a text input for the local path — pre-filled with the
declared `default` when there is one (it did not resolve, so it does not exist here; never one with a control character) — and an
empty value to skip it. A key whose declared default exists is resolved without being asked. Answers are written into `paths:` in
`.cartographer.yaml` and the instructions block is materialized once more so its "Local paths" table
carries them. Outside a TTY nothing is asked: the apply summary prints one summary line for the unresolved keys, with detail and the
`cartographer paths set`/`paths ignore` fixes only for keys new since the last sync (D282), and the exit status is
unchanged — an unresolved key never blocks a connect.

**Local service (D73).** If the probe fails, the URL is loopback (`localhost`/`127.0.0.1`/`::1`),
and the native service isn't running, before the `y/N` override the CLI flow offers to
install and start the local service (`cartographer service install` with defaults, polling
`/health` for up to 10s, then an automatic re-probe). In the non-interactive path, a deferred
materialization to a loopback URL only adds a hint on stderr suggesting
`cartographer service install` when Meridian does not answer at all (never when `/health` replied, e.g. a 404 on a `/mcp/<segment>` URL); a reachable 0-KB server instead prints
`cartographer kb create <name> --remote <url>` followed by `cartographer service restart`. A successful connect
prints the absolute paths of generated MCP configs and reminds the user to restart the selected
agent sessions to load the MCP tools (a `cli` provider is told to restart to load the skills and instructions, a `none` provider gets no line).

`connect` also installs the status icon (`cartographer tray`) on macOS and Windows, after the sync timer: a tray already installed is left running as it is (a `connect` never restarts it; `upgrade-repair` refreshes it, and installs it once on a client connected before the icon existed, below), a remembered opt-out installs nothing, and a failure (a session with no GUI such as ssh) is a warning that names `cartographer service tray install`, never a different exit code. A dry run prints `[dry-run] would install the status icon`. `reconnect` and `setup` go through the same step (the `setup` plan lists `status icon  install (with the agents' connect)`, and its result states `status icon installed` or `status icon not installed: <reason>` with `cartographer service tray install` as the fix for no agent connected, an opt-out or no GUI session; for a binary that is not a stable install path the line says to run it from a stable install of cartographer (Homebrew or the installer), as the `connect` warning does, since from this binary it fails the same way); `sync` never installs it.

### `cartographer disconnect [provider|all]`

The inverse of `connect`: for each target provider — default `all` = every provider **connected**
in the Compass state — it surgically removes every managed MCP server entry (the bare name and
any persisted per-KB suffixed names) from that provider's
config file (`internal/configurator.Remove`, the inverse non-destructive merge: the rest of the
file is left intact; an emptied `mcpServers`/`mcp` map is dropped, and the file itself is deleted only when it is left an empty shell and the provider's registry entry sets `DeletableWhenEmpty`: `.claude.json` and the Claude Code hook settings files go only when Cartographer created them (recorded in `.cartographer-created.json` in the base dir, itself deleted with its last entry) and removing our entries leaves `{}`; a file that existed before, even as `{}`, or that holds another key, is kept), prunes the
managed artifacts registered for that provider in the lockfile (`provisioning.PruneManaged` — only
managed files, never untracked ones; a provider root such as `.claude`, and any level below one such as `.kiro/settings`, that Cartographer created (the created-files ledger lists every directory a writer makes; an artifact's own empty `skills/<slug>` or `agents/<slug>` directory and the empty levels below it go even when an older version made them unlisted) and the prune left empty is removed too, while a directory that existed before the connect stays; only roots are announced, with one `removed empty directory` line per root, and `--dry-run` lists the roots it would remove) and what its **workspace projections** wrote in each bound
repository (the files the lockfile records for them, exactly as `workspace unbind` + `sync` would; what
was there before stays, a skill, agent or hook that no longer hashes to what the sync wrote stays and is reported
as `kept <path>: changed since sync`, a lockfile path that is not inside the repository is never followed, and a file
another provider's projection of the same repository still records stays too), prints which repositories it cleaned, then removes the provider from the
lockfile and from the Compass state, its workspace bindings and projection scope included (#1324). If the lockfile ends up with no providers it is removed; `.cartographer.yaml`,
on the other hand, is **never deleted** (D64): with zero agents it stays on disk with an empty agent list in the state file,
preserving `servers:` (`url`/`name`/`auth`/`token`) and `providers` as defaults for the next
`connect` (a disconnect→connect restarts from the previous server, not from `http://127.0.0.1:39273/mcp`). A file that was there and held nothing before Cartographer first wrote in it — a blank `CLAUDE.md`, `AGENTS.md` or Codex `config.toml`, a Codex or Antigravity `hooks.json` that was `{}` — stays, empty, when our block leaves it instead of going with it: the `empty` list of the created-files ledger records it, and the removal that keeps the file drops the record, the ledger going with its last entry as before. A client connected before 0.34 has no record, so its file is still deleted: nothing on disk tells the two cases apart.
The Compass state files also stay after a disconnect: `.cartographer.yaml`, `.cartographer-state.json`, `.cartographer-machine.json`,
`.cartographer-client.lock` (in the config directory), `.cartographer-created.json` (in the home or workspace, only while a Claude Code file it created is kept because it holds other keys, or a provider root it created is kept because it holds something else) and `workspace-derived.json` (in the cache directory, `~/.config/cartographer/`; besides the derived bindings and lineage it carries `last_change`, what the last sync that changed them added and removed, and `subtree_predates_noted`, set once the `server predates --subtree` note was printed so the next syncs do not repeat it). `workspace-consent.json` (same directory) records the derived repositories the operator accepted (`workspace accept`). The generated state under that directory (`workspace-derived.json`, `workspace-consent.json`, `repos.json`) and the token file are written without following a link: a symlinked `cartographer` directory or file is refused with an error naming it, a symlinked `~/.config` is accepted (D2401). `.cartographer-client.lock` is an empty lock file, not state: the first sync or connect creates it and a dry run does not announce it. To remove every trace, delete them by hand once the last provider is disconnected. The copies of hand-edited artifacts in `.cartographer-backups/` do not stay: a disconnected provider's copies go, and the folder goes with the last provider (`reconnect` keeps them).

```bash
cartographer disconnect                # every connected provider
cartographer disconnect claude         # Claude Code only
cartographer disconnect --agents claude,codex # selected subset
cartographer disconnect --all --dry-run # every provider and server, preview only
```

| Flag | Default | Description |
|------|---------|-------------|
| (positional) | `all` | `claude` \| `opencode` \| `codex` \| `kiro` \| `antigravity` \| `crush` \| `copilot` \| `pi` \| `cline` \| `all` (every connected provider) |
| `--agents` | *(unset)* | Comma-separated subset (`claude,codex`); cannot be combined with the positional provider |
| `--dry-run` | `false` | Prints without removing |
| `--server <name>` | *(unset)* | With several servers: removes that one alone (its MCP entries, list entry, cache and token file), then syncs the others, which prunes what it installed (exit 1 if that sync fails; the next one finishes). With a provider: only its MCP entries of that server, and the server stays listed. With one server, the full disconnect |
| `--all` | `false` | Every provider and server. With several servers a bare `disconnect` is refused, naming `--server` and `--all` |

Idempotent: exit 0 even if there was nothing to remove (no `.cartographer.yaml`, provider
already disconnected, MCP entry already absent, ...). Exit 2 only on an actual error (I/O, ...). Exit 1 when a provider was kept connected because its config or managed
files sit behind a symlink (§Symlinked config files and directories are refused unless listed) or its config file is not valid JSON or TOML (its own line names the file: fix it, or move it aside; a Codex `config.toml` that is not TOML is refused like a JSON one, never reported as `entry not found`) or was changed by another process while it was being updated twice (run `disconnect` again; the exit stays 1, the code of every kept-connected provider here, while `connect` and `sync` use 3); the other providers
are still disconnected. With several servers a provider is disconnected from all of them, and the last one takes every token file. When the disconnect leaves no agent connected and no local service is installed, the status icon is removed too (`removed the status icon: no agent is connected`): it has no server left to show. That is not an opt-out (`tray_opt_out` stays as it was), so the next `connect` installs it again; `reconnect` keeps it, and a dry run removes nothing.

### `cartographer feedback --provider <name> --kind bug|idea [--title <text>] [--file <path>|-] [--dir <folder>] [--output text|json] [--timeout 30s]`

Prints a redacted bug or idea report and the link that opens it prefilled (D1925). The draft comes from `--file` or stdin (capped at 64 KiB). Without `--title`, a first line `# <title>` is the title and is removed from the body, so an agent puts nothing it wrote on the command line. `--timeout` is one deadline for all the server calls together. It **sends nothing, opens no browser and writes no file**: its only network use is Meridian, to read `kb_status` (server version, `latest_version`, the `feedback` destination) and `concept_list` (limit 500) of the KBs the provider is bound to. Every real value the client knows is replaced by `internal/feedback`'s redactor: the KB names (bound, known, served, bound to a workspace), the server and workspace-remote hosts, the OS user, the home and workspace paths, the concept IDs, the client's own token, and anything `internal/secretscan` or the token-shaped patterns flag. Addresses and dotted names are replaced too: IPv4, and bare IPv6 (with brackets, a port or a zone), except loopback (`::1`), the unspecified address, the documentation range `2001:db8::/32` and the one compressed shape that reads as code, `a::b` or `a::1` (any other compressed address, such as `face::bad`, is replaced); but not a systemd template unit with a numeric instance (`user@1000.service`, any unit type): it stays as written and is not counted, so the unit's name is the user's to check unless it is one of the values above (#2908). An IPv4 address is replaced also when a name is attached to it (`host_10.0.0.1`, `10.0.0.1_eth0`), and so is a four-part version (`v0.28.1.2`); a dotted number whose last part has four digits or more (`1.2.3.4567`) stays, and so does one of five groups or more (`1.2.3.4.5`; a group of four digits or more next to an address does not count, so the address in `10.0.0.7.20241228` or `20241228.10.0.0.7` is replaced), except `address.port` on a line of network output, such as tcpdump's or netstat's: one with the word `IP` (upper case only, no number after it), `tcp` or `udp` (any case, with `4`, `6` or `46`), a TCP state (`ESTABLISHED`, `LISTEN`, `TIME_WAIT`, `CLOSE_WAIT`, `SYN_SENT`, `SYN_RCVD`, `FIN_WAIT1`, `FIN_WAIT_2`, `LAST_ACK`), `*.*`, or ` -> `, ` > ` or ` < ` (even between two versions); a long first part does not protect it (`2024.1.2.3` is replaced). An address inside one of the values above (a workspace path, a concept ID) is removed with the whole value, or on its own when the value is no longer found. A source that cannot be read (the config, the server, a `concept_list`, a list over 500) is named in a `Note:` line and the command goes on; with the server down the destination is GitHub. The output is `Title:`, `Body:` (the redacted draft plus a context block, unless the draft has its own "Version and transport" section), `Removed:` (counts per class and secret kinds, never a value), for GitHub a `Search first:` link before the `Submit:` link, and "Nothing has been sent". If the server is behind the latest release it says to update first. With a custom destination only the operator's template link is printed; when the body does not fit the link the title-only link is printed and the body is pasted from the output. `--output json` prints `{title, body, removed, search_url, url, body_in_url, destination, notes}`. Exit codes: 0 draft printed, 2 usage, 3 the operator switched feedback off (nothing on stdout), 4 empty draft. The command cannot judge prose or security matters: the bundled `cartographer-feedback` skill keeps the model pass and the user's approval, and stops on security matters before calling it.

### `cartographer status`

Compares Meridian's manifest revision with the last applied lockfile, for every connected
provider. Read-only. With two servers or more it prints one block per server (`server <name>: <url>`, its KBs, mount mode and notices; `--output json` adds `servers[]`), judges each provider with the holds of `sync`, and exits `2` when a server does not answer; with one the output has no block. The settings report adds `servers[]` likewise, `server_url` staying the first's.

```bash
cartographer status
```

A skill or hook the KB ships with a file path the client refuses (`references/aux.md`, a Windows device name, a control character) is not drift: `sync` installs the rest and skips it, so it changes nothing. `status` names it under the provider, in sync or not, as `refused <kind>/<name> [kb:<kb>]: <reason>; <remedy>` (the reason and the remedy of the `sync` warning), never as a `+` line (it names the file-path reason: a skill or hook that waits for an approval or has an invalid name stays pending, and a symlinked destination, which `status` cannot know, is only found by `sync`), and it neither makes the provider `drift` nor changes the exit code by itself (`sync` exits 3 for it). In `--output json` the provider carries an additive `refused` list of `{kind, name, source, reason, remedy}`, absent when empty (#2540). The remedy is to delete the file in the KB with `artifact_delete` or rename it with git in the KB's repository; for a path holding a control character, which the artifact tools refuse, git only.

Each provider also reports `bound_kbs` and `binding_origin` in `--output json` (and on its `kbs` line): `explicit` for a list of names, `all` for `kbs: all`, `default` for no binding; the last two follow the server. A mounted KB that no connected agent receives (by binding and lineage, workspace binding and subtree, transversal or trade flag) gets one line, `mounted, and no agent on this machine receives it: kb-b — bind with ...`, naming at most five KBs and the command that binds them for the first agent in alphabetical order; agents whose command differs only by their name are listed with it, each other one (other scope or lineage options) with its own command. The `client bind` form repeats the binding's `--no-lineage` or `--exclude`, which a bind replaces; the `workspace bind` form says that it replaces the folder's binding. Nothing when an agent follows the server or none is connected. It is information: the state and the exit code do not change. In `--output json` it is `kbs_not_received` (additive, absent when empty). `sync` prints it too (§`cartographer sync`). For a local server only, a KB added to the `contains` of a mounted tree since the tree was last listed gets one line per root: how many, at most five names and `cartographer kb clone <root address> --tree`. It is read from the clones as the server's syncs last fetched them, with no network, and nothing mounts it. The line goes away when the KB is mounted, or when that command has listed it, whatever the answer (`--dry-run` records nothing). It changes neither the state nor the exit code. In `--output json` it is `new_tree_kbs` (`[{root, kbs, command}]`, additive, absent when empty).

A provider that follows the server (`kbs: all`, or no binding) also shows `not synced yet: ...` when the server lists KBs the last sync did not apply (not drift: `sync` applies them) and `last change <date>: + kb-x, - kb-y` for the last sync that changed the mounted KBs. In `--output json` they are `kbs_pending` (`{added, removed}`, per provider) and `kb_change` (`{at, added, removed}`, top level, from the state file); both are additive and absent when nothing is pending or recorded.

Exit code: `0` all providers in sync, `1` at least one provider in drift, `2` error (no
`.cartographer.yaml`, server unreachable, ...). For every provider it also prints per-kind
counts (`provisioning.KindCounts`), e.g. `skill 4/5 · agent 2/2 · hook 1/1`. On drift it
names a projection that is out of sync with nothing to list under it (`drift_reason` in `--output json`, #2105): a workspace projection sync never applied, or whose manifest revision differs from its lock's, which the header's global revisions do not show; a drift with no itemized cause at all says so and points to `cartographer sync`. A workspace projection the lock still records and no binding declares (what a prune that sync refused keeps and retries, #2218; or an unbind not yet synced) is drift too, never `in-sync`: `status` prints `prune pending in <workspace>: <reason>` and `--output json` carries `pending_prune: [{workspace, reason}]` on the provider (additive, #2238). `approval_pending: true` marks a provider whose only pending entries wait for `cartographer approve` (`needs_approval` or `approval_stale`, a hook never applied included); real drift beside them keeps it off (#2216). On
drift it also prints the diff (added/updated/removed, with a `trust` state: `built_in`, `verified`, `trusted`,
`approved`, `approval_stale`, `needs_approval` or `plugin` (an artifact a plugin contributes: gated by the plugin's own approval, never a per-artifact one) — see [D115](decisions/D115-mcp-allow-list-and-hash-bound-local-approval.md)
for the MCP-specific approval states; an unsigned KB artifact that is not an MCP descriptor, a hook or an executable file is `trusted`: it is installed,
D906). Artifacts in `needs_approval`/`approval_stale` are named once, before the provider lists, as
`pending approval <kind>/<name> [<source>] (providers: <p1>, <p2>): <reason>` with an `approve: cartographer approve <kind> <name> --kb <kb>` line,
however many providers and workspace projections hold the artifact (a placeholder hold lists its changes under the line); a provider's own list stops repeating the
artifact and keeps `N approval(s) pending, see above`. `--output json` keeps `approval_pending`, `trust` and every other field and adds the top-level `pending_approvals: [{kb, source, kind, name, reason, command, providers, state}]` (additive, absent when nothing waits; `command` is absent for a name a shell would read). Every pending artifact kind carries its trust state in `--output json` (`trust`), not only MCP descriptors. A pending hook also names the file the sync registers it in, resolved by the function the sync prints with (a derived workspace binding: `.claude/settings.local.json`, #1300). Before the artifact report it prints the
client and server versions. A non-`dev` mismatch is a warning only (it does not change the exit
code); on loopback, an installed local service also gets a `cartographer upgrade-repair` hint
(D121: it replaces the running service **and** re-syncs the providers in place, where the former
`service restart` hint only did the first half). When the versions are equal but the local service reports another `build` than this binary, `status` says `build skew: the local service runs another build of <version> than this binary` with the same hint (`build_skew: true` and state `version_skew` in `--output json`); a remote server is never judged by build, since it is another binary by nature. The `build skew` line is printed whatever the sync state (a client in drift shows it too; the state stays `drift`, `build_skew: true` is still set, #2177).
On macOS and Windows a table `status` of a client with a connected agent, no status icon installed and no remembered opt-out ends with one line pointing at `cartographer service tray install` (`status` installs nothing; `service tray uninstall` silences it; the JSON output is unchanged).
A newer release known to the update cache adds `update available: vX (installed vY) — <command>`
(JSON `update: {latest, kind, channel, command}`, present only then), and a remote server that
reports one in `/health` adds `server update available: vX` — the Meridian operator's job, so no
command. Both read local state only (the cache is refreshed by the session hook and `update
check`) and neither changes the exit code (D254). A KB the server was told to serve and could not
mount adds `KB not mounted: <name> — <reason>` per KB (JSON `skipped_kbs: [{name, reason, retrying?}]`,
from `/health`); it never changes the exit code either.
A KB whose commits the server could not push adds `KB <name>: 3 commits not pushed, <remedy>` (`push failed, <remedy>` when the count is unknown; JSON `push_lag`, a list of those lines, present only then), read from the `push` object of the KB's `/health` entry (`docs/deployment.md` §Observability). It is information like the update line: the commits are safe in the server's clone, so the exit code and `state` do not change. A KB whose Surveyor is failing adds `Surveyor on <name>: Failing since 9 Jan. <what to do>` (the local date, `Failing` alone when it cannot be read; JSON `surveyor_failing`, a list of those lines, present only then), read from the `surveyor` object of the KB's `/health` entry, which only a token that writes the whole KB gets. The exit code and `state` do not change.
Placeholder keys the last sync could not resolve and the operator did not `paths ignore` (read from the lockfile, no network) add
``N placeholder(s) unresolved — run `cartographer paths` `` to the table and an additive
`unresolved_placeholders: [{key, kbs, reason}]` to the JSON, present only when non-empty; neither
changes the state or the exit code — an unresolved key is left verbatim, not a failed sync (D262).
The artifacts Meridian left out of the catalogue (the `sync_pull` `issues`, `sync.md`) add one `not in the catalogue: …` line each and an additive
`issues: [string]` to the JSON, present only when non-empty, raw like every server text in the JSON (the table escapes it); they change neither the state nor the exit code (#1775). `connect` reports them among its warnings.
An agent whose frontmatter is not valid YAML is in the catalogue, held for approval: `status` lists it in the pending approval block with the reason `its frontmatter is not valid YAML (<parse error>), …` (`sync` prints the same reason as a `held for approval:` line and the approve command) (JSON: `held_reason` on the artifact, present only then, derived client-side from the pulled file) and leaves its manifest issue out of the `not in the catalogue` lines and the JSON `issues`; `sync` and `connect` still print that issue as a warning (#1984). The same issue about an agent in the catalogue that `status` does not show as held (its content is approved, or it is installed and in sync) stays as an `in the catalogue, with a problem: …` line and an additive `catalogue_warnings: [string]` in the JSON, present only when non-empty and raw like `issues`; it never reads "not in the catalogue" (D2017).
For an unavailable endpoint, the table names the configured endpoint once and
suggests checking that URL (or `cartographer service status` for loopback);
connected providers are reported as `unknown`, rather than repeating a network
failure for each provider.
A server that answers `/health` but is still bootstrapping its KBs is not unreachable: the
snapshot says `reachable: true`, `ready: false` and `error: {code: "starting", message: "the
server is starting and loading its KBs; retry shortly"}` (state `unavailable`, exit `2`), and the
table prints that message instead of the endpoint advice (#1305).
A server that answers `/health` but then fails the manifest pull is not unreachable either: the
snapshot keeps `reachable: true` and carries `error.code` `signature_failed` (the manifest does not
verify against the pinned keys), `unauthorized` (401 or 403) or `pull_failed` (any other failed
`sync_pull`, the cause in the message), and the table prints the message and the cause on stderr
(state `unavailable`, exit `2`). `request_failed`, `dns_failed` and `unreachable` stay for a server
that cannot be reached.
A managed artifact that diverged on disk is listed as `diverged on disk (<reason>)`; for an
`unrunnable` hook — a Claude Code hook whose registered command cannot run, such as a backslash
path on Windows or a file that is not there — the next line says which command and why (JSON
`detail`), and `sync` re-registers it (D267).
A provider's stdio bridge entry (D737) is listed the same way, as `mcp/<server>`, when its `command` is
not the `cartographer` that `sync` would find on `PATH` now (the binary was moved or removed since
`connect`, as after trying a release candidate from `$HOME/.local/bin`): `status` exits `1` and `sync`
or `upgrade-repair` rewrites it. An entry that is not the bridge (an HTTP entry, or one written by hand
under the same name with other arguments) is not judged.
A client config that no longer holds the server's entry (removed by hand, or a write the client raced
away) is listed as `diverged on disk (missing): mcp/<server>` (JSON `diverged[]`, `kind` `mcp`, `trust`
`missing`, `detail` naming `cartographer sync`): `status` exits `1`, writes nothing, and `sync` writes the
entry again. Only the routed endpoint's single entry is judged: per-KB entries, and a provider bound to
no mounted KB (which has none), are not.

### `cartographer sync`

Re-runs `sync_pull` and reapplies the manifest for every connected provider: materializes
add/update, prunes obsolete artifacts, updates the lockfile. Idempotent. The first `sync` that sees a mounted KB no connected agent receives names it and the command that binds it (`mounted, and no agent on this machine receives it: kb-b — bind with ...`, the line of §`cartographer status`), with `[dry-run]` in front in a dry run; later syncs do not repeat it. A `--client` run (the session-start hook) does not print it: it records the KBs it saw arrive (`unnamed_kbs` in the state file) and the next full `sync` names them. A full run nobody reads (`--log-file`, `--if-older-than`, or stdout on a file or socket, as the sync timer's) prints the line once per KB (`unnamed_logged_kbs`) and keeps the record, so the first `sync` with a terminal or pipe as stdout still names it. A recorded KB that the server cannot mount for a while stays recorded while `known_kbs` lists it, and is named when it is mounted again.

```bash
cartographer sync [--client <provider>]... [--dry-run] [--no-heal] [--log-file <path>] [--report-to <url>]
```

`sync`, `upgrade-repair` and `import` take flags only: a positional (`sync claude --dry-run`) is a usage error naming it, exit 2, never a silent full sync (#1502). Use `--client`.

| Flag | Default | Effect |
|---|---|---|
| `--client` | *(all)* | Syncs only this provider (repeatable). A provider left out is not touched at all: not its MCP entries, not its artifacts, not its lockfile entry |
| `--if-older-than` | *(off, hidden)* | The bootstrap script's gate (`10m`): exits 0 at once, before the client lock and any network call, when the last successful sync of the same `--client` selection is younger than the duration; written only after a successful run, never by `--dry-run`; a `--client` not connected here is dropped and none left syncs every provider ([D2342](decisions/D2342-bootstrap-sync-scope.md)) |
| `--dry-run` | `false` | Prints the plan without writing: every artifact and MCP entry, the `.cartographer.yaml` rewrite (only when its bytes would change) and the creation or update of `workspace-derived.json`; the changes of what is bound as `[dry-run] bound by paths.yaml: <kb> in <path>`, `[dry-run] bound by lineage: <kb> (from <seed>) in <path>`, their `no longer bound by ...` forms, and a closing `[dry-run] this sync would widen what is bound: ...`; MCP entries are listed for removal only when they exist in the config |
| `--no-heal` | `false` | Reports managed artifacts that diverged on disk instead of restoring them from Meridian (D139) |
| `--log-file` | *(none)* | Appends this run's output to that file instead of stdout/stderr (created if absent, never rotated); the Windows sync task uses it, where nothing else records a failing background run (D217); on Windows a run that is the only process on its console releases it, so the task's window closes ([D1479](decisions/D1479-the-windows-service-detaches-from-its-console.md)) |
| `--auto-trust` | `false` | Accepted and ignored, with a warning (D906): session-start hooks written by older versions still pass it |
| `--report-to` | *(none)* | Only sends this machine's usage and client-settings reports (D326, D818) to that MCP endpoint, and changes nothing: the config is read, never saved, nothing is provisioned, the configured server is not contacted. It is how `make dev DATA=<dir>` shows the real client on a live instance (D1044). The configured token goes with the reports, so the URL must name a server on this machine (`localhost`, `127.0.0.1`, `::1`): any other host is refused with exit 2; a settings report the server did not take exits 1 and prints `client settings not sent: <reason>` on stderr |

For Claude Code the `cartographer` MCP entries are written to `$HOME/.claude.json` and to
`<dir>/.claude.json` for every `providers.claude.config_dirs` (D755), and removed from all of them.
A declared dir that is missing, relative or holds a symlinked `.claude.json` is skipped with a
warning, never created. A `CLAUDE_CONFIG_DIR` set at sync time but not declared is a warning
naming the key; nothing is written there. Skills, agents, hooks, `CLAUDE.md`, the bootstrap hook
and KB-provided `mcp` artifacts stay under `$HOME`.

Each provider receives only the KBs bound to it (§`cartographer client`), so the
manifest — and therefore the revision — differs per provider. When every targeted
provider agrees, `sync` prints one `synced to revision <r>` line as before;
when bindings made them diverge it prints one line per provider instead, rather
than implying an agreement that does not exist. See [`sync.md`](sync.md)
§Per-provider projection.

A KB whose `sync_pull` fails does not stop the others. `sync` applies every
provider whose bound KBs all answered, leaves each provider bound to a failed KB
exactly as it was (its MCP entries, artifacts and lockfile entry, as if `--client`
had left it out), then exits `2` with one error listing each failed KB and the
providers it skipped. When every targeted provider needs a failed KB, nothing is
written and the error says so. `upgrade-repair` gets the same behaviour through
the same code, and reports the provider sync as pending
([D257](decisions/D257-sync-continues-past-a-kb-that-cannot-be-pulled.md)).

Before anything else — before the first network call, `--dry-run`
included — `sync` checks the environment it needs: when `.cartographer.yaml` has `auth: true` with a
`token: ${NAME}` reference, that variable **or the token file** (D699); a literal token needs nothing here. Missing ones are reported in one error naming each, so an
unattended run (session-start hook, sync timer, CI — none of which inherit a login shell's exports)
diagnoses its misconfiguration before the first network call
([D222](decisions/D222-sync-checks-the-environment-once-and-the-401-names.md)). The check is
read-only and never contacts Meridian: it verifies a token *exists*, not that Meridian accepts
it — a token that is set but wrong is still a 401 from `sync_pull`. When nothing is missing it
prints nothing. 

Every sync verifies the managed files on disk, not just the manifest revision, and restores what
was edited or deleted locally — the restore is reported on its own line, because it discards
someone's local change. See [`sync.md`](sync.md) §On-disk verification and healing.

`upgrade-repair` takes the native service as current only when `/health` reports the installed version **and**, when it reports one, the installed build (`build`, [D2164](decisions/D2164-health-build-identity.md)): a service still on the previous build of the same version (a release candidate rebuilt under its tag) is replaced like an older version; a server that does not report `build` is judged by the version alone. On macOS, when the in-place restart (`launchctl kill SIGTERM`) does not bring `/health` up on the expected build within the timeout, `upgrade-repair` (and `service restart --wait`) re-register the job once, as `service install` does (`bootout`, wait for the unload, `bootstrap`; launchd keeps a launch constraint recorded for the binary the job was registered with, so a replaced binary can fail to spawn with `EX_CONFIG`), say so, and verify again; the error of a failed verification names the job's `launchctl print` state. `service status` (all platforms) compares the running service's `/health` build with this binary's and prints the same `build skew … run: cartographer upgrade-repair` line (`build_skew: true` in `--output json`). A plain `service restart` also waits for `/health` and fails, with that state, when the service does not come up (#2177). Linux and Windows have no such fallback. When `upgrade-repair` switches the service definition to this binary (macOS: `bootout`, then `bootstrap`), a `bootstrap` that answers `5: Input/output error` right after the `bootout` is retried a few times with a growing pause (any other error is immediate). If it still fails the service stays unloaded: the command exits `2`, says the service may now be stopped because of the switch and names `cartographer service start` (and that `upgrade-repair` can be rerun). The switch records a marker (`upgrade-repair-stopped` in the client state directory) only once it is about to unload the job, so an error before that leaves none; a successful switch removes it, and so do `service stop` and `service uninstall` (a deliberate stop supersedes it). The next `upgrade-repair` that finds the service stopped with the marker starts it (`service start` retries the same transient `bootstrap` error) instead of leaving it stopped; a service stopped without the marker is left stopped as before (#2885).

This is also how a configured provider is repaired **in place** after a local upgrade: the same
in-process runner is what `cartographer upgrade-repair` calls (D121). Repair in place is the
default; a full rebuild is `cartographer reconnect` (below), for the residues no incremental sync
can see. Already-open provider sessions still need to be restarted to reopen the MCP connection.

When Meridian that answers is not the one this client's state was materialized against, `sync`
prints one line saying so — once per invocation, whatever the provider count — and then syncs
normally ([D142](decisions/D142-reconnect-rebuild-a-client-configuration-never.md)). The line states
the fact and that this run re-applies the current manifest; it carries no imperative, because the
run it precedes is the repair ([D220](decisions/D220-sync-states-the-server-change-without-recommending.md)).
`status` and `doctor` report the same fact and do name `reconnect`: they only observe. It reports; it
never escalates on its own. An unknown version on either side (a lockfile written before D142, an
unreachable server) and a local `dev` build say nothing.

### `cartographer reconnect [provider|all]`

Rebuilds a provider's configuration from scratch: a full `disconnect` followed by a full `connect`,
in one invocation, reusing both rather than being a third implementation of either
([D142](decisions/D142-reconnect-rebuild-a-client-configuration-never.md)). With several servers, `--server <name>` (default the first) is the one the connect half runs for and whose token file is written; its sync restores every server, so all of them must answer (each other one with a valid token and its KB list) or nothing is disconnected. A skill, agent or hook edited by hand is copied to `.cartographer-backups/` before anything is removed, one `kept a copy …` line each (`--dry-run`: `would keep …`, nothing written); a copy that cannot be written, or would leave a file out, stops the command with exit 2, naming the artifact and the cause, and `nothing was changed`.

```bash
cartographer reconnect                 # every connected provider
cartographer reconnect --dry-run       # preview both halves, write nothing
```

| Flag | Default | Description |
|------|---------|-------------|
| (positional) | `all` | `claude` \| `opencode` \| `codex` \| `kiro` \| `antigravity` \| `crush` \| `copilot` \| `pi` \| `cline` \| `all` (every connected provider) |
| `--agents` | *(unset)* | Comma-separated subset; cannot be combined with the positional provider |
| `--dry-run` | `false` | Both halves simulate, nothing is written |
| `--server <name>` | *(the first)* | With several servers: the one the connect half runs for and whose token file is written |

**When to prefer it over `sync`.** Pruning is managed-only, so anything an *older Cartographer
version* wrote under a different name — a generated plugin whose filename changed, a managed block
whose marker spelling changed, a hook registered outside the block — is not in the current managed
set and survives every sync. The connect half writes the current shape from nothing, which is what
removes them. For everything else, `sync` is the right tool and stays incremental.

**What it preserves.** Everything in `.cartographer.yaml`: server URL and name, auth mode and token
env (the `token` reference), pinned signing keys, MCP approvals, search roots and paths. It is a rebuild, not a
reset — a user who had to re-approve every MCP descriptor after an upgrade would simply stop running
it. A provider that was not previously connected is rebuilt all the same, stating that it was not.

**The KBs it keeps.** A provider's KB binding (its list, the `all` marker, `no_lineage`, `exclude`) and its
workspace bindings and scope stay in `.cartographer.yaml` through both halves (the disconnect half of a reconnect
does not drop them), so the rebuild never asks for `--kb`. A provider on the default binding while several KBs are
known gets the `all` marker, so it keeps following the server: a KB mounted later reaches it. Whether the rebuild
can proceed is checked with a dry-run connect **before** anything is disconnected: if it cannot, the command exits 2
with `the rebuild cannot proceed, nothing was disconnected` and every provider stays connected. The check also refuses when a configured KB is no longer advertised by the server, and it runs under `--dry-run` too, so a dry run refuses where the real command does. A server that does not answer is such a case for `reconnect` (a first `connect` still defers its skill sync): nothing is pruned, and the message says to run `reconnect` again once the server is up.

**It is never automatic.** No upgrade path invokes it: the reasoning is D121's ("automatic repair
never invents an approval, never broadens trust"), and removing and rewriting provider configuration
is a bigger hammer than a repair.

**Partial failure.** If the connect half fails after the disconnect half succeeded, the command
exits 2, names the providers now left disconnected, and prints the exact `cartographer connect`
invocation — with the same settings that finishes the job. It carries `--kb` (one flag per KB, or `--kb all`) with `--no-lineage` and `--exclude` when the rebuilt providers share one stored binding, and no `--kb` when they differ (each binding is in the file and `connect` keeps it). Every value is quoted for the shell of the OS; a KB name outside letters, digits, `.`, `_` and `-`, or a value Windows cannot carry, prints no command, and the message names the setting to fix. Silence there would leave an agent
without its MCP endpoint. A `--dry-run` failure leaves nothing disconnected, so it says nothing.

After a successful rebuild the summary ends with the reminder that **already-open agent sessions
must be restarted** to pick up the rewritten MCP configuration: the one step no client-side command
can perform.

### `cartographer doctor`

Read-only diagnosis of this machine's client configuration
([D143](decisions/D143-doctor-a-separate-command-that-diagnoses-and-never.md)). `status` answers "is the applied revision current";
`doctor` answers the question an operator actually has after an upgrade or a half-finished
migration: *is there anything left over here that should not be, or missing that should?*

```bash
cartographer doctor [--output table|json] [--provider claude]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--output` | `table` | `json` emits the report as JSON (`cartographer.doctor/v1`) instead of text, like `agents`, `status` and `update check` |
| `--json` | `false` | Deprecated alias of `--output json`, kept working; with an explicit `--output table` it is refused (exit 2) |
| `--provider` | *(unset)* | Narrow the run to one provider — inspected even if it is not connected |

**It never repairs, and never writes** — no lockfile migration, no directory creation, no cache
refresh — except `--repair-hashes` below, the one flag that rewrites the lockfile. Every finding names a real path on this machine and the command that fixes it (`sync`,
`reconnect`, `connect`, `service sync-timer install`), because a diagnosis nobody can act on is
noise and a doctor that silently fixes things is a doctor nobody can predict. With two or more servers in the list, each is probed and checked on its own, with its token, and a finding about one starts `server <name>:` (a server that does not answer is one finding); the MCP entries and the KB names are those a `sync` would use. One check, `push-access`, uses the network (a push dry run to each KB's remote, in a temporary repository); it is skipped with a note when the remote does not answer or the probe cannot be judged.

The checks:

| Check | What it looks at |
|---|---|
| `client-config` | `.cartographer.yaml` exists and loads (an existing file that does not load is reported with the real error and the fix `fix it, or move <path> aside`, not `connect`); an agent is connected; every configured provider is still installed |
| `lockfile` | present, readable, and in the v2 format — a v1 file on disk is migrated *in memory* by every read, but stays v1 until something rewrites it. One that cannot be read is moved aside by the user, then `cartographer sync` writes a new one (`reconnect` reads it first and refuses); a skill or an agent it reports as not its own came from the KB and is moved or removed before another sync. `sync`, `reconnect` and `doctor` print these steps |
| `managed-files` | the on-disk verification of D139, per provider: `missing`, `modified`, `unregistered` (also a hook of Claude Code, Codex, Antigravity or Kiro whose registration was deleted, when its `hook.json` loads and the client fires its event, #2101), `unrunnable` (a Claude Code hook whose registered command cannot run, with the reason — D267); `foreign` (an info line: a file inside a managed skill/hook directory that the lock does not own, which `sync` leaves and `status` does not count as drift, #1502); plus files sitting inside a managed skill/hook directory that no lock entry accounts for (D178) — reported only, since doctor cannot prove Cartographer wrote them |
| `mcp-entries` | the Cartographer entries in the provider's native config match the KBs recorded in `.cartographer.yaml` — an entry for a KB Meridian no longer mounts, or a missing one. When the config is behind a symlink the fix names the link (replace it with a regular file or directory, or list it with `cartographer client symlinks <provider> --add <link>`) instead of `cartographer reconnect`, which refuses an unlisted link too (D148, D1736). Only the names `disconnect`/`reconnect` manage count (the server name and `<server>-<kb>` for the recorded KBs): a user's own `cartographer-dev` is left alone. A Codex `config.toml` whose MCP marker block (Cartographer's own, or a KB-sourced server's `cartographer:mcp:<name>`) is not exactly one begin line then one end line is an `error` naming the file and the hand fix (`sync` refuses it and points here, #2450); a block down to one marker line, the shape Codex's own rewrite leaves, is a `warning` that the next `sync` repairs (D2474) |
| `mcp-variables` | an approved KB MCP descriptor references a `${VAR}` that is unset or empty in the environment doctor runs in: a client started from a shell without it shows "Connection closed". Warning severity, one per descriptor, names only (a `${secret:...}` is the launcher's and never listed); the fix is `cartographer mcp probe <kb>/<slug>`. Silent when nothing is approved or the server cannot be asked for its descriptors |
| `mcp-network` | an approved MCP descriptor declares `requires: <label>` and its host did not answer a 2 s dial (all such descriptors are dialed in parallel): `info` severity, "needs <label>: unreachable now", because being off the VPN is a state and not a fault. `status` shows the same as `needs <label>: unreachable now` under the artifact (JSON: `reach: "needs_network"` and `needs`, additive) |
| `mcp-secret-binding` | an approved MCP descriptor with a stored `secret_binding` whose `${secret:...}` references now point (target: a secrets file and pointer, or a resolver key) elsewhere than when it was approved: the launcher refuses until it is approved again. Warning, one per descriptor, listing the current targets and the names new or gone against the approved text, never a value; the fix is `cartographer approve mcp <slug> --kb <kb>`. A rotated value alone is silent, as is an approval made before the binding existed. It asks the server for the targets (`secret_resolve` with `targets: true`, audited like any launcher call) once per bound descriptor, only when an approval carries a binding, behind the same guard as `mcp-variables`; a server that cannot answer (the manifest fetch or the targets) is one info finding. `status` makes no such call |
| `instructions` | exactly one well-formed managed block per provider that has instructions materialized (begin recognized by prefix, so a block written by an older version still counts), **and** that the provider actually reads the file it was written into (D189) |
| `instructions_tracked` | a file git tracks holds a managed instructions block. Info when the binding asks for it (stored before 0.34, or with `--instructions tracked`): the fix repeats `workspace bind`, which stores `local`, then `sync`. A warning for a derived binding (fix: delete the block by hand) and for a block left over by the `local` or `none` mode, or by a `tracked` binding that writes another file: the fix is `cartographer sync` when that removes it, else deleting it by hand or, if the file is only Cartographer's, `git rm --cached` |
| `client-token-secrets` | a `kind: client` token of the installed service's server config (the local file only: a remote server's tokens are not visible) whose secret authority or secret-file visibility the default of 0.34 withheld, because a rule says neither `secrets: allow` nor `none`. Warning severity, one finding naming the tokens by `id` or `#<index>`; the file is read without expanding `${NAME}` and a role taken from a plugin (`from:`) is not expanded. `secrets: allow` on the rules that need them, or `secrets: none`, closes it |
| `hooks` | no entry running a script that is not there under a hooks folder, in a directory that does not install the hook: an error when a sync removes it, else a warning to remove it by hand ([sync.md](sync.md) §Agents and hooks); one native registration per managed hook, in the home and in every workspace (a missing one is the `managed-files` `unregistered` finding, #2101); a user's own hook of the same name in another directory does not count — the D99 double-fire is a registration left outside the managed block by Codex's own rewrite; for OpenCode, the plugin shape written against the installed major (D359) — a 1.x plugin on OpenCode 2.x is an error, an unsupported major a warning, an unreadable version a warning (the shape was guessed, D719) |
| `server` | `/health` reachable and a Cartographer server's; when another program answers on the address (a 200 without a `version`, a body that is not JSON or a 404 — the last two probed again only for a loopback `http://` URL without a path prefix, whose root `/health` is not the server's behind a proxy) the finding says `another program answers on <host:port>` with the fix to stop it or change the listen address/port (#1998), instead of `unreachable`; the checks that would send the token to that listener or trust its `/health` (capabilities, unmounted KBs, push lag, KB collisions and workspace shadows) are skipped; the recorded `server_version` (D142) against the live one; client binary against server. When an unreachable server is loopback **and** no local native service is installed, the finding names that cause and the two remedies instead of pointing at `service status`, which would only repeat `installed: false` (D174). On Windows with the WSL marker (§`cartographer service <action>`) the marker counts as the local service, and an unreachable server names the distro and `wsl -d <distro> -- cartographer service status`. A warning also names `servers[].ca_file` when every certificate in it has expired (the date of the latest), with the fix to replace the file or remove the key |
| `wsl` | inside a WSL distro only (nothing runs elsewhere): a WSL1 kernel (warning, unsupported); the server config's data dir on a Windows drive under `/mnt/` (error; move it under `$HOME`); an installed service without the `\Cartographer\WslKeepAlive` task (warning: the distro stops ~15 s after the last terminal closes; fix `cartographer service install`, or `instanceIdleTimeout=-1` under `[general]` in `.wslconfig`, which also silences it); `networkingMode=mirrored` in `.wslconfig` (info: not verified by Cartographer). What needs Windows interop is an info when interop is disabled (`deployment.md` §Windows with WSL) |
| `path-binaries` | more than one distinct `cartographer` file on `PATH` (a Homebrew copy and an `install.sh` one, a leftover): the shell may run one and the service the other. Each `PATH` directory is asked on its own (execute bit, `PATHEXT`), symlinks are resolved and a hard link counts as the same file, so Homebrew's stable link and its Caskroom target are one binary. Warning, naming each copy with the version it prints for `cartographer version` (run with a 3 s timeout; `version unknown` when it fails), the one the shell runs (first on `PATH`) and the one the installed service definition runs, or that program when it is not on `PATH`. Silent with a single binary, and then no binary is run. The fix is to keep one install, then `cartographer upgrade-repair` (#2000) |
| `unknown-keys` | a key of the client `.cartographer.yaml` or of the server `config.yaml` (the one the installed service reads) that no settings table describes and no retired entry explains: a typo does nothing and says nothing, because the loaders go past it (a key a newer release adds must not stop an older one) and the client file keeps a top-level unknown key and writes it back (a nested one, `server.ulr`, is dropped on the next save). One warning per key with its line and, when one is close, the nearest known key at that level (`ulr` → `servers[].url`), the fix. The keys come from the tables themselves (`clientconfig.Schema`, `config.Schema`), below a key without keys of its own (`providers`, a map of names) nothing is checked, and the retired and moved keys keep their own messages. The server logs the same line as a warning at load. The sections `auth`, `hooks`, `plugins` and `components` of the server file still refuse an unknown key at load (#2000) |
| `server-config` | info: the server `config.yaml` the installed service reads exists but this user cannot read it, so the checks that read it (`unknown-keys`, client token secrets, admin token exposure) were skipped, not passed; an absent file says nothing |
| `admin-token-exposed` | the installed service's server `config.yaml` has a non-loopback `http`, authentication on (`auth.mode` not `off`, tokens present) and at least one usable admin token (a `tokens:` entry with no `scopes` and no `roles`, not expired, not bound to a plugin, not the proxy's). One warning with the count and the address, never a token value; the fix is tokens with roles or scopes for the clients, and the admin token kept off the network. The file is read as bytes, without environment expansion or validation, and a file that cannot be decoded gives nothing. The local service (loopback, auth off, D268) never triggers it, and the check does not see `--http`, `--tokens` or their environment variables: the server's start log (and its line after an auth reload) is the authoritative surface |
| `trigger` | every connected provider has a session hook, or the scheduled trigger is installed (D140); a timer the operator uninstalled on purpose is info (D325) |
| `push-lag` | a KB's `/health` entry carries a `push` object: its push failed, or commits stayed unpushed past `kb.PushLagThreshold` (3 minutes), so the remote and the server's clone are diverging. Warning severity; the message is the same line as `status` prints, the fix is on the remote or its credentials. Silent when the server is unreachable or predates the field |
| `push-access` | each KB of a **local** server (loopback `server_url`, the server answered) that has an `origin` is probed, at most 4 at a time, with the push dry run of `setup` (`gitx.ProbePushAccess`, [#1999](https://github.com/BeppeTemp/cartographer/issues/1999)) against the URL the server pushes to (`remote.origin.pushurl` when set): a throw-away commit in a temporary repository, so nothing is written to the remote or left in the KB's clone, with the server's credentials for the KB (credentials directory; the rest of the environment is the shell's running `doctor`). The probe has **three verdicts**, decided by what git said. *Refused* (warning, one per KB, the fix is a credential with write access, or nothing if the KB is read on purpose): the remote answered with a verdict on the credential (`gitx.IsPushCredentialVerdict`: a permanent rejection such as "Permission to … denied", "write access", a read-only deploy key, GitLab's "not allowed to push code to this project", Gitea's "permission denied for writing", a rule; a login it refused: "authentication failed", HTTP 401, a rejected ssh key; or no login at all, "could not read Username"/terminal prompts disabled, since the server would not push either). *Offline* (info): the remote did not answer (the probe's 20 s deadline, or git/ssh printing a DNS, route, refused-connection, "network is down" or reset/closed-connection failure, `gitx.IsRemoteUnreachable`). *Could not check* (info): any other failure (untrusted TLS certificate, host key not in `known_hosts`, HTTP 429/5xx, a bare 403, an unrecognised error), which says nothing about the credential; the message carries git's cause and its remedy. Offline and could-not-check results with the same cause are **one finding naming the KBs**, so a forge that is down is one line; neither changes the exit code. Silent for a server on another machine and when the server is unreachable. `kb clone` runs the same probe on the clone it made and only prints a warning for a refusal or a note for the other two (exit 0: a reader may clone on purpose); Ctrl-C during that probe prints "not checked: interrupted", not a deadline; the server start never probes |
| `writer-identity` | a KB of a **local** server (loopback `server_url`, the server answered) that has an `origin` and whose writes will be authored by the token (`<token id> <cartographer@host>`, D904): no `identities` entry of the client config decides for it (an entry present but empty or invalid sends no author, and is warned too: the text says to ignore the finding when the empty entry is deliberate) and the global git config names no identity, so no `Cartographer-Author` is sent and a remote whose push rules check the author refuses the first push (D1063). Warning, one finding naming the KBs; the fix names the key the client reads for `Cartographer-Author`, `knowledge_bases.default.identity` (or `knowledge_bases.<kb>.identity`; the older `identities:` map is still read), or a git `user.name`/`user.email`. `cartographer kb reauthor <kb> --apply` for commits already made takes its identity from the **server** file (`git.identities.<kb>`, else `default`), not from the client key: setting only the client key clears this warning, and `kb reauthor` still refuses with "no git identity is configured" until the server file has one (an all-in-one `connect` writes `git.identities.default` when git knows you). Silent for a server on another machine, when the server did not answer and when the global git config selects the identity per folder (`includeIf`). Client-side only: `kb_status` cannot know the client's config |
| `shared-age-key` | KBs of a **local** server (loopback `server_url`, the server answered) that hold sops files under `secrets/` and open them with the same age identity: two key files in the credentials directory are one group when they share any public key (read from the `# public key:` comment, nothing is decrypted), so a partial or transitive overlap counts. Info when every KB uses `default.age` (legal, D905); warning when distinct key files hold one identity: one leaked key opens them all. The finding names the KBs and no path. A KB with no sops files is not counted; two key files whose `.sops.yaml` rules both name the other's recipient are not reported. Silent for a server on another machine and when the server did not answer |
| `capability` | every per-KB gate Meridian advertises on `/health` is on, and no KB was mounted by discovery rather than by a `kbs[]` entry (D151). Info severity: it names the setting that would change it. The KBs mounted by discovery are summarised in one line (the count, up to 5 names and "and N more"), not one line each; a disabled gate carries no path, since its setting is in the server config, not in the client file |
| `symlink` | no managed destination directory (global, or under a workspace binding) is a symlink, or anything else that is not a plain directory — provisioning refuses to write through one, so the artifacts it would hold are not installed (D148, widened in D216); the fix is to replace it or to list it with `cartographer client symlinks <provider> --add <path>`. When the link resolves to a regular file git tracks (`CLAUDE.md -> AGENTS.md`), the fix says listing the link would make the instructions block land in that tracked file and suggests replacing the link with a real file first, adding that replacing it changes the repository when the link itself is tracked. A destination that is itself a **listed** link (`providers.<provider>.allow_symlinks`) is an `info` finding naming its target, with no fix |
| `kb-collisions` | no two KBs bound to the same provider claim one `kind`+`name` (D171). `sync` refuses outright when they do, so a machine that has not synced since the binding changed would otherwise show no symptom. Silent when the server is unreachable |
| `kb-not-mounted` | the server mounts every KB it was told to serve. A warning per KB listed in `/health` `skipped_kbs` (a moved path, a remote that cannot be cloned or does not answer, settings the server refuses, a name equal to the routed endpoint's path), with the reason; silent when the server is unreachable (#1963) |
| `workspace-shadow` | no KB agent or skill has the same name as a file a bound workspace commits (tracked by git) at the provider's project destination (`.claude/agents/<name>.md`, `.claude/skills/<name>/`...): the provider reads one of the two and which one depends on the client. Warning severity; the finding names both files. It applies in every scope, for each provider and bound workspace, and is silent when the server is unreachable or a pull failed. The fix is to rename one; a KB's `artifact_prefix` (`docs/data-plane.md` §The KB's own settings) prevents it |
| `legacy_steering_pattern` | the operator's own steering text — the provider's instructions file outside the managed block, plus, for Kiro, the other `*.md` files beside `~/.kiro/steering/cartographer.md` — names a pre-D288 prefixed tool (`<prefix>__<tool>`, where `<tool>` is a real Cartographer tool and `<prefix>` neither is `mcp` nor contains `__`, so Claude Code's `mcp__<server>__<tool>` names are not flagged), which `sync` never rewrites there. Warning severity; the fix names the unprefixed tool ([D320](decisions/D320-upgrades-and-provisioning-tell-the-user-what-changed.md)) |
| `tray_not_running` | the status icon is installed (its task or LaunchAgent exists) but has no live process: quit by the user or dead at logon. Warning; the fix is `cartographer service tray install`, which restarts it. `status` prints the same line (#1946) |
| `update_available` | a newer release is in the update cache (D254). Info severity; the fix is the channel's upgrade command. Cache only, so doctor stays offline |
| `workspace` | each workspace binding of a provider in workspace scope: the directory is there and readable, its remote is the one bound, Codex trusts it; and, in a git repository, the untracked files under the provider's directories (hook companions such as `.codex/hooks.json` and the OpenCode plugins included) that neither the `info/exclude` block nor an ignore file covers (#1199); for a derived Claude Code binding, a tracked `.claude/settings.json` holding Cartographer hook entries, which a derived binding registers in `.claude/settings.local.json` (D1198). Warning severity; `sync` rewrites the block, and a file of the user's is committed or ignored |
| `unbound-residue` | no managed file comes from a KB no longer bound to the provider holding it (D170) — a projection predating an unbind, or a hand-edited lockfile. Only for providers with an explicit binding; a file with no recorded source (a lockfile written before D170) is unknown, not wrong, and never reported. The `instructions` entry of a transversal KB of the provider (D2410) is no residue though the KB is bound to nothing; its other artifacts still are. A file that comes from `plugin:<name>` is reported for every provider, explicit binding or not, when `<name>` is no longer in the config's `plugins` ("comes from plugin x, which is no longer installed"); a configured plugin never is |
| `lineage` | a relation the stored lineage of a binding (provider or workspace) could not follow, as the server reported it at the last `sync`: `relation <kb> -> <name> not followed: <reason>` (no mounted KB readable with this token matches, the origin differs from the declared remote, the KB has no usable origin, it declares itself, or it closes a cycle); warning, with the fix to mount the KB or correct the relation in the KB's `settings.yaml` |
| `lineage-exclude` | a binding (provider or workspace) lists in `exclude` a KB it also binds in `kbs`: only a hand edit writes it, and the KB stays bound (`exclude` removes KBs that came by lineage and, for a workspace binding, declared trade and transversal KBs; it never unbinds one the binding names); warning |
| `kb-entry` | a `knowledge_bases` entry `<server>/<kb>` names a server that is not in the list, so it applies to nothing: a warning per entry, fixed by renaming it to `<kb>` or removing it |

**Severities.** `error` — something is broken now (a managed file missing, a hook firing twice);
`warning` — something is stale or suboptimal (v1 lockfile, a lockfile entry whose path leaves the Compass directory and is ignored on read, no trigger for a hook-less provider, a
version difference); `info` — context that cannot be acted on by itself and never changes the exit
code (managed entries recorded before content hashes existed, which nothing can verify). Findings
are printed errors first.

**`doctor --repair-hashes`** re-records the materialized hash of every managed entry that has none, computing it from the bytes already on disk, under the client-state lock (D157). It exists because the alternative for that narrow gap, `reconnect`, prunes and rewrites **every** managed artifact on every client. A backfilled entry is marked `adopted_at` in the lockfile: it is **adopted, not verified** — nothing was compared against Meridian, so drift is detectable only from the next server-side change onward. An entry whose file is *missing* is left alone: that is real drift for `sync` to fix, not something to paper over.

**Exit codes**: `0` clean, `1` findings (error or warning), `2` an error running the command — the
same convention `status` uses. An unreachable server is one `warning` finding, not a failure:
`doctor` stays useful offline.

**JSON shape**: `{schema_version, error_count, warning_count, info_count, findings[]}`, each finding
`{check, severity, message, path, fix}`. Flat and stable — it ends up in someone's monitoring.

The bootstrap hook and the scheduled timer deliberately do **not** run it: it is an operator command,
and running every check on every session start is exactly the background cost D60 avoided by keeping
the bootstrap script silent and deterministic.

### `cartographer audit verify|export|last-use --log <path> [--archive <dir>] [--public-key <hex> [--signed-since <RFC3339>]] [--out <path>] [--config <path>] [--json]`

The operator commands of the server's audit log, offline: they read the files and never call a running server. `verify` checks the hash chain across the active log, the archived segments and the signed checkpoint index; `export` writes the verified entries as JSON for a reviewer, to `--out` or stdout, and refuses a chain it cannot verify. The flags, shared by both:

| Flag | Meaning |
|---|---|
| `--log <path>` | The active audit log (required) |
| `--archive <dir>` | The directory of the rotated segments and of `checkpoints.json`, when the server's `audit.archive_dir` moved it; empty is the default, `audit-archive` beside `--log` |
| `--public-key <hex>` | The Ed25519 public key of the log; with it the entries must be signed from a start (a signing-required checkpoint, the first signed entry, or `--signed-since`) |
| `--signed-since <RFC3339>` | The time from which every entry must be signed; needs `--public-key` |
| `--out <path>` | `export` only: the output file (default stdout) |

`last-use` prints, one row per principal id and sorted, when that id last made an audited request, preceded by `retained audit since <time>`: the oldest timestamp still in the log, so `never` means not since then. A person behind a trusted proxy credits the proxy token's id (`via`), and an unauthenticated completion or a lockout line credits nobody. `--config <path>` reads the server's `config.yaml` (leniently, no `${NAME}` expansion) and adds each configured token `id` the log never shows as `never`; a token without an `id` appears only under the id derived from its value, which the log holds. `--json` prints `{"since", "tokens": [{"id", "last_use"}]}`, `last_use` absent for `never`. `last-use` does not verify the chain (`verify` does), writes nothing, and skips a torn final line, so it also runs on a log being written; `0` ok, `1` unreadable, `2` bad usage. The flags `--public-key`, `--signed-since` and `--out` are not read by it, and `--config` and `--json` only by it.

Exit codes: `0` verified, `1` chain broken, unreadable or a signature wrong, `2` bad usage, `3` chain intact with attempts that never completed. What each code means and how rotation, retention and the checkpoint index keep the chain checkable is in [transport-auth.md](transport-auth.md) §Operational audit.

### `cartographer kb rename <old> <new> [--data <dir>] [--config <path>] [--local] [--restart]`

Renames a KB's **mount point** offline and local (D177, D754): the directory, the matching `kbs[]` entry when there is one, the KB's credential files, an alias `{from: <old>, to: <new>}` in the server state file, and this machine's client bindings and per-KB options (`knowledge_bases.<old>`: transversal, access, artifacts; an entry the new name already has wins), together or neither. With several servers and `<new>` served by another one too, bindings and options are written as `<server>/<new>`, and that server's `knowledge_bases.<new>` moves to its own `<server>/<new>`. It never contacts a server, a client or a git remote, and the git `origin` is untouched; a cross-filesystem move fails rather than copying. `--local` acts on the local data directory even though the client points at a remote server (without it `kb rename` refuses there, D177). Details, the alias rules and `--restart` are in [deployment.md](deployment.md); `kb unmount` is its inverse.

### `cartographer kb repair <kb> [--server <name>] [--apply] [--json | --revert <sha> [--reason <text>]]`

The unattended half of KB upkeep (D299), schedulable by the operator (cron, launchd, a CI job); nothing
installs a schedule. It calls `kb_status`, then `kb_repair` with `dry_run: true` for every check with a
mechanical fix, and prints per check the planned count and up to 5 examples. With `--apply` it re-runs
**only** the checks whose fix is safe to run unattended (D323, D355, D907: `lint.AutoRepairChecks`, `[auto]` in the
report) with `dry_run: false`; any other check is never applied by `--apply`. Its apply calls pass `unattended: true`, so a `type` fix an access role rule selects by ([lint.md](lint.md), `value_case_variant`) is left alone, counted as remaining and reported in a `held back: N, …` line. A server that predates the argument refuses it, and the call is repeated without it. No setting narrows the list. Meridian applies the same checks by
itself every day, and each write already repairs the concepts it wrote
(D349, always since D907), so `--apply` usually finds little. It ends with the judgement
work left — the `kb_review` counts by kind — which only a `cartographer-kb-doctor` session with the operator handles.
It writes no `kb-doctor` log entry: a mechanical pass is not a doctor session, and the entry would
silence Meridian's doctor proposal while the judgement work is undone (each applied check still
leaves `kb_repair`'s own entry).

`--revert <sha>` replaces the repair: it calls `repair_revert`, which undoes one `kb_repair` or
auto-repair commit (its SHA is in the KB's `git log`, reason "auto-repair (background)") as a new commit through Meridian's
ordinary write path, and refuses any other commit.

The commits of `--apply` and `--revert` are authored as whoever runs the command (D904), by the
bridge's rule: the KB's `knowledge_bases.<kb>.identity`, else `knowledge_bases.default.identity`, else what git resolves in the
folder the command runs in, and only inside a work tree. An empty entry sends no author, an invalid
one sends none with a warning; without an author Meridian authors the commit as the token. A
scheduled run outside any repository is therefore authored as its token unless `knowledge_bases.<kb>.identity` or `knowledge_bases.default.identity` names
someone.

Exit codes: `0` nothing left to do, `3` only judgement work or checks that are not safe to run unattended remain,
`2` error. `--json` prints the report as an object (`checks`, `review_total`, `review_by_kind`,
`remaining`). Not to be confused with `cartographer doctor`, which checks Compass's provisioning.

### `cartographer kb secrets init <kb> --recipient <age-pub> [--key-file <path>] [--force] [--data <dir>] [--config <path>] [--local] [--server <name>]`

Enables secrets on a KB with one command (#1911). The creation rule of the root `.sops.yaml` (`secrets/.*\.sops\.yaml$`, one age recipient) is written through the running server by the admin-only `secrets_init` tool and committed in the normal write flow (when the health call is **refused**, no service listens: the command opens the KB's clone, takes the process lock, writes and commits the rule with the same subject and pushes best-effort, printing `service not running: wrote the rule in the clone directly`, as `kb reauthor` and `kb attach` do; an HTTP answer, a 401 included, or a timeout keeps the server path and its error, #2278); the key is installed here, on the server machine, as `<credentials_dir>/<kb>.age` with mode `0600`, because `--key-file` is a path of the operator's machine and no MCP call writes a credential (D2039). Like `kb reauthor` it is local (`--data`, `--config`, `--local`, D177): the tool call goes to the server `--config` describes (its `http:`, else `127.0.0.1:39273`), never to the client's `server_url`, and needs a token that is an administrator's. A KB the server does not mount is `no KB named "<kb>" on <server>; mounted: …`, and on the direct path `no KB named "<kb>" in <data dir>; mounted: …` listing the KBs found there (#2284), the name compared byte for byte with the data dir entries (a different case is refused even on a case-insensitive filesystem; `kb rename` and `kb unmount` do the same, #2345); a 401 answers `no bearer token was sent` or `the bearer token was rejected`, followed by `the token is read from auth/token of <path>/.cartographer.yaml, not from $CARTOGRAPHER_TOKENS`, and nothing after it (no generic "check the bearer token/env var", #2346): this command takes its bearer from the client config only (#2284). The server-path message is the same for `kb repair <kb>` and `reindex --kb <kb>`, and `kb rename`/`kb unmount` use the data-dir wording; the stale-selection text is only for a name read from `.cartographer.yaml` (#2198). **It needs no restart**: the server resolves the key on each read, so `kb_status` `capabilities.secrets` reads `enabled` on the next call.

Everything that needs no write is checked first: the recipient has the shape of an age public key, `--key-file` is an age identity (size capped, never printed) that holds the recipient, and the target `<kb>.age` is a regular file. A different existing rule or key is refused without `--force`, before anything is written; the same rule or key is a no-op (`unchanged`). `--force` replaces the whole `.sops.yaml` and the key file but does **not** re-encrypt the files already under `secrets/`: the output says to run `sops updatekeys` on them. Without `--key-file` only the rule is written, and the output names the file still to add. The command is idempotent: if the key install fails after the rule is committed, run it again. Output is one line per effect (`rule: created|unchanged|replaced`, `key: installed|unchanged|replaced|not given`). Exit `0` done or unchanged, `1` refusal or failure, `2` usage.

### `cartographer kb reauthor <kb> [--apply] [--json] [--data <dir>] [--config <path>]`

Recovery for a push a remote refused because of who authored or committed its commits (a membership
push rule, a private-email rule; D1063). It re-authors, under the identity the server file configures
for the KB (`git.identities`, the rule `serve` applies at mount), the commits that exist
only in the local clone, then pushes. The preview runs without an identity configured, lists the commits it would rewrite and names the
key to set (`identity_missing` in `--json`); `--apply` refuses until one is set: rewriting with the
fallback identity would reproduce the problem. The sync alone already re-authors a commit made by
exactly the server identity (D950); this command is for what it leaves alone, a commit authored by a
token (`<token id> <cartographer@host>`), and a commit authored by a person the remote does not accept, the case left when `git.identities_only` is turned on. A commit a Surveyor authored as `surveyor/<perimeter>/<replica>` before the `Cartographer-Surveyor` trailer (D2392) gets that trailer in its message, so it stays attributed. When the refusal was only inferred (the remote gave no reason, D2157), check the remote's rules too: a protected branch or another hook prints the same.

Like `kb unmount` it is offline and local (D177: `--data`, `--config`, `--local`), because it needs the server config and the clone on this machine and operator authority, not a token. It takes the KB's advisory process lock, so a running service does not have to be stopped, fetches `origin` with the KB's credentials, and moves the branch with a compare-and-swap `update-ref`, so a write racing it makes the rewrite fail instead of being lost. A clean tree stays clean: only the rebase of a branch that is behind (below) updates the working tree, to the rebased tip; nothing else is touched. A name that is not a mounted KB is `no KB named "<kb>" in <data dir>; mounted: …`, as `kb secrets init` and `kb unmount` answer.

Without `--apply` it is a preview: every commit ahead of the upstream with its author, committer and
subject, marked `*` when it would change; nothing is written. `--json` prints
`{kb, branch, upstream, no_upstream?, identity, commits:[{sha, author, committer, subject, rewrite}], apply, rewritten, pushed, error?}` (`no_upstream: true` with an empty `upstream` on a branch never pushed, below; after a failed push, `rewritten` says the rewrite worked, `pushed` is `false` and `error` says why). With `--apply`, commits that already carry the identity are pushed without being rewritten.
`--apply` replaces author and committer, keeping message (so the `Cartographer-Author`, `Cartographer-Token` and `Cartographer-Host` trailers stay as the record of who really wrote), tree and dates, logs the old → new count on stderr (the branch reflog records the command), and pushes through the normal path. A running service recomputes its sync status at its next sync or write.

It refuses, with exit `2` and a one-line reason, when: the remote's history was rewritten and the clone still holds the removed commits, or a published branch is gone ([concurrency](concurrency.md#remote-synchronization); the preview refuses too); there is no identity configured; the directory is
not a git clone with an `origin`; `HEAD` is detached; a rebase or merge is in progress; the fetch fails (what
is only local must be proven against the remote); the commits ahead of the upstream hold a merge
or a root commit (a never-pushed branch accepts its root commit, below); any of them is already reachable from another remote ref (published history is never
rewritten); or the rebase below conflicts. Exit `0` is done or nothing to re-author. A branch **never pushed** (`origin/<branch>` does not exist after the fetch, e.g. the first push of the scaffold to an empty remote was refused) has no upstream to compare with, so every local commit is unpublished: the preview says `no upstream yet` (`no_upstream: true`, `upstream` empty in `--json`) and lists all of them from the root commit, and `--apply` re-authors them all, the root commit included (it is recreated without parents, with the same tree, dates and message), then pushes as a first push that creates the remote branch. A merge in that history, or a commit already reachable from another remote ref, is still refused. A branch that is only **behind** the upstream is not a refusal (D100006): the preview says `N commits behind`, and `--apply` first rebases the commits ahead onto `origin/<branch>` itself, as the next sync would, committing as the configured identity, then re-authors and pushes (stderr says `rebased N commits onto …`). Only a conflict refuses (one only in a reserved file too: the server settles that with a merge commit, which cannot be re-authored): nothing changes, and the text names the next steps (any write or a restart so the sync records the conflict, `conflicts_list` and `git_conflict_resolve`, then `--apply` again). After `--apply` the report lists the commits as pushed (new SHAs, `rewrite: true` on the rewritten ones), `behind` is `0` and `rebased` counts the upstream commits rebased onto.

### `cartographer kb attach <kb> --remote <url> [--data <dir>] [--config <path>]`

Gives a KB created with `--no-remote` (D134) the origin it lacks: it adds `origin`, checks the remote (fetching without tags) and pushes the KB's current branch with `git push -u`, never forced. Like `kb reauthor` it is offline and local (`--data`, `--config`, `--local`, D177) and takes the KB's advisory process lock, so a running service does not have to be stopped, **and needs no restart**: the remote of a KB lives only in the git config of its clone, nothing is written to the server file, and the server reads it at its next sync decision, so the KB syncs on its next read or write. `sync_status` and `kb_status.push_state` stop saying `no_remote` as soon as the clone has an `origin`.

Accepted remotes: an **empty** repository, or one whose only branch is the KB's current branch and whose tip is an ancestor of the local `HEAD` (or equal to it), so the push is a fast-forward. Refused before any push, with the reason: other branches present; a different branch name; a tip that is not an ancestor (diverged or ahead of the KB); tags only; a forge's initial commit (README, LICENSE, `.gitignore`), which `kb create` adopts by building a new KB on top of it and which cannot be done to a KB that already has history (empty the repository, or `kb clone` it if it holds a KB). There is no `--force`.

A KB that already has an `origin`: the same URL is a no-op (exit `0`, no network); another URL is refused, since changing or removing a remote is a `git remote` operation done by hand. The three network calls use the KB's own credentials (`<kb>.ssh`/`default.ssh`, `<kb>.token`/`default.token` of the credentials directory, D905), so the check proves what the server will do; with none it is the ambient git behaviour of `kb create`. A URL that carries a password (`https://user:token@host/...`), a user name on an http(s) URL (where a token goes), or that cannot be parsed is refused with exit `2`: it would be written to `.git/config` (`kb create --remote` refuses the same URLs the same way, before it writes anything, #1851) (`ssh://git@host/...` and `git@host:path` are fine); use a credential helper or the credentials directory. The URL is printed redacted everywhere.

**Atomic on failure**: any refusal or failure (unreachable remote, rejected push) removes the `origin` it added, so the KB is exactly as it was and the server does not push by itself on its next write. A push refused for the commits' author hints at `kb reauthor`. Exit `2` is usage and validation, `1` a refusal or failure, `0` attached or already attached.

### `cartographer service sync-timer <action>`

The scheduled sync trigger (D140) for clients with no session-start hook, or one that fires only in
some sessions (Kiro, D300). With `auth: true` it authenticates from the token file `connect` wrote
(D699), since a timer inherits no shell exports; the units and the cron entry set `PATH` themselves (the binary's directory, the installing shell's, the package managers'). It is distinct from the
**server** service below, with its own unit files:

```bash
cartographer service sync-timer install [--interval 30m]
cartographer service sync-timer uninstall
cartographer service sync-timer status   # exit: 0 active, 3 installed but inactive, 4 not installed
```

| Platform | Files | Logs |
|---|---|---|
| macOS | `~/Library/LaunchAgents/com.cartographer.sync.plist` | `~/Library/Logs/cartographer/sync.log` |
| Linux (systemd) | `~/.config/systemd/user/cartographer-sync.{service,timer}` | journal (`journalctl --user -u cartographer-sync`) |
| Linux (cron, no systemd) | block `sync` of the user crontab, definition `~/.config/cartographer/cron/sync.cron` | `$XDG_STATE_HOME/cartographer/sync.log` (default `~/.local/state/cartographer`, via `sync --log-file`) |
| Windows | `%LOCALAPPDATA%\cartographer\tasks\sync.xml` → Scheduled Task `\Cartographer\Sync` | `%LOCALAPPDATA%\cartographer\Logs\sync.log` (via `sync --log-file`) |

`install` is idempotent (it overwrites and re-registers); an `--interval` under one minute (Task Scheduler's floor, and a unit or plist holds whole seconds) is refused with exit 2 before anything is written; the plist, the units and the default `server.yaml` are written through the symlink guard, so a link planted at one is refused, never written through (the Windows task file `sync.xml` and its log directory are not covered by that guard); uninstalling a timer that is not
installed is a success. On cron the interval is rounded up to whole minutes, and from an hour up to
whole hours capped at daily (`*/n` fires at :00, :n, ... of each hour, not n minutes after the last
run); uninstall strips the block and keeps `sync.cron` if the crontab still holds it. The per-user scheduler belongs to the account, not to `$HOME`: when
`$HOME` is not the account's home directory (a sandboxed run, the e2e suite), the Meridian service
and the sync timer write their unit files under `$HOME` and register nothing,
so a sandbox never replaces the account's own jobs (#683); `connect` and `setup` then print `sync timer not installed: HOME is not this account's home (expected in tests)` as a plain line, not a warning. The timer runs plain `cartographer sync`: `sync` has no trust flag to give it (D906; `workspace bind codex --trust` is a separate, explicit command),
and an MCP descriptor still needs the local approval an unattended job cannot give. `setup` and `connect` install the timer themselves when a connected provider has no
session hook, or one limited to some sessions (D325); `setup` lists it in its plan. `uninstall` is
the explicit opt-out, remembered as `sync_timer_opt_out` in the machine file (so `connect` does
not reinstall it, and `doctor`'s `trigger` check is info rather than a warning); `install` clears
it. `connect --dry-run` and `reconnect --dry-run` take the same decision as the real run (opt-out, unreadable config, timer present) and print `[dry-run] would install the sync timer` only when it would install. `disconnect` removes the timer when no remaining client needs it, without an opt-out. `status`
only names the command.

On Windows the trigger is a repetition at the configured interval with *start-when-available*
(systemd's `Persistent=true` analogue: a run missed while the machine was off happens as soon as it
is on), and the interval reported by `status` is read back out of the definition on disk, so there
is no second source of truth. The log file is what makes a failing background sync diagnosable
there: a task's own history records exit codes only, and is disabled by default on many machines
([D217](decisions/D217-the-native-service-on-windows-is-a-per-user-scheduled-task.md)).

### Headless hosts, CI and agent containers

`connect` and `sync` run fully non-interactively; no flag is missing for an unattended host. Compass is not a workload: the binary runs next to the agent and writes under that agent's `$HOME`. The two scenarios below are listed in [deployment](deployment.md) §Deployment scenarios.

**Non-interactive `connect`.**

```bash
cartographer connect claude --no-input \
  --server-url https://kb.example.com/mcp --auth --token-env CARTOGRAPHER_TOKENS --kb all
```

- A provider named positionally forces the non-interactive path. With none named and no agent detected the command exits 1 and writes nothing.
- A server that mounts two or more KBs needs `--kb` on the first connect. `--kb all` reads Meridian's KB list, so a connect made where Meridian is unreachable (an image build) names the KBs instead.
- The token is the variable `--token-env` names. `connect` copies it to `~/.cartographer-token` (`0600`) so a run without the variable still authenticates, but **the agent's own process must export the same variable**, because the MCP entry references it.
- A plain `http://` URL on a non-loopback host is refused unless `--allow-insecure-http` (§Transport security).

**One-shot `sync`.** `cartographer sync` is idempotent, exits 0 on success, 2 when a KB failed (it wins over 3) and 3 when the symlink guard refused a write (an MCP entry or an artifact, as `connect`; one stderr line names provider and parts, which tells it from 3 as "client lock denied"; not on `--dry-run`; a refused hook registration or removal stays a warning, unless its file changed meanwhile; D2118) or a write was denied for lack of permission (EPERM/EACCES, a sharing violation: that provider is skipped, the others are synced, and the line `sync could not write these providers, which are NOT synced` names each with the path and `restore write access to <path>`; its lock entry stays as it was, so the next run retries it; #2242), and checks the token variable or file before any network call. It has no daemon, watch or interval flag: periodicity comes from `service sync-timer`, from the agent's session-start hook where one exists, or from the host's own scheduler.

**Headless always-on host** (a VM, or a container with an init system). Install the binary with `install.sh` (`CARTOGRAPHER_INSTALL_DIR` for a path that is not root's; `CARTOGRAPHER_INSTALL_TAG` pins the tag of the Server and avoids version skew), run `connect` as above, then `cartographer service sync-timer install --interval 30m`. On Linux that is a systemd **user** timer, so the host also needs `loginctl enable-linger <user>` to survive logout, as for the Server's user service. Where there is no user manager, a scheduler or a loop runs `cartographer sync`.

**CI, a devcontainer or an agent pod.** The binary goes **in the agent's image**: `COPY --from=ghcr.io/beppetemp/cartographer:<tag> /usr/local/bin/cartographer /usr/local/bin/cartographer` (a static build), or `install.sh`. No client image is built. Run `connect` at container start, or at build time with explicit `--kb` names; run one `sync` before the agent starts; keep `$HOME` writable; take the token from the platform's secret as an environment variable; set `CARTOGRAPHER_NO_UPDATE_CHECK=1`; and point `--server-url` at the HTTPS URL of the Server (for an agent pod, the Ingress URL).

**What the recipes leave to a person.** A KB's hooks, executable files and MCP descriptors stay `needs_approval` on an unattended client until someone runs `cartographer approve` (§Approval of MCP descriptors, hooks and executable files). The recipes never pass `--yes` for it.

### `cartographer service <action>`

Manages the **server** as a native user service on the machine (local mode, D73):
launchd on macOS, systemd user unit on Linux, a per-user Scheduled Task on Windows
([D217](decisions/D217-the-native-service-on-windows-is-a-per-user-scheduled-task.md)). None of the
three needs administrator rights. Client and server are the same binary: the Compass subcommands
talk to the daemonized server over loopback.

```bash
cartographer service install [--config <path>] [--data <dir>] [--http <addr>] [--no-tray] [--config-only]
cartographer service install --wsl [<distro>]   # Windows: the server runs in that WSL distro
cartographer service uninstall|start|stop|restart
cartographer service tray install|uninstall|status   # the status icon's autostart (D1482)
cartographer service restart --wait [--config <path>]   # graceful, version-gated (D121)
cartographer service status        # exit: 0 running, 3 installed but stopped, 4 not installed
```

Every service definition (launchd plist, systemd unit, cron definition) is written and removed through `internal/safewrite` (D148): a symlinked destination or parent directory is refused with an error naming the path, and uninstall removes only a regular file.

`--config-only` writes the config and creates the data directory exactly as `install` does and installs nothing: for a host with no service manager, where plain `install` exits 2 before writing anything and prints the manual route (see `deployment.md`, "Hosts without a service manager"). It prints the `serve` command to start by hand and exits 0. `connect` does not offer to install the service on such a host.

**Windows with WSL** (`deployment.md` §Windows with WSL). In a WSL2 distro `service install` also registers the Windows task `\Cartographer\WslKeepAlive` (S4U, else an interactive token with `wslg.exe`; a warning naming the `.wslconfig` alternative when neither, or interop, is available) and, on systemd, runs `loginctl enable-linger`; `service uninstall` removes the task. On Windows, `service install --wsl <distro>` (a bare `--wsl`: the single running distro) runs the install inside the distro and writes `%LOCALAPPDATA%\cartographer\wsl-server.json`; while it exists, `install`, `uninstall`, `start`, `stop`, `restart` and `status` run `wsl.exe -d <distro> -- cartographer service <verb> <flags>` with the terminal attached and exit with its code (`status --json` passes through), and a delegated `uninstall` removes it. `sync-timer`, `tray` and `ensure` are never delegated. Refused before delegating: a Windows path in `--config`/`--data` (they are paths inside WSL), a registered native `\Cartographer\Serve` task (both removal routes are printed), a distro without cartographer (the `install.sh` command is printed; exit 2). A version different from `cartographer.exe`'s is a warning. No marker, no delegation.

`cartographer wsl keepalive` (internal, not in the usage text) is what the keep-alive task runs inside the distro: it refuses outside WSL (exit 2), blocks until SIGTERM/SIGHUP/SIGINT and exits 0; on the cron backend it runs `service ensure`'s logic at start and every 60 s, logging an error to stderr and carrying on.

`service install` first loads an existing server config with the loader the server uses, on every platform: a file it cannot load (for instance a double-quoted Windows path, whose `\U` is an invalid YAML escape) is refused with the file named and nothing stopped, written or registered (#2221). `--config-only` runs the same check before it writes anything (#2242).

Re-running `service install` leaves the installed definition and the running process in agreement: on Linux a unit that was active is restarted after `enable --now` (which alone leaves a running unit alone), as launchd and the Scheduled Task already are. The launchd plists escape every path as XML, so `R&D` in a path is valid.

**Proxy and internal CA (#1966, [D1984](decisions/D1984-service-proxy-env.md)).** A service starts from a minimal environment, so `service install` records exactly `HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY` and `SSL_CERT_FILE` (and their lowercase forms) from the environment it runs in, and no other variable, in `service.env` beside the server config (`NAME=value` lines, mode 0600, written atomically, removed when none is set). `serve` reads it before anything else (the file beside its `--config`, or the one `--env-file <path>` names, which release-candidate definitions pass) and honours only those names, plus the `CARTOGRAPHER_SUPERVISED=1` marker the Windows install adds (a process started with its own marker keeps it); an unknown or malformed line is ignored and logged by its key, never its value. The launchd plist and the systemd unit also carry the values inline and are then written 0600; the Windows task and the cron backend carry no flag for it, so no credential is on a command line or in the task XML. A variable removed from the shell leaves the files at the next explicit `service install`; `upgrade-repair` and a binary switch keep what is recorded whatever their own shell has. `service status` prints an `env:` line with the recorded names, never the values; `doctor` does not report them. `service uninstall` removes the file.

**A definition the previous stable can start (#2094, [D2111](decisions/D2111-the-service-definition-stays-compatible-with-the-previous-stable.md)).** The Windows task runs `serve --config <config> --log-file <log>` and nothing more, as the previous stable wrote it; a flag that stable does not know makes a downgraded service exit 2. `upgrade-repair` re-renders a running service's definition when its arguments differ from this binary's render, not only when the program differs. After a downgrade from a release candidate, run `cartographer service install` with the installed binary.

An uninstall (Meridian, the sync and doctor timers, the tray) checks that the job is really gone before it deletes the definition: a Scheduled Task still registered, a launchd job still loaded or a systemd unit still enabled after the de-registration failed is an error, and the definition stays so the command can be run again. On Windows `service start` fails when `Enable-ScheduledTask` does, instead of reporting a start that did not happen. On Windows the three tasks (`Serve`, `Sync`, `Tray`) **belong to the user who installed them** ([D1979](decisions/D1979-windows-task-owner.md)): each definition names the user in `<Principal>` and carries an explicit descriptor granting that user's SID, SYSTEM and Administrators full control, so a normal session of the same user, such as an agent's terminal, can administer them. An install from an elevated shell is not refused: it registers the same user-owned tasks and prints one line saying so, which is also how a task an older install left owned by Administrators is handed back. When the **live** descriptor of `Serve` (read from the Task Scheduler service through COM `GetSecurityDescriptor`; the cmdlet's `SecurityDescriptor` is the definition XML's and can read as granted while the live one is not, #2179) does not grant the user full control (an older elevated install), the elevated install stops the running server, deletes the task and registers it again, because an overwrite keeps the old descriptor; if the new registration is then refused the old definition is registered again from the file on disk, and when that fails too the error says the task is gone and gives the command; a probe that cannot read the descriptor prints one warning line and changes nothing; a shell that is not elevated keeps the refusal below. `service install` registers the task first and stops the old server only after the scheduler accepted it; when the installed definition differs (another config or binary) it stops the running server first, through the graceful stop of `service stop`, so no process is left running with no task: a definition that cannot be read to compare counts as changed, a server that survives the stop fails the install with the old task untouched, and a registration the scheduler then refuses starts the old task again ([D2158](decisions/D2158-service-replace-stops-first.md)). Then it asks what holds the listen address of the new config (a server of the installed task already on that address is not asked about): a foreign program, a program that accepts the connection and never answers `/health` (named as such in the refusal, and not called foreign by `service status`, since a busy server is as silent), or a Cartographer server the task did not start, is refused with the same two messages as the cron start, and the refusal changes nothing: the old server keeps running and the installed task and its definition are as they were (#2179). The check runs again once the old server is stopped; a listener that appears then, or a start that fails, registers the previous definition again and starts it if it was running. `service status` without `--config` reads the config from the installed task definition, not the default `server.yaml` (#2179). `service restart` signals the shutdown event, waits for the old server to exit and starts the task; it runs `Enable-ScheduledTask` only when the task is `Disabled` (what `stop` leaves), so it needs only the right to start it. `upgrade-repair` re-registers each installed task (`Serve`, `Sync`, `Tray`) whose definition has no descriptor, without stopping anything, and, at the same version, replaces the live descriptor of `Serve` with the one the definition carries when it does not grant the user full control (a warning with the remedy when the scheduler refuses); the install that repairs the descriptor sets it the same way after registering, so the entry the scheduler adds for the user is not left behind (#2221); `connect`/`service tray install` also register the tray before stopping a running one; a change the scheduler refuses for lack of rights says whose task it is and which command to run once from an elevated terminal (`service install`, `service sync-timer install` or `service tray install`).

Plain `restart` restarts the unit and returns. `restart --wait` gracefully replaces the process
(`SIGTERM`, so in-flight requests drain) and only prints success once `/health` proves the
installed binary version is serving from a new process (its `started_at` differs from the one
read before the restart, D266, and, when `/health` reports a `build`, it is the installed binary's: a rebuild under the same version string is not the replacement, [D2164](decisions/D2164-health-build-identity.md)); `--config` selects the config used for that verification,
and is otherwise unnecessary because the installed service definition is discoverable.

Windows takes the same three verbs to a different scheduler, so two behaviours are worth naming.
`stop` also **disables** the task, because its logon trigger and its restart-on-failure would
otherwise bring Meridian straight back; `start` and `restart` re-enable it first, which is why a
service stopped on purpose stays stopped and a restart after a stop still works. And the graceful
replacement is not a signal but a named event in the user's session, followed by an explicit
relaunch of the task — nothing else would restart a process that drained and exited cleanly.
`restart` and `uninstall` wait for the old server to exit before starting or unregistering the task,
and from another logon session (SSH), where the event cannot be reached, the task is stopped
instead and the command says so (D266).

`service install` also installs the **tray** (`cartographer tray`, below) so it starts at logon: a
LaunchAgent `com.cartographer.tray` on macOS, a Scheduled Task `\Cartographer\Tray` on Windows, started
at once so the icon appears without logging off; Linux has none. A failure to register it (an SSH
session has no GUI) is a warning, never an install failure. `--no-tray` or `service tray uninstall`
opts out and the choice is remembered (`tray_opt_out` in the machine file), so `upgrade-repair` does
not bring it back; `service tray install` clears it. `service uninstall` removes the tray with the
server, unless the client config has a connected agent: the tray then shows that client's server, so it is kept and the command says `status icon kept: …` (`service tray uninstall` removes it). `upgrade-repair` re-renders and restarts the tray (also when the service is stopped, and for
installs that predate it) so a tray running the previous binary picks up the new one; a tray failure
there is a warning and never changes the exit code. With no local service installed `upgrade-repair` refreshes a tray that is already installed (a client-only machine's tray runs the previous binary after an in-place update) and, on macOS and Windows, installs one when there is none, a connected agent, no remembered opt-out and a stable binary path (`status icon installed: …`; a failure is a warning; D2364, amending D1862). `service tray install` with no service and no client config prints `no server to show yet: …`. `service tray status` exits 0 when installed, 4 when not. `--no-tray` over an installed tray also removes it. On Windows, `service tray uninstall`
and `service install` stop a running tray and wait for it to exit (they first post `WM_CLOSE` to its window so the shell drops the notification icon, then use `Stop-ScheduledTask` if no window answers or the process stays); one that survives is an error and
`tray.xml` is kept so the command can be retried. On Linux `service tray install` fails ("supported on Windows
and macOS only"), `uninstall` only records the opt-out and `status` exits 4.

Operational details (generated paths, defaults, behavior with an existing config, automatic
repair on `install.sh update` and Cask upgrade) in `deployment.md` §Example: native local service
and §Upgrades, schema migration, and repo growth.

### `cartographer tray [--log-file <path>] [--interval <duration>] [--config <path>]`

A status icon for the local server or, on a machine with no local service, for the server the client is connected to, in its own process (not part of `serve`, so it stays visible
when the server is down and can restart it). Windows (notification area) and macOS (menu bar) only;
on Linux it prints an error and exits 2. `cartographer service install` registers it to start at logon
(next section). A hand-typed `cartographer tray` works too, but it lasts as long as its terminal (it does not detach itself): on a terminal it prints one stderr line saying so and naming `cartographer service tray install` (no line from the LaunchAgent or the task, which have no terminal or pass `--log-file`; `tray -h` says the same). On Windows 11 a new notification-area icon
sits in the overflow (^) menu until the user pins it to the taskbar. **The status line** is the one-line summary of a snapshot (`Cartographer 1.2.3 — 2 KBs`, `example.com: unreachable`): on Windows it is the icon's tooltip, on macOS the icon has no tooltip and the line is the icon button's accessibility label, which VoiceOver reads (the button carries an image and no title), because AppKit decides when and where the box of a status item's tooltip shows and it has been seen leaving that box on the screen away from the icon. The menu says everything the line says, on both platforms: the version and the address in the header's detail, the state in its badge (before the first probe `Checking…`, not `Stopped`), the KB count in **Knowledge Bases (n)**, the update, the commits not pushed, the missing token, a refused token in the row ``Run `cartographer reconnect` to renew the token`` and a server that answers with nothing mounted in the row `No KB mounted` (both in the idle tone), and another program answering on the address in the row `Another program answers on <addr>` (down tone); a server that reports a KB count and no KB names shows that count in the line alone.

**Log and delivery.** The tray log gets one line per change of state or version (`tray: state running version "1.2.3"`, no path or token), and one line per change of an Agents row (`tray: agent claude in_sync -> drift: <first drift reason>`, the first read counting as a change from `none`, `$HOME` shown as `~`, no token or URL query; nothing while the state stays the same), so a row that says Out of sync while `status` says in sync can be told apart afterwards ([#2356](https://github.com/BeppeTemp/cartographer/issues/2356)). On macOS the poll keeps only the newest snapshot and wakes the main thread through the GCD main queue; the main thread also takes it when the app finishes launching and when the menu opens, and logs `tray: menu shows state <state>` when a state reaches the menu, so a menu stuck on its placeholder shows as a missing line ([#2183](https://github.com/BeppeTemp/cartographer/issues/2183)).

**After an upgrade (#2518).** The tray records its executable at start (launch path, resolved target, size, mtime) and re-checks on every poll tick (not when the menu opens); two consecutive checks that find it replaced or gone make it log `tray: executable changed (<old> -> <new>)`. On macOS it then logs `tray: restarting on the new executable`, exits non-zero and launchd's `KeepAlive` relaunches it on the new binary, so a Homebrew upgrade needs no `upgrade-repair` for the icon; Quit still exits 0. The exit happens only while the path the tray was launched as still exists (a plist that names a versioned Cellar path that the upgrade removed would leave launchd retrying a missing file): then it behaves as on Windows, logs `tray: restart the tray to use it` once, shows the row, and keeps checking each tick, exiting for the relaunch if a build appears at that path again. A tray started by hand on macOS (not by launchd) quits on an upgrade instead of restarting. On Windows, whose task does not relaunch, the tray logs `tray: restart the tray to use it` once, keeps running and the menu shows `Cartographer was upgraded: restart the tray` until it is restarted (`service tray install`, or logging off and on).

**Which server (D1862).** With several in the client file each is probed with its own token, and the icon shows the worst state (the KBs of all when all are well). On every tick the tray looks at the installed service definition. A local service installed → the local server, as described below. None → the server of the client config (`server_url`; the client config is read on every tick, so a `connect` to another server is followed). No client config file either → the local path unchanged (a server run by hand shows Running, nothing answering is "Not installed"). Never both. An explicit `--config` forces the local server whatever the client config says; `--config` applies to the local server only. A client config that cannot be parsed keeps the last good server, or shows unreachable, and the error is logged once.

**Client mode** probes `/health` of `server_url` with that URL's scheme and the client's rules (`client.CheckServerURL`, `allow_insecure_http` / `CARTOGRAPHER_ALLOW_INSECURE_HTTP`; no forced `http://`, no loopback rewrite) and the client token, resolved as `sync` does (the literal, the `${NAME}` variable, then the private token file `connect` wrote, which is what a tray started by launchd or the Task Scheduler can read). The token is sent in the `Authorization` header of a second `/health` request only, after the anonymous one answered like a Cartographer server, never shown or logged; with `auth: true` and no token the probe is anonymous, so the KB list is absent and the menu says `Token not available`. The status line names the server host (`example.com 1.2.3 — 2 KBs`, `example.com: unreachable`, `example.com: starting…`) and the header badge reads Unreachable instead of Stopped. A 200 whose `/health` is not a Cartographer server's (no `version`) is Stopped with `another program answers on <host>` and the badge `Port in use`, as in the local mode (#1998). The menu is read-only: the header, update and Agents rows, the KBs, Open Atlas (on `<server_url without /mcp>/ui/`; always offered, since `/health` does not say whether the server serves the Atlas) and Quit. Restart Service and Open Log are not shown. Open Atlas and the KB entries accept `https://` and a reverse-proxy path prefix (a path ending in `/ui/`, no `.`/`..` segment, no userinfo or fragment).

A server that reports KBs with a failed or stale push adds `N KBs not pushed` to the status line and a `Commits not pushed` row (busy tone) to the menu: the count only, the KB names and remedies are in `cartographer status`. While a Surveyor is failing on a KB (the `surveyor` object of its `/health` entry, §`cartographer status`) a running icon takes a **dot** at the bottom right; a stopped, starting or not installed server keeps its own icon, which takes precedence. Right under the header the menu shows `Surveyor on <kb>` with `Failing since 9 Jan` at the right (busy tone), then what to do, and with more KBs `and 1 more KB` (`and N more KBs`): the named KB is the one failing for longest. The status line says `Surveyor not working on <kb>` (or `on N KBs`) after the KB count. A warning that arrives while the menu is open shows in the icon at once and in the menu at the next opening. With several servers the warnings of all of them are merged, and the rows stay in the menu when another server is down, under the stopped icon. A tray without a token on a server with auth on sees no KB and so no warning.

Before the first probe the status line reads `checking…`, not `stopped`. An address where a program answers that is not a Cartographer server (a 200 without the `version` of its `/health`, a body that is not JSON, any other status) is Stopped, never Running: the status line reads `another program answers on <addr>` and the header badge `Port in use` (#1998). The tray reads the local server's `/health` every `--interval` (default 5 s, minimum 1 s; each probe waits up to 5 s; a Running tray turns Stopped only after 3 consecutive probes that timed out or were lost, so a busy server shows no flicker, while a refused connection, a restart in flight or a foreign answer shows Stopped at once, #2236), taking the
address from the installed service definition on every tick (`--config` overrides the config path used
only to read that address and the Atlas URL; Restart service calls the manager without it). A tick reads the definition file's presence and the config and probes `/health` once: it runs no scheduler command (`launchctl`, `systemctl`, PowerShell). For the
Agents rows it also runs what `cartographer status` runs, off the poll loop: it reads Compass
config, the lockfile and the agents' files and asks the Meridian it is configured for (authenticated, like
`status`), which may refresh the repository-path cache as `status` does. It never writes server or KB
state; it acts only through `service restart`'s code path and the system "open". The icon is the brand mark (Coordinate; the micro variant, without
the inner arc, below 32 px) and its **shape** tells the state, because a macOS template image is
tinted by the system: the mark = running (also a server that answers `ready: false` without bootstrapping, e.g. no KB
mounted: the menu badge reads "Not ready" and the line says `no KB mounted` or `not ready`, #1491), the mark without its point = starting (bootstrapping only), the mark crossed by a slash = stopped, the mark dimmed = service not installed; a running mark with a dot at the bottom right = a Surveyor is failing.

Menu (D1495), top to bottom: "Cartographer" with the state at the right (Running, Not ready, Starting…, Restarting…,
Stopped, Not installed, or Checking… before the first probe) over the version and the address; a refused token in the row ``Run `cartographer reconnect` to renew the token``, another program answering on the address in the row `Another program answers on <addr>` and a server that answers with nothing mounted in the row `No KB mounted`, each only in its state; "Update available" with the newer
release, when `/health` reports one; an **Agents** section, one row per connected agent client with
"In sync", "Out of sync" (real drift), "Approval pending" (the only difference is an artifact waiting for `cartographer approve`), "No access" (a bound workspace this process cannot read, EPERM/EACCES: not judged, not drift) or "Not checked" (anything else `status` could not judge) at the right, or "None
connected"; the badges come from typed fields of the `status` snapshot (`no_access`, `approval_pending`), never from its text, and `status` reports such a workspace as `[no access]`, not `[moved]`. A hint row follows the agents when one has no access (macOS: System Settings → Privacy & Security → Files and Folders, or Full Disk Access; elsewhere a generic line) and when an approval is pending (`cartographer approve`) (#2216); read at start, every 5 minutes, whenever Meridian comes back and whenever the menu is about to be opened (macOS: the menu opening; Windows: the pointer reaching the icon or a click). Never two reads run at a time, and a request starts at most one read every 10 seconds (the 5 minute and server-came-back reads do not wait for that window). A request the window or a running read cannot serve is remembered and read when the window ends (at the next 5 s tick at the latest), so opening the menu, running `sync` and reopening it within 10 seconds still ends in the right row. A read that finishes is shown at once; a macOS menu that is open is redrawn only when the Agents rows changed (any other change waits for the next opening, so an open KB submenu is not closed under the pointer);
**Knowledge Bases (n)**, a submenu of the KBs `/health` lists, each opening the Atlas on that KB
(`/ui/?kb=<name>`); then Open Atlas (greyed when the config has no web UI), Restart Service (runs off
the UI thread, disabled while in flight and when no service is installed), Open Log, Quit (the tray
only; Meridian keeps running). On macOS the information rows are drawn in the label colour with the
states coloured (the brand's accent for Running and In sync, orange, red, blue for an update; fixed sRGB values per appearance in `internal/tray/tone.go`, each at least 4.5:1 against the light and the dark menu, pinned by a test) and the
actions have ⌘O, ⌘R, ⌘L, ⌘Q while the menu is open; Windows shows the same rows as plain text. `--log-file` appends the tray's own log there, as for `serve`. Either mouse button on the icon opens the menu on both platforms (a double-click has no action). A second tray exits silently with status 0: Windows by a named mutex, macOS by an `flock` on `~/Library/Application Support/cartographer/tray.lock`. A `Status` error that repeats is logged once, again when the message changes or after a success. A Running server whose probe times out or is lost stays Running until three probes in a row fail (a busy server answers `/health` late, #2236); a refused connection, a restart in flight and every other failure show Stopped at once.

### `cartographer import`

A mechanical import scaffold (D74 WP2), a sibling of the agentic `cartographer-kb-import` skill
(`internal/skillbundle/bundled/cartographer-kb-import/`): unlike the other subcommands, it doesn't talk to the
server, it operates directly on a local clone of the KB (`--kb`). It walks the `.md` files under `--source`
(recursively, skipping hidden directories; a symbolic link and a file over 600 000 bytes are skipped with a line on stderr and counted as skipped), maps each source directory onto a destination map (or
expanded concept), fills in the frontmatter (never overwriting a field already present), and writes via
`kb.Open`+`WriteConcept`. By default it leaves the working tree for the operator to review; `--commit`
creates one final commit containing only the paths written by that import.

```bash
cartographer import --source ./obsidian-vault --kb ./kb-clone \
  --default-map notes --map people=clients/people --dry-run
cartographer import --source ./obsidian-vault --kb ./kb-clone \
  --default-map notes --map people=clients/people
cartographer import --source ./docs --kb ./kb-clone \
  --default-map notes --dir-as-concept --commit
```

| Flag | Default | Description |
|------|---------|-------------|
| `--source` | *(required)* | Source directory to import |
| `--kb` | *(required)* | Local clone of the destination KB (already initialized) |
| `--default-map` | `""` | Default map for source directories with no `--map` (D77) |
| `--map` | *(repeatable)* | Per-directory mapping `<srcdir>=<map>` (`srcdir` relative to `--source`, `.` for the root) |
| `--dry-run` | `false` | Prints the mapping plan (source → concept id) without writing |
| `--commit` | `false` | Makes one final commit containing only import-written paths; pre-existing dirty work is untouched. Its author and committer are the operator, the identity git resolves for the KB's folder, else Meridian (D904, D950) |
| `--message` | `import: <source> -> <kb>` | Commit message; implies `--commit` |
| `--dir-as-concept` | `false` | Promotes a source directory with `index.md` (or `README.md`) into an expanded concept and keeps its satellites together |
| `--overwrite` | `false` | Replaces a concept that already exists in the KB. Without it an existing concept (curated frontmatter, body, `status`) is left untouched, counted in `skipped` and named on stderr; `--dry-run` marks it |

**`--map` covers a subtree.** Resolution is longest matching prefix, then `--default-map`, then the
unmapped error (D162): `--map a/b=m` covers `a/b`, `a/b/c` and below, a more specific `--map a/b/c=n`
wins for its own subtree, and matching is at **segment boundaries**, so `a/b` never covers `a/bc`. `.`
is a legal source and covers everything, so a corpus with many source directories needs one flag per
subtree, not one per directory.

**The matched prefix is replaced, not appended to**: `--map a/b=m` sends `a/b/c/page.md` to `m`, not to
`m/c`. The destination is a *map* (or `map/expanded-concept`) and the write path caps concept depth at
three segments, so mirroring an arbitrarily deep source tree cannot work; preserving hierarchy is what
`--dir-as-concept` is for. Two `--map` flags with the same source are an error rather than the later
one silently winning, and a `--map` that matches nothing warns — otherwise a typo falls through to
`--default-map` unnoticed. `--dry-run` names the flag behind every destination, which is how you check
all of this.

**An existing concept is never replaced silently.** A second import after curation would otherwise
destroy the curation: the concept of the same id is skipped (stderr names it, the summary counts it as
skipped) unless `--overwrite`, and `--dry-run` opens the KB read-only to mark every collision. Source
names that slugify to the same id get distinct `-2`, `-3` suffixes even when one of them already reads
`foo-bar-2.md`; `.md` is recognised whatever its case (`Upper.MD` imports as `upper`, its links rewritten).

**`import` takes the KB's advisory lock** and fails fast when Meridian holds it (D155), naming the
holder and the `service stop … && service start` sequence: it writes into the same directory the
server's sync loop manages, and the two interleaving corrupted the git index. `--dry-run` writes
nothing and never contends for it.

**The search index is not updated by this process.** `import` writes through the KB write path but
from outside Meridian, so Meridian's FTS index knows nothing about it: until it is rebuilt `search` returns nothing
while `concept_list` sees everything. On completion the command rebuilds the index of **that KB only**, and only when the local server (the service config's `data:` or a `kbs[]` path) mounts the directory given to `--kb` and Compass points at a loopback server; for a clone Meridian does not serve, or a remote server, it prints the `cartographer reindex` instruction. It never changes the exit code: the import
itself succeeded.

**`import` rewrites markdown links.** Every `[text](path.md)` whose target is part of the same
import is rewritten to the destination's relative form, computed from the file it lands in — the
base lint uses since D149, so the importer's output no longer generates findings against itself.
Worth knowing before building a preprocessing step in front of it: if the caller has already
rewritten links into ID space, this pass either undoes that or leaves them unmapped. The workable
arrangement is to stage the corpus with its final map names and run `import` with identity
mappings, so the rewriting is a no-op. Wiki-links `[[id]]` are never touched.

For every file: if it already has YAML frontmatter it's preserved, only adding missing fields;
otherwise it synthesizes the minimum — `title` from the body's first H1 (fallback: file name), `type: Note` if absent
(`WriteConcept` always requires it — a deviation from the original spec, see
[D74](decisions/D74-import-of-external-non-okf-wikis-kbs-kb-import-skill.md)) — and
in both cases it adds `status: imported` only when `status` is absent (an existing status is never
overwritten, so a file that already has one stays out of the `imported_draft` lint, a warning that
keeps the curation backlog visible across sessions). Relative markdown links `[text](path.md)`
are rewritten best-effort against the new layout; wiki-links `[[...]]` are left as-is
(D72). A source directory with neither `--map` nor `--default-map` fails the command
(no write) with the list of unmapped directories. Final output: counts of files
imported/skipped (non-markdown)/errors — a write error on a single file does not block the
rest of the batch. A concept that already exists is skipped, not an error (exit 0, D1589).

With `--dir-as-concept`, a directory containing `index.md` — or `README.md` when no
`index.md` exists — becomes `<map>/<directory>/`: the chosen file is written as that
expanded concept's `index.md`, while its sibling markdown files become satellites below it.
The dry-run labels the promotion explicitly. Without the flag, importing remains flat and a
source `index.md` is still rejected as a reserved destination filename. `--commit` also commits
the scaffold (`_map.md`, `index.md`, `log.md`) created for each new destination map; on partial
write failures it commits only successful paths and reports that the batch had errors.

### `cartographer surveyor source test --config <file> (--source <id> [--kb <kb>] | --recipe <name> --locator <loc> [--kind <source_kind>] [--include <glob>]...) [--cursor <c>] [--show <key>]`

The dry run of a Surveyor recipe: the listing the Surveyor will run, printed, with nothing written and no model called
(exit `0` listed, `1` the poll would record a `feed_error`, `2` could not start, `3` a system recipe's check
refused). Flags, output and limits are in [surveyor-recipes.md](surveyor-recipes.md#testing-a-recipe-before-deploying-it);
`cartographer surveyor --config <file>` itself is described in [deployment.md](deployment.md#the-surveyor-a-third-role).

### `cartographer resolve repo:<key>|path:<name>`

Resolves a path portability placeholder (D75) and prints the local path to stdout, in the order `sync` uses (D263): the `paths:` entry, then, for a repo, the repo index (by the KB's declared `remote` when there is one), then the KB's declared `default` when it exists on this machine (for `repo:`, a git clone). It doesn't talk to the
server: it reads `.cartographer.yaml` (`placeholders.search_roots`, `placeholders.paths`), the declarations the last sync recorded in the lockfile (`placeholder_decls`) and, if needed, scans the
filesystem (`internal/repoindex`) — it works even before a `connect`, where no declaration is known. It's the runtime fallback
for an agent that encounters, in a concept's body, a placeholder missing from the "Local
paths" table materialized in the instructions block — the block's placeholder paragraph points
agents here, and to `cartographer paths set` when resolution fails (`docs/sync.md` §Path portability placeholders), as well
as a standalone debugging tool.

When a key is not found, stderr carries, after the `Error:` line, one line with the question to ask the person (quoting the `paths.yaml` description, if any) and the commands that fix it (`cartographer paths set <kind>:<key> "<folder>"`, `cartographer sync` and `cartographer paths suggest`; the command names the key only when it is a plain word (else it says to run `cartographer paths set` with this key and the folder), and the folder is the literal `"<folder>"`); stdout stays empty and the exit code is 1. Any failure to resolve also names on stderr the client file read, from the home folder whatever the current folder (a successful `resolve` adds nothing, except for a key resolved by the KB's declared default, not by a `paths:` entry or, for `repo:`, the clone search: one `note:` line on stderr says so, with the same stdout and exit code). With that file missing, the fix named is `cartographer connect`, never `paths set`. With a file that does not load, `resolve` gives no folder (not even the declared default): exit 1, empty stdout, and stderr names the file and the reason, as `paths list` does; `paths list` says the same state on stderr, prints no line advising `paths set`, `paths ignore` or `sync`, and still exits 0. A key outside the key grammar exits 2 instead: stderr gives the reason and says to rename the key in the KB that cites it, since neither `paths set` nor `paths suggest` can resolve it.

```bash
cartographer resolve repo:cartographer          # short form: key = last segment of the remote
cartographer resolve repo:github.com/org/nome   # full form: host/owner/name
cartographer resolve path:design-assets         # manual paths: mapping
```

A leading `~` is expanded in both `placeholders.search_roots` and `placeholders.paths` entries, followed by either
separator: `~/repos` and `~\repos` mean the same directory wherever the config is read. `~name` is
not expanded — another user's home is not something a config entry means.

A configured search root that does not exist, is not a directory, or cannot be listed produces a
**warning on stderr naming it and the OS error**, and the remaining roots are still scanned. It is a
warning, not a failure: a machine-local config may legitimately name a root that only exists on
another machine. The warning is separate from the depth message below, so a typo in a root is not
mistaken for a depth problem. A root that gives no answer within the same probe as a workspace directory (10 s, then 500 ms once one has timed out; on macOS a privacy prompt may be waiting) is skipped with the `no answer after …` warning, so `sync` goes on and releases its lock (#2883) ([D216](decisions/D216-the-client-half-reaches-parity-on-windows.md)). The same warnings
surface in `AppliedResult.Warnings` when a `{{repo:…}}` placeholder is resolved during `sync`.

Exit code: `0` resolved (path on stdout), `1` not resolved (no `paths:` entry or existing declared default (for `repo:`, a git clone), no clone
found under `placeholders.search_roots`, or an ambiguous key across several distinct remotes — error message on
stderr with the full form to use), `2` usage error (missing argument, not in the
`repo:...`/`path:...` form, or a key outside the placeholder key grammar, [D2489](decisions/D2489-placeholder-key-grammar.md)).
`resolve -h` (or `--help`, anywhere in the arguments) prints the argument's syntax, the resolution order and these exit codes on stdout and exits `0`.

### `cartographer config [--json] [--all]`

Shows every setting with its effective value and where it comes from (D743), in two groups: the Compass settings of
`.cartographer.yaml` (origin `file` when the key is written there, otherwise `default`) and, when the configured server
answers `GET /api/ui/v1/settings` with Compass's token, Meridian's: its keys, then one group per KB. One line per
key: `key  value  (origin)`, with `restart required` when the schema says so. By default only the keys something set are
listed; `--all` adds the rest with their default. A per-KB key the KB's own `settings.yaml` sets shows origin `kb`, which beats `file`, `env` and `flag` (D746). A secret shows `(set)` or `(unset)`. `--json` prints the raw
structure (`client`, `server`, `note`). A server that is unreachable, refuses the token or predates the route costs a
one-line note instead of the Meridian group, and the exit code stays 0. The same data is the Atlas Settings page
(`control-plane.md` §Read-only UI API).

The Atlas Settings page also shows Compass, as `sync` last reported it: after every apply, `sync` posts a report to
`POST /api/component/v1/settings` with `component: "client"` (`control-plane.md` §Client settings reports): the Compass schema keys with their origin, the
`.cartographer.yaml` as on disk, the connected agent clients (scope, entry kind, bound folders whatever the scope, and their
KBs) where each placeholder of the connected KBs resolves on this machine, and the installed plugins as `plugin list` shows them (name, version, state, digests, redacted source, description, contribution counts per point and the names of the declared permissions; D2079; and what the client's cache holds of each source: `newer_version` or `newer_commit`, and `source_checked_at`, `plugins-updates.md` §In the Atlas). No secret value, token or file content other
than that config file. Meridian keeps it in memory for the sending principal only. Best-effort: a server that is
unreachable, predates the route or refuses the token costs a debug line, never the sync (D818).

### `cartographer paths [list [--json]] | suggest | set <key> <path> | ignore <key> | unset <key>`

The placeholder keys the last sync met, and the command that records where they live on this
machine (D262). No network call: everything is read from the lockfile and the `.cartographer.yaml` of the home folder, whatever the current folder; `list` and `set` name that file on stderr, and say when one in the current folder is not read.

```bash
cartographer paths                          # = paths list: every key, its KB(s), path or failure reason; a question and command under each unresolved one
cartographer paths list --json              # {"client_file": "<path>", "placeholders": [{key, kbs, path | reason, description, default, declared_by, ignored}]}
cartographer paths set path:kubeconfig ~/.kube/config
cartographer paths set repo:dotfiles ~/src/dotfiles   # answers `paths: repo:dotfiles -> <path>`: the echo carries the `<kind>:<key>` id
cartographer paths ignore repo:work-tools      # never exists on this machine: stop reporting it (D282)
cartographer paths unset kubeconfig           # remove a mapping, or an ignore
cartographer paths suggest                  # a candidate path, as a `paths set` line, for every unresolved key (D320)
cartographer paths --help                   # the usage above, on stdout, exit 0 (also `paths help`)
```

- `set` refuses a key that is empty or holds a brace, a backtick, a pipe, a control character or whitespace other than a space (exit 2, nothing stored): the key grammar `paths.yaml` shares ([D2489](decisions/D2489-placeholder-key-grammar.md)). A key with braces was stored before and could never match a placeholder.
- `suggest` reads the same unresolved, not ignored keys and prints, per key, its KBs, its
  description (on one line, non-printable characters shown as their escapes) and one `cartographer paths set <key> <path>` line per candidate — or a line saying
  there is none. Candidates, in order: the `paths.yaml` default, when it exists on this machine;
  for a `repo:` key, every clone under `placeholders.search_roots` whose origin remote contains the key name or
  whose directory is named after it (the near misses sync's exact match refused); for a `path:`
  key, `~/<name>`, `~/.config/<name>` and `~/.<name>`. It writes nothing.
- `list` shows every key recorded in the lockfile, resolved or not, with the KBs citing it (from
  `sync_pull`'s `placeholders` list and the artifacts) and the local path or the reason it failed.
  When a bound KB declares the key in its `paths.yaml` (D263), an indented line below shows its
  `description` and declared `default` (both also in the JSON); the first, tab-separated line keeps
  its shape.
- `set` writes `paths:` in `.cartographer.yaml` (`clientconfig.Save`: other keys survive). The key is
  accepted with or without its `repo:`/`path:` prefix and stored **without** it, which is how
  resolution looks it up — one map serves both kinds, `paths:` being checked before the repo cache
  and scan: the entry stored for `kubeconfig` resolves the `repo:` and the `path:` placeholder of that name alike, whichever
  prefix was typed. The prefix only picks the checks below (a `repo:` path should be a git clone; an unprefixed key takes the
  kind the lockfile knows it under, if one) and which ignore `set` lifts. An argument that starts with neither prefix is the
  key, whole: `foo:bar` is the name `foo:bar`, not a kind `foo`, and matches the placeholders of either kind whose key is
  `foo:bar`; `set` adds a line on stdout saying so (`note: foo:bar has no repo: or path: prefix: …`), the exit code unchanged.
  A key is a literal name, not a path: `path:x/../y` is stored as `x/../y`, never normalized, and matches only a placeholder
  that spells it the same way. `paths set -h` says the same. A path that is absolute or starts with `~` is stored as written (`~` kept, expanded at resolution time); any other (`.`, `../dotfiles`) is made absolute against the current directory first, because the sync that resolves it runs from a hook or the timer in another directory. The command prints the path it registered. A path that does
  not exist is recorded anyway with a warning (you may be about to clone it); for a `repo:` key, a
  path that is not a git clone is a warning too, never an error.
- `ignore` marks a key as deliberately absent on this machine (D282), for a work repo on a personal
  laptop or a folder that exists on another host only. It is stored in `placeholders.ignored` in
  `.cartographer.yaml` with its kind prefix (`repo:work-tools`); an unprefixed argument is qualified
  from the lockfile and refused (exit `2`) when the lockfile does not know it. Resolution is
  untouched — the placeholder stays verbatim, and a key that does resolve still does — only the
  reporting changes: the sync warning, `status` and the connect step stop naming it, and `list` shows
  it as `IGNORED` (`"ignored": true` in the JSON) instead of counting it unresolved. A key mapped under
  `paths:` cannot be ignored (exit `1`), and `set` on an ignored key lifts the ignore.
- `unset` removes an entry or an ignore (exit `1` if there is neither). With an explicit kind (`unset repo:x`) only the ignore of that kind goes, the one of `path:x` stays; without a prefix both kinds go.
- `set`/`ignore`/`unset` print the one command that applies them — `cartographer sync` — and never sync
  implicitly. They need an existing `.cartographer.yaml` (exit `2`, run `connect` first).

Editing happens here, not in the sync summary.

### `cartographer plugin <subcommand>`

Installs, approves and manages plugins: a git repository or a folder with a `cartographer-plugin.yaml` manifest that
adds agent clients, skills, subagents, hooks, commands, MCP tools and sync handlers to this machine. Nothing runs
before the user approves the exact version (its digest). The full reference is [plugins.md](plugins.md); the
subcommands are:

| Subcommand | What it does |
|---|---|
| `plugin new <name> [<dir>]` | Scaffolds a schema 2 plugin |
| `plugin validate <dir> [--output table\|json]` | Checks a folder offline and lists every problem; prints what its scripts register. For a schema 2 plugin it also prints its sides, those this build cannot load and the entries it does not know (JSON: `sides`, `unsupported`, `unknown`, only under schema 2, and `hooks`, the listed hook points, only when the server side declares the key). `install`, `update` and `approve` refuse a schema 2 plugin without a loadable client side |
| `plugin install <git-url>[@<ref>] \| <folder> [--yes]` | Fetches, validates and stores it, prints the preview and asks before enabling; `--yes` is the consent |
| `plugin test <dir> [--recipe <name> \| --connector <name>] [--output table\|json]` | Runs the recipes and connectors of a plugin folder (its surveyor side) against `tests/<name>.yaml` and the conformance checks, with no server, token or model. A Starlark recipe's `http.request` is answered from recordings (offline); **an exec recipe's and a stdio connector's command run as the user, unapproved and with the user's network**, after one line per command is printed on stderr (an http connector is skipped, its calls checked against the allowlist). `--recipe` and `--connector` cannot be combined (exit 2). Exit 0 all passed, 1 a check failed, 2 it could not run. JSON: `schema` (`cartographer.plugin/v1`), `passed`, and `results[]` each `{target, check, status (pass\|fail\|skip), detail}`. See [plugins.md](plugins.md#testing-a-surveyor-side-plugin-test) |
| `plugin vendor <git-url>[@<ref>] \| <folder> --to <dir> [--side <side>]` | Stores a plugin in a directory a headless component reads read-only and prints its digest and the config lines that pin it; writes no approval |
| `plugin list`, `plugin show <name> [--files]` | The plugins and their state; the preview again, from the store |
| `plugin approve <name> [--yes]` | Approves the installed version after printing what runs; without a terminal it needs `--yes` |
| `plugin update [<name>] [--yes]` | Fetches again and prints the diff; the approved version stays active until the new one is approved |
| `plugin config <name> [key=value ...] [--unset <key>]` | Sets a setting the manifest declares; needs no approval and never widens a permission |
| `plugin enable <name>`, `plugin disable <name>` | Turns an approved plugin on or off |
| `plugin remove <name>` | Retires what it installed, then forgets it; works on a plugin whose `cartographer` range the running version does not meet |

An active plugin's commands run as `cartographer <plugin> <command> [args...]` (`cartographer <plugin>` lists them,
and `help` shows a `Plugins` group); its `sync.after` and `connect.after` handlers run after `sync` and `connect`,
never in `--dry-run` and never changing their exit code; its tools are served by the stdio bridge and by
`cartographer call`. The `plugins` key of `.cartographer.yaml` is written only by these commands.

## Adding a provider

Every supported provider is one descriptor in `internal/configurator/registry.go`
([D137](decisions/D137-declarative-provider-registry-two-tables-owned-by-the.md)): its `Provider` constant and wire value, display
name, native MCP config file and format (`FormatJSON` with its server key, or `FormatTOMLBlock`),
whether that file may be deleted once emptied (never for Claude Code — `.claude.json` is Claude's
own shared state), whether it can carry MCP auth headers, whether its MCP tool namespace is flat
across servers, the longest tool identifier it accepts (`ToolIdentifierLimit`, which `connect`
and `sync` check), the agent client majors whose hook plugin shape is known (`HookPluginMajors`, which
`doctor` checks), the global instructions files that shadow the managed one
(`InstructionsPrecedence`, which `doctor` checks), the detection evidence (binary names, config directories in probe order, optional
env-anchored config directories, optional per-GOOS application directories), and its emitter
function.

Two orders are exposed and both are user-visible: `Providers()` — the order `EmitAll` and the
client subcommands iterate — and `DetectionOrder()`, the order `cartographer agents`
lists agents in.

Adding a provider therefore means: one descriptor, one emitter (provider output formats genuinely
differ, so that stays code), its cells in the kind × provider matrix (`internal/provisioning`, see
[`sync.md`](sync.md) §Kind × provider matrix), and — if it has a native hook mechanism — one entry
in `hookMechanisms`. A missing matrix cell fails a completeness test; nothing else needs editing.
Every provider declares a config file and an emitter, and materializes under the shared base dir
([D898](decisions/D898-hermes-support-is-removed.md)).

A configuration that still names a client the registry no longer knows keeps working: `Load` drops the
name (and its bindings) in memory, `sync`/`connect`/`status`/`doctor` print once
`<name>: this agent client is no longer supported …`, the first writing command removes it from
`.cartographer.yaml` and drops its lockfile section, and the files delivered earlier are never touched. `plugin remove` of a plugin that declared a provider removes that provider's binding and unbound mode along with its files, so the next command prints no such notice (#2199).

## Files generated per provider (HTTP transport)

| Provider | Generated file | Key |
|----------|--------------|--------|
| Claude Code | `.claude.json` (also `<dir>/.claude.json` for each `providers.claude.config_dirs`, D755) | `mcpServers` (JSON) |
| Codex CLI | `.codex/config.toml` | managed block `[mcp_servers.cartographer]` (TOML, marker `cartographer:mcp:*`) |
| Kiro | `.kiro/settings/mcp.json` | `mcpServers` (JSON) |
| OpenCode | `.config/opencode/opencode.json` (an entry left in `opencode.json` by an earlier version is moved, #1172; next to an existing `opencode.jsonc` the `opencode.json` is still the managed file, which OpenCode merges with it; the `.jsonc` is never read or written, and one note says so when the `.json` is created, #2195) | `mcp.servers.<name>` (2.x; the V1 `mcp.<name>` on 1.x; an unreadable version keeps the shape already on disk, and `sync` does not remove an entry it re-emits, #2102, so that holds) |
| Google Antigravity | `.gemini/config/mcp_config.json` | `mcpServers` (JSON) |
| Crush | `.config/crush/crush.json` | `mcp` (JSON) |
| GitHub Copilot (CLI, VS Code) | `.copilot/mcp-config.json` | `mcpServers` (JSON) |
| Pi | `.pi/agent/mcp.json` | `mcpServers` (JSON) |
| Cline | `.cline/data/settings/cline_mcp_settings.json` | `mcpServers` (JSON) |

KB-provided stdio descriptors (D116) share these same files with per-name ownership. Claude Code,
Codex and Kiro receive native `command`, `args` and `env` fields (Kiro also keeps `autoApprove: []`);
OpenCode uses `type: "local"`, an ordered command array and `environment` with `{env:VAR}` references,
under `mcp.servers` (D2056);
Crush uses `type: "stdio"` with a string `command` plus a separate `args` array.
Copilot (CLI and VS Code) uses `type: "stdio"` with `command`, `args` and `env`, and every entry carries `"tools": ["*"]`.
Pi has no `type` key (it infers the transport); Cartographer's own entry carries `toolExposure` for the entry tools and no `exposure` (below).
Cline uses `type: "stdio"` (or `"streamableHttp"`) and never gets a `cwd`, `disabled`, `autoApprove` or `timeout`.
Cartographer only preflights the local executable before writing: it never runs it, and never resolves
an environment reference into its value.

## Format of the generated files

**Claude Code** — with auth:
```json
{
  "mcpServers": {
    "cartographer": {
      "url": "http://127.0.0.1:39273/mcp",
      "type": "http",
      "headers": { "Authorization": "Bearer ${CARTOGRAPHER_TOKENS}" }
    }
  }
}
```

**Codex CLI** — with auth (managed block in `.codex/config.toml`, never parsed/re-serialized:
only the text between the markers is touched, via `internal/blocktext`):
```toml
# cartographer:mcp:begin
[mcp_servers.cartographer]
url = "http://127.0.0.1:39273/mcp"
bearer_token_env_var = "CARTOGRAPHER_TOKENS"
# cartographer:mcp:end
```

Codex CLI rewrites `config.toml` whenever it saves its own settings, re-emitting the
tables in canonical form and dropping every comment — the markers with them. `connect`
and `sync` reconcile this: before writing a block they remove the copies of the tables
that block owns (the MCP entry, and the hook registrations of D58) left elsewhere in the
file, which would otherwise be duplicate keys and stop Codex from starting, and report
each removal as a `warning:` line. Everything else in the file — comments, ordering,
unrelated tables, Codex's own `[hooks.state."…"]` bookkeeping — is left as it is (D99).
When Codex dropped only one of the two marker lines of an MCP block (`codex mcp add` drops the
comments above each `[mcp_servers.*]` table and moves the tables, leaving an end marker alone
below an unrelated `[projects."…"]` table), that one line is removed first, with a `warning:`
line, and the block is written fresh; any other malformed shape is still refused
([D2474](decisions/D2474-codex-orphan-marker-repair.md)). A marker line inside a multi-line string (`"""…"""`) is text the client wrote, not a block of ours, and a removal does not cut it: when every marker line of a block is inside a string the file holds no block, so the removal leaves it byte-identical and succeeds; when one line is inside a string and another is not, nothing says where the block ends, so the removal is refused with a reason naming the file and the file is left as it is. Writing keeps refusing both shapes, as D100039 says.

Recognizing a hook's own orphaned registration among those copies cannot rely only on a
path fragment into the hook's materialized directory (D99's original identity): a hook
whose command is a self-contained inline one-liner (e.g. a `jq ...` command, not a script
file) never contains one. `connect`/`sync` also match on the registration's `command`
*value*, decoded regardless of which of the four TOML string forms it is spelled in —
Codex re-serializes a command Cartographer wrote as a basic string (`"…"`) into a
multi-line literal string (`'''…'''`) — and compared byte-exact against the command the
hook currently registers. Both identities are accepted, so an older client's
path-fragment-only registrations are still adopted (D127). A hook whose command changed
in the narrow window between a Codex rewrite and the next sync matches neither identity
and is left duplicated — accepted as a residual, two-fault edge case; see D127.

Codex also places that same `[hooks.state."…"]` bookkeeping positionally after the last
table it finds in the file — which, once a block has been written, is the one Cartographer
owns. Before rewriting a block, `connect`/`sync` first relocate any table the block does
not itself declare out of the span, verbatim, to just before the block's begin marker, so
the next `blocktext.Write` cannot destroy it; each relocation is reported as its own
`warning:` line (D126). Purely textual, like every other step of this reconciliation:
`config.toml` is never parsed/re-serialized (D58). The same relocation happens before a block is *removed* — `disconnect`, `--server <name>` taking one KB's server out, and the removal of an old hook block: every table inside the span that is not the block's, with the keys below the block that belong to it, moves out just before the begin marker first, while the tables of the servers the block holds (approvals included) go with it and a loose key of another server is left where it is, so a removal takes no text Cartographer did not write. A table moved out and then taken back as the server's own by the write that follows is reported once, by the adoption's message.

**Kiro**:
```json
{
  "mcpServers": {
    "cartographer": {
      "url": "http://127.0.0.1:39273/mcp",
      "type": "http",
      "autoApprove": []
    }
  }
}
```

**OpenCode** (schema: https://opencode.ai/config.json) — 2.x, the shape `opencode mcp add`
writes and the client reads natively (D2056):
```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "cartographer": {
        "type": "remote",
        "url": "http://127.0.0.1:39273/mcp"
      }
    }
  }
}
```

**OpenCode** — with auth (OpenCode's native `{env:VAR}` syntax; the header disables OAuth):
```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "cartographer": {
        "type": "remote",
        "url": "http://127.0.0.1:39273/mcp",
        "headers": { "Authorization": "Bearer {env:CARTOGRAPHER_TOKENS}" },
        "oauth": false
      }
    }
  }
}
```

**OpenCode 1.x** gets the V1 flat map instead, `mcp.<name>` with `"enabled": true`; 2.x still
normalizes it on load, so a file an older Cartographer wrote keeps working until the next `sync`
converges it on the native shape above.
When the installed version cannot be read (`opencode` off `PATH` in a timer `sync`, a probe
timeout) the shape already on disk for that server is kept: a flat `mcp.<name>` entry stays flat
(rewritten with `enabled`, no `oauth`), a native one stays native, and neither writes the native
default. A merge that would replace what the user wrote is refused instead, with
`ErrMCPSectionUnusable` and the file untouched: `mcp` or `mcp.servers` that is not an object, or
`mcp.servers` that is a V1 server entry (a server named `servers`). `connect`/`sync` report it, a KB
descriptor is skipped with a warning.

> **Known risk**: OpenCode is SSE-first and support for custom headers on a remote MCP
> may require `mcp-remote`/`mcp-auth.json`.

**Google Antigravity** — with auth (Antigravity natively resolves `${VAR}` in headers):
```json
{
  "mcpServers": {
    "cartographer": {
      "url": "http://127.0.0.1:39273/mcp",
      "headers": {
        "Authorization": "Bearer ${CARTOGRAPHER_TOKENS}"
      }
    }
  }
}
```

**Crush** — with auth (schema: https://charm.land/crush.json; Crush expands `$VAR` in config
values, so the `${VAR}` of the other providers is rewritten into its documented unbraced form):
```json
{
  "$schema": "https://charm.land/crush.json",
  "mcp": {
    "cartographer": {
      "type": "http",
      "url": "http://127.0.0.1:39273/mcp",
      "headers": { "Authorization": "Bearer $CARTOGRAPHER_TOKENS" }
    }
  }
}
```

Crush's current configuration format is Bash (`~/.config/crush/crushrc`, executed at startup) and
the JSON above is the one it documents as deprecated — written deliberately: merging into a client's
config must be non-destructive, which a JSON object allows and a script does not, and an entry in
`crushrc` would *run* in the user's session rather than be read
([D225](decisions/D225-crush-is-a-provider-and-its-config-is-the-json.md)). Because Crush evaluates
config values, a header or `env` value carrying a `$(command)` substitution is **refused** with an
error naming the Cartographer entry and the key, instead of being written for Crush to execute on its next start.
Crush has no documented user-level subagent directory, so that artifact kind is unsupported for it.
Its hooks (`hooks.PreToolUse` in `crush.json`, D363) are registered by name; only `PreToolUse` fires,
so there is no session event and its bootstrap trigger is the scheduled timer.

**GitHub Copilot (CLI and VS Code)** (`copilot`, D676, [D1864](decisions/D1864-copilot-vscode-client.md); probed on CLI 1.0.94 and VS Code 1.145.2) — with auth. The file is
`~/.copilot/mcp-config.json`; Copilot expands `${VAR}` in a header value from its environment, so the
header is written as for Claude Code. `"tools": ["*"]` is required: without it a non-interactive
session is offered no tool of the Cartographer server:
```json
{
  "mcpServers": {
    "cartographer": {
      "type": "http",
      "url": "http://127.0.0.1:39273/mcp",
      "headers": { "Authorization": "Bearer ${CARTOGRAPHER_TOKENS}" },
      "tools": ["*"]
    }
  }
}
```

Copilot's MCP tools are named `<server>-<tool>` (for example `cartographer-concept_new`). Its other
global cells are `~/.copilot/copilot-instructions.md` (a managed block), `~/.copilot/skills/<name>/`,
`~/.copilot/agents/<name>.agent.md` (frontmatter `name` and `description`) and hooks. A hook is a
dedicated file `~/.copilot/hooks/cartographer-<name>.json`
(`{"version":1,"hooks":{"<event>":[{"type":"command","bash":…,"powershell":…}]}}`) that Cartographer
owns whole (the hook's own files sit in `~/.copilot/cartographer-hooks/<name>/`, since Copilot parses every `*.json` below `~/.copilot/hooks/`): it never edits `~/.copilot/settings.json`. Only `SessionStart`, `PreToolUse` and
`PostToolUse` are registered (`sessionStart`, `preToolUse`, `postToolUse`); Copilot has no matcher, so a
KB hook that declares one is installed but not registered, with a warning. Cartographer reads
`$HOME/.copilot` like every other provider and ignores `COPILOT_HOME`: both clients honour it, so a user who
exports it gets cells the client does not read.

VS Code's **Copilot harness** (the chat runs the embedded Copilot CLI runtime) reads the same
`$HOME/.copilot` cells, so one provider covers both. Detection is the `copilot` binary or `$HOME/.copilot`;
VS Code creates that directory when Copilot is first used, so a VS Code install whose Copilot never ran is
not detected, and neither the app bundle nor `code` on PATH is evidence. VS Code's **Local** harness is not
written to and Cartographer never writes or reads the VS Code profile folder (`Code/User/…`). VS Code also
reads `.github/agents` and `.github/hooks` in a trusted workspace, and a workspace bound to the provider
gets `.github/agents/<name>.agent.md` and `.github/hooks/cartographer-<name>.json` (the hook's files in
`.github/cartographer-hooks/<name>/`), observed in a trusted workspace only; the project-local MCP location
is unsupported (VS Code does not load `.mcp.json` with default settings,
[D676](decisions/D676-github-copilot-cli-is-a-provider.md)).

**Pi** (`pi`, npm `@earendil-works/pi-coding-agent`; probed on 1.5.0) — with auth. The file is
`~/.pi/agent/mcp.json`, key `mcpServers`. Pi interpolates `${VAR}` in `env` and `headers`, so the
header is written verbatim, as for Claude Code. Pi's default exposure, `codemode`, does not declare a
server's tools to the model, and Cartographer does not switch it off: its own entry pins only the entry
tools (`atlas_overview`, `search`, `concept_read`, `graph_context`, the reading path) with
`toolExposure`, so they are declared like built-ins and every other tool stays reachable from codemode
([D1724](decisions/D1724-entry-tools.md), amending D1603). A third-party server of a KB `mcp`
artifact keeps `"exposure": "direct"`:
```json
{
  "mcpServers": {
    "cartographer": {
      "url": "http://127.0.0.1:39273/mcp",
      "headers": { "Authorization": "Bearer ${CARTOGRAPHER_TOKENS}" },
      "toolExposure": {
        "atlas_overview": "direct",
        "search": "direct",
        "concept_read": "direct",
        "graph_context": "direct"
      }
    }
  }
}
```

Pi's MCP tools are named `mcp__<server>__<tool>`, as in Claude Code. Its global cells are
`~/.pi/agent/mcp.json`, `~/.pi/agent/AGENTS.md` (a managed block; an `AGENTS.override.md` beside it
replaces it and is reported as shadowing) and `~/.pi/agent/skills/<name>/`; it has no subagents and its
hooks are a generated extension per hook, `~/.pi/agent/extensions/cartographer-<name>.ts`, with the hook's own files in `~/.pi/agent/cartographer-hooks/<name>/` (`SessionStart`, `PreToolUse`, `PostToolUse`; `docs/sync.md` §Agents and hooks). The only project cell is `AGENTS.md` (read without trust): project `.pi/*` and
`.agents/skills` load only once the project is trusted. A value that is wholly `!command` in `env` or
`headers` is refused (Pi would run it when it loads the file), and so is a server name outside letters,
digits, `_` and `-` (Pi skips it silently). Cartographer reads `$HOME/.pi/agent` like every other
provider and ignores `PI_CODING_AGENT_DIR`: to use another agent directory, symlink `~/.pi/agent`.
A `pi` on `PATH` is reported as installed only when `pi --version` prints a bare version
([D676](decisions/D676-github-copilot-cli-is-a-provider.md), [D755](decisions/D755-claude-config-dirs-declared-not-discovered.md)).

**Cline** (the VS Code extension `saoudrizwan.claude-dev` and the `cline` CLI; read from the extension bundle 4.1.26) — the bridge only. The file is
`~/.cline/data/settings/cline_mcp_settings.json`, key `mcpServers`, which Cline owns (it keeps a `.bak` beside it and
recreates it): other servers and keys survive, and the file is never deleted. Cline declares no MCP roots and starts the
bridge in the extension host's folder, so every session is unbound and gets the provider-default access; a user who wants
one folder sets `cwd` by hand, Cartographer never writes it. Its global cells are the MCP file,
`~/.cline/rules/cartographer.md` (the managed block, a file Cartographer owns whole: Cline reads every `.md` there as an
always-on global rule), `~/.cline/skills/<name>/` and `~/.cline/agents/<name>.yaml` (a translated subagent; `tools` and
`model` are dropped and an empty prompt falls back to the description, since Cline skips an agent without one). Hooks are `~/.cline/cartographer-hooks/<name>/` plus an owned dispatcher
per event in `Documents/Cline/Hooks` (`TaskStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`), which calls the internal
`cartographer hook dispatch --provider cline --event <Event>`: it reads Cline's payload, runs the Cartographer hooks of the event
and answers `{cancel, contextModification, errorMessage}` as one line of ASCII JSON, always with exit 0 (a `PreToolUse` block stops
the whole Cline task). Every project cell is unsupported. `CLINE_DIR` is ignored like every provider-specific home override. Detection is the
`cline` binary, `~/.cline`, or the extension directory `saoudrizwan.claude-dev-*` under an editor's `extensions` folder.

The formats above are generated from the same provider-neutral core,
`configurator.EmitServer(name, spec ServerSpec, provider)` (D69): `Emit(cfg, provider)` is a
thin wrapper around `EmitServer(cfg.Name, cfg.toSpec(), provider)`. The same `EmitServer` is
reused by `internal/provisioning` to materialize the third-party MCP servers a KB
distributes (`mcp/<name>.json`, kind `mcp`) — not Cartographer's own entry, but any
server, with per-name ownership in the same file (`mcpServers.<name>`/`mcp.servers.<name>`/block
`[mcp_servers.<name>]` marked `# cartographer:mcp:<name>:begin/end`). Details →
`docs/sync.md` §MCP servers.

### `cartographer run [<server>/]<kb>/<skill>/<script> [args...]`

Runs a script of an approved skill of `<kb>` with the environment its `run_env` declares
(`docs/skills-services-secrets.md` §Skills), the `${secret:}` and `${keychain:}` references resolved
on this machine at the start, and masks those values in the script's stdout and stderr: each
occurrence reaches the caller as `<redacted>`. It is how an agent that has a shell uses a secret
without the value entering its transcript: it learns the names with the `secret_list` tool and calls
`cartographer run` from its shell. `run` prints no name or value of a secret. It has no flags of its
own: everything after the reference is the script's argument list, passed verbatim (`-h` or `--help`
as the only argument prints the usage and exits 0; a later `--help` is the script's).

- **What runs.** The KB's own server is asked, as for `mcp exec`; `<server>/` is read as one when it is a listed server and no KB has that name. `<kb>` and `<skill>` are names and `<script>` is a file of the skill with the
  execute bit, relative to the skill directory, with no `..` and no hidden segment, spelled exactly as
  the manifest has it. Only a skill the KB itself holds runs: a skill of an ancestor KB, a bundled
  skill, a plugin's skill (source `plugin:<name>`) and one derived from an agent do not: each is
  refused like an unknown skill, with status 125.
- **Approval.** The skill needs the local approval of an executable file (`cartographer approve
  skill <skill> --kb <kb>`, D1141), judged on the bytes that run: the client writes the skill into a
  private directory (mode 0700, under the client's own directory, never under `TMPDIR`), hashes
  exactly those files and asks the stored approval about that hash. A changed skill needs a new
  approval. `{{repo:...}}` and `{{path:...}}` in the script are not expanded: the copy that runs is the
  approved bytes. The directory is `<home>/.cartographer/run/run-<random>`, `<home>` being the home directory of the account from the user database, never the caller's `$HOME` (the directory is the script's working directory, so one under a tree the caller chose would steer a relative `.curlrc` or `.netrc`) and is removed on every exit path; a crash or a `SIGKILL` can leave one behind, holding the approved bytes of the skill and no secret value (nothing resolved is ever written), and it can be deleted by hand.
- **Environment.** The script gets `HOME`, `USER`, `LOGNAME`, `LANG`, `LC_*`, `TERM`, `TZ`,
  `TMPDIR` of the caller (except `HOME`, `USER` and `LOGNAME`, which are the account's own from the user database, so a `HOME` the caller sets is ignored; no lookup, no run), a fixed `PATH` (`/usr/bin:/bin:/usr/sbin:/sbin`) unless `run_env` sets one,
  and the `run_env` entries; nothing else of the caller's environment, never `BASH_ENV`, `ENV`,
  `LD_*`, `DYLD_*` or the Cartographer token variable. The working directory is the private skill
  directory. Arguments and standard input are the caller's and are not part of the approval. The
  child has no controlling terminal and runs in its own session: a signal sent to `run` is
  forwarded to the script's process group.
- **Exit status.** The script's own; `125` a refusal, with a `cartographer run:` line on stderr and
  nothing started (unapproved or changed skill, bad reference, a secret target that moved since the
  approval, a resolved value shorter than 6 bytes, Windows); `126` the script cannot be started;
  `127` it or its interpreter is missing; `128+n` it was killed by signal `n`. A held-back tail of
  the output is dropped on a signal.
- **Not supported on Windows**: a POSIX shebang script and the execute bit have no equivalent there;
  `run` exits 125 with a line that says so.

The threat model, what the masking does and does not catch, and why this is not a sandbox are in
`docs/skills-services-secrets.md` §`cartographer run`.

## `.cartographer.yaml`

### Approval of MCP descriptors, hooks and executable files

Every MCP descriptor a KB ships, **signed or not**, needs a separate, local approval: an MCP server
receives the agent's data, a signature proves only which server a descriptor came from, and since D906 any
`rw` token on the KB can write a descriptor Meridian then signs. A KB hook, any KB artifact that ships
a file with the execute bit, a skill whose `SKILL.md` (any depth and case) holds commands the client runs when it loads it (a `!` right before a backtick, or a fence opened with `!`), an agent whose `permissionMode` is not `default`, `manual`, `plan` or `dontAsk`, and a skill or agent whose frontmatter declares `hooks` or MCP servers (also in a
`providers:` block, and any non-empty `providers:` value) need the same approval because they run on this machine (D1141), signed or not. Nothing else Compass installs
waits for a decision (`sync` has no `trust` setting and no `--auto-trust`; the one explicit trust write is `workspace bind codex … --trust` for Codex project trust, D1074), and bundled artifacts never do.
Inspect and record the current content with `cartographer approve <kind> <name> --kb <kb> --yes`
(`kind` is `mcp`, `hook`, `skill` or `agent`; interactive terminals default to no confirmation; for a
non-MCP kind the command lists the files and prints the `hook.json` and the content of the executable files). Approval records the source KB,
artifact name (`<kind>/<name>` for everything but an MCP descriptor), content hash and timestamp in
`.cartographer.yaml`; a change to what the approval binds requires reapproval. An approval binds the
**approval hash** (`approval_hash`, `<scheme>:<hex>`, which the server sends and the client recomputes from the files it
received): every non-Markdown file of the artifact with its path, bytes and execute bit; every file of a hook; the
frontmatter of a skill's `SKILL.md` and of an agent's file, not their bodies, except a `SKILL.md` whose body holds the
dynamic-command token of Claude Code (a `!` right before a backtick), which is covered whole; an executable `.md`
file, whole; for an MCP descriptor, the parsed descriptor without its `requires` label. An approval stands
when the stored approval hash equals the one recomputed now under the stored scheme, else when the stored content
hash equals the artifact's (an approval recorded before the approval hash existed, or an older server that sends none);
a stored value that is empty, malformed or of an unknown scheme authorizes nothing by itself. So an edit to a body
or to non-executable Markdown installs without a prompt, and an edit to a script, a frontmatter, a hook or a
descriptor's url, command, env or headers asks again. Placeholder binding still reads whole files: a body edit that
adds a `{{repo:...}}` or `{{path:...}}` resolving to a new path stays held. The D171 name collision is judged per projection, as `sync` judges it: two KBs bound to disjoint workspaces may ship the same `kind`+`name` and each is approved with `--kb`; two that reach one projection are refused, and `--kb <kb>` judges only the projections that receive that KB (#2306). `approve` pulls what `sync` will: `known_kbs` plus the KBs the projections are bound to (narrowed to the projections that receive `--kb`), so a KB bound by `workspace bind` and not synced yet already shows its collisions and takes `--kb` (#2349); a bound-only KB the server does not mount or cannot read is left out with its projections and `warning: <kb> is bound but could not be pulled; collisions with it were not checked`, while a failing `known_kbs` KB stays fatal; `--kb` with a KB that is neither bound nor in `known_kbs` is refused with `not bound to any folder and not synced yet`, also for `approve --pending --kb` and `mcp probe`, before any request (#2347); `mcp probe <kb>/<slug>` judges the same way; a KB with `artifacts: false` is left out whether or not a provider receives it, as in `sync`; a KB copy of a name shadows the bundled one. `cartographer approve revoke <kind> <name> --kb <kb>`
takes effect on the next `cartographer sync` (revoking an approval that was never given is an error, exit 2, and without `--kb` it says whether there is nothing to revoke or the name is approved from several KBs; an approval is its KB's under `<kb>` and `<server>/<kb>` alike, `--kb <server>/<kb>` removes the bare one too (unless every server is known and only another has the name) and a bare `--kb` every server's): for an MCP descriptor it prunes the managed
provider config; for a hook or an executable file it stops refreshing what is installed, which is left in
place, registered and running (the command says how to remove it). A hook or executable file that is waiting is reported as pending on every sync and is not
refreshed, registered anew or removed until approved.

`cartographer approve --pending [--kb <kb>] [--yes]` (with a per-KB `server_url`, `/mcp/<kb>`, it pulls only that KB and appends no `?kb=`) reviews everything `sync` would report as
`needs_approval`, across every KB unless `--kb` narrows it. The hooks, skills and agents come first: each is printed exactly as
the single form prints it (the files with their size and execute bit, the `hook.json`, the content of every executable file and of a
frontmatter that declares hooks or MCP servers, a `SKILL.md` with commands after their list with line numbers, `allowed-tools`, `permissionMode` and `tools`, the file diff of a re-approval), and one confirmation covers them all. Then each
MCP descriptor gets its own preview (the descriptor text diff, the `secret_target:` lines asked of the server, the resolved paths) and its own
`Approve MCP <name> from KB <kb>? [y/N]`; `n` or an empty answer skips it, and a descriptor whose secret targets cannot be shown is refused alone,
the others carry on. One reader serves the whole run, so piped answers are consumed in order, and the end of input stops the loop: what was
answered `y` is written, nothing after it. **`--yes` approves the first group only, never an MCP descriptor** (D906, D2042): it names each
descriptor with its `cartographer approve mcp <name> --kb <kb>` command and exits 0, even when its secret targets could not be read. Without a
terminal and without `--yes` the command refuses (exit 2), also when only descriptors wait. The refusal comes before any preview is printed. The closing line counts, disjointly, what was approved, declined, could not be reviewed (an error) and was not reached (input ended), and is printed also when nothing was approved; input that ends at the first prompt prints how many descriptors were left unreviewed and `cartographer approve --pending` to resume; when a descriptor failed with an error (secret targets unreadable) and nothing was approved the command prints `approved 0, declined <n>, <m> ... could not be reviewed` and exits 1 (the same line, with approved <k> artifact(s), closes a run that approved some), while declines alone keep exit 0;
`--sync` runs only when at least one approval was written. A skill whose `run_env` cites a `${secret:}` or `${keychain:}` reference is held to the same per-item rule as an MCP descriptor: it gets its own preview and `Approve skill <name> from KB <kb>? [y/N]`, `--yes` never approves it and names its `cartographer approve skill <name> --kb <kb>` command, and a skill whose targets cannot be shown is refused alone. A skill with only literals and `${VAR}` entries is approved with the first group. Names, paths and targets chosen by Meridian are printed with
every non-printable character escaped (`\n`, `\x1b`, `\u202e`), so a name cannot forge a line, rewrite the screen or read as another command. Then run
`cartographer sync`.

`approve skill` for a skill whose `run_env` cites `${secret:}` references does the same: the preview prints `run_env: NAME = <value as written>` per entry, followed by ` <- ` and every `secret <concept>#NAME`, `keychain <service>/<account>` and `${VAR}` it cites (a reference is a name, never a resolved value; a literal that looks like a secret is refused at write), with `(changes how the script's tools load code)` on an entry whose name is on a fixed list (`PATH`, `SHELLOPTS`, `BASHOPTS`, `PS4`, `NODE_OPTIONS`, `PYTHONSTARTUP`, `PYTHONPATH`, `PERL5OPT`, `RUBYOPT`, `JAVA_TOOL_OPTIONS`, `GIT_SSH_COMMAND`), then the `secret_target:` lines, and `args and stdin: the caller's, not part of this approval`, and the approval records the hash of the targets. A skill that cites only `${keychain:}` references is also approved per item, with no `secret_target:` lines: the content hash binds the service and the account. A skill whose `run_env` cannot be read or is invalid is never approved in bulk either: it is listed for a per-item approval and its preview says `run_env: invalid, a run refuses it`. The caller's arguments and standard input are not covered by an approval: a script treats them as untrusted.

`approve mcp` for a descriptor that cites `${secret:}` references asks the server where each one points (`secret_resolve` with `targets: true`, no value), prints `secret_target: <concept>#NAME -> <target>` for the person to check, and records a hash of them with the approval: it needs a reachable server and a token that allows `secret_resolve`, and is refused without them. A later start whose targets differ is refused until the descriptor is approved again.

`approve mcp` prints a `shell: <interpreter> <flag> (a command string is run by a shell)` line, right after `target:`, for a stdio descriptor whose command is a shell interpreter with a command-string flag (`bash -c "..."`, `cmd /c`, `pwsh -Command`; `docs/sync.md` §MCP servers): approving it lets that string run, so read it in the descriptor first. A descriptor without one prints no such line. `approve skill` and `approve agent` print one `shell: <server>: <interpreter> <flag> (a command string is run by a shell)` line, after the `hash:` line, per MCP server the `SKILL.md` (top level of the skill) or agent frontmatter declares that way (`docs/sync.md` §Agents and hooks).

For an MCP descriptor that was approved before, the preview also prints a diff of the changed lines against the approved text (`unchanged since approved on <date>` when the hash and the secret targets are the same; when the descriptor is unchanged but that approval recorded no secret targets, it says so and that approving binds them; when only the target of a `${secret:}` reference moved, it says the descriptor is unchanged but the secret targets changed, as the approval binds them). Every form of `approve` and `approve revoke` takes `--sync`: it runs `cartographer sync` after a successful write and exits with its code; a declined or failed approval never syncs.

**Migration to the approval hash (D2772).** An approval recorded before the approval hash existed
(only a `content_hash`), or under an older scheme, keeps standing while the content is unchanged, and the next
`cartographer approve` of that artifact or the next `sync` where it still stands stores the current `approval_hash`
beside it, recomputed from the files the client received (never the server's value), with no prompt and no other field
of the entry touched; an upgrade asks for nothing again. `approve` and `approve --pending` record both hashes. A `sync`
that could not pull every KB, a `--dry-run`, an unreadable machine file and an artifact without files migrate nothing.
The preview adds `note: this file refers to <path>, which is not covered by the approval` when a shown file names a
Markdown file of the artifact that the approval hash leaves out (an edit of it is not asked again).

**Per-file list of an approval.** The approval of a skill, agent or hook also stores, in the machine file, the list of
what it covered: each item's path, part (`file` or `frontmatter`), execute bit and SHA-256, never a file's content (the
descriptor text stays MCP-only). `approve` and `approve --pending` write it, and the sync that migrates an approval to
the approval hash writes it with the hash. A later approval of the same artifact prints, after the files, `changed since
your approval:` with `changed`, `added` and `removed` paths, `exec bit <path>: no -> yes`, `frontmatter <path>`, and
`unchanged: <n> file(s)`; an approval with no usable list (an older client's, or one whose list fails validation: too
long, an invalid path, an unknown part or a digest that is not 64 lowercase hex, dropped whole) prints
`previous approval has no stored file list` instead. The list only feeds that text: the gate never reads it, and an older
client ignores the field (`files`, additive in `.cartographer-machine.json`) and drops it at its next save.

**One-time migration (D1166).** The first `sync` of a client configuration that has never run it approves,
by itself, a hook, skill or agent that needs approval, has no approval recorded and is already installed
with the same content hash the KB serves now (the lockfile entry says so), and prints one line per artifact:
`approved <kind>/<name> [kb:<kb>]: installed before approvals existed, unchanged`. An artifact whose hash differs
from its lock entry, or that is not in the lockfile, stays `needs_approval`. The migration runs once: its
marker, `approvals_migrated`, lives in the machine file `.cartographer-machine.json` beside the approvals, and stays in `.cartographer.yaml` as a tombstone (so losing the state file or the machine file cannot re-arm it), is never cleared, and is not set by a dry run or
by a sync that could not pull every KB, so a later `approve revoke` is never undone. A `sync -dry-run` before it
previews it: `would approve <kind>/<name> [kb:<kb>]: installed before approvals existed, unchanged` for what the real
sync would approve, `needs_approval` only for the rest, and the marker stays untouched (#1176). A first `connect` of a client with no agent and no install yet writes the marker itself, so its first sync does not rewrite `.cartographer.yaml` (#1302); a client that is already connected keeps it unset until its own first sync.

Written/updated by `connect` in the user's home directory (`~/.cartographer.yaml`, machine-wide — `clientconfig.TargetDir`, D52): it records which server the machine is connected to (the connected providers are in the Compass state file, below). One file per machine, not per project: this avoids drift with a provider connected in one repo but not another.

**`servers:`** is the list of servers, one entry per server, with the keys (`name`, `url`, `auth`, `token`, `allow_insecure_http`, `ca_file`). `sync` follows every entry; `connect` sets one of them (`--server-name`); `setup` refuses two or more; `disconnect` and `reconnect` take `--server`; a server taken out of the list by hand has its MCP entries removed by the next `sync` (`[<name>] no longer in servers: its entries are removed`; an entry whose url is not the server's is left and named); there and with `disconnect --server`, its KBs also leave the provider and folder bindings (`<server>/<kb>` at once; a bare name once every listed server is known and none serves it or hands it down as an ancestor), and a list left empty means no KBs; `status`, `approve`, `workspace bind` and `client bind|kb` know every server's KBs and accept `<server>/<kb>`. With several, a server that names a KB outside `[A-Za-z0-9_-]`, or whose `<name>-<kb>` MCP entry is another's, is held. A bare bound name belongs to the server that served it, from a sole server on and through renames: when another serves it in its place, after a move or a departure, the provider is held (by `connect` too, and the bridge refuses a write to it) and the name is neither re-pointed nor unbound until `client bind`, `workspace bind` or `connect --kb` names it again, which takes it from the new server for every provider. Only a provider's own bare names are held for this or for being served twice, never `<server>/<kb>`, `all` or a follower. A later server that becomes first stops every command, before any request, while `.cartographer-token` is there or when it would be sent `$CARTOGRAPHER_TOKENS`; so does one added above the sole server of a file (whose name and url are kept when it takes a token), any second server while the client knows no owner of the token it has, and a later entry whose url passed to or from another name while a token file carries its own. While the state file still remembers the first server that was removed (a `disconnect --server` that wrote it and could not write the client file), `$CARTOGRAPHER_TOKENS` is that server's: it stays the first of the list, and any other server that would read the variable is refused, naming it as the owner, until it has a `token: ${NAME}` of its own. A renamed server, or a new first one, reads its old token file until the config is saved, which moves it; approvals and consent follow a rename. With two servers or more an approval is stored as `<server>/<kb>` when the server is known, so another server that takes the name asks again; `sync` rewrites a bare one to the one server that had the KB before that sync, and leaves it bare when a server has no cache or several had the name. A `knowledge_bases` entry naming a server that is not in the list applies to nothing, and `doctor` warns. Each entry needs a `url`, and a `name` (`[A-Za-z0-9_-]`) unless it is the only one; names and urls are unique. A sole entry may leave out `url` and `name` too, which take their defaults. Every save writes `servers:`. With two servers or more the state file (below) keeps each server's cache under `servers.<name>`, dropped at the next save after a rename or removal; the first server's is also in the old top-level keys, for older clients, until the next minor. The first server's token file is `.cartographer-token`, another's `.cartographer-token.<name>`, under the same rules. `CARTOGRAPHER_TOKENS` and `.cartographer-token` belong to the first server alone: a later server whose token is a literal, `${CARTOGRAPHER_TOKENS}` or absent reads `$CARTOGRAPHER_TOKENS_<NAME>` (upper case, `-` as `_`), which its MCP entries reference; two names that would share that variable are refused. With one server listed `<server>/<kb>` and `<kb>` are one KB everywhere, a tool call that names another server's `<server>/<kb>` (one that left the list) is refused with `no server named "<server>" in the client file (the one listed is <name>): nothing was sent`, and where both are written the stricter wins (`read`, `artifacts: false`, a `false` flag; the bare identity and pins). `knowledge_bases.<kb>` applies to `<server>/<kb>` too, and `<server>/<kb>` to the bare name that server serves; where both set a key, `<server>/<kb>` wins while one server serves the KB, and the spelling in use otherwise. Across servers a KB keeps its bare name; only when two serve or hand down (as an ancestor) the same one is each `<server>/<kb>`, a handed-down one from the sync after the one that first hears of it (`status` shows drift until then). Two workspace paths that clean to one folder are one binding with the KBs of both; with different options the provider is refused until one is gone. When two serve it, resolving the bare name is an error (`KB "<kb>" is served by <s1> and <s2>: use <s1>/<kb> or <s2>/<kb>`). A binding stores the name as typed (`<server>/<kb>` reaches its KB when no other server serves the name too), and refuses any other `/`.

```yaml
servers:                        # what the machine needs to reach each server
  - url: http://127.0.0.1:39273/mcp
    name: cartographer            # name under which the server is registered in the MCP configs (always "cartographer", overridden only by editing this file)
    auth: false
    token: ${CARTOGRAPHER_TOKENS} # a literal token or ${ENV}; a literal keeps this file at mode 0600 (D906). Unattended runs fall back to the private token file
    allow_insecure_http: false    # D1023; written only when true. true: accept a plain http:// url that is not loopback (the token then travels in clear); set by `connect --allow-insecure-http`
    ca_file: ""                   # written only when set; PEM file of the private CA of an https:// server (absolute, ~ and $HOME expanded), accepted for the server host only on top of the system roots; set by `connect --ca-file`, CARTOGRAPHER_CA_FILE wins for one run
defaults:
  unbound_access: read          # access of a folder under no workspace binding, for every provider (read | write); a provider's own unbound_access beats it
providers:                      # one entry per provider (D1731); a provider with no entry receives every known KB
  claude:
    kbs: [homelab]              # per-provider KB binding (D169); absent = every known KB
    scope: workspace            # provider | workspace (D193); set by `cartographer workspace bind`
    unbound_access: write       # D1731; this provider's mode for an unbound folder
    config_dirs: [~/.claude/accounts/b]   # extra Claude Code config dirs (CLAUDE_CONFIG_DIR) whose .claude.json also gets the MCP entry (D755); claude only; does not make the binding explicit
    access: read                # with tools: minimal, the read-min profile of `connect --access read-min` (D1184)
    tools: minimal
    no_lineage: false           # with kbs: true follows none of the KBs the bound KBs depend on; absent = they are followed (their stored closure, set by `sync`)
    exclude: [core-kb]          # with kbs: KBs never brought by lineage; one that is also in kbs is a mistake (own KBs stay bound)
    workspaces:                 # explicit workspace bindings, [{path, kbs, worktrees}] (D193); set by `cartographer workspace bind`, `instructions: local|tracked|none` per entry (absent = `tracked`; a new bind stores `local`)
      - path: ~/projects/work
        kbs: [homelab]
        worktrees: true         # `workspace bind --worktrees`: opt in to the repository's linked git worktrees; absent = off, a rebind without the flag turns it off
  opencode:
    allow_symlinks: [$HOME/.config/opencode]   # links that writes may follow, the link itself (D148 refined); off by default; edit with `cartographer client symlinks`; does not make the binding explicit
knowledge_bases:                # one entry per KB, for every provider; default holds the identity of every other KB
  default:
    identity: Ada Lovelace <ada@example.com>   # D904; the git author of this machine's writes; without one, the identity git resolves in the session's repository (an HTTP entry: the global one)
  work-kb:
    access: read                # D1409; connects the KB read-only on every provider that receives it; edit with `cartographer client kb`
    artifacts: false            # D1408; stops the KB's skills, subagents, hooks and MCP descriptors (it stays connected)
    transversal: true           # the KB's instructions and read access reach every session of a provider in workspace scope; artifacts stay tied to a binding; no effect in provider scope; edit with `cartographer client kb`
    trade: true                 # exclusive with transversal: also the KB's artifacts reach every bound folder, below the folder's own KBs (docs/kb-inheritance.md); edit with `cartographer client kb`
    identity: Ada Lovelace <ada@corp.example>  # an entry decides: "" sends no author (the server names the token), an invalid one sends none and `sync` warns
    signing_keys: []            # Ed25519 public keys pinned per source KB (`connect --pin-key`); never learned from a sync
placeholders:                   # how {{repo:<key>}} and {{path:<name>}} resolve (D75, D1731)
  search_roots: ["~/Documents", "~/src", "~/code", "~/projects"]   # where repoindex.Scan looks for git clones for {{repo:<key>}}; the default, 4 levels deep (a constant, D906); a default root that does not exist is skipped silently; consulted only for a key with no `placeholders.paths` entry
  paths: {}                     # manual name -> path mapping for {{path:<name>}} (and an override for {{repo:<key>}}); edit with `cartographer paths set`
  ignored: []                   # placeholder ids known to be absent on this machine, e.g. repo:work-tools (D282); edit with `cartographer paths ignore`
approvals_migrated: false       # set by the first sync once it has approved what was already installed unchanged (D1166); never cleared, do not edit. Stays true after the approvals moved to the machine file (D1728)
update_check: true              # D254, D906; written only when false. false: no update lookup at all, neither for a release nor at the plugins' sources. The client never installs a release by itself
usage_scan: true                # D326; written only when false. false: sync reads no session transcript and reports no skill usage (docs/sync.md §Usage scan)
```

Every key, with its values and default, is the `Schema` table in `internal/clientconfig/schema.go`.

The write-findings hook (D353) is always installed (Claude Code, Codex, ...); `docs/sync.md` §Layer 1.

**The file documents itself (D747).** Every key it holds carries a comment (what it does, then one line
with its values, default and notes), and the keys that are not set are listed commented out under
`# --- available settings: uncomment a key to set it ---`, like a Helm `values.yaml`: a blank line between
keys, each with the value to uncomment, and an example under a map or a list (`# scopes:` /
`#   claude: workspace`). Files written before that wording have `# --- available settings ---`; a realignment
reads either divider and writes the new one. A key you add below the block does not get a second copy: the block that
the parser reads as that key's head comment goes back to the foot of the previous key (of the file, for the first key),
and the text above the divider stays on your key, glued to it or not (the block is cut at its divider; a note glued
below its last line moves with it, a note after a blank line stays above its key). A file with two blocks, one on each side of a key, ends with one. The text comes from one table, `Schema` in
`internal/clientconfig/schema.go`, which is also what `config.example.yaml` and the config view read;
a test fails when a key exists in the file without an entry there, so a new setting starts in the
table. `Save` is a `yaml.Node` round-trip of the existing file: a comment you wrote and a key the
program does not know survive every save, a key you had commented out leaves the block when it gets
set, and a file written by an older version gains the comments at its next save. A comment the schema
wrote in the wording of an earlier release is rewritten to the current one at the next realignment (the
key's `Previous` descriptions, whatever default or values line went with them), and the comment of a
removed key goes with it, wherever an older realignment left it. A save that changes
no setting does not rewrite the file. A file with no comments loads exactly as before: comments are
additive.

**Realignment on `sync` (D903).** The first `cartographer sync` after an upgrade that removed a key
brings the file up to date, under the client-state lock: a removed key is dropped, a value that switched
a feature off is reset to the default, the comments above are written, every other value, comment and key
order stays, and the original is kept beside it as `.cartographer.yaml.bak-<version>` (a numeric suffix
when one of that name exists; `service install` realigns the file first too, so it leaves the same copy of an older file). `sync` prints what it changed; a second run changes nothing and writes no
backup, and `sync --dry-run` writes nothing. The registry of removed keys is `Retired` in
`internal/clientconfig/realign.go`, next to the schema. A removed key met later, edited back in by hand,
is ignored with a warning that names its replacement; it is never an error. A client file that cannot be rewritten is read as it is for that run (a one-server file as a list of one server): one warning names the file and the cause, the next `sync` tries again, and a command that has a new setting to write fails.

**The server list (D100041).** `server:` is no longer a key. The first `sync` after the upgrade
rewrites it, or the older flat `server_url`, `server_name`, `auth`, `token`, `allow_insecure_http`, into a one-entry
`servers:` list with `name` written out; comments and unknown keys stay with their values. It prints one line,
`moved server: now a one-entry servers: list (name <name>); …`, keeps the original as `.cartographer.yaml.bak-<version>`, and
a second run changes nothing. A file it cannot write (a read-only mount) still loads, with one warning that the next
sync rewrites it. A `servers:` list beside any of the old keys, or an old key set twice with different values, stops
the rewrite. **Downgrade:** an older client does not read `servers:` and would use the default URL: restore the backup first.

**The groups (D1731).** `search_roots`, `paths` and `ignored_paths` moved into `placeholders:` (`search_roots`, `paths`, `ignored`) through the `Moved` entries of `Retired`; `Load` reads both, and a different value at each is an error.

The per-provider and per-KB keys follow the same path. The realignment moves `clients`, `scopes`, `unbound_access` and
`workspaces` into `providers.<provider>` (`kbs`, `config_dirs`, `access`, `allow_symlinks`, `scope`, `unbound_access`, `workspaces`), with
`unbound_access.default` going to `defaults.unbound_access`; `kb_options`, `identities` and `signing_keys` go into
`knowledge_bases.<kb>` (`access`, `artifacts`, `identity`, `signing_keys`), with `identities.default` going to
`knowledge_bases.default.identity`. `clients.<p>.access: read-min`, one value for two things, is written as
`providers.<p>.access: read` plus `tools: minimal`; `Load` accepts only that pair (a lone `access: read` or
`tools: minimal` is an error naming the provider). A `*` segment in a `Moved` entry stands for every provider or KB the
file names, so one entry moves them all; a KB name with a dot or a `*` in it moves like any other (a KB is named after its folder), each key addressed literally. `Grouped`
renders a flat file in the current layout in memory, for the settings report and `cartographer config`. `mcp_approvals` and `plugins` are
not part of the groups.

**Key order.** The realignment that moves keys into their groups writes the whole file in the order of the
`Schema` table (the root keys, the keys of a `servers` entry and of `placeholders`) and, inside a provider, `kbs`, `scope`,
`unbound_access`, `config_dirs`, `access`, `tools`, `allow_symlinks`, `workspaces`; inside a knowledge base, `access`, `artifacts`,
`identity`, `signing_keys`. A comment travels with its key, an unknown key stays right after the key that preceded it
in the file, and the order of the providers, the KBs and the list entries is the file's. A file that needs no move
keeps its order until `cartographer client realign --reorder`, which rewrites it in that order (the original is kept
as `.cartographer.yaml.bak-<version>`, a second run changes nothing); `cartographer client realign` alone is the
realignment of `sync` on demand. A `sync` that fails after it migrated the file does not say that no configuration was modified: the error says the sync modified nothing, that the file was migrated to the current format before it ran, and where the original is kept (#2221). A KB name with a dot in it is an ordinary key for the reorder.

The registry holds the Compass keys `token_env` (rewritten as `token: ${NAME}`, comments kept),
`trust`, `write_findings_hook`, `search_depth`, `update.check` and `update.policy` (`update_check`, which an
`auto-patch` policy turns into `true`), `agents`, whose **value moves** to the Compass state file, and
`sync_timer_opt_out` and `mcp_approvals`, whose **values move** to the machine file (below)
before the YAML drops them. A realignment that cannot write those files stops and leaves the keys where they are. Until a file is realigned (a read-only mount), `Load` honours the old
`token_env`, `update.check`, `agents` and `sync_timer_opt_out`, and `mcp_approvals` while the machine file is absent.

**Machine-written records live in `.cartographer-state.json`**, next to `.cartographer-client.lock` and
`.cartographer-sync.lock.json` (D747). `known_kbs` (the KB names `/health` advertised at the last
`connect`/`sync`), `server_mount_mode` and `server_routed_path` are rewritten wholesale by every
sync, which is why they left the file you edit; since D906 it also holds `agents` (the connected clients,
maintained by `connect` and `disconnect`), for the same reason: they are written by commands, never by a person. Because of them it is
**not disposable**: a deleted state file means no connected client until the next `connect`. A sync that only refreshes them writes the state file
and leaves `.cartographer.yaml` byte-identical, mtime included. The state file is JSON, never
hand-edited. An installation from before keeps these keys in `.cartographer.yaml`; `Load` reads them
from there while the state file is absent, and the next save moves them (the legacy `kbs` key, read
since D169, goes the same way). An unreadable or corrupt state file is treated as absent, with one
line on stderr that names what to redo: the known KBs come back with the next `sync`, but the connected agents do not (`connect`); the next save keeps the unreadable bytes as `state.json.bak` before replacing the file. 

**The machine file, `.cartographer-machine.json` (D1728).** What Compass's own commands record and no sync can rebuild: the local approvals (`cartographer approve`; hooks, executable artifacts and MCP descriptors, under `<kind>/<name>` for the first two), the `approvals_migrated` marker and the opt-outs `sync_timer_opt_out` and `tray_opt_out`. JSON, mode 0600, never hand-edited, and **fail closed**, unlike the state file: if it exists and cannot be read or parsed, `Load` approves nothing, treats the pre-approval migration as done (so nothing installed is approved in its place) and warns that the file is unreadable; `Save` leaves it untouched, and a command that would record an approval or an opt-out stops with an error until the file is fixed or removed (removing it asks for every approval again). A machine with nothing to record has no such file. An installation from before keeps these keys in `.cartographer.yaml` (the approvals and the marker) and in the state file (the opt-outs): `Load` reads them while the machine file is absent, and the first save or `client realign` writes the machine file, then drops the old keys, after keeping `.cartographer.yaml.bak-pre-machine`. Once the machine file exists the old keys are ignored. `approvals_migrated: true` stays in the YAML as a tombstone and the two opt-outs are still copied into the state file for this minor, so an older client after a downgrade sees the marker set (it never re-approves what is installed), no approvals (it asks again) and its opt-outs. If the machine file later disappears (deleted, a dangling link) the tombstone makes `Load` approve nothing, migrate nothing and warn to give the approvals again with `cartographer approve`; the pre-migration YAML is the `.bak-pre-machine` copy. While the file is unreadable, `Save` and `client realign` keep the old YAML keys and stop rather than drop them. The machine file is read even when `.cartographer.yaml` does not exist: the commands that write without one (`connect`, the opt-out commands, `plugin`) start from `clientconfig.LoadOrDefault`, the defaults plus the machine and state files, so a connect never replaces it with defaults (D2365).

`providers` is user-owned: `sync` never writes it, and `connect` writes a provider's binding only on its first connect, when it has none (the KB selection, `--kb`), or when `--kb` is given again; it is otherwise maintained with `cartographer client` (below). `kbs` is a list of KB names, or the word `all` (`kbs: all`): the provider then receives every KB the server mounts, as one with no binding does but as a recorded choice; `kbs: [all]` is a list naming a KB called `all`, and any other scalar is a load error. A downgraded client cannot read `kbs: all` and asks to fix or delete the file.

`.cartographer.yaml` is written atomically (a temporary file beside it, `fsync`, rename) and the operator's own file keeps what they gave it: a **symlink** (stow, yadm) is followed and its target replaced, so the link survives; an existing **mode** is kept (a literal token only ever takes group and other access away, never gives it). This differs from the no-follow rule of the Compass directories (D148) because it is the operator's own file, written on their own command, not a path inside somebody else's checkout. A key the file does not carry (`servers[].url`, `servers[].name`, `servers[].token`) loads as the schema's default, as `Default()` does; an explicit empty value stays empty.

### `cartographer client`

Declares which Knowledge Bases each connected provider may receive. Every
subcommand works without a network: it reads and writes `.cartographer.yaml`,
and only `client bind` asks Meridian for its KB list when it is reachable
(table below), so a KB name that is not currently advertised is a warning, not
a failure.

| Command | Effect |
|---|---|
| `client list` | one row per connected provider: resolved KBs and the origin of the answer (`explicit` / `all (follows the server)` / `default (all known)`) |
| `client show <provider>` | that provider's bound KBs, its origin, and the known KBs it is **not** bound to; for `claude` also a `config dirs` line: `$HOME` (default), each declared dir, and an undeclared `CLAUDE_CONFIG_DIR` marked `not declared` |
| `client bind <provider> <kb>[,<kb>...]` | adds to the binding (the output lists the resulting binding and what this call added); creating the first binding narrows the provider from "every known KB" to only those listed, and the output says so; it asks Meridian for its KB list once and refuses a KB Meridian does not mount (without rewriting the cached list, `sync` owns it, D721); with Meridian unreachable it falls back to the cached list and only warns; duplicates in the list are stored once; `--no-lineage` or `--exclude <kb>[,<kb>...]` after the list opt the provider out of lineage and replace the stored options whole, as `workspace bind` does (a bind without them turns them off), with the usage errors of `connect --kb`, a bind of a KB the provider excludes refused and an `--exclude` naming a KB Meridian does not mount refused like a bound one; `client show` and `client list` print `[no lineage]` / `[exclude core-kb]` and the lineage KBs with the KB they come from, and `client show` the `client bind` command that repeats the options |
| `client bind <provider> --all` | records `kbs: all` in place of the list (and its lineage options): the provider follows every KB the server mounts. It needs no network, prints what the provider was bound to and `run cartographer sync to apply`; `--all` with a KB name or a lineage flag is a usage error. A `client bind <provider> <kb>` on a provider holding `all` replaces it with the list `[kb]`, printing the same reduction note as a first bind |
| `client unbind <provider> <kb>[,<kb>...]` | removes; removing the last KB leaves the provider bound to **no** KBs |
| `client reset <provider>` | deletes the binding, returning the provider to the default; for `all` it says the marker is gone and that the provider still follows the server through the default |
| `client update [--check=true\|false]` | shows, or sets, `update_check` (D254, D906): the release check and the check of the plugins' sources |
| `client realign [--reorder]` | realigns `.cartographer.yaml` to the current settings table, the same pass `sync` runs (the original is kept as `.cartographer.yaml.bak-<version>`); `--reorder` also writes the keys in the table's order, leaving a mapping as it is when one of its keys aliases (or merges) an anchor another of its keys defines |
| `client symlinks <provider> [--add <path>] [--remove <path>]` | lists, adds or removes the provider's `allow_symlinks` entries (§Symlinked config files and directories are refused unless listed); entries are compared expanded and cleaned, a `--remove` that matches nothing exits 1, and an entry that is `~`, `$HOME`, `/`, the home directory or holds a control character is refused |
| `client kb <kb> [--artifacts=true\|false] [--access=read\|write] [--transversal=true\|false] [--trade=true\|false]` | shows, or sets, the KB's per-KB options (the `knowledge_bases` map, D1408, D1409), for every provider; `--transversal=true` makes the KB's instructions and read access reach every session of a provider in workspace scope (its artifacts stay tied to a binding), `false` removes the key, and for a transversal KB the command names each connected provider where the flag has no effect (provider scope, or a provider that cannot be scoped to a workspace); `--access=read` connects the KB read-only (below), `write` removes the key; `false` stops `sync` from provisioning that KB's skills, subagents, hooks and MCP descriptors and removes the ones installed, while the KB stays connected; `true` removes the key; a KB Meridian does not advertise is a warning, not a failure; `--trade=true` declares the KB the person's trade (exclusive with `--transversal`: both are refused), see `docs/kb-inheritance.md`; prints `run cartographer sync to apply` |

`knowledge_bases.<kb>.artifacts: false` (D1408) is a narrowing, never a widening: it wins over `providers.<provider>.scope`, `providers.<provider>.kbs`, explicit workspace bindings and derived bindings, and changes neither which KBs a provider or folder reaches nor the KB's MCP tools. It does nothing on a server that does not name its KBs. `status` marks such a KB `artifacts: off (knowledge_bases)` under the provider's `kbs` line.

**`knowledge_bases.<kb>.access: read` (D1409).** The one KB is connected read-only on every provider that receives it, while the provider's other KBs stay writable; absent or `write` is the default and changes nothing in any URL. `sync` writes `readonly=<kb>,…` into the routed entry after `kbs=` and `access=` (only the KBs the entry reaches, escaped like `kbs`), and the workspace bridge sends the same parameter, so it applies in a bound folder too. With `providers.<provider>.access: read` and `tools: minimal` the provider is already read-only: no `readonly=` is written. With `providers.<provider>.scope` and `unbound_access` the stricter wins: an unbound read-only folder already covers everything, a bound folder is read-write except for the KBs marked `read`. It is a scope filter, not a security boundary (D737): a client that edits its own URL drops it; hard isolation is a server token role (`kb:<name>:r`). It needs a routed server: against a server without the routed endpoint `connect` and `sync` refuse, naming the KB and the fix, instead of writing an entry that would allow writes. The bridge fails closed on a server that predates the parameter (it sends no `Cartographer-Readonly` header), but a plain HTTP entry cannot check a header, so an entry written for a server older than this version ignores the setting silently: upgrade Meridian first.

Three states, resolved only through `clientconfig.Config.BoundKBs` and never by
testing a list for emptiness: **no entry** means every known KB (today's
behaviour, so an upgrade never strips artifacts from an already connected
client); **an entry holding an empty list** means no KBs; **an entry holding
names** means those. `default-deny` is what declaring an entry buys, not a
global mode — an operator who wants it everywhere declares a binding per
provider.

`bind`, `unbind` and `reset` save the configuration and stop: they never
trigger a sync, and print `run cartographer sync to apply`. `bind` also warns,
best-effort, when the new binding creates a cross-KB collision (D171); an
unreachable server makes that check skipped, never a failed command.

The binding governs the whole projection, not just artifacts: a provider's MCP
entries are emitted for its bound KBs only. Two rules there are easy to get
wrong and are pinned by tests — the entry **shape** comes from what Meridian
mounts (a bare `/mcp` auto-routes only when Meridian mounts exactly one KB, so
a client bound to one of four still needs `?kb=`), while the entry **set** comes
from the binding; and entry *removal* is driven by the union of every known KB,
never by a provider's filtered list, or an unbound KB's entry would be orphaned
forever.

`cartographer status` shows each provider's bound KBs and the origin of that
answer, plus a per-KB breakdown of what it currently holds, read from the
lockfile's recorded source.

`status` and `sync` read this file (via `internal/clientconfig`): without `.cartographer.yaml` they
fail with exit 2, suggesting `connect` first (`cartographer resolve` is the exception:
it works even without it, using `clientconfig.Default()`'s defaults).

## Lockfile v2 multi-provider

`.cartographer-sync.lock.json`, written by `connect`/`sync`, records for **each provider** what has
been materialized:

```jsonc
{
  "providers": {
    "claude": { "applied_revision": "9f86d081…", "server_version": "1.4.0", "managed": [ /* ManagedFile[] */ ],
                "resolved_placeholders": { "repo:tool": "/home/user/src/tool" },
                "unresolved_placeholders": { "path:kubeconfig": "no \"kubeconfig\" entry under paths: (.cartographer.yaml)" },
                "placeholder_sources": { "repo:tool": ["kb-a"], "path:kubeconfig": ["kb-a"] },
                "placeholder_decls": { "path:kubeconfig": { "description": "kubectl config" } },
                "paths_section_hash": "…" },
    "opencode": { "applied_revision": "9f86d081…", "server_version": "1.4.0", "managed": [ /* ManagedFile[] */ ] }
  },
  "workspaces": { "/path/to/repo": { /* provider → Lock: a separate namespace */ } }
}
```

`applied_revision` is the bare hex sha256 of the manifest. A lock also carries `base_dir` and
`project_scope` for a workspace projection, and `session_hook_limit_acked` (field by field in
`docs/sync.md` §Core concepts).

The old v1 format (`{"applied_revision", "provider", "managed"}`, single provider) is
automatically migrated on read (`provisioning.ReadLockFile`) into `{"providers": {<provider>:
{...}}}`. See `docs/sync.md` §Core concepts for the full model (drift, pruning).

## Bare `cartographer`

With no arguments in a terminal, `cartographer` prints a short status of this machine, a blank line,
then the usage (D1857). It is a help screen, not a check: it always exits 0
(`cartographer status` is the command with meaningful exit codes), it never writes to disk, and
the one remote read is the one `status` makes, bounded by 5 s. What the status says:

- no client config: ``next: run `cartographer setup` ...`` (D253), no network;
- a config that cannot be read: `client config cannot be read (fix it, or move <path> aside ...): <err>`, no network;
- a config with no agent connected: ``no agent connected (run `cartographer connect`)`` and the plugin
  section;
- otherwise the Meridian lines exactly as `status` prints them (header or error, version skew, updates
  available, configuration drift against Meridian), `next: <hint>` when the machine needs
  `setup`, one `  [<provider>] <state>` line per connected provider (`in-sync`, ``drift - run `cartographer sync` ``,
  `unknown`, ...) and `details: cartographer status | cartographer doctor`.

Per-artifact lists, kinds, bindings and the plugin table are `cartographer status`. Outside a terminal,
`cartographer` with no arguments prints only the usage (like `cartographer help`).

## Non-destructive merge

If a config file already exists, `connect` reads the existing content, adds or
updates only the Cartographer entry (`servers[].name`, default `cartographer`) and rewrites the file. Other configuration present
in the file (other MCP servers, other keys) is left untouched. The merge is at the level of the
server map, and of an entry (a KB's too) only the keys that say where it points and how it authenticates are **replaced whole**: `type`, `url`, `headers`, `command`, `args`, `env`, `environment`, `serverUrl`, Pi's `exposure`/`toolExposure`, OpenCode's `oauth: false`; in Codex `url`, `command`, `args`, `env`, `env_vars`, `bearer_token_env_var`, `http_headers`. One the new spec lacks is removed; every other key (and every Codex sub-table of a key not listed, wherever Codex wrote it) is the person's and stays. `tools`, `autoApprove` and `enabled` are written only when the entry is created. A KB's entry starts as new when its descriptor's `url`, `command` or `args` change, or when the person repointed it; a new launcher path or entry form alone does not. A Codex file with `mcp_servers` or the entry as an inline table or dotted keys, or a Cartographer marker inside a multi-line string, is refused unchanged ([D100039](decisions/D100039-sync-keeps-entry-policy.md)).
`servers[].name` is letters, digits, `_` and `-` only (the
emitters refuse anything else: it is an entry key, a bare TOML key, a tool prefix and a URL part). `disconnect` performs the
inverse operation (`configurator.Remove`): removes only the Cartographer entry (`servers[].name`) from the `mcpServers`/`mcp` map and
rewrites the file, leaving everything else intact (other MCP servers, other top-level keys). A save the client makes while Cartographer updates its file (an MCP entry, a hook registration, a Codex `config.toml` block, the instructions block) is merged in; a second one is a refusal telling the user to run the command again. The check and the rename are two steps, so a save that lands between them is still lost (rare). The files Cartographer owns whole (Kiro `cartographer.json`, the Copilot and Pi hook files, the OpenCode plugin) are the exception.

### Symlinked config files and directories are refused unless listed

Every write, mkdir and remove under a client directory goes through `internal/safewrite`, the same
guard that protects the provisioned artifacts (`sync.md` §Security): the provider's MCP config file
and the Codex `config.toml` blocks `connect`, `sync` and `disconnect` edit (`internal/blocktext`),
the instructions block, the hook registrations (`settings.json`, `hooks.json`, the Kiro, Copilot,
Crush, Pi and OpenCode files), the files `disconnect` and a sync prune, and the workspace's
`.git/info/exclude`. `os.WriteFile` on a symlink opens the link's *target*, and `os.Remove` or
`os.MkdirAll` under a linked directory act in the target too, so a config file that is a link, or a
directory above it under the Compass base dir that is one (a dotfile manager, a shared checkout), would send the
operation somewhere else. Both are refused, with an error that names the path and says to replace the
link with a regular file or directory or to list it under `providers.<provider>.allow_symlinks`; so is any other non-regular file or non-directory (device,
socket, named pipe, Windows reparse point). The base dir itself (`$HOME`, or the project dir in
workspace scope) may be a link, and a path that does not exist yet is created.

A refusal needs something to write or remove: a config with no entry or block of ours in it is a
no-op under a link too, never an error, so a dotfile-managed `~/.codex/config.toml` that needs no
change stays quiet. `--dry-run` refuses too, and previews a prune's refusal for the managed file
itself and for a shared config file that exists; it can flag a linked MCP config the real run would
leave untouched, and it does not check the file that holds a hook's registration.

The refusal is **per provider** (and, in a sync, per artifact):
- `connect` and `sync` report it as a warning (`mcp config left unchanged: …`, or
  `<kind>/<name> not installed: …` / `not removed: …` for a provisioned artifact: a skill, an MCP
  entry, the instructions block, a hook and its registration) and still write every other provider and
  artifact. After the warnings `connect` names the outcome per provider ([D1722](decisions/D1722-connect-status-exit-three.md)):
  `connected: <p>` when nothing was refused; `partially connected: <p> (skipped: <parts>: destination is a symlink)` when some
  parts were written and some refused (as on the last line of `sync`, a copy of edited files that could not be written reads `skills: the edited files could not be copied: …`, with the folder of the copies, and a cause that is not known reads `skills` alone, with no advice; an artifact the KB holds that this client refuses, for example a file path it cannot write, reads `skills: refused artifact` instead, with no symlink hint: the warning names it and the fix); `not connected: <p> (<parts> skipped: destination is a symlink)` when the MCP entry was
  refused, whatever else was written, because without it the agent cannot reach Cartographer (an entry refused for a corrupted marker block reads `MCP entry skipped: its marker block is corrupted: fix the markers by hand …` instead). The parts are what the run
  refused: `MCP entry`, `bootstrap hook`, `write-findings hook`, and the kinds of artifact (`skills`, `agents`, `hooks`,
  `instructions`). A refused *removal* (`<kind>/<name> not removed`) stays a warning in `connect` and does not count as a skipped part: the provider is still wired (`sync` exits 3 for one refused because the file changed twice). `wrote MCP entry <name>` is printed (by `connect` and `sync`) only for an entry that was written. **`connect`
  exits 3** when at least one provider ended partially or not connected; the others are still wired, so 3 is the signal, not an
  abort (0 and 1 keep their meaning, 2 stays configuration/operational); `reconnect` exits 3 the same way, and so does a real `sync` that was refused a write (#2099). A real `sync` also exits 3 when it skipped a bound workspace it cannot read (#2135) or was denied a removal by the permissions (`provisioning.ErrPruneDenied`, #2178: a per-file refusal, the lock keeps the entry; [sync.md](sync.md)). The bootstrap and write-findings hooks are no exception: a provider whose
  destination for them is behind a link gets a `<provider>: bootstrap hook not installed: …` warning and the
  others are still set up. A refused write of a new artifact is not recorded as installed, a refused update keeps the previous
  lockfile entry (its files on disk are still ours), and one whose removal was refused stays in the
  lockfile, so the next sync retries each. A hook's script is only removed once its
  registration is. When a stale per-KB entry could not be removed, that KB (only) stays in
  `known_kbs` until the entry is gone. A workspace's `info/exclude` behind a link, or a `.git` file that leads to no git directory, is a warning, not
  an error.
- `disconnect` prints `kept connected: …` for the provider, leaves its lockfile section,
  `.cartographer.yaml` entry and managed files (whatever could be pruned is) in place so the next
  `disconnect` retries, removes the others, and **exits 1** (an unusable config file is told apart from a symlink on that line). `reconnect`
  does not rebuild a provider its disconnect half kept, rebuilds the others, and also exits 1.

Nothing is written through the link until the operator replaces it or lists it (below). The legacy `.codex/config.json`
that `disconnect` cleans up is checked before `config.toml`, so a refusal there leaves both untouched.

#### Following a listed link: `providers.<provider>.allow_symlinks`

The refusal stays the default. A user who keeps agent config in a dotfiles repository (GNU Stow,
chezmoi) lists the links to follow, per provider, in `.cartographer.yaml`:

```yaml
providers:
  opencode:
    allow_symlinks: [$HOME/.config/opencode]
```

- An entry is the **link itself** (a file link such as `$HOME/.claude.json`, or a directory link),
  absolute or starting with `~/` or `$HOME/`; anything else, an entry holding a control character, and `~`, `$HOME`, `/` or the home directory itself make the file fail to load. Matching is lexical on the
  logical path Compass addresses, so spell the link, not its target.
- A listed **directory link covers everything below it**; a link nested below a listed one needs its own entry.
- The set is the union of every provider's entries: safewrite does not know the provider, and a path listed
  under one is a path the user listed.
- When a listed link points at another link, every hop of the chain must be listed too.
- The link is kept and the write lands on its target (a leaf link is resolved and the target replaced atomically, the
  target's mode kept). A followed leaf link is never removed and its target never deleted: a cleanup that would delete
  the file writes the emptied content through the link instead.
- A target that is not writable (a read-only store or mount) is a per-artifact refusal naming the link and the target.
- `TrustCodexProject` never follows a link, listed or not.
- **The key is read only from the user's own `.cartographer.yaml` in the home directory**, never from a file in a
  repository or the working directory: a cloned repository cannot choose which links are followed. An unreadable
  config registers nothing, so the refusal stays.
- `cartographer client symlinks <provider> [--add <path>] [--remove <path>]` edits the list (with no flag it lists
  each entry and its target; `--add` warns when the path is missing or not a link, since a link may not exist yet)
  and prints `run cartographer sync to apply`. A long-running process reads the key at its start.
- `--dry-run` prints `would write through symlink X -> Y` once per followed link and writes nothing; it does not
  probe whether the target is writable.
- Lockfile paths stay logical (relative to the base dir), never a resolved target.

## Installation

One channel per platform, and an upgrade uses the one the binary came from:

```bash
brew install beppetemp/tap/cartographer     # macOS (cask from the tap)
irm https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.ps1 | iex   # Windows (PowerShell, D252)
curl -fsSL https://raw.githubusercontent.com/BeppeTemp/cartographer/main/install.sh | sh
```

`install.sh` downloads the latest binary from the GitHub Release for the current platform (darwin/linux ×
amd64/arm64, plus linux/arm for ARMv7), verifies the checksum against the release's `sha256sums.txt` (a missing manifest is an error, D1022), and installs it into
`/usr/local/bin` (or `~/.local/bin` if not writable). Also supports `update` and `uninstall` as the
first argument. Run from a Windows shell (Git Bash, MSYS2, Cygwin) it refuses and prints the `install.ps1`
command instead. `install.ps1` is the Windows counterpart (install/`update`/`uninstall`, per-user,
checksum-verified). See `docs/deployment.md` §Client installation.

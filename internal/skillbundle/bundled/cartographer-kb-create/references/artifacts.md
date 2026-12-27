# Authoring the KB's artifacts

A KB is not only what an agent reads — it is also **how that agent is set up to
work**. Skills, subagents, hooks, MCP descriptors and standing instructions are
content of the KB, authored with the `artifact_*` tools and materialized into
every connected client's native format.

This is different from `skill_install`, which copies a **bundled** skill (one
shipped inside the binary) into the KB. That is installation, not authoring.

`artifact_list`, `skill_list` and `skill_install` are not in `tools/list`: the server
answers them when called by name, but a descriptor-bound host that calls only the tools
it lists (Codex) cannot. There, take the inventory from `artifact_read` of a known path,
and leave installation to the operator.

## 1. The accepted paths

`artifact_write` accepts exactly these, relative to the KB root — anything else
is refused:

| Path | Kind | Shape |
|---|---|---|
| `skills/<slug>/**` | skill | a directory; `SKILL.md` is required, `scripts/` and `assets/` optional |
| `agents/<slug>.md` | subagent | one Markdown file, YAML frontmatter + prompt body |
| `hooks/**` | hook | a directory; `hook.json` plus the script it runs |
| `mcp/<slug>.json` | MCP server | one JSON descriptor |
| `instructions.md` | instructions | one Markdown file at the KB root |
| `templates/<slug>.md` | template | KB-only (D109): never materialized into a client |
| `paths.yaml` | path registry | KB-only (D263): the declared `{{path:…}}`/`{{repo:…}}` keys, served to clients as data |
| `glossary.yaml` | glossary | KB-only (D276): `terms:`, a list of `{canonical, aliases, forbidden}`; expands search and flags forbidden terms |

## 2. The minimum shape of each

### `skills/<slug>/SKILL.md`

```markdown
---
name: my-skill
description: One sentence saying when an agent should load this skill.
---
# My Skill

Procedure the agent follows.
```

Frontmatter `name` and `description` are both required, and `name` must equal the
directory name. Auxiliary files travel as raw bytes with their executable bit
preserved, so `skills/my-skill/scripts/run.sh` stays executable in the client.
In the client, a generated `SOURCE.env` sits beside the materialized `SKILL.md`:
`CARTOGRAPHER_KB_NAME=<kb>` and, when the KB's root is on that machine,
`CARTOGRAPHER_KB_ROOT=<path>` — a script reads it instead of hard-coding a path.
Never ship a file named `SOURCE.env` yourself: the skill is then not materialized.
**The description starts from the scope** (`Acme: review a merge request ...`): a client
chooses by name and description before reading the body, and the first words are what
separates the KB's skill from a generic one. The name starts with the KB's
`artifact_prefix` when it sets one (§3).

### `agents/<slug>.md`

```markdown
---
name: my-agent
description: When the main agent should delegate to this one.
---
You are …
```

Both frontmatter fields are **required**, and `name` must equal the file name
(D283) — `artifact_write` refuses the file otherwise. A `providers:` block is
validated too (D291): it carries each client's own restriction, copied verbatim. The
body is the agent's prompt and travels verbatim. This one
source file is translated per provider: Markdown for Claude Code and Antigravity,
TOML for Codex, JSON for Kiro, `.agent.md` for Copilot CLI, an OpenCode agent file for
OpenCode; Crush has no agent destination
([sync.md §Kind × provider matrix](https://github.com/BeppeTemp/cartographer/blob/main/docs/sync.md)).
`tools` and `model` keys are
dropped in the translations that cannot carry them, because those names are not
portable between clients. An agent with **no** frontmatter description falls back
to the artifact's own name, which makes it nearly unselectable — write a real one, and start
it from the scope (`Acme: delegate ...`) like a skill's.

### `hooks/<name>/hook.json`

```json
{
  "event": "SessionStart",
  "matcher": "Write|Edit",
  "command": "./on-session-start.sh"
}
```

`event` uses the Claude Code event names as the source vocabulary and is
translated per provider; `matcher` is optional; `command` is resolved relative to
the hook's own materialized directory unless it is absolute — so ship the script
beside the `hook.json` and reference it relatively. An event with no equivalent on
a given provider leaves the hook materialized and produces a **warning, not a
failure**: expect that on a heterogeneous machine.

### `mcp/<slug>.json`

```json
{
  "type": "http",
  "url": "https://example.com/mcp",
  "headers": {"Authorization": "Bearer ${EXAMPLE_TOKEN}"}
}
```

`type` is `http` (needs an absolute `url`, rejects `command`/`args`) or `stdio`
(needs `command`, rejects `url`/`headers`). Every `headers`/`env` value **must**
contain at least one `${VAR}` reference: a value with none is rejected as a
probable hardcoded secret. The client resolves the reference against its own
environment at apply time, so no credential ever lives in the KB. Unknown JSON
fields are rejected.

### `instructions.md`

Free-form orchestration directives at the KB root. Its body is folded into the
generated instructions artifact after the auto-generated archives and agent
sections (D61) — it augments them, it does not replace them. Its frontmatter is
dropped from that text; `lint` reads two optional keys from it: `perimeter` (a
word every skill description should contain) and `legacy_paths` (old path
prefix → replacement, applied by `kb_repair legacy_path`).

### Mapping a Copilot setup to KB artifacts

For a KB that targets GitHub Copilot (the `copilot` CLI and Copilot in VS Code, Copilot harness), each
Copilot piece has one KB artifact; Cartographer writes it into `$HOME/.copilot`:

| Copilot piece | KB artifact | Notes |
|---|---|---|
| skills | `skills/<slug>/` | listed and invoked through the `skill` tool |
| custom agents (`*.agent.md`) | `agents/<slug>.md` | translated to `.agent.md`; the artifact name is the agent name, `description` is used (defaults to the name), other frontmatter such as `tools` and `model` is dropped, `providers.copilot` is carried verbatim |
| always-on instructions (`copilot-instructions.md`, `AGENTS.md`) | `instructions.md` | one managed block; per-glob `*.instructions.md` has no equivalent and is not generated |
| hooks (`hooks/*.json`) | `hooks/<slug>/hook.json` | `event` is one of `SessionStart`, `PreToolUse`, `PostToolUse`; no matcher (a matcher means installed, not registered) |
| MCP servers | `mcp/<slug>.json` | |
| prompt files (`.prompt.md`) | a user-invocable skill | no equivalent is generated; whether a skill appears as a `/` command in the Copilot harness is not observed |

In a bound workspace (read once the folder is trusted) agents go to `.github/agents/<name>.agent.md` and hooks to
`.github/hooks/cartographer-<name>.json` with their files in `.github/cartographer-hooks/<name>/`; skills go to
`.agents/skills/` and instructions to `AGENTS.md`. MCP has no project cell.

VS Code's Local harness is not written to, and the VS Code profile folder is never touched.

### `paths.yaml`

```yaml
paths:
  claude-home: {description: Claude Code's per-user directory, default: ~/.claude}
repos:
  kb-tools: {description: the tooling repository, remote: gitlab.example.com/team/kb-tools, default: ~/src/kb-tools}
```

A key is any non-empty text without `{`, `}`, a backtick, `|`, a control character or whitespace other than a space (`claude-home`, `shared_drive`, `host/owner/name`); `description` is required; `default` must start with `~/` or
`$HOME/`; `remote` is a clone URL or `host/owner/name`. Any other field, or a malformed value, is
refused with the entry named. The procedure for choosing keys is §Vocabulary in the skill.

## 3. Naming rules

These apply to a skill's `name` and directory, and they are the **intersection of
what the supported clients accept**, not the most permissive union (D191). A skill
Cartographer accepts and a client silently ignores is a no-op in the agent's
catalogue, and that failure is invisible from the KB:

| Rule | Severity |
|---|---|
| `name` is required | error |
| `name` is `[a-z0-9]` segments joined by single `-` — no uppercase, no `_`, no leading/trailing `-`, no `--` | error |
| `name` is at most 64 characters | error |
| `name` equals the directory name | error |
| `description` is required | error |
| `name` starts with the KB's `artifact_prefix` plus `-`, when the KB sets one (also for an agent) | warning: a lint finding, `artifact_unprefixed`, not a refusal of the skill (`skill_invalid` excludes a skill from the manifest, this does not) |
| `description` is at most 1024 characters | warning |
| body is at most 500 lines | warning |

An error excludes **that skill** from the manifest and nothing else: the KB's
other artifacts still sync, and the reason names the KB, the skill and the rule.
Warnings exclude nothing.

## 4. The write protocol

`artifact_write` is optimistic-concurrency, and the rule is inverted between
create and update. Getting it wrong is the first thing that happens to everyone:

- **Creating a new file** — *omit* `if_match`. Passing it on a file that does not
  exist fails with `stale_write: <path> not found`; and if the file *does* already
  exist, omitting it fails with `already_exists: <path> already exists (sha256 …)`.
- **Updating an existing file** — `if_match` is **required**, and its value is the
  sha256 of the current content, taken from `artifact_read` or `artifact_list`.
  A missing or mismatched hash fails with `stale_write`.

So the loop is: `artifact_list` (or `artifact_read`) → take the sha256 → write
with `if_match`. On `already_exists`, read the file and retry as an update. On
`stale_write` for a file you believe exists, someone changed it since your read:
read it again, reconcile, retry.

`artifact_delete` always requires `if_match`, and removes the artifact's own
now-empty directory for skills and hooks.

## 5. What happens after the write

`artifact_write` alone changes **nothing** on any client's disk. The artifact
reaches an agent through a chain, and each link can stop it:

1. **Manifest** — the server scans `skills/`, `agents/`, `hooks/`, `mcp/` and
   `instructions.md` and builds the list of artifacts the KB offers. A skill that
   fails a naming *error* is excluded here.
2. **Binding** — the client must be bound to this KB. On a server with two or
   more KBs, `connect` requires the choice explicitly (D190).
3. **Consent** — everything a KB ships is installed (the client has no trust
   switch), except what runs on the user's machine: an **MCP descriptor** (an MCP
   server receives the agent's data through it, signed or not), a **hook**, any
   artifact shipping a file with the execute bit or declaring `hooks`/MCP servers in
   its frontmatter, a skill whose `SKILL.md` holds commands the client runs when it
   loads it (a `!` right before a backtick, or a fence opened with `!`), and an agent
   whose `permissionMode` is not `default`, `manual`, `plan` or `dontAsk`. Each needs the user's `cartographer approve <kind> <name> --kb <kb>`,
   bound to the exact content hash (a change needs a new approval), signed or not. An MCP approval
   that cites `${secret:}` is also bound to where each reference points (D2491): a change of target needs a new approval.
4. **Materialization** — `cartographer sync` writes the translated artifact into
   the client's native directory.

So after authoring: run `cartographer sync`, then **restart the agent session** —
skills and MCP tools are loaded at session start.

A materialized `SKILL.md` carries a provenance block naming the source KB, its
path there, and its content hash. **Editing the materialized copy is not a
channel**: the next sync replaces it. The supported channels are `artifact_write`
on the owning KB, or a git push to the KB repository — the block states which,
with the exact path.

## 6. The rest of the loop

- `artifact_list` (not in `tools/list`) — inventory, with the sha256 of every file. Start here.
- `artifact_read` — one file's content plus its sha256.
- `artifact_write` — create or update, per §4.
- `artifact_delete` — remove, `if_match` required.

Full reference, under `https://github.com/BeppeTemp/cartographer/blob/main/docs/`:
`skills-services-secrets.md` (skills, services, secrets) and `sync.md` (manifest,
trust, pruning).

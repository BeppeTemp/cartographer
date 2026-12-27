# Skills, services and secrets

A KB can distribute agent procedures, describe external services and keep
encrypted service values beside its versioned knowledge.

## Skills

A skill is packaged as a folder with a `SKILL.md` file: an installed skill lives at `skills/<name>/SKILL.md`. Cartographer validates
the Agent Skills frontmatter (`name` and `description`) and exposes installed
and binary-bundled skills through `skill_list`. `skill_install` copies a
bundled skill into the KB.

The bundled catalog (`internal/skillbundle/bundled/`) is `cartographer-ops`, `cartographer-docs`, `cartographer-kb-create`,
`cartographer-kb-answer`, `cartographer-kb-import`, `cartographer-kb-conflict-resolve`, `cartographer-kb-correct`, `cartographer-kb-doctor`, `cartographer-kb-ingest`, `cartographer-kb-ingest-plan`, `cartographer-kb-source-author`, `cartographer-feedback`, `cartographer-plugins` and `cartographer-cli`. `cartographer-feedback` (1.1, D1925) drafts a bug or idea report on request and files nothing, or after a one-line offer at the moments the managed block names (a tool fails unexpectedly, behaviour contradicts the docs, a limit was worked around, the user complains), once per problem and per session; with a shell it pipes the draft to `cartographer feedback` (a single-quoted heredoc whose first line is `# <title>`, never the body or the title on the command line), which removes every real name, and exit 3 (the operator switched feedback off) stops it; the model pass and the user's approval stay last, and without a shell it replaces the names by hand and builds a prefilled GitHub URL (title-only with the body to paste above 6000 characters). It needs no GitHub CLI, token or network. It files nothing and holds no credentials. `cartographer-plugins` teaches an agent the plugin flow (install, show the preview, **stop** for the user to approve, update, author): it never passes the consent flags on its own, a test pins that, and like the other command-driven skills it is not served as a `kb_guide` procedure. `cartographer-cli` teaches an agent with a shell and no MCP to use the KB through `cartographer call`, and to run an approved skill script that needs a secret through `cartographer run` (§`cartographer run` below); it is projected client-side only to a provider that reaches Cartographer that way (none built in, `sync.md`). The server's `feedback.destination` setting (`github`, `off` or an internal-tracker URL template, `deployment.md`) decides whether the served instructions name when to offer it and where the report goes. `cartographer-docs` (D2053) sends every question about how Cartographer works to `cartographer docs`, the documentation of the installed version, queried with content words and cited by concept id; the managed block carries one line routing such questions to it. `cartographer-ops` (2.0) keeps the mental model, the first-time setup, the diagnosis playbook (with the agent rules for a failed push), Upgrade, Update notices and Never do, and points to the docs for commands, keys and errors; it has no `references/`. Like `cartographer-ops`, `cartographer-docs` runs a command and is not served as a `kb_guide` procedure. `cartographer-kb-doctor` (D290) aligns a
drifted KB in budgeted sessions; it ships one read-only POSIX shell script under `scripts/`
(`section_freq.sh`) that answers an aggregate question from a local clone, guarded by
`internal/skillbundle/scripts_test.go`. `cartographer-kb-ingest` (D279) ingests **one** primary
source (document, transcript, thread, ticket, incident timeline, email, web page, dataset) into
existing pages through the source ledger of D278: register, distil, patch rather than create,
cite via `provenance`, open a `Contradiction` instead of overwriting, record gaps (a checkbox on the owning page when a strict map lacks `Contradiction`), verify with
`gate_check`; it writes first and reports after, asking only for an explicit preview (D1318). Per-kind advice is in its `references/source-kinds.md`; its `references/source-authority.md` puts trust on the Source (an `authority` field whose levels the KB declares in order as `field_values.Source.authority` of the ledger journal), never on the pages, and names the favoured side in a `Contradiction` without overwriting the claim. Its **unit mode** (a section before the Procedure, capped at 30 lines by a test) executes one `IngestUnit` of a campaign never asking for approval, claiming it by `concept_patch` with `if_match` (D1256). `cartographer-kb-ingest-plan` (D1256) plans such a campaign for a large model: it collects every source, designs Maps and subject ownership, writes the `IngestPlan` and one `IngestUnit` per unit, waits for the operator's approval, drives a pool of subagents over the `work_list` queue (a claim is a compare-and-swap on `if_match`; a passed `review_after` lease makes an `in-progress` unit claimable again), and has every done unit checked by an independent reviewer subagent that writes nothing and returns `pass` or `fail` with typed defects (`references/unit-review.md`); a failed unit goes back to `open` with the defects in its body, a unit sharing a target with a later one is reviewed before that one is dispatched, and the coordinator re-checks 10% of the verdicts (at least 3). A script stored with a plan is never run without the operator's per-run approval. `cartographer-kb-source-author` (D1373) takes a new live source from nothing to a registered, tested Source: it finds the way in (built-in recipe, exec lister or connector), requires a read-only identity, writes the lister, its instructions file and the Surveyor config snippet into the operator's repository, runs `cartographer surveyor source test`, registers the Source with one `source_register` call, hands it to the planner and hands over the deploy change. It ships references and no script, handles variable names and never a credential value, and never stores or runs a script from a KB. `cartographer-kb-answer` answers a question from the KB and writes nothing: content-word `search`, `graph_context` for answers that span pages, procedures read whole, at most 8 reads in its own context, a check of `superseded_by`, `valid_to`, `review_after` and open disputes (`work_list` with `where: ["involves=<id>"]`), a concept ID after every claim and "not in the KB" for the rest; past the budget it hands the reading to one read-only subagent whose brief is its `references/kb-reader.md`, the body a KB can also install as its own reader agent (the bundle ships skills only, so no agent comes with it). `cartographer-kb-correct` handles a reported error: it classifies where the error was born (`kb-error`, `source-error`, `source-outdated`, `unsourced`, `undecided`) from the page's `provenance` and `concept_history`, measures its reach (`concept_list` with `where: ["provenance=<Source ID>"]` for the Source at fault, a `search` for the claim, the backlinks), shows the operator the reach before touching any page beyond the one named, records the person's correction as a `Source` with `source_kind: correction`, fixes the pages in one batch (a wrong Source gets an `## Errata` section, never a rewrite) and proposes, never writes unapproved, the lesson that stops the error returning. Both use MCP tools only and are not served by `kb_guide` yet. `cartographer-kb-create` routes the design of a new KB to its `references/ontology.md`: a "where to start" path, Maps cut by subject, few page types bound to templates by type, one owning page per subject, `depends_on` for "needs" and never for "sits under" (belonging is declared by the parent; the organizational and the personal hierarchy are kept apart), and a convergence check that `cartographer-kb-ingest-plan` also runs at each batch of done units.

`cartographer-kb-ingest`, `cartographer-kb-conflict-resolve` and `cartographer-kb-import` are also **served as procedures by `kb_guide`** (D1100), for clients that have no filesystem to provision into; the others (`answer`, `correct`, `create`, `doctor`, `ingest-plan`, `source-author`, `ops` and `feedback`) are not (they run commands, scripts or subagents, configure the host, or, for feedback, target provisioned clients and build a URL). The served bodies are the bundled files as they are, behind a fixed preface and a note for `ingest` and `import`. A new bundled skill is classified (served or not) by `TestProcedures_EveryBundledSkillIsClassified`.

**Naming rules** (D191). One validator answers for both channels — a write over
`artifact_write` and a skill that arrived through git are held to the same rules,
because a skill only one of them accepts breaks the other later:

| Rule | Severity |
|---|---|
| the frontmatter can be read at all | error |
| the frontmatter is **valid YAML by the strict rules a client applies** (D212) | error |
| `name` is required | error |
| `name` matches `[a-z0-9]` segments joined by single `-` — no uppercase, no `_`, no leading/trailing `-`, no `--` | error |
| `name` is at most 64 characters | error |
| `name` equals the directory name | error |
| `description` is required | error |
| `description` is at most 1024 characters | warning |
| body is at most 500 lines | warning |

The rule set is the **intersection of what the supported clients accept**, not
the most permissive union: a skill Cartographer accepts and a client silently
ignores is a no-op in the agent's catalogue, and that failure is invisible from
here. The name/directory equality is the one with teeth — the manifest registers
the artifact under the frontmatter name but hashes and reads the directory, so a
mismatch sends the read to a path that does not exist.

**Mind `": "` in a `description`** (D212). An unquoted value containing a colon
followed by a space is a YAML syntax error, and what a client does with one is
drop the skill and list the others — no message, nothing in a log. Cartographer's
own frontmatter reader is lenient by design (D8) and reads such a value exactly as
the author intended, which is why the file looks fine from here, so the validator
re-reads the block with a strict parser and refuses it. Quote the value, or use an
em dash:

```yaml
description: "Sibling of the cartographer-propose-plan skill: it writes the issues"
description: Sibling of the cartographer-propose-plan skill — it writes the issues
```

An error excludes that skill from the manifest and nothing else: the KB's other
artifacts still sync, and the reason is reported with the KB, the skill and the
rule named. Warnings never exclude anything.

### Names that never collide across KBs

A client receives the artifacts of every KB bound to it, and two KBs that ship the same
`kind` + `name` (a skill, an agent, a hook or an MCP descriptor) into one projection are a
**collision**: `sync` refuses the whole run, for every provider of the machine, before it writes
anything, and names the kind, the name and the KBs (D171, [synchronization](sync.md) §Implementation
choices). Identical content collides too: two KBs that each ship `mcp/drawio.json` stop the sync as
surely as two different `review-mr` skills. The bundle never collides: a KB artifact named like a
bundled one replaces it silently, so a KB never names its own `cartographer-…`.

The way out is a name owned by the KB:

- **Set `artifact_prefix` in the KB's `settings.yaml`** before its first skill or agent (`data-plane.md`
  §The KB's own settings) and name each one `<prefix>-<name>`: the KB `kb-a` with `artifact_prefix: kba`
  ships `kba-review-mr`. The `artifact_unprefixed` lint check reports one that lacks it, and a write
  that adds one is refused. The prefix is a slug followed by a single hyphen: a `--` separator
  (`kba--review-mr`) breaks the naming rule above and the skill is excluded.
- **Prefix the MCP descriptors and hooks by hand.** `artifact_prefix` checks only skills and agents;
  MCP descriptors (`mcp/<slug>.json`) and hooks are compared by name all the same, and a shared server such as a
  GitLab or a diagram tool is the one two teams are likely to declare twice.
- **Ship a shared descriptor from one KB.** When several KBs need the same MCP server, one KB (a team or
  platform KB the others declare in `depends_on`, [KB relations](kb-relations.md)) ships it and the
  others do not; a client bound to them receives it once.
- **A personal KB bound everywhere** collides with every team KB that ships what it ships: prefix it
  like any other.

When a collision already blocks a machine, `cartographer doctor` (`kb-collisions`) names it per
provider, and `cartographer client bind` warns before a new binding creates one. Until the KBs are
renamed, `knowledge_bases.<kb>.artifacts: false` on the client takes one KB's artifacts out of the
merge while it stays connected ([configurator](configurator.md) §`.cartographer.yaml`). A collision
with a KB that came by lineage names the command that opts out of it.

Skills may include executable `scripts/` files and binary `assets/`; provisioning
preserves each source file's executable bit and transports auxiliary files as raw bytes.

**`run_env`: the environment a skill script needs.** A skill declares it in the `SKILL.md`
frontmatter as a block list of `NAME=value` strings (a list, not a nested map, like `requires`).
A value that holds `${` is a template: it may hold `${secret:<concept>#NAME}` and `${VAR}`
exactly as an MCP descriptor's `env` value does; a value without it is a literal constant (it may
set `PATH`), checked as `env_literal` is, so a literal that looks like a secret is refused. YAML
needs a value that holds a brace quoted:

```yaml
run_env:
  - "API_TOKEN=${secret:kb-a-service/api#TOKEN}"
  - "REPORT_DIR=${HOME}/reports"
  - "PERSONAL=${keychain:my-service/me}"
  - "MODE=fast"
```

At most 32 entries; a name is a portable variable name, listed once; `BASH_ENV`, `ENV`, `LD_*`,
`DYLD_*` and the client's token variable are refused (they load code into the script before it
runs). `artifact_write` and lint (`requires_invalid`) refuse a bad list and the error names the variable, never its
value. `run_env` is in the frontmatter, which every approval hash covers: changing it asks
again. A skill whose `run_env` cites a `${secret:}` reference is approved like an MCP
descriptor: the approval asks the server where each reference points (no value), prints
`secret_target:` lines and binds them (D2491), and `approve --pending` leaves it to a per-item
approval. A value may also hold `${keychain:<service>/<account>}` (see Personal secret below): the
approval hash binds the service and the account, so no target is asked of the server, and a skill
that cites one is approved per item too.

Client provisioning materializes KB skills into each provider's native
directory. See [synchronization](sync.md) for the manifest, trust and pruning
rules.

Authoring a KB's artifacts — the accepted `artifact_write` paths, the minimum
shape of each kind, the `if_match` protocol, and the manifest → trust →
projection → materialization chain — is written out in the bundled `cartographer-kb-create`
skill's `references/artifacts.md` (D196).

A materialized `SKILL.md` carries a provenance block naming the KB it came
from, its path there, and its content hash ([D138](decisions/D138-provenance-stamp-on-materialized-skills-and-agents-and.md)).
Editing that copy is **not** a supported channel: the next sync replaces it. The supported
channels are `artifact_write` on the owning KB (or a git push to the KB repo) — the block
states which, with the exact path.

Skills and hooks can execute with the agent's privileges. Two distinct things
decide whether one is materialized, and they are not the same:

- **Signature.** Artifacts from a KB with a configured signing key carry an
  Ed25519 signature, verified client-side against the pinned public key
  (`VerifiedManifest`, local key pins) — see [sync](sync.md) for the trust chain.
  Cartographer does **not** verify signed git commits or Sigstore attestations;
  the signature covers the artifact's identity and content hash.
- **Trust policy and approval**, which the `signed` manifest field feeds into (D906,
  D1141): bundled artifacts are trusted by construction. The client has no trust
  setting: a KB artifact is installed after the pull's own checks, an unsigned one is
  reported as `trusted` rather than `verified`, and a KB pinned with `knowledge_bases.<kb>.signing_keys`
  accepts only signed artifacts. The exceptions run on the machine and wait for a local
  approval bound to their content hash (`cartographer approve`), signed or not (a
  signature proves the origin, not consent): an MCP descriptor, a KB hook, any KB
  artifact shipping an executable file, a skill or agent declaring hooks or MCP
  servers in its frontmatter, a skill whose `SKILL.md` holds commands the client runs,
  and an agent whose `permissionMode` is not `default`, `manual`, `plan` or `dontAsk`;
  a content change needs a new approval. The frontmatter is
  parsed as YAML and its keys compared after decoding (quoting, flow mappings, anchors
  and merge keys included); frontmatter that does not parse or does not close also asks
  for approval. See [configurator](configurator.md) §Approval of MCP descriptors, hooks
  and executable files.

Keep executable content reviewable, pin external dependencies inside the skill
where appropriate and never store plaintext credentials in skill files.

## Service concepts

Service descriptors are regular concepts under `services/` with
`type: Service`. **`Service` is a reserved type**, and `service_list`/`service_get`
match it **case-insensitively** (D158): a KB whose type vocabulary is lowercase —
a likely outcome of an import, or of a non-English domain vocabulary — would
get zero services and unusable secret resolution with no error anywhere. A
near-miss such as `services` is still not a service. Lint reports
`secrets_on_non_service` (D313: the finding says to move the refs to a Service concept; a dossier is still read by `secret_resolve` on its ID) when a concept declares `secrets_source` or
`secret_refs` under any other type, so the mistake surfaces from the KB instead
of from a source read.

`services/` is a namespace at the KB root, a sibling of `data/`, not a map: the
map/journal name `services` is reserved and `map_create` refuses it (D269). The
reservation is about the folder name only; it neither affects the
case-insensitive `Service` type match above nor names such as
`application-services`. Concepts move in and out of `services/` with
`concept_move` like between any two maps.

Frontmatter supports Cartographer's scalar/list subset, so a
descriptor intended for `service_get` should stay flat:

```yaml
---
type: Service
title: Keycloak
kind: idp
base_url: https://keycloak.example.internal
secrets_source: secrets/keycloak.sops.yaml
---
```

The body can document endpoints, authentication flow and links to the skills
that operate the service. Cartographer does not validate a richer Service
schema beyond the normal concept and strict-map type rules.

`service_list` inventories Service concepts. `service_get` returns one
descriptor; with `resolve_secrets: true` it resolves declared `secret_refs`.
Any concept may own secret references and `secret_resolve` exposes them for
task- and dossier-scoped credentials. **Both tools redact by default** (D158,
D261): the output is the sorted key names with `<redacted>` values, which is
what verifying that resolution works actually needs. `reveal: true` returns the
values, and is recorded in the audit trail (with `service_get`'s
`resolve_secrets`) — printing a credential is a decision, and the transcript
(and any log that captures it) keeps it. On `service_get`, `reveal` without
`resolve_secrets` is ignored. `secret_resolve`'s `names` restricts the resolution to the named references (a
broken reference nobody asked for is not touched; a name the concept does not
declare is `unknown name; the concept declares: A, B`, listing only the names the concept itself declares) and composes with redaction, so a caller can confirm *which* of several keys
resolve without printing any of them. The key names themselves, and every
value, never enter the audit trail.

A secret error never repeats what the caller typed (a name, a `path`, a `key`, a `concept_id`, a `secret_refs` or hook entry): it names the argument, its position and the expected form, and `unknown name` lists only the names the concept declares; `secret_set` answers `created`/`updated` without the path and its audit records only the validated path. Errors of the secrets tools carry no server path and no raw sops output: a failed
decryption reads `age key missing or invalid for <kb>` (followed by the step, `could not decrypt <file>`), a broken reference
`reference X: secrets/missing.sops.yaml not found`, a failed `sops set` `secret_set: sops set failed on <arg>`
(the path the caller typed is masked as `<arg>`; when sops rejects the arguments, `secret_set: the sops binary failed on <arg>: it does not accept the arguments Cartographer passes (sops 3.11.0 or later is required)`, the same answer decryption gives with its own file); the full detail goes to the server log.
`concept_write` refuses a `secret_refs` entry whose file or key does not exist
(`secret_ref_broken`, [lint](lint.md)).

### Secrets for an MCP server

An `mcp/<slug>.json` descriptor puts a secret in `env` or `headers` as `${secret:<concept-id>#NAME}`, `NAME` being a
`secret_refs` name of that concept. `sync` does not resolve it: it writes `cartographer mcp exec <kb>/<slug>` into the
client's MCP config (no secret on disk), and the launcher resolves it at every start with `secret_resolve`, which needs
`rw` and is audited as a reveal. The descriptor needs the usual local approval (`cartographer approve mcp`); a changed
one does not run, except that a `requires` edit (a cosmetic label) does not ask again, while a `url`, `command`, `env`,
`headers` or secret-reference edit does. The approval also binds where each `${secret:}` reference points: `cartographer approve mcp` prints
`secret_target: <concept>#NAME -> <target>` (a `secrets/<file>.sops.yaml#/<pointer>`, a `hook:<plugin>/<name>#<key>` or,
for the legacy `secrets_source`, its file and key; targets only, never a value) and records a hash of them. The launcher
reads each name's target and value in the same `secret_resolve` call (`targets: true`) and refuses with `secret
references changed; approve again` when the targets differ from the approved ones. Rotating a value with `secret_set`
keeps the targets and needs no new approval. An approval recorded before the binding existed has none, so a descriptor
that cites secrets needs one new `cartographer approve mcp`. `env_literal` holds constants that are not secrets. A `${secret:...}` is the launcher's, so `mcp probe` and `doctor` never list it as an unresolved variable; the probe resolves it like a start does and scrubs every resolved value, each piece alone, from the errors it prints. See `sync.md` §MCP servers.

#### Personal secret: `${keychain:<service>/<account>}`

A descriptor has three reference forms in `env` and `headers` values: `${VAR}` (the environment of the client), `${secret:<concept-id>#NAME}` (a KB secret, through the server) and `${keychain:<service>/<account>}` (the OS keychain of the machine that starts the server: a personal secret that never enters the KB or the server). `<service>` and `<account>` each match `^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$` (never a leading `-`: a reader takes them as arguments) with exactly one `/` between them. The form is refused in `url`, `args`, `command` and `env_literal`, and a malformed one is an error that names the field, never the reference.

Like a `${secret:...}`, a keychain reference makes the descriptor launcher-only: `sync` writes `cartographer mcp exec <kb>/<slug>` and the reference never reaches a client file. `cartographer approve mcp` prints a `keychain: <service>/<account>, ...` line and `launcher: yes`. The reference is literal text of the descriptor, so the approval's content hash binds the service and the account (editing either asks again) and nothing else is bound: approving a keychain-only descriptor makes no server call, unlike a `${secret:}`, whose target lives in a concept the server holds. A client older than this form skips a descriptor whose value is only the reference, and writes a mixed value such as `${HOME}/${keychain:a/b}` with the reference as literal text.

The launcher reads the value on this machine only, at each start, with the system tool by absolute path: `/usr/bin/security` on macOS, `secret-tool` on Linux (found in `/usr/bin`, `/usr/local/bin` or `/bin` only, never through `PATH`). Windows is not supported yet (no built-in tool prints a stored credential): a Windows launch fails with a message that says so, and the approval is not refused. Nothing writes the keychain; store the item once yourself, `security add-generic-password -s <service> -a <account> -w` on macOS or `secret-tool store --label=<label> service <service> account <account>` on Linux (which needs an unlocked keyring on a D-Bus session). The reader runs with a minimal environment and never the Cartographer token; its stderr is never echoed and a failure is a fixed sentence naming `service/account`. Limits: any process of the same user can read the item, the agent's shell included, so the reference keeps the value out of the KB, the server and the client files, not from a local agent; a value `security` prints as hex (non-ASCII or control bytes) reaches the server as hex. Why: [D2771](decisions/D2771-personal-secret.md).

### `cartographer run`: keeping secret values out of the transcript, not a sandbox

**Threat model.** An agent that can run shell commands should be able to use a credential without the
credential entering its transcript, its logs or the model provider's context. `cartographer run`
keeps a secret value out of that text: the value is resolved on this machine, handed to a script the
user approved and masked in whatever the script prints. It is **not a sandbox**: the script is the
user's own approved code and can do anything the user can, including writing the value to a file or
sending it over the network, and a process of the same user can read the keychain or the child's
environment. What it defends is the transcript, against an agent that never sees the value, not a
script that exfiltrates it.

**How an agent uses it.** Every caller with secrets authority is told so, on any connection: the guide's secrets line and the `secret_resolve` description name `cartographer run` as conditional on the client being installed, `reveal: true` as the last resort (D100007). The agent lists what a KB declares with the `secret_list` tool (names and
targets, never values), picks the skill that cites them and calls `cartographer run <kb>/<skill>/<script>
[args...]` from its shell (`docs/configurator.md` §`cartographer run`). The skill declares the
variables in `run_env` (above); the secrets named there are read at each start, never cached, and the
approval binds where each reference points (D2491): the targets are checked before any value is read,
and again on the read that reveals it, and a value fetched for a target that moved is discarded
unprinted.

**What is authorized.** The declared command is a file of a skill with the execute bit, so it is
gated like any executable file a KB ships (D1141). The authorization is judged on the bytes that run:
the client writes the skill into a private directory, hashes those files and asks the stored approval
about that hash, so a manifest that carries the approved hash but other bytes is refused. Arguments
and standard input are the caller's and are **not** approved: a script that passes its arguments to a
shell or an interpreter lets the caller run what it likes with the approved secrets, so an approved
script must treat them as untrusted input.

**Masking.** Standard output and standard error each go through a writer that replaces every
occurrence of a resolved value with `<redacted>`, whatever the sizes of the writes that carry it,
including a value delivered a byte at a time. A value is masked whole, and also without its trailing
`\r` and `\n` (so `echo "$TOKEN"` is caught); each line of a multi-line value of 8 bytes or more is
masked on its own too. The writer emits at once everything that cannot be the start of a value and
holds back only a tail that is a proper prefix of one; the held tail is passed through the replacement
when the stream ends normally and dropped when the script is killed or `run` is signalled, and it is
never flushed by a timer, since a timed flush would print a prefix of a secret. The limits are
exact-value ones: a transformed value (base64, URL-encoded, a substring, a hash, a character per
line), a value split between standard output and standard error, a value written to a file or sent over
the network and one printed by a process that outlives `run` are not caught. A resolved value shorter
than 6 bytes refuses the run: masking it would hit ordinary text, and the substitution would tell a
reader what it is.

**Identity.** `HOME`, `USER` and `LOGNAME` of the script come from the user database of the account `run`
runs as, never from the caller's environment: the caller is the agent, and a `HOME` it chose would let an
approved tool (curl, git, npm) read a `.curlrc`, a `.gitconfig` credential helper or a `.netrc` the agent wrote
and print the secret into a file the mask never sees. When the account cannot be looked up, the run is refused
with status 125; the caller's `HOME` is not a fallback. `LANG`, `LC_*`, `TERM`, `TZ` and `TMPDIR` are still the
caller's. The private directory the script starts in is under that same account home, not the caller's `$HOME`. A `${HOME}` inside a `run_env` template still expands from the caller's environment: the user approved that template.

**Process.** The script has no controlling terminal and runs in its own session; a signal to `run` goes
to the script's process group and the exit status is 128 plus the signal. A background process that
inherited the output pipes does not hold `run` open: the pipes are cut two seconds after the script
exits. The allow-listed environment, the exit codes (`125` a refusal, `126`, `127`, `128+n`) and the
refusal of Windows are in `docs/configurator.md` §`cartographer run`.

### What `rw` means for secrets

A principal with `rw` scope on a KB has authority over **every** secret that
KB's age key can decrypt, not only the ones its concepts already reference: it
can `concept_write` a concept whose `secret_refs` point at any
`secrets/*.sops.yaml#/pointer`, then `secret_resolve` it with `reveal: true`.
`secret_refs` bound what a resolution *returns* (least exposure); they are not
access control over *who may read*. There is no separate secrets scope (D261),
but a role rule can withhold the authority: `secrets: none` on a `rw` rule
(D1894) denies `secret_resolve`, `secret_set`, `service_get` with
`resolve_secrets` and any concept write whose arguments name `secret_refs` or
`secrets_source`, with `secrets_restricted`, and hides the KB's secret files in
the Atlas. Reading the names of a concept's `secret_refs` through `concept_read`
stays allowed (names and pointers, never a value). Without the key, a `human` token with
a whole-KB `rw` rule is authority over every secret the KB's age key can decrypt, while for a `kind: client` token the
omitted key means `none`: it holds that authority only on a rule that says `secrets: allow`
(`transport-auth.md` §Token kinds and expiry). A token that
writes the KB only through rules scoped to maps, journals or types holds no authority over its secrets either: it
cannot write `secret_refs` or `secrets_source` (`secrets_restricted`), since where a name points decides which stored
secret a launcher resolves.

## SOPS files

Encrypted values can be committed under `secrets/*.sops.yaml`. Cartographer
invokes the `sops` CLI from the KB root and flattens decrypted YAML scalar
leaves using RFC 6901 JSON Pointers, for example
`/work_client/DEV/client_secret` and `/admin/0/client_secret`. `~` and `/`
in mapping keys are escaped as `~0` and `~1`; null is an empty string.

The age key is the KB's file in the server's credentials directory (D905,
[deployment](deployment.md) §Credentials directory): `<kb>.age`, else
`default.age`. It is passed to the child process as `SOPS_AGE_KEY_FILE` and must never be
stored in the KB.

That key file is the **only** identity `sops` can use. Every `sops` child runs
in a hermetic environment (D260): it inherits only `PATH`, `TMPDIR`, `TMP`,
`TEMP`, `SYSTEMROOT`, `LANG` and `LC_ALL` from the server, gets a fresh empty
`HOME` and `XDG_CONFIG_HOME` (on Windows also `USERPROFILE` and `APPDATA`),
removed after the call, plus `SOPS_AGE_KEY_FILE`. An ambient `SOPS_AGE_KEY` or
`SOPS_AGE_KEY_CMD`, the default `sops/age/keys.txt`, SSH keys under `~/.ssh` and
cloud KMS / Vault credentials (`AWS_*`, `GOOGLE_*`, `AZURE_*`, `VAULT_*`) are
ignored, and the cloud instance-metadata endpoints are switched off for the child
(`AWS_EC2_METADATA_DISABLED`, `GCE_METADATA_HOST`, `AZURE_POD_IDENTITY_AUTHORITY_HOST`).
Only `.yaml`, `.yml` and `.json` files are read (sops picks its store from the extension, so a dotenv or ini file could carry master keys the check does not see): any other extension is refused. Before sops runs, `Decrypt` and `secret_set` read the clear `sops:` block of the
file and refuse one that lists any master key other than age (kms, gcp_kms,
azure_kv, hc_vault, pgp, or a key type unknown to Cartographer; empty entries
are fine): a committed file cannot be opened with the host's own cloud identity,
and a KB that deliberately mixes age and cloud keys must keep an age-only copy. The bytes checked are the ones decrypted (they reach sops on stdin).
Without an age key for the KB in the credentials directory nothing
decrypts, and a KB cannot be opened with another KB's own key or the
operator's personal one. Only
`sops` stdout is parsed as the decrypted document; stderr surfaces only in the
error of a failed decrypt.

### Finding what a KB declares

`secret_list` answers "which concepts declare secrets, under which names, pointing where" without reading each page: for every concept with `secret_refs` its names and targets, for one with the legacy `secrets_source` its file, each with `authority` (the caller may resolve and write them) and, for a caller with authority only, `decryptable` (the server's age key is among the recipients the file records in clear; it tells the state of a file, and it never runs `sops` and never opens a value). A declaration that does not parse is listed `invalid`, with no names; for a caller with authority that includes a hook reference whose resolver is not configured, while a caller without authority reads a configured and an unconfigured hook alike (it must not learn which resolvers the server has). It shows a caller what `concept_read` shows that same caller, so a `secrets: none` caller may call it and reads `authority: false` and no `decryptable`; a caller scoped to maps, journals or types is refused (`needs_whole_kb`), as a partial list would mislead. `secret_list` with `used_by` answers the reverse question, which concepts cite a file, a pointer or a hook key, from the pages alone (it never opens a file under `secrets/`, so an absent file and an uncited one answer alike). `secret_resolve` then resolves the names it found.

`service_get(resolve_secrets=true)` requires:

- `sops` in `PATH`;
- a configured key that can decrypt the file;
- `rw` scope for HTTP access.

Use `secret_refs` for least privilege: each list item is
`NAME=secrets/file.sops.yaml#/json-pointer`. Resolution returns only the
declared `NAME` values. Existing descriptors without `secret_refs` retain the
legacy `secrets_source` whole-file behavior. `secrets_source` is a list of
`secrets/*.sops.yaml` files (a plain string is read as a one-element list):
every listed file is resolved in order, and a key present in two of them is an
error naming both files (#1323).

### Secrets held by a resolver hook

A `secret_refs` item may name a secret an external vault holds instead of a sops file:
`NAME=hook:<plugin>/<name>#<key>`, where `<plugin>/<name>` is a `secret_resolver` hook in the
server config ([deployment](deployment.md) §Configuration: flags, env, YAML, the `hooks:` paragraph) and `<key>` is the vault's own reference,
opaque to Cartographer (printable, at most 512 bytes). Both forms can be mixed in one concept, a
`NAME` is declared once across them, and a hook that the server does not configure as a resolver
makes the reference broken (`reference NAME: secret resolver "<hook>" is not configured on this
server`). Lint does not check a hook reference: it names no file of the KB.

`secret_resolve` and `service_get` with `resolve_secrets` ask the hook at the point of use, one
call per reference, outside the KB lock; a concept whose wanted names are all hook references needs
no age key and no `sops`. The hook is sent `kb`, `concept_id`, `name`, `key` and `principal` (`id`,
`kind`, `via`, `groups`), never the age key nor another value, and answers
`{"version": 1, "value": "..."}`, optionally with `ttl_seconds`. Without `ttl_seconds` nothing is
cached; with it the value is kept in memory for at most that, 300 s and the hook's `cache_ttl`, keyed
by everything the hook is sent (hook, KB, concept, name, key and the whole `principal`), at most 256
entries, never persisted nor logged: a cached value is reused only for the same caller asking the
same reference from the same concept, and any other caller or concept asks the hook again. A failure
(down, timeout, a wrong version, no `value`) is `secret_refs NAME: resolver unavailable`, a `deny`
answer `secret_refs NAME: refused by the resolver` (the hook's `reason` is neither returned, audited nor logged: the log keeps only that the resolver refused): a resolver is `fail_closed`, there is
nothing to open to. Everything before stays the core's: the `rw` scope, `secrets: none` (D1894,
refused before any hook is asked), redaction unless `reveal: true` and its audit; the completion
event records the resolver hooks asked (`secret_resolver`), never the key nor the value.

### Post-quantum age keys

`age-keygen` 1.4 and later makes a post-quantum identity by default, whose recipient starts with
`age1pq1`; `cartographer kb secrets init` accepts it like a classic `age1…` one. The `sops` the
server runs must support age post-quantum recipients (sops 3.13.3 or later is known
to work, see below); a team on an older `sops` generates a classic key with `age-keygen -pq=false -o <file>`.

### Minimum sops version

The server needs **sops 3.11.0 or later**. It was established from the command lines the code runs
(`internal/sops`): `sops decrypt` and `sops encrypt` fed on stdin with `--filename-override`, which
sops supports from 3.10.0 ("Allow to encrypt and decrypt from stdin", its 3.10.0 release notes), and
`sops set --value-stdin`, added in 3.11.0 (its release notes); the newer of the two is the floor.
Nightly tests pin 3.13.3. A sops before 3.10 answers `Error: no file specified` (seen with 3.9.4): the
tool then says the sops binary failed and names the minimum, not the age key. Post-quantum age
recipients need a newer sops still (above).

### The operator/Cartographer boundary

The encryption flow is split, and the split is where onboarding actually fails
(D196). Cartographer does **not** bootstrap encryption: it operates what an
operator has already set up.

| Step | Performed by |
|---|---|
| Generate the age key | operator (`age-keygen`) |
| Write the root `.sops.yaml` creation rules | operator, with `cartographer kb secrets init` (the admin-only `secrets_init` tool writes it) or by hand |
| Create the **first** encrypted file and choose its recipients | operator (`sops` CLI) |
| Rotate or add a pointer in an encrypted file, or create one under a creation rule | Cartographer (`secret_set`, D1191) |
| Declare which values a concept uses | Cartographer (`concept_write`, `secret_refs`) |
| Resolve declared values | Cartographer (`secret_resolve`, `service_get`) |

`secret_set(path, key, value)` rotates or adds a pointer in an existing
encrypted `secrets/*.sops.yaml` file. It uses `sops set --value-stdin`, checks
that the result remains encrypted, and commits through the normal KB write
flow. It **refuses** any path that is not a local `secrets/*.sops.yaml`. A file
that does not yet exist is **created** when the KB's root `.sops.yaml` has a
creation rule matching the path and the server's age key is one of the rule's
recipients (D1191): the recipients are the rule's, sops applies them, the caller
chooses none, and the new file starts as mappings (a list is the operator's).
Cartographer names the root `.sops.yaml` to sops (a nested one is ignored) and refuses a
matching rule that names any recipient other than age, `merge` groups included (an allow-list of rule keys). With no `.sops.yaml`, no
matching rule or a key that is not a recipient it refuses: bootstrapping encryption stays an operator action. `secret_set`,
`secret_resolve` and `service_get` are in the agent `tools/list`; the first two
need `rw` scope.

The operator-side half is written out step by step in the bundled `cartographer-kb-create`
skill's `references/secrets.md`, which is where an agent is sent when it has to
perform it.

## A pseudonymised KB

A KB can keep its pages free of real identifiers: they carry pseudonyms (`kb-a`, `customer-1`), and the real names sit in an encrypted SOPS file that the pages reference by `secret_refs`. The agent works on the pseudonyms. To learn which mappings exist it calls `secret_list` (names and targets, never a value), or `secret_list` with `used_by` to see which pages cite one. Only when it must act on the real system does it call `secret_resolve` for that one name (the value reaches the transcript only with `reveal: true`), and it never writes a real name into a page. Every resolution is in the audit, so the log shows who resolved which name and when.

A skill must not reach the real names by reading the server's own files: it runs on the user's machine, where the server's config and credentials directory are not and should not be. `kb_review` lists the observation `skill_reads_server_config` for a skill whose script or fenced code names `CARTOGRAPHER_CREDENTIALS_DIR`, `credentials_dir`, `CARTOGRAPHER_CONFIG`, `serve --config`, a file under the server's config or data directories, or reads an `.age` key (`lint.md` §Observations). Take the value through `secret_resolve` by name, or `${secret:...}` of an MCP descriptor; leave the item when the skill administers a local server on purpose.

## Operational guidance

- Define `.sops.yaml` rules from the repository root and test their
  `path_regex`.
- Use multiple recipients when loss of one key must not make recovery
  impossible.
- On offboarding, update recipients and rotate the real upstream credentials;
  encrypted historical values remain in git.
- Keep at least one tested offline recovery key.
- One key per KB: a leaked age identity opens every KB that shares it. The
  server start log says when it happens: a `note:` for KBs on `default.age`
  (allowed, D905) and a `warning:` for distinct `<kb>.age` files that hold the
  same identity; only KBs with sops files count, and nothing is refused. To
  give a KB its own key: `age-keygen -o <kb>.age` into the credentials
  directory, `cartographer kb secrets init <kb> --recipient <public key>
  --key-file <file> --force`, then `sops updatekeys` on each file under
  `secrets/`, then remove the old recipient. No command rotates a key. The
  absence of a warning is not isolation: two key files whose `.sops.yaml`
  rules name both recipients open each other's secrets.

SOPS is encrypted storage, not a dynamic secret manager: it does not issue
short-lived credentials or rotate services automatically.

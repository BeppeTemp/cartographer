---
name: cartographer-kb-import
description: Agent-guided procedure to import an existing non-OKF wiki or knowledge base (Obsidian vault, markdown folder, wiki export) into a Cartographer KB, incrementally and without big-bang LLM rewriting.
version: "1.5"
---
# KB Import — Skill

## Purpose

Guide an agent (with its operator) through importing an **external corpus that does not follow
Cartographer/OKF patterns** — an Obsidian vault, a plain docs folder, an exported wiki — into a
Cartographer KB. The core principle (D74, consistent with D28: no server-side ingest tool):

- **Mechanical work is free**: layout mapping, frontmatter synthesis and link rewriting go through
  the `cartographer import` CLI scaffold — zero LLM tokens, cost proportional to corpus size.
- **Semantic work is agentic and incremental**: archive mapping, dedup and content curation are
  done by the agent, in small batches across sessions, driven by the `imported_draft` lint
  finding. Never rewrite a whole wiki in one session.
- **Human checkpoint before any write**: the mapping plan is approved by the operator first.

## Steps

### 1. Recon the source (read-only)
Inventory the corpus without modifying it: file count and formats, directory structure, link
style (`[[wiki]]` vs `[text](path.md)`), presence/shape of existing frontmatter, obvious
non-content (assets, templates, daily notes, trash). Produce a short summary for the operator.

> **Secrets check.** Grep the source for credentials/PII (`password`, `token`, `BEGIN.*KEY`,
> etc.) **before** anything is written to a KB that will be pushed — git history is forever, so
> this check comes before any write and stays first. For each finding, decide explicitly between
> two outcomes and record the choice with the operator:
>
> 1. **Exclude** the file (or strip the value) from the import — the default for anything that is
>    not a credential the KB needs to resolve;
> 2. **Move the value into an encrypted file** and leave the concept referencing it via
>    `secret_refs`. The full procedure — age key, root `.sops.yaml` creation rules, the first
>    encrypted file, the `Service` concept — is the `cartographer-kb-create` skill's
>    `references/secrets.md`. Cartographer performs none of the operator-side steps.
>
> If the corpus carries a `.sops.yaml` or `*.sops.yaml` of its own, do **not** merge it blindly
> into the target KB's rules: the recipients must be reconciled deliberately, because a wrong
> merge silently produces files nobody on the team can decrypt.

### 2. Mapping plan — human checkpoint
The mapping plan fixes the Maps, boundaries and conventions every later curation session
inherits, and a structural mistake made here becomes long-lived knowledge debt. So **before
proposing it**, tell the operator once, in your own words, that this phase is worth the strongest
reasoning model they have access to (for example Claude Opus or Codex Sol), that a faster model is
fine for the batch curation in step 5, and ask whether to continue with the current one. It is
advice, not a gate: on "continue", continue. The models named are examples, not a ranking; if you
do not know which model you are running on, say it as written. Do not repeat it in curation
sessions.

Then propose, and get the operator's explicit approval on:
- target **Maps** (existing ones, or new via `map_create`: `entities/`, `topics/`,
  `notes/`, `incidents/`, or custom; each new one with a one-line `description` of what it is for)
  and the mapping *source directory → map[/expanded concept]*;
- what to **exclude** (assets, templates, generated files, empty stubs);
- whether the target is an existing KB or a new one (create it first with the `cartographer-kb-create` skill).

**No write happens before this checkpoint.**

### 3. Mechanical scaffold (CLI, no tokens)
On a machine with the `cartographer` binary and a **local clone** of the KB repo:

```
cartographer import --source <src-dir> --kb <kb-clone> \
  [--default-map <map>] [--map <srcdir>=<map>]... --dry-run
```

Review the printed plan with the operator, then re-run without `--dry-run`. Re-running an import is
safe: a concept already in the KB is left untouched (stderr names it, the summary counts it as
skipped, exit 0, D1589); pass `--overwrite` only to replace pages nobody has curated yet. The scaffold:
synthesizes minimal frontmatter (title from the first H1 or the filename), preserves existing
frontmatter adding only missing fields, marks every concept `status: imported`, maps relative
source directories to a map, rewrites relative markdown links best-effort
(`[[wiki-links]]` stay as-is — first-class since D72). Writes go through the KB write path
(OKF invariants enforced), no per-file commits: make **one import commit** and push.

*Fallback*: if `cartographer import` is not available or the source is not markdown, do the
scaffold agent-side with `concept_batch` (up to 50 operations per call), still marking each
concept `status: imported`. Unlike the CLI scaffold, these writes go through the write gate
(D907): a batch that introduces a finding a write can avoid (a broken link, an orphan, a missing
index entry, a home path, a `TODO` marker…) is refused whole. So batch together pages that link
to each other, set `index_entry: true` on every creating write, keep a link to a page a later
batch creates as plain text (step 5 restores it), and write placeholders for home paths from the
start — the rest of the procedure is unchanged.

An import larger than one `concept_batch` call is staged with `import_session` (`begin`, then
`add` in chunks of up to 50 operations; `status` shows what is staged, `abort` drops it): each chunk
is checked as it arrives, so a page and the page that links to it can arrive in different chunks.
Then `commit` with `dry_run: true` first (it judges the whole set once and returns a `plan_hash`),
and `commit` again with that `plan_hash`: one gate, one commit. A refusal keeps the session: `add` the corrected pages (an `add` of an id already staged replaces its operations) and `commit` again, no need to abort and restage.
A session holds a limited number of operations: when `import_session` answers that the session is full, `commit` what is staged and continue in a new session.

### 4. Verify the import
- `atlas_overview` — structure matches the approved plan;
- `lint` on the imported scope — expect a backlog of `imported_draft` warnings (that is the
  curation queue, not an error) plus, after a CLI scaffold, possible `broken_link`/`orphan`; fix
  only what is trivial;
- a couple of `search` spot-checks on known content.

### 5. Incremental curation (across sessions)
Per session, pick a **batch** (5–15) of `imported_draft` findings. For each concept:
1. read it (`concept_read`), improve frontmatter (summary, tags, `review_after` if factual);
2. fix links to real `[[id]]` targets; merge duplicates (`concept_move` batch does backlink
   rewrite; `supersede` for content replaced by a better page);
3. replace every home-anchored path (`~/…`, `/Users/<name>/…`, `/home/<name>/…` — what the
   `machine_path` lint flags) and every local clone path with a placeholder: `{{path:<key>}}` or
   `{{repo:<key>}}`. Reuse a key already declared in the KB's `paths.yaml` (`artifact_read`) when
   its `default` is a prefix of the path — the `machine_path` message names it — and otherwise
   declare the new key there, with a description and a `~/`-anchored default, in the same batch
   (D263). Never cite a key `paths.yaml` does not declare;
4. when the page meets KB standards, **remove `status: imported`** — that pops it off the queue.
   Shortcut: `concept_patch(id, frontmatter: {status: null}, if_match, ...)` unsets the key in
   place, without a full `concept_write` rewrite (D88).

Close each curation session with `log_append` (batch done, what remains). The marker makes the
backlog resumable by any future session — resist finishing it in one go.

### 6. Done
When `lint` reports no `imported_draft` in the imported scope, the import is complete: final
full `lint`, `log_append` with the closing summary.

An imported corpus usually needs **artifacts** of its own — the skills, subagents and hooks that
configure the agents reading it, which no import scaffold can synthesize. Once the curation queue is
drained, `references/artifacts.md` in the `cartographer-kb-create` skill is the procedure. For the operational
aftermath — connecting clients, syncing, diagnosing drift, upgrades — use the `cartographer-ops`
skill.

## Reference

- Tools: `atlas_overview`, `map_create`, `concept_expand`, `concept_read`, `concept_write`,
  `concept_patch`, `concept_batch`, `import_session`, `concept_move`, `concept_list`, `supersede`, `lint`, `search`,
  `log_append`; `artifact_read`/`artifact_write` for the KB's `paths.yaml`.
- CLI: `cartographer import` (see D74 WP2), `cartographer-kb-create` skill for a brand-new target KB,
  for authoring artifacts (`references/artifacts.md`) and for the SOPS flow
  (`references/secrets.md`); `cartographer-ops` for operations after the import.
- Rationale and scope: decisions D74 (import), D28 (why no server-side ingest), D72
  (wiki-links, `concept_move` batch), D907 (the write gate) — one file each under
  <https://github.com/BeppeTemp/cartographer/tree/main/docs/decisions> (`D<n>-*`).

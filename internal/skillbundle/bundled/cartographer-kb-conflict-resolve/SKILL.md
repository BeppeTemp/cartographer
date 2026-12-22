---
name: cartographer-kb-conflict-resolve
description: Guide an agent through resolving open git rebase conflicts on degraded KB concepts.
version: "1.5"
---
# KB Conflict Resolve — Skill

## Purpose

When a `git pull --rebase` conflicts with a remote commit, Cartographer registers the conflict
and marks the affected concepts as `status: degraded`. This skill walks the agent through
resolving each conflict so the KB returns to a fully operational state.

## When to run this skill

`git_conflict_resolve` settles a git conflict on a degraded concept. It is not `conflict_resolve` (not in `tools/list`),
which closes a `Contradiction` page and is a different tool.

Write operations fail with a message such as "git conflict detected and registered on N
concept(s)", or `conflicts_list` returns a non-empty list. (At operator level, `sync_check`
(not in `tools/list`) also reports `open_conflicts > 0`.)

## Procedure

### 1. List open conflicts

Call `conflicts_list` (no arguments). It returns a JSON array of conflict records, each with:

- `concept_id` — the ConceptID of the degraded concept (e.g. `shared/notes/c`)
- `local_sha` — the local HEAD SHA before the rebase was attempted
- `remote_sha` — the remote tip SHA after fetch
- `branch` — the branch name (e.g. `main`)
- `files` — all git paths involved in the same rebase conflict
- `detected_at` — ISO-8601 timestamp of detection
- `resolution_dropped` — present and `true` when a resolution you recorded was discarded
  because a version of the page changed since
- `deleted_in` — present, `local` or `remote`, when that side deleted the file and the
  other changed it

### 2. Read both versions

For each conflicting concept, call `concept_read` with its `concept_id` and `rev` set to the
record's `local_sha`, then to its `remote_sha`: each call answers the page as that side has
it. `not found at rev` means that side does not have the page under this id (it deleted or
renamed it). If the answer says the sha is not a side of an open conflict, the remote has
moved: call `conflicts_list` again and read the new sides; never take it for a deletion.
The rebase was aborted, and `concept_read` without `rev` reads the working copy,
which Cartographer marked `status: degraded`. Reading a side needs read access to the whole
KB.

### 3. Decide the reconciled content

Compare the content with your original intent:

- Merge any non-conflicting additions from both sides.
- Resolve factual discrepancies explicitly (do not silently discard either side).

### 4. Record a resolution for each concept

Call `git_conflict_resolve` once per record, with the record's `concept_id` and a `strategy`:

- `ours` keeps the local version, `theirs` the remote one — when one side wins whole. The
  strategy of the side named by `deleted_in` (`local`: `ours`; `remote`: `theirs`) deletes
  the page or file, and the answer that finalizes the merge says so. A call refused because a
  side never had the file (it was renamed on the other side) records nothing: use the other
  strategy, or `edit` for a page. A file added in a folder the other side renamed is kept by
  either strategy;
- `edit` takes the reconciled **complete file** (frontmatter included, without
  `status: degraded`) in `body` — when you merged the two.

A call records the decision and answers how many conflicts are still pending. If the answer
says the resolution recorded for a page was dropped because one of its versions changed, read
that page and the new remote version again and resolve it again: do not resubmit the old
`body`. When the last
one is resolved (if every conflict already shows a `resolution_strategy` and nothing is
merged, repeat one call with that strategy and no `body`: it keeps what was recorded),
Cartographer merges the recorded remote commit, commits, clears the registry
and removes the `degraded` markers. A git failure on the way (merge, write, commit) aborts the
merge and keeps the registry, so the same calls can be retried. The push that follows is
best-effort: if it fails, the resolution stays committed locally and the answer says so.

The last call syncs with the remote first, so its answer may instead name a page to read and
resolve again. An answer may say that a conflict is over, or that a resolution was not
applied: read each page named and change it with a normal write. It may say "not pushed yet",
with the reason when known: report it, since a protected branch is not cured by retrying.
When the answer that finalizes the merge says nothing about the push, the push went through.

### 5. Confirm

Call `conflicts_list` again: "No open conflicts." means none is left to resolve, not that
every resolution was applied; it names those a later sync settled and the resolutions it did
not apply, until a server restart. If a record is still listed (the resolution failed, or a
new conflict arrived), repeat from step 2.

> **Note**: `status: degraded` is a soft marker set by Cartographer to signal that the
> concept diverged from the remote. It is **not** a permanent status, and rewriting the
> concept with `concept_write` does not clear the conflict registry: only
> `git_conflict_resolve` does.

## Reserved files

`log.md`, `index.md`, `_map.md` and `_archive.md` are not concepts: Cartographer
reconciles their conflicts itself. If one appears in `conflicts_list` with
`kind: reserved` (its `concept_id` is the file path), resolve it with
`git_conflict_resolve`: `strategy: union` for a `log.md` or an `index.md` (keeps
both sides' entries), otherwise `theirs` (remote) or `ours` (local). Never run
git in the KB clone.

## Other files (skills, templates, assets, settings)

A conflict on any file that is neither a concept nor reserved (a skill's `SKILL.md`, a
template, an image of an expanded concept, `instructions.md`, `settings.yaml`,
`paths.yaml`) appears in `conflicts_list` with `kind: artifact`, its `concept_id` being the
file path. Resolve it with `git_conflict_resolve`: `strategy: theirs` (remote) or `ours`
(local), nothing else (no `edit`, no `union`). The remote side has no MCP read: ask the
operator which to keep. Once every conflict is resolved the last call finalizes the merge.

## Reference

- Tool: `conflicts_list` — list open conflicts (read-only)
- Tool: `concept_read(id, [rev])` — read the current content and content-hash, or one side of the conflict
- Tool: `git_conflict_resolve(concept_id, strategy, [body])` — record `ours`, `theirs`, `edit` (or `union`, reserved `log.md` or `index.md` only); the call that resolves the last conflict finalizes

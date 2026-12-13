---
topic: control-plane
---

# D2791 — A batch write can create a concept expanded, or expand an existing one

**Decision.** `WriteConceptBatch` takes an `Expand` flag on an operation, on a two-segment id, with the semantics of `ExpandConcept`. With a frontmatter it creates the concept expanded: the content is rebased as if the page were flat and written to `<id>/index.md`, and no flat file exists at any point. Without one it expands the existing flat concept: `<id>/index.md` gets the rebased content and the file mode of the flat file, `<id>.md` is removed, and `IfMatch` is compared with the flat file's hash when set. An id that is already expanded answers `already_expanded`, an absent one `okf.ErrNotFound`, and an op that also deletes is refused. A write under a parent the same batch expands gets no implicit `index.md` stub: the batch provides it, so the parent has one `index.md` whatever the order of the operations.

**Why.** An import that creates a parent page and grows it with children needed extra commits, because the only way to expand was `concept_expand`, a separate call under its own lock and commit. The link rebase (D295) and the CRLF handling moved into one function, `expandedContent`, that `ExpandConcept` and the batch both call, so the two cannot rebase differently.

**Consequences.** The rollback snapshot set holds `<id>/index.md` (absent before) and the flat file (present before): a failure after the expand puts the flat file back byte for byte and mode for mode and prunes the new directory.

**Alternatives rejected.**
- Expanding after the batch, through `ExpandConcept`: a second commit and a window where the page is flat while its children already name the directory.
- Writing the flat file and moving it inside the batch: a flat file the rollback and the reader could both see.

## `concept_batch` takes `expand`

**Decision.** `op: "expand"` is a fourth operation of `concept_batch`, with `id` (two segments) and an optional `if_match` and no other field. It may share its id with ONE earlier `write` of the same list that creates the concept (no `if_match`, concept absent): the preflight folds the two into one kb operation with `Expand` set, and the response keeps one entry per request operation, both with the final `content_hash`, the expand one with `expanded: true`. An `expand` after a `patch`, an update `write` or another `expand` is `duplicate id in batch`; after a `delete` of the id it is `cannot be expanded in the batch that deletes it`. An `expand` of an existing page compares `if_match` with its hash.

**Authorization.** `authorizeBatchOps` judges an `expand` as a write of its id, with the type of the creating write of the same list when there is one, else the stored type. Under a drafts-only write rule an `expand` is refused whole (`drafts_only`): it leaves the status alone, which that rule admits only through `concept_expand`, and `concept_expand` is closed under it; the batch must not open it.

**Consequences.** A server older than this change answers `unknown op` to `expand`. The tool description names `expand` and drops the sentence on batch-deleted pages to stay under the 600-character cap (D285): the agent cells of `fixedCostToolsListBudget` are unchanged (34140 and 43372 bytes measured on the base, which was 34142 and 43374).

**Alternatives rejected.**
- A separate `concept_expand` call after the batch: a second commit and a window where the page is flat while its children already name the directory.
- Letting an `expand` share an id with any earlier operation: an expand after a `patch` would hide a rewrite of the page the patch judged.

## Pending import sessions live in `.cartographer/import/`

**Decision.** The store of staged import sessions is files under `<kb root>/.cartographer/import/`, the server's per-KB local state, with no tool on top of it yet. One session per KB: `import/open` is created with `O_EXCL` and holds the session id and expiry, and an expired one is removed by the sweep before the next `begin` creates it again. `import/<session>/session.json` is written once; each `add` becomes `chunk-<n>.json` at the next free number, claimed by hard-linking a private temporary, so a chunk is whole or absent and two processes cannot take one number. The staged index and the counters are read off the chunks in order (a chunk lists the ids it supersedes); no shared mutable file exists to race on. The directories are 0700 and the files 0600, which needed a mode parameter on the temp-and-rename writer of `localstate.go` (its entry point keeps 0644). A session expires one hour after `begin`, on the server's clock, and is bounded in operations, bytes and chunks; a chunk past a bound is refused whole.

**Guards.** `begin` refuses (`import_session_unavailable`) when git would not ignore the directory: `ensureInfoExclude` adds its entry only when `.git` is a directory, so in a linked worktree the next write's external-changes commit would commit the chunks and `git clean -fd` would delete them. A KB that is not a git repository skips the check (D903). A link on `.cartographer` or `import` refuses the store (D148). The sweep runs at mount, before every `gitWrap` handler, on session calls and from a timer armed at `begin`, so a refused write's staged secrets or personal data do not outlive the hour on an idle server. A session of another principal, an expired one and a missing one answer alike (`unknown import session`), so an id is no oracle.

**Backing off.** A condition that can pass answers `import_session_busy` with a retry delay: git not answering the ignore check, and a chunk number claimed by another process on every try (the claim waits a little longer each time, up to eight tries). A refusal that does not pass (`import_session_open`, `import_session_full`, `import_session_unavailable`) carries none.

**Consequences.** The limits are checked against the chunks the process reads, so two processes adding at once can pass them together: the whole-set preflight at commit is the authority, not the store. The store takes no KB lock; its mutex orders one process only.

**Alternatives rejected.**
- A counter or index file: two processes would race on it; derived state cannot be wrong.
- An in-memory store: a restart would lose an hour of staging, and a second process on the clone would not see the session.
- Staging in the tracked tree or a git ref: the next write's external-changes commit would take it in.

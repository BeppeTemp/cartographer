---
topic: control-plane
amended_by: D2798, D100008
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

**Consequences.** A server older than this change answers `unknown op` to `expand`. The tool description names `expand` and drops the sentence on batch-deleted pages to stay under the 600-character cap (D285): the description of `concept_batch` does not grow by it (the budget cells move with `import_session`, below).

**Alternatives rejected.**
- A separate `concept_expand` call after the batch: a second commit and a window where the page is flat while its children already name the directory.
- Letting an `expand` share an id with any earlier operation: an expand after a `patch` would hide a rewrite of the page the patch judged.

## Pending import sessions live in `.cartographer/import/`

**Decision.** The store of staged import sessions is files under `<kb root>/.cartographer/import/`, the server's per-KB local state, used by the `import_session` tool, which this decision describes below. One session per KB: `import/open` is created with `O_EXCL` and holds the session id and expiry, and an expired one is removed by the sweep before the next `begin` creates it again. `import/<session>/session.json` is written once; each `add` becomes `chunk-<n>.json` at the next free number, claimed by hard-linking a private temporary, so a chunk is whole or absent and two processes cannot take one number. The staged index and the counters are read off the chunks in order (a chunk lists the ids it supersedes); no shared mutable file exists to race on. The directories are 0700 and the files 0600, which needed a mode parameter on the temp-and-rename writer of `localstate.go` (its entry point keeps 0644). A session expires one hour after `begin`, on the server's clock, and is bounded in operations, bytes and chunks; a chunk past a bound is refused whole.

**Guards.** `begin` refuses (`import_session_unavailable`) when git would not ignore the directory: `ensureInfoExclude` adds its entry only when `.git` is a directory, so in a linked worktree the next write's external-changes commit would commit the chunks and `git clean -fd` would delete them. A KB that is not a git repository skips the check (D903). A link on `.cartographer` or `import` refuses the store (D148). The sweep runs at mount, before every `gitWrap` handler, on session calls and from a timer armed at `begin`, so a refused write's staged secrets or personal data do not outlive the hour on an idle server. A session of another principal, an expired one and a missing one answer alike (`unknown import session`), so an id is no oracle.

**Backing off.** A condition that can pass answers `import_session_busy` with a retry delay: git not answering the ignore check, and a chunk number claimed by another process on every try (the claim waits a little longer each time, up to eight tries). A refusal that does not pass (`import_session_open`, `import_session_full`, `import_session_unavailable`) carries none.

**Consequences.** The limits are checked against the chunks the process reads, so two processes adding at once can pass them together: the whole-set preflight at commit is the authority, not the store. The store takes no KB lock; its mutex orders one process only.

**Alternatives rejected.**
- A counter or index file: two processes would race on it; derived state cannot be wrong.
- An in-memory store: a restart would lose an hour of staging, and a second process on the clone would not see the session.
- Staging in the tracked tree or a git ref: the next write's external-changes commit would take it in.

## One visible tool, `import_session`, with an `action`

**Decision.** The staged import is one tool, `import_session`, with an `action` argument (`begin`, `add`, `status`, `abort`) rather than one tool per action: the fewest tools for the fixed per-call cost (D285). It stays in the agent profile (the bundled `cartographer-kb-ingest` and `cartographer-kb-import` skills name it, and a skill that lists a hidden tool fails `TestBundledSkillToolListsAreAdvertised`). The agent cells of `fixedCostToolsListBudget` rose by the measured 485 bytes (1 KB) and 661 (9 KBs), to 34800 and 44250 (measured 34792 and 44200); the `access=read` cells did not move (the tool is not read-only).

**Staging.** `begin` returns the session id, its expiry and the limits. `add` runs the operations of a `concept_batch` call through `batchPreflight` with the same two per-call caps, against the live KB: shape, id, strict ontology, `if_match`, `index_entry` and delete blockers are judged on arrival, a refusal rejects the chunk whole under its `operation N of M (<id>)` label, and the session is unchanged. Links between staged pages are not checked here. Each operation is authorized through `authorizeBatchOps`, the helper `concept_batch` uses, so a scoped token, a `secrets: none` token and a drafts-only token get the same answers and a denial names no operation; `begin`, `status` and `abort` need the write grant on the KB. The tool is in `draftsWriteTools`, `secretFieldTools` and `gatedTool`.

**Hash at add, re-staging.** A staged id records the live page's content hash (or `absent`) read when its operation was added. An `add` for an id staged and still at that hash is `duplicate id in import session`, except one `expand` of a page an earlier chunk creates, which joins that entry (`batchPreflight` reads it from `stagedIDs`, so the expand of a page that does not exist yet passes). An id whose live hash differs is stale: the new operations replace the staged ones, the chunk records the id as superseded and the reply lists it in `restaged`; a creating write and its expand are replaced together. `status` lists the stale ids without content.

**Principal.** The session is bound to the principal that opened it (`ID` and `Via`); `abort` without a session id is for an admin only, so a lost id cannot lock the KB for the hour. A non-admin who omits the id is told `'session' is required`, which reveals no session.

**Stage actions write no tree.** The tool is `OwnsCommit` and `WritesNothing` for the four actions, so the write veto does not judge them; none takes the KB lock, commits or syncs. A temporary store error (`import_session_busy`) reaches the caller with its retry delay.

**Over-cap pointer.** The over-cap refusals of `concept_batch` end with `; for an import larger than one call use import_session (begin, add, commit)`, carried by `batchCaps.overHint`; an `add` over the same caps carries none.

**Alternatives rejected.**
- Four tools, one per action: four descriptions and schemas in every `tools/list`.
- Hiding the tool from the agent profile: a descriptor-bound host could not call what its skill prescribes (D123).

## `import_session` `commit`: one gate, one commit

**Decision.** The `commit` action runs through `gitWrap` as an inner tool (`importCommitTool`) that the registered tool calls for that action only, so the stage actions keep their no-lock, no-commit path. Under the KB lock and after the sync-in, the handler: loads the session (owner only); authorizes every staged operation again with the committing principal's current policy through the helper `add` uses (a token narrowed since, or a draft that stopped being one, is refused whole, a denial naming no operation); refuses `import_stale: <n> page(s) changed since they were staged: <up to 20 ids>` when the live hash of a staged id differs from the one recorded at `add` (changed, deleted or created by someone else), writing nothing; checks an optional `plan_hash` (`batchPlanHash` over the staged ids, `stale_plan` as `concept_batch` words it); runs `batchPreflight` once over the whole set with the session limits and a label naming the chunk (`chunk <c>, operation <i> of <n> (<id>)`, `batchCaps.opLabel`), because each chunk was judged against the KB of its moment; and applies it with `batchApply` as one `WriteConceptBatch`. `gitWrap` then regenerates the indexes, runs the write gate once over the whole set and makes ONE commit (subject `import_session: <n> operations`, ids capped at 100) and ONE push. A gate refusal, a failed apply or a failed commit restore the tree to `HEAD` and keep the session, so the caller can `add` what the findings ask for and commit again; the session directory is removed from `AfterCommit` only, a local removal retried with a growing wait (`importStore.finish`), and a removal that still fails leaves a session whose staged hashes no longer match, so it cannot be applied twice.

**Dry run.** `commit` with `dry_run: true` is a preview in dry-run's sense (`Tool.Previews`): no sync, no external-changes commit, no push, no `AfterCommit`, the `dry_run:` refusal on a dirty tree or a non-git KB, `HEAD` restored. The tool is `OwnsCommit` and `GitWrapped`, and `WritesNothing` only for the four stage actions, so the write veto judges a preview and a commit and never a stage call. The answer is the summary plus `plan_hash`; the session keeps its expiry.

**Result.** `{committed, operations, written, deleted, expanded, findings_total, curated_indexes, cross_kb, results}` with an entry in `results` only for a page with findings (a commit with repairs also carries the repairs counted for the call under `repaired`). More than `conceptBatchMaxOps` results are linted once (`lintWrittenOnce`) instead of once per page: `repairWritten` per page rebuilt the scoped check for every page.

**Limits, measured.** The commit was run at 5000 operations and 64 MiB of generated pages with links between chunks, on the build host with no remote: 2 min 52 s under the lock (about 34 ms a page of 13 KB: the batch write 29 s, the per-page lint 26 s twice because every page of the fixture needed a repair, and the gate with the index regeneration 30 s). At 2000 operations and 16 MiB it held 26.0 s, over the 20 s budget (two thirds of the 30 s advisory lock window, D155). The hosted check then showed the CI runners slower than the build host: at 1000 operations and 8 MiB the commit held 12.6 s on the build host, 24.6 s on the Linux runner (about 1.9 times) and 75.6 s on the Windows runner (about 6 times), over the 20 s budget on both and over the 30 s window on Windows. The time was profiled at 1000 operations: the batch write and the curated index entries 4 s, the one lint pass of the written pages 3 s, the write gate 3.5 s, the commit 0.2 s, the rest the preflight; no part is a per-operation cost the commit could drop (the lint feeds repair-on-write, the gate must judge the whole set). So the limits were halved as the plan says, until the build-host time times 6 is under the budget: 250 operations and 2 MiB held 3.7 s on the build host (an estimate of 22 s on Windows, 3.7 s times 6, still over), and the limits that land are `importSessionMaxOps = 125` and `importSessionMaxBytes = 1 MiB`: 1.79 s on the build host for 125 operations and 998500 bytes of bodies (`TestImportCommitHoldTime`, skipped under `-short` and the race detector). The factor of 6 for Windows is the estimate that chose them, not a measurement of the limits; the hosted check then passed the 20 s bound on every leg, Windows included. The sync-in and the push are network and outside it. The consequence: a session carries at most 125 pages and 1 MiB of bodies, so 1000 pages of up to 8 KB take eight sessions and eight commits, and larger pages take more (13 KB pages, the measured fixture, about 80 a session); a session that reaches a limit answers `import_session_full`, and the caller commits what is staged and continues in a new one. The limits are the cost of one commit under the lock, so they are the number to raise first if a later change makes the commit cheaper per page.

**Budget.** The agent cells of `fixedCostToolsListBudget` rose again by the measured 203 bytes at 1 KB and at 9 KBs (34995 and 44403), to 35000 and 44450 (cells measured on the chain's tip, the commit action's schema and sentence included).

**Alternatives rejected.**
- A second tool for the commit: one more description and schema in every `tools/list`.
- Committing chunk by chunk: the many commits the tool exists to avoid.
- Skipping the lint of the written pages in the import: the repair-on-write must land before the gate, as for every write.

## Hardening of the staging

**Disk.** A chunk file whose operations are all superseded by later adds is removed by the add that supersedes the last of them (`deadImportChunks`), and the chunk files of a session are bounded on disk by `importSessionMaxDisk` (twice `importSessionMaxBytes`): add, change the page, add again cannot grow past it, a chunk only partly superseded keeping its dead operations until then. `import_session_full` answers past either bound.

**Accounting.** An entry that extends a live one (an `expand` joining the page an earlier chunk creates) carries the earlier part, so the add subtracts the live entry as a supersession does: it is counted once against the operation and byte limits.

**plan_hash.** The import's `plan_hash` binds the content hashes of the staged ids and the live staged operations (a digest of each, in order): an `add` after a dry run changes the commit, so the old hash is `stale_plan`.

**Limit of the per-operation authorization.** An `add` is judged per call, so an `expand` of a page an earlier chunk creates is judged without the creating write's type: a type-narrowed token stages a create and its expand in the same `add`; the commit judges the whole set again with the types known.

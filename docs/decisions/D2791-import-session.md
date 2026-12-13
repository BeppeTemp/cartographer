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

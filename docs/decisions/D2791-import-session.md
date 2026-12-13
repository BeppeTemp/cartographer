---
topic: control-plane
---

# D2791 — A batch write can create a concept expanded, or expand an existing one

**Decision.** `WriteConceptBatch` takes an `Expand` flag on an operation, on a two-segment id, with the semantics of `ExpandConcept`. With a frontmatter it creates the concept expanded: the content is rebased as if the page were flat and written to `<id>/index.md`, and no flat file exists at any point. Without one it expands the existing flat concept: `<id>/index.md` gets the rebased content and the file mode of the flat file, `<id>.md` is removed, and `IfMatch` is compared with the flat file's hash when set. An id that is already expanded answers `already_expanded`, an absent one `okf.ErrNotFound`, and an op that also deletes is refused. A write under a parent the same batch expands gets no implicit `index.md` stub: the batch provides it, so the parent has one `index.md` whatever the order of the operations.

**Why.** An import that creates a parent page and grows it with children needed extra commits, because the only way to expand was `concept_expand`, a separate call under its own lock and commit. The link rebase (D295) and the CRLF handling moved into one function, `expandedContent`, that `ExpandConcept` and the batch both call, so the two cannot rebase differently.

**Consequences.** The rollback snapshot set holds `<id>/index.md` (absent before) and the flat file (present before): a failure after the expand puts the flat file back byte for byte and mode for mode and prunes the new directory. No tool reaches the flag yet; it is a capability of the kb layer.

**Alternatives rejected.**
- Expanding after the batch, through `ExpandConcept`: a second commit and a window where the page is flat while its children already name the directory.
- Writing the flat file and moving it inside the batch: a flat file the rollback and the reader could both see.

---
topic: data-plane
---

# D100013 — A page below a flat page is refused, not expanded

**Decision.** A write that would create `<parent>/index.md` beside `<parent>.md` is refused. For a parent that exists the message names `concept_expand` of the parent, then the write of the page and its link from the parent: the `expand` operation of `concept_batch` is accepted and not named, since in a map with a curated index it is refused for an existing page (#2913). For a parent the same batch creates, where `concept_expand` cannot run first, the message names that operation after the parent's write. `kb_repair` (`expanded_ambiguous` → `finish_expansion`) leaves the state only while `index.md` is still the stub the server generates.

**Why.** Two files for one concept block every write of it, and no tool could leave the state. Expansion is an explicit operation (D77) that rewrites the links of the parent's body. The cost: a write that used to report success now needs one more operation.

**Alternatives rejected.**
- Expanding the parent inside the child's write: it changes the hash of a page the caller did not name and may not be allowed to write.
- Repairing any `index.md` by joining the two texts: merging text somebody wrote is a judgement, so that finding keeps no fix (D2693).

**Consequences.** Every write path of a new page goes through the check in `internal/kb`. One exception: a move that takes the flat parent away in the same call (the page moved below itself, or elsewhere in the same list) is not refused and ends with the stub and the child, through `WriteBelowLeavingParent`. `concept_move` judges the whole list before it moves anything, because a KB without git cannot undo a half-applied one. The repair removes a file, so it is never applied unattended.

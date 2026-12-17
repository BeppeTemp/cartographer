---
topic: control-plane
amends: D2791
---

# D100008 — An `add` of a staged id replaces its staged operations

**Decision.** In an `import_session`, an `add` whose operations for an id differ from the ones staged replaces them, whether or not the live page moved: the id is listed in `restaged` and the answer carries a note naming it. An identical re-add stays the no-op of #2824, a duplicate id inside one `add` call stays refused, and an `expand` that would stand in for a staged write (not the expand of a page an earlier chunk creates) stays refused. The write gate's refusal of an `import_session` `commit` tells the caller to `add` the corrected pages and commit again, not the `concept_batch` text.

**Why.** D2791 keeps the session after a refused commit so the caller can add what the findings ask for. A refused commit writes nothing, so the page of a staged id never moves, and the rule that refused a staged id whose page had not moved refused every correction: two headless agents aborted and restaged 125 operations (#2849).

**Alternatives rejected.** An explicit `replace` flag on `add`: one more parameter for the only meaning a changed add can have. Refusing and telling the caller to `abort`: what cost the restage.

**Consequences.** A replacement removes the chunk files all of whose operations it replaced (`deadImportChunks`) and invalidates a `plan_hash` taken before it, as any `add` does. A mistaken re-send of different content silently replaces the earlier one; `restaged` and the note say so.

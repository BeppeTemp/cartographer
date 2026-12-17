---
topic: control-plane
amends: D2778
---

# D100004 — a plain search on a multi-KB connection names the KB on each hit

**Decision.** A `search` of one KB, without `lineage`, `subtree` or `wide`, names the KB on each hit (`kb`) when the connection serves two or more KBs: of the routed set, the names mounted here that the caller reads (a name nothing serves, as in `?kbs=a,gone`, or one the caller cannot read, does not count). A connection that serves one KB, or has no routed set, gets the answer it got before. Nothing else of the answer changes: no `lineage` block, no `left_out`. The `initialize` instructions and the guide of such a connection also name `search` with `wide: true` for a question across KBs and the `lineage.left_out` KBs to search next.

**Why.** In the 0.33 candidate test (#2823) agents asked to search everything ran one `search` per KB, and in one run paired the results with the wrong KB by their position, because a hit carried no `kb`. D2778 said a call without `wide` is today's answer byte for byte; that bound is what kept the answer's bytes fixed, but it left a hit unattributable once an agent merges several answers. The field costs bytes only where several KBs are served, which is where the confusion arises.

**Alternatives rejected.**
- `kb` on every hit of every connection: a single-KB connection would pay about 20 bytes a hit for a name it already knows.
- One `kb` at the top of the answer: it does not survive an agent that merges hits from several calls.
- Leaving D2778's byte-for-byte bound and naming `wide` only: agents that do not use `wide` keep the unattributed answers.

**Consequences.** D2778's "a call without `wide` is today's answer byte for byte" holds on a connection that serves one KB only; `TestSearchWithoutWideUnchanged` pins both halves and `TestSearchOneKBNamesItOnAMultiKBConnection` the field, including `?kbs=a,gone` and an unreadable second KB. The entry paragraph stays under its 400-byte budget by shortening the `graph_context` clause. A later field of a plain hit is paid by every search of every multi-KB connection.

---
topic: control-plane
amended_by: D2778
---

# D2597 — `search` reads the KBs a KB groups with a second boolean, `subtree`

**Decision.** `search` takes `subtree: true`, beside `lineage`: the named KB and every KB it groups (the caller-aware transitive closure of `contains`, each at its shortest distance, then by name) are searched in one call and merged as D2587 merges a lineage. The two arguments combine: one ordered list (the named KB, then by distance, an ancestor before a descendant at the same distance, then name, a KB on both sides once, at the smaller distance, and still named in `subtree`), one merge, one cap (the 16 KBs of the lineage, shared by both directions, the farthest left out with `truncated: true`). The `lineage` block is returned for either argument and, with `subtree`, names the searched KBs that are descendants.

**Why.** To answer "what do I know about X" from a node KB the agent had to search each grouped KB by hand, knowing the tree. The machinery already exists (the per-KB pass, the merge, the out-of-scope rule, the partial-reader rule, the side effects, no ranking change, D135); only the choice of KBs is new. The declaration of `contains` is a whole-KB file and the names it groups are what a reader of one map must not learn, so the gate is stricter than the ancestor walk: a node read in part is searched but its declaration is not read, and the named KB read in part gets the answer of a KB that groups nothing. An unreadable KB is the same as an unmounted or undeclared one, in results, counts, order, notes and `truncated`.

**Alternatives rejected.**
- An enum `up | down | both` replacing `lineage`: either `lineage` stays and there are two ways to say "up", or the contract just written is rewritten.
- `subtree` and `lineage` mutually exclusive: the combined case costs one ordering rule and no code path of its own.
- A second cap for descendants, or no cap: a node of hundreds of KBs would make one call cost one pass each; the release's scale measure tunes the one number.
- Reading a node's `contains` whatever the caller's rights on it: it would show a one-map reader the names a KB groups.

**Consequences.** A call without the argument is today's answer, byte for byte. A hub that groups more than the cap at one level loses the tail of that level in name order and `truncated` says so. Pagination or a registry is out of scope. The walk is bounded by the mounted KBs (a visited set, memoized relation reads). The docs say "groups" and "contains", never an organisation. The entry-tool schema of `search` grows by about 20 bytes per session, accepted to keep the parameter typed (the cap of `TestEntryTools_SchemaSizeCap` went from 270 to 290).

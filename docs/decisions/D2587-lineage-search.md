---
topic: control-plane
amends: D247, D322, D781
amended_by: D2778
---

# D2587 — `search` reads a KB and its ancestors with an opt-in `lineage`

**Decision.** `search` takes an opt-in boolean `lineage`. With it the call reads the named KB and its ancestors (the caller-aware closure of `depends_on`, the same KBs the connection's binding gives the session, ordered by distance then name), merges the passes by rank interleave, and names each hit's `kb`. The answer adds a `lineage` block `{searched, out_of_scope: [{kb, hint}], truncated?, unavailable?}`. In lineage mode the miss (D247), the archived fallback (D322) and the `related` seeds (D781) take the lineage as their scope: a miss only in the named KB when the whole lineage is empty and the caller reads every KB searched whole, the fallback decided once for the lineage, the seeds the named KB's hits. Without `lineage` nothing changes.

**Why.** An answer that lives in an ancestor needed one search per KB, the chain known to the agent and the lists merged in its head. The confidentiality rule of the series governs the design: for a caller who cannot read a KB or a page the output is the one where it does not exist, in hits, counts, order and notes. So the ancestors are the ones `kb-relations` and the binding already compute for that caller (an unreadable KB is an unmounted one); a caller who reads the named KB in part gets no lineage, as the relations are a whole-KB file; an ancestor outside the routed set is searched never (a hit must be readable with `concept_read` on the same connection) and, when the caller reads it, is named in `out_of_scope` with the text that says how to bind it, as a cross link to it would be; one with no read grant is absent. The answer keeps today's size: `limit` is the total. The merge compares ranks, never raw scores across KBs: `score` stays local to a KB (D135: no ranking change without a measure). The glossary of an ancestor the caller does not read whole is neither used nor reported: its variants are not attributed to a KB in the merged list, so they would tell what that glossary holds; the named KB's own `expanded_to` is a contract (a KB's glossary is as visible to a reader of part of it as its instructions are). The passes run in the named KB's handler, which finds each ancestor's search state in a registry filled by `RegisterKBTools` (the second read across KBs after `concept_transfer`, D760): one authorization, one audit record naming the ancestors, side effects only for the hits the merge kept, the routed handler stays a pure dispatcher (D187).

**Alternatives rejected.**

- *On by default.* It changes today's answers; callers read ids as the named KB's.
- *A `kbs` list.* The agent would have to know the chain.
- *`scope` with `lineage`.* A scope is an id prefix of one KB; the call is refused.
- *Sections per KB, or reciprocal-rank fusion weighted by distance.* A tuned weight is a ranking change and D135 wants a measure.
- *Searching a readable ancestor the connection does not bind.* It would widen a binding behind the person's choice (D193); it is named instead, with the bind text.
- *Skipping such an ancestor silently.* The agent would never learn why.
- *A pass in the routed handler, or a `Deps` hook beside `KBByName`.* Side effects for hits the merge drops, `search` special-cased in the dispatcher.
- *`Deps.CallKB`.* It runs a tool of another KB through that KB's own authorization, audit record, miss log, surfaced stamps and refresh, once per ancestor; a lineage search wants one of each and side effects only for kept hits.
- *Filtering by the ancestor's kind, or reading the transversal KB.* The search follows the closure whatever an ancestor's kind ("does not descend" stops inheritance, not reading); a transversal KB is nobody's ancestor.
- *Unbounded depth.* At most 16 KBs per call, the farthest left out with `truncated`; passes run in sequence with a cancellation check between them.

**Consequences.** Every pass is a `searchKB` with its own KB's visibility memo on its own context; a change to the single-KB search is a change to every lineage pass. A new field on a hit or on the response is checked against the series rule for each KB it comes from. The trade KB joins only if inheritance makes it known to the server per connection, in a follow-up. `out_of_scope` is a list of `{kb, hint}`, not of names. The fixed per-call budgets of the agent and read-min profiles (`fixedcost_budget_test.go`) and the entry-tool schema cap of `search` move with the new argument, by what it measures (83 bytes over the agent budget, 59 over the read-min one, 5 bytes of schema). An older server refuses the argument with `invalid params: unknown argument(s) lineage for tool search`.

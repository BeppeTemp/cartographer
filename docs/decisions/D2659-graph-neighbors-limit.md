---
topic: control-plane
---

# D2659 — graph_neighbors is capped and concept_list pages

**Decision.** `graph_neighbors` takes an additive `limit` (default 200, max 1000) and keeps the nearest neighbors, ordered by distance then id, reporting `truncated` and `total` when it cut. `concept_list` takes an additive `offset` and reports `next_offset` on a cut result, the same paging as `work_list`.

**Why.** `depth: 12, direction: both` returned a whole connected component, sorted by id, so one call could cost the size of the KB and a cut by id would have kept arbitrary pages. `concept_list` reported `truncated` but gave no way to read the rest. The default keeps every result of up to 200 neighbors as it was; only a larger one is now cut.

**Alternatives rejected.** No default cap (an agent that omits `limit` still pays the whole component). A cursor instead of `offset` (`work_list` already pages by offset, one idiom is cheaper to learn). Ordering by id as before (a cut would drop the closest pages).

**Consequences.** A caller that relied on more than 200 neighbors in one answer must pass `limit` or read `truncated`. Neighbors are now ordered by distance, then id (was by id). `concept_list` still walks every file in scope before paging: reading only the cached facets is not changed here.

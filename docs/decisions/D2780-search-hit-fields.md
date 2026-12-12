---
topic: control-plane
amends: D70
---

# D2780 — `search` hits carry type and status, and the content hash on request

**Decision.** Every `search` hit carries the `type` and `status` of its page, in every mode (one KB, `lineage`, `subtree`, `wide`); each is omitted when empty (a page with no status, or whose frontmatter does not parse). `archived: true` stays. A new boolean `with_hash: true` adds `content_hash` to each returned hit: the value `concept_read` gives, the page's `if_match` for the write tools, read from the file on disk, in the hit's own KB. Without `with_hash` no hit carries it.

**Why.** An agent that gets hits cannot tell a decision from a runbook, or a live page from a deprecated one, without a `concept_read` per hit. The server already reads the page's facets for each hit (`bytes`, `archived`), and the facets hold `type` and `status`, so the fields cost nothing and are of a page the caller already sees as a hit. The hash is not in the facets and costs a file read per hit, and no triage needs it: it is paid only on request, and only for the hits the answer returns (after the merge cut), never per candidate. Under `lineage`, `subtree` and `wide` the hash is that of the page in the hit's own KB, never of the named KB's page with the same id. A caller who reads a KB only in part gets the fields of the hits it reads, as for `bytes`: a hit it cannot read is not in the answer, so neither is its type, status or hash.

**Alternatives rejected.**
- `type`/`status` stored in `sqlindex`: a schema bump and a reindex for data the graph cache already has; the backends return ids and the hit is annotated from the cache.
- `content_hash` always on: it weighs every answer and costs a read per hit.
- The hash from `concepts.content_hash` of the SQLite index: it is the index's reconcile key and can be stale between a write and the next reconcile, and the in-memory backend has none; an `if_match` must be the bytes on disk now.
- A generic `with_fields` list of frontmatter keys: open scope, it is `concept_list`'s `fields`.

**Bounds.** `with_hash` reads at most `searchHashMaxHits` (100) hits, the first ones, since an explicit `limit` is honoured as it is and each hash is a file read: past it the answer's `note` says the others carry no `content_hash`. `type` and `status` are cut to 64 bytes (`searchFacetMaxBytes`, on a rune boundary), as they are free frontmatter strings copied into every hit.

**Consequences.** No index change, no `schemaVersion` bump, no reindex. The Atlas route `/kbs/{kb}/search` gains `type` and `status` in its stable schema (`apiSearchHit`, `searchHit` without `content_hash`: a test pins the two together) and never `content_hash`, as the Atlas does not send `with_hash`. An older server refuses the argument with `invalid params: unknown argument(s) with_hash for tool search`. Budgets, measured on the session-search base: the `search` input schema is 347 bytes (cap 348 to 380); the `tools/list` cells grow by 77 bytes per profile (the property and one clause): agent at 1 KB 33749 on the main it lands on (budget 33700 to 33800), access=read-min at 1 KB 5406 (5350 to 5450); the other cells hold; the default single-KB answer averages 4780 bytes and the lineage, subtree and wide answers 5067, 5093 and 5086, so the single-KB `searchBudgetBytes` stays 5000 and a separate `searchMergedBudgetBytes` of 5200 (the largest plus about 2%) covers the lineage, subtree and wide answers; `testdata/tools_list_read_min.json` differs by the property and the clause only. The `search` schema and description are paid on every session: a later argument must fit the same caps.

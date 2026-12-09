---
topic: control-plane
amended_by: D2673
---

# D2567 — Search results carry no score for a caller that reads part of a KB

**Decision.** `search` hits, and the `similar` advice a write returns, carry the
numeric `score` only for a caller that reads the whole KB. For a caller whose
visibility is narrowed below the whole KB the field is absent, not zero; the
order of the results stays the index's ranking.

**Why.** A score is not part of the contract for a partial reader: what that
reader is shown is the ranked list, not a number whose value is defined over the
whole KB. Results are useless without a ranking, so the order stays.

**Alternatives rejected.** Ranking a narrowed caller on the in-memory index:
changes matching (tokens, no field weights) and the reported mode for every
narrowed reader. Re-scoring over the visible set: a new statistics source and a cache keyed by
the visible set, too much for the gain. Rounding the score: still a number.

**Consequences.** A client of a narrowed token must not read `score`. Anything
that adds a per-hit number derived from the index's text ranking must apply the
same rule. `graph_context` and the `related` block of `search` are unchanged.

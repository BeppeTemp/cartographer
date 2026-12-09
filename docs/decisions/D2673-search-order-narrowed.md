---
topic: control-plane
amends: D2567
---

# D2673 — A caller who reads part of a KB is ranked on the concepts it reads

**Decision.** For a caller whose visibility is narrowed below the whole KB,
`search` takes every readable match as a candidate and orders them with the
document count and document frequencies of the readable concepts only. The
page, the order, the seeds of `graph_context` and the `related` block are the
answer of a KB in which the unreadable concepts do not exist.

**Why.** Dropping the score (D2567) left the order: both backends rank with
statistics over the whole index, so adding a page the caller cannot read could
swap two readable hits or move one off the page.

**Alternatives rejected.** Ranking narrowed callers on the in-memory index
alone: changes what matches (tokens, not substrings) for every such reader.
Re-ranking only the backend's page: the cut was already made on whole-index
statistics. Keeping the order as a documented residual: the order is what a
reader sees.

**Bound.** The readable matches are read in one unranked pass (one query on
FTS5, the posting lists in memory), never by paging a ranked list: a page at an
OFFSET re-ranks every match, so paging through all of them cost the square of
their number. At most 2000 candidates (`narrowedCandidateCap`) are scored per
request, shared between the query, its glossary variants and the title terms of
the orphan advice of `link_suggest`, with one page of `limit` hits of slack per
sub-query once spent. Past the cap the candidates are the first readable
matches by id, a choice that looks at readable concepts alone, so independence
from unreadable concepts holds there too, at the price of ranking only those. A
writer's repeated-fact lookup reads at most 100 candidates, and re-ranks within
them. The document count that the score needs is still one readable-check per
document of the index per query, not cached.

**Consequences.** A narrowed `search` reads the readable matches up to that
cap, not a window, so a very common term costs more for it, boundedly. A hit the FTS5 backend finds by
substring but no query token of the in-memory index matches scores 0 and
follows by id. Its excerpts come from the in-memory snippet. A new derived
ranking has to be computed from the caller's readable set.

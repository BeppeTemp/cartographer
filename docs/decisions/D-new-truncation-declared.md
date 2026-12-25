---
topic: control-plane
---

# D-new-truncation-declared — A read that cuts its answer declares it

**Decision.** `search`, `graph_context` and `link_suggest` add `truncated: true` when their `limit` cut the answer, with a count that is exact (`total`) or a floor (`total_at_least`). The fields appear only when something was cut and count only what the caller sees (D249). A `search` pass fetches at least `limit+1` candidates, so a cut can be seen.

**Why.** An agent that is not told works on part of the data and believes it has all of it. `search` ranks a bounded window of candidates (D251), so it can only give a floor: a wrong exact total would be worse than none. The floor is capped at the window of a whole-KB caller, because a narrowed caller reads more candidates and an uncapped count would differ between the two on the same visible pages. The cost: at `limit >= 100` the backend ranks one more candidate, which may reorder the last place of a cut answer.

**Alternatives rejected.**
- *An exact `total` for `search`*: it needs a count query on both backends, and the in-memory index has no cheap one.
- *A `next_offset`*: `search` has no offset.
- *Putting `source_list` in an envelope to say the same*: its answer is a bare array, so the change would break every caller.

**Consequences.** The window of a `search` pass must stay above `limit`. An answer that is not cut keeps its bytes. `lineage.truncated` still means KBs not searched. `link_suggest`'s text fallback gives no count.

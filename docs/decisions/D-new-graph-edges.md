---
topic: control-plane
---

# D-new-graph-edges — The links among many pages are one read, `graph_edges`

**Decision.** An advanced, read-only tool `graph_edges(ids)` answers the links among up to 500 given pages and each page's in and out degree.

**Why.** A script that draws a graph called `graph_neighbors` once per page, and every read validates the whole link graph: its cost follows the size of the KB, not the arguments. One call validates once. The cost is one more tool to classify and document; the default tools list does not grow.

**Alternatives rejected.**
- An `ids` argument on `graph_neighbors`: it repeats neighbours, changes the shape of the answer with its argument, and grows a tool every agent loads.
- Serving tool reads from a graph of bounded age: an out-of-band edit would go unseen, against D241.

**Consequences.** A degree counts the visible existing concepts only: a self-link counts for nothing and a link to a target that is no concept is not counted. Links are same-KB only. A hidden page, an unknown id and a malformed one are all in `not_found`, and a missing target linked only from hidden pages is too (D249): the policy gate reads no `ids` array, so the handler is what hides an id.

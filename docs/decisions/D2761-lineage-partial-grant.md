---
topic: sync-provisioning
---

# D2761 — a lineage KB read only in part is left out of the binding

**Decision.** `sync_pull`'s `relations` carries `partial`, the `closure` members the caller reads only in part. The client neither binds nor pulls them and stores each as an unresolved relation with `partial_grant`, a reason the client owns: it is kept in stored state but never accepted from a server's `unresolved[].reason`.

**Why.** Lineage bound every closure member and `sync_pull`ed it, so a token with a map-scoped grant on a dependency connected and then failed every sync with `needs_whole_kb`. The server already stops the walk at such a KB (it is a leaf) and the caller knows its own grant, so marking it leaks nothing. The cost is a new optional wire field and one more reason in the client's stored state.

**Alternatives rejected.** Treating `needs_whole_kb` from the pull of a lineage-added KB as "left out": it makes a failed call part of normal flow and cannot tell a partial grant from another refusal. Dropping the member from `closure`: `status` could no longer name it, and other readers of the closure would change.

**Consequences.** Version pairings: a newer client with an older server gets no `partial` and fails as before; an older client with a newer server ignores the field and fails as before. A KB bound explicitly and read only in part keeps the `needs_whole_kb` error. `partial_grant` stays out of `ValidLineageReason` (the server's closed set).

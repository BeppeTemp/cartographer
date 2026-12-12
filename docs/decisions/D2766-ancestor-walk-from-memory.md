---
topic: control-plane
---

# D2766 — The ancestor walk decides an unreadable KB from memory

**Decision.** For a KB the caller does not read whole, the ancestor chain is
decided from the in-memory snapshot of that KB (`KB.PeekRelations`: its last
`settings.yaml` and origin), whatever the snapshot's age, with no git read on the
request path. Whoever changes a KB through the server refreshes its snapshot
under the KB's in-process git lock.

**Why.** The invariant is that the work a request does for a name in a
`depends_on` is the same whether the name is mounted or not, and that a KB's
failure is never told to the caller, who may name any KB. Only a snapshot read
from memory gives both without making the answer depend on how fast git is.
Revocation is kept by making the writer pay: a descent revoked by a write is
honoured by the next request. The cost is that a KB never read since mount does
not project for one request.

**Alternatives rejected.**

- A bounded git read on the request path: it still waits on git for a mounted KB
  and for nothing for an absent name, and the bound becomes the new difference.
- A snapshot that ages out after a minute: the KB then reads as unknown on an idle
  server, drops out of `sync_check` and `sync_pull`, and the revision flaps.
- A refresh made only in the background: a revoked descent would outlive the write
  until the next refresh.

**Consequences.**

- Age only starts a background refresh, deduplicated per KB. A KB is unknown only
  before its first read (the server reads every KB when it mounts them) or after
  two failed reads at least `relationsMaxAge` apart: one transient failure keeps
  the last good snapshot. An unknown KB is left out like one not mounted, never
  an error.
- `WithGitLock` re-reads the snapshot when the ref it was read on moved, and only
  then.
- `settings.yaml` is not written through the tools: it changes by a commit, and a
  server write or sync then picks it up. A revoked descent is honoured from the
  next request once the server has the change; one pushed only to the remote
  waits for the server's sync to pull it.
- A change that does not pass through the server (an import, a commit made by hand
  in the KB's directory) is seen at the next refresh, started by the first
  request after the snapshot is `relationsMaxAge` old.
- A future change to this walk must not add a git read of a KB the caller does not
  read whole, or an error from one, to the request path.

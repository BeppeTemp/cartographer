---
topic: deployment-release
amends: D906, D1972
---

# D-new-kb-registry — the registry KB drives the mounted set of the running server

**Decision.** The server follows the registry KB and mounts and unmounts the KBs its entries declare, live. It creates
their scaffold on an empty remote (D906 is amended for registry KBs). For registry KBs a live mount replaces the
restart of D1972; `kbs[]` keeps the restart.

**Why.** An operator wants a KB to appear and leave without a restart. The registry is a KB that application tokens
write, so its content is bounded:

- The operator's `registry.remotes` limits what an entry may name.
- The registry acts only on KBs it created or adopted.
- Configuration wins over the registry: a name in `kbs[]` ignores the entry, and is never a start error.
- `archived` and `revoked` both unmount. They stay distinct values for a later purge of revoked KBs.
- Deleting an entry is not a verb: a wiped or partial checkout must never unmount every KB.
- An invalid entry changes nothing (fail static).

- A restart must not undo a judgement: the clone's git config keeps the entry's branch and its withdrawal, read by
  discovery, since the first pass may not judge the entry (invalid) or may not run (registry KB not there yet).
- Clones run beside the follower and only the follower mounts, so a silent remote delays no other entry.
- A branch edit on a mounted KB runs under its git lock, after its push, and is undone when the clone cannot follow: a
  bare override change would leave a KB with pending commits refusing writes.

**Alternatives rejected.**

- Archived stays readable: no server-side read-only mount exists, and one touches every write path.
- A shadowed name stops the start: content of the registry could then block a restart.
- A webhook or a commit hook instead of a poll: the poll covers a push from outside and the server's own commit alike.

**Consequences.** A pass runs before the gate opens, so an archived KB under `data` that the pass can judge is not served. The state a plugin keeps for a KB lasts until its TTL, and `SiblingRoots` of the KBs already
mounted is not refreshed live. A KB under `data` without the mark is never unmounted by the registry.

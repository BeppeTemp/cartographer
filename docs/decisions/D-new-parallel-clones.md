---
topic: deployment-release
amends: D100031
---

# D-new-parallel-clones — The missing KBs are cloned in parallel at start

**Decision.** Over HTTP, `serve` clones the missing `kbs[].remote` entries at most four at
a time and applies the results in the order of `kbs[]`; all KBs still open together
(D348), and a clone still has no deadline (D173). This replaces point 4 of D100031 in one
part: the clones are no longer sequential.

1. The clones run in parallel, with a cap.
2. Nothing a client sees changes apart from a shorter wait.
3. The cap is a constant, 4, checked and not measured: one remote host sees at most four
   connections, below the first `MaxStartups` threshold of sshd, and `git index-pack`
   memory on a small pod stays bounded.
4. Mounts, collisions, skipped KBs and retries come out in the order of `kbs[]`.
5. Only the clone is parallel. Mounting and indexing are local and their share of the
   wait is unknown, so the log gives the duration of each phase and clone. The retry of
   failed clones stays sequential.
6. stdio starts no goroutine and stops at the first failed clone.
7. Entries with one name (compared lower-cased) share a destination and a temporary
   directory, so they run one after the other, in order.

**Why.** A clone waits mostly on the network, so a server with many KBs and no persisted
data paid every round trip in series; with silent remotes, a minute for each. The cost is
that git's progress lines from clones in flight interleave on stderr.

**Alternatives rejected.**

- Serving each KB as soon as it is ready: the KB registry removes the restart needed to
  add a KB.
- Eight clones, or no cap: no evidence it is faster on one host, and harder on a small pod.
- A setting for the cap: a setting is a contract and nobody has a reason to change it.

**Consequences.** Code that runs inside a clone job must be safe beside other jobs. No new
setting and no new `/health` field.

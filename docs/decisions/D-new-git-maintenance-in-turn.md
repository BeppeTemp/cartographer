---
topic: concurrency-git
---

# D-new-git-maintenance-in-turn — the server runs git's maintenance itself, under the git lock

**Decision.** Every git command of the server runs with `maintenance.auto=false`. The server runs
`git maintenance run --auto` itself, one at a time, in the foreground, under the KB's git lock, after a
push.

**Why.** `commit`, `fetch` and `rebase` end by starting a detached maintenance that outlives them and
works outside the git lock. With git 2.54 the detached runs did not exclude each other: overlapping
repacks broke a rebase and could lose committed objects. The cost: a write that arrives while a repack
is due and running waits for it.

**Alternatives rejected.**
- `maintenance.autoDetach=false` alone: the run would be inside `git commit` or `git fetch`, killed at
  their timeouts and reported as a failed commit or a silent remote.
- No maintenance at all: loose objects would grow for ever.
- A run outside the lock: one repack beside a rebase did no harm in testing, but the lock makes it certain.

**Consequences.** A new path that runs git stays under the server's configuration, so it starts no
maintenance. Maintenance is never on a read path, and a flush of a pending push never waits for it. Shutdown and
unmount end a running one (the whole process group) and wait for it before they flush. A
KB that only reads runs none.

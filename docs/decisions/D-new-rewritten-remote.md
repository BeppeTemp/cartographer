---
topic: concurrency-git
amends: D264, D100006, D100025
---

# D-new-rewritten-remote — Commits removed from a KB's remote are not sent back

**Decision.** The server tells a rewritten remote from a divergence and never replays a published commit the
remote no longer has.

1. The record is a private ref in the clone, `refs/cartographer/published/<remote key>/<branch>`: the last tip
   known to be on the remote. It survives a restart and keeps its commit from maintenance until it moves. The key
   hashes the normalised origin, so `git remote set-url` to another remote starts with no record.
2. With nothing waiting, the clone is realigned (`git reset --keep`) and one line is logged.
3. With commits waiting, or an uncommitted edit or open merge in the way, the KB stops: no push, writes refused,
   reads served from the clone, state `degraded`. The operator gets the git commands; the stop ends by itself.
4. A published branch that is gone is not created again.
5. A push names the tip it expects, only when that tip is an ancestor of what is pushed.
6. `kb reauthor` refuses a rewritten remote, preview included.

**Rationale.** `origin/<branch>` was the only record of what was published, and the fetch that brings a rewrite
overwrites it; after it a removed commit and one never pushed look the same.

**Alternatives rejected.** Always stopping: every clean-up would block a KB with nothing to lose. Replaying only
the waiting commits by itself: one may have been made on a page that held the removed data and carry it again.
Accepting writes while stopped: they would sit on removed commits and be lost if the operator drops them, after
the agent was told "saved". Reading the reflog instead of a record: it expires and can be switched off. A command
to clear the stop: the way out is already one git command.

**Consequences.** On a busy KB the usual outcome of a rewrite is a stop, so rewrite while nobody writes. Every
server of the KB must run this. A remote emptied and expected to be refilled needs one push by hand. This is not
an erasure: git keeps the removed commits on the server until its own expiry.

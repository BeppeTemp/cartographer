---
topic: concurrency-git
amended_by: D-new-own-rebase-flag
---

# D100047 — a rebase the server started is undone, and only that one

**Decision.** Any failure of a rebase the server started is undone with `git rebase --abort`. It narrows
D155: the rebase is the server's when the open state's `orig-head` and `onto` are the commit the server
started from and the one it went onto. The running server holds them in memory; for the next start it
writes them to `cartographer-rebase` in the git dir. Every other rebase state is left alone and reported:
`kb_status` and `sync_status` say `failed` while it is there.

**Why.** A rebase left open detaches HEAD: accepted writes stop reaching the remote and later ones are
refused. git's text cannot say whether to undo (a failed object write, a locked `HEAD` and a killed git
word it differently), and a pid or a time proves nothing after a restart. The cost: a clone left open by
a server without the marker needs the operator.

**Alternatives rejected.**
- Abort on recognised error texts only: the case that was seen matched none.
- Abort whatever rebase is open: it may be the operator's.
- Delete the state directory: it may hold the only copy of an autostash.

**Consequences.** A new path that rebases goes through `RebaseOntoAutostash`, or writes the marker and
sets the KB's own-rebase flag: the flag keeps the lock-free status snapshot from calling the running
rebase a failure.

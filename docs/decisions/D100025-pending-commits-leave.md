---
topic: concurrency-git
amends: D76, D721
amended_by: D-new-rewritten-remote
---

# D100025 — The push-health refresher pushes the commits left behind

**Decision.** The push-health refresher, which already reads every mounted KB, schedules the push of a commit the remote lacks (`KB.RetryPush`). Over stdio, which has no refresher, `StartPushRetry` does it for the one KB served while the session lasts:

1. It does so from its first pass, so a restart pushes too.
2. A retry waits two minutes after a failed push and an hour after a refused one (protected branch, rule, identity, credential). A restart asks at once.
3. It schedules no push with a conflict open, a rebase in progress, unmerged paths or a failed commit as the last failure. A branch with no tracking ref counts as waiting until a push succeeds.
4. `failed` stays the state while a commit is waiting; a write whose push is queued adds `last_attempt_at` and says the error is of the previous push.
5. A failure with nothing left to push reads `clean`, unless the clone has unmerged paths or the failure was a commit.
6. Commits made by hand in the server's clone leave too.

**Why.** A push was scheduled only by a write, so after an outage or a stop a commit stayed on that machine until the next one, and was lost with the data folder. A refusal is asked again because whoever lifts it does so on the forge and the server is not told. A refusal repeated at every write must not look healthy, hence decision 4. The cost: a refused remote is contacted once an hour.

This replaces D721's rejection of a timer that retries a failed push: a write or `sync` may not come.

**Alternatives rejected.**

- Pushing from the background sync: it needs somebody to read the KB.
- A new state for a queued retry: the state is a contract of the answer.

**Consequences.** `RetryPush` reads local refs only and takes no git lock; `SyncOut` checks again under it. A server pushes the commits it holds after an upgrade.

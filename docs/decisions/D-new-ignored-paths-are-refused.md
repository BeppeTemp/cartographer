---
topic: data-plane
---

# D-new-ignored-paths-are-refused — A write git would leave out of its commit is refused

**Decision.** A write that creates a file at a path git ignores is refused as
`ignored_path` before the first file, by `kb.CheckCommittable` in the storage
layer. The server's `core.excludesFile` stays in force, and a tracked file is
never refused.

**Why.** "Saved" must mean committed: such a write was answered as done and
never reached the remote, a second server or a backup. The check comes first
because the restore of a failed write keeps ignored files (D1549). It costs one
git process per write, and a name a user's global rule matches cannot be used.

**Alternatives rejected.**

- Running the server with `core.excludesFile=` empty: `git add -A` would commit
  and push what the file protects, such as a `.env` or a key.
- A check after, or at, the commit: the file would already be on disk, and the
  restore keeps it.
- Asking with `--no-index` (`gitx.IgnoredPaths`): a tracked page under an ignored
  folder would become read-only, although git commits it.

**Consequences.** A new path that creates a file at a caller-chosen name without
going through the storage functions calls `CheckCommittable` before writing. A
page an earlier release did not commit is refused when written again, until the
rule changes.

---
topic: concurrency-git
amends: D173
amended_by: D-new-parallel-clones
---

# D100031 — A silent or changed remote concerns its own KB only

**Decision.** A bootstrap clone bounds the silence of its remote, never its duration.
Before the clone, `ls-remote` of HEAD has one minute to be answered; during it, git ends
an http(s) transfer that received nothing for five minutes, and ssh keep-alives end a
connection whose peer is gone in about one minute. A KB left out for its settings or its
name is listed as skipped, and a `kbs[].remote` that differs from the clone's origin is
logged.

1. The bound is on silence: a clone that moves is never killed. Five minutes and not one,
   because a proxy that buffers may pass nothing on while the forge packs.
2. The question before the clone looks at time only: any other failure is left to the
   clone, whose error has the cause and the remedy.
3. An operator's setting wins: either `GIT_HTTP_LOW_SPEED_*` variable, `http.lowSpeed*`
   in git config, or a `GIT_SSH_COMMAND` of theirs, is not touched.
4. The clones stay sequential and the KBs mount after all of them, so one silent remote
   costs one minute at each start.
5. A changed remote is said, not applied: the `WARN` names both remotes, normalized and
   without credentials, and the two ways out. Two spellings of one repository are the
   same remote; a local path is not compared. The exception: the line names no remote when
   one of the two holds a credential that redaction takes out with its `@` (an http(s)
   one), or cannot be parsed.
6. Refused settings and the reserved name are skipped KBs, with a reason that names no
   server path and `retrying` false. A KB dropped because its name is taken stays in the
   log only: that name is in the list, mounted.

**Why.** A remote that accepts the connection and never answers does not fail, so without
a limit every KB stayed unserved. The cost is one more round-trip per missing clone.

**Alternatives rejected.**

- A deadline on the clone: it would kill a large clone that is moving (D173).
- Re-pointing the origin of an existing clone: it could leave unpushed commits behind or
  meet another history.
- Serving each KB as soon as it is ready: rejected for the clones that run in parallel.

**Consequences.** Every clone of a configured remote asks `gitx.AwaitAnswer` first. A KB
whose settings are refused appears in `skipped_kbs`, so a client keeps its files instead
of removing them. No new setting.

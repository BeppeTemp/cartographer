---
topic: sync-provisioning
---

# D-new-requires-bin — A requirement on a program: `requires: bin:<name>`

**Decision.** `requires` takes `bin:<name>`. Like `env:` and `os:` it is judged
on the client alone, at every sync and status: `exec.LookPath` on the PATH of
that process. It is unverified on the server.

**Why.** A skill that ships a script needs an interpreter and otherwise installs
where it cannot run. The lookup only stats files, so nothing from a KB or a PATH
is executed; the price is that no version is checked. The name has its own class
(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`, no `..`), since the variable-name pattern
would refuse `python3.12`, `g++` and `7z`.

**Alternatives rejected.**

- Judging on the server: it does not know the client's machine.
- A version check: it would run the program.
- Fallback PATH directories: the agent's PATH is as short as the sync's, so the
  check would pass for a program the skill's script cannot run.
- Alternatives in one entry (`bin:a|b`): a list is an AND; a later grammar
  change if a skill needs it.
- Holding an installed artifact whose program a sync does not find: it would
  stay where it cannot run, and `env:` prunes it too.

**Consequences.** Any lookup error, `exec.ErrDot` included, is "not found": a
file in the directory a sync runs in never satisfies a requirement. A sync with
a thinner PATH prunes the artifact and a later full one restores it. A client
that predates the kind skips the artifact as `requires unreadable`, and an older
server refuses the write.

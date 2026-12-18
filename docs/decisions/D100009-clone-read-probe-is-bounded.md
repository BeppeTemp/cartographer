---
topic: client-configurator
amends: D2159
---

# D100009 — the "can the process list this directory" probe waits at most 10 seconds

**Decision.** `dirReadErr` (`internal/clientconfig/workspace.go`) runs its open and first read in a goroutine and waits at most 10 s; on expiry it returns an error that says there was no answer, that a macOS privacy prompt may be waiting (on macOS only; elsewhere an unreachable network or removable mount, #2874), and carries the access hint. Once one probe has timed out in the process, later ones wait 500 ms only. The goroutine closes the descriptor if the open answers late.

**Why.** On macOS an open under a protected folder can block on a consent prompt nobody answers; `sync` held the client lock for 16 minutes in that open (#2866). Bounding the probe itself gives `DeriveBindings`, `WorkspaceUnreadable` and `CheckWorkspaceRemote` the bound at once, and the clone is then reported as unreadable (#2105) while sync goes on. It costs a leaked goroutine until the prompt is answered, and a directory that is merely slow for over 10 s reads as unreadable.

**Alternatives rejected.** A timeout in `runSync` around the whole derivation: the other two callers stay unbounded. Skipping the probe: it is what keeps an unreadable clone from reading as a changed remote (#2105). The full timeout for every clone: N declared clones would cost N times 10 s.

**Consequences.** Any new caller of the probe gets the bound for free; a new way to touch a declared clone must go through it. No flag, JSON or exit code changes.

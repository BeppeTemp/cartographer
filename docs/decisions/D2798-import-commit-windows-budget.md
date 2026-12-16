---
topic: control-plane
amends: D2791
amended_by: D100001
---

# D2798 — The commit hold-time budget is 28 s on Windows

**Decision.** `TestImportCommitHoldTime` bounds one max-size `import_session` commit (125 operations, about 1 MiB) at 20 s on Linux and macOS and at 28 s on Windows. The session limits (125 operations, 1 MiB) stay.

**Why.** D2791 set the 20 s budget at two thirds of the 30 s advisory lock window (D155) from an estimated 6x Windows slowdown. The Windows runner measures 22-24 s for that commit, about 12x the build host: the failures are all on `test-windows`, and no production regression is shown. The property that matters is the commit holding the lock under the 30 s window, so Windows gets 28 s. The margin is thin (2 s); a Windows measurement near 28 s is a reason to reduce the commit's cost, not to raise the budget again.

**Alternatives rejected.**
- Halving the limits: it changes the documented contract (pages and bytes per session) to quiet a timing flake.
- One 28 s budget everywhere: the Linux and macOS legs would stop catching a slowdown of the commit.
- Skipping the test on Windows: the lock window is the property, and Windows is where it is tightest.

**Consequences.** D2791's "Limits, measured" paragraph states the 6x factor as an estimate; the Windows measurement is 12x. A change that makes the commit slower can pass on Linux and fail on Windows well before the lock window is crossed on Linux.

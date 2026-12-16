---
topic: control-plane
amends: D2798
---

# D100001 — The commit's hold time is bounded by counted work, not by Windows wall clock

**Decision.** `TestImportCommitHoldTime` bounds the max-size `import_session` commit by the work it does under the KB lock: at most 40 git runs through the counted runner (`gitx.RunCount`, which sees `runGitEnv` only, not the direct `exec` paths, and is process-global: the test is serial and the ceiling leaves a margin of 17 over the measured 23) and 8 graph validations (`k.GraphValidations`), where the commit measures 23 and 3 whatever the page count. The 20 s wall-clock budget stays on Linux and macOS and is dropped on Windows (D2798's 28 s).

**Why.** The hosted Windows runner measured the same commit at 7.3 s, 24 s, 34 s and 36 s: no step dominates (in the 7.3 s run: batch write 1.2 s, written-page lint 0.9 s, the gate's staging 1.6 s, its lint 1.0 s, the commit 1.7 s, each a handful of git processes or many small files under a scanner), so no budget near the 30 s lock window separates a regression from the runner. The regression the budget guards is a cost that grows with the pages (a graph validation per page, the shape `lintWrittenOnce` exists to avoid, or a counted git run per page): it shows as 125 or more of either count. The graph-validation bound is the one that catches the `lintWrittenOnce` regression; the git bound covers only the counted runner. Disabling `lintWrittenOnce` makes the test fail with 127 graph validations.

**Alternatives rejected.**
- A higher Windows budget: the fifth flake in a row moved, not fixed.
- A ratio to a small commit on the same runner: both sides carry the same noise, and a stall in one run breaks it.
- Making the production path cheaper: no single avoidable step dominates; the gate's and the commit's staging overlap, but merging them changes the gate's quarantine design (#2222) for a runner effect.

**Consequences.** The per-file disk cost is pinned by the batch sync test of `internal/kb`, not here. A commit that legitimately needs more git runs raises the ceiling with its own measurement.

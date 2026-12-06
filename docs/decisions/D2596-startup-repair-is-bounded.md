---
topic: control-plane
amends: D704
---

# D2596 — Background repairs share one process-wide limit

**Decision.** Every background repair run (the startup run, the daily heartbeat and the run after a pull, D355) takes a slot of one limiter owned by `MultiKBServer`, of max(1, NumCPU/2) slots; a run waiting for a slot gives up when its context ends. The first run of each KB waits the startup minute plus an offset derived from the KB's name over a 10 minute window. Repair on write, the write gate and `kb_repair` do not take a slot. A server without a limiter (stdio, tests) runs as before. No new setting: `maintenance.auto_repair` keeps its meaning and default.

**Why.** #2573: every KB waited the same minute and then started a whole-KB repair; with 300 KBs the server stalled for minutes and the memory peaked at several GB. D704's startup run assumed few KBs.

**Alternatives rejected.** A setting for the concurrency: the right value follows the machine. A random offset: not stable across restarts, so a test and an operator could not predict it. Limiting repair on write too: it is a caller's write, which must not wait behind a background queue.

**Consequences.** The first repair of the last KB can come late (up to the window plus the queue), acceptable with the daily heartbeat. The memory peak of a start with many KBs is measured again after this lands.

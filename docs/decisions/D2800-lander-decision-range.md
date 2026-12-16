---
topic: project-governance
amends: D672, D1706
---

# D2800 — The lander numbers pending decisions from a range apart from the issue counter

**Decision.** The lander gives a pending decision (`D-new-<slug>`) the number after the highest `D<n>` on the tree that is at or over `DECISION_BASE` (100000), or `DECISION_BASE` itself when the tree holds none. The newest issue or PR number no longer enters the numbering; the lander still reads it, once per train, and dies with the queue untouched when it has reached `DECISION_BASE`. A contributor's decision keeps `D<pr>-<slug>` (D672) and a numbered record already on `main` keeps its number.

**Why.** The lander numbered a train's decisions `FLOOR+1…FLOOR+k` above the newest issue or PR number, which are the numbers GitHub hands to the next PRs: a contributor opening #2789 after a train had taken D2789 to D2791 found its own name used, and `D-new-*` is refused on a contributor PR by `plan-gate`. Skipping the numbers of open PRs cannot work, as the colliding PR does not exist when the train composes. A disjoint range makes the collision impossible without coordination, and numbering needs no network read.

**Alternatives rejected.** The lander skips the numbers of open PRs that add a decision: the PR is opened after the train composed. A contributor keeps `D-new-<slug>` and the maintainer renumbers at squash-merge: it changes the contributor contract of D672 and `plan-gate`.

**Consequences.** Decisions the lander numbers from now on carry numbers from 100000 up, so a reader sees at once who numbered a record; numbers already on `main` stay. Nothing may assume a decision number has at most five digits (the index sorts them as integers). The counter reaching 100000 stops the lander until `DECISION_BASE` in `scripts/land.sh` is moved up.

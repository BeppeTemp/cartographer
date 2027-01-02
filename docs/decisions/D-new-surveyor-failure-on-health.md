---
topic: control-plane
amends: D1901, D2359, D1495
---

# D-new-surveyor-failure-on-health — A failing Surveyor is a field of the KB in /health

**Decision.** The server keeps the last outcome of each (KB, perimeter, task kind) in `surveyor-history.json`, and the KB entry of `/health` has a `surveyor` object while one is failing. `cartographer status` prints it, and the tray shows it with a dot on its icon. D1901 ("`/health` never reports a component") and D2359 (the file holds counters only) no longer hold for this; the precedent is the `push` object (D1981).

**Why.** A Surveyor launched with `--once` could fail at every run for weeks with nobody told: its last runs were never sent, and the server held runs in memory only.

- The field is present only while there is a problem, and only for an admin or whoever writes the whole KB; the server never says it left it out.
- A refused key shows at once; other errors after 3 failures in a row with no good run for 24 hours, measured at the last failed run, so quick failures do not become a warning by waiting.
- Every time is the server's receipt time.
- A code about the model ends only with a run in which the model answered. Such an unanswered good run does not move the last good run either, or a frequent poll would keep an unreachable model from ever showing.
- The key is KB, perimeter and task kind: replicas share it, two perimeters are kept apart and the oldest failure is shown.
- The file stays at version 1 with one more key: an older server renames aside an unknown version and would lose the counters.
- A task that did no work is reported as `skipped` or `budget_exhausted`, never `ok`: it must not end a series.
- An entry written by a principal that writes the whole KB is not changed, dropped or pushed out by one narrowed to part of it, which could otherwise silence a warning it cannot read. A narrowed Surveyor still reports its own.
- A KB unmounted live keeps its outcomes, as it keeps its counters.
- An unknown `state` shows nothing and an unknown `code` the general sentence.
- An error other than a refused key stops showing 14 days after the task's last run, so a removed Surveyor does not mark the icon for 90 days.
- The tray changes its icon by shape, a dot, and says what to do in its menu.

**Consequences.** A Surveyor that cannot start or reach the server still reports nothing; a removed perimeter keeps its warning for 14 days (90 for a refused key); two `prompt` tasks on one KB share an entry. An older server drops the last outcomes and keeps the counters.

**Rejected.** A route of its own (one more call per KB at every poll, D1495); deriving it from the pages (it sees feeds only); the tray reading the log or the scheduler of the machine (the Surveyor may be elsewhere, and a log can hold titles); telling every reader (they cannot act on it); a new file version; colour on the icon (a template image has none, D1482).

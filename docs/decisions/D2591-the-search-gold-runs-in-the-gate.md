---
topic: control-plane
---

# D2591 — The search gold is a generated KB with floors held in the test

**Decision.** A ranking gold runs in `go test ./...`: a KB generated in code from a fixed seed, five
typed phrasings per page, asked through the real `search` and `graph_context` tools on the
in-memory and SQLite backends, scored by recall@10 and MRR per tool, backend and type. The floors
are constants of the test (`goldFloors`), proposed from a report-mode run and confirmed by the
maintainer; they change only by an edit in review.

**Why.** The quality bench uses a private KB and cannot enter the repository, so no CI run noticed
a ranking regression. The docs eval needs every question to pass and its corpus is the product's
pages, which a docs edit moves. A generated corpus has no file to maintain and no private data,
and its determinism is tested.

**Alternatives rejected.** A fixture from `internal/testkbs`: its themes and sizes change for the
Atlas and would shift ranks silently. A copy of a private KB: not publishable. Floors of
"every case passes": one tie-break change would fail the gate with no signal of drift. Floors read
from a file: a floor would move without a visible review of the number.

**Consequences.** A case that fails is a regression to look at, never removed or excepted. The
first measurement was 1.00 on every key, so each floor is the proposed margin below it (recall
0.98, MRR 0.97); a floor that sits at the margin of a perfect score only notices a real drop. A
change of the generator reruns the report mode and edits the floors in the same review.

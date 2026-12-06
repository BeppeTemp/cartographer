---
topic: transport-auth
---

# D2598 — every derived view is compared with the KB without the pages the reader cannot read

**Decision.** One table-driven test sends the same request, as a map-narrowed and
a type-narrowed reader, to a KB with the hidden pages and to the same KB without
them, and requires equal status and bytes. A guard fails on any route of
`apiRoutes` or read-only tool that is neither a row nor an exemption with a reason.
On the SQLite/FTS5 backend a search-like answer must carry the same set of hits
(each with the same fields) and the same value of every other field, but not their
order: ranking order is a property of the backend. A row that fails is a defect of
the view, fixed in its own change, never exempted.

**Why.** D118 and D249 forbid any trace of a hidden page (id, title, count, rank,
degree, cursor, revision), but each view was checked by hand and a new route or
tool arrived with no check. Comparing two worlds needs no hand-written expectation.
The cost is a fixture with fixed commit dates and no link from a visible page to a
hidden one (in the world without it that link would be a broken link the reader
rightly sees).

**Alternatives rejected.** A test per view: nothing ties a new view to it. Byte
equality on FTS5: it would pin the ranking of a backend. Exempting a failing row:
it hides the defect the test exists to find.

**Consequences.** A new read route or tool needs a row or an exemption. Archived
pages, read-only artifacts, `NoSecrets` and journals are not covered; no row claims
them. `classifiedLater` holds only what waits for a change outside the test.

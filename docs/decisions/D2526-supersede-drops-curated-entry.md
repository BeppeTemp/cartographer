---
topic: control-plane
---

# D2526 — supersede removes the retired page's line from its map's curated index

> Extends [D1768](D1768-delete-drops-index-entry.md): the removal that `concept_delete` makes of the deleted page's line is made by `supersede` for the page it retires. Also extends [D344](D344-concept-archive-retires-a-page-in-one-commit.md) (`concept_archive` drops the entry), [D366](D366-three-doctor-only-checks-gain-their-mechanical-part.md) (the repair of `index_lists_retired`), [D826](D826-retired-concepts-get-no-index-or-orphan-instruction.md) and [D883](D883-concept-archive-refuses-a-superseded-page.md) (a superseded page cannot be archived, so `supersede` is the only retirement path without the removal).

**Decision.** `supersede` removes, in the same commit, the entry of the superseded (source) page from the curated `index.md` of its map, with the code `concept_delete` uses (`dropDeletedEntry`, over `removeCuratedEntry`): the line whose only link is the page, with the lines that continue it. The text answer ends with a `curated_indexes:` JSON array of notes when the call touched or declined to touch an index. A generated index is left to the server, and a token that may not rewrite the index leaves it and says so. A failed index edit is a note, not an error: the supersede stands. Input schema, lint and the on-disk format are unchanged.

**Why.** `index_lists_retired` counts `superseded` as retired (D826) and is not a write-path check, so the line stayed until the background repair (D366) dropped it: a KB that followed the documented path to retire a page was left with a finding, which `make usage-test` task `06_cleanup` saw at once (#2512). `concept_archive` and `concept_delete` already leave no such line.

**Alternatives rejected.**
- Reporting the finding and its fix in the response only: the KB stays dirty until the agent acts, and it contradicts the rule that this check is not a write-path check.
- Exempting `superseded` from `index_lists_retired`: contradicts D344 and D826.
- Changing the `06_cleanup` task: it would stop testing the documented path.
- Dropping a line that cites the page beside other concepts: that is prose the operator wrote. It is kept and the note says so.

**Consequences.** A supersede commit may touch the map's `index.md`. The result of `supersede` stays text: `curated_indexes:` comes before `findings:` and `repaired:`. The removal stays shared with `concept_delete`: a change to what a note says changes both.

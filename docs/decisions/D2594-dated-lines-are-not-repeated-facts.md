---
topic: control-plane
---

# D2594 — A dated list item is not a repeated fact

**Decision.** `repeated_fact` and the write-time advice skip a list item whose text opens with an ISO date (`- 2026-12-03: ...`, also `*`, `+`, `1.`, `1)`). It is a shape rule on the whitespace-normalised line, whatever the section is called. Table rows and prose that only mention a date are still compared.

**Why.** #2565: a bulk change writes the same dated line in the history section of every page it touches. The line is that page's own record, not a fact one page owns; it cannot be linked away without losing the page's history, so the item could never be closed. This is the reasoning of D2086 for a page's status lines.

**Alternatives rejected.** A Map contract key naming history sections: a new contract key and a plan. Requiring a wiki-link on the line: a history line without a link would stay unclosable. A heading or phrase list: wording is the KB's own.

**Consequences.** A genuine fact written as a dated list item on 3 or more pages is no longer reported. The review and the write-time advice stay in agreement because both read `factEntries`.

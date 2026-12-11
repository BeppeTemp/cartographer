---
topic: control-plane
---

# D2743 — a sibling KB that cannot be inspected leaves the others' relations available

**Decision.** The reverse scan behind `dependents` and `contained_by` (`reverseEdgesFor`) skips a mounted KB whose read fails, as `AncestorChain` does, and `kb_status` says so with `relations_partial: true` and `relations_skipped` (a count). `hierarchyOf`, the guide's `sits under`, is isolated the same way. A failure of the KB's own relations still answers `relations_unavailable`.

**Why.** One KB with no `origin/HEAD` or a broken clone made every other KB's relations unavailable and dropped the guide's `sits under` lines, although nothing was wrong with them (#2738). The list is a lower bound, so silence would be a lie of its own: the flag says it may be short. The count never names a KB: the skipped ones are KBs the caller reads whole, but a name has no use for the reader and the field stays as safe as the rest.

**Alternatives rejected.** Keep the error: couples every KB to the health of all the others. Skip silently: a short `dependents` would read as "no dependents". Name the skipped KBs: leaks a roster for no gain; the cause is in the server log.

**Consequences.** A reader of `dependents` or `contained_by` checks `relations_partial`; the count is of distinct skipped siblings across both scans. The guide's hierarchy lines (`hierarchyOf`) may be short with no marker: `kb_status` is where partiality is reported. The Atlas routes (`/kbs`, `kb-map`) are unchanged: they read each KB's own relations, not the reverse scan.

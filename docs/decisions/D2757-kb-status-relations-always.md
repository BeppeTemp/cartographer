---
topic: control-plane
amends: D2600
---

# D2757 — kb_status always carries `relations` for a whole reader

**Decision.** `kb_status` carries `relations` whenever the caller reads the KB whole, with empty arrays when there is nothing to show; it amends [D2600](D2600-kb-relations-agents.md), which omitted the key for a KB with no declared relation and no dependent. `contains.unresolved` gains the reason `read_failed`: a contained KB whose origin cannot be read is isolated to its own item, and the parent, its other items and the `contained_by` of the healthy children still resolve. The `/kbs` rows and `sync_pull` keep their own rules (the rows omit `relations` and `contains` when nothing is declared; `sync_pull` always carries `relations`). `relations_unavailable` is unchanged: a failure of the KB's own sources is still unavailable, never an empty value.

**Why.** With the reverse scans of D2743 skipping a KB that cannot be inspected, a healthy KB answered `relations_partial` with no `relations` at all, so "partial" had nothing to qualify and an absent key could mean either "nothing" or "skipped". An always-present key is the rule of `kb_status` (never empty-as-absent). And one unreadable contained KB failed the whole parent's resolution, so the parent was skipped by every sibling's `contained_by` scan: one damaged clone hid the hierarchy of the healthy ones. A target the caller reads only in part stays a leaf (its origin is not compared), so `read_failed` is never a way to probe a KB the caller cannot read whole.

**Alternatives rejected.** Emitting `relations` only when a scan skipped something: the key would still appear and vanish with the state of other KBs. Failing the parent on an unreadable child (the previous behaviour): it spreads one KB's damage. Reporting an unreadable child as `not_mounted`: it hides a repairable fault behind a state that means "not served here". Isolating a failure of the parent's own settings: that is the KB's own failure and stays `relations_unavailable`.

**Consequences.** A client that tested for the absence of `relations` to mean "no relations" reads the empty arrays instead. `read_failed` is a `contains` reason only (`depends_on` still fails whole on a target's origin read). The lint walk and `kb.Descendants` follow the same per-item rule.

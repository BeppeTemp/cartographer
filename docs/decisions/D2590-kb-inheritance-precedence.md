---
topic: sync-provisioning
---

# D2590 — Along a lineage the nearest KB wins a same-named artifact, and unrelated KBs still collide

**Decision.** When two KBs of one projection declare a skill of the same name, the one that depends on the other wins and the other is shadowed: X wins over Y only if Y is an ancestor of X, read from the `parents` of the `inheritance` field each pulled KB's `sync_pull` reports (the KB itself wins over its entries). Two KBs neither of which is the other's ancestor collide as before (D171), whatever their depth. The step runs once between the narrowing of a projection (after `artifacts: false`, so an opted-out KB shadows nothing) and the strict merge, for `sync`, `status`, `client bind` and `doctor` alike (`provisioning.ResolveInheritance`, then `mergeAcrossPlugins`); `MergeArtifactsStrict` stays as D171 wrote it. Each shadowed artifact is named, with the KB that shadowed it, among the issues of `sync` and `status`. Only skills are shadowed: an agent, a hook or an MCP descriptor claimed by two KBs of a lineage stays a collision, because nothing that runs code is replaced silently. A server that sends no `inheritance` gives no precedence, so D171 holds with it.

**Why.** Along a lineage an override is the point: a child KB that redefines its parent's skill would otherwise make every projection holding both refuse to sync, and the lineage binding (D2397-D2400) binds the whole closure "as if by hand", so every override became a refusal. The depth is not the rule: in a diamond, depth would let two unrelated KBs override each other by accident of their distance. The chain is the server's, not the client's: the client never walks `depends_on`, so a KB it cannot read still orders correctly.

**Alternatives rejected.**

- *The smaller depth from the bound KB decides.* Siblings of a diamond at different depths would shadow each other silently, which is what D171 refuses.
- *Resolve inside `MergeArtifactsStrict`.* The strict merge is also what refuses two unrelated KBs and it knows no order; D171's "two functions" stay, and the merge sees only what is left.
- *Drop the shadowed artifact without saying so.* A name that installs another KB's content must be visible where the run's issues are.

**Consequences.** It amends D171: a KB and an ancestor of it no longer collide. A bundle or plugin artifact is never dropped by precedence. A pull answered with `inheritance_unavailable` is a failed pull of that KB, whose projections keep their state; a projected artifact is accepted only inside a projected chain entry of a pulled KB, with source `kb:<entry>`, and anything else fails that pull. Directives and locks, and the order of the regions of the block, follow in a later change.

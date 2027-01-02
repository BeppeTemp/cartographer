---
topic: control-plane
amended_by: D-new-kb-tree-clone
---

# D2582 — a parent KB declares the KBs it contains, as a grouping only

**Decision.** A KB's own `settings.yaml` accepts `contains: [{name, remote}]`, the KBs it groups, with the item shape and the validation of `depends_on` (a malformed item is ignored and reported, a duplicate name or a non-list value is a finding). Like `depends_on` and `branch` it is read only from the remote's default branch. It is a grouping only: nothing is fetched, bound, routed or inherited because of it, so it is not part of sync_pull's `relations` nor of the provisioning contract. A KB contained by two parents is allowed, and a child cannot refuse being contained: the parent's declaration is enough, because `contains` has no effect on the child.

**Why.** `depends_on` is declared by the child and means "I need that KB": sync brings the dependency along. A grouping that is not a need (a work KB above project KBs) cannot be written with it without editing every shared child, which would pull the parent into every teammate's sync. The parent declares what it contains instead, and because the key binds nothing it costs a reader nothing but the file it already reads.

**Alternatives rejected.**
- A child-side key: edits every shared child and turns a grouping into a need.
- Carrying `contains` in sync_pull: the client binds from `relations`, so it would fetch what is only grouped.
- A child-side opt-out: there is nothing to refuse, the remote guard and the caller's read rights already stop a name from probing.

**Consequences.** `contains` must never enter a binding path: sync_pull, `ResolveRelations` and the contract stay `depends_on` only. The two readers (`KB.Relations`, `KB.Contains`) share one memoized git read.

**Read side.** The `contains` of a KB is resolved per caller with the rules of a dependency and shown where the relations are shown for display: the `/kbs` rows (`contains`) and `GET /kb-map` (`contains` pairs, from the parent to the contained KB). An unreadable or unmounted contained KB answers the same, and a failed read is the existing `relations_unavailable` flag, never "contains nothing". A cycle is the lint finding `kb_contains_cycle`, never an error. The Atlas KB map switches as a whole: when the server reports any `contains` pair it draws the containment tree for every KB, with the dependencies as chips over it; with none it draws the dependency tree as before.

**Open.** Two decision records of the same day disagree on what the key is for: one says the organisational hierarchy is declared by the parent with `contains`, the other that it belongs to a future KB registry and `contains` serves a personal grouping. This decision takes neither side: the key only groups, and nothing here pre-empts a registry. The tension stays open by the maintainer's decision.

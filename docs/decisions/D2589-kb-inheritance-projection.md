---
topic: sync-provisioning
---

# D2589 — An ancestor consents to project its rules and marked skills, and `sync_pull` carries them in `inheritance`

**Decision.** A KB declares `descent: projected` in its `settings.yaml` (default `full`, read from the default branch like `depends_on`) to consent to its rules and marked skills reaching the readers of a descendant who cannot read it. `sync_pull` carries the chain in a field `inheritance`, `{"ancestors": [{"name", "mode", "parents", "artifacts"}]}`, always present like `relations` (empty when the KB has none), with `artifacts` only on a `projected` entry. A projection is the ancestor's `instructions` artifact in the brief rendering (`generateProjectedInstructions`) and its skills marked `inherit: true` in `SKILL.md` (`contract.InheritOf`), signed with the ancestor's own key (`Deps.SignerFor`), and nothing else: never an agent, hook, MCP descriptor, page, archive, count or issue. The `revision` of `sync_pull` and `sync_check` covers the projected artifacts (`contract.RevisionWith`, one helper) and equals the manifest's own when there are none.

**Why.** A KB read in part must not learn what an unreadable ancestor holds because someone wrote `depends_on` on it: the consent belongs to the ancestor. What is projected is what the ancestor chose to mark, so an unreadable KB discloses only what it marks. The artifacts go inside the chain entry because a top-level `artifacts` entry of another source is refused by the client (`pullTarget`), and an older client ignores the field. The signature is the ancestor's so the client verifies and approves it as that KB's own (D138, D1141) and the pulled KB cannot forge it.

**Alternatives rejected.**

- *Always project to a descendant's non-readers.* Whoever declares `depends_on` would show another KB's rules; the ancestor must opt in.
- *Projected artifacts in the top-level `artifacts`.* The client refuses a source that is neither the bundle nor the pulled KB, and an older client would install them as the pulled KB's own.
- *Sign with the pulled KB's key.* The projection would pass for that KB's own content and break the provenance stamp.
- *Report the issues of the ancestor's build.* One line could name an unmarked skill, an agent or a hook the caller must not learn of.

**Consequences.** A chain that cannot be read is `inheritance_unavailable: true` with one fixed line in `issues`, never an empty chain, and the artifacts of the KB are still served. A failure of a KB the caller cannot read only leaves it out of the chain (`kb.AncestorChain`). It amends D1097 (the guide of an unreadable ancestor reaches the session through the descendant) and D2399 (an ancestor's rules can reach a reader who does not read it, only with its consent), and keeps D1096: a KB the caller cannot read and that does not project answers like one that is not mounted. The client consumes the field in a later change; until then it is ignored.

---
topic: sync-provisioning
---

# D2593 — A trade KB reaches every bound folder at the lowest rank

**Decision.** `knowledge_bases.<kb>.trade: true` (`client kb <kb> --trade=true`) declares the KB the person's trade: the knowledge that goes with them to every folder they work in. It is exclusive with `transversal` on one KB (`SetKBTrade` and `client kb` refuse the pair, the file is a load error). A trade KB rides the transversal plumbing (`DeclaredTransversalKBs` counts it): it is pulled in the same round, its instructions reach the user-level block of a provider in workspace scope, the bridge names it read-only in every scope, and a server that cannot mount it holds it like any other (D2410, the held KBs). Unlike a transversal KB it also brings its non-instruction artifacts to every folder projection `projectionsFor` builds (`tradeFor`: a bound workspace or one of its worktrees; an unbound folder gets the trade KB's instructions and read access, not its artifacts), at the lowest rank: every KB of the place wins over it (`precedenceFor`), so a skill name or a directive the two share is the place's and the trade KB is never refused for it. The axis is active in workspace scope only.

**Why.** A person's own craft (how they write a commit, review, plan) belongs to every repository they work in, not to one binding, and binding it by hand to each folder repeats it. D2410's transversal KB already carries instructions everywhere but ties its artifacts to a binding; a trade KB is the case where the artifacts travel too, and where it must never override or collide with what the folder's own KBs say.

**Alternatives rejected.**

- *`transversal` with artifacts.* It would change what D2410 promised to everyone who declared a transversal KB.
- *A trade KB ranked with the place.* Two KBs that share a skill name would refuse the sync; the lowest rank makes the place's name win with nothing to resolve.

**Consequences.** Adds one option to the client file and one flag to `client kb`; the key is in the settings schema. Nothing changes for a client with no trade KB. Defaults and a hook for a KB kind that declares itself a trade KB stay out of this change.

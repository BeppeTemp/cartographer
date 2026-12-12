---
topic: sync-provisioning
---

# D2768 — a binding's exclude also withholds a trade or transversal KB from its folder

**Decision.** `exclude` of an explicit workspace binding removes, besides the KBs that came by lineage, the declared trade (D2593) and transversal (D2410) KBs it names, for that binding's folder only. The folder's projection carries none of the excluded trade KB's artifacts, and the bridge session of the folder names it neither in `kbs=` nor in `readonly=`. An `exclude` entry that matches no lineage, trade or transversal KB of the binding is a `sync` warning, never a failure.

**Why.** A trade or transversal KB reached every folder with no way to keep it out of one, so people bound ancestors and siblings by hand and mixed clients. The binding already holds the folder's decisions on this machine and `exclude` already means "never this KB here", so widening its meaning needs no new key and no change to a KB. The user-level instructions block is written once for every folder and cannot be per folder: it stays as it is. The cost is that an excluded KB's instructions are still read from the user-level block.

**Alternatives rejected.** A new key per kind (`no_trade`, `no_transversal`): two keys for one intent, and a person would have to know which kind a KB is. The provider-level `exclude`: trade and transversal KBs exist only in workspace scope and are never added to a provider binding, so it has nothing to remove. Silently ignoring an unmatched entry: a typo would withhold nothing and say nothing.

**Consequences.** Amends D2400 ("`exclude` removes only KBs that came by lineage" becomes: it also removes trade and transversal KBs), D2593 and D2410 (a binding can withhold the KB from its folder; the user-level block is outside any folder). `--exclude` is no longer a usage error with `--no-lineage` or `--no-kb` on `workspace bind` (`connect` and `client bind` keep their checks, lineage only). In a client-roots session a trade or transversal KB is withheld only when every resolved binding excludes it. A derived binding has no `exclude`, so derived folders are unchanged.

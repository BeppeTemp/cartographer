---
topic: sync-provisioning
amends: D1019
---

# D-new-derived-binding-consent — A repository a KB declares is applied after the operator accepts it

**Decision.** A repository derived from a KB's `paths.yaml` (D1019) is only a candidate until the operator runs
`cartographer workspace accept <path>`. Until then `sync` projects nothing into it and prints the pending path with
the declaring KB, the remote and the accept command; the KBs that would come along by lineage are named at accept
time and are added to the binding only once it is accepted. The consent is client state (`workspace-consent.json`
beside `workspace-derived.json`, never in a KB) and exact on KB, canonical path and remote: a change of any of the
three makes the binding pending again. Accept records what was listed to the operator, with the dependency KBs that were listed with it; anything declared or added since is pending again. An explicit binding (`workspace bind`, `.cartographer.yaml`) needs no consent
and still wins on its path.

**Why.** `paths.yaml` is unsigned content a KB writer controls, and the derivation chose, from it, which clone on
the machine receives skills, agents and hook registrations, in an unattended sync. The remote guard proves the clone
is the repository the KB names, not that the operator wants the KB there. Consent moves that choice to the operator.
It costs one command per derived repository, once, and a pending state to show in `sync`, `status` and `workspace list`.

**Alternatives rejected.** Consent per provider: the question is whether this KB may write into this clone, not which
client reads it. Consent in `.cartographer.yaml`: it would make the user's file a target of every sync. Auto-accept
for a path an earlier version already derived: it would grant, unseen, exactly what the change closes; `accept
--all-pending` is the explicit, non-interactive path for CI. Deleting what an earlier sync projected into a
path that is pending for lack of consent (after a reject, or a new declared remote the clone matches): it would remove
files the user may have edited; they stay and are no longer updated. A clone whose origin no longer matches the declared
remote is not derived (the D1019 guard) and is pruned as before; its consent stays tied to the old remote.

**Consequences.** A derived binding stored by an earlier version is pending once after upgrade and needs one accept.
A new `repos:` declaration, a new declared remote, a moved clone, a renamed KB or an unmounted one needs it again. Lineage
never widens a pending binding. Anything that adds a way to bind a path from KB content has to go through the same
consent.

---
topic: control-plane
---

# D2735 — kb_status shows the contained KBs that do not resolve, and origin HEAD is set where Cartographer creates the default branch

**Decision.** `kb_status.relations.contains` is an object `{resolved, unresolved}`, the shape of `depends_on` (an unresolved item carries `name`, `remote` and `reason`, as the `/kbs` rows show it to the same reader). When Cartographer itself creates the remote's default branch (the first push of `kb create --remote`, `kb attach` or the first push to an empty remote), it sets `refs/remotes/origin/HEAD` to that branch (`git remote set-head`, local, best effort).

**Why.** The 0.32 candidate listed only the resolved children, so a reader of a parent could not see a `not_mounted` or `remote_mismatch` entry that `/kbs` shows; no stable release has the field, so the list becomes an object before the release. A KB created on an empty remote had no origin HEAD until a later sync's `ls-remote`, and `relationsRef` refuses to guess, so that one KB made every other KB's `kb_status` answer `relations_unavailable: no_origin_head` on its first call. The branch just pushed is not a guess.

**Alternatives rejected.**
- Keep `contains` a list and add a sibling `contains_unresolved`: two shapes for one concept in one object.
- Let `relationsRef` fall back to the local branch when origin HEAD is missing: it would guess, and a wrong guess shows another branch's settings.
- Set the head on every push: a push to a non-empty remote or an orphan branch beside another default would point it at a branch that is not the default.

**Consequences.** A reader of the 0.32 candidate's `contains` list must read `contains.resolved`. Any new place that creates a remote's default branch sets origin HEAD with `gitx.SetRemoteHead`.

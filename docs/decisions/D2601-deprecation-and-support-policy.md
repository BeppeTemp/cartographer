---
topic: control-plane
---

# D2601 — A closed list of contracts, one minor of notice, the latest minor supported

**Decision.** From the release that ships `docs/deprecation.md` on, a closed list of public contracts is retired only through a deprecation: marked deprecated in minor N, removed no earlier than N+1. Only the latest minor receives fixes, and an install on N-1 upgrades to N with no manual step beyond the documented ones. Everything off the list is not a contract and may change in any minor. The list, the rule and the announcement are `docs/deprecation.md`.

**Why.** The promises were scattered: the pre-1.0 sentence of `CONTRIBUTING.md` (any 0.x minor may break), the tiers of `docs/api.md`, the per-release notes of `docs/deployment.md` and one line of the policy file. An operator or a plugin author could not tell what counts as a contract, how much notice a removal gets, or whether the previous minor upgrades. A closed list is checkable and costs the project a stated commitment: a removal now takes two releases, and a change to a listed surface has to be written as a deprecation.

**Alternatives rejected.** A notice of two minors (a longer wait for every removal, for a project that releases often and has one maintainer). A calendar-only notice (a release cadence that changes makes it mean something else). Fixes for both the latest and the previous minor (a second line to patch and test). Applying the policy from 1.0 only (the contracts people build against exist now). An open list ("everything documented"): prose and output texts are documented too, and cannot be frozen.

**Consequences.** Applies from the release that ships the page and retroactively to nothing. The pre-1.0 sentence of `CONTRIBUTING.md` stays for what is not on the list and points to the page for the list. A removal of a listed surface needs a deprecation entry in the release before it, in the docs, the changelog, the upgrade notes; the `deprecated` marker of the OpenAPI document and the tool descriptions does not exist yet, and the first deprecation adds it. A change to the list is a new decision.

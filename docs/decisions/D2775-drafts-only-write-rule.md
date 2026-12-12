---
topic: transport-auth
---

# D2775 — A write rule limited to pages whose status is draft

**Decision.** A role rule can carry `writes: drafts` (compiled to `auth.Permission.DraftsOnly`): a narrower allow, like `artifacts: r` and `secrets: none`, that limits the rule's write to pages whose status is exactly the string `draft`. Every caller of `Allows`, `AllowsCollection`, `AllowsWholeKB`, `AllowsArtifactWrite` and `AllowsSecrets` ignores such a rule for a write; only `WriteMatch` and `HoldsDraftsOnlyWrite` see it, and the caller that reads the page status decides.

**Why.** The wanted token drafts pages for a person to review and can never promote one. Status is a property of the stored page, which the auth package does not read, so the rule has to be a flag the status-reading caller consults. A narrower allow keeps the union semantics (no deny rules exist): a second rule of the token without the key restores the full write for what it matches. Ignoring the flag in every existing helper is fail-closed: a caller written before the key existed can never be widened by it.

**Alternatives rejected.**
- A deny rule on non-draft pages: permissions are unioned and there are no denies; adding one would make evaluation order-dependent.
- Matching `bozza` or a case-insensitive `draft`: lint treats `draft` and `bozza` as one status family, but a security rule that guessed would admit a page nobody meant as a draft; the rule matches the exact string.
- Letting a proxy token's role carry the key: that policy is the ceiling of every person behind the proxy, applied per KB, and a status-scoped ceiling does not bound a whole-KB group role, so startup refuses it; `Clamp` under such a ceiling yields a read-only person anyway.

**Consequences.** A page with no `status`, a status other than exactly `draft`, or a frontmatter that does not parse is not a draft. The server itself sets `status: degraded` on a page in conflict (`MarkDegraded`), so a draft can leave the rule without the token's action. A new helper that decides a write by rule must go through `WriteMatch`, not through the helpers above, if it is to admit a drafts-only rule. Plugin roles do not get the key.

**Enforcement on pages.** `authorizeShaped` admits a drafts-only rule only for the tools of `draftsWriteTools` (`concept_new`, `concept_write`, `concept_patch`, `concept_batch`, `concept_delete`), through `allowedWrite`; every other tool keeps `allowedID`, which ignores the rule, so it stays closed. The same function runs again under the git lock, so the status is the post-sync one. A creation, or a full write, must propose the string `draft`; a patch is fail-closed on any mention of a key that trims and case-folds to `status`, because the gate cannot simulate the patch merge. An exact page outside the perimeter of the rule stays `not found`; `drafts_only` is answered only inside it. A page that exists but cannot be read is never a creation (absence is `ErrNotFound`, not an empty facet).

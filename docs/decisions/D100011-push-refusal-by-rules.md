---
topic: concurrency-git
amends: D1063, D2157
---

# D100011 — A declined push is worded as a protected branch only when the remote's reason names one

**Decision.** A push refused by a hook is worded as a protected branch only when the remote's own reason
lines name one (`gitx.NamesProtectedBranch`: GH006, the whole word "protected" in a `remote:` line or in the
parenthesis of a `! [remote rejected]` line). Any other decline, with a reason of its own that names none
(`author not a member: …`) or with none, is reported as a refusal by the remote's own rules: the reason is
quoted and both ways out are named, `cartographer kb reauthor <kb>` when the rule is about the author
(the operator's text; a non-operator reader is told to ask the server's operator) and the forge's branch
protection otherwise. The server's sync error (`*kb.ErrProtectedBranch`, same type) and the `kb create`
first-push hint share that one classification.

**Why.** D1063 and D2157 settled that an identity refusal is never reported as a protected branch, but a
hook text that is neither recognised as identity nor says "protected" still fell into the protected-branch
wording and sent the author to the forge's settings, never naming `kb reauthor` (#2875).

**Alternatives rejected.** A substring test over the whole output: git's `To <url>` line and ref names carry
"protected" and brought the defect back. Adding every hook phrase to the identity classifier: the forges'
wordings are open-ended, so the unrecognised case needs a neutral wording that names both causes.

**Consequences.** The error type keeps its name and `errors.As` contract; only its text varies. A new
forge phrase for a protection that is not matched shows as a rules refusal, which still names the branch
protection as a way out.

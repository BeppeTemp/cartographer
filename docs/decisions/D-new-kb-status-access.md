---
topic: control-plane
---

# D-new-kb-status-access — `kb_status` says what the caller may do on the KB

**Decision.** `kb_status` carries an `access` object for the calling principal,
`{read, write, secrets, artifacts}`, built from the `auth.Policy` helpers the
dispatch gate decides by. A rule narrowed to Maps, journals, types or drafts is
listed as an area. A caller who does not read the whole KB may call `kb_status`
and gets `{kb, access}` only.

**Why.** An agent learned its limits from refusals, although `kb_status` is
where it already looks for the state of a KB (D151). Reading the gate's own
helpers, at call time, keeps the answer and the gate from drifting. The callers
with the most to learn are the scoped ones, which the whole-KB class refused;
the other totals of `kb_status` count the whole KB, so they get none of them.
The cost: a new permission flag or gate helper has to be added to `accessFor`
and to the agreement test.

**The connection's limit.** `access=read`, `access=read-min` and `readonly`
refuse writes at the routed level, which the KB's handler does not see, so the
routed handler narrows `access` after the call, per request and never on the
cached view. It and the routed authorizer ask one function
(`sessionWriteDenial`), so `limited` is the code a real write gets.

**Alternatives rejected.**
- A copy of the token's rules: discloses the shape of the role.
- A list of callable tools: the tool list already says it, and a plugin tool's
  class is its registration's.
- A top-level `drafts_only` flag: wrong when rules are mixed; `drafts` is a key
  of the area.
- A new tool for the scoped caller: its cost in the tool budget and the agent
  profile is larger than one branch of a handler.
- The full answer computed on the readable part: a second feature.

**Consequences.** The answer names only the caller's own rights on the KB asked:
no other principal, role name, token id or KB. A Map or type a rule names is
reported as written even if it does not exist yet, because the gate allows a
write there. `kb_status` is the one whole-KB tool a scoped caller passes the
gate for, so anything added to its handler after the early return is closed to
that caller, and anything added before it is not.

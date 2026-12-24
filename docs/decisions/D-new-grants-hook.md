---
topic: control-plane
amends: D1971
---

# D-new-grants-hook — A grants hook supplies permissions, under the proxy token's ceiling

**Decision.** A `grants` hook, and the group-name convention
`<prefix><kb>[/<map>]:<r|rw>`, say which KBs a person behind a `proxy: true` token may read or
write. Their permissions are unioned with the `group_roles` mapping and clamped by the proxy
token. A grant carries content access only: no secrets, no artifact writes, no journal or type
selector. A failed lookup leaves exactly the static policy, and an expired answer is never
served in its place.

**Why.** Declaring every group and KB in the server config needs an edit and a reload for each
new KB; forge groups or an IdP already know who may see what. This amends D1971's rejection of
hook-supplied roles and the rule that a hook only supplies input or a deny: the exception is
bounded by what the operator gave the proxy. The cost is that a compromised hook can give any
person anything the proxy token holds, short of secrets and artifacts, and that a revoke waits
for the grants cache plus the identity cache.

**Alternatives rejected.** Grants for plain tokens: they have no external identity. Falling
back to the proxy token's scopes: they are the ceiling, so that widens a person. Serving a
stale answer while the hook is down: a revoke would have no bound. `fail_open`: there is
nothing to open to. A forge bridge in core: the convention covers the local case, a bridge
belongs outside.

**Consequences.** `fail_closed` on this point means no external grants, never a `503`. The
cache key is the token id, the user and the sorted groups; the request's `peer` is not part of
it, so a hook must not decide on it. An operator who wants more than content access writes a
static role. Removing the hook entry and `group_grants` restores the previous behaviour.

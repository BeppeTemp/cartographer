# Identity hook and grants: what an external system says about a person

Both apply only to a person behind a `proxy: true` token ([transport-auth](transport-auth.md) §Identity and audit
boundaries), and neither can exceed that token.

## Identity hook

An `identity` hook (`hooks:` in `deployment.md`; one at most, and `auth.proxy_identity` must be set)
lets an external system name the person. It is asked only for a request on a `proxy: true` token from a trusted peer
whose user header carries an identity, never for an unauthenticated or public path. The body carries `peer`,
`token_id`, `headers` (the names listed in the entry's `headers`) and `proxy_identity` (the user and groups the header
named). It answers `{"user": ..., "groups": [...]}`, which replaces the header identity, or no opinion, which keeps it.
The answer is only names: the group map and the clamp by the proxy token then run as for a header, so the hook can
never exceed the token, and the same limits apply (a violation is a `400`). The answer is cached for `cache_ttl`
(default `60s`, 4096 entries) under a key made of the token id, the header identity and the listed header values; a
failed call is not cached and the hook's circuit breaker bounds a hook that is down. A failure (including an answer that
does not parse) under `fail_open` keeps the header identity; under `fail_closed` it is a `503` with `Retry-After: 30`. A
`deny` answer is a `403`; a `dry_run` hook is only observed. The `Retry-After` is the breaker's open window
(`hooks.RetryAfterSeconds`). A `deny` answer and an answer that does not parse are never cached. An answer that does
not parse counts as a breaker failure, a `deny` does not, so a hook that keeps denying is asked again on every request. Every listed
header reaches the plugin as sent: a listed `Cookie` hands it the person's session cookie, so list only what the plugin
needs. The header identity is checked against the limits before the hook sees it.

## Grants

A grant is content access to one KB, `r` or `rw`, optionally narrowed to maps, given to a person behind a
proxy token by something other than a role. There are two sources: the group-name convention, which grants a KB without a role
(`auth.proxy_identity.group_grants.prefix`), read from the identity's final groups, and a `grants` hook
([hooks](hooks.md) §grants). Grants are unioned with what `group_roles` gives and the union is **clamped by the proxy
token**, so no source can exceed it. A grant never gives the secret tools nor artifact writes, and has no journal or
type selector; a person who needs more gets a role in `group_roles`. Any failure of the hook leaves exactly the
`group_roles` policy, never a wider one. A revoke in the external system takes effect after at most the grants
`cache_ttl` (default `60s`, at most `300s`) plus the identity `cache_ttl`; an expired answer is never served in place
of a failed call. With the prefix `kb:`, a person in the groups `kb:kb-a:rw` and `kb:kb-b/runbooks:r` reads and writes
`kb-a` and reads the `runbooks` map of `kb-b`, as far as the proxy token does; a group that does not parse is ignored.
Whoever can create such a group in the IdP can grant that access, within the ceiling.

The hook's answer is cached for `cache_ttl` (4096 entries) under a key made of the token id, the user and the groups,
in any order; concurrent requests that miss the same key make one call. A timeout, a transport or protocol error, an
open circuit or an invalid answer is not cached and leaves the static policy; none of them is a `503`. A `deny` is a
`403` (`grants denied`) and is not cached either. The server logs `auth: grants for user "<user>" via hook <name>: ...`
(KB, access, maps) when the set for a key changes. A `dry_run` hook is called on every request and its grants are
logged the same way, marked as not applied.

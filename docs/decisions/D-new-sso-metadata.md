---
topic: transport-auth
amends: D132
---

# D-new-sso-metadata — A server behind single sign-on publishes where to log in, from the operator's values

**Decision.** With a section `auth.resource_metadata`, the auth middleware serves the RFC 9728
document from values the operator wrote, at the root well-known path and below it for `/mcp` and
`/mcp/<name>`, and the `401` of those endpoints points to it. It only publishes: Meridian still
accepts only its own tokens.

1. The section lives under `auth`: it is about who gets in, and takes the strict key check and the
   reload of `auth`.
2. The public address is written by the operator, never derived: a client compares it with the
   address it called, and a wrong guess is a login that fails with no clear message.
3. The public address has no path: Meridian is not served under a path prefix.
4. Only the `401` of `/mcp` and `/mcp/<name>` carries the pointer; the Atlas and the API ask for a
   token of the server.
5. The query (`?kbs=`) is not part of the resource (RFC 9728 advises against it).
6. No dependency on `auth.proxy_identity`: a proxy may use a shared token and name nobody.
7. Meridian validates no token of an identity provider (D1971).
8. Without the section the document keeps naming this server as its own login. A client that follows
   it starts a login that cannot finish, but changing it touches every server with static tokens: it
   is looked at again with the behaviour of real clients.
9. The refusals keep one header (no token, unknown, expired, no person under `require_user`).
10. The public address must be canonical (lower case, no default port), else the start is refused:
    clients normalise what a person typed and RFC 9728 compares without normalising.

**Why.** Behind single sign-on the document of D132 names the wrong login, at an address guessed
from headers a proxy may rewrite. The cost: with the section the provider's addresses and the scopes
are readable without a token.

**Alternatives rejected.**

- Deriving the address from the request: a proxy that rewrites `Host` gives an address nobody called.
- A top-level section: it would need its own strict check and reload.
- Checking provider tokens in the core: D1971 keeps OpenID Connect out.
- `error="invalid_token"`: it would be the first difference between the refusals.
- Changing the document of a server without the section now: see 8.

**Consequences.** The document and the header take nothing from a request but a path that names an
MCP endpoint, and never depend on which KBs exist. The document is answered before the brake and
reads no token. Whatever enters `public_url` or the scopes must stay free of quotes, backslashes and
control characters, since the header is not escaped. A 0.33 server refuses a file with the section.

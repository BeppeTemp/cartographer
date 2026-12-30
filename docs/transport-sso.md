# Login through an identity provider

A proxy in front of Meridian can check the tokens of an identity provider, and an MCP client that
knows only the server's address can then log in by itself (RFC 9728, D-new-sso-metadata). The proxy
authenticates with its own `proxy: true` token and names the person in a header
(`auth.proxy_identity`, [transport-auth.md](transport-auth.md) §Identity and audit boundaries);
`auth.resource_metadata` tells the client where to log in.

## The configuration

```yaml
auth:
  tokens:
    - token: ${TOKEN_PROXY}
      id: sso
      proxy: true
      scopes: [kb:kb-a:rw]
  roles:
    - name: kb-a-editor
      rules: [{kb: kb-a, access: rw}]
  proxy_identity:
    trusted_addresses: [192.0.2.10/32]
    user_header: X-Forwarded-User
    groups_header: X-Forwarded-Groups
    group_roles:
      staff: [kb-a-editor]
  resource_metadata:
    public_url: https://kb.example.com
    authorization_servers: [https://login.example.com/realms/staff]
    scopes_supported: [openid, profile]
```

With the section, and authentication on, `GET` or `HEAD` of
`/.well-known/oauth-protected-resource` (`resource` is `public_url`), and of the same path followed
by `/mcp` or `/mcp/<name>` (`resource` is `public_url` plus that path), answer without a token. The
`401` of `/mcp` and `/mcp/<name>` carries `resource_metadata="…"` and, when scopes are set,
`scope="…"`. A running server picks up a change of the section without a restart.

## What the proxy must do

1. Keep host and path as they are: the public `/mcp/routed` is Meridian's `/mcp/routed`. A proxy
   that adds a prefix or maps one path to another makes `resource` differ from the address the client
   called. The simplest setup sends only `/mcp/routed` through the login.
2. Let `/.well-known/oauth-protected-resource` and everything below it through without a login.
3. Never answer `/mcp` with a redirect to a login page: an MCP client needs the `401`.
4. For a request with no token, or with one that is expired or not valid: remove the person's headers
   and forward it without that token, or answer `401` with the same `WWW-Authenticate` header.
   Without the header on an expired token a client may not log in again.
5. Never forward a token of the provider to Meridian. It is refused and counts as a failed attempt of
   the proxy's address, which the brake can lock for everybody; `trusted_addresses` is exempt, without
   `proxy_identity` the address belongs in `auth.rate_limit.shared_addresses`.
6. Check signature, issuer, expiry and audience of the token. The audience is the `resource` of the
   document; how a provider writes it there is the provider's setting.
7. Put its own Meridian token only on a request whose person it has checked. With `require_user: true`
   (the default) it may put it on every request, and Meridian answers the `401` itself; with
   `require_user: false`, or without `proxy_identity`, a request with no person would be served as the
   proxy's own token.
8. Overwrite the user and group headers on every request.
9. Keep the `WWW-Authenticate` header of the answers.

## What Meridian does not do

It issues no token, registers no client and checks no token of the provider. The client must be known
to the provider, by one of the registrations of the MCP specification.

## What is public

The addresses of the provider and the scopes, to anyone who reaches the server.

## Clients with a Meridian token

A client configured with `cartographer connect` has a Meridian token of its own. Give it an address
that does not go through the login: the proxy would refuse its token. The pointer is in the `401` of
that address too, and names the public one.

## Check it

From outside the proxy. The first call answers `401` with the header; then read the document at the
address the header names: its `resource` is the address you called.

```bash
curl -i -X POST https://kb.example.com/mcp/routed
curl https://kb.example.com/.well-known/oauth-protected-resource/mcp/routed
```

## Limit

`?kbs=` is not in `resource`. RFC 9728 tells a client to compare the whole address, so people add the
address without it, and their roles decide which KBs they see.

## Going back

A 0.33 server refuses a file with the section.

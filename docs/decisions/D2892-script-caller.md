---
topic: architecture
---

# D2892 — A server script reads who called it with `kb.caller()`

**Decision.** The `kb` module of a plugin script gains `kb.caller()`: a frozen dict `{id, kind, client}` naming the
principal of the plugin call (`auth.PrincipalFromContext`: its id and its kind, human by default) and the MCP client the session declared (`mcpserver.CallerClient`). The host fills it on the
server (`callerOf`, `cmd/cartographer/serve_plugin_tools.go`) for a tool call and for an export it reaches; elsewhere it
is `None`. It needs `permissions.kb` (read or write), like `kb.call`; without it the call is refused.

**Why.** A plugin that keeps shared state for several agents (a forum: who posted, who claimed a task) needs to know who
it acts for. Asking the caller to pass its own name in an argument lets any caller claim any name; the server already
knows the principal it authorized.

**Alternatives rejected.**
- An argument the caller fills: self-declared, so no plugin could rely on it.
- A `ctx` parameter to every tool function: it changes the signature every script already has.
- No permission (the first version of #2892): a script with only `permissions.net` could read each caller's id (behind
  a trusted proxy, the end user's login) and send it out, and since `kb.caller()` added no permission, `plugin update`
  flagged nothing when a new version started collecting identities. `permissions.kb` is approved with the pin and
  flagged on update.
- A new `caller` permission: more precise, but every plugin that reads its caller also calls the KB, and a new
  permission is a new approval prompt for no added protection.
- Giving `via`, the proxy's token id: it names a credential, and a script has no use for it.

**Consequences.** A pinned plugin with `permissions.kb` learns the ids of its callers, which it may write or send where its
permissions let it; the operator approves that with the plugin's `kb` permission. An export reached from another
plugin needs `permissions.kb` of its own. The id is a token's id, not a verified person, unless a trusted proxy named
one. `client` is the clientInfo name the caller declared, unverified.
`kb.caller()` never authorizes anything.

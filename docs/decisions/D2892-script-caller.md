---
topic: architecture
---

# D2892 — A server script reads who called it with `kb.caller()`

**Decision.** The `kb` module of a plugin script gains `kb.caller()`: a frozen dict `{id, kind, via, client}` naming the
principal of the plugin call (`auth.PrincipalFromContext`: its id, its kind with human as the default, the token
behind a proxied person) and the MCP client the session declared (`mcpserver.CallerClient`). The host fills it on the
server (`callerOf`, `cmd/cartographer/serve_plugin_tools.go`) for a tool call and for an export it reaches; elsewhere it
is `None`. It needs no permission.

**Why.** A plugin that keeps shared state for several agents (a forum: who posted, who claimed a task) needs to know who
it acts for. Asking the caller to pass its own name in an argument lets any caller claim any name; the server already
knows the principal it authorized.

**Alternatives rejected.**
- An argument the caller fills: self-declared, so no plugin could rely on it.
- A `ctx` parameter to every tool function: it changes the signature every script already has.
- Gating it on `permissions.kb`: the id is the identity the script's writes are already attributed to; a plugin without
  KB access gets nothing more from it than a name the operator approved it to serve.

**Consequences.** A pinned plugin learns the token ids of its callers, which it may write or send where its permissions
let it; the operator approves that with the plugin. The id is a token's id, not a verified person, unless a trusted
proxy named one (`via` then names the proxy's token). `client` is the clientInfo name the caller declared, unverified.
`kb.caller()` never authorizes anything.

---
topic: architecture
amends: D1937, D1746, D1757, D1933
---

# D2697 — a pinned plugin's tools are served per KB, whole-KB, and their kb.call is the caller's own dispatch

**Decision.**
- **Serving.** The tools of a plugin's `server.star` are served as `<plugin>_<tool>` (`core.ToolName`) on the KBs of the pin's `kbs` and on no other. Start refuses a name over 64 characters, one equal to a core tool, one two plugins produce and a `kb` property in `params`.
- **Authorization.** A plugin tool is a whole-KB tool, read-only exactly when registered `writes=False`. Every gate that asks whether a tool writes asks `Server.toolWrites`, which answers a plugin tool from its registration and any other name from the static table.
- **kb.call.** The script reaches the KB of the call and no other, through that KB's own `Server.callTool` with the request's context, so authorization, hooks, write veto, audit and git lock are the caller's. It refuses an argument naming another KB, a tool served by a plugin and the tools that return secret values (`secret_resolve`, `secret_set`, `secrets_init` and `service_get` with `resolve_secrets`): a value returned to a script could leave through its network access. A tool registered `writes=False` calls read-only tools only.
- **One call at a time.** A plugin call takes a process-wide slot within the pin's `call_timeout`, else fails `busy`; a call that holds it never waits on it again (D1746's CALL on the server).
- **Placement.** The shared half of `kb.call`, the argument check and the result text moved to `starcore`, and `core.ToolName` to `core`, so the server links them without `internal/plugin` (D1933).

**Why.** The plugin acts as the caller and never above it (D1937): a script that wrote around the dispatch would escape the veto and the audit. A name-based table cannot classify a name it does not know, and it fails closed, so a plugin tool would read as a write; asking the registration keeps a reading tool usable on a read-only token without widening anything else. One slot keeps the heap watchdog, which samples the process, honest.

**Alternatives rejected.**
- Reusing the client's `star` package for `kb.call`: it imports `internal/plugin`, which the server may not (D1933).
- Adding plugin names to the static table at start: the table is also the client's read-only list, and a mutable global is shared by every server in a process.
- Classifying a plugin tool as a collection or exact-resource tool: a script cannot say which concepts it touches, so only whole-KB authority is honest.
- Calling the inner tool around the dispatch: it would skip the caller's scope, the veto and the audit.

**Consequences.** A new name-based write gate in `internal/mcpserver` must use `toolWrites` (`TestNoStrayToolRequiresWriteInDispatch`). A plugin tool cannot call another plugin's tool through `kb.call`; the exports of a later change are the way. The tool's own call and each inner call are audited as the caller's, the first bracketing the others, with no new audit field.

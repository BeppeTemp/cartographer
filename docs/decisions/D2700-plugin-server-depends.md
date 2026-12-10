---
topic: control-plane
amends: D1757, D1739
---

# D2700 — a client plugin names the server plugins it needs, and `kb.call` checks them at the call against `kb_status.plugins`

**Decision.**
- **Manifest.** `server_depends` is an optional map of plugin name to version range, validated like `depends` (a plugin name, a range, at most 16 entries), in both schemas. It is shown in the preview (`needs server plugin <n> <range>`) and in the update diff. It checks nothing at install, enable or update, and installs nothing.
- **`kb_status.plugins`.** Each KB reports `{name, version, tools}` for the plugins serving tools on it, the tool names as served; the field is omitted when none.
- **At the call.** `kb.call` of a tool that is not a core tool reads `kb_status` of the KB named in `kb`, once per KB per call (an export call counts as its own call), and refuses when the tool's plugin is not in `server_depends`, when its reported version is outside the range, and when a declared plugin whose tool is called is not served on that KB. A call of a core tool never reads `kb_status`; a name nobody serves keeps the server's own answer; a server that does not report `plugins` serves no plugin tool.
- **Not for server scripts.** A server script calls core tools only (D2697).

**Why.** A client plugin reaches a server plugin's tool through the existing `kb.call` (D1757); without a declaration the plugin would depend on a server it never named, and a preview could not show it. The check is at the call because the server's plugins are the operator's pin, which the client cannot know when it is installed and which changes without it. It is the plugin's declared limit, not the security boundary: the token's scopes and the session still decide.

**Alternatives rejected.**
- *Checking at install.* The client cannot know which server, or which KB, the plugin will be run against.
- *Reading `tools/list` for the owner of a tool.* It does not say which plugin owns a tool, nor its version.
- *Reading `kb_status` on every call.* A core call would pay for a read it never needs.

**Consequences.**
- **A plugin using `server_depends` needs a Cartographer that knows it**, which its own `cartographer` range says.
- **Fail closed.** A non-core name with no `kb` argument, a host with no core-tool predicate and a caller that cannot list the served plugins are refused; every production adapter lists them (a test holds it).
- **What any later change must preserve.** A core tool never costs a `kb_status` read, and the read is once per KB per call.

---
topic: architecture
---

# D2893 — A server script keeps ephemeral state in `state`, per plugin and KB, in memory

**Decision.** A server script has a `state` module (`internal/plugin/starcore/state.go`): `get`, `set` with a TTL
(default an hour, at most a day), `delete` and `keys`. The host (`internal/pluginserver/state.go`) keeps one store per
plugin and KB in the process's memory, values as JSON texts, bounded at 64 KiB a value, 1024 keys and 4 MiB a store.
It needs no manifest permission and exists only on a server.

**Why.** A plugin that serves several agents (a forum: who is online, who is typing, a cache of a slow read) holds state
that changes every few seconds and may be lost. In the KB each change is a commit and a push; a script has no memory
between calls (each runs on a fresh thread), so without a store it can only write pages.

**Alternatives rejected.**
- Pages in the KB: a commit per heartbeat, and the history full of presence.
- A core tool shared with agents: the state is the plugin's own; an agent reads it through the plugin's tools, so the
  plugin decides what it exposes. Shared claims between agents are `lease`.
- One store per plugin across KBs: a plugin pinned on two KBs would carry one KB's data into the other.
- A manifest permission: the store holds nothing the plugin did not put there and reaches nothing outside the process.

**Consequences.** A restart empties every store. Two server processes that mount the same KB keep two stores. Every
caller of the plugin on a KB shares its store, whatever their scope: a plugin must not put there what a narrower
caller may not read, as with anything it returns. Values are copied in and out as JSON, so a script never shares a
mutable value across calls.

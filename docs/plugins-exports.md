# Plugins: exports and plugins.call

A plugin may offer functions to the plugins that depend on it, and call theirs. The manifest, the store and the
approval are in [plugins](plugins.md); `depends` is in its Manifest section. Why: `D2698`.

## Offering a function

`export(name, impl, description, params={...}, writes=False)` registers a function at load, by the rule of
`tool()` (same name grammar, same `params` schema, same caps), as its own registration kind. An export is not a
command, not an event and never served as a tool: only a plugin that lists this one under `depends` reaches it.
`plugin validate` and the approval preview print it as `export <plugin> <name>`, with `(writes)` when registered so;
`plugin update` shows one added or removed like any registration. `writes=False` (the default) says the function
reads: it may only call read-only KB tools.

## Calling one

`plugins.call(dep, export, {args}, **kwargs)` exists in a call, never while the file loads, and returns the export's
result as the JSON it was (a dict, a list, a string, a number, None). The runtime checks, in this order, and a refusal
names the rule:

1. `dep` is in this plugin's own `depends` (the manifest lists it, with a range): else denied, naming `depends`.
2. `dep` is not this plugin, and is not a plugin already running in the chain (a cycle `A` to `B` to `A` is refused).
3. The chain is at most 4 calls deep: five hops are refused.
4. At most 50 `plugins.call` per top-level call, the calls the callees make included: one counter runs through the
   whole chain.
5. The arguments are JSON (string keys; no function, no set), and the result is JSON of at most 1 MiB.

Then the host resolves the callee, which refuses with its own reason: the plugin is not installed, not enabled, not
approved at its installed digest, its version does not meet the range, it has no such export, or the arguments fail the
export's `params`.

## What the callee runs with

The callee runs its approved tree with **its own** manifest permissions, settings, environment and KB access: never
the caller's, never the union of the two. A callee without `permissions.kb` cannot `kb.call` although its caller can,
and one that cannot reach a host the caller lists cannot reach it on its behalf. Narrowing only grows: a read-only
session, a `writes=False` tool or a `writes=False` export makes the callee read-only for the KB, and a callee never
clears it for the next.

A caller chooses the arguments, so it can hand a callee anything it read, including KB content. If the callee's
permissions include `net` hosts, that data can leave to them: depend only on plugins whose permissions you accept.
The preview shows the callee's permissions for this reason.

Disabling or updating a dependency changes nothing of the caller's state or approval: the call to a dependency that
is not active fails at that call, with the reason, and a pending update runs nothing (the approved digest does).
`plugin install`, `approve`, `disable`, `update` and `remove` are unchanged.

## What the approval shows

The preview of the caller prints, under each `depends` line whose plugin is installed, its exports and the
permissions those exports run with, and says they run with the dependency's own approved permissions, not the
caller's. A dependency that is installed but not approved is said so: calls to it are refused until it is. When the
dependency changes, approve the caller again and read the preview: it holds everything that runs on its behalf.

## On the server

A server script (`server.star`, see [plugins-server-scripts](plugins-server-scripts.md)) registers `export(...)` and
calls `plugins.call(...)` by the same rules: its `depends` bounds the calls, the chain and count caps and the JSON
limits are the runtime's. An export is never served as a tool; only another server script reaches it. The host's
differences:

- The callee must be a **pinned and enabled** server plugin with the scripts family whose `kbs` includes the KB of the
  call, whose version meets the range and that registers the export. Else the call is refused at that call.
- It runs the callee with the callee's **own** manifest permissions, settings and pin: `allow_hosts`,
  `allow_private_hosts`, `allow_insecure_http` and `call_timeout`, the last as a ceiling the caller's deadline can only
  shorten. A host the caller lists, or its pin grants, is not the callee's.
- It is on the **same KB and the same caller**: the callee's `kb.call` is the call's own adapter, so authorization,
  the write veto and the audit are the caller's. A tool registered `writes=False` calling a callee with
  `permissions.kb: write` still cannot write: the narrowing is passed on.
- It runs inside the slot the top-level call holds: a nested call never waits on the slot, a second top-level call
  waits for it as before.

The start log says `exports N` for a plugin that registers any. `plugin vendor` of a server side that has `depends`
prints, for each dependency whose tree is already in the `--to` store, its server exports and the permissions of its
server side with the digest, and says they run with the dependency's own pin: the operator pinning the caller reads
what it can reach.

## Server plugins' tools: server_depends

A client plugin that `kb.call`s a tool a server plugin serves (`<plugin>_<tool>`) names that plugin under
`server_depends` in its manifest (a map of plugin name to version range, validated like `depends`, shown in the
preview as `needs server plugin <name> <range>` and in the update diff). Nothing is installed or fetched for it: the
check is at the call. Before the call is sent, for a tool that is not a core tool, `kb.call` reads `kb_status` of
the KB named in `kb` once per KB per call (its `plugins` field; an export call is a call of its own, so it reads again) and refuses, with a message that says why:

- the tool is served by a plugin the caller did not list: `list it under server_depends`;
- the plugin on that KB is a version outside the range: `plugin P on kb-a is 1.0.0, needs >=2.0.0`;
- the caller lists a plugin whose tool name it calls and the KB does not serve it: `plugin P is not served on kb-a`.

A call of a core tool never reads `kb_status`. A name nobody serves gets the server's own unknown-tool answer, and a
server that predates the `plugins` field reports none, so only core tools pass there. A server script does not use
this: it calls core tools only.

The check fails closed: a non-core name with no `kb` argument is refused (a single-KB endpoint would resolve it and
skip the check), as is one from a host that cannot say which tools are the core's or cannot list the served plugins.

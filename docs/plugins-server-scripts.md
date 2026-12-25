# Plugins: the server side's script

A server side may carry one script, `server.star`, besides its data: the tools Meridian serves on the KBs the
operator lists. This page is the reference for that family; the manifest, the store, the approval and the script
model are in [plugins](plugins.md). Why: `D1937`, `D2692`, `D2696`,
`D2697`.

## The family

A schema 2 server side declares `components.server.sdk.scripts: 1`. The family owns one root file, `server.star`: no
`load()`, no `lib/`, and it registers tools with the same `tool()` as the client (name, impl, description, `params`,
`writes`). `kb` is a name it may use; calling it works only inside a call, never while the file loads. A server side
without the family stays data: roles and presets. The tree reader loads `server.star` alone and checks it at validate
time (size cap `core.MaxScriptBytes`, the load step and heap limits of any script); `plugin validate --json` carries
`server_scripts` and `server_registers` (the served tool names and the exports), and `plugin vendor` prints `server.star` in full:
the pinned digest is the operator's only consent, so the operator reads what it covers.

**Names in `params`.** A property of a tool's `params`, at the top level or in the objects of a top-level list
(`items`), is written in lower case ASCII letters, digits and `_`: the server refuses any other argument name
(`pageId`, `page-id`), so no call could pass it. `plugin validate`, `test` and `vendor` refuse such a tool and name the
property; a tree vendored before the rule still loads and serves its tools, and the server logs a warning at start.

## Permissions of the server side

A server side with the family may ask for `kb`, `net`, `env`, `net_private` and `operator_hosts`, and never for `files`
(a server has no user home to grant). A data-only server side and the Atlas side ask for nothing.

| Key | Meaning on the server |
|---|---|
| `permissions.kb` | `read` or `write`: what `kb.call` may do, on the KB of the call only. A tool registered `writes=False` calls read-only tools whatever this says. |
| `permissions.net` | Hosts `http.request` may reach (the `net` grammar of [plugins](plugins.md#permissions)). |
| `permissions.operator_hosts` | `true` says the plugin also reaches the hosts the operator lists under `plugins.<name>.allow_hosts`. Alone it reaches nothing; `allow_hosts` without it is a start error. Accepted only on a server side with the family. |
| `permissions.net_private` | Exact hosts of `net` that may resolve to a private or loopback address. Grants nothing alone. |
| `permissions.env` | Names the script reads with `env.get`, from Meridian's process environment. A `CARTOGRAPHER_*` name, and a name the server config itself references as `${NAME}` (those hold tokens), stop the start. |

## Network and environment

The effective `net` list of a call is the manifest's `net` plus the pin's `allow_hosts`, the latter only when the
manifest says `operator_hosts: true`. A private grant needs both halves: the manifest's `net_private` and the pin's
`allow_private_hosts`; a refusal of a declared host names the missing key (`plugins.<name>.allow_private_hosts`).
Plain `http` is refused unless the pin says `allow_insecure_http: true`, and then only to a host the effective list
allows; an https-to-http redirect, the address checks and the caps of `http.request` do not change. Link-local,
metadata and multicast addresses stay refused. The pin's keys and their start-time checks are in
[deployment](deployment.md) §Configuration: flags, env, YAML.

## KB tools for scripts

On a server `kb.call(tool, **args)` reaches the KB the tool was called on and no other. It is that KB's own tool call
with the request's context: authorization, the write veto, the audit and the git lock are the caller's, so a script
never does more than its caller may. An argument naming another KB is refused (a script may name its own KB in `kb`),
and so is a tool served by a plugin. An advanced tool is reached by name like any other: a script that draws a graph calls
`graph_edges` once for its pages instead of `graph_neighbors` per page. The script gets the tool's own result,
parsed when it is JSON, for a tool that writes as for one that reads: the notes the server adds after it for an agent
(the git sync state, an ignored author header) do not reach the script. Each inner call is audited as the caller's, bracketed by the plugin call's own
pair. Each plugin has one slot: two calls of the same plugin never run together, while calls of different plugins do,
at most four at once in the process, so a long call of one plugin (a model generation, a slow HTTP answer) does not hold
the others. A call fails `busy` when its plugin's slot, or one of the four, does not free within the pin's
`call_timeout`, and `cancelled` instead when its request ends during that wait; an export a script calls runs inside its caller's slot and never waits on one, so a dependency's
export called from another plugin's script can run beside a top-level call of that dependency. The memory cap of a call
is measured on the process's heap, so a script running beside another counts the other's allocations too
([D2889](decisions/D2889-plugin-slots.md)).

## Who called

`kb.caller()` answers who made the plugin call, as a frozen dict of strings: `id` (the principal the server authorized,
the id its audit records), `kind` (`human`, `client` or `surveyor`) and `client` (the MCP client the session declared, empty over the Atlas page relay or a REST call, and for an HTTP client that gave its name only in the 2025 handshake; the caller declares
it and nothing verifies it, unlike `id`).
An export answers for the call that reached it, so a dependency sees the same caller. It needs `permissions.kb`
(read or write), which the operator approves and `plugin update` flags: a plugin with only `permissions.net` could
otherwise send its callers' identities out. The token behind a person a trusted proxy named is never given. A script uses it to sign what it writes or to tell two callers apart, never to
authorize: the server already decided what the caller may do, and every `kb.call` is held to it. On a client-side run
(a command, an event, the bridge), or with no authorized caller, it returns `None` ([D2892](decisions/D2892-script-caller.md)).

## Ephemeral state

A server script has `state`, a key/value store of its plugin on the KB of the call, in the server's memory: never in
git, emptied by a restart, and separate per KB, so a plugin pinned on two KBs never reads one's state from the other.
`state.set(key, value, ttl_seconds=3600)` stores a JSON-able value (at most 64 KiB as JSON) for up to a day;
`state.get(key, default=None)` returns a fresh copy, or `default` once the key is missing or expired;
`state.delete(key)` answers whether a live value was removed; `state.keys(prefix="")` lists the live keys, sorted. A key
is 1 to 256 bytes. One store holds at most 1024 keys and 4 MiB, and every store of the server together at most
64 MiB; past that `set` fails with a limit error and the value it would have replaced stays. Expired values are freed
by a `set`, of any plugin, at most once a minute, and whenever a store or the server is full. A store belongs to the plugin's name, not its version: a new version of the plugin reads what
the old one left. It needs no
permission and is not limited by a read-only session or a `writes=False` tool (it writes nothing in the KB): it holds
only what the plugin's own calls put there, every caller of the plugin on that KB reads it, and
an export reaches its own plugin's store, never its caller's. It is for what may be lost (presence, a cache, a
counter that may miss one: a `get` then a `set` is not one step, and an export can run beside another call of its
plugin); what must last goes in the KB with `kb.call` ([D2893](decisions/D2893-plugin-state.md)).

## Exports

A server script may `export` functions and `plugins.call` the exports of the plugins it depends on, on the same KB and
under each callee's own pin: [plugins-exports](plugins-exports.md) §On the server.

## Streaming to the page

`emit(text)`, a builtin of server scripts only, sends partial text to the Atlas page that called the tool, while the tool
still runs ([plugins-atlas-page](plugins-atlas-page.md) §Calling the plugin). With `on_line` of `http.request`
([plugins](plugins.md) §Network and environment for scripts) a script passes a model's answer on as it arrives:

```python
def ask(params):
    parts = []
    def on_line(line):
        if line.startswith("data: {"):
            text = json.decode(line[6:]).get("text", "")   # the model's own format
            parts.append(text)
            emit(text)
    r = http.request("POST", "https://api.example.com/v1/chat", body = json.encode({"q": params["question"]}),
                     timeout = 300, on_line = on_line)
    if r["status"] != 200:
        fail("the model answered %d" % r["status"])
    return "".join(parts)

tool("ask", ask, "Ask the model", atlas = True,
     params = {"type": "object", "properties": {"question": {"type": "string"}}, "required": ["question"]})
```

The `timeout` of `http.request` covers the whole answer and is 30 s when left out, so a script that streams a long one
raises it. The whole call is bounded too, by the pin's `call_timeout` (30 s when the pin sets none, at most 5m;
[deployment](deployment.md)), so a longer answer also needs the operator to raise that.

The page receives only what the script passes to `emit`. Over MCP, and in any call that is not a page's stream, `emit`
does nothing and is not an error: the caller gets the returned value alone, so one tool serves the page and an agent.
`emit` takes a UTF-8 string of at most 64 KiB at a time, and one call, the exports it calls included, at most 1 MiB in
all, counted apart from the result; past it the call fails with a limit error. It never waits for the page: a page that
does not keep up (more than 256 KiB waiting, or a write that takes over 10 s) has its call cancelled. It grants no
permission and writes nothing, and works in an export too, for the page of the outer call. It exists only during a call.

## Tools in the bridge

Meridian now has plugin tools of its own: a server script's tools are served as `<plugin>_<tool>` on the KBs of the
pin, listed by `tools/list`, and read-only (`readOnlyHint`) exactly when registered `writes=False`
([control-plane](control-plane.md) §Plugin tools). A tool of `server.star` (not `export`, not a client's `tool`) may also be
registered `atlas=True` (default false, needs `writes=False`, else the script does not load): the plugin's own Atlas page may
then call it ([plugins-atlas-page](plugins-atlas-page.md) §Calling the plugin), and receive what it passes to `emit`
(§Streaming to the page). `plugin validate` and the install and update
preview show it as `tool <plugin>_<name> (atlas)`, which is the approver's consent, and `plugin update` flags a tool that gains
it as `!! PERMISSION ADDED`. A client plugin that registers a tool of the same served name loses
it: the bridge drops a name Meridian serves (D1757).

## Updates

`plugin update` flags as an added permission a server side that gains the scripts family, `kb`, `net`, `env`,
`net_private` or `operator_hosts`, as it flags a client permission.

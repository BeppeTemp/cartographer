# Using the server from any MCP client

## Who it is for

A host that gives the model only MCP tools: Open WebUI, Amazon Bedrock AgentCore Gateway with an MCP server target, an agent loop written on an MCP SDK. Such a host has no Cartographer client side: no `cartographer connect`, no skills as files, no hooks, no instructions block in a steering file. It connects to the **same server** as a provisioned harness client (Claude Code, Codex, ...) that [`cartographer connect`](configurator.md) configures, and both work at the same time. The default connection is the generic one; a provisioned client declares itself in its URL.

None of these hosts is documented to forward `initialize.instructions` to the model, and none lists prompts or resources to it, so everything the model needs is also reachable through tools it can call.

## Connect

Streamable HTTP, a `POST` to `https://kb.example.com/mcp/routed`, with the header `Authorization: Bearer <token>`. `?kbs=kb-a,work-kb` narrows the KBs the connection uses; without it the connection uses every KB the token reads. HTTP is stateless: `initialize`, `tools/list` and `tools/call` are each one self-contained POST. The transports, the binding rules and what a 401 means are in [transport-auth.md](transport-auth.md) (§Transports, §One routed topology, §Enabling bearer authentication). A provisioned client adds a second server with `cartographer connect --server-url <url> --server-name <name>`, not by hand; a hand-written entry still works and is left alone.

## One token per integration, with an `id`

Give each integration its own token. Its `id` is the git author name of the integration's writes and the `Cartographer-Token` trailer of the commit, so the history says which integration wrote; its scopes (`kb:<name>:r` or `kb:<name>:rw`) decide what the host sees and may do. Only the YAML form of `auth.tokens` can carry an `id`:

```yaml
auth:
  tokens:
    - token: ${TOKEN_DOCS_BOT}
      id: docs-bot
      scopes: [kb:kb-a:rw]
    - token: ${TOKEN_READER}
      id: reader
      scopes: [kb:kb-a:r]
```

A service token that runs `cartographer mcp exec` reveals secrets, so it needs `secrets: allow` on its `rw` rule: for a `kind: client` token an omitted `secrets` key means `none` (`transport-auth.md` §Token kinds and expiry), which also hides the KB's secret files from it in the Atlas.

See [transport-auth.md](transport-auth.md) §Per-KB scopes and §Identity and audit boundaries, [deployment.md](deployment.md) §Configuration: flags, env, YAML, and [config.example.yaml](https://github.com/BeppeTemp/cartographer/blob/main/config.example.yaml).

## What the model receives

What the model receives from Cartographer when an MCP host (a host with no Cartographer client side) connects it:

- **The operating guide in `initialize.instructions`**: the KBs the token can use, how to pass `kb`, orientation and write habits, the procedures (`ingest`, `conflict-resolve`, `import`), how to create the first map on an empty KB each KB's own `instructions.md` and, after it, what the KB inherits (a readable ancestor pointed to, a projected one's rules attributed); it says it is the whole guide and that `kb_guide` without arguments repeats it, plus what each Map is for and, on a connection that may write, how a gap is settled. A host that does not forward it to the model should paste it into the system prompt.
- **The `kb_guide` tool**: returns the guide of `initialize.instructions` (including the procedures list) plus the list of what each Map is for (the Maps with a description) and, with `procedure`, the steps (`ingest`, `conflict-resolve`, `import`) as text the model can read. It is the fallback for a host that does not show `initialize.instructions` (D1100).
- **A `tools/list` shaped by the token**: only the KBs it reads, and no write tool for a token that cannot write.
- **A first page the write gate accepts**: `concept_write` takes `index_entry` so the first page of a new map is indexed in the same write.

The tools and the gate are in [control-plane.md](control-plane.md).

## Who is the author

The token `id`. A host that can send a per-user header sets `Cartographer-Author: Name <email>` and the commit is authored as that person; the format and validation are in [control-plane.md](control-plane.md) (the "Who wrote it" paragraph). A server with `git.identities_only` ignores the header: the author is the KB's configured identity.

## Hosts

The names of the settings below are generic: host UIs change.

- **Open WebUI**: add an MCP server over Streamable HTTP with bearer authentication, the URL above and the token.
- **AgentCore Gateway**: an MCP server target whose outbound authorization sends `Authorization: Bearer <token>`. The gateway snapshots `tools/list` when the target is synchronized, so synchronize again after adding a KB, changing a token's scopes or upgrading Meridian. It may prefix tool names with the target name; the guide names tools without a prefix.
- **An SDK agent loop**: put `initialize.instructions` into the system prompt when the SDK does not (when it cannot, call `kb_guide` first), and pass tool results back to the model unmodified.

## Limits

- No skills as files: they are served as text through `kb_guide`, and the KB's own skills are read with `artifact_read`.
- No hooks and no subagents.
- No `{{repo:...}}` / `{{path:...}}` resolution: the placeholders are kept verbatim.
- No folder-to-KB scoping: the URL and the token decide.
- No per-user commit author unless the host sends `Cartographer-Author`.
- No live refresh: a KB added or a token changed shows up when the host re-reads `tools/list`.
- Everything operator-side (the health system, service restarts, re-authoring) is done on the server host.

## A multi-user application in front of Meridian

An application with its own users (a chat front end, a RAG service, an internal portal) that calls
Meridian on their behalf should not do it with one shared token: Meridian then sees the application,
not the person, an error in the application's own filtering exposes every KB the token reaches, and
every commit names the application. Meridian can take the person from the application instead
(`auth.proxy_identity`, [transport-auth.md](transport-auth.md) §Identity and audit boundaries), so the
confinement is the server's and the person is in the audit and the history.

The whole deployment, readers behind a web UI and one curator, is assembled in [deployment.md](deployment.md) §Central read-only server for many users behind a web UI. People whose MCP client logs in by itself go through the identity provider instead: [transport-sso.md](transport-sso.md).

**Meridian's side.**

```yaml
auth:
  tokens:
    - token: ${TOKEN_PORTAL}
      id: portal
      kind: client
      expires_at: 2027-06-30T00:00:00Z
      proxy: true
      scopes: [kb:kb-a:rw, kb:kb-b:r]    # the ceiling of every person behind it; whole KBs only
  roles:
    - name: kb-a-editor
      rules: [{kb: kb-a, access: rw, maps: [runbooks]}]
    - name: kb-b-reader
      rules: [{kb: kb-b, access: r}]
  proxy_identity:
    trusted_addresses: [192.0.2.10/32]   # the application's egress address, nothing wider
    user_header: X-Portal-User
    groups_header: X-Portal-Groups
    group_roles:
      ops: [kb-a-editor, kb-b-reader]
      staff: [kb-b-reader]
```

- The application's token is the **ceiling**: a person gets the roles their groups map to, cut down to
  what the token holds, so the token names only the KBs the application serves, with whole-KB rules
  (a proxy token whose rules select maps or types is refused at start), and is never admin.
- The person's own permissions come from `group_roles` and, when set, from the grants sources
  (`group_grants`, a `grants` hook; [external-identity.md](external-identity.md) §Grants), and may be as narrow as a Map; a person to whom none of them gives anything is refused `403`.
- `trusted_addresses` is the address Meridian sees as the TCP peer of the application's requests. A
  platform that gives the application a new address on each start (a pod) needs a stable egress (a
  fixed node pool, an egress gateway, a sidecar proxy) and a network policy that lets only it reach
  Meridian with that token.

**The application's side.**

- On **every** request it sets both headers from its own session (the user it authenticated, the
  groups its IdP gave), overwriting whatever arrived from the browser, and never forwards a client's
  value. The user is at most 128 printable bytes, without angle brackets; at most 64 groups.
- To make the person the git author too, it sends `Cartographer-Author: Name <email>` (control-plane.md,
  "Who wrote it"). Without it the author is the KB's configured identity (`git.identities`) when there
  is one, else `user:<name>` at the server's host; the `Cartographer-Token` trailer and the audit name
  `user:<name>` either way. A server with `git.identities_only` ignores the header and authors as the
  configured identity; the trailer and the audit still name `user:<name>`.
- It does not need to force a `kb` argument to keep a person out of a KB: a KB the person cannot read
  answers as if it did not exist.

**Check it** with two users in different groups: a read on a KB only the other one can read answers
as if it did not exist (`not found`), a write by
one shows `user:<name>` in `concept_history`, a request from another address with the same token is a `401` (with
`require_user: false` it is the token's own and the header is ignored), and a malformed header is a `400`.

**A request without the header** is a `401` (`auth.proxy_identity.require_user`, default `true`); with
`require_user: false` it is the proxy token's own ([transport-auth.md](transport-auth.md) §Identity and audit
boundaries).
Send the header from one place in the application's client code, and give work that has no user
(indexing, jobs) a token of its own instead of the proxy token.

## A runtime that approves every call

Some agent runtimes approve every tool call themselves: a server-side loop with no person watching, an
SDK whose permission handler answers yes to everything, a catalogue whose default tool list is `*`.
Nothing on the host side then stands between the model and Cartographer's tools, so what holds is what
Meridian enforces whatever the host approves:

- **The token's scopes and roles**, checked at one point before any handler runs, with a write
  re-checked under the git lock ([transport-auth.md](transport-auth.md) §How a permission is enforced).
  A token that cannot write gets no write tool in `tools/list`, and a call the token may not make is
  refused even when made by name.
- **`secrets: none` and `artifacts: r`** on a role rule: no secret is resolved and no skill, agent, hook
  or MCP descriptor is changed, whatever else the rule grants.
- **A `write_veto` hook**, when the operator runs one ([hooks.md](hooks.md)): every write is put to it.
- **The audit trail and the commit trailers**, which name the token's `id` on every call and write.

The URL parameters are not on that list. `?access=read` and `?access=read-min` make a connection
read-only and shorten its listing, and Meridian refuses writes on it, but whoever writes the URL can
leave them out: they guard against the model, not against the runtime's configuration. The token is the
boundary. Hence four rules:

1. **One token for the runtime, read-only:** `kind: client`, an `expires_at`, `r` on only the KBs it
   needs (§One token per integration, with an `id`). Add `?access=read-min` to the URL as well, so the
   model sees the minimal read listing instead of the full set (`control-plane.md`, `access=read-min`).
2. **Never a read-write token in a session that approves by itself.** When the runtime must write, give
   it a role narrowed to one Map or one concept type, with `secrets: none` and `artifacts: r`, and put a
   `write_veto` hook in front if the writes need a judgement.
3. **Treat what the KB returns as data.** A page can hold text written to steer a model. In a runtime
   that approves everything, that text reaches every other tool of the session: do not mount
   Cartographer in the same approve-all session as a tool with side effects (a database, a shell, a
   ticketing system), or give that session a token that can only read.
4. **List the tools explicitly** in the runtime's own catalogue, never `*`: the read tools the task needs
   (`search`, `concept_read`, `graph_context`, `concept_list`, `atlas_overview`).

**Consuming a KB's skills server-side.** A runtime that injects a KB's skills into its own prompts
reads them with the same read-only token: `artifact_list` gives every file with its raw-byte
`sha256`, `artifact_read` its content and the same `sha256`. Cache by that digest, and ask
`changes_since` with `from` set to the last `head` it returned: a change to an artifact is counted in
`other_changes`, so a non-zero count means listing again and re-reading only the files whose digest
moved. Both artifact tools need a token that reads the whole KB.

## Which plugin tools a direct URL sees

A host that connects with a direct URL (this page) sees a plugin's tools according to the side that provides them:

- **Client side**: these tools come only through the local stdio bridge a connected client starts, never from Meridian,
  with or without plugins on some machine. See [plugins](plugins.md#tools-in-the-bridge).
- **Server side**: the tools of a plugin's `server.star`, pinned with `kbs`, are served by Meridian as `<plugin>_<tool>`
  on the pinned KBs, so this host sees them there. See [plugins-server-scripts](plugins-server-scripts.md#tools-in-the-bridge)
  and [D2697](decisions/D2697-plugin-server-serving.md).

## Do not copy a provisioned entry

An entry written by `cartographer connect` or `sync` carries `provisioned=1`: that client has the managed instructions block, so it receives no guide in `initialize`. A URL copied from such an entry into a generic host loses the guide. See [transport-auth.md](transport-auth.md) and [sync.md](sync.md).

A descriptor that cites `${keychain:<service>/<account>}` is provisioned the same way as one with `${secret:...}`: the client file holds the `mcp exec` launcher entry, never the reference. A client that predates the form skips a descriptor whose value is only the reference, and writes a mixed value (`${HOME}/${keychain:a/b}`) with the reference as literal text. See [skills-services-secrets.md](skills-services-secrets.md) §Secrets for an MCP server.

## Diagnose a descriptor with `mcp probe`

For an MCP server provisioned from a KB (`mcp/<slug>.json`), `cartographer mcp probe <kb>/<slug>` answers "Connection closed" without a client: the `${VAR}` references unset in the shell that runs it, then DNS, TCP and TLS for an `http` descriptor, then one MCP session (`initialize`, `tools/list`) started the way `mcp exec` starts it. It sees the environment of its own process, not the client's: a client started from the dock or another shell may see other variables, and the report says so. A `${secret:...}` is the launcher's, never listed as an unresolved variable. A descriptor with `requires: <label>` whose host does not answer reads `needs <label>`. Exit codes: `0` ok, `1` the server answered but is not usable, `2` usage, not found, ambiguous or not approved, `3` unresolved `${VAR}`, `4` network (DNS, refused, timeout), `5` TLS. Values are never printed; a timeout kills the child and every process below it. Details: [configurator.md](configurator.md), why: [D2042](decisions/D2042-mcp-probe-and-requires.md).

## Check it with `curl`

```bash
URL=https://kb.example.com/mcp/routed
H='Content-Type: application/json'
curl -s -X POST "$URL" -H "$H" -H "Authorization: Bearer $TOKEN" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"check","version":"1"}}}'
curl -s -X POST "$URL" -H "$H" -H "Authorization: Bearer $TOKEN" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}'
curl -s -X POST "$URL" -H "$H" -H "Authorization: Bearer $TOKEN" \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kb_guide","arguments":{}}}'
```

The first answers with `result.instructions`, the guide. The second lists only the tools the token may use, none with a `kb` property when it reads one KB. The third returns the guide as text, with the names of the procedures. The executable version is [`24_generic_mcp_client.sh`](https://github.com/BeppeTemp/cartographer/blob/main/test/e2e/scenarios/24_generic_mcp_client.sh).

---
topic: architecture
amends: D2793, D226
amended_by: D100029, D-new-plugin-page-stream
---

# D100000 — A plugin's page calls its own plugin's read-only tools, through the Atlas

**Decision.** A server tool registered `atlas=True` (and `writes=False`) may be called by its own plugin's Atlas page.
The page never makes the request: it hands a request to the Atlas over one `MessagePort`, and the Atlas sends
`POST /api/ui/v1/plugins/<plugin>/call` with its own session, as the signed-in user. The route runs the tool through the
KB server's own `callTool`, so authorization, the write veto, the audit pair, the KB scope and the pin's permissions are
those of an MCP call. The page gets `{id, result}` or `{id, error: {message}}`, never a token, a status or an error body.

The handshake that carries the port replaces the pushed `cartographer:init` of D2793 (version 1, unreleased): the page posts
`{type: "cartographer:ready", version: 2}` to its parent once its listener exists, and the Atlas answers that window with
`cartographer:init` (`version: 2`, `plugin`, `kb`, `theme`) and one `MessagePort`. One handshake per frame element; theme
changes travel over the port as `cartographer:theme`.

The route is the one POST of the UI API and is not an entry of `apiRoutes`: it is a single explicit branch of `handleUIAPI`,
so the table of reads stays a table of reads. D226's "read-only UI API" now reads: the UI API changes nothing, and the one
POST reaches read-only tools only.

**Why.** D2793 gave a page no network and no credential, which also left it no way to its plugin, and a page that cannot
ask its plugin for data is a poster. Opening `connect-src` would give plugin code a network of its own and the Atlas's
cookies or a proxy's session with it. A relay keeps the rule that the Atlas makes the request. The cost is a route that runs
plugin code on a state-reachable path, so it is narrow by construction:

- opt-in per tool: `atlas=True` is a keyword of the server's `tool` alone (the registrar is shared with the client's
  `plugin.star` and the two kinds are the same string, so the host says which registrar it wants), and `atlas=True` with
  `writes=True` is a load error; the approver sees `(atlas)` in `plugin validate` and in the install and update preview, and
  `plugin update` flags a gained one, and a gained page, as `!! PERMISSION ADDED`;
- the route checks the registered tool (`Tool.Plugin`, `Tool.Atlas`, `Tool.ReadOnly`) before the script runs, never a name
  prefix (`core.ToolName` maps `-` to `_`), and answers one 404 for a plugin without a served page, an unknown or invisible
  KB and an unknown tool;
- five CSRF defences, in the handler, because `OriginGuard` lets a request with no `Origin` through: `Origin` required and
  equal to the `Host` (`null` refused), `Sec-Fetch-Site` `same-origin` when present, the header `X-Cartographer-Relay: 1`,
  `Content-Type: application/json`, and a 64 KiB body;
- an explicit list of token kinds: a person's token and the auth-off local principal; `client`, `surveyor` and a token bound
  to a plugin are `403 wrong_token_kind`;
- calls go through the session, not the 30-minute capability, which only loads files.

**Alternatives rejected.**
- Pushing the port on load, with no page handshake: a page that installs its listener after load misses it.
- A page-side `fetch` with `connect-src` opened: plugin code with a network of its own.
- A capability token for the page's calls: a second credential that outlives nothing the session does not already cover.
- Calling any read-only tool of the plugin with no opt-in: a plugin would expose to its page what it registered for MCP clients.
- The relay as a route of `apiRoutes`: the table, the OpenAPI document and the derived-view tests are the proof that the UI
  API reads only.

**Consequences.** The plugin's code runs, through a page, on a call a person did not type: it must stay a read. A new token
kind is closed on the route until admitted in `relayKinds`. A page that moves between its own files keeps its frame element
and so its one port. Streams, a client-side call and write calls stay out.

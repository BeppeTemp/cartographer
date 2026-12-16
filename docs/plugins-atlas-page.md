# Plugins: the Atlas page

A plugin's atlas side may carry `page/`: the plugin's own page in the Atlas, written in HTML, CSS and JavaScript. This
page is the reference for that family; the manifest, the store and the approval are in [plugins](plugins.md).
Why: D2793 (it amends `D1938`).

## What the page is, and what it cannot do

The page is plugin code, so it never runs on the Atlas's origin. Every file of it is served with a response-header
Content-Security-Policy that starts with `sandbox allow-scripts` (never `allow-same-origin`): the document has an
opaque origin (`self.origin` is `"null"`), whether the Atlas frames it or someone opens its URL in a tab. The same
policy says `connect-src 'none'`, `form-action 'none'` and `base-uri 'none'`, and the sandbox grants no form, popup,
modal, download or top-level navigation. So the page:

- cannot read the Atlas's token, storage, cookies or DOM;
- cannot navigate its frame to another site: the Atlas's own policy (`default-src 'self'`) refuses it;
- cannot open a connection of its own: no `fetch`, `XMLHttpRequest`, `WebSocket` or `EventSource`, not even to the
  server that serves it;
- loads scripts, styles and images only from its own files (`'self'`), images also as `data:`; inline `<script>` and
  `eval` are refused, inline `style` attributes are allowed; no web font loads (it is a CORS request);
- receives from the Atlas one message with the KB and the theme, and no credential; it has no channel to its plugin
  ([#2788](https://github.com/BeppeTemp/cartographer/issues/2788)).

## The tree

```
my-plugin/
  cartographer-plugin.yaml
  page/
    index.html         # required: the document the Atlas frames
    app.js
    style.css
```

```yaml
components:
  atlas:
    sdk: {page: 1}
```

The files `page/` may hold have one of these extensions: `html`, `css`, `js`, `json`, `txt`, `png`, `jpg`, `jpeg`,
`gif`, `webp`, `svg` and `ico`, served with the content type of the extension (never sniffed);
no executable file; at most 200 files and 4 MiB. Its files are inside the plugin digest, so they are approved version by version like the rest of the plugin.
Scripts are classic scripts (`<script src="app.js">`): a module script is a cross-origin request from an opaque origin
and is refused.

## The message

When the frame loads, the Atlas posts one message to the page's window:

```js
{ type: "cartographer:init", version: 1, plugin: "<name>", kb: "<kb>", theme: "light" | "dark" }
```

When the user picks another KB, the Atlas loads the page again and posts the new KB.

## The call route

The server has a route that runs a tool of the page's plugin for a signed-in session, so a page can be given a way to read
from its plugin without a network of its own (the page never makes the request; the Atlas does, in a later change). Only a
tool of the server side registered `atlas=True` and `writes=False` is reachable
([plugins-server-scripts](plugins-server-scripts.md) §Tools in the bridge), of the plugin whose page is served (the pin says
`atlas_page: true`), on a KB the caller sees. `POST /api/ui/v1/plugins/<plugin>/call` takes `{kb, tool, args?}`, `tool` being
the name the script registered, and runs it through the KB server's own tool call: authorization, the write veto, the audit
pair and the pin's permissions are those of an MCP call. The route and its defences are in
[control-plane](control-plane.md) §Read-only UI API and [transport-auth](transport-auth.md) §Origin. It does not use the
30-minute capability, which only loads files.

## Serving it

The approved digest is not enough: a page is served only when its pin also says so, in the server config.

```yaml
plugins:
  my-plugin:
    digest: <64 hex>
    atlas_page: true     # serve page/ in the Atlas
```

Without `atlas_page: true` the start logs that the page is not served. `atlas_page: true` on a plugin without `page/`
stops the start. The page appears in the Atlas's Extensions group, under the line "Supplied by plugin <name> · runs
sandboxed". The page draws what it likes inside its frame, a form that asks for a secret included: `atlas_page: true`
is the operator's trust in that plugin's page.

Behind the scenes the Atlas reads a capability URL from `GET /api/ui/v1/plugins/<plugin>/page`: the page's files below
`/ui/plugin-pages/<capability>/`, valid 30 minutes and tied to the plugin and its digest (a new approval gives a new
path; a file the page loads after that is a 404 until the user opens the page again). The iframe cannot carry the bearer token, so the capability is what lets it load the files; it grants nothing
else.

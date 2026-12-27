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
- opens no connection with `fetch`, `XMLHttpRequest`, `WebSocket` or `EventSource`, not even to the server that
  serves it. The page is still code that runs in the reader's browser and sees what its tools answer: pin only a page
  you have read, as you would a server script;
- loads scripts, styles and images only from its own files (`'self'`), images also as `data:`; inline `<script>` and
  `eval` are refused, inline `style` attributes are allowed; no web font loads (it is a CORS request);
- receives from the Atlas the KB, the theme and one `MessagePort`, and no credential; the port is its only channel, and
  it reaches the page's own plugin's `atlas=True` read-only tools ([Calling the plugin](#calling-the-plugin)).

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

The page asks, the Atlas answers. When its listener is installed, the page posts to its parent:

```js
window.parent.postMessage({ type: "cartographer:ready", version: 2 }, "*");
```

The Atlas accepts that message only from the window it framed, with the opaque origin `"null"` and exactly those two
keys, and answers on the same window, with one `MessagePort` in the transfer list:

```js
{ type: "cartographer:init", version: 2, plugin: "<name>", kb: "<kb>", theme: "light" | "dark" }   // event.ports[0]
```

There is one handshake per frame element; a second `ready` is ignored. When the user picks another KB the Atlas mounts the
page again, which is a new frame, a new handshake and a new port. A page that navigates between its own files keeps the
frame element and so has no second port: keep its state in one document. Theme changes arrive over the port, as
`{type: "cartographer:theme", theme}`, never as a window message.

## Calling the plugin

A tool of the page's own plugin's server side, registered `atlas=True` and `writes=False`
([plugins-server-scripts](plugins-server-scripts.md) §Tools in the bridge), can be called over the port:

```js
window.addEventListener("message", (event) => {
  if (event.data?.type !== "cartographer:init") return;
  const port = event.ports[0];
  port.onmessage = (m) => {
    if (m.data.type === "cartographer:theme") return document.documentElement.dataset.theme = m.data.theme;
    if ("partial" in m.data) return;
    document.getElementById("out").textContent = m.data.error ? "failed: " + m.data.error.message : m.data.result;
  };
  port.postMessage({ id: 1, tool: "list", args: { limit: 5 } });   // the plugin acme's tool `list`
});
window.parent.postMessage({ type: "cartographer:ready", version: 2 }, "*");
```

The request is `{id, tool, args?}`: `id` a string of at most 64 characters or an integer, `tool` the name the script
registered (not the served `acme_list`), `args` an object. A message is at most 64 KiB and at most 8 requests are in flight
(a ninth gets an error). A tool's result over 1 MiB is an error. The answer is `{id, result}` with the tool's text, or
`{id, error: {message}}`, for a tool that
failed, for a request the Atlas or the server refused and for one that is malformed; a status, a code or a token never
reaches the page. The Atlas sends the call with the plugin it framed and the KB it has open, whatever the message says, as
the signed-in user: the call is audited and authorized like an MCP call. The relay admits a `human` token, or a server
with auth off:
a `client`, a `surveyor` and a plugin-bound token are refused with `wrong_token_kind`. A tool that is not `atlas=True`,
or that writes, or
is not the page's plugin's, or is not on the open KB, is an error.

To cancel a call, the page posts its `id` over the same port:

```js
port.postMessage({ id: 1, cancel: true });
```

The Atlas aborts that call and answers `{id: 1, error: {message: "cancelled"}}`, once; the call leaves the 8 in flight at
once. A cancel for an `id` that is unknown or already answered is ignored, without an answer. A cancel with any other key,
or with `cancel` other than `true`, is `bad request`. Ids are matched as sent (`1` and `"1"` are two ids), and a cancel for
an `id` shared by several requests in flight cancels them all, each answered `cancelled` once. An older Atlas does not know
the message: a `bad request` for an `id` right after the page sent a cancel for it means that the call was not cancelled and
will still answer once.

On the server, the abort closes the request: the script stops, its outgoing `http.request` is closed and the plugin's slot
frees. Inside a `kb.call` the script stops when that core tool returns. The audit shows the attempt and its completion, with
outcome `application_error`.

A tool that sends its text in pieces ([plugins-server-scripts](plugins-server-scripts.md) §Streaming to the page) reaches
the page as zero or more `{id, partial}` messages, `partial` a string, in order and before the `{id, result}` or
`{id, error}` of that id. Nothing is asked of the page: one that ignores `partial` loses nothing. The `result` is what the
tool returns, which may or may not equal the pieces joined. A page like the one above shows them
by handling `"partial" in m.data` before the answer, for example by appending the text to what it shows and replacing it
with `result` at the end. A cancel stops
the pieces too: after `cancelled` nothing more arrives for that request.

The 30-minute capability only loads the page's files. Calls use the Atlas's own session, so a page that has been open for
longer keeps calling; one that loads a file after a restart or a new approval gets a 404 until the user opens it again.
The client side and write calls are out of scope.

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

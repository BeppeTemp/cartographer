---
topic: architecture
amends: D1938
amended_by: D100000
---

# D2793 — A plugin's own Atlas page runs sandboxed, never on the Atlas origin

**Decision.** A plugin's atlas side may carry `page/`, static HTML, CSS and JavaScript that the Atlas frames as the
plugin's own page. The page's files are served below `/ui/plugin-pages/<capability>/` with a response-header CSP that
starts with `sandbox allow-scripts` (never `allow-same-origin`) and says `connect-src 'none'`: the page has an opaque
origin and no network of its own. The Atlas posts it one message, the KB and the theme, never a credential. A page is
served only when the pin says `atlas_page: true`. D1938 still holds for the Atlas itself: its own CSP is unchanged, and
no plugin code or string runs on its origin.

**Why.** A plugin could extend the Atlas only with data: four fixed renderers and a link to an app hosted elsewhere,
which on `localhost` works on one machine only. D1938 rejected a sandboxed iframe because the page could reach the
Atlas's token. The answers here are enforced by the browser and the server, with a test behind each, not by the plugin
behaving well:

- the token: an opaque origin cannot read the Atlas's memory, `sessionStorage`, cookies or DOM, even when the page URL is
  opened in a tab of its own, because the sandbox is a response header and not only an iframe attribute;
- exfiltration and CSRF: the page has no outgoing channel (no `fetch`, WebSocket, form, popup or navigation), so it can
  neither call the API with a proxy's cookies nor send what it was given elsewhere. Navigating its own frame to another
  site is refused by the Atlas's own `default-src 'self'`, which is the iframe's `frame-src`; opened in a tab of its
  own, the page may navigate, but it is then given nothing;
- unreviewed code: the page's files are inside the plugin digest, approved version by version, and a second consent in
  the pin says that this code runs in the browser.

The cost: plugin code now runs in the user's browser, in a frame of the Atlas, so the CSP of the page is a constant that
no plugin string reaches, like the Atlas's own.

**Alternatives rejected.**
- Serving the page on the Atlas origin, or with `allow-same-origin`: one script reads the token (D1938's first reason).
- A per-file bearer for the page's files: the iframe cannot carry one; a short-lived capability bound to the plugin and
  its digest grants reading those files and nothing else.
- A global `web.plugin_pages` switch: pages are off by default and each one needs its pin's `atlas_page: true`;
  `web.enabled: false` still removes the whole Atlas.

**Consequences.** A page can draw anything in its frame, a fake form included: the Atlas keeps "Supplied by plugin
<name> · runs sandboxed" above it, and the operator's `atlas_page` consent is consent to that. `/ui/plugin-pages/` is a public path whose check is the capability (HMAC with a per-process key,
30 minutes, plugin and digest); a restart or a new approval invalidates every URL. A page uses classic scripts: a module
script is a cross-origin request from an opaque origin. Any channel from the page to its plugin must keep the page
without a network or a credential of its own: the Atlas makes the request, never the page.

---
topic: control-plane
---

# D2512 — The read routes of the HTTP APIs are audited like tool calls

**Decision.** Every request that reaches a route of `/api/ui/v1` or `/api/v1` records one attempt+completion pair in the audit log (D119), from `serveAPI`, the one dispatcher of both mounts. The record's `tool` is the method and the route pattern (`GET /api/v1/kbs/{kb}/concept`), `read_only` is set, `kb` is the KB of a KB-scoped route and empty otherwise, the principal fields are those of a tool call, the outcome follows the status (`success` below 400, `application_error` for 4xx, `internal_error` for 5xx) and `result_bytes` is the size of the body before compression. `resources` holds only the query parameters `id`, `scope`, `kind` and `name` and the path variables other than `{kb}`. In `required` mode a read whose attempt cannot be recorded answers `503` before the handler runs.

**Why.** A reader of the audit log must see who read a concept or the Secrets page through the Atlas or the public API as well as through MCP: the same data, the same trail. One wrapper at the dispatcher covers every route of the table, including the ones added later, where an audit call per handler would be forgotten.

**Alternatives rejected.**
- An audit call in each handler: the next route added without it would be silent.
- An HTTP middleware outside `serveAPI`: it would record unknown paths and hidden KBs, which read nothing, and would have to re-derive the route pattern and the KB.
- Recording the raw path and query: free text (`q`) and cursors would enter the log; the allow-list keeps the D119 rule of identifiers only.
- A separate log for HTTP reads: two chains to verify and correlate.

**Consequences.** The Atlas polls (D337), so an open tab adds a pair per poll; size `audit.max_segment_bytes` accordingly. A request answered `404` before a route is matched (unknown path, a KB the caller cannot see, a method other than GET or HEAD) records nothing. `/api/v1/openapi.json` and the routes outside the table (component routes, `/health`) are not part of this. A route not tied to a KB is recorded by a sink of the multi-KB server itself (`SetAPIAuditLog`), not by the routed view's, so it is audited, and refused in `required` mode, even when no KB is mounted and no routed view exists. A handler that panics is recorded as `internal_error`, then the panic goes on to the server's recovery.

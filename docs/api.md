# The public read API: contract

Meridian serves a read-only HTTP API for applications that are not agents: a dashboard, a portal, a
search box, a console that draws a KB. This page is the contract such an application builds against:
the prefix, the routes it may rely on, what "stable" promises and how a change is announced. The
mechanics (the route table, the generator, the event stream) are in
[control-plane](control-plane.md) §The public API document; the keys in [deployment](deployment.md)
(`api.enabled`, `api.cors_origins`, `api.max_streams_per_token`, `api.max_streams`); why in `D1910` and `D1916`.

Writes are not part of it: an application that writes is an MCP client of `/mcp` ([mcp-clients](mcp-clients.md)).

## The prefix: `/api/v1`, never `/api/ui/v1`

| Prefix | For | Tiers served | Promise |
|---|---|---|---|
| `/api/v1` | any application | `stable`, `preview` | this page |
| `/api/ui/v1` | the Atlas only | every tier, `internal` included | none: it changes with the Atlas, in any release |

An application should call `/api/v1`. Both prefixes are served by the same handlers from one route table (`internal/mcpserver/apiroutes.go`), so a
`stable` route answers the same body at both, except the event stream, which only `/api/v1` has. Only `/api/v1` carries the promise: an application that calls
`/api/ui/v1` depends on routes and shapes the Atlas may change in any release, gets the operator wording
the Atlas shows, and is not covered by `api.cors_origins`. Move such a client to `/api/v1`: for a
`stable` or `preview` route the change is the prefix only.

`/api/v1` exists only when the operator sets `api.enabled: true` (default `false`; independent of
`web.enabled`). Without it, as for any unknown `/api/v1` path, the answer is `404` with a valid token or
with auth off, and `401` without one.

## Authentication and visibility

Every route but `GET /api/v1/openapi.json` takes the bearer tokens of `/mcp` (`Authorization: Bearer
<token>`), with the same RBAC: a route answers only what the token may read, and a KB the token cannot
see answers the same `404` as a KB that does not exist. A token in the query string is never read. A
browser page on another origin reads the API only when the operator lists that origin in
`api.cors_origins` ([transport-auth](transport-auth.md) §Origin).

Every read is audited, one record per request, and in `audit.mode: required` a read that cannot be recorded
answers `503` ([transport-auth](transport-auth.md) §Operational audit, D2512).

## The stable routes

These are the routes marked `x-stability: stable` in [`openapi.json`](openapi.json), all `GET`
(`HEAD` too, but on the event stream):

| Route | Returns | Query |
|---|---|---|
| `/api/v1/openapi.json` | the OpenAPI 3.1 document of `/api/v1`; no token needed | |
| `/api/v1/whoami` | the caller: `id`, `admin`, `permissions` | |
| `/api/v1/kbs` | the KBs the caller can see something in: `kbs` | |
| `/api/v1/kbs/{kb}/overview` | counts and collections: `concepts`, `collections`, `lint` | |
| `/api/v1/kbs/{kb}/concept` | one concept: frontmatter, body, outline, links in and out, cross-KB links | `id` (required) |
| `/api/v1/kbs/{kb}/search` | keyword search: `query`, `mode`, `count`, `results` (each hit carries `type` and `status`, omitted when empty; never `content_hash`, the route does not ask `with_hash`; `truncated` and `total_at_least`, a floor of the matches, only when `limit` cut the hits) | `q` (required), `scope`, `limit`, `include_archived` |
| `/api/v1/kbs/{kb}/changes` | what changed since a time: `since`, `head`, `commit_count`, `concepts`, `other_changes`, `truncated` | `since`, `limit` |
| `/api/v1/kbs/{kb}/events` | a resumable `text/event-stream` of the KB's commits: `hello`, `changes`, `reset`, `end`; `cartographer watch` follows it from a shell (§Following a KB from a shell) | `cursor` (or `Last-Event-ID`) |

The schema of each body, with every field and which are required, is the document itself
(`GET /api/v1/openapi.json`, or the committed copy `docs/openapi.json` of the release you run). Every
other route of `/api/v1` is `preview`, among them the link graph (`/graph`, `/graph/clusters`,
`/graph/external`), the map of KBs (`/kb-map`), the history, the lint findings and the dashboards.

## Following a KB from a shell

`cartographer watch --kb <kb> [--scope <prefix>] [--since <cursor>] [--once] [--output text|json]`

It reads the KB's event stream (`GET /api/v1/kbs/<kb>/events`, the server needs
`api.enabled: true`) and prints one line per concept that changes, for an agent's monitor (Claude Code's
`Monitor`) or a script: `change <cursor> <kb> <id> <change> <author>`, and `reset <cursor> <kb> <reason>`
when events were lost (the stream's `reset`, or a batch the server truncated): the reader then catches up
with `changes_since`. Against a server of a version that gives some readers no cursor, a reconnection made
with none prints `reset - <kb> reconnected` (`-` stands for no cursor in any `reset` line, and `--since -` takes it).
A reader that is shown no commit yet resumes with a cursor only the running server resolves: after a restart it
gets a `reset`. `--scope` keeps the ids that start with the prefix; `--output json` prints one object
per line (`event`, `cursor`, `kb`, `id`, `change`, `author`, `at`, `reason`). The command reconnects by
itself, resuming from the last cursor with `Last-Event-ID` (at the server's `retry`, with a back-off up to a
minute after a failure, and after a 429 or 503 at its `Retry-After`, five minutes at most; three events in a row that do not decode end the run with exit 2); `--since <cursor>` resumes a later run from a
cursor printed earlier (the lines of one batch share its cursor: resume from it once its last line is handled;
a value with characters no cursor has exits 2), and
`--once` exits at the end of the first batch it prints a line for, for a hook that waits for one change. A truncated
batch prints what it carries, then a `reset` that `--scope` does not filter. The
server and the token are those of `cartographer call` (the client config, or `--url` with `--token-env`,
`--ca-file`, `--allow-insecure-http`); `--kb` names the one KB to follow. It writes nothing. Exit codes: `0`
stopped (Ctrl-C, `--once`), `2` usage, configuration, or a refusal a retry cannot fix (401, 403, 404, which
also means the API is off, another 4xx, a token that expired, access that changed). Why:
[D2888](decisions/D2888-cartographer-watch.md).

## What each tier promises

How a stable route is deprecated and which releases receive fixes: [deprecation](deprecation.md).

**Stable.** Within the same document `info.version` (today `1`), a release never:

- removes a stable route, changes its method or moves it to another tier but `stable`;
- removes a field of a stable body, renames it, changes its JSON type, or makes a required field optional;
- adds a required query parameter, or gives an existing parameter a different meaning;
- removes a code of the error envelope or answers a success with a different status.

A release may add a stable route, an optional query parameter, a field to a body (a new field can be
required: it is always present in the answer), a new error code and a new event type on the stream.
A client therefore ignores fields and event types it does not know, and treats an unknown error `code`
by its HTTP status. Breaking one of the rules above is a new `info.version` and a new prefix
(`/api/v2`) beside the old one, announced in the release notes.

**Preview.** Readable by any application, documented in the same OpenAPI document (as a free-form
object, without a typed schema), and free to change in any minor release (`0.x` → `0.x+1`). A client
of a preview route pins the minor release it was written against. A preview route becomes stable by
gaining a typed schema: the change is announced in the release notes and is visible in
`docs/openapi.json`.

**Internal.** Not served at `/api/v1`: such a path answers `404` like an unknown one. These routes
(settings, secrets, artifacts, operator panels) are the Atlas's own and carry no promise.

## Errors

Every error is a JSON body `{"error": {"code", "message", "field"?}}` (`ErrorEnvelope` in the
document) with the matching HTTP status. The `message` is for people: match on `code` and the status.

| Status | `code` | When |
|---|---|---|
| `400` | `invalid_request` | a bad or missing parameter, named in `field` |
| `401` | `unauthorized` | no or bad token |
| `403` | `origin_not_allowed` | a preflight from an origin or for a method that is not allowed, or a state-changing request from a foreign origin |
| `400`, `403`, `503` | `forbidden` | the person a trusted proxy names is refused, or cannot be checked (`503` with `Retry-After`); `403` too for a foreign `Host` on a loopback server with auth off |
| `404` | `not_found` | an unknown path, a KB or concept the token cannot see, or an internal route |
| `405` | `method_not_allowed` | |
| `429` | `too_many_attempts` | the address is locked after refused tokens (with `Retry-After`) |
| `429` | `too_many_streams` | with `Retry-After` |
| `500` | `internal` | |
| `500` | `unsupported` | the event stream, when the connection cannot stream |
| `503` | `unavailable` | the server is shutting down or still bootstrapping (with `Retry-After`), or the read cannot be audited |

## How the contract is held

- The document is generated from the route table: `make openapi` writes `docs/openapi.json`, and
  `TestOpenAPI_CommittedCopyIsCurrent` fails when it is stale, so every change to a route's shape
  shows as a diff of `docs/openapi.json` in review.
- `api_contract_test.go` checks the table and the document against each other in both directions,
  and that the live body of every stable route fits its schema.
- A stable route must declare a typed response (`apitypes_test.go` fails on one without it).
- `TestAPIContract_StableFieldsArePinned` pins the field keys and JSON types of every stable route in
  `internal/mcpserver/testdata/api_stable_fields.txt`, derived from the same schemas: a field removed, renamed
  or retyped fails it, and a new field fails until `-update` appends it (it never removes or changes a line).

## Changes to the stable routes

Additive changes only, as the rules above allow:

| Release | Change |
|---|---|
| 0.29.0 | `/api/v1` and its eight stable routes |
| 0.30.0 | `/kbs` rows gain `relations`, `relations_unavailable`, `relations_unavailable_reason`; `/concept` gains `cross` (the cross-KB links); `/changes` concepts gain `surveyor_runs`. New preview routes: `/kb-map`, `/kbs/{kb}/graph/external`, `/kbs/{kb}/diff`, `/kbs/{kb}/dashboards`, `/kbs/{kb}/dashboards/{name}` |
| 0.32.0 | `/kbs` rows gain `contains` (the KBs a KB groups, same conditions as `relations`); `/kb-map` gains `contains` (`{from, to}` pairs); `relations_unavailable` now covers both; `/changes` concepts gain `last_author`; `related[].kb` is in the stable search schema but this route never sets it: it runs no `lineage` or `subtree` search and asks for no `related` block (`related: 0`), so the field is absent here and filled only by the MCP `search` tool |
| 0.33.0 | `/kbs/{kb}/search` hits gain `type` and `status` (omitted when empty) |
| next release | `/kbs/{kb}/overview` `collections[]` rows gain `description` (omitted when the Map has none) |
| next release | `/kbs/{kb}/search` gains `truncated` and `total_at_least` (only when `limit` cut the hits) |
| next release | a refusal of authentication (`401`, `429`, a refused proxied person) is the error envelope, no longer plain text; a read that cannot be audited has code `unavailable`, no longer `internal`; the other refusals under `/api/` are the envelope too: a server still bootstrapping (`503` `unavailable`), a state-changing request from a foreign origin (`403` `origin_not_allowed`) and a foreign `Host` on a loopback server with auth off (`403` `forbidden`) |
| next release | `/changes` concepts, and the concepts of the `changes` event, gain `last_token` and `tokens` (omitted when empty) |

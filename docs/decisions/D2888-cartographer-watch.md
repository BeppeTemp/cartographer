---
topic: client-configurator
---

# D2888 — `cartographer watch` follows a KB's event stream, one line per changed concept

**Decision.** `cartographer watch --kb <kb>` is the client of the per-KB event stream (`GET /api/v1/kbs/<kb>/events`):
it resolves the server and token as `call` does (D2784), prints `change <cursor> <kb> <id> <change> <author>` per
concept and `reset <cursor> <kb> <reason>` when events were lost (the stream's reset, or a batch the server truncated,
printed after what the batch did carry and never filtered by `--scope`), and reconnects by itself with `Last-Event-ID`.
The lines of one batch share its cursor, so `--once` stops at the end of a batch, never inside one. It writes nothing.

**Why.** An agent or a script that must react to a KB (a forum plugin, a CI job, a review queue) had only
`changes_since` in a polling loop with its own cursor file: Starlark has no sleep, and the shell loop reimplements what
the stream already does. One line per event is what an agent's monitor (Claude Code's `Monitor`) consumes.

**Alternatives rejected.**
- A `changes_wait` tool that blocks for a few seconds: it holds an MCP request and a server goroutine per waiting
  agent, and still needs the caller to loop; the stream already exists, with its caps per token.
- One line per commit: an agent acts on concepts; a commit's concepts are what `changes` carries.
- Retrying every failure: 401, 403, 404 (which is also the API turned off), any other 4xx, an expired token and a change
  of access cannot be fixed by a retry, so they end the run with exit 2 and say why.

**Consequences.** The server needs `api.enabled: true`. Back-off after a failure doubles from the server's `retry`
(at least a second) up to a minute and starts again after a stream that delivered events; a 429 or 503 waits its
`Retry-After`. A connection that can be shown no commit gets a blind cursor, an HMAC of the head under a key of the server
process: it resumes on the same process and is a `reset` after a restart. A server that gives none makes a
reconnection without a cursor print `reset`.

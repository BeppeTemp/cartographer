---
topic: control-plane
---

# D2595 — /health runs no git on the request path

**Decision.** The authenticated `/health` reads each KB's push state from a cache that one background refresher of `MultiKBServer` fills: a pool of 4 readings, a first pass at start and a new pass `pushHealthTTL` (15 s) after the last one ends, stopped with the server's context. A KB not filled yet has no `push` field, never `ok`. The client's anonymous `/health` probe keeps the caller's short timeout (`probeTimeout`, 5 s); the authenticated second request takes the client's normal HTTP timeout (30 s). The capabilities cache only reads files and stays on the request.

**Why.** #2572: with a few hundred KBs a cold `/health` ran over a thousand git processes in series, with the cache lock held, and the client gave up after 5 s on `connect`, `sync` and `status`.

**Alternatives rejected.** A faster serial walk on the request: still linear in the KBs and still forks. A new setting or env var for the timeout: the two values are already the client's. A parallel pool on the request: the first caller still waits.

**Consequences.** The push state is up to one refresh period plus the pass time old (already so with the 15 s TTL); a just-started server shows no `push` until the first pass. A KB mounted after the refresher started is read from the next pass only if it is in `servers` then: all mounts happen before the start.

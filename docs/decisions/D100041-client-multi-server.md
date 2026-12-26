---
topic: client-configurator
---

# D100041 — The client file lists its servers, and the first sync rewrites the old form

**Decision.** The client follows the servers of a `servers:` list in `.cartographer.yaml`, each entry with the
keys the `server:` group had. The first `sync` rewrites `server:`, or the older flat keys, into a one-entry list
through the realignment (D903), and nothing writes the old form again. This supersedes D73's "one server at a
time" for the Compass, and the `server:` paragraph of D1731.

**Why.** One configuration has to reach KBs served by different servers. Reading both forms for ever would keep
two loaders and two meanings; rewriting once keeps one. The cost is that the change is one-way: an older client
does not read `servers:`.

**Alternatives rejected.**
- A `token_env` per entry: retired (D906), `token: ${NAME}` already reads a variable.
- Read both forms, never rewrite: two forms to document and keep in step.
- A `Moved` entry per key: a move cannot target a list entry.

**Consequences.**
- A file the realignment cannot write (a read-only mount) still loads as one server, with a warning; a save folds
  it in the same write.
- Old keys beside `servers:` are never merged: the rewrite refuses and writes nothing.
- A KB name is `<server>/<kb>` only when two servers serve the same name; a stored bare binding is kept as
  typed, never silently re-pointed, and `<server>/<kb>` still reaches its KB once the other server drops it.
- `CARTOGRAPHER_TOKENS` and `.cartographer-token` are the first server's alone; a later server without its own
  `${NAME}` reads `CARTOGRAPHER_TOKENS_<NAME>`, so no token reaches another server.
- `@<server>` cross-KB links stay unresolved.
- A server is held, not obeyed, when a KB name of its own is not plain or its per-KB entry is another's.
- `connect`, `reconnect` and `setup` refuse a list of several: none of them edits it yet.
- The state file keeps the list's order: a later server that becomes first is refused while the old first's
  token file is there, or when it would be sent `$CARTOGRAPHER_TOKENS`.
- **Downgrade:** restore `.cartographer.yaml.bak-<version>` before running the older client.

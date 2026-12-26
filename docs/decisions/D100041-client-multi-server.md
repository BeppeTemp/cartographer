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
  The state file remembers the server each one resolved to, the sole one included, and follows a rename: when
  another takes the name over, or the owner leaves while another serves it, the provider is held until the name is
  bound again. Only its own bare names hold a provider.
- With one server listed `<server>/<kb>` and `<kb>` are one KB for every lookup, the stricter value winning. It is
  a lookup rule, not a rewrite: it holds before the next sync, after a failed one and on a file edited by hand, and
  keeps the two entries apart if a second server comes back.
- A write never takes the first of several servers: `call` refuses a bare name two of them serve, as the bridge
  does, and one naming no KB; a read takes the first and says `server: <name>`.
- A server that left the list whose url a newly listed name has was renamed; any other left.
- Of several loopback servers, `kb rename` and `kb unmount` take the one on the local server config's port, and
  refuse when that does not tell.
- `CARTOGRAPHER_TOKENS` and `.cartographer-token` are the first server's alone; a later server without its own
  `${NAME}` reads `CARTOGRAPHER_TOKENS_<NAME>`, so no token reaches another server.
- `@<server>` cross-KB links stay unresolved.
- A server is held, not obeyed, when a KB name of its own is not plain or its per-KB entry is another's.
- `setup` refuses a list of several: it does not edit it.
- A bare `disconnect` with several servers is refused: removing all of them is said with `--all`.
- The state file keeps each server's url and the ones that left the list, until their MCP entries are removed;
  an entry that is not under that url is not ours to remove.
- The state file keeps the list's order: a later server that becomes first is refused while the old first's
  token file is there, or when it would be sent `$CARTOGRAPHER_TOKENS`. A sole server that takes a token has its
  name and url kept for the same check; several servers over a token whose server is not known are refused.
- A token file moves only after the config is saved; until then it is read under its old name.
- **Downgrade:** restore `.cartographer.yaml.bak-<version>` before running the older client.

---
topic: client-configurator
amends: D2409
---

# D100003 — The ledger alone decides the prune of a config-file root

**Decision.** After `disconnect` removes a provider's MCP entry, `PruneConfigFileParents` climbs from the config file's path whether or not this run deleted a file: the created-files ledger decides what goes. A root or level the ledger lists, once empty, is removed and announced; one it does not list stays.

**Why.** D2409 pruned a config-file root only when the disconnect had deleted the file, so that an empty directory with no config file stayed the user's. In a workspace Codex does not trust there is no `config.toml`, yet the connect made `.codex` and the ledger lists it: the dry run (a ledger-based prediction) said it would remove it, and the real run left it and the ledger behind (#2809). The file test was a second, weaker proof of ownership beside the ledger, which `pruneEmptyDirs` already enforces on every level.

**Alternatives rejected.**
- Keep the file gate and make the dry run agree: the directory Cartographer made would stay for ever in an untrusted workspace.
- Drop the ledger and remove any empty root: removes a directory the user made.

**Consequences.** D2409 holds except for its sentence that the climb runs only when that disconnect deleted the file. A user's own empty directory is kept because the ledger does not list it, not because no file was there; a test that stands for the user's directory must leave it unledgered. `connect` and `sync` are unchanged.

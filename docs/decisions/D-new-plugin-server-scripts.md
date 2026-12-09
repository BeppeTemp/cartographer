---
topic: architecture
amends: D1937, D1933
---

# D-new-plugin-server-scripts — a plugin's server side may carry one script, server.star, built dormant until Meridian serves its tools

**Decision.**
- **The family.** A schema 2 server side may declare a `scripts` family (`components.server.sdk.scripts: 1`). That family owns one root file, `server.star`. It has no `load()` and no `lib/`, and it registers `tool`s by the same `tool()` rule as the client (`starcore.ToolRegistrar`).
- **The runtime.** It is `starcore`, as for the Surveyor's recipes, reached through `internal/pluginserver/script.go` (`LoadScript`, `CheckScript`). `pluginserver` itself imports no Starlark.
- **Server permissions.** A server side with the family may ask for `kb`, `net`, `env` and `net_private`, plus `operator_hosts`: the hosts the operator lists in the pin. It never asks for `files`, since a server has no user home to grant. A data-only server side still asks for nothing, and `operator_hosts` belongs to no other side and not to schema 1.
- **`plugin validate --json`.** It reports `server_scripts` and `server_registers` (the served tool names), and `plugin vendor` prints `server.star` in full.
- **Dormant.** The family ships built but not offered. `core.ServerScriptsFamily` stays out of `builtinFamilies`, and every path reads `core.ServerScriptsOn()`. A shipped build behaves as one without the family: such a server side is unsupported, `server.star` is stored and never loaded, and the permissions are refused with the old text. The change that makes Meridian serve the tools adds the family to `builtinFamilies`, together with its documentation.

**Why.** D1937 kept the server side to data so that a KB behaves the same on every server (D746, D906). A server script does not change that, for three reasons:
- the plugin never names a KB;
- the tools it registers are capabilities of the server that the operator grants per KB, as with a role template;
- a script that writes does so through ordinary, audited calls, made as the caller and never above the caller.

That is the condition this family is built under. The rest of the design follows from three things:
- **One file.** `server.star` is one file with no `load()`, because `lib/` already belongs to the client family and a name belongs to one family only. The Surveyor's `surveyor.star` set the precedent.
- **Runtime placement.** The runtime stays in `starcore`, because the boundaries test confines Starlark to `star` and `starcore`. The server's own code lives in `pluginserver`, where D1937 puts a new server family. This amends D1933: Meridian now links `starcore` (server-safe) through `pluginserver`, beside the core.
- **Dormancy.** The family is dormant because the serving half comes in the next change, and a release must not offer a family whose tools nothing serves. The cost is test-only registrations (`core.RegisterFamily` in the `cmd`, `plugin` and `core` test packages) and gates that the switching change removes.

**Alternatives rejected.**
- *Extending the Surveyor's runtime instead of Meridian's.* The Surveyor serves no tools on a KB, so client-to-server calls would have no host.
- *A plugin-supplied program.* D1937 refuses an executable file, and an outside process would leave the permission model, which `starcore` already enforces per call.
- *`server.star` with `load()` from `lib/`.* That would make two families claim one name. Shared code comes from plugin exports (#2566), not from loading files.
- *A new package for the server runtime.* D1937 names `pluginserver`, and a package adds a code-map line past the `AGENTS.md` budget.
- *Offering the family in the same change that builds it.* A release would accept a manifest whose tools are never served.

**Consequences.**
- **Changes in this change.** A server side is no longer data-only once the family is switched on, and D1937's "a server loads only data families" holds only for a server side without `scripts`.
- **The guard of the dormant default.** `internal/pluginserver` must never register the family outside a test that checks the default (`TestServerScriptsAreNotOfferedYet`).
- **What the switching change has to add:**
  - the per-script size cap for `server.star`;
  - the same step and heap limits for the top-level run at pin load as for a call;
  - a permission diff on update that flags `operator_hosts` turning on;
  - the docs, in `docs/plugins.md`.
- **What any later change must preserve.** `operator_hosts` reaches only hosts the pin's `allow_hosts` lists, never a host the manifest alone names.

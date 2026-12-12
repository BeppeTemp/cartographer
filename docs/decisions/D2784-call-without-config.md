---
topic: client-configurator
---

# D2784 — `call` and `mcp` resolve a target from flags and environment

**Decision.** `call` and `mcp` take `--url`, `--token-env <VAR>`, `--kb`, `--ca-file` and `--allow-insecure-http` (the names and rules of `connect`), and `cmd/cartographer/direct.go` turns them, the environment and (maybe) the client config into the `Config`, the token and the scope a session needs (`resolveTarget`). This change adds that resolution and its tests; the commands call it in a later change.

1. **Fixed-scope run.** `--url` given, or no config file and `CARTOGRAPHER_SERVER_URL` set (`directMode`). The config is not read at all (a broken file never blocks a CI job), no provider is needed, and the scope is `mcpbridge.FixedScope(--kb)`: the named KBs, else every KB the token reads, read-write because the token's own rights decide at the server.
2. **Nothing is written**: no client config, no state file, no token file, no lock. The routed path and the flag overrides live in memory.
3. **The token comes from the variable `--token-env` names, and only then.** `CARTOGRAPHER_TOKENS` is never read implicitly: on the server it is the whole token table, and on a host that also runs the server it would be sent to `--url` as a bearer. The token file is not consulted in a fixed-scope run. A value that is not a variable name is refused without echoing it; an empty variable is an error that never repeats the argument (a pasted token can pass the name check).
4. **Precedence is flags, then environment, then config, written as the code allows for the URL**: `CARTOGRAPHER_SERVER_URL` seeds a first `connect` only (D64, yaml > env > local default). With a config file it is ignored, or every connected user who exports it would be redirected; a different server needs `--url`. The CA variable and the token reference already read the environment.
5. **`--kb` with a config only narrows.** It intersects with the scope `Resolve` built (`Scope.Narrow`) and keeps `ReadOnly`, `ReadOnlyKBs`, `Binding` and every sibling field, so it never lifts the read-only default of an unbound folder (D1018), an `access: read` KB, a trade or transversal KB, or an exclusion. `FixedScope` is used only when no config exists, where there is nothing to bypass.
6. **Transport.** `client.CheckServerURL` is unchanged; a refusal of plain http names `--allow-insecure-http` and `CARTOGRAPHER_ALLOW_INSECURE_HTTP=1`. `--url` with a `kb` query parameter or a password is refused (the `connect` rule).
7. **The routed path is learned from `/health`** when the config records none (`finishTarget`, in memory only, the bearer going to the host that `/health` identified). This also serves a config written by hand. A reachable server that is not routed keeps `NoRoutedEndpointError`. `mcp exec` and the plugin runner still need a recorded path.

**Why.** A CI job, a script or a team's dev kit has no `.cartographer.yaml` and `connect` writes one, with provisioning; the flags give the same reach without any write.

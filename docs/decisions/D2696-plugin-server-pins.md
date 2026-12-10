---
topic: deployment-release
amends: D1937
---

# D2696 — a server plugin pin narrows the approved manifest and is checked at start

**Decision.** The `plugins.<name>` pin of a plugin with a server script takes `kbs` (required), `allow_hosts`, `allow_private_hosts`, `allow_insecure_http` and `call_timeout`, all refused as unknown keys while the build does not offer the family. The pin can only narrow what the approved tree declared: `allow_hosts` needs `operator_hosts: true`, each `allow_private_hosts` entry must be in `net_private`. At start a missing or misplaced key, a widening the manifest does not allow, an unmounted `kbs` name and an env name that holds a token stop the start naming the key path.

**Why.** The digest is the operator's only consent (D1936), so a config key must never grant what the tree did not ask for, and a mistake must fail at start rather than serve nothing in silence. `kbs` has no default for the same reason: no KB, no tool.

**Alternatives rejected.**
- A pin key for env: the manifest's `permissions.env` plus the approved digest is the consent; a second list would be a second place to widen.
- A default `kbs` of every KB: an operator who forgot the key would expose the tools everywhere.
- Dropping a bad `kbs` name with a warning: a typo would silently serve nothing, which is why a component's `kbs` (a registry) warns and this key does not.

**Consequences.** A server env name may not start with `CARTOGRAPHER_` nor be one the config references as `${NAME}`, because those hold tokens (`config.Config.ReferencedEnv`). The keys are in the settings schema and the example config.

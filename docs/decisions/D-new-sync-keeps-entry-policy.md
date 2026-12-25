---
topic: client-configurator
amends: D1623
---

# D-new-sync-keeps-entry-policy — Of a server entry Cartographer owns only where it points and how it authenticates

**Decision.** A merge replaces only the owned keys of a server entry (`type`, `url`, `headers`, `command`, `args`, `env`, `environment`, `serverUrl`, `exposure`, `toolExposure`, `oauth: false`; in Codex `url`, `command`, `args`, `env`, `env_vars`, `bearer_token_env_var`, `http_headers`), and `tools`, `autoApprove` and `enabled` are written at creation only. A KB's entry keeps the person's keys only while `url`, `command` and `args` are the same in the descriptor. The entry may not show them (a launcher entry reads the same wherever the descriptor points, and its path or form changes with the machine), so the lockfile records a hash of the three (`mcp_target`), and one of the entry as written (`mcp_entry`): an entry the person repointed is neither that nor the one wanted now, so what they set on it does not move back to the KB's server. Without them a launcher entry is vouched for only by an unchanged descriptor, and any other by what is on disk. A Codex file with `mcp_servers` or our entry as an inline table or dotted keys, or our marker inside a multi-line string, is refused unchanged; no TOML parser is added (D58).

**Why.** Replacing the whole entry (D1623) lifted tool limits and approvals a person had chosen, silently and at every sync. An approval given to one server must not follow it to another address; Cartographer's own address changes only by a command of the person, so its entry has no such rule. It costs a textual reader of TOML values that must follow multi-line strings and arrays.

**Alternatives rejected.**
- A list of the keys to keep: it loses the next key a client adds.
- A TOML parser: it re-serializes, or is a second reading of the file beside the textual edit (D58).

**Consequences.** A new key an emitter writes belongs in the owned or the creation list, or it overwrites the person's value. A Codex approval table is collected from wherever it is, also a neighbour's block.

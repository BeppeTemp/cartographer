---
topic: control-plane
extends: D2042
---

# D2773 — One-step approval never decides an MCP descriptor for you

**Decision.** `approve --pending` reviews MCP descriptors one by one across KBs, with a `[y/N]` and the descriptor's
diff for each, and `--yes` never approves one: it approves pending skills, agents and hooks and prints each descriptor
with its single-item command. A skill, agent or hook approval stores a per-file list of digests, never content, so the
diff can name the changed files. `status` and `sync` print one line per pending approval (kb, kind, name) naming the
providers, not one per provider and projection. The secret binding of an MCP approval is reported by `doctor`
(`mcp-secret-binding`), not by `status`.

**Why.** An MCP descriptor receives the agent's data and may carry secret references, so the answer to "approve
everything" cannot cover it. `status` is read by the tray and by scripts on a timer: a `secret_resolve` call for each
bound descriptor there would be an audited use of the launcher token on every refresh, while `doctor` is run by a
person who asked for a check.

**Alternatives rejected.** `--yes` approving descriptors too: one flag would cover data leaving the machine. Storing
file contents in the approval: it keeps text the approval does not need and grows the client file. Checking the binding
in `status`: it makes a network call on a path that is otherwise read-only. A line per provider: the same decision
printed a dozen times hides the one that differs.

**Consequences.** Each `doctor` run makes audited `secret_resolve targets:true` calls, one per bound descriptor, behind
the guard of `mcp-variables` (server answered, not foreign). A server that cannot answer them is one info finding.
`pending_approvals` joins the status JSON additively. A new approval surface that approves in bulk keeps the
descriptor exclusion.

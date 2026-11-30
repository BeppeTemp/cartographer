---
topic: sync-provisioning
amends: D1550
---

# D2474 — A lone MCP marker line in Codex's config.toml is removed

**Decision.** In Codex's `config.toml` only, an MCP marker line with no partner (a `cartographer:mcp` or `cartographer:mcp:<name>` begin without its end, or an end without its begin) is removed before the block is written: that exact line, never a range. The D99 adoption then takes the stray `[mcp_servers.<name>]` table by its key and the block is written fresh. `registerMCPServer` (the per-name blocks of KB-sourced servers) gains the D99 adoption it lacked. `doctor` reports a corrupted per-name block too: a lone marker as a warning that sync repairs it, any other shape as an error with the hand fix. This amends [D1550](D1550-a-corrupted-marker-block-is-refused.md) for this file only.

**Why.** Codex rewrites `config.toml` itself (`codex mcp add`, project trust): it drops the comment lines above each `[mcp_servers.*]` table and moves the tables, so an end marker above a non-MCP table survives alone, far from its table (#2453). D1550 then refused the file on every sync and the user had to repair it by hand, for a shape Cartographer cannot avoid as long as its markers are comments. Removing one line cannot delete the user's text, which is what D1550 guards against: the cost is a marker line we drop that a user might have typed on purpose, which a TOML file has no use for.

**Alternatives rejected.**
- Keep refusing: every Codex rewrite would break sync until a hand fix.
- Cut from the lone marker to its table: guesses a range, the defect D1550 removed.
- Repair every marker-block file: the instructions block and `info/exclude` are not rewritten by a tool that moves comments, so a lone marker there is a hand edit and stays a refusal.
- Identify Codex MCP entries by table key and drop the markers: removes the churn at the source, but changes the file format; a separate idea.

**Consequences.** `blocktext.LoneMarker` locates the line and edits nothing; `configurator.RepairCodexLoneMarker` is the only caller that removes it, and only for the Codex provider. Any other corrupted shape (two begins, two ends, an end before a begin) is still refused byte for byte, and every other file keeps D1550. Prune of a KB-sourced server (`removeMCPServer`) applies the same repair, then removes the server's table by its key: the server may be one this sync no longer registers (approval revoked, KB unmounted), and a refusal there would leave sync exiting 3 while doctor says sync repairs it. So a lone marker never makes a sync refuse, which is what doctor's warning relies on. A begin marker is matched only as its whole identifier (the stable prefix then the end of the line or a blank), so a server named `beginner` is not Cartographer's own block.

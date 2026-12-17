---
topic: sync-provisioning
amends: D71
amended_by: D100002
---

# D2777 — A shell with a command string is refused at the write gate, shown at approval and observed by lint, never rejected by the parser

**Decision.** An MCP server whose stdio command is a shell interpreter with a command-string flag (`bash -c "..."`, `cmd /c`, `pwsh -Command`) is flagged in three places and refused in one. The approval preview prints a `shell:` line, lint reports the observation `mcp_shell_command` (D947), and `artifact_write` and the target side of `artifact_move` refuse a new or changed file that has one. The rule covers an `mcp/<slug>.json` descriptor and the `mcpServers` (`mcp_servers`, `mcp-servers`, at any depth) of a skill's `SKILL.md` or an agent's frontmatter. The detection is a table in `contract.MCPShellCommand`, applied to the frontmatter by `contract.FrontmatterMCPShellCommands`. The parser stays lenient.

**Why.** A command string is code a shell interprets: the approval hash binds its bytes, but a reader of the descriptor sees a program name where the string says something else, and an agent that writes artifacts through the server is the one most likely to produce it. Refusing the write at the server costs a maintainer one step, since the same bytes written through git are approved by a person who reads the `shell:` line. The refusal is a change of a documented tool contract (D672), hence this record.

**Alternatives rejected.**
- Refuse in `ParseMCPServerSpec`: D71 shares the parser between the write gate and the manifest builder, so a descriptor already in a KB would stop syncing on every client; the rule must not reach what is stored.
- Make lint a check: a descriptor may legitimately need a pipeline, and a check blocks writes (D907); an observation says so without blocking.
- A real shell parser to catch every spelling: it would be the second thing to maintain beside each shell; a table with every miss written down as a test row is cheap and honest.
- Refuse in `kb_repair` too: a repair must stay possible for a file already in the KB; it never creates one.

**Consequences.** Detection limits, each asserted "not detected" in a test so a later change is deliberate: attached `cmd` flags (`/c"..."`), PowerShell abbreviations (`-com`), shells outside the table (`nu`, `wsl`), wrappers other than `env` and `busybox`, `sh script.sh` and `bash -s` (no command string), a non-shell interpreter with an inline program (`python -c`), and anything written through git. A frontmatter that does not parse gives no hit; the approval gate of D1141 already holds it. The frontmatter key list is copied from the approval gate's and a test compares the two. For a skill or agent the gate refuses only a shell server the old file did not have with the same name, command and args, so the body of a file that already holds one stays editable (a descriptor, one file of one server, keeps the plain rule: changed bytes are refused). Only the top-level `skills/<slug>/SKILL.md` counts, in the gate, lint and the approval preview alike. The walk over the frontmatter visits each node once per name, so an alias bomb costs as much as the file is long.

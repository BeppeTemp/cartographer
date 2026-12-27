---
topic: sync-provisioning
amends: D1141
amended_by: D-new-skill-commands-ask
---

# D2772 — An approval binds what runs, not the whole folder

**Decision.** An approval of a hook, skill, agent or MCP descriptor binds an **approval hash**
(`<scheme>:<hex>`, first scheme `v1`) over what runs: every non-Markdown file of the artifact with its path, bytes
and execute bit; every file of a hook (`hook.json`'s `command` is free text, so a `.md` it names runs); the
frontmatter block of a skill's `SKILL.md` and of an agent's file, not their bodies; an executable `.md` whole; for an
MCP descriptor the parsed descriptor without its cosmetic `requires` label. A `SKILL.md` whose body holds the
dynamic-command token of Claude Code (a `!` right before a backtick, code fences included) is covered whole, and so is
a file whose frontmatter the two readers disagree on. The server computes the hash and sends it as a manifest field;
the client never trusts it and recomputes it from the files it received, wherever an approval is judged or recorded.
The signature envelope stays at version 1 and is untouched: the hash is a pure function of the files the signed
`content_hash` already covers, and signing a new field would make every older client reject every signed artifact.
An approval stands when the stored approval hash equals the one recomputed under the stored scheme, else when the
stored content hash equals the artifact's; a stored value that is empty, malformed or of an unknown scheme authorizes
nothing by itself.

Existing approvals migrate lazily. An approval stored with only a `content_hash`, or under an older scheme, that
still stands on what the server serves gets the current `approval_hash` at the next `sync` (recomputed from the
artifact's own files, nothing else of the entry changes) or at the next `approve`, which records both hashes. A
`sync` that did not pull every KB, a dry run, an unreadable machine file and an artifact without files fill nothing.
So an upgrade asks for nothing again, and a later rule change adds a scheme next to `v1`, keeps the old computation
and migrates the same way.

**Why.** An approval bound to the whole folder asked again for a README typo or a skill-body edit, which teaches people
to approve without reading. What needs the person's decision is what runs. The client recomputes because the machine
file decides what installs, and a server-sent value is only as trustworthy as the server D1141 refuses to treat as
consent.

**Alternatives rejected.**
- Signing the approval hash: the envelope is fixed at version 1, so older clients would refuse every signed artifact.
- Trusting the server's value: a server that lies about it would widen what an approval covers.
- A sorted-keys JSON form of the descriptor: Go matches struct keys case-insensitively and the later wins, so a key-case
  reorder could change the endpoint under one hash; the parsed `MCPServerSpec` is what the client and the launcher act on.
- Re-asking everyone on upgrade: a burst of prompts for approvals that still stand.

**Consequences.** D1141's closing sentence, "no install of what runs on the machine without an approval for its exact
hash", is replaced by: *no install of what runs on the machine without an approval for what it runs: the scripts, the
hook files, the execute bits, the frontmatter that declares `hooks`, MCP servers or `providers`, and a skill body that
runs commands stay covered; a signature is never consent.* Next to the line on ungated skills, which already install
their bodies without a prompt: an edit to the body of a gated skill or agent, or to a non-executable Markdown file of
its folder, now reaches the machine without one; a `SKILL.md` body holding the dynamic-command token is covered
whole; agent bodies are prompts and stay out. The residual: a script that executes or sources a non-executable `.md`
of its own skill folder is no longer re-asked when that file changes, so the approval preview adds `note: this file
refers to <path>, which is not covered by the approval` when a shown file names such a file. The "exact hash" wording of
D906 and D2042 is read as the approval hash from here on; they are not rewritten. A future change here must keep the
fall-back to `content_hash`, the client-side recompute, and the rule that a new scheme never invalidates a stored one.

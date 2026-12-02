---
topic: project-governance
amends: D2323
---

# D2507 — The repository is developed with Claude Code only; Kiro CLI leaves the process, not the product

**Decision.** The repository is developed with one client, Claude Code. The generated
`.kiro/agents/cartographer-<role>.json` definitions, `make kiro-agents`, their parity test and
the table of differences between two clients in `CONTRIBUTING.md` §Working with an agent client
are removed; that section keeps, as a list, what the process relies on in the client. `.kiro/`
is git-ignored whole, as what `cartographer sync` provisions there for a maintainer's own KBs.
The rest of D2323 holds: `AGENTS.md` canonical with one-line `CLAUDE.md` imports, the skills and
role bodies as real directories of `.claude/`, no symlink in the tree. The product's support for
Kiro (the provisioning matrix, `docs/harnesses.md`) and the maintainer's probes of it as a
product client (`cartographer-audit-clients`, the release-candidate acceptance) are untouched.

**Why.** The second client was not used to develop the last releases: the generator, the
eleven definitions and the test kept a path nobody exercised, which is the cost D992 named.
Every change of a role's name, description, model or tools still had to regenerate them.

**Alternatives rejected.** Keeping the definitions without the test: they rot unseen. Keeping
the generator for a later return: a return is one revert of this change, with its test.
Removing the product support too: users run Kiro; this decision is about how the repository
is developed, not what it supports.

**Consequences.** A Kiro session on this repository follows the sentence for any other client
(read `AGENTS.md`, follow a skill as a plain procedure). Bringing a second development client
back needs a new decision with its definitions, a test of them and the table again.

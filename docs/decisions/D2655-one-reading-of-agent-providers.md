---
topic: sync-provisioning
---

# D2655 — An agent's providers value is read once for its approval and its translation

**Decision.** The approval check of an agent reads the frontmatter the way the translator does (`okf.SplitFrontmatter`, then `ParseFrontmatter`, then YAML for the `providers` value). An agent with a `providers` value that is not empty once parsed, in any spelling, needs the client's approval, as does one that declares hooks or MCP servers at any depth of the text the translator reads. A skill's `providers` is never emitted, so it is not gated.

**Why.** Two readings of one file can disagree: the YAML reading ends the block at a `...` line and sees a block scalar or a quoted flow map as a string, while the translator parses that string again and copies its fields into the client's native file. Deciding from the translator's own value leaves no spelling for the two to part on.

**Alternatives rejected.** Gating only a `providers` entry that names hooks or MCP servers: it needs the same second parse as the translator and drifts with every native field a client adds. Making the translator use the YAML reading: it would change what existing agents emit.

**Consequences.** An agent whose `providers` holds only inert keys now waits for `cartographer approve`, including one installed before the rule; `status` says why. A new native field needs no gate change. The gate and the translator must keep sharing the okf split.

---
topic: sync-provisioning
---

# D2657 — Apply writes only over what the lockfile records

**Decision.** `Apply` writes a skill, agent, hook destination or client MCP entry only when the lockfile records it for that projection (or another projection that shares the path); anything else that already exists is the user's, and that one artifact is left out with a warning that names it. Cartographer's own entry names and the Cartographer token variable are not available to a KB descriptor.

**Why.** The lockfile is the only record of what the client created, and prune removes what the lockfile says. Adopting a file or entry that merely sits at the destination made a user's own file replaceable by a KB artifact and then deletable when the KB retired it, so the boundary between "ours" and "theirs" must be the record, not the path or the name. The cost is that an install made before the lockfile existed, or after it was lost, waits until the user moves the old file away.

**Alternatives rejected.** Adopting a destination whose content carries our provenance stamp: the stamp is plain text anyone can copy. Moving the user's file aside into a backup: it still changes files the user did not ask about. Failing the whole sync: one stray file would stop every other artifact, and the condition is not a wiring failure. Parsing the user's TOML and JSON to tell their entry from ours: the client files are edited textually on purpose.

**Consequences.** A new writer into a shared destination asks the lock first (`ownershipHold`), a dry run and `status` ask the same question as the real run, and the left-out artifact is reported without failing the sync or counting as drift. A hook registration in a settings file is stripped only when its command lies under this projection's own hook directory.

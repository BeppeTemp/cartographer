---
topic: sync-provisioning
---

# D2666 — A client JSON config is written only over the bytes it was merged from

**Decision.** `safewrite.WriteFileAtomicNoFollowIfUnchanged` takes the bytes the caller read and merged into; just before the rename it reads the file again and, when it differs, writes nothing and returns `ErrChangedUnderneath`. `configurator.Apply` then merges again from the new bytes, once; a second change is a refusal (`ErrConfigChanged`, which is also an `ErrUnusableConfig` so it stays a per-provider refusal with exit 3) naming the file; the lines that print it say to run again, never "not valid JSON".

**Why.** The sync runs in a session-start hook while the client saves its own state into the same file (`$HOME/.claude.json`): a rename over bytes we did not read discards that save (#2639). The window was the whole merge; it is now the gap between the re-read and the rename.

**Alternatives rejected.**
- A lock file or `flock`: the client does not take it, so it protects nothing.
- Retry without limit: a client that rewrites the file continuously would hang a hook that has a timeout.
- Fail at the first mismatch: a single save of the client is ordinary and recoverable.

**Consequences.** The check is compare-then-rename, not atomic: a write inside that gap is still lost, the residue of not sharing a lock with a client. Only the MCP entry write and removal of a client JSON config (`configurator.Apply`, `Remove`) use it; hook registrations (`provisioning/hooksettings.go`) and the legacy OpenCode/Codex file cleanups still use the plain atomic write, a follow-up; the TOML blocks and the other shared files (D58, #1502) are unchanged. A new read-merge-write of a shared JSON file uses it, with the bytes it read.

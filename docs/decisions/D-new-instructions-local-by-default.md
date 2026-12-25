---
topic: client-configurator
---

# D-new-instructions-local-by-default — a new workspace binding keeps the instructions block out of versioned files

**Decision.** `workspace bind` takes `--instructions local|tracked|none` and stores `local` by default. `local` uses a client's local instructions file only where the client documents one (Claude Code's `CLAUDE.local.md`, Antigravity's `.agents/rules/cartographer.md`); any other client gets the standard project file only while git does not track it, and otherwise no block, said in one line.

**Why.** A hand-made bind edited a tracked `CLAUDE.md` or `AGENTS.md`, which puts a KB's text in a diff of the person's repository. The cost: a client with no local variant gets no instructions in a repository that tracks its file, until the person asks for `tracked`.

**Alternatives rejected.**
- Migrate stored bindings silently: moving a block out of a tracked file edits the repository on a timer-run sync. The key absent means `tracked`, and only an explicit re-bind moves the block.
- Invent a local file for the other clients, or use `AGENTS.override.md`: no client documents the first (D50), and the second replaces the repository's `AGENTS.md`.
- Apply the mode to hook registrations and MCP entries too: their rules for tracked files are separate and stay derived-only.

**Consequences.** Sync and status take the destination from one function (`localInstructions`). A block the lock records in another file is removed when the destination changes, except that a derived binding, and a `local` one that wrote it (lock `instructions_mode`), leave one in a file git tracks: only an explicit re-bind or unbind takes a block out of a tracked file. A client older than the key ignores it and writes into the standard file.

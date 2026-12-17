---
topic: sync-provisioning
amends: D2777
---

# D100002 — `nu` is a detected shell, not a limit of the detection

**Decision.** `nu` (Nushell) is in the shell table of `contract.MCPShellCommand` with `xonsh` and the POSIX-style shells, so `nu -c "..."` is refused at the write gate, shown at approval and observed by lint like `bash -c`. D2777 lists `nu` among the shells outside the table that are not detected; that item no longer holds.

**Why.** The code detects `nu` and a test pins it (`mcpshell_test.go`), while the limits list of D2777 said the opposite, so a reader taking the decision at its word would think `nu -c` passes the gate. `nu` runs a command string like any other shell, and a stricter table costs nothing a descriptor author needs: the program and its arguments go in `command` and `args` apart.

**Alternatives rejected.** Rewriting the sentence of D2777 in place: the record would stop saying what it said when it was accepted. Dropping `nu` from the table to match the record: it would open a way round the gate for a shell that interprets a string.

**Consequences.** Of the shells D2777 named as outside the table only `wsl` remains undetected. The rest of its limits list holds. `docs/sync.md` already lists `nu` as detected.

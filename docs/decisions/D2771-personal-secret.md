---
topic: skills-services-secrets
---

# D2771 — A personal secret comes from the OS keychain, read with the system tool

**Decision.** A descriptor's `env` and `headers` values may cite `${keychain:<service>/<account>}`, the third reference form beside `${VAR}` and `${secret:...}`. `cartographer mcp exec` reads it at each start on this machine only, by shelling out to the system tool by absolute path (`/usr/bin/security` on macOS, `secret-tool` from `/usr/bin`, `/usr/local/bin` or `/bin` on Linux), read-only, in a minimal environment (`HOME`, `USER`, `LOGNAME`, `LANG`, and on Linux the session bus variables) that never holds the Cartographer token, with a 10 second limit. The approval binds the reference through the descriptor's content hash, so editing the service or the account asks again. The reader lives in the client package only (`internal/boundaries`): the server never sees a keychain.

**Why.** A personal credential (a token that belongs to one person, not to the team's KB) must stay out of the KB, the server and every client file, yet a descriptor has to be able to use it. The OS keychain is where the person already keeps it. The reference names a local item, not a value moved anywhere, so no target needs binding beyond the text the hash already covers. An error is a fixed sentence per exit status naming `service/account` because the reader's stderr is the one place a value could appear.

**Alternatives rejected.**
- A Go keyring library: a dependency with its own cgo and D-Bus surface, linked into every client, for two commands the systems already ship.
- `PATH` lookup of the reader: a descriptor or a shell can put another binary first; a fixed list is the limit, and a tool installed elsewhere is not found.
- Writing the keychain from Cartographer: nothing needs it, and it would make Cartographer a place secrets are stored.
- A Windows reader now: no built-in tool prints a stored credential (it needs `CredRead` through P/Invoke) and the Windows CI job does not run on a pull request. Windows fails the launch with a clear error; the approval is not refused.
- Binding the item's content: a value rotation would need a new approval, like a changed token, which D2491 avoids on purpose.

**Consequences.** The item stays readable by any process of the same user, the agent's shell included: the reference keeps the value out of the KB, the server and client files, not from a local agent. A value `security` prints as hex reaches the server as hex. A reader's environment is an allow-list: a new variable it needs is added by name, never inherited wholesale.

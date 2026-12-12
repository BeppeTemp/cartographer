---
topic: transport-auth
---

# D2776 — A token entry may name a file that holds its secret

**Decision.** A token entry of `auth.tokens` may carry `token_file: <absolute path>` instead of `token`: the value is read from the file at start (strictly, for every transport and every `auth.mode`) and again at a reload of the configuration, where a file that is bad keeps that entry's previous token. The read is bounded (`hooks.ReadBoundedFile`: stat through the link, regular files only, 4096 bytes, never an open of a FIFO or device) and a failure is a class (`unreadable`, `not_regular`, `empty`, `too_long`, `bad_format`), never a path's content or a value.

**Why.** A Kubernetes Secret volume or a CSI driver rotates a secret by swapping a file, with no configuration change; an inline or `${NAME}` token needs an edit and a restart. The entry needs an `id` because the derived principal (`tok-<digest of the value>`) would change at every rotation, in the audit and in the reloader's counts. An invalid file after start keeps the previous value instead of refusing the reload: refusing would hold back every other change of the same reload, and dropping the entry would lock out its caller, which is the outage a rotation must not cause. At start the same defect stops the server, as a malformed inline token does.

**Alternatives rejected.**
- Reading the file from the environment form (`CARTOGRAPHER_TOKENS`): the flat form has no keys and replaces the list; extending its syntax would make every `|` and `,` in a path a hazard.
- A relative path, or `~`/`${NAME}` in it: the working directory of a pod is not a contract.
- Falling back to no token, or open authentication, on a bad file: it would turn authentication off by a typo in a mounted file.
- A file inside the credentials directory with any name: `CredentialFile` looks up `<kb>.<kind>` and `default.<kind>` there, so a token file named `default.token` would be read as a git credential; inside the directory the base name must end `.auth-token`.

**Consequences.** A new path in a reloaded configuration must be valid or the reload is refused (no previous value exists for it); a path that leaves the configuration drops its state. The state of last good values is created by the strict resolution at start and owned by the caller of `config.ResolveTokenFiles`. The bounded-read helper lives in `internal/hooks` because `internal/config` already imports it and `internal/hooks` imports no other package. No token value, file content or path may enter an error or a log line of this path.

---
topic: deployment-release
---

# D100053 — A server file whose `kbs[].name` holds a URL character does not load

**Decision.** `config.Load` refuses a `kbs[<i>].name` that holds `/`, `\`, `:`, `@`, `?` or `#`: the server does not start, and the error names the entry by its index, never by its value. `ValidateKBName` refuses a value that holds `://`, `@`, `?` or `#` without repeating it, for `registry.kb`, a rename and every command that takes a name. A name derived from a remote (`RemoteKBName`) is that of the redacted URL when the raw one holds a credential, and empty, so the entry is skipped, for a remote that is not shown.

**Why.** A KB's name is logged, listed among the skipped KBs, answered to a client and joined to the data folder, so it is as visible as the error text D1619 keeps clean. A URL typed as a name (a `remote` pasted into the wrong key) holds the credential the URL did, and a `/` or `..` in it leaves the data folder. Refusing at load is the only place where no later message can repeat the value. It costs a server that has such a name its start until the entry is fixed.

**Alternatives rejected.** A warning for one minor version: the value is logged and listed in the meantime, which is what the rule is for. Redacting the name where it is shown: every printer has to remember, the same objection as D1619 to redacting at print time. Quietly replacing the name: the KB would be cloned and mounted under a name the operator never wrote, and its credential files (`<name>.token`) would stop matching.

**Consequences.** A new place that reads a KB name from a file the operator wrote validates it with `ValidateKBName` or refuses it by index. A KB whose name was derived from a remote with a query or a fragment gets the shorter name, so it is cloned again under it and its old folder stays.

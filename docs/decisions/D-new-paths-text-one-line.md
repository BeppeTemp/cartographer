---
topic: sync-provisioning
---

# D-new-paths-text-one-line — A description of paths.yaml with a control character is served on one line

**Decision.** A `description` in `paths.yaml` with a control character (`unicode.IsControl`: line break, tab and C1 included) is a `contract_malformed` finding, but its entry stays: each run of control characters and spaces becomes one space. A `default` with one is a bad default like any other, and its entry is left out. Format characters are accepted. This completes D263.

**Why.** Clients print this text, and a client serves itself from servers of any version while a server serves clients of any version, so both sides guard it. A description on several lines (`|` in YAML) was valid, so files on disk may hold one; the cost is that such a file now has a finding and `artifact_write` refuses it until it is fixed.

**Alternatives rejected.**
- Leaving the entry out: its key would stop resolving and its repository would be unbound.
- A finding with the raw text served: older clients would still print it on several lines.

**Consequences.** `PathRegistryMalformed.Kept` marks a finding whose entry is in the registry; a reader that says "left out" must check it.

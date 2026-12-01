---
topic: skills-services-secrets
amends: D2037, D1894
---

# D2491 — An MCP approval binds where its secret references point

**Decision.** Approving an MCP descriptor that cites `${secret:<concept>#NAME}` records, besides the descriptor hash, a
hash over the sorted `concept#NAME -> target` entries (a sops file and pointer, a resolver hook key, or a
`secrets_source` file and key; targets only, never a value). `cartographer approve mcp` prints the targets, and the
launcher reads each name's target with its value in the same `secret_resolve` read (`targets: true`) and refuses to start
when the set differs from the approved one: `secret references changed; approve again`. A token whose write rules on a KB
are all scoped (maps, journals, types) or carry `secrets: none` cannot write `secret_refs` or `secrets_source` there.

**Why.** What a launched server receives is decided by two things: the descriptor and the concept that says what each name
resolves to. Approving only the descriptor bytes leaves the second one to whoever may write that concept. Binding the
target makes the approval cover what is actually resolved, while a value rotation (`secret_set`) keeps the targets and
needs no new approval. Restricting who may write the pointing fields keeps the reference to a person with secrets
authority. The cost: an approval made before the binding existed has none, so a descriptor that cites secrets needs one
new approval, a client needs a server that answers `targets`, and the binding is enforced only by a client at 0.30.1 or later: an older client launches what the descriptor resolves to, so every machine that runs a launcher must be updated.

**Alternatives rejected.** Hashing the values: a rotation would force a re-approval and the client would have to keep a
digest of a secret. Reading the targets in a call before the one that reveals the value: a change between the two calls
would go unseen. Letting an approval without a binding pass: it would accept any target. Only the write restriction: it
does not cover a concept whose content changes under a token that keeps the authority, and an existing approval would
follow it.

**Consequences.** The rule of D1894 widens: a token whose write rules on a KB are all scoped (maps, journals, types) holds no
secrets authority, so `secrets_restricted` also answers it on `secret_refs` and `secrets_source`, on any argument naming them,
and on `concept_move`, `concept_archive` and `supersede` of a concept that holds them (the stored frontmatter of the source
decides). A role that wrote those fields through scoped rules needs an unselected rule without `secrets: none`. The
other paths that change a concept (a whole-KB writer with authority) are covered by the launcher binding. Any new way to resolve a reference must return its target in the same read as its value. A new write
path of concept frontmatter must stay behind the `secret_refs` and `secrets_source` check of
`Policy.WithholdsSecrets`. Current behaviour: `skills-services-secrets.md` §Secrets for an MCP server.

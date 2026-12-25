---
topic: transport-auth
amends: D1894, D261
amended_by: D-new-client-secrets-default-none
---

# D2785 — A client token says whether it holds secrets

**Decision.** A role rule's `secrets` takes a third value, `allow`, next to the omitted key and `none`: it compiles to exactly the permission of the omitted key (`NoSecrets` false), on a write rule, a read rule and a `writes: drafts` rule, so nothing a token may do changes. In 0.33 a `kind: client` token whose unselected rules (legacy `scopes` included, read-only rules too) leave secret authority or secret-file visibility implicit gets a warning, logged once at start and again only when a reload changes the set, and a `client-token-secrets` finding in `cartographer doctor`. 0.34 will make `secrets: none` the default of such a rule; this decision records the announcement and the explicit value, the enforcement is a separate change.

**Why.** D1894 gave a rule the means to withhold secrets and D261 made `rw` authority over every secret, but a `client` token, the "service" token of `mcp-clients.md`, kept both by the absence of a key: what a token holds rested on something nobody wrote, and `mcp exec` reveals through it. A default of `none` covers read-only client tokens too, because `none` is not inert on a read rule: it hides the KB's secret files in the Atlas. A deprecation announced in the commit title, the page that defines the contract and the upgrade notes (D2601) gives an operator a release to write the value down before the default moves.

**Alternatives rejected.**
- Flipping the default in the same release: a service that runs `mcp exec` would stop working on upgrade with no notice.
- A per-token `secrets:` key instead of the rule's: the rule is already where `none` lives, per KB.
- Warning about `human` tokens: a `human` token is the operator's own, every bare admin token included, and a warning on every deployment names no action.
- Naming a token by its derived `tok-…` id: it needs the token value, which `doctor` reads without expanding `${NAME}`; a token is named by its `id`, or `#<index>`, in the start log and in `doctor` alike.

**Consequences.** `config.ImplicitSecretClients` is the list of tokens the 0.34 default would change, pinned in its test to what `Policy.AllowsSecrets` and `Policy.SecretsVisible` report after the implicit rules are forced to `none`, so it cannot drift from the policy code; the enforcement reuses it as its migration list. A server before 0.33 refuses `secrets: allow` at start (`validateRule`), so a ConfigMap shared during a rolling upgrade stops the old replicas at their next restart: the value is written only once every replica runs 0.33 and removed before a rollback to 0.32. `config.AuthTokensFromYAML` reads the `auth` block leniently (no `${NAME}` expansion, no validation) for `doctor`; a role a plugin supplies is not expanded there.

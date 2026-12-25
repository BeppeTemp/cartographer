---
topic: transport-auth
amends: D2785
---

# D-new-client-secrets-default-none — A client token holds no secrets unless a rule says so

**Decision.** The rules of a `kind: client` token default to `secrets: none`, read-only rules included; `secrets: allow` keeps the secret authority and the visibility of the secret files. `human` tokens are untouched; `surveyor` and plugin-bound tokens stay `none` whatever they say. The compiled `Permission` carries `SecretsAllowed`, and `buildSnapshot` forces `NoSecrets` on every permission of an unbound client token without it, after role rules and legacy `scopes` are unioned.

**Why.** D2785 announced it: a service token kept authority over every secret by the absence of a key, and `mcp exec` reveals through it. Enforcing in `buildSnapshot`, like the surveyor and plugin forcing, leaves no path to a permission that escapes it, at start and on reload. It costs a breaking change: a token that relied on the omitted key is refused with `secrets_restricted`, and a token with only `scopes:` needs a role to keep secrets.

**Alternatives rejected.**
- Applying the default in `rolePermissions`: it does not know the token kind and never sees legacy scopes.
- A per-token `secrets:` key: the rule is where `none` and `allow` already live, per KB.
- Keeping read rules visible: `none` hides the secret files on a read rule, and the default is `none`.

**Consequences.** `NoSecrets` alone cannot tell "omitted" from "allow", so a new compile path must set `SecretsAllowed` only for a written `allow`; a test of the default has to go through the token store, as a `Policy` literal skips the compile. `config.ImplicitSecretClients` is now the list of tokens the default took secrets from, pinned in its test to what the token store enforces. The start log and `doctor` notice stays for one minor and is removed by a later change.

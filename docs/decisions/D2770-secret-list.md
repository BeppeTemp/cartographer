---
topic: control-plane
---

# D2770 — `secret_list` shows which concepts declare secrets

**Decision.** A read tool, `secret_list`, lists the concepts that declare secrets (`secret_refs`, or the legacy `secrets_source`) with their names, where each name points, the caller's `authority` and whether the server's age key is a recipient of the files (`decryptable`). It shows each caller exactly what `concept_read` shows that caller for those two fields, and never a value. It is a whole-KB read (`resourceWhole`), audited as a read, in the agent profile, and not in `secretTools`.

**Why.** An agent could not learn that a KB has secrets, nor the names a concept declares, except by `concept_read` of every page. The docs already say that reading the names of a concept's `secret_refs` through `concept_read` stays allowed for a `secrets: none` caller ("names and pointers, never a value"), and nothing in the code withholds them from a read: so the tool gives the targets (file, pointer, `hook:` reference) to every caller too. Withholding them "as the Atlas does" would protect nothing, since the frontmatter says the same. It walks every concept, so a scoped caller must not see a partial picture: it is refused at the gate (`needs_whole_kb`), like the other whole-KB tools.

`decryptable` reads the clear `sops:` block of each file (`sops.FileRecipients`, built on the path guard and read cap of `Decrypt`) and compares it with the public keys of the KB's identity file. It never runs `sops` and never decrypts, so it cannot leak a value; an absent file, a symlink, a file over the cap, unreadable metadata and no key are all `false` with no text of the cause. For a hook reference the key is given only to a caller with authority, because it tells which resolver hooks the server has configured.

A concept whose `secret_refs` does not pass `parseSecretRefs` (one bad entry, a duplicate, an unconfigured hook) or whose `secrets_source` does not pass `secretsSources` is `invalid: true` with no names: `secret_resolve` resolves nothing for it, and a partial parse would show names it would then refuse.

**Alternatives rejected.**
- Withholding targets from a `secrets: none` caller: it reads them from the page today; the withholding would only make the tool disagree with `concept_read`.
- Putting `secret_list` in `secretTools`: it would refuse the callers who may read the names already, instead of telling them `authority: false`.
- Listing a legacy file's keys: that needs the plaintext structure of the file, hence a decrypt; the file alone is what the frontmatter holds.
- Globs in `secret_refs`: they touch the approval binding (D2491) and the name rule (D1278); they move to a later roadmap item.

**Consequences.** The `agent` and `access=read` cells of `TestFixedCallCostBudget` are raised by the measured delta of the tool (241 bytes at 1 KB, 429 at 9 KBs, rounded up to 50): 33250 and 42950, 14550 and 19950. The tool names are public contract (`TestDocsToolNamesExist`, `TestToolTableMatchesRegistry`). A future tool that shows secret metadata shows a caller no more than `concept_read` shows it, and never opens a file it was not told to under `secrets/` for a value.

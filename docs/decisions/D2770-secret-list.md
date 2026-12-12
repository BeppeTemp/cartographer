---
topic: control-plane
---

# D2770 — `secret_list` shows which concepts declare secrets

**Decision.** A read tool, `secret_list`, lists the concepts that declare secrets (`secret_refs`, or the legacy `secrets_source`) with their names, where each name points, the caller's `authority` and, for a caller with authority, whether the server's age key is a recipient of the files (`decryptable`). It shows each caller exactly what `concept_read` shows that caller for those two fields, and never a value. It is a whole-KB read (`resourceWhole`), audited as a read, in the agent profile, and not in `secretTools`.

**Why.** An agent could not learn that a KB has secrets, nor the names a concept declares, except by `concept_read` of every page. The docs already say that reading the names of a concept's `secret_refs` through `concept_read` stays allowed for a `secrets: none` caller ("names and pointers, never a value"), and nothing in the code withholds them from a read: so the tool gives the targets (file, pointer, `hook:` reference) to every caller too. Withholding them "as the Atlas does" would protect nothing, since the frontmatter says the same. It walks every concept, so a scoped caller must not see a partial picture: it is refused at the gate (`needs_whole_kb`), like the other whole-KB tools.

`decryptable` reads the clear `sops:` block of each file (`sops.FileRecipients`, built on the path guard and read cap of `Decrypt`) and compares it with the public keys of the KB's identity file. It never runs `sops` and never decrypts, so it cannot leak a value; an absent file, a symlink, a file over the cap, unreadable metadata and no key are all `false` with no text of the cause. `decryptable` is given only to a caller with authority, because it tells a `secrets: none` reader whether a file exists and what state it is in. For the same reason a caller without authority parses a `hook:` entry without asking the registry, so a configured and an unconfigured resolver read alike (list and `used_by`); only a caller with authority has the concept `invalid: true` for an unconfigured hook.

`used_by` answers the reverse lookup (which concepts cite a file, a pointer or a hook key). It is validated by the grammar of a `secret_refs` entry before anything is read, and a target that does not validate (the grammar, and the printable and 512-byte bounds of a hook key for the pointer and the hook segments) is a fixed error that never repeats the text. It is a no-oracle rule: the lookup reads concept frontmatter only and never stats, opens or decrypts a file under `secrets/`, so an absent file, an uncited file and an uncited pointer answer the same empty list and it tells a caller nothing the pages do not. Its audit records the validated, canonical target (attached with `withResultAudit`, not in `auditResourceFields`), and a refused target records nothing. The hint "secret_list shows which concepts declare secrets" joins the error of a concept with no declaration, and `targets` of `secret_resolve` gets a description.

A concept whose `secret_refs` does not pass `parseSecretRefs` (one bad entry, a duplicate, an unconfigured hook) or whose `secrets_source` does not pass `secretsSources` is `invalid: true` with no names: `secret_resolve` resolves nothing for it, and a partial parse would show names it would then refuse.

**Alternatives rejected.**
- Withholding targets from a `secrets: none` caller: it reads them from the page today; the withholding would only make the tool disagree with `concept_read`.
- Putting `secret_list` in `secretTools`: it would refuse the callers who may read the names already, instead of telling them `authority: false`.
- Listing a legacy file's keys: that needs the plaintext structure of the file, hence a decrypt; the file alone is what the frontmatter holds.
- Globs in `secret_refs`: they touch the approval binding (D2491) and the name rule (D1278); they move to a later roadmap item.

**Limit of the no-echo rule.** The audit of a `secret_resolve` keeps the `concept_id` the caller asked for (a page name, as the audit does for every read tool), so a value pasted into `concept_id` lands in the audit even though the error never repeats it. `TestSecretValuesNeverEchoed_ThroughTheServer` leaves that one field out of its audit scan for that reason.

**Consequences.** The `agent` and `access=read` cells of `TestFixedCallCostBudget` are raised by the measured delta of the tool (241 bytes at 1 KB, 429 at 9 KBs, rounded up to 50) and again for `used_by` and the `targets` description (+339 / +340 agent, +214 / +215 `access=read`): agent 33600 and 43300, `access=read` 14800 and 20200. The tool names are public contract (`TestDocsToolNamesExist`, `TestToolTableMatchesRegistry`). A future tool that shows secret metadata shows a caller no more than `concept_read` shows it, and never opens a file it was not told to under `secrets/` for a value.

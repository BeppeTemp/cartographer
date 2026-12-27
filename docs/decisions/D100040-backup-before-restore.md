---
topic: sync-provisioning
amends: D139
amended_by: D-new-sync-removes-its-own
---

# D100040 — A hand-edited artifact is copied before it is rewritten

**Decision.** Before a skill, agent or hook whose files differ from the recorded hash is rewritten,
the client keeps one copy of the files the lock owns, replaced whole by the next one, in
`.cartographer-backups/<provider>/<scope>/<kind>/<name>/` of the client directory, owner-only.
It covers the restore of D139, an ordinary update over an edit and `reconnect` (in a workspace only
what its disconnect removes: an edited artifact it keeps is not copied). A copy that cannot
be written refuses that rewrite. A restore stays a rewrite, never a merge: nothing reads the copy
back. A rewrite or a removal that fails keeps the old lock entry, so the copy stays pending:
until a run records the rewrite, those bytes never replace the copied version. The copy primitive (`internal/provisioning/backup.go`) comes first; until a caller passes it
a folder, `sync` behaves as D139 says.

**Why.** The restore is right, the server being the source of truth, but losing the edit is
irreversible. Restoring anyway when the copy fails would lose the edit exactly when the disk is in
trouble; the cost is an artifact that stays in drift until the cause goes. A link is never read,
and a link or a file over 1 MiB (8 MiB and 200 files an artifact) is named, not copied, and does
not block the restore. A copy outlives the edit: whatever a person typed into a file, a token
included, stays in a 0600 file of the same user, and no secret scanner is run on it.

**Alternatives rejected.**
- A copy beside the artifact: the client would load it as a second skill.
- Copy only on a restore: an update over an edit loses the same bytes at the same write.
- A history of copies: it needs an expiry rule.
- Restore with a warning when the copy fails: the person learns of the loss after it.

**Consequences.** Every write in the folder goes through `safewrite` and nothing there is removed
with `os.RemoveAll`. `SOURCE.env` is left out, being regenerated. What `disconnect` or a prune
removes is not copied, and neither is an `mcp` entry or the instructions block.
A sync drops the copies of the artifacts that left the lock in that run, never every copy the lock
does not name: entries it holds out of `Apply`, and those `reconnect` removed but did not reinstall,
keep theirs.

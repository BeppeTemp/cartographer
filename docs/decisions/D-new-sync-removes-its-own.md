---
topic: sync-provisioning
amends: D100040
---

# D-new-sync-removes-its-own — sync removes only what it installed and keeps a copy of a changed file

**Decision.** A `skill`, `agent` or `hook` entry of the lockfile is read only when its
path is where Cartographer puts that artifact, in either scope; an entry of another kind,
except `mcp` and `instructions`, is ignored. Before a prune removes an artifact whose
files differ from the recorded hash, or that has none, they are copied to
`.cartographer-backups`; when the copy would not be complete, nothing of the folders it
leaves is removed.
`reconnect` copies before it removes too: a copy that would leave a file out (a link, a
file over 1 MiB) stops it with exit 2 and nothing changed.
A file an update drops from a folder that stays follows the same rule, file by file.

**Why.** The lockfile is data: a path that stays inside the client directory could still
name any file of the user. A removal is the one write after which nothing comes back, so
it must not take the only copy of an edit. The cost: a changed skill that leaves the KB
leaves a copy behind, and one that cannot be copied stays installed until the person
moves or deletes the files. An entry written before the recorded hash existed is copied
even if nobody touched it.

**Alternatives rejected.**

- Keep the changed files in place: the client would go on loading a skill the KB
  dropped, and a reinstall would stop at "a file of yours is in the way".
- Remove with the files that could not be copied named, as a rewrite does: nothing comes
  back in their place.
- Accept only the destinations of the section's own scope: older releases used folders
  that are today cells of the other scope.

**Consequences.** A new destination of an artifact must be one `lockedArtifact` accepts, and
a destination that moves must keep accepting the old folder, or the upgrade leaves an
orphan. A client that is not built in is judged by the shape of the path, since its
plugin may have moved its folders or be missing; for it, the generated companion of any
built-in hook mechanism is accepted too. The copy taken before a removal is marked and no
sweep takes it: a later copy of the same artifact replaces it, `disconnect` removes it.
D100040's "what `disconnect` or a prune removes is not copied" holds for `disconnect` only, and for
`reconnect` its file that is named, not copied, now blocks the restore.

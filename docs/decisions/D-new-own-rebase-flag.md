---
topic: concurrency-git
amends: D100047
---

# D-new-own-rebase-flag — the proof of ownership also holds the flag git itself records

**Decision.** The server's rebase starts with `--no-rerere-autoupdate`, and a rebase is the server's
when the open state's `orig-head` and `onto` are the two commits the server started with and the state
folder records that flag as `allow_rerere_autoupdate`, holding exactly that text. A rebase started by
hand, between the same two commits, has no such file and is never undone. `RebaseOntoAutostash` runs
where git finds the repository, so in a KB that is a folder of a larger one the marker, the state and
the abort resolve in the same top-level git dir.

**Why.** The marker's two commits can be met by an operator who starts the same rebase by hand, and the
abort then undid a rebase that was not the server's. The flag is written by git itself when the rebase
starts and dropped when it ends, so it is proof an operator's rebase cannot meet by chance (checked with
git 2.54 on both rebase backends: with the flag the state folder holds `allow_rerere_autoupdate` with
that text, without it there is no such file), and checking it costs one read. The top level resolution
fixes the other defect: in a KB inside a larger repository the rebase state git uses is at the top
level, so a marker written for the folder's git dir proved nothing and a server killed mid-rebase was
left there. The cost: a rebase left open by a server older than 0.34 holds no flag and needs the
operator, and a start does not look into a KB inside a larger repository.

**Alternatives rejected.**
- The marker's two commits alone (D100047): an operator's rebase between the same two commits meets it
  and is undone.
- A pid or a time as the proof: a pid or a time proves nothing after a restart (D100047).
- Resolve the state dir at the top level everywhere, `RebaseInProgress` and `gitStatePath` included: a
  folder with no `.git` of its own is still not judged by the repository around it elsewhere, and those
  two keep their per-folder meaning.

**Consequences.** The server's rebase path always starts with `--no-rerere-autoupdate`: a later rebase
that drops the flag is never undone as its own, at the sync or at a start. In `RebaseOntoAutostash` the
marker, the state check and the abort resolve in one git dir. The two limits are said in `concurrency.md`
§Operator recovery. D100047 holds except where this record says: the undo is still only
`git rebase --abort`, the marker still names the two commits, and an autostash-only state is still never
touched.
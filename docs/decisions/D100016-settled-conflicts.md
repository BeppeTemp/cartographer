---
topic: concurrency-git
amends: D33
---

# D100016 — A conflict exists only while the histories are apart

**Decision.**

1. A registry entry is settled when HEAD contains its remote commit, or the current `origin/<branch>` (the commit was force-pushed away): it is removed, with whatever resolution it holds.
2. The resolution is not applied: both versions are in HEAD and its history, and a recorded `edit` text was made without the newer remote text. Every answer names each resolution not applied, from a note kept in memory until that page conflicts again.
3. Only the marker leaves the page, wherever the sync moved it: it gets back the `status` it has in HEAD, HEAD's own bytes when nothing else differs, and any other uncommitted edit stays.
4. What git cannot read settles nothing: the entry stays.
5. The last resolution syncs first, whatever the freshness window says. A page that changed on the remote loses its resolution, a page that conflicts only now is registered and pending, a clean rebase settles everything.
6. Offline, the resolution still goes through on the last commit seen, and the answer says it is not pushed.
7. A sync pulls nothing when HEAD contains `origin/<branch>`: rebasing an unpushed merge would flatten it and conflict again.

**Why.** The registry says what was true at the last sync, and both the write refusal and the merge were decided on it as if it were true now: writes stayed blocked by conflicts that were over, a resolution overwrote text the remote had added since, and a merge of an old remote commit was answered as done while its push was refused. A KB must still take writes without a network, which costs an unpushed merge that may conflict again at the next sync.

**Alternatives rejected.**

- Comparing each page with HEAD in the resolution: writes would stay refused until an agent resolved a conflict that is no longer there.
- Fetching without the rebase before the merge: it would merge a commit whose new conflicts the registry does not hold, and the merge would be refused.
- Persisting what was settled: a new state file for a note that only has to reach the agent that was resolving.

**Consequences.** Anything that decides on the registry after the histories may have moved drops the settled entries first. The last `git_conflict_resolve` call contacts the remote.

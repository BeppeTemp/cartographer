---
topic: client-configurator
amends: D2582
---

# D-new-kb-tree-clone — a person mounts a KB's group with `kb clone --tree`; `contains` still mounts nothing by itself

**Decision.** `cartographer kb clone <url> --tree` follows `contains` from a root KB, shows what it found and, after one yes, clones the KBs of the root's group and restarts the service once. The server, sync, timer, registry and hooks never act on `contains`.

- The group is the root's `kbregistry.RemoteKey` minus its last segment: subgroups are in; a sibling or parent group, another host or port are out. A root with a one-segment path, or a local one, has none. No KB of the tree can widen it, and the key judged is that of the address about to be contacted.
- No address outside the group is contacted before its own yes or `--include`; `--yes` answers for the group only, and an `http://` or `git://` one is never offered. What an accepted KB contains is judged against the same group.
- The client is bound per folder: the root with `--subtree`, so the KBs below it are read-only and install nothing. An existing binding of the folder is not replaced.
- A child on the root's host is tried in the root's own form first, then as declared; never `http://` or `git://` unless the root uses it.
- Redirects are off for every git command of the tree, and stay off in the config of each child's clone.
- A KB whose http(s) address differs from the root's in scheme, host or port is not mounted when the server would send it `default.token`.
- The mount name is the item's `name`, which is what the relation resolves by. At most 64 KBs (what a subtree binding serves) and 8 levels below the root. No push probe: `doctor` makes it.
- The keys of every KB listed are recorded in the root clone's local git config (`cartographer.tree`): no remote can write it.
- A KB added to the tree later is not mounted: `status` of a local server names it, reading the clones only, until it is mounted or the command has listed it. `sync` runs unattended and `doctor` speaks only of what is wrong. `setup` only offers the tree.

**Why.** Finding and cloning each child by hand does not scale to a team's tree. `contains` is text written by whoever writes the parent, so following it contacts addresses somebody else chose, with this person's credentials. D2582 says nothing is fetched *because of* `contains`, so that declaring it costs a reader nothing; that holds for everything automatic. Here a person asks, sees the list and answers, and `contains` is only where the list comes from. The cost: a group spread over hosts needs one answer or one flag per extra KB.

**Alternatives rejected.**
- Mounting from the server or from sync: a writer of one KB would make other machines contact addresses and serve them.
- One confirmation for every host: one answer would send credentials anywhere a parent names.
- Each parent's own group: a child would widen it.
- Asking for each KB of the group: the answer is the same for all, twenty times.
- An entry per KB in the server file: a cloned folder is already discovered.
- A provider-level `subtree`: `subtree` is a property of a folder's binding (D2768).
- Mounting a new child by itself: it is the same act as the first time, and needs the same yes.

**Consequences.** The server gains no code path that reads `contains` to fetch or bind. A KB mounted under another name than the item's does not resolve. Whatever is added to the walk keeps the redirect variables on every git command and judges the address it hands to git.

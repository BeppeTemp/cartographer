---
topic: client-configurator
amends: D254
---

# D3013 — The update check covers the installed plugins, and only informs

**Decision.** `update notice` and `update check` also ask the git source of each enabled plugin for its refs
(`git ls-remote`). A plugin pinned to a version tag is behind when a higher stable version tag exists; one that follows a
branch, when the branch is at another commit. The answer is cached like the release check's, and `status`, `doctor` and
`plugin list` read only the cache. The `update_check` switch governs both checks, on by default. The notice names at most three plugins and leaves both the command and the approval
to the person.

**Why.** `update_available` compares the installed tree with the approved one, so it is silent about a version nobody
fetched, and `plugin update` on a pinned tag fetches the same tag and answers "up to date". A plugin stayed behind, or
its repository was deleted, with nothing on the machine saying so.

**Alternatives rejected.**
- A plugin that checks the others: a script cannot read the client config, and `status` and `doctor` would not show it.
- Fetching the newer tree in the background: it writes to the store unasked, and a deleted source would fail each time.
- Reusing `update_available`: it means "fetched, not approved", and its fix is `plugin approve`.
- The forge's release API: it binds the check to one provider and misses a repository that only pushes tags.
- A switch of its own: two keys for one question. The hosts asked are those the user installed from.

**Consequences.** A session start contacts, once a day, the git host of every plugin, private ones included, with the
user's own git credentials and without prompting. A notice never approves (D1739): the approved version stays active. A
moved version tag is not reported. Whoever controls a remote chooses its tag
names, so only a plain `X.Y.Z` in the form of the pinned tag is ever printed. A source that fails is reported by `doctor` only after a day of failures, so an
offline machine is not told that its plugins are gone.

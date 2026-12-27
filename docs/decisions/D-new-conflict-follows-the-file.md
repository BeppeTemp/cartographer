---
topic: control-plane
amends: D1259
---

# D-new-conflict-follows-the-file — Settling a conflict follows the file it is on under `artifacts: r`

**Decision.** A rule with `artifacts: r` withholds `git_conflict_resolve` on an open conflict of `kind: artifact`
whose path is outside `data/`, for every strategy, and no other. The registered entry decides, at dispatch and
again under the git lock.

**Why.** The tool settles artifact files too, so a token denied artifact writes could still choose what a skill,
agent or hook holds. An asset under `data/` counts as page content, because `asset_write` already lets such a
token change it. The cost: a KB held by a conflict on an artifact now needs a token that may change artifacts.

**Alternatives rejected.**
- Adding the tool to the list of artifact write tools: it would withhold it for pages too.
- Judging by the look of the `concept_id`: `hooks/run` can be a page id or a file.

**Consequences.** `tools/list` does not change: it does not depend on a token's rules. With no matching entry, or a
registry that cannot be read, the policy allows the call and the tool answers its own error.

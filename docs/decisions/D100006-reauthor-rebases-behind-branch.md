---
topic: concurrency-git
amends: D1063
amended_by: D-new-rewritten-remote
---

# D100006 — `kb reauthor --apply` rebases a branch that is only behind, and `doctor` flags a KB whose writes carry no author

**Decision.** `cartographer kb reauthor <kb> --apply` no longer refuses a branch that is behind
`origin/<branch>`: when the commits ahead are linear, unpublished and rebase without a conflict, it
rebases them onto the upstream itself (the rebase the next sync would do), then re-authors and pushes,
all under the process lock it already takes and with the same compare-and-swap `update-ref` for the
rewrite. It refuses on a conflict (the rebase is aborted, nothing changed) with text naming the next
steps, and still refuses a merge or root commit ahead and a commit another remote ref holds. `doctor`
gains a `writer-identity` warning for a KB of the local server with an `origin` whose writes carry no
`Cartographer-Author` (no deciding `identities` entry, no global git identity).

**Why.** The refusal said "let the server sync first", which an agent reads as a divergent history for the
operator to reconcile, when the clone is just old: a remote that moves between the refused push and the
recovery (the normal case on a shared forge) made the command unusable. The rebase of linear, unpublished
commits is what the sync does anyway, so it adds no new risk; the rewrite after it only touches commits
no one else has seen (D1063).

**Alternatives rejected.**
- Telling the operator to run any write so the server syncs: it works only when the server is up and the
  push path is not blocked, and leaves the decision to an agent.
- Rewriting first and rebasing after: a conflict would then hit rewritten commits and leave the repair half done.
- A `kb_status` field: the server does not know the client's `identities` or git config, so the finding is
  client-side only.
- Prompting for an identity in `connect` or at the first write: it changes the onboarding flow and goes through a plan.

- Sharing the server sync's reserved-file auto-resolution: it settles a conflict with a merge commit, and
  a range holding a merge cannot be re-authored, so a reserved-file conflict refuses like any other.

**Consequences.** The rebase commits as the configured identity, so `--apply` needs one, as before. A
conflict is settled through the server's conflict tools, then the command is run again. The `doctor` check
stays silent when the global git config selects an identity per folder (`includeIf`), which only the bridge
resolves.

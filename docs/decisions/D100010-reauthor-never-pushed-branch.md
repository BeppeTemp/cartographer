---
topic: concurrency-git
amends: D1063
---

# D100010 — `kb reauthor` re-authors a branch that was never pushed, from the root

**Decision.** When `origin/<branch>` does not exist after the fetch, `cartographer kb reauthor <kb>` no
longer refuses: every local commit is unpublished, so the range is the whole history, root commit
included. The root is recreated with `commit-tree` and no parent, keeping tree, dates and message, like
every other commit of the range; `--apply` then pushes as a first push, creating the remote branch. The
dry run says there is no upstream yet, and `--json` reports an empty `upstream` with `no_upstream: true`.
A merge anywhere in the history and a commit that another remote-tracking ref already holds are still
refused. The push-refusal hint is unchanged.

**Why.** The commonest refused push for an author is the very first one: a KB created on an empty forge
project whose push rules reject the scaffold's author. The hint pointed to `kb reauthor`, which refused
for lack of an upstream, leaving only unmounting and recreating the KB. With no upstream nothing has
been published, so rewriting from the root carries the same guarantee as D1063's range.

**Alternatives rejected.**
- A different hint for a KB with no upstream (configure the identity, then unmount and recreate): it
  throws the local commits away and keeps two recovery paths for one refusal.
- A separate command for the first push: the same check and rewrite under a second name.

**Consequences.** The "published history" check compares the whole history with every remote-tracking
ref, so a never-pushed branch started from an already-pushed one is refused as published history.

---
topic: transport-auth
---

# D100005 — A drafts token moves a draft with rewrite_links when no concept links to it

**Decision.** Amends D2775. A token whose only write rule on the KB is `writes: drafts` may call `concept_move` with link rewriting (the default `rewrite_links: true`) when no concept page outside the moved set links to a moved page (an expanded concept's satellites count as moved) and no `index.md`, root or map, outside the token's write grant does either: link rewriting also edits those index files, and the token stays inside its grant. Index lines in the maps the token may write stay rewritten by the server. The check (`draftsMoveLinkers`, `WalkConceptsLinkingTo`) runs in the move's authorization, so it runs again under the git lock on the post-sync graph. The curated and generated `index.md` lines that name the draft are rewritten by the server in the same commit, as on create and delete. When a concept does link to a moved draft the move is refused as `drafts_only`, naming the linking pages and indexes the caller may read (up to five, then "and more"; never a count, and only "other pages you cannot read" when none is readable) and the way out: a token that may write them moves the draft, or the links are removed first.

**Why.** D2775 refused `rewrite_links: true` because it writes pages of any status, and `rewrite_links: false` is refused by the write gate whenever a page has a linker. A Map's own index line is always a linker, so a drafts token could never move a draft listed in a curated index. An index is not a concept and the server maintains it; only a concept linker makes the rewrite a write of a page the rule does not cover.

**Alternatives rejected.**
- Docs only (a drafts token cannot move a draft listed in an index): leaves the token unable to do the one move it is meant for.
- A third `rewrite_links: "index"` value: a schema change for a case the server can decide from the graph.
- Rewriting draft linkers too: the rule is about the pages a token writes; admitting some linkers by status would make the gate depend on pages the caller did not name.

**Consequences.** The gate reads the link graph for a drafts token's move (one walk, candidates only, D248). A linker added between dispatch and the lock is caught by the repeated check. `concept_merge` stays closed to a drafts-only token.

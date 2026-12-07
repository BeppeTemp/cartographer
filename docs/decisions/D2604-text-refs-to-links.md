---
topic: control-plane
---

# D2604 — A text reference to another KB is a lint finding on demand

**Decision.** `kb_text_cross_ref` reports a hand-written `<name>:<id>` when the name is a mounted KB (or alias) other than this one and the page exists there; the finding carries the fix `link_text_ref` (the token becomes `[[kb:<name>/<id>]]`). The check belongs to the whole-KB lint only: no write evaluates it, nothing blocks on it, no unattended repair runs it. The finding names the target KB in `OtherKBs`, so only a caller who reads that KB whole sees it. Text references are read in the graph view beside the cross links, never as edges, and their target KBs and page existence enter the cached-body fingerprint and the lint-cache stamp.

**Why.** Pages written before cross-KB links, or by an agent that did not know the form, cite another KB as plain text, invisible to the graph, to `broken_cross_kb_link` and to `cross_link_rewrite`. The `word:path` shape is ambiguous (`http:x`, `note:x`), so a token counts only when the name is mounted and the page exists: the finding is conservative and cannot become a false alarm on prose. It costs a scan of every body with a colon at graph-view build.

**Alternatives rejected.** Evaluating it at write: a write would start refusing pages for prose, and a body would be judged against another KB's state. A declared regex per KB: configuration for a guess the mount list already answers. Converting a reference to a missing page into a broken link: it would manufacture findings from text nobody wrote as a link.

**Consequences.** The cached lint and cached bodies of a KB depend on the KBs its text references name, like on its links. `CrossLinkedKBs` lists them, so the Atlas revision suffix (`crossRevisionSuffix`) follows the rights on those KBs too, as it must for a finding shown per caller; `CrossLinkedFrom` does not (a text reference is no inbound edge). A change to the token rules changes `ExtractTextRefs` and `RewriteTextRef` together: they share one scanner.

**The repair.** `kb_repair` with `check: kb_text_cross_ref` rewrites the tokens through `RewriteTextRef`, planned from findings filtered by the caller's rights (a KB the caller cannot read whole gives no plan item, byte-identical to a missing target) and applied only by an explicit call (the check is not auto-repair-safe, so the background and write-time repairs never run it), under the usual dry-run and `if_match` split. A target page that vanished between listing and apply is not a failure: `broken_cross_kb_link` reports the link afterwards. A reference to a missing page is left as is: no finding, no fix.

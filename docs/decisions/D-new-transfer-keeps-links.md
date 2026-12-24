---
topic: control-plane
---

# D-new-transfer-keeps-links — A transferred page keeps its links, as cross-KB links in the source

**Decision.** `concept_transfer` turns each link a concept of the source had to a moved page into `[[kb:<target>/<id>]]`, label and section kept. This amends D760 and D2412.

**Why.** D760 left plain text because a cross-KB link syntax would have had to be understood by lint, the graph, the Atlas and every client. That is done (D2398, D2412), and plain text loses the reader's way to the page. The cost, accepted: a reader of the source KB sees the target KB's name.

**Alternatives rejected.**
- Plain text (D760, and D2412 which rejected turning these links into cross links): the accepted exposure above outweighs it.
- A `keep_links` flag: keeps the lossy mode alive.
- A cross value in `superseded_by` or `provenance`: both are in-KB ids, and a `kb:` value would be a contract change in lint and the graph. `superseded_by` is still cleared, `provenance` still reported.
- Cross links in map and root `index.md`: they are no concepts, so a cross link there is never checked, is no edge and is never retargeted by a later move. They stay plain text, and a curated entry of the moved page is still removed.
- A cross form for a moved asset: a cross link names a concept id, so the dangling link is still only reported.

**Consequences.** With no cross state (no mounts, a mount without a name, or a name the link syntax cannot hold) a link becomes plain text as before and `source_notes` says why, because such a link resolves nowhere and is never rewritten. A transfer back turns the links into `[[<id>]]` through the D2412 follow-up, which needs whole-KB write on the KB that holds them: a slot-scoped writer leaves them, and lint reports them. A server older than 0.29.2 refuses a page holding a cross link (D2398).

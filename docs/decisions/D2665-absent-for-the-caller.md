---
topic: control-plane
amends: D306, D312, D1099
---

# D2665 — A page, KB or commit a caller cannot read is, for it, an absent one

**Decision.** Every answer to a caller that does not read the whole KB is the answer the same history gives on a KB without what the caller cannot read. A link to such a page is a broken link (write gate, scoped lint, the Atlas lint, concept and graph views); a hidden page is no linker, no citer, no target and no successor; a KB outside the token answers as one that is not mounted; a move onto a slot held by a page or directory the caller cannot read is refused as `outside_scope`, naming neither. The commit cursor is the same rule applied to history: `head` and the ids of the event stream are the newest commit that changed a page the caller reads; when the window holds none, `changes_since` returns the caller's own `from` unchanged (never empty, so feeding it back never turns into a window by time) and the stream keeps its own cursor server-side, sending `from` as the id of the last frame.

**Why.** The doc promise is that existence outside the perimeter is not observable. Filtering a result computed on the whole KB leaves the existence of a page readable in the difference between two answers; computing the answer on the readable KB removes it. The whole-KB live census of D1099 stays: it is a count, not a page.

**Alternatives rejected.**
- Filtering findings by the page they sit on: a finding on a visible page still exists exactly when a hidden page does.
- An empty `head` when nothing visible changed: fed back as `from` it silently becomes the default window.
- Refusing every write that touches a link to a hidden page with its own error: tells hidden from absent by the wording.

**Consequences.**
- A page reached only by links from pages the caller cannot read is an `orphan` for that caller, and a write linking a hidden page is refused like one linking a missing page.
- A refusal of a move onto an unreadable slot remains, because the slot cannot be overwritten; a free slot is accepted. The `reset` event's `too_many_commits` still reflects the volume of hidden commits and is a coarse residual.
- A new read view that reports a link, a count or a commit of the KB goes through the visible-KB computation, not a filter, and gets a row of the derived-view harness.
- Two residuals remain, both coarse: the `orphan` exemption for the only live page of an archive or of the KB counts the whole KB (D1099), a one-bit fact about how many live pages exist; and `too_many_commits` counts hidden commits in the gap.
- Known cost: for a caller that does not read the whole KB, the Atlas lint judges the readable KB per request (`ScopedCheckVisible` over every readable page) and a `hello` or `reset` of the stream reads the last 30 days of history; neither is cached yet, so both grow with the readable KB.

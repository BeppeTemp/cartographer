---
topic: data-plane
amends: D150
---

# D2654 — Any URI scheme is no link, and one fence rule serves headings and links

**Decision.** A markdown href that starts with a URI scheme
(`^[A-Za-z][A-Za-z0-9+.-]*:`) is never a concept link, where only `://`,
`mailto:` and `kb:` were excluded. The fence rule (`okf.FenceKinds`: a fence
closes on a run of its own character at least as long as the opener's) lives in
`okf` and serves heading parsing (`ListHeadings`, `ExtractSection`,
`SectionHashes`) as well as link masking and lint; `kb.FenceKinds` is the same
function. Amends D150.

**Why.** `[call](tel:+3906123)` and `data:` links became concept ids, hence a
graph edge and a `broken_link` the write gate refuses. Headings used a looser
rule (any line starting with the marker closed a fence), so a `# comment` after
an inner three-backtick line of a four-backtick block was a heading for
`concept_read` and the section index while lint and masking saw code.

**Alternatives rejected.** Adding `tel:`, `sms:` and `data:` to the list: the
next scheme fails the same way, and an id cannot hold a colon anyway. Teaching
`okf` the stricter rule by a second copy: that is how the two rules diverged.

**Consequences.** A relative path with a colon before its first `/`
(`a:b.md`) is no longer a link; `ops/kb:x` still is. A section hash can change
for a page with a nested fence, once.
A fence now closes only on a run at least as long as its opener, so on a page
whose long opener was closed by a shorter fence the headings and the section
hashes shift (the lines up to the real close are code): a cached `if_match`
section hash there fails once as `stale_write`, and is read again.

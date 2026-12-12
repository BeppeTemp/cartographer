---
topic: control-plane
---

# D2787 — a full rewrite that loses half a page is refused, and so is a body written with literal escapes

**Decision.** Two guards sit in the write path. `degraded_rewrite` refuses a full rewrite (`concept_write`, or a `write` operation of `concept_batch`, over an existing page) whose new body has at most half of the old body's bytes or drops a `##` section the old body had; `force: true` waives it. `escaped_newlines` is a lint check, avoidable at write, so the write gate refuses a body that went through JSON twice (literal `\n`, and `\"` beside it, outside code) and answers with the corrected body as a raw content block; it has no waiver.

**Why.** An agent that resends a whole page it never read loses what it did not read, and a body encoded twice becomes one line of literal escapes; both were caught only by a person reading the diff. `degraded_rewrite` is a handler refusal and not a gate finding: it needs the old body, which the gate sees only through a git diff, and the gate takes no waiver (D907) while this rewrite is sometimes meant. `force` waives that and nothing else, and is recorded in the audit event of `concept_write`. It is a safety net against an accidental rewrite, not an access boundary: there is no per-token or hook policy over it, and it is audited and visible to the veto hook through the arguments.

**Alternatives rejected.**

- A `write_veto` plugin for the size rule: the hook judges the request, never the content of the page it replaces.
- Making `escaped_newlines` `AutoRepairSafe`, or part of `kb_repair(check: "*")`: repair-on-write and the doctor's `"*"` would rewrite prose where `\n` is legitimate, the silent correction the design excludes. It is fixable (`kb_repair` naming it applies the fix) and marked `ExplicitRepairOnly`.
- A bare count of `\n`: a Windows path, a UNC path or LaTeX (`\nabla`) has hits. The check wants a signature: at least two hits, more hits than real line breaks, and one hit that starts a line (`\n`, `#`, a list marker, a digit and a dot, a capital).
- Putting the corrected body in the finding's `fix.to`: the refusal is a JSON text block, which would escape the text again. The finding carries `fix {kind, field}` and one raw text block per refused page follows it.
- A minimum page size for the size rule, or a heading-rename detector: a tiny page rewritten shorter is refused and `force` is one argument away; a renamed heading is a drop of the old name for the same reason.

**Consequences.**

- Section rule: headings are `kb.H2Lines` (outside code), equal when `lint.FoldHeading` is, counted as a multiset; reorder and `###` drop nothing. A page that still holds exactly the `##` headings of the template its `shape` names (a page just made by `concept_new`) skips the section rule, because its template checks judge the result, and keeps the size rule; a template whose headings hold `{{var}}` never matches.
- Order of refusals: a stale `if_match` answers `stale_write` first, then `degraded_rewrite`, then the rest of the operation's validation. A `dry_run` batch reports both guards like a real call.
- `force` on a batch `write` is accepted, on a `patch` refused (`force applies to delete and write operations only`). `concept_patch`, batch `patch`, `concept_new`, `concept_expand`, `concept_merge`, `concept_collapse`, `concept_transfer` and `supersede` are never checked.
- `escaped_newlines` keeps a constant message and `Count`, so the gate compares it by count: removing hits from a page that had the finding is not a new finding. Text inside code spans is left as written, so a double-encoded body with a block fenced mid-line is neither flagged inside it nor unescaped there.
- A client that rewrote existing pages in full with a much shorter body now gets `degraded_rewrite` and must patch or pass `force: true`; `concept_write` and `concept_batch` grow in `tools/list` by one property and one sentence.

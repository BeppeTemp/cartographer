---
topic: control-plane
---

# D2781 — kb_review observes short-form instructions that only kb_guide serves

**Decision.** `kb_review` lists an artifact observation, `instructions_binding_on_demand`, for a KB whose `instructions.md` is in the short form (neither `block: full` nor `rules: locked`) and whose body is over 1024 bytes. It is decided by size alone: the text is never read for keywords. Its message gives the byte count and the two settings that keep the text in every session. A keyed directive is not a delivery path.

**Why.** The managed block of a short-form KB carries routing, maps and skill names only (D1182); the rest of `instructions.md` reaches the agent if it calls `kb_guide`. An author who writes binding rules there is told nothing. Size is the one signal that needs no guess about language: a short file costs nothing to put in the block, a long one is a choice the author should make knowingly. The threshold, 1024 bytes, is above the 736-byte scaffold of `kb create` (D325), so a new KB does not raise it; a test fails if the scaffold grows past it. It costs a fixed constant, not a setting (D907), and an author with a long reference-only file sees one item that a reasonable maintainer may leave.

**Alternatives rejected.**
- A lint check: it needs a definite fix always better than the current state (D947), and a rule-free, on-demand `instructions.md` is a legitimate shape; the observation is the right category.
- `kb_status` conformance or the block size report of `status`/`sync`: the first only counts what lint and review find, the second reads one client's block on disk and warns about the opposite problem (too big), and cannot see a KB bound nowhere.
- Keyword detection ("must", "always"): language-bound and guessable; rejected.
- Suggesting a keyed directive: on main `generateKBInstructions` drops the curated body, directives included, from a short-form region, so a directive reaches the block only inside text already in it (D162).

**Consequences.** The detector reads the file through `contract.KBInstructionsFile`, the reader the block uses, so lint and the block cannot disagree on what the curated body is; a symlinked or missing file reports nothing. The item closes on page state only (write `block: full` or `rules: locked`, or shorten the body), never on a dismissal. It may raise the review total of `kb_status` and so `doctor_suggested`. Relates to D947, D1182, D1656.

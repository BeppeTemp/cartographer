---
topic: control-plane
amends: D1279
---

# D100012 — The fields of a batch operation are checked too

**Decision.** `concept_batch` and `import_session` check the keys of every `write`, `patch` and `delete`, and of every item of `edits`, before anything is written (`expand` keeps its own, stricter check: `id` and `if_match`, no other key whatever its value). A key the schema does not declare is always refused; a declared key that this operation does not take is refused only when it carries a value (not `null`, `""`, `false`, an empty list or object). The refusal is a preflight refusal, a tool result with `isError`, naming the operation, the field and the fields the operation takes. D1279 still holds for the top level and for the free-form objects, which are not checked.

**Why.** A `write` with `content` for `body` committed an empty page, and a `delete` with `if_mach` removed the page without the concurrency check, both answering OK.

**Alternatives rejected.**
- Refusing every field the operation does not take, whatever its value: the schema declares the union of the fields, so a client may fill the unused ones.
- A schema per operation: it grows every `tools/list` (D285).

**Consequences.** A client that sent ignored fields with a value now gets the whole batch refused.

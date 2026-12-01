---
topic: sync-provisioning
---

# D2489 — One key grammar for placeholders, paths.yaml and paths set

**Decision.** A placeholder key is any non-empty text without `{`, `}`, a backtick or `|`, and without a Unicode control character or whitespace other than a plain space (`okf.ValidPlaceholderKey`). `paths.yaml` (strict on `artifact_write`, tolerant on read) and `cartographer paths set` both accept exactly that, so `shared_drive`, `Claude_Home` and a repo key in `host/owner/name` form are declarable. This amends D263, which said each key is a slug. `PlaceholderRe` is not narrowed: the parser still reads any key without braces.

**Why.** The parser, `paths set` and `paths.yaml` had three grammars, so a KB could cite a key it could not declare, and every write of a page citing it was refused as `unknown_placeholder`. The refused characters are the ones that could not be shown safely: a key declared only in `paths.yaml` whose default exists is written verbatim into a Markdown table cell of the instructions block every agent reads, where a newline would add a line and a backtick or `|` would break the cell.

**Alternatives rejected.** Narrowing the parser to the slug: breaks every existing citation. Keeping the slug in `paths.yaml`: leaves the citations undeclarable. Escaping the key in the instructions table: changes what agents read, and a key with a newline has no sensible rendering anyway.

**Consequences.** Every key accepted before is still accepted. `paths set` now refuses a key with braces, which it stored before and which could never match a placeholder. The grammar guards the keys declared in `paths.yaml` and set with `paths set`. A key only cited in a page (`PlaceholderRe` is still `[^{}]+`) and resolved through the operator's own config or the repo index is not covered: a known gap, left to a follow-up. A new place that prints a key verbatim relies on this predicate, so widening it needs the same review.

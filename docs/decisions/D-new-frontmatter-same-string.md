---
topic: data-plane
amends: D2653
---

# D-new-frontmatter-same-string — a frontmatter value is quoted so that it reads back as the string that was written

**Decision.** The serializer quotes whatever an unquoted write of it would not read back as the
same string: beyond D2653's cases, a value that starts with a YAML syntax indicator (`|`, `>`, `*`,
`&`, `%`, `@`, a backquote, `!`, `?`), the words `=` and `<<`, a control character (U+0085, U+2028,
U+2029 and a byte order mark included), and anything a YAML 1.1 or 1.2 reader takes for null, a
boolean or a number — `123`, `1.5`, `0x1F`, `true`, `null`, `~`, `1_000`, `.inf`, `.nan`, `yes`,
`no`, `on`, `off`, `y`, `n` included, the two spellings recognised together. List items follow the
same rule, per item. Three limits the code requires: **a date stays unquoted** (the `timestamp` of
every page is one, and quoting it would touch every page for no reader of ours); **a field the page
writes as an unquoted number or boolean stays unquoted**, also when a tool changes it to another
number — `concept_read` gives every value as text, so an agent that sends back `"3"` for
`priority: 3` means the same value — a list's items included, and an item the page wrote in quotes
stays quoted; **a number or boolean sent as such in the JSON stays unquoted**, a number with the
text it was sent with. The content hash renders the frontmatter through a function of its own, the
old quoting kept apart from the writer's, so no page's hash changes. Amends D2653: the round-trip
contract now covers what is quoted and the page's own writing form.

**Why.** The old serializer quoted only the delimiters, a leading `-` and edge whitespace, so
`code: 0123` was written back bare and every YAML reader took it for a number, `mark: *x*` for an
alias, `version: 1.10` lost its last zero, `flag: yes` for a boolean. The hash may not move:
`ContentHash` goes through `CanonicalString`, and a hash that changes at the upgrade breaks every
`if_match` taken before it. The page's own form has to survive a whole write-back: quoting a bare
`3` the page's author wrote turns `priority: 3` into `priority: "3"` on the next unrelated patch, a
line change nobody asked for, and the server's own numbers and booleans (`stale_after`,
`harvest_after`, `glossary`, a template's open-sections key) set as strings change the answer of
`kb_review`. The cost: a page shows the new quotes only on the lines it is written, no page is
migrated, and a value already stored as a bare `|` reads empty and cannot be recovered.

**Alternatives rejected.**
- Change the hash's rendering with the writer's: every page's hash changes at the upgrade and every
  `if_match` and change check taken before it fails; the hash keeps the old rendering in its own
  function, with a comment that says why it must not change.
- Quote uniformly, fields the page wrote as bare numbers or booleans included: the page's own lines
  change on the next unrelated write, and an agent sending back what `concept_read` gave it as text
  would see its `priority: 3` become `priority: "3"`.
- Rewrite every page once to apply the new quoting: a huge diff and every hash moving, for nothing a
  line that changes when its page is next written does not already give.
- Quote dates too: a date is the type its author meant, `2024-01-15` bare reads as a date for every
  YAML reader, and our parser reads it as the same string either way.

**Consequences.** The writer's quoting (`serializeScalar`) and the hash's rendering
(`canonicalScalar`) are two functions: changing the hash's changes the hash of every page, and the
code says so beside it. Entries remember the form — `unquotedNumberOrBool` per key, `listUnquoted`
per list item — `Set` keeps both, `CarryWritingFormFrom` takes them key by key for the whole writes
of `concept_write` and of a batch over an existing page, and `applyFrontmatterMap` marks the values
and the list items the JSON sent as numbers or booleans. The server's own numbers and booleans are
set as such, so their lines do not change. No page is rewritten for this. D2653 holds except where
this record says: a scalar read in quotes is still written quoted while its value is unchanged, and
the round-trip guarantee now covers the values quoted above.
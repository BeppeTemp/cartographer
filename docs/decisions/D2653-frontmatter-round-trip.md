---
topic: data-plane
amends: D1558
amended_by: D-new-frontmatter-same-string
---

# D2653 — An unrelated write keeps every value the parser read

**Decision.** Parsing a frontmatter key and writing it back with an unrelated
write keeps its value, in five cases D1558 left open. An indented run under an
empty key that is not a plain `- item` list (a comment between items, an item
that is a map) stays whole as an `okf.Block`; text after a flow list's `]` that
is not a comment makes the value a plain scalar (`title: [WIP] Fix sync`); a
quoted scalar that spans lines is joined with the YAML folding rules (a break is
a space, a blank line a newline); a scalar written in quotes is written quoted
again while its value is unchanged; `---` directly followed by `---` is an empty
frontmatter block. Amends D1558: the round-trip contract now covers lists,
flow tails, multi-line scalars and quoting.

**Why.** The serializer regenerates every key line on any write, so each value
the parser dropped or misread was lost from the file by the next unrelated
`concept_patch`: items after a comment, the tail of a title, the opening quote of
a description, the string type of `version: "1.0"`, and a page whose empty
frontmatter `RepairConcept` doubled.

**Alternatives rejected.** Refusing these pages with `malformed_frontmatter`:
they are valid YAML and the pages D162 imports. Interpreting nested lists as a
data structure: the subset has no nested values (D1313), a verbatim `Block`
keeps them without a new type. Remembering the original quote style (single or
double): the write needs only the type, so it is always double-quoted.

**Consequences.** A multi-line quoted scalar is written on one line (its value
is unchanged, its line breaks are not). A `- item` list with comment or blank lines between items still reads as a
`[]string` with every item, so every typed reader works unchanged; the entry
keeps its raw lines and writes them back verbatim while the value is unchanged,
and as a normal flow list once it changes. Only a run holding a `- key: value`
item or a continuation line is an `okf.Block`, as before: a reader that needs
its structure parses the text. A quoted scalar that is overwritten, even with the same text
through `Set`, keeps its quotes only when the text is identical.

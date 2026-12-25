# Source authority — trust the source, not the page

A page is as reliable as the sources it cites. Trust is therefore recorded **once, on the
`Source`**, and every page that lists that Source in `provenance` inherits it. Do not express how
much you trust a source with `confidence` on the pages you write from it: when the source turns out
wrong, page-level marks have to be found and changed one by one, while one field on the Source
changes them all. `confidence` stays for an agent's own synthesis.

## The field and the order

- Each `Source` carries `authority: <level>`, a free frontmatter field the server stores and does
  not interpret.
- The KB declares its levels **in authority order, highest first**, as the allowed values of that
  field on the ledger journal: `map_update` of `sources` with
  `field_values: {"Source": {"authority": [<highest>, ..., <lowest>]}}`. That argument replaces
  **all** the map's `field_values`: read them first with `map_list` and send the merged object, or
  the other fields' allowed values are lost. Lint then reports a value outside the list.
- `authority` stays optional: never list it in `required_fields`. `source_register` has no
  `authority` argument, so a required field would make the write gate refuse every registration
  (`missing_required_field`), the Surveyor's included. It is set with a `concept_patch` after the
  registration.
- The KB's `instructions.md` says the same order in one sentence, so an agent that never reads the
  contract still knows it.
- A Source with no `authority` ranks **below** every declared level, and the report says so.

An example ladder, to adapt per KB (the names are the KB's, not the server's):

| Level | What it covers |
|---|---|
| `normative` | contracts, standards, signed decisions, the law |
| `official` | the system's own documentation, the vendor's manual |
| `observed` | the live system: a snapshot, a log, the code at a revision |
| `team` | meetings, threads, tickets, emails |
| `agent` | an agent's trace or synthesis, never checked by a person |

A correction made by a person (`source_kind: correction`) takes the level of the role that made it,
which the KB states in the same sentence of `instructions.md`.

## Using it

- **At registration** (`source_register`, then the first `concept_patch`): set `authority` from the
  KB's order. Ask the operator when the source fits no level; never invent a level.
- **On a conflict while ingesting**: the rule does not change, the existing claim is left as it is
  and a `Contradiction` is opened. Its body adds one line, `Favours: <Source ID>` with the two
  levels, so the operator resolves it quickly. Two sources at the same level: the more recent
  `timestamp` is favoured for facts that change over time; otherwise the line says `Favours: none`.
- **When answering**: say which level backs a claim when it matters, and flag a claim whose only
  sources are below `team` (or the KB's equivalent).
- **When a source is found wrong**: lower its `authority`, or record the error in its body, once;
  the pages that cite it are found with `concept_list` with `where: ["provenance=<Source ID>"]`, not
  by searching (`truncated`: continue from `next_offset`). The Source's own record, with its
  `cited_by_ids`, is in `source_list` with `status: "*"` and `scope: <Source ID>`; `scope` is a
  prefix, so a longer ID may come with it. A token narrowed to maps or journals is refused an ID
  there: pass the ledger's name (`sources` by default), with `limit: 500`: the default keeps the 50
  oldest and does not say it cut.

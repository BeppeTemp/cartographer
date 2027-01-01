# Designing a KB: Maps, page types and relations

Read this before the first `map_create` of a new KB, and again when a KB that exists is being
reshaped. It is guidance, not a contract: the server enforces none of it beyond what a Map declares.
The decisions are the operator's; your job is to propose a design, show it as text, and wait.

## Where to start

1. **Purpose.** One sentence: who reads this KB and what it lets them do. Then the three questions
   it must answer first ("how do I restart X", "which client uses Y", "why did we choose Z").
2. **Subjects and events.** List what the KB talks about. Things that persist and change
   (systems, clients, services, decisions, procedures) live in **Maps**; things that happen once
   and are dated (incidents, meetings, releases, weekly notes) live in **Journals**.
3. **A small first layout.** Two to four Maps, the `sources` journal (`source_register` needs it)
   and at most one journal of events. Leave every Map flexible (`concept_types` empty) until a type
   has a shape worth enforcing.
4. **A first slice.** Five to ten pages written by hand, or one source ingested with
   `cartographer-kb-ingest`. Then run the convergence check below before planning a campaign.
5. **Then the contracts.** Templates per type, `field_values`, `artifact_prefix`, `paths.yaml`:
   each when the pages show it is needed, not upfront. One exception: decide the **source
   authority order** before the second source arrives (which source prevails when two disagree);
   the convention is in `cartographer-kb-ingest`, `references/source-authority.md`.

## Maps: one question each

- Give every Map a `description` in `map_create` (one line, at most 140 characters): what goes in
  it and what does not, with no dates or counts that would go stale.
- A Map answers "where does a page about X live?" with no hesitation. Test the layout with five
  real subjects: if one fits two Maps, merge them or sharpen the criterion; if one fits none, the
  layout has a hole.
- Cut by **subject**, never by source system or team: `confluence/` or `jira/` Maps duplicate
  every subject the sources share. Where a fact came from is the Source's job (`provenance`).
- No `misc/`, `other/` or per-person Maps: they become the place nothing is found.
- A Map past about 150 pages, or one whose pages form two clear communities
  (`atlas_overview` with `structure: true`), is two Maps. A Map still under five pages after the
  first campaign folds into its neighbour.
- Names are short lowercase nouns in the KB's language (`runbook/`, `clienti/`).

## Page types

- Few types, each a **shape**: the sections and fields a page of that type always has. Two pages of
  one type that need different sections are two types; one type per Map is a smell.
- Start from the types the server already keys on (`Source`, `Contradiction`, `IngestPlan`,
  `IngestUnit`, `Service`) and add three to six of your own (an entity, a procedure, a decision,
  an event).
- Bind a template to a **type**, not to a whole Map: a Map holds mixed types and a Map-wide template
  ends up removed because it fits none of them. `kb_review` proposes templates from the pages that
  already follow one (`template_proposal`).
- Closed vocabularies go in `field_values.<Type>.<field>`; `required_fields` only for what lint must
  check. Open work uses `status` `open`, `in-progress`, `blocked` and `done`; `active` means the page
  is valid, not that work is pending.

## Ownership: one page per subject

- Every subject has exactly **one** owning page; every other page links to it (`[[id]]`). Two pages
  saying the same thing drift apart, and the reader cannot tell which one is current.
- IDs name the subject, not the source: `runbook/rotate-tls`, never `runbook/from-wiki-page-12`.
  Journal IDs are dated (`YYYY-MM-DD-slug`).
- A page that outgrows one file becomes an expanded concept (`concept_expand`), not a new Map.

## Relations between pages

- A link asserts a relation; the sentence around it says which one.
- Write a relation in **one** direction only: the reverse is read with `graph_neighbors`
  `direction: in`. A KB that writes both sides doubles its maintenance and drifts.
- A relation that must be queried (owner, depends on, replaces) can be a frontmatter field holding
  concept IDs, documented in the type's template. `supersede` marks a page replaced by another.

## Relations between KBs

- **A separate KB or a Map?** A separate KB when the readers, the access (tokens), the owner or the
  life cycle differ; otherwise a Map of an existing KB.
- **`depends_on`** in `settings.yaml` means "this KB needs that one": its pages are linked from here,
  its rules and skills apply here. A client's KB depends on the platform KB; a project's KB depends
  on the KB of a technology it uses. Binding a KB brings what it depends on (lineage).
- **Belonging is not depending.** "Sits under" (a project under a client, a team KB under a
  person's view of their work) is declared by the **parent**, which lists its children in
  `contains`, in the parent's own `settings.yaml`, a list of `{name, remote}` items:

  ```yaml
  contains:
    - name: kb-a
      remote: git.example.com/team/kb-a
    - name: kb-b
      remote: git.example.com/team/kb-b
  ```

  The list groups and nothing else. Nothing binds through it, nothing is fetched or inherited.
  The child's repository stays as it is; a child cannot decline being listed. Do not stand in for
  it with `depends_on` in the child. The team's repository would then carry a dependency on
  somebody's own KB. What it buys: `search` with `subtree: true`, `kb_status` `relations` and the
  Atlas KB map. Limits today:

  - The `settings.yaml` that counts is the one on the remote's default branch.
  - Each name carries one `remote`, checked against the origin of the KB mounted under that name.
    A repeated name is ignored. A KB mounted from a mirror does not resolve (`remote_mismatch`).
  - A `file://` or local remote cannot be named.
  - `search` with `subtree: true` reads at most 16 KBs, the named one included. Past the cap the
    answer sets `lineage.truncated`, notes that the farthest KBs were not searched, and lists the
    ones it read in `lineage.searched`; a bare `truncated` is another fact: hits cut by `limit`.
- **Two hierarchies, kept apart.** The **organizational** one (company, sector, client, project) is
  shared and belongs to the team KBs. The **personal** one ("my work") lives in the person's own
  KB, which lists the shared team KBs it follows in its `contains`; a team KB never points up to a
  personal one.
- **Trade or technology.** A trade KB holds a person's craft and travels with the person (the
  client binds it). A technology KB holds what a product or library is and is a `depends_on` of the
  projects that use it. Say which one you are creating; they are bound differently.
- Cite a page of another KB as `[[kb:<name>/<id>]]`, never as plain text `<name>:<id>`: only the
  link is checked by lint, follows a move and shows in the graph.
- An instruction that sibling KBs repeat belongs in the KB they all depend on, written once.

## Convergence check

After the first slice, and after each batch of about 50 ingested units, measure whether the design
holds. Each measure is a signal to discuss with the operator, never a rule:

- **New pages per source.** Count the pages each ingested source created against those it only
  patched (`source_list` `cited_by_ids`, the units' digests). After the first ten sources most
  writes should be patches; a KB where every source still mostly creates has subjects with no owner.
- **Duplicates and orphans.** `kb_review`: duplicate candidates mean two pages own one subject.
  `lint`, finding `orphan`: a page no other page links to means its subject has no place in the
  design.
- **Boundaries.** `atlas_overview` with `structure: true`: a community spread evenly over two Maps
  says the cut between them is in the wrong place.
- **Types.** Pages whose `type` is used once or twice, or a type whose pages share no section,
  say the palette is too wide or too loose.

When a measure fails, change the design first (Maps, ownership table, extraction rules), then the
pages, with `concept_move` and `concept_batch`, in one reviewed change.

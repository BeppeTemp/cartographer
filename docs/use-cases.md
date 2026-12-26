# Practical use cases

These examples use the current MCP surface. They are patterns an agent can
follow, not server-side automations.

## Maintain a runbook during an incident

1. Find the affected service with `search`.
2. Read the relevant section through `concept_read`.
3. Patch the verified recovery step with `concept_patch` and its `if_match`
   hash.
4. Add a timestamped incident note with `log_append(path=...)`.
5. Run `lint` on the runbook scope and review the git commit.

Cartographer does not infer the root cause or open a review PR. The agent and
operator own those decisions.

## Keep operational procedures current

Use `changes_since` to see what changed recently, then update a procedure with
`concept_patch` or replace it with `concept_write`. `supersede` can mark one
concept as replaced by another; git retains the full history. `if_match`
prevents an older session from overwriting a newer revision.

## Import an existing notes directory

`cartographer import` reads an existing folder of notes and creates resumable
`status: imported` drafts. Work through them incrementally:

1. inventory with `concept_list`;
2. search/read a bounded group;
3. curate types, titles, links and provenance;
4. clear the imported status when a concept is reviewed;
5. run `validate` and `lint`.

The bundled `cartographer-kb-import` skill contains the operator procedure.

## Ingest one new source into existing knowledge

A document, meeting transcript, thread, ticket, incident timeline, email, web page or dataset
arrives and must become KB knowledge. The bundled `cartographer-kb-ingest` skill (D279) is the procedure: the
agent registers the source in the ledger (`source_register`, which refuses a second ingestion of
the same source), distils it, patches the pages that own each subject instead of creating
duplicates, cites the source in their `provenance`, opens a `Contradiction` rather than overwriting
a claim the source disputes, records unknowns as gaps, and closes with `gate_check` and
`log_append`. The agent writes, then reports the pages, the commits and how to revert them (every write is a
revertible commit); it asks first only when the operator asks for a preview. On a strict map that does not
list `Contradiction`, an unknown becomes an open checkbox on the owning page, reported for promotion.
The agent reads the source; the server never does.

## Ingest a binary original (PDF, Word, slides, images)

The server reads no PDF, DOCX, PPTX or image: their text is not extracted into search (`data-plane.md`
§Assets), and the agent converts them with its own tools. What keeps the KB tied to the original:

- **Hash the original, not the conversion.** The `sha256` given to `source_register` is the digest of the
  original bytes, and the `locator` is where the original lives (a URL or a `{{path:<key>}}` placeholder).
  The ledger dedups on that digest, so a second run on the same file returns `duplicate: true` and the
  conversion is not even needed: decide on the hash, never on file dates (a copy or a checkout changes
  them). A new version of the file has a new digest and becomes a new Source; `supersede` marks the old one.
- **Convert outside the KB's clone.** Write the converted text to a scratch directory of the client, never
  into the KB's working tree: a file dropped there is committed by the next write as `external changes`,
  outside the write gate (`control-plane.md`, D357), and a binary in git weighs on every clone forever.
  The conversion is a working copy: what enters the KB is the distillation the agent writes through the tools.
- **Cite the original.** Pointers in the Source's body and in the pages name the original's page,
  slide or section, not a line of the converted text, which a later converter may lay out differently.
- **Name extracted images by their hash.** An image worth keeping goes in as an asset of the Source
  (`concept_expand` it once, then `asset_write`, under the 10 MiB cap; the body links the file, or lint
  reports it `orphan_asset`), named after the start of its SHA-256 (`fig-3f2a9c1d.png`): the
  same figure extracted twice keeps its name and its link, and two figures never overwrite each other.
  The asset is evidence, not searchable text: the agent writes what the image shows into the page.
- **Keep the original out unless it is the record.** An original belongs in the KB only when the KB must
  hold it (a signed document, an attachment no other system keeps) and it is under the cap; otherwise
  the locator points to where it is kept.

## Ingest a large corpus as a campaign

Hundreds of sources (a documentation site, a ticket archive, a set of feeds) are not ingested
one at a time by hand. The bundled `cartographer-kb-ingest-plan` skill (D1256) is run by a large model with the
operator: it collects the sources, designs the Maps and the subject-ownership table, writes an `IngestPlan`
and one self-contained `IngestUnit` per source, and waits for approval. Small or local models then execute
the units one each with `cartographer-kb-ingest` in unit mode, claiming them from `work_list` with an
`if_match` patch, while an independent reviewer checks every done unit. When the corpus is already a wiki to
be mapped wholesale, use `cartographer-kb-import` instead.

## Follow a live source

A wiki space, a tracker project or a document library should flow into the KB as it changes. The operator
starts the bundled `cartographer-kb-source-author` skill (D1373): it finds the way in (a built-in recipe, an exec
lister or an MCP connector), requires a read-only identity, writes the lister and the Surveyor config snippet into the
operator's repository, and runs `cartographer surveyor source test`, which lists with the real recipe and writes
nothing. It then registers the Source, hands it to `cartographer-kb-ingest-plan` for the plan, and hands the
operator the deploy change. The script never enters the KB.

## Keep a feed with an agent

Some feeds only the agent's client can read: a personal mailbox, a chat the client reaches through its
own connector. The Surveyor cannot poll them, so the agent keeps the feed, with the same two rules the
Surveyor's poll follows (`data-plane.md`, feed fields):

1. **One Source for the feed**, registered once: `source_register` with `source_shape: feed` and the
   mailbox or folder as `locator`. Its `feed_cursor` (an opaque string up to 1024 bytes: a timestamp,
   a delta token) records how far the agent has read.
2. **One Source per message**, registered with the feed's locator plus `#<message id>`
   (`<feed locator>#<id>`, the id path-escaped as the Surveyor does), and without `sha256`:
   `source_register` dedups on the `sha256` when both sides have one and otherwise on the exact locator, so a message seen twice (an overlap after a crash, a second agent) returns
   `duplicate: true` and is not ingested again. Use the message's own id (the `Message-ID` of an
   email), never its subject or its position in the listing.
3. **Advance the cursor last.** List from the cursor, handle every message (register, ingest, mark
   ingested), then `concept_patch` the feed Source's `feed_cursor` and `feed_checked_at` with the
   `if_match` read at the start. A run that stops halfway leaves the cursor where it was, and the next
   run lists the same messages again, which step 2 makes harmless. A `stale_write` on that patch means
   another run moved the cursor: read it again and stop, never overwrite it.

The cursor is never written in prose (a log line saying "indexed up to …" is not read back by anything).
`source_register` needs a token that writes the whole KB.

**Limit: a Surveyor on the same KB.** The Surveyor's poll task takes every `source_shape: feed` Source of
the KBs it serves, and nothing marks a feed as the agent's. One with no `recipe` the Surveyor knows is
left alone: the Surveyor writes nothing to it and logs one line, so the agent's next `if_match` stays valid.
Keep agent-held feeds in a KB that no poll task serves all the same, as a Surveyor that gains a recipe of
that name would poll them.

## Keep an old KB aligned with the current standard

A KB whose pages predate the conventions, or were written by agents that never saw them, drifts: synonym
fields (`updated` for `timestamp`), tool parameters stored as fields, links to retired pages.
`kb_status` reports it as `conformance` and sets `doctor_suggested`; the bundled `cartographer-kb-doctor` skill
then runs `kb_repair` as a dry run per check, applies it after the operator confirms (one commit per
check, however many concepts), and walks the judgement fixes with the agent. Nothing runs by itself.

## Share one KB with different agent clients

Run the HTTP server, then use `cartographer connect` for any supported client
(the matrix is in the README and [synchronization](sync.md)). The client installs
one MCP entry for the server (`/mcp/routed`, which serves every KB it mounts) and
materializes the KB's managed skills, agents, hooks and instructions. `cartographer status`
shows drift; `cartographer sync` reconciles it.

Providers differ in what they can represent. See [configurator](configurator.md)
and [synchronization](sync.md) for the exact mappings and limitations. A
descriptor-bound host such as Codex can only call tools `tools/list`
advertises; the core set (→ `control-plane.md` §MCP
API) includes `validate`, `lint`, `gate_check`, and `kb_status` for exactly
this reason (D123).

## Name pages after an external key

A script or an agent that names pages after something it does not control (a title, a ticket key, a feature name from another tool) applies the rule the write path applies, so the ID it computes is the one the server accepts and never changes later. The rule is `kb.Slugify` (`internal/kb/slug.go`), and a name is canonical when it matches `kb.SlugPattern`, `^[a-z0-9]+(-{1,2}[a-z0-9]+)*$`:

1. expand the letters that have no one-letter ASCII base: `ß` → `ss`, `æ` → `ae`, `œ` → `oe`, `þ` → `th`, `ĳ` → `ij`;
2. lowercase and drop the diacritic of the accented letters of Latin-1 Supplement and Latin Extended-A (`search.Fold`: `à` → `a`, `ç` → `c`, `ł` → `l`);
3. keep `a-z` and `0-9`; every run of any other character, other scripts included, becomes one `-`, with none at either end.

`Città di Napoli` → `citta-di-napoli`, `API v2.1 — design` → `api-v2-1-design`, `Straße` → `strasse`, `日本` → nothing. A write of a new page under a name that is not canonical is refused, and the error names the canonical form ([data plane](data-plane.md) §Naming and concept IDs), so the server is also the oracle for a doubtful case.

The rule is **not injective**: `Foo_Bar`, `foo-bar` and `FOO.bar` all give `foo-bar`, and `C++` and `C#` both give `c`. A mapping from external keys to IDs therefore needs two more steps, which is what keeps the ID readable instead of encoding the key in hex:

- **Keep the key in the page.** Write the external key verbatim in a frontmatter field the KB chooses (for example `feature_key`), and find a page by that field (`concept_list` with `where`), never by recomputing the ID.
- **Disambiguate with a suffix only a hash can produce.** When the slug is already taken by a page with another key, or is empty, use `<slug>--<8 hex>`, the 8 hex being the start of the SHA-256 of the key (`key--<8 hex>` for an empty slug). `Slugify` never emits `--`, so a suffixed ID can never collide with a plain one, and the double hyphen is still a canonical name. The Windows device names (`con`, `prn`, `aux`, `nul`, `com1`-`com9`, `lpt1`-`lpt9`) are refused as new IDs, so they take the same suffix. `source_register` names a title with no ASCII letter or digit the same way, `source-<8 hex>` (`internal/mcpserver/tools_source.go`).

Keep a derived ID short: it is a file name on every clone, and a name past the file system's limit (255 bytes on most) cannot be checked out.

## Separate domains into multiple KBs

Mount independent git repositories under one HTTP server and give tokens
`kb:<name>:r` or `kb:<name>:rw` scopes. A client's entry is the routed
mount (`/mcp/routed`), narrowed to the KBs it should reach with `?kbs=`, and each
KB has independent indexes, commits, sync state and conflict registry.

Authorization is per KB, not per concept. Use separate KBs when data needs
different access boundaries; inside one KB the finest unit is a Map (below).

Separate KBs still connect: a page links a page of another KB with
`[[kb:<name>/<id>]]` ([cross-KB links](cross-kb-links.md)), and a KB declares
the KBs it builds on in `depends_on`, which a client binding brings along
([KB relations](kb-relations.md)).

## Keep some pages confidential

There is no permission on a single page: a role narrows a token to maps, journals and concept types
([transport and auth](transport-auth.md) §Roles and fine-grained permissions). Pages that only some
people may read go in a **Map of their own**, and the roles say who sees it:

```yaml
auth:
  roles:
    - name: kb-a-team            # everyone: every Map and Journal but the restricted one, listed by name
      rules:
        - {kb: kb-a, access: rw, maps: [runbooks, services, decisions]}
        - {kb: kb-a, access: rw, journals: [sources]}
    - name: kb-a-restricted      # the few: the restricted Map on top
      rules:
        - {kb: kb-a, access: rw, maps: [restricted]}
    - name: kb-a-curator         # whole KB: no selector
      rules:
        - {kb: kb-a, access: rw}
```

Rules only add (there is no deny), so the team role names every Map it may see, and a new Map is
invisible to it until the role lists it (a changed role applies without a restart). A person in both
groups gets the union. Maps and Journals go in **separate rules**: the selectors of one rule are
intersected, a page is in a Map or in a Journal, never both, so a rule naming both matches no page and
grants nothing, so Meridian refuses to start with it (#2508).

**What the Map hides**, from every principal it is not granted to: a page of it answers `not found` like
a page that does not exist, `search`, `concept_list`, `graph_*` and `changes_since` leave it out before
the limit, the Map is not listed (`map_list`, `atlas_overview`, the Atlas), and a commit that touched it
shows in `concept_history` and `changes_since` with its tool name only, no subject and no reason.

**What it does not hide:**

- **The git repository.** Permissions are enforced by Meridian; the KB's remote and every clone hold
  every page. Whoever may read the repository reads the restricted Map: give the remote the access of
  the most restricted reader, or keep the restricted pages in a KB of their own.
- **A link written in a visible page.** The body of a page is returned as written, so a team page that
  links `[[restricted/acquisition-plan|Acquisition plan]]` shows that ID and label. Link from the
  restricted pages out, never into them from a visible page.
- **What a person copies.** A reader of the restricted Map who writes its content into a team page has
  published it; the server judges where a page is, not where its facts came from.

**What it costs.** A principal whose rules name maps or journals is not a whole-KB reader, and the
tools that have no partial meaning refuse it with `needs_whole_kb`: `index_get`, `log_tail`,
`log_append`, `lint`, `validate`, `gate_check`, `source_register`, `artifact_read` and the
rest of the whole-KB class (transport-auth.md §How a permission is enforced); `kb_status` answers, with the
caller's own `access` only. The team can read and
write pages in its Maps, but registering a Source, closing with `gate_check` or appending to the log
(steps of the bundled ingest procedure) is left to a curator with the whole-KB role. When that division
does not fit how the team works, the restricted pages belong in a separate KB, linked with
`[[kb:<name>/<id>]]` from the side allowed to know they exist.

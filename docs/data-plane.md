# Data Plane — the Knowledge Base model

The data plane is the **source of truth**: UTF-8 `.md` files with YAML frontmatter, organized in a fixed hierarchy, versioned in git. The Go server holds no critical state: everything can be rebuilt from the files.

## Hierarchy

| Level | Name | What it is | OKF mapping |
|---|---|---|---|
| 1 | **Atlas** | A self-contained knowledge base; an instance hosts one or more | OKF bundle = git repository |
| 2 | **Map** / **Journal** | Map: a thematic domain with mixed `concept_types` (e.g. `smart-home`, `infra`). Journal: a chronological, append-oriented log (e.g. `incidents`, `notes`) | Top-level subdirectory, described by `_map.md` (`kind: map\|journal`) |
| 3 | **Concept** | A single knowledge page | `.md` file with frontmatter |

There is no intermediate categorization level (D77): category navigation is the job of curated `index.md` files, `search`, and the graph — not the filesystem. A growing concept becomes an **expanded concept** — a *state*, not a level: `concept_expand` turns `map/name.md` into `map/name/index.md` **without changing the ConceptID** (ID resolution tries `<id>.md` and then `<id>/index.md`, so no backlink breaks), and from there the concept can grow with `map/name/child` satellites and assets. Expansion is the prerequisite for owning assets. Expansion is also allowed in journals (e.g. a heavy incident with attachments). `concept_collapse` is its inverse (D160): `map/name/index.md` becomes `map/name.md` under the same ConceptID, so no inbound link changes. It refuses while the directory still holds satellites, assets or anything else besides `index.md` (a hidden file) — none would have a home after the collapse — and names them. `concept_merge` folds a satellite into its own parent, rebasing the merged body's relative links and redirecting every inbound link, including those from sibling satellites; both are `advanced`, i.e. callable by name but not advertised in `tools/list`.

Depth is **enforced on the write path** (D72 WP4): a ConceptID under `data/` has at most 3 segments (`map/concept/child`, where the third segment only exists inside an expanded concept); deeper writes are rejected. Reads are unaffected (legacy KBs remain readable). If a write implicitly creates a new expansion directory (e.g. `concept_move` into a nested path), the server also generates the `index.md` stub (`type: Index`, title from the name, listing the page that created the directory so neither is an orphan, D907) — so `index_get`'s progressive disclosure never breaks. Lint defends the semantics of the hierarchy (D77 WP4): `expanded_missing_index` (a directory with no `index.md`), `expanded_ambiguous` (both `<id>.md` and `<id>/index.md` exist: writes are blocked until one form is removed), `expanded_as_category` (many children not linked from the concept's index: the directory is being used as a taxonomy) and `legacy_archive_descriptor` (a pre-D77 `_archive.md` descriptor). The size of a map or of a concept is an observation, not a lint check (§Observations, D947): `map_oversize` (a map with more top-level concepts than its threshold, D313: a thematic split is preferable to a subfolder; satellites of an expanded concept and every journal entry are not counted, a journal never fires) and `concept_oversize` (D78: a concept beyond the byte threshold, a candidate for `concept_expand` into a dossier) reach only `kb_review`.

Every KB (Atlas) is split into two planes: the **conceptual root** (`data/`), which holds maps, journals, and concepts; and the support folders (`skills/`, `services/`, `agents/`, `hooks/`, `mcp/`, `templates/`, `secrets/`), which sit directly under the KB root. KBs are **isolated**: no cross-links between different KBs.

## Filesystem layout of a KB

```
kb-<domain>/                          # git repo = OKF bundle (content directories only, D62)
├── .sops.yaml                         # creation_rules for encrypted secrets
├── .gitattributes                     # diff=sopsdiffer for *.sops.yaml
│
├── data/                              # CONCEPTUAL ROOT
│   ├── .gitignore                     # junk patterns, written by kb create (D316)
│   ├── index.md                       # root index — reserved
│   ├── log.md                         # global history — reserved
│   ├── smart-home/                    # MAP (kind: map, thematic domain)
│   │   ├── _map.md                    # descriptor (type: Map)
│   │   ├── index.md · log.md
│   │   ├── frigate.md                 # CONCEPT (plain form)
│   │   └── rete-thread/               # EXPANDED CONCEPT (same ID as before the expand)
│   │       ├── index.md               #   the main page
│   │       ├── topologia.md           #   satellite (smart-home/rete-thread/topologia)
│   │       └── evidence/flow.csv      #   ASSET (non-Markdown dossier file)
│   └── incidents/                     # JOURNAL (kind: journal, chronological log)
│       └── 2026-06-…-doppia-causa.md  # dated CONCEPT
│
├── services/                          # SERVICE DESCRIPTORS
│   └── keycloak.md                    # CONCEPT (type: Service)
│
├── skills/                            # domain SKILLS (agentskills.io)
│   └── <kb-ns>--<skill>/SKILL.md
│
├── agents/                            # SUBAGENTS (provisioning kind: agent, D48)
│   └── <name>.md                      # Claude subagent, single file
│
├── hooks/                             # HOOKS (provisioning kind: hook, D48)
│   └── <name>/
│       ├── hook.json                  # descriptor: event, matcher, command
│       └── <script>                   # executable invoked by the hook
│
├── mcp/                               # MCP DESCRIPTORS (provisioning kind: mcp)
│   └── <name>.json                    # one server descriptor, approved by each client before install
├── dashboards/<name>.yaml             # DASHBOARD (not a concept; control-plane.md dashboard_get row)
├── secrets/                           # SOPS-ENCRYPTED SECRETS (KB-only, never materialized on a client)
│   └── <name>.sops.yaml
│
├── templates/                         # KB-ONLY CONCEPT TEMPLATES (not provisioning artifacts)
│   └── <slug>.md                      # frontmatter + Markdown skeleton; rendered by concept_new
│
├── instructions.md                    # curated directives (D61), scaffolded by kb create (D325); frontmatter keys below
├── paths.yaml                         # optional: declared {{path:…}}/{{repo:…}} keys (D263)
├── settings.yaml                      # optional: the KB's own policy, set nowhere else (D746, D906)
└── glossary.yaml                      # optional: canonical terms, aliases, forbidden forms (D276)
```

`services/` is included in `WalkConcepts` (search, graph, lint all see it) but its root is `kb.Root`, not `kb.DataRoot()`. Service concept IDs carry the `services/` prefix. `ResolvePath` is the one place that picks the root for an ID, and every operation that turns an ID into a file — read, write, collision check, removal, `concept_move` — goes through it (`LocateConcept` for callers that move files themselves). For the same reason `services` is not a valid map or journal name: `map_create` refuses it, since the scaffold would land under `data/services/`, where no read looks (D269). A `data/services/` is neither read nor cleaned up. `agents/` and `hooks/` are not concepts (no OKF frontmatter, they don't go through `WalkConcepts`): they are provisioning artifacts materialized client-side — see `docs/sync.md` §Agents and hooks.

`templates/` is outside `WalkConcepts`: templates have no ConceptID and are never indexed, linted or added to the graph. A template is a KB-only artifact, not a provisioning kind: it is maintained through `artifact_*`, discovered with `template_list`, and used once by `concept_new`; it never affects a provisioning manifest or its revision. A server plugin can supply templates with a map contract as a preset (`preset_list`), which the writer applies through the same tools. A template is also a closed page schema that a map's pages bind to (§Templates are page schemas).

An artifact path has no hidden segment: a file or folder of `skills/`, `agents/`, `hooks/`, `mcp/` or `templates/`
whose name starts with a dot is no artifact, and the `artifact_*` tools refuse it with `path not allowed`
(`classifyArtifactPath`, one guard for `artifact_read`/`write`/`delete`/`move`). The KB is files only: a nested
`.git` is no part of an artifact, and its commits record no gitlink (`concurrency.md` §How changes land). `artifact_write` also refuses, on every OS, a name Windows does not hold as spelled (a device name, a trailing dot or blank, a colon, one of `< > | " * ?`, a backslash, a control character), and `artifact_move` and the `kb_repair` skill rename refuse a skill or hook that holds a file with such a name (delete or rename that file first, `artifact_read` and `artifact_delete` still reach it; for a control character, and for a backslash on a Windows server, which no artifact tool reaches, remove or rename it with git in the KB's repository), and on a Windows server a path past the length git reads there (`control-plane.md` §KB-root artifacts).

`kb create` writes `data/.gitignore` with the junk patterns (`.DS_Store`, `__pycache__/`, `*.pyc`,
`*.pyo`, `*~`, `*.swp`, `Thumbs.db`, `.tmp-wiki-*` — `kb.JunkPatterns`), only when it creates the KB: the root
`.gitignore` stays absent (D62), and this one is content that travels with the KB (D316). `Init` and
`Open` also write the same patterns into `.git/info/exclude`, local and never versioned, so they cover the
whole tree (the KB root included) and no server commit, the external-changes one (D357) or a tool's,
stages a junk file; a path already tracked stays tracked until `kb_repair` `junk_file` untracks it.

`kb create` also writes a short generic `instructions.md` at the KB root (status convention and write
discipline, English, no KB-specific names), only when it creates the KB and before the initial commit,
so a new KB never raises `missing_instructions`; an existing KB is left alone (D325). The file tells agents to set `in-progress` in the write that records the first progress of an `open` item; an existing KB's `instructions.md` is not rewritten, while the managed preamble carries the same rule and reaches every client on its next sync.
It writes no README: a KB adopted from a forge's initial commit gets a short generated one only in place of that forge's boilerplate README (D1071).

`instructions.md` is read on demand through `kb_guide` by default (the managed block is brief, D1182); a KB that puts `<!-- cartographer: block: full -->` on its leading lines keeps it folded into the client instructions with its frontmatter discarded (D61). It also reaches a connection that has no managed block: the server sends it, behind its scope sentence, in `initialize` to any caller with access to the KB (D1097; a symlinked file is not read). Both paths read at most 64 KiB of it: past that the text is cut at a line boundary and ends with a marker saying how many bytes were left out, and `artifact_write` refuses a larger body (D1110; a push can still bring one in). Two
optional frontmatter keys are read by `lint` only (D316):

```yaml
---
perimeter: ops                 # the KB's perimeter, named by each skill description
legacy_paths:                  # old path prefix -> replacement, for kb_repair legacy_path
  "wiki/operations/": "ops/"
  "wiki/": ""                  # empty: strip the prefix
---
```

`instructions.md` holds no suppression, because no setting switches a check off (D907). A file that
carries a `lint_accept` key gets `contract_legacy_key` on `instructions.md` (fix `rewrite_contract`)
and `kb_repair` drops the key; an artifact finding is
closed by fixing the artifact it names (§No check can be switched off).

`paths.yaml` is likewise KB-only data, not a concept and not a provisioning artifact: the KB's
declared placeholder vocabulary, maintained through `artifact_*` or git and served to clients by
`sync_pull` (§The path placeholder registry below). `glossary.yaml` is KB-only data too, read
only by `search` and `lint` on the server (§The glossary below).

### Assets

An **asset** is a regular, non-Markdown file inside an expanded concept directory: a CSV inventory, script, screenshot, document, or other dossier evidence. `asset_read`, `asset_list`, `asset_write`, and `asset_delete` use raw-byte SHA-256 `if_match` tokens; text and base64 preserve both UTF-8 and binary content. Asset paths are relative to the expanded owner, cannot be hidden, escape it, or end in `.md`, and are capped at 10 MiB — the largest file still worth versioning in git (D270): `asset_write` refuses a larger one and `asset_read` will not return it. Files also reach an expanded concept through git, so the listing never fails on one it can describe: hidden files and directories (`.DS_Store`, `.gitkeep`) are not assets and are skipped, and a file above the cap is listed with `oversized: true` and can still be deleted.

**Searchable text (D277).** `search` indexes the text of an owner's assets into the owner's own document, so a value that lives only in an inventory CSV, a config or a script finds the owner; the file is then found with `asset_list` and `asset_read`. An asset is indexed only if all hold: its extension is one of `.txt .csv .tsv .json .yaml .yml .toml .ini .conf .cfg .sh .ps1 .py .go .sql .xml .log`; it is not `oversized`; it is valid UTF-8 without NUL bytes, of which the first 256 KiB count (the rest is ignored). Binary formats (PDF, DOCX, images) are not extracted — that needs a dependency; write their content into the concept instead. The indexed text is the assets in path order, each as `<path>\n<text>`, so a path is searchable too. Changes are detected by stat signature (path, size, mtime), not by content, so an asset edited in place on disk is picked up by the next `search`.

An asset is **not** a concept: it has no frontmatter or ConceptID, is never emitted by `WalkConcepts`, validated as OKF, or made a graph node. Its text is searchable through its owner (D277, below); the asset itself is never a search hit. A dossier document can link to it with a relative Markdown file link; an image asset embedded that way (`![alt](diagram.svg)`) is shown in the Atlas (D2506). Lint reports a junk asset (`__pycache__/…`, `*.pyc`, see `data/.gitignore` above) as `junk_asset` (delete it with `asset_delete`) and never as `orphan_asset`, an uncited asset as `orphan_asset`, one above the cap as `oversized_asset`, and an owner whose assets cannot be listed (a symlink or special file inside it) as `unlistable_assets` rather than aborting the run. Moving an expanded concept moves its assets with it; inbound links from outside that directory to an asset are not rewritten. Deleting one requires explicit `force: true` when assets remain.

## Maps and Journals

Every map/journal declares its kind and the palette of allowed concepts in the `_map.md` descriptor:

```yaml
---
type: Map
title: Smart Home
kind: map                      # map (thematic) | journal (chronological log)
concept_types: [Entity, Topic, Runbook]   # a non-empty list makes the map strict (D907)
required_fields.*: [timestamp]            # optional, required on every concept by lint
required_fields.Runbook: [provenance]     # optional, additive for this exact type
field_values.*.status: [active, draft, deprecated, superseded]  # optional, allowed values on every concept (D275)
field_values.Incident.outcome: [open, mitigated, resolved]      # optional, per type; replaces the `*` list for that field
forbidden_fields: [state]                 # optional, fields no concept may carry
timestamp: 2026-06-25T10:00:00Z
---
```

The contract has one shape, keyed by type: `required_fields.<Type>` and `field_values.<Type>.<field>`, where `<Type>` is a concept type or `*` for every type. `map_list` returns `required_fields` and `field_values` for each map in that shape, so a client can check a value before writing (D343); the contract stays a lint check, not a write gate. `map_create` and `map_update` take `required_fields` (`{"*": [..], "Runbook": [..]}`) and `field_values` (`{"*": {"status": [..]}, "Incident": {"outcome": [..]}}`) as objects keyed the same way; an object replaces every `required_fields.*` / `field_values.*` key of the map and `{}` removes them. A type must be non-empty and have no `.`.

A **map** groups by theme, with mixed types (an Entity and a Topic from the same domain coexist: the type is a frontmatter attribute, not a position). A **journal** groups by chronology (dated concepts `YYYY-MM-DD-slug`, append-oriented). A map is **strict** (only `type`s in the palette) exactly when `concept_types` is non-empty, and flexible otherwise; the mode is derived and `map_list` reports it as `ontology_mode` (D907), so there is no `emergent` or `off` mode and nothing to set. `required_fields.*` is a map-wide lint contract; `required_fields.<Type>` adds fields for an exact, case-sensitive type. `field_values.*.<field>` restricts a frontmatter field to a list of exact strings (trimmed) on every concept; `field_values.<Type>.<field>` does the same for one type and **replaces** the `*` list for that field (the server does not merge them). A list-valued field is valid only if every element is allowed, an absent field is not checked (presence is `required_fields`' job) and an empty allowed list is a malformed key. `forbidden_fields` lists fields no concept may carry (D275). The server ships no default contract or domain vocabulary, but it owns the vocabulary of the fields it or the Surveyor writes (Source `ingest_status`, `source_shape`; IngestUnit `status`, `executor`, `observed_change`; IngestPlan `status`; `kb.ServerOwnedValues`, #2226, #2245): a `field_values` entry for them never refuses a documented value, and `missing_value_contract` never proposes one. A map with no descriptor has no contract, but a descriptor that exists and cannot be read (broken frontmatter) refuses every write that its contract would judge (`concept_write`, `concept_batch`, `concept_move`, `concept_transfer`), with a message naming `<map>/_map.md`, instead of switching the contract off in silence.

A `map_update` that **loosens** a rule (D907) — drops a required or forbidden field, a field's allowed values, the type list or the templates, or widens one — needs the write's `reason`, and `log.md` records it as `loosened: … (reason: …)`; a rule is changed because the pages should differ, not to make a finding go away. A change that only adds or tightens a rule needs none.

**Removed keys (D907).** A `_map.md` that still carries one of `lint_ignore`, `require_template`, `template_sections`, `require_index_entry`, `machine_path_allow_prefixes`, `repeated_fact_min`, `hotspot_in_degree`, `hotspot_bytes`, `oversize_bytes`, `oversize_concepts`, `title_max_length` or `ontology_mode`, the flat `required_fields: [..]` list, a flat `field_values.<field>`, or `stale_after: 0` / `harvest_after: 0`, is reported as `contract_legacy_key` on the `_map.md`; `map_list` shows them as `legacy_keys`. They take no part in the contract (a flat `required_fields` or `field_values.<field>` is still read as its `*` entry until it is moved). `kb_repair` (fix `rewrite_contract`, `kb.RealignContract`) drops the removed keys, moves the flat `required_fields` into `required_fields.*` and each flat `field_values.<field>` into `field_values.*.<field>`, and leaves every other key, the comments and the body as they are. `contract_legacy_key` is `AutoRepairSafe`, so the server's daily unattended repair realigns a KB in one commit after the upgrade; a second run finds nothing to do. Why each is gone: §No check can be switched off.

Read-compat (D77): the legacy `_archive.md` descriptor (`type: Archive`, `archive_type`) remains readable and is treated as a Map with `kind: map`; it is never written again, and lint flags it (`legacy_archive_descriptor`) as a migration backlog item; the repair does not rewrite it.

## Concept — anatomy of a page

A UTF-8 `.md` file with YAML frontmatter + a Markdown body.

```yaml
---
# --- OKF standard ---
type: Runbook                        # REQUIRED
title: Rotazione certificati TLS
description: Procedura trimestrale.
tags: [tls, sicurezza]
timestamp: 2026-06-25T10:00:00Z
# --- project extensions (free fields; the server ignores `confidence`, `valid_from`, `valid_to`) ---
status: active                       # draft | active | superseded | disputed | deprecated | archived (`disputed` only counts as not retired)
provenance: [https://internal.example.com/maintenance/cert-policy.pdf]
confidence: high                     # free vocabulary, e.g. high | medium | low
valid_from: 2026-06-25
valid_to:                            # free field
superseded_by:                       # link to the claim that supersedes it
review_after: 2026-09-25
origin:                              # `external` marks a verbatim third-party document (D1195)
---
```

`origin: external` (trimmed, case-insensitive; any other value means nothing) marks a page whose text is a verbatim external document, not the KB's own writing: `open_marker`, `machine_path` and `title_quality` skip it, on `lint` and on the write path alike; `potential_secret` does not (a real credential inside a verbatim document is still one, D1202). Every structural check (links, index, frontmatter contract, templates, `title_h1_mismatch`…) still applies (D1195).

**Body**: conventional OKF sections (`# Schema`, `# Examples`, `# Citations`) plus `# History` / `# Updates` (append-only, counters *synthesis decay*).

**Typical page types**: `Entity`, `Concept`, `Summary`, `Runbook`, `IncidentReport`, `Postmortem`, `Asset`, `Checklist`, `Note`, `Reference`, `Service`, `Contradiction`.

## Reserved files

| File | Purpose |
|---|---|
| `index.md` | Content-oriented catalog (progressive disclosure). Reserved at the root and at the map level; inside an expanded concept it is the concept's own main page (same ConceptID as the directory). |
| `log.md` | Append-only chronological log, most recent entries first, with agent identity. |
| `_map.md` | Map/journal descriptor (type: Map, `kind`). |
| `_archive.md` | Pre-D77 legacy descriptor (type: Archive): read-compat only, never written again. |
| `AGENTS.md` | Reserved name (D19), never generated by `kb.Init`; a KB may still carry one. |

## Cross-links and the graph

**Bundle-relative** links starting with `/` (stable, path from the KB root: one resolver, `mdLinkTarget`, serves the graph, lint and `concept_move`; a move rewrites the link and keeps it bundle-relative). A link A→B asserts a relationship (the prose supplies the type). Broken links are legitimate stubs. The emergent graph is what lint walks for scoping and is traversable both outbound and inbound (backlinks). It is derived from the concept files and kept in memory only, as a stat-validated cache (D241): every graph read enumerates the concept files and re-parses only those whose size, modification time or mode changed, whose modification time is too recent to vouch for them (within 2 s of when it was observed, git's "racily clean" rule), whose extensionless links' asset lookups now answer differently, or that are symlinks. An edit made by a tool, a git pull or an editor is therefore seen on the next read, with no restart and no reindex. (The Atlas's revision poll is the one reader allowed to reuse a validation up to 3 seconds old.) What is cached is links, the content hash and a few frontmatter facets, never bodies; nothing is persisted, so a restart starts cold.

The graph retrieval tools (`graph_context`, `link_suggest`, `graph_path`, D242) run on the subgraph induced by the concepts the caller may see: hidden concepts are removed before anything is computed, so a narrowed token gets the answer the same tool gives on a KB in which those concepts do not exist, with no whole-KB restriction needed. `graph_context` and `link_suggest` treat a link as evidence of relatedness in both directions (the undirected projection); `graph_path` can also follow links only as written. Communities (Atlas colours, `atlas_overview` `structure`) weigh each link by the line that wrote it (D317): a normalised line carrying a link that N ≥ 5 visible concepts share is template boilerplate and its edges weigh 1/N; every other link weighs 1. The link lines are cached with the links from the same read, never the body. A missing concept and a hidden one produce the same `not found` error.

The Atlas snapshot has a cluster projection (`KB.GraphClusters`, D1983): above 1,200 visible concepts in scope it folds the largest communities (at least 10 members, at most 150) into clusters until at most 200 concepts and clusters are drawn, leaves every other community open as concepts, groups the small ones by Map only when they alone exceed that, and gives weighted edges between all of them; it opens one cluster at a time into its members on request, within 400 elements and 1,500 edges. It is built from the same visible graph as the snapshot, so a cluster, its size, label and edge weights never include a concept the caller cannot see.

## Naming and concept IDs

Concept ID = path relative to the bundle without `.md`. File names are `kebab-case`. In journals, concepts are dated (`YYYY-MM-DD-slug`); in maps they have durable thematic names. A ConceptID must be canonical (relative, `/`-separated, no empty, `.` or `..` segment, no backslash, equal to its own cleaned form): the control plane and the KB layer both refuse any other spelling instead of cleaning it, so the id that is authorized is the id that is resolved to a file. The write path refuses, for a concept that does not exist yet, a name that is not a slug (the `nonslug_file_name` rule below; the error names the canonical form, or says none exists for a name with no ASCII letter or digit, such as `日本`) and a name that differs only in case from an existing entry, on every filesystem, in the file name and in every directory segment of the ID (with a map `notes` present, `Notes/foo` is refused instead of landing in `notes/` under another spelling); a directory segment that does not exist yet must be a slug as well (a move or transfer keeps its source's own legacy names), and the Windows device names (`con`, `prn`, `aux`, `nul`, `com1`-`com9`, `lpt1`-`lpt9`, with or without an extension) are refused for a new id, because a repository holding one cannot be cloned on Windows (`nonslug_file_name` reports an existing one, without a fix); it refuses a body holding a NUL byte. A page that already exists stays writable under its name. `git_conflict_resolve` with `edit` is checked like a write before it is recorded: frontmatter with a `type`, no NUL byte, none of the git conflict markers. The concept walk (graph, search, lint, index regeneration) skips hidden directories under `data/` (`data/.trash/old.md` is no concept) and a subdirectory it cannot read, with one stderr line; only an unreadable root fails it. A ConceptID never changes with expansion: `map/name` resolves to `map/name.md` or, once expanded, to `map/name/index.md`. A script that names pages after something it does not control (a title, a ticket key) applies the same rule, `kb.Slugify`; how it works, why it is not injective and how to keep such IDs readable and free of collisions are in [use cases](use-cases.md) §Name pages after an external key.

**Links between concepts** (a markdown link may carry a title after its destination, `[x](a.md "T")`; the title is not part of the destination and a rewrite keeps it; both syntaxes are seen by the graph, lint, and `concept_move`'s backlink-rewrite, D72 WP0): wiki-links `[[id]]` / `[[id#section]]` with **root-relative** IDs (path from the KB root without `.md`, e.g. `[[smart-home/otbr]]`); markdown links `[text](rel/path.md)` **relative to the file** containing them; the label may hold one level of square brackets (`[Issue [RFC] x](x.md)`), and the graph, `index_incomplete` and lint all parse it with the same pattern (D720). The alias form `[[id|text]]` **is** supported (D150) and is what keeps a readable label on the one form that is base-independent; the label is preserved verbatim by `concept_move`. **Fenced code blocks and inline code spans are not scanned** (D150): a Mermaid subroutine node (`N1[["a label"]]`), a POSIX character class (`grep -E "x[[:alpha:]]"`) or a documented example link inside a fence is not a link. `concept_move` does not rewrite one either (D248): it rewrites exactly what the graph extracts. Indented four-space blocks are deliberately still scanned, being indistinguishable from a list continuation. An **extensionless** href that resolves to an existing asset of the citing concept (a `Dockerfile`, a `Makefile`, a `LICENSE`) is treated as an asset citation rather than a ConceptID shorthand, so such an asset can be cited and stops being reported `orphan_asset`. A wiki-link target that starts with `kb:` (`[[kb:kb-b/ops/x]]`) names a concept of another KB, not of this one: the graph extracts it into `CrossLinks`, apart from the in-KB adjacency (`docs/cross-kb-links.md`), while lint, `concept_move` and `concept_transfer` leave it byte-identical; a markdown `kb:` href is plain text, and only the start of the target counts, `[[ops/kb:x]]` is unchanged. An old mount name in such a link (an alias) resolves to the KB's current name, and, when the page's KB declares a relation of that name, only to that relation's remote (`docs/cross-kb-links.md`). A move or archive of a page follows its cross links in the KBs the caller can write and leaves them as `broken_cross_kb_link` in the others; the rewrite never writes the self-named form `[[kb:<own name>/<id>]]`.
**One base, and it is the file** (D149). A relative markdown link resolves against the file that contains it, exactly as a markdown viewer resolves it — so from an expanded concept's `index.md` a satellite is `[s](s.md)`, not `[s](c/s.md)`. The graph and lint use that same base; lint's existence check goes through the same resolver `concept_read` uses, so a link to the canonical ID of an expanded concept (`[c](c.md)` where `map/c/index.md` holds it) is valid rather than broken. A link spelled `c/index.md` or `[[map/c/index]]` is the same concept, not a node of its own (D310): the link graph (`buildGraphView`) stores the edge under `map/c`, so backlinks, orphan, `cut_concept`, communities and `link_suggest` count it; `ExtractLinks` and `RewriteLinks` still report the literal ID. Lint's `index_link_form` (`kb_repair`-fixable) flags the spelling. A wiki-link `[[id]]` is root-relative and therefore base-independent, which is why it is the safe choice when in doubt. `[[map/]]` (a trailing slash) does not resolve and is `broken_link`; when `map` is a map with its index the finding carries `rewrite_wiki_link` (`field` `map/`, `to` `map`, alias and anchor kept) and `kb_repair broken_link` writes the canonical `[[map]]` (D2084); a slash on a name that is no map has no fix.

**In a curated index, both forms are accepted** for an expanded concept: `[c](c.md)` and `[c](c/index.md)` both count as the entry `index_incomplete` looks for.

### Frontmatter value forms

A value may be a scalar, a block list (`- item` on following lines), or a flow list `[a, b]` — the
flow form **on one line or across several** (D162), which is what any editor produces when a list gets
long:

```yaml
provenance: [
  first/source.md,
  second/source.md,
]
```

A trailing comma before `]` is accepted and yields no empty element. A `]` inside a quoted element is
not a terminator. An unclosed flow list is still an error and names the key **and the line**;
`validate` wraps that with the concept's path, so a malformed value is locatable in a corpus of a
thousand pages. The serializer always emits the single-line form: a multi-line source round-trips into
one line, which is reflow, not data loss.

Single-quoted YAML values decode a doubled apostrophe as one apostrophe (`'Don''t panic'` becomes
`Don't panic`), including in block and flow lists. Apostrophes in double-quoted values stay as written.

A key whose value is empty and whose following lines are **indented** holds a nested block (D291), for
example an agent's `providers:` map. The parser keeps those lines verbatim as an `okf.Block` value under
that key instead of flattening them into sibling keys; it does not interpret them, and the serializer writes them back unchanged.

The frontmatter subset the parser reads (D1558):

- **Keys** are the text before the first `:` on a line at column 0. An **indented** line outside an open block is never a key: it is a continuation or comment, kept verbatim and removed with its key when that key is overwritten or deleted. The write tools refuse a key that is empty, holds `:`, `#` or a line break, starts or ends with whitespace, or starts with `- `, with `invalid_frontmatter` naming the key.
- **Block scalars** (`|`, `>`, with `-`, `+` or an indentation digit) read as their logical string (literal keeps the line breaks, folded joins with a space; `-` strips and `+` keeps the final newlines). The text is kept verbatim: a write that does not change that key leaves it byte-identical; overwriting it replaces the block with a plain scalar.
- **Inline comments**: an unquoted scalar ends at a `#` that starts the value or follows a space or tab, a quoted one at its closing quote, a flow list at its `]`. The comment is kept and written back while the value is unchanged; overwriting the key drops it. A hand-written `title: Fix bug #12` therefore reads `Fix bug`; the serializer quotes any value containing `#`.
- A leading UTF-8 byte order mark is ignored (it disappears on the next write).
- A scalar with Unicode whitespace at either edge (non-breaking space, `\v`, `\f`, U+2000…) is written quoted, so it reads back unchanged.

The write tools (`concept_write`, `concept_batch`, `concept_patch` `frontmatter`) hold to the flat subset (D1313): a value that is a map, or a list holding a map or a list, is refused with `invalid_frontmatter` naming the key (flatten the keys or put the structure in the body); scalars and lists of scalars are unchanged. The serializer never renders an unknown type with `%v`. A JSON number in those frontmatter maps is written with the text it was sent with (`9007199254740993`, `1.10`, `1e21`), not through a float.

### Serialization guarantees

A write never leaves frontmatter that its own parser cannot read back (D309):

- A scalar is quoted whenever it holds a byte the flow-list parser treats as a delimiter or a quote —
  `'` included, so `dall'operatore` is written `"dall'operatore"`. A `\"` inside a quoted flow element
  does not close it.
- Overwriting or removing a key also removes the indented lines its old value left behind
  (`provenance: text` followed by `  - item` lines), never a `#` comment at column 0 or a blank line
  that separates keys.
- Blank lines before the first key are dropped: a file never starts with `---` and an empty line. A
  comment there is kept.
- As a last guard, the write path parses the serialized frontmatter before the file is written and
  rejects the write (`frontmatter round-trip check failed: …`) if it does not parse.

### What a move touches

`concept_move` (D160) rewrites **inbound** links across the KB — reading only the
concepts the link graph says link to a moved id, plus those whose `superseded_by` names one (D248) — **the moved
pages' own relative links** — and **both curated indexes** (D907: every curated index must list its map's concepts, so every one is maintained; a `generated` index is the server's, §Generated indexes), removing the source entry and
appending one to the destination under a `## Moved here` heading as the plain entry `- [title](path)`, with no suffix (D720).

The plain-text `mentions` report reads no more of the KB than that: with the SQLite search index it asks the index, after bringing it in line with the files, which stored contents hold an old ID as a substring and reads only those concepts (the artifact text files are few and always read); without the index, or if either step fails, it scans every concept. Both give the same report.

The own links are arithmetic, since the directory delta is known. An expanded concept's ID has two segments, so a move
changes the directory it sits in, never its depth, and a satellite's `../x.md` names a sibling of the old parent just
as `index.md`'s does: `index.md` and every satellite (nested ones included) are rebased from their old path to their
new one. Links between the pages of the concept, and to its assets, keep resolving to them.

Both index edits are conservative. A source entry is removed only when the moved concept is its **only**
link: a line citing two concepts is prose the operator wrote, so it is kept and reported instead. The
entry is the whole list item: its first line and the lines that continue it (a wrapped description, a nested
sub-list), up to a blank line or a line indented no deeper than the item. A nested item that cites another
concept keeps the entry, reported like a multi-concept line (D826).
Cartographer does not attempt to place the destination entry in the right thematic section — it cannot
know, and a wrong placement in a curated document is worse than an obvious one at the end.
`rewrite_links: false` still means "touch no other concept", so it skips the index maintenance too.

`concept_archive` (D344) is the move of a retirement and goes through the same move core, so it maintains both curated indexes the same way; a line citing several concepts is kept and reported.

None of this depends on the namespace: a move from a map into the KB-root `services/`, the reverse,
or a rename within `services/` has the same postconditions as one between two maps — the old ID is not
found, the new one is readable, an expanded concept carries its satellites and asset bytes, and search
follows (D269). Every entry of a batch is validated — IDs, path confinement, source present, destination
free in its real root, duplicates, overlapping expanded moves — before any entry is applied. The
boundary is a filesystem failure after a destination was written (the source cannot be removed, or an
expanded directory cannot be renamed): the call returns an error naming both IDs and what was already
applied, nothing is rolled back, logged or committed, and the operator deletes the extra copy.

### Generated indexes (D301)

A map whose contract says `index: generated` (set with `map_update`; `curated` or `""` removes it)
hands its concept list to the server. After every successful write, before the commit, the server
recomputes for each such map the block below from the graph cache and rewrites `index.md` only if
the bytes differ — in the same commit as the write, so creating a concept in a 100-entry journal is
one added line, not a re-sent index. Every map is checked, not only those the write touched: the
work is in memory, and an index edited out of band heals on the next write.

```
<!-- cartographer:index begin — generated from this map's concepts; edit outside the block -->
### <Type>
- [[<id>]] — <title>
<!-- cartographer:index end -->
```

The entries are the map's **direct** concepts (two-segment IDs: an expanded concept is one entry,
its satellites none), titled from the frontmatter or by the ID. A map lists them by title then ID,
under a `### <Type>` heading only when it holds at least two types (untyped last, as `Other`); a
journal newest ID first, grouped by `### YYYY-MM` past 30 entries (IDs with no date prefix last,
under `Undated`). The same concept set always renders the same bytes. The block is appended after
the curated text the first time and replaced in place afterwards; every byte outside it is the
operator's. `index_patch` refuses an edit that changes the block (`generated_index`), `concept_move`
leaves a generated index to the server instead of editing it, and `lint` reports `index_stale`
(directory-level) when the block differs from what the next write would put there — in place
of `index_incomplete`, which a generated map never gets. A KB's `instructions.md` that tells agents
to add new pages to the index is the `cartographer-kb-doctor` skill's to update, not the server's.

### Cost thresholds (D301)

`index: generated` is the one cost key a map sets: the server keeps the map's concept list (§Generated indexes); `curated` or `""` removes it. Every other threshold of the cost kinds is a constant (D907): no map overrides it, because a threshold a map could raise is a check a map could switch off.

| Check | Fires when | Constant |
|---|---|---|
| `repeated_fact` (review item, and the write-time finding of the written concept's map, D351) | a normalised line of at least 40 bytes is carried by at least 3 concepts (whole lines are compared, inline code included: lines that differ only in a code span are different facts, #1406); a line that is only a link or citation (no letter or digit once its links are removed, #1864), a line from a template, and a page's own status lines (its leading blockquote above the first H2 whatever the status, e.g. `> Archived YYYY-MM-DD: no durable lessons.` or `> Index page. ...`, #1194; on a page with a finished status (retired, in the done, resolved or deprecated family, or cancelled, rejected, merged and the like), also its first plain paragraph line above the first H2, #2072), and a list item that opens with an ISO date (a page's dated history line, #2565), are not facts; a concept of a map with `kind: journal` (D1406) or of `shape: ingest-unit` (D2339) does not count, neither as the written page nor as an owner | `repeatedFactMinBytes = 40`, `repeatedFactMinConcepts = 3` (`internal/lint/review_cost.go`) |
| `read_hotspot` | a concept has at least 50 inbound links and a body of at least 16 KiB | `hotspotMinInDegree = 50`, `hotspotMinBytes = 16 KiB` |
| `concept_oversize` (observation, D947) | a concept's body is over half the 60 KB read guard (30000 bytes) | `conceptOversizeThreshold` (`internal/lint/lint.go`) |
| `map_oversize` (observation, D313, D947) | a map has more than 50 top-level concepts | `mapOversizeThreshold = 50` |
| `title_quality`, length rule (D315) | a title is longer than 100 characters | `defaultTitleMaxLength = 100` (`internal/lint/conformance.go`) |

The reply is the page: keep the fact in one concept and link to it, split a hotspot or an oversized concept into satellites (`concept_expand`), split an oversized map, shorten the title. `concept_oversize` and `map_oversize` are observations, not lint findings (§Observations, D947): `kb_review` lists them, no write is refused or told of them.

Page-name key (D315), read by `title_quality`:

| Key | Meaning | Default |
|---|---|---|
| `forbidden_title_terms: [...]` | substrings no title in this map may carry, matched case-insensitively | none |

`forbidden_title_terms` is a non-empty list; anything else is `contract_malformed`. `map_update` sets it.

Read-whole key (D1207), read by `search`, not by lint:

| Key | Meaning | Default |
|---|---|---|
| `read_whole: [...]` | concept types whose pages are read whole: a `search` hit on one carries `read: "whole"` | none |

A page of a journal (`kind: journal`: incidents and every dated log) is read whole whatever this lists; the type vocabulary is the KB's, the server ships none. `read_whole` is a non-empty list of types, matched exactly and case-sensitively like `required_fields.<Type>`; anything else is `contract_malformed`. It checks nothing, so it is not a rule and dropping an entry is no loosening. `map_create` and `map_update` set it.

### No check can be switched off (D907)

Nothing in a KB switches a lint check off or hides a finding ([D907](decisions/D907-the-lint-cannot-be-escaped.md)). Every finding is closed by fixing the page or the map contract; a Health panel with no findings is what a finished `cartographer-kb-doctor` session leaves, and it means the pages are right, not that something was set aside. A false positive is a defect of the check: report it and the check is fixed for every KB, instead of one page silencing it. What was removed:

- `lint_ignore` in a concept's frontmatter (D159) and in a map's `_map.md` (D306), and `lint_accept` in `instructions.md` (D332, D907);
- the per-map thresholds and opt-outs: §Cost thresholds, §Decay checks, §Templates are page schemas, §Maps and Journals (**Removed keys**);
- the suppression inventory (D834, D907: `lint.RunWithSuppressions`, `kb_status.suppressions`), `lint.CheckAcceptability` and `kb_status.conformance.acceptability` (D313), and the check `lint_ignore_invalid`;
- the dismissal of a `kb_review` item (§Review keys): each kind closes when the pages it names are in the state it asks for.

The legacy keys are reported and dropped, never honoured:

| Where it is found | Finding | Fix |
|---|---|---|
| `lint_ignore` or any other removed key in a `_map.md` | `contract_legacy_key` on the `_map.md` | `rewrite_contract` (`kb.RealignContract`) |
| `lint_accept` in `instructions.md` | `contract_legacy_key` on `instructions.md` | `rewrite_contract`: the repair drops the key |
| `lint_ignore` in a concept's frontmatter | `nonstandard_field` (§Conformance checks) | `drop_field` |

`kb_repair` applies each, and so do the unattended repairs (the checks are auto-repair safe).

`superseded_target_retired` (D1069) is reported on a page whose `superseded_by` names a `superseded` concept that has a `superseded_by` of its own, when following the explicit chain ends at a concept that is not `superseded`: that end is the current replacement (fix `set_value superseded_by`, not auto-repair safe, since a middle page can be retired for a reason that does not transfer). A `deprecated` or `archived` target is history kept readable on purpose and is never walked past; a chain that dead-ends or cycles has no single better state. On write only the written page's own pointer is examined, so retiring the middle page is never refused for a finding on an untouched page.

`index_lists_retired` (D344) is one finding per retired concept that a curated index of a live map still lists (D366; one per index before); journals, generated indexes and maps where at least half of the top-level concepts are retired (an archive) are exempt. That rule is `kb.IsArchiveMap`, the one function the lint exemption and the overview's `archive` flag both ask, which the Atlas's rail shows as an "Archive" badge (D820); no contract field marks an archive. `concept_archive` removes the entry (an advanced tool; without it, `kb_repair` on this check or `index_patch` does, and the message says so); the finding catches a hand-made retirement. It carries `drop_index_entry` (D366, `field` = the concept; auto-repair safe, in `lint.AutoRepairOrder`) when a line of the index lists that concept and nothing else, and the repair drops that line (the code `concept_archive` uses); a concept cited only on lines with other links keeps no fix and stays with the doctor. The finding's path is the index, so the repair is a map repair (`lint.MapRepairCheck`), not a concept write. A retired concept left in a live map is never asked back in: `index_incomplete` skips it (D826), so the entry the repair drops does not come back as a finding on the next run.

Structural checks flag defects, not structure (D313): `link_to_retired` is **one finding per retired concept**, on the retired concept ("retired, still linked by N live concepts: …"; the declared
`superseded_by` successor and linkers in a journal are not counted), so retiring a component is one
decision. It reports `deprecated` and `superseded` concepts only: an `archived` entry is retired from the work queue, not wrong, so a live page linking it (the dated back-link the harvest writes, a citation of the entry as evidence) is provenance, not reliance (#1193); when the retired concept declares a `superseded_by` that resolves to a **live** concept (one hop: a retired successor, an unresolvable one or none keeps the finding as judgement) the finding carries `retarget_links` (D366: `field` = the retired concept, `to` = the successor, `targets` = the linkers it counts; cross-concept, auto-repair safe), and the repair points every markdown link and wiki-link of those linkers at the successor, keeping label, anchor and alias; a linker that already linked the successor ends up with a repeat the existing `repeated_link` / `duplicate_link` fixes remove on the same run;
The `cut_concept` observation does not count an expanded concept's own satellites or a journal's entries among the
nodes a vertex separates; `secrets_on_non_service` says to move the refs to a Service concept; and
`machine_path` never fires for the conventional tool paths `~/.ssh/`, `~/.kube/`, `~/.m2/`,
`~/.config/`, `~/.cache/`, `~/.local/`, `~/.gnupg/` (a fixed list; no map adds to it, D907), nor for a path under a prefix the KB lists in `remote_path_prefixes` of its `settings.yaml` (D2413), nor for a path inside a fenced block that runs on a remote host: the nearest non-blank line before the fence names `ssh <host>`, or the block's first line is an `ssh <host>` command or a prompt carrying a hostname (`user@host:…$`, `user@host$`, `[user@host dir]$`, `root@host#`; a bare `$ ` is not remote). The match is a heuristic, a line that merely says "ssh to" also counts (D1195). The `missing_value_contract` observation skips a field whose every value is a date, and a field whose values are identifiers: every value URL-shaped, or each of at least three carrying concepts holding its own value (D720).

`orphan` is a concept no other concept links to; its message says to add a link to it from an existing page in the same `concept_batch` (an outgoing link does not count, #2239). A page cited in another page's frontmatter `provenance` is not an orphan: being cited is a way in (D720). A retired concept (`deprecated`, `superseded`, `archived`) is never an orphan: `link_to_retired` (on a deprecated or superseded one) and `index_lists_retired` push links away from it, and an archived one is reached through the dated links of the harvest, so asking for one would contradict them (D826). The same rule runs the other way in `link_to_retired`: a linker that is itself retired does not count as a live one, so a retired parent of an expanded concept is not a live linker of its satellites. A resolved cross-KB link counts as an edge, incoming or outgoing (`docs/cross-kb-links.md`).

The only live concept of an archive (a first-level directory of `data/`), or of the whole KB, is not an `orphan` either: the write that creates a first page cannot link it to anything, and the map's index reaches it (D1099). Live is counted on the whole KB, retired pages (D826) do not count, and `services/` is not an archive. The next page of the archive links as usual, and a `lint` run then reports the first page if nothing links it.

### Active checks (D371)

Every check runs by default, and no map or page can turn one off (D907). A check is **inactive** on a KB only when it has nothing to compare against: the template checks when no map declares `templates` or `default_template` (`template_section_missing` included), `unknown_type` without a type palette, `stale_open` when no map ages its open pages (a journal, or a map with `open_statuses` or `stale_after`), `missing_required_field` / `invalid_field_value` / `forbidden_field` when no map declares the matching key, `index_incomplete` when every map has `index: generated` (which replaces it by construction) and no map holds an expanded concept (the index of an expanded concept is always curated), `index_stale` without a generated index, `forbidden_term` without a forbidden term in `glossary.yaml`, `unknown_placeholder` / `unused_placeholder` without `paths.yaml`, `sops_missing_file` without `secrets/`, `legacy_path` without `legacy_paths` in `instructions.md`, and `source_uncited` without a `Source` concept. `lint.Inactive` computes this and `GET /api/ui/v1/kbs/<kb>/checks` reports it (`active: false` and a `reason`); an inactive check's zero in the Atlas Health coverage is greyed out, not counted clean. There is no opt-out to name: the check becomes active the moment the KB declares what it compares against. A check that would fire once per page on a map that never chose it is not made default: a map with no templates is not a finding at all, and `kb_review`'s `template_proposal` proposes the ones its pages already follow (D947).

### Check catalogue (D354)

Every lint check is one entry in `internal/lint/registry.go`; the tables that say which checks are
fixable, which a write could have avoided, and which are listed on the Artifacts panel are
projections of it. This catalogue is generated from it (a test fails when it drifts):

- **Level**: `concept` (one page, its map contract; evaluated by one function for `lint` and for the
  write path), `graph` (needs the link graph or KB-wide data), `map` (a map or an expanded concept's
  directory), `artifact` (a KB-root file, only an unscoped lint), `kb` (a KB-level file or a
  `kb_review` kind).
- **Avoidable at write** (D907): a write that introduces a finding of this check could have avoided
  it within the same call. `-` marks a check no write can avoid; the reason is in §Which checks a
  write could have avoided below.
- **Fix**: the fix kinds `kb_repair` applies. **Auto-repair safe**: the fix needs no person, so the
  unattended repairs run it (`lint.AutoRepairChecks`: write, heartbeat and `kb repair --apply`; no setting narrows them, D907). **On write**: a write response evaluates it
  (`CheckConcept` for `concept`, `ScopedCheck` for `graph` and `map`).
- A finding has no severity (D947): every finding of a registered check is a problem, built through one constructor that reads the registry. Findings are listed in the registry's category order (`lint.Categories`), then by check, then by path: an order to start from, not a judgement of gravity.
- **Auto-repair runs to a fixpoint (D355).** Repairs depend on each other (a field rename exposes a
  prose value, a split exposes an invalid value), so the unattended paths never apply one check per
  pass. Stage 1 repairs each concept to a fixpoint: re-evaluate the in-memory content with
  `CheckConcept`, apply the allowed checks' fixes, repeat until none is left (at most 8 passes; a content
  seen twice is an oscillation), then write the concept once. A concept that does not converge is not
  written and is reported as `did not converge: <checks>` (stderr and the run log). Stage 2 runs the
  `CrossConcept` checks one by one through the per-check applier (it keeps the mutual-pair guard); if it
  changed anything, stage 1 runs once more on the concepts it touched. Only `Auto-repair safe` checks run
  unattended. The operator's `kb_repair` tool is unchanged (any
  fixable check, one at a time, dry run by default).

<!-- lint:catalogue:begin — generated from internal/lint/registry.go; run `go test ./internal/repodocs -run TestLintCatalogueIsUpToDate -args -update` -->
| Check | Level | Avoidable at write | Fix | Auto-repair safe | On write |
|---|---|---|---|---|---|
| `malformed_frontmatter` | concept | yes | - | - | yes |
| `stringified_list` | concept | yes | `listify_field` | yes | yes |
| `stale_claim` | concept | - | - | - | yes |
| `status_semantics` | concept | yes | - | - | yes |
| `contradiction_status` | concept | yes | - | - | yes |
| `machine_path` | concept | yes | - | - | yes |
| `potential_secret` | concept | yes | - | - | yes |
| `mangled_placeholder` | concept | yes | - | - | yes |
| `missing_title` | concept | yes | `set_value` | yes | yes |
| `title_h1_mismatch` | concept | yes | `sync_h1`, `set_value` | yes | yes |
| `title_quality` | concept | yes | `set_value` | yes | yes |
| `missing_required_field` | concept | yes | - | - | yes |
| `invalid_field_value` | concept | yes | `set_value`, `list_value` | yes | yes |
| `forbidden_field` | concept | yes | - | - | yes |
| `nonstandard_field` | concept | yes | `rename_field`, `drop_field` | yes | yes |
| `tool_param_field` | concept | yes | `drop_field` | yes | yes |
| `prose_value` | concept | yes | `split_value` | yes | yes |
| `stale_open` | concept | - | - | - | yes |
| `wait_undated` | concept | yes | - | - | yes |
| `closed_with_open_items` | concept | yes | - | - | yes |
| `template_section_missing` | concept | yes | - | - | yes |
| `template_missing` | concept | yes | `set_value` | yes | yes |
| `template_unknown` | concept | yes | - | - | yes |
| `template_not_allowed` | concept | yes | - | - | yes |
| `template_type_mismatch` | concept | yes | `set_value` | yes | yes |
| `template_field_missing` | concept | yes | - | - | yes |
| `template_field_value` | concept | yes | `set_value` | yes | yes |
| `template_extra_section` | concept | yes | - | - | yes |
| `template_section_alias` | concept | yes | `rename_heading` | yes | yes |
| `template_section_order` | concept | yes | `reorder_sections` | yes | yes |
| `open_marker` | concept | yes | - | - | yes |
| `repeated_link` | concept | yes | `unlink_repeat` | yes | yes |
| `missing_frontmatter` | concept | - | `add_frontmatter` | yes | - |
| `unparseable_frontmatter` | concept | - | `quote_value` | yes | - |
| `missing_type` | concept | - | `set_value` | yes | - |
| `concept_too_deep` | concept | - | - | - | - |
| `nonslug_file_name` | concept | yes | `move` | yes | - |
| `empty_concept` | concept | yes | - | - | - |
| `imported_draft` | concept | - | - | - | - |
| `secrets_on_non_service` | concept | yes | - | - | yes |
| `secret_ref_broken` | concept | yes | - | - | yes |
| `sops_format_mismatch` | concept | yes | - | - | yes |
| `sops_missing_file` | concept | yes | - | - | yes |
| `legacy_path` | concept | yes | `replace_prefix` | yes | yes |
| `broken_link` | graph | yes | `rebase_link`, `rewrite_wiki_link` | - | yes |
| `broken_cross_kb_link` | graph | yes | - | - | yes |
| `duplicate_link` | graph | yes | `drop_link_item`, `rewrite_link_item` | yes | yes |
| `reciprocal_link_item` | graph | yes | `drop_link_item` | - | yes |
| `bare_link_list` | graph | yes | - | - | yes |
| `index_link_form` | graph | yes | `rebase_link`, `rewrite_wiki_link` | yes | yes |
| `orphan` | graph | yes | - | - | yes |
| `broken_relation` | graph | yes | - | - | yes |
| `superseded_target_retired` | graph | yes | `set_value` | - | yes |
| `link_to_retired` | graph | yes | `retarget_links` | yes | yes |
| `unknown_placeholder` | graph | yes | - | - | yes |
| `forbidden_term` | graph | yes | - | - | yes |
| `source_uncited` | graph | - | - | - | - |
| `unknown_type` | graph | yes | `set_value` | - | - |
| `value_case_variant` | graph | yes | `set_value` | yes | - |
| `digest_missing` | graph | - | - | - | - |
| `contract_malformed` | map | yes | - | - | - |
| `legacy_archive_descriptor` | map | - | - | - | - |
| `contract_legacy_key` | map | - | `rewrite_contract` | yes | - |
| `index_incomplete` | map | yes | - | - | yes |
| `index_lists_retired` | map | yes | `drop_index_entry` | yes | - |
| `index_stale` | map | - | - | - | - |
| `expanded_missing_index` | map | yes | - | - | - |
| `expanded_ambiguous` | map | yes | - | - | - |
| `expanded_as_category` | map | yes | - | - | - |
| `unlistable_assets` | map | yes | - | - | - |
| `oversized_asset` | map | yes | - | - | - |
| `orphan_asset` | map | - | - | - | - |
| `unmapped_folder` | map | yes | `scaffold_map` | yes | yes |
| `stray_file` | map | yes | - | - | - |
| `skill_invalid` | artifact | yes | - | - | - |
| `skill_warning` | artifact | yes | - | - | - |
| `requires_invalid` | artifact | yes | - | - | - |
| `degraded_name_collision` | artifact | yes | - | - | - |
| `legacy_skill_name` | artifact | yes | `move_skill` | - | - |
| `legacy_tool_name` | artifact | yes | `strip_tool_prefix` | yes | - |
| `skill_broken_ref` | artifact | yes | - | - | - |
| `skill_git_command` | artifact | yes | - | - | - |
| `skill_missing_perimeter` | artifact | yes | - | - | - |
| `cross_kb_path` | artifact | yes | - | - | - |
| `junk_file` | artifact | yes | `untrack` | - | - |
| `symlinked_path` | artifact | - | - | - | - |
| `junk_asset` | artifact | yes | - | - | - |
| `missing_instructions` | artifact | - | - | - | - |
| `artifact_unused` | artifact | - | - | - | - |
| `artifact_unprefixed` | artifact | yes | - | - | - |
| `hook_invalid` | kb | yes | - | - | - |
| `mcp_invalid` | kb | yes | - | - | - |
| `missing_registry` | kb | - | - | - | - |
| `unused_placeholder` | kb | - | - | - | - |
| `kb_relation_unresolved` | kb | - | - | - | - |
| `kb_relation_cycle` | kb | - | - | - | - |
| `kb_contains_cycle` | kb | - | - | - | - |
| `duplicate_candidate` | kb | - | - | - | - |
| `zombie_work` | kb | - | - | - | - |
| `promotion_candidate` | kb | - | - | - | - |
| `glossary_gap` | kb | - | - | - | - |
| `lint_judgement` | kb | - | - | - | - |
| `repeated_fact` | kb | - | - | - | - |
| `read_hotspot` | kb | - | - | - | - |
| `scattered_work` | kb | - | - | - | - |
| `status_reclassify` | kb | - | - | - | - |
| `harvest_candidate` | kb | - | - | - | - |
| `lesson_unpromoted` | kb | - | - | - | - |
| `index_unclassified` | kb | - | - | - | - |
| `template_proposal` | kb | - | - | - | - |
| `map_naming` | kb | - | - | - | - |
| `observation` | kb | - | - | - | - |
<!-- lint:catalogue:end -->

#### Which checks a write could have avoided (D907)

Every other check is avoidable at write, and the write gate refuses a write that introduces one (D907). The registry field is `AvoidableAtWrite`; these are the checks it is false for, grouped by why no write can avoid them:

| Why | Checks | Reason |
|---|---|---|
| Time | `stale_claim` | a `review_after` date that has passed: the page was fine when written |
| Time | `stale_open` | an open page older than the map's effective `stale_after`: it ages without a write |
| Legacy state | `legacy_archive_descriptor` | a `_archive.md` descriptor from before D77; no write creates one |
| Legacy state | `contract_legacy_key` | a `_map.md` or `instructions.md` that still carries a key D907 removed; `kb_repair` drops it |
| The KB's initial state | `missing_instructions` | the KB has no `instructions.md` yet, and the finding has no file to name |
| The KB's initial state | `missing_registry` | placeholders are cited and the KB never got a `paths.yaml` |
| Work another tool does | `digest_missing` | archived journal entries no `digest` of the same journal links: archiving and writing the digest are two writes of the harvest (D1069) |
| Work another tool does | `source_uncited` | a `Source` marked `ingested` that no page cites: the ledger and the pages built on the source are different writes (`source_register`, `concept_write`) |
| Work another tool does | `imported_draft` | `status: imported`, set by `cartographer import` until the page is curated |
| Work another tool does | `index_stale` | the generated index block differs from the graph: the server rewrites it after the write, in the same commit (§Generated indexes) |
| Work another tool does | `orphan_asset` | an asset no page of its dossier cites: `asset_write` and the page that cites it are different calls |
| Not created by a write | `symlinked_path` | a symlink arrives with a git checkout or a hand edit; no tool creates one, and concept and asset paths refuse it |
| Appears with time, not with a write | `artifact_unused` | a skill or agent is flagged by the usage reports and the clock (D1043); adding one must never be refused for not having been used yet |
| Refused by the write path before lint | `missing_frontmatter`, `unparseable_frontmatter`, `missing_type`, `concept_too_deep` | the write is refused before it is linted, so the refusal is already the gate; `lint` reports a page that reached disk another way |
| Whole graph, map or KB, not evaluated by the write path | `unused_placeholder` | a `paths.yaml` key no page or artifact cites: it depends on every page |
| Depends on other KBs and on the server's mounts | `kb_relation_unresolved`, `kb_relation_cycle`, `kb_contains_cycle` | a `depends_on` entry of `settings.yaml` that no mounted KB matches (not mounted, another remote, no remote, the KB itself, a chain too long) or that depends back on this KB: nothing a write does resolves it, so neither blocks a write or enters `kb_repair`. They are appended to the whole-KB result of `lint`, `kb_status` and the Atlas after the cached run, never to `gate_check`, `commit_gate`, the doctor nudge or the lint history. A caller sees one only if it reads whole the KB and every KB it names (`Finding.OtherKBs`); the three unmatched reasons share one text. `kb_contains_cycle` is the same for a `contains` entry that names this KB or leads back to it through contained KBs (a contained KB that is not mounted is no finding), shown the same way |
| Not a lint finding | the review kinds (`lint.ReviewKinds`): `duplicate_candidate`, `zombie_work`, `promotion_candidate`, `glossary_gap`, `lint_judgement`, `repeated_fact`, `read_hotspot`, `scattered_work`, `status_reclassify`, `harvest_candidate`, `lesson_unpromoted`, `index_unclassified`, `template_proposal`, `map_naming`, `observation` | a `kb_review` item of the doctor's list, not gated: each closes when the pages it names are in the state it asks for (§Review keys) |

### Observations (D947)

A lint finding is a problem: there is no severity, `gate_check` passes only with none, and a write that introduces an avoidable one is refused. A check therefore stays in the lint only if it has a **definite fix**: a state of the KB that makes the finding disappear and is always better than the current one. A state a reasonable maintainer could look at and decide "this is fine as it is" is an **observation**. It is not a finding: `lint`, `gate_check`, a write's response, the safe repairs and the Atlas Health problems never carry one. `kb_review` lists it, as an item of kind `observation` whose `check` names it, so the doctor session, where a person decides, is the only place it appears. Like every review item it closes on page state, never on a dismissal (D907): the generated table says which state, and a test writes it for each observation.

An observation that no page state could close, or that another tool already reports, is not an observation but deleted: `map_without_templates` (the `template_proposal` kind proposes the templates a map's pages already follow), and the `unknown_type` finding in a map that has not adopted types (`template_proposal` again).

<!-- lint:observations:begin — generated from internal/lint/observations.go; run `go test ./internal/repodocs -run TestLintObservationsAreUpToDate -args -update` -->
| Observation | Category | Whole KB only | Why it is not a problem | The item closes when |
|---|---|---|---|---|
| `cut_concept` | links | yes | a hub that holds pages together is often the right shape of a wiki | removing or unlinking the concept disconnects fewer than 3 concepts |
| `island` | links | yes | two pages that belong only to each other are a legitimate pair | a page outside the group links into it, or one of its pages links out |
| `map_misfit` | links | yes | where a page belongs is a matter of taste once its links point elsewhere | the concept moves to the map its links point to, or its links no longer mostly point to another map |
| `concept_oversize` | pages | - | a reference table or a long procedure may be one thing at any length | the body is at most 30000 bytes |
| `map_oversize` | maps | yes | a map grows by construction and none of its pages is the one that is wrong | the map has at most 50 top-level concepts |
| `facet_sprawl` | maps | yes | tags are a free vocabulary, and which values to merge is an editorial call | fewer than 30 distinct tag values, or fewer than half of them used once |
| `missing_value_contract` | maps | yes | whether a field is a closed vocabulary is the map's choice, not a defect | the map declares field_values for the field |
| `moved_id_cited` | links | yes | a journal entry or a quotation keeps the ID a page had when it was written | the page no longer names the old ID outside a link, or a concept with that ID exists again |
| `requires_unresolved` | artifacts | - | the named skill, agent or hook may come from another KB bound to the same client | the entry names an artifact of this KB or of the bundle, or is removed from requires |
| `requires_undeclared` | artifacts | - | a skill may name an agent in prose without needing it; the match is a word search | the skill lists agent:<name> in requires, or its body stops naming the agent outside code |
<!-- lint:observations:end -->

`moved_id_cited` reads moves from the KB's git history, nothing is stored: a commit whose subject starts with `concept_move`, `concept_archive` or `kb_repair` and that renames a concept file is a recorded move (the subject carries no old/new pair, the git rename does), within the last 200 commits that contain a rename, among the last 2000 commits; the pair is git's rename pairing (`-M`, 50 % similarity): a page rewritten a lot in the move can read as delete plus add and is then missed, and identical pages moved in one commit may be paired crosswise, so the suggested ID is git's reading of the move. A subject is the tool's name alone or followed by `: `; a commit that only starts with the name is not a move. A chain of moves is followed to the ID that exists now; an old ID whose chain ends at nothing is not reported. "Cites" is the definition of the `mentions` of a `concept_move` result: the old ID as a whole token outside links, in concepts and in artifact text files (`log.md` and indexes are not scanned); a link to the old ID is `broken_link`'s, so it is never reported twice. The item states history, so only a caller that sees the whole KB receives it; `kb_repair` does not rewrite the text, a journal or a quotation keeps its ID on purpose. An artifact scan that could not read a directory skips the observation for that run (one log line) instead of showing a KB with fewer citations than it has (#1853).

### Conformance checks (D289)

Findings report on every write. In a git KB a write that introduces a finding it could have avoided is refused, and nothing switches that off or accepts the finding (D350, D907, `concurrency.md` §How changes land; the checks no write can avoid are listed above).

A write response carries these checks for the concept it wrote, plus the body, link and light graph checks `lint.ScopedCheck` runs without walking the KB (D312, `control-plane.md` §Writing and ingest); `expanded_missing_index` for the folder of a written satellite included, as in `lint`; the other whole-KB structural checks stay with `lint` and `gate_check`.

Lint also compares a KB with the standard fields the server reads, not only with the contracts the KB declared. Like every finding they are problems (D947), and a check fires only on a field the KB actually has.

- `nonstandard_field`: a frontmatter key that is a known synonym of a standard field. Standard field absent: the finding carries the fix `rename_field <synonym> → <standard>`. Standard field also present: the finding says so and has no fix, since merging values is a judgement. A field the page's own map contract names (`required_fields` or `field_values`, for the page's type or `*`) is not reported: the contract is explicit, so the page keeps that name and the repair never renames it. The fields a keyed type owns, `sources` of `IngestPlan` and `source` of `IngestUnit` (D1201), are never reported either, whatever the map says: the Surveyor's poll reads them under that name (`internal/kb/keyedtype.go`, D2108). Keys match case-insensitively. A `lint_ignore` key on a concept is reported here too, with the fix `drop_field`: D907 removed every way to silence a finding, so the key does nothing and the repair drops it. The synonym table (`StandardFieldSynonyms` in `internal/lint/conformance.go`):

  | Standard field | Known synonyms |
  |---|---|
  | `timestamp` | `updated`, `updated_at`, `last_updated`, `modified`, `date`, `aggiornato`, `data` |
  | `provenance` | `sources`, `source`, `refs`, `fonti`, `fonte` |
  | `status` | `state`, `stato` |
  | `description` | `summary`, `sommario` |
  | `tags` | `keywords`, `parole_chiave` |
  | `review_after` | `review_by` |
  | `superseded_by` | `replaced_by` |

  The `timestamp` synonyms are English words that are legitimate fields in their own right, so they are flagged only when the value is a scalar string that parses as `YYYY-MM-DD` or RFC 3339; `data: some payload` or a list value gets no finding and no fix. The other standard fields flag every synonym.

- `tool_param_field`: a key named like a parameter of a concept-write tool (the names in `lint.ToolParamFields`, the source of truth; a batch delete operation's `force` is not one, since it is a plausible real key), fix `drop_field`. The same write is rejected, see `docs/control-plane.md`.
- `missing_value_contract` (an observation, D947, on the map's `_map.md`): a scalar string field present in at least 5 concepts of the map, with at least 2 and at most 8 distinct values (no cap for `status`, the vocabulary every reader assumes; a single observed value is no vocabulary, #2239) and no `field_values` for it (map-wide or for the dominant type). A field whose every value is a date, a URL, a commit SHA (hex, 7 to 40 or 64 characters, #1378) or unique per page is a stamp or identifier, never suggested. The message lists the observed values with their counts and the line to add, typed (`field_values.<Type>.<field>`) when at least 90 % of the carrying concepts share one type. `title`, `type`, `description`, `timestamp`, `review_after`, `superseded_by`, the free-form or list-shaped `provenance`, `tags`, `resource`, `secrets_source`, and the synonyms above are never suggested (D295). No fix: declaring a vocabulary is a judgement, so `kb_review` lists it (kind `observation`, the proposal in its `proposal` field) and `lint` does not.

- `malformed_frontmatter` (no fix, D295): a top-level key with a scalar value followed by indented `- ` lines. The stdlib-only parser (D8) keeps the scalar and drops the lines, so the value is silently truncated; the message names the key and the line.
- `stringified_list` (fix `listify_field`, D314, D357): a list field (`provenance`, `tags`, `related`, `open`, `secrets_source`) whose parsed value is a string, whatever it looks like: `"[a, b]"`, `"[a]; [b]"`, `"- a"`, but also the commonest shape, a bare `tags: "x, y"` or `tags: backup`. The parser reads a quoted flow list as a scalar, so nothing else sees it. `kb_repair` rewrites it as a real list: a written list splits as written; a bare string splits on commas only for the identifier fields (`tags`, `related`, `open`), while `provenance` and `secrets_source` become a one-element list with no split, since a source citation may contain commas (`"Talk, 2024"`).
- `title_h1_mismatch` (fix `sync_h1` or `set_value`, D315, D357): the frontmatter `title` and the body's first `# ` heading both exist and differ. The title is the label `concept_list`, search and the Atlas show, so the heading is normally the wrong one: `kb_repair title_h1_mismatch` overwrites it with `# <title>` (plain text: formatting in the old heading goes; only the first heading, never one in a code fence). When the title is the one `title_quality` rejects (decorative characters, over-long, a status word, a forbidden term) and the heading is not, the heading is the good side: the fix is `set_value title` with the heading's text. When both fail the predicate there is no fix (judgement). `title_quality` and this check share one predicate (`titleTextIssues`).
- `missing_title` (fix `set_value title`, D357): no title. The fix is the first heading when it passes the `title_quality` predicate, else, for a file name that is a slug, the name with `-` and `_` turned into spaces and the first letter upper-cased; a heading that fails the predicate and a non-slug name give no fix.
- `repeated_link` (fix `unlink_repeat`, D357): the same target linked more than once in one paragraph (a list item or heading is its own paragraph; code and images are skipped; `duplicate_link` covers text against "See also"). One finding per target; the fix keeps the first link in each paragraph and turns the later ones into their label text.
- `unknown_type` (fix `set_value type` when one known type matches case-insensitively, else judgement, D357): a `type` outside the KB's palette, the union of the types its `templates/*.md` declare and the `concept_types` of its strict maps. A KB with an empty palette (no template with a literal type, no strict map) is not checked. A type with no case-insensitive match is reported only where the page's map has adopted types (`concept_types`, so strict, or `templates`), and its message names the fix: declare the template that `kb_review kind=template_proposal` proposes. In a map that has adopted neither, an undeclared type is the KB's declaration to make and not a finding (D947, superseding D688): `template_proposal` proposes the template. The types the server keys on (`kb.IsKeyedType`, D853) are exempt when no declared type matches them in any case and the page's map is not strict; in a strict map that does not list one the finding stays, with the fix "add it to the map's `concept_types` (`map_update`), or move the page". A strict map checks against its own `concept_types`, not the palette: a type another strict map declares is still reported there, with the same fix (#896).
- `value_case_variant` (fix `set_value status` to the majority spelling, D357): a `status`, in a map whose contract does not constrain it (`invalid_field_value` owns a constrained one), that equals case-folded a different spelling used by more concepts KB-wide. A tie reports both sides and fixes neither.
- `unmapped_folder` (on the folder, fix `scaffold_map`, D357): a top-level `data/` folder that holds concepts and has no `_map.md` (nor legacy `_archive.md`): `map_list` shows it with no title or kind and no contract applies. The message names the closest declared Maps and `map_create`. A write that puts a page in such a folder is refused by the write gate when the KB declares at least one Map (a KB with none is legacy and unjudged); editing a page already there is not (D2206), and the reserved `services/` namespace is never one (#2223). The fix writes the descriptor `map_create` writes for `kind: map` (`type: Map`, `title` from the folder name, no contract; `index.md` and `log.md` only when missing), through the same KB function (`ScaffoldMap`). It repairs folders, not concepts: the response of `kb_repair` says `found_folders`, and repair-on-write never runs it.
- `stray_file` (no fix, D357): a non-Markdown regular file in `data/` outside any expanded concept (at the top of `data/` or directly in a map), neither junk (`junk_file`) nor hidden. Moving or deleting it is judgement, so it is a `lint_judgement` review item.
- `title_quality` (fix `set_value title` for the decorative-characters case only, D315, D366): the title carries a decorative character (emoji and pictographs only: the Unicode Emoji property, regional indicators, variation selectors and the zero-width joiner; the text dingbats `✓ ✗ ❯ ➜` and ASCII symbols, the degree sign and the registered, copyright and trade-mark signs are part of the title), is longer than 100 characters (`defaultTitleMaxLength`, a constant: no map changes it, D907), holds a lifecycle word (`attivo`, `active`, `dismesso`, `deprecated`, `draft`, `superseded`, `preparazione`, `archiviato`, `archived`, `declassato`, whole words, only where a status sits: the title's last word or a trailing `(…)` or `[…]`, so "Backup — redundancy of the active pool" is clean) while the concept has a `status` field, holds one of the map's `forbidden_title_terms`, or the concept's own slug starts `YYYY-MM` in a map that is not `kind: journal`. A page marked `origin: external` gets none (D1195). One finding per rule that fires; a KB that wants it stricter promotes nothing here, it fixes the titles. Only the decorative case has a fix (auto-repair safe, D366): the title without those characters and with the whitespace collapsed, when something is left; the heading follows through `title_h1_mismatch` in the same fixpoint. Length, status word, forbidden term and date slug are wording judgements and keep none.
- `mangled_placeholder` (no fix, D314): the body holds a `` `repo:key` `` or `` `path:key` `` code span followed within 40 characters by "between double braces" (or its Italian/French forms): a `{{…}}` placeholder an import unwrapped into prose. Fenced blocks and lines containing `{{` are skipped.
- `potential_secret` (no fix, D1202; the matcher is the leaf package `internal/secretscan`, a leaf any client package may import, so a new token format is a row there): a known token format (GitHub, GitLab, Anthropic, OpenAI, AWS access key id, Slack, Google API key, Stripe or age key, each with its real length and charset) or a PEM private-key header whose next non-empty line holds at least 16 base64 characters, in the body (code fences included) or anywhere in the frontmatter: every value (nested blocks included) and every raw line, even one the parser drops (a list item after a scalar, a `#` comment). A placeholder does not match (the part after the prefix, ignoring `_` and `-`, is one repeated character, or holds a run of `x`, `X` or `*`), and a bare PEM header quoted in documentation is not a finding. Pages marked `origin: external` are scanned too. It is avoidable at write (D907), so a write that introduces one is refused, and nothing accepts it or auto-repairs it. The message names the kind and the location (`body line N`, the frontmatter field, or `frontmatter line N` for a line outside any parsed value), never the matched text. The fix: move the value to the KB's `secrets/` (SOPS-encrypted), or rewrite an example as a placeholder; when the page has git history the message adds that the value is already there and must be rotated (a new page, never committed, gets no such claim).

`broken_link` and `duplicate_link` carry mechanical fixes (D295). `broken_link` in the `index.md` of an expanded concept carries `rebase_link` (`field` the href, `to` the rewritten href) when the link resolves against the pre-expansion file `<id>.md`, which is how a link that predates `concept_expand` reads. `duplicate_link` is one finding per repeated target, and carries `drop_link_item` (`field` the exact list line) when that item is a single link and nothing else: the link stays in the text, the item goes, and a section left with no item loses its heading — unless the page's template requires that H2 (by name or alias, and not among its optional sections) or a deeper heading follows it, in which case the empty heading stays (D827); a line of prose under a links heading is enough to keep the section, and the `duplicate_link` and `template_section_missing` messages say so. The links section ends at the first following heading of any level, so a `###` under it is text: its links are not the section's, and the repair never edits it (D827). An item with any other word keeps no fix — the word may be the reason. A `rebase_link` with an empty `to` (D310) is a link that resolves to the concept itself: the repair keeps the label and drops the link syntax. `broken_link` also carries `rewrite_wiki_link` for `[[map/]]` of an existing map. `index_link_form` (D310) flags a link spelled `<concept>/index` where the concept exists: a markdown href gets `rebase_link` to the relative `<concept>.md`, a wiki-link `rewrite_wiki_link` (`field` the old ID, `to` the new; alias and anchor are kept). `reciprocal_link_item` (D301) carries the same fix for a link-only item whose target links back to the concept from its text — a back-link only in the target's own links section does not count, so a mutual pair listed only in the two links sections is never flagged and repairing it can never drop the edge (D309): backlinks keep the edge navigable both ways, so the item is a second write for an edge the server already exposes. It is an efficiency choice the operator makes with `kb_repair reciprocal_link_item` (the heartbeat never runs it), not conformance debt, and refines D287 without reverting it: only reciprocated items go, the section stays. `map_misfit` names only a map whose contract admits the concept's type (a strict map's `concept_types`); with no admitting majority there is no finding.

### Value vocabularies (D296)

D289 converges field names; D296 converges **values**, starting with `status`. The server knows *families* of synonyms, never the canonical value: that is always the KB's — the one its contract declares, or the most frequent one observed. Values compare after folding case, accents, whitespace and `_` (`In corso` ≡ `in-corso`). The built-in families (`lint.ValueSynonymFamilies`) ship English plus the languages contributors add, and a map extends them in any language with `value_synonyms.<canonical>: [synonym, …]` in `_map.md` (or `map_update` `value_synonyms`); a KB in a language the table does not know gets no automatic answer until it declares its synonyms — never a wrong one.

| Family | Members |
|---|---|
| `done` | done, completed, complete, completato, completata, finito, finita, chiuso, chiusa |
| `resolved` | resolved, risolto, risolta, closed, fixed |
| `in-progress` | in-progress, in-corso, wip, ongoing, doing |
| `blocked` | blocked, bloccato, bloccata, on-hold, in-attesa, waiting |
| `proposed` | proposed, proposto, proposta |
| `draft` | draft, bozza |
| `active` | active, attivo, attiva, current |
| `deprecated` | deprecated, dismesso, dismessa, retired |
| `suspended` | suspended, sospeso, sospesa |

`open`, `decision-needed`, `reference`, `accepted`, `rejected`, `superseded`, `mitigated`, `monitoring` are deliberately in no family: they are distinct states, or KB-specific.

- The `missing_value_contract` observation on `status` folds each family onto its majority member and each prose value onto its leading token, and carries a structured `proposal: {key, field, type?, values, mapping, drop?}` next to the message (`drop` is used by `facet_sprawl` only). Declaring it is the operator's judgement (`map_update`); after that the per-concept findings are mechanical.
- `invalid_field_value` carries `set_value` when the value is, up to folding or by family, exactly one allowed value. Two candidates, or none, give no fix. On a **list** field (`tags`) it reports one finding per bad item (D1197) and the fix is `list_value` `{field, from, to}`: `to` is the one allowed value the item folds onto (case, accents, `-`/`_`/space, the contract's `value_synonyms`), and an item related to no allowed value carries `to` empty, which removes it; the list is then deduplicated, and a list left empty loses the key (`missing_required_field` then reports it, a person's call). An item that two allowed values claim has no fix. A removal is applied **only** by an explicit `kb_repair invalid_field_value` (or `cartographer kb repair --apply`): the write path and the background repair apply renames only, because an unattended drop would erase a tag written before the `map_update` that declares it.
- `prose_value`: `status`, or a field the contract constrains, holds a sentence (a separator such as ` — `, `;`, `: `, or more than three words), unless the whole value is one the contract allows (a `field_values` entry, and for `status` also a family member or an `open_statuses` entry): the gate never refuses the contract's own value. It carries `split_value` when the leading token is a contract value or, with no contract, a family member: the field keeps the token and `kb_repair` writes the rest as `> <field>: <rest>` after the first heading, so nothing is lost.

### Invalid pages are lint checks (D356)

`validate` reports what the write path would refuse about a page; lint reports the same facts so the repair, the heartbeat, `kb_review` and the doctor see them. `validate` itself is unchanged.

- `missing_frontmatter`: no frontmatter block (an empty file included). Fix `add_frontmatter`: `type` is the resolved type, `title` the first H1, else the file stem with `-`/`_` turned into spaces. No fix when the type does not resolve.
- `missing_type`: a block with no `type` (delimiters and zero keys are this, not `missing_frontmatter`). Fix `set_value type` with the resolved type.
- `unparseable_frontmatter`: the block does not parse. Fix `quote_value`: only when exactly one line fails, the lines after it are plain top-level entries, and double-quoting that line's value (escaping `"` and `\`) makes the block parse with the same key set.
- `concept_too_deep`: more than three ID segments outside `services/`. No fix (where a page belongs is judgement): a `lint_judgement` item.
- `nonslug_file_name`: the file stem (the directory name of an expanded concept) is not `^[a-z0-9]+(-{1,2}[a-z0-9]+)*$`, or is a Windows device name (a valid slug, so no fix: rename it with `concept_move`). Fix `move` to the slugified ID (`ß`/`ẞ` → `ss`, `æ`/`Æ` → `ae`, `œ`/`Œ` → `oe`, `þ`/`Þ` → `th`, `ĳ`/`Ĳ` → `ij` before lowercase accent folding; runs of other characters → `-`), applied through `concept_move`'s code path so inbound links are rewritten; `CrossConcept`, stage 2 of the heartbeat. No fix, and a message naming it, when the target exists.
- `empty_concept`: no non-whitespace body. No fix: nothing is ever deleted automatically; a `lint_judgement` item.

These checks are evaluated by `Run` only, not by a write's own `findings`; a write that would produce `missing_frontmatter`, `unparseable_frontmatter`, `missing_type` or `concept_too_deep` is refused before it lints. **Type resolution**, shared by both type fixes: the type used by every typed page of the map, when there are at least two and they all agree; otherwise none (the map's `default_template` type comes first once a map declares one). A majority is not enough: a wrong `type` silently changes contracts. Pages without a type are neither votes nor disagreement.

**Repairs may write an invalid page as long as they do not make it worse.** `kb.RepairConcept` has `WriteConcept`'s path resolution, lock and stale guard, but accepts a write when the validation errors after are a subset of those before: a page with no `type` may be rewritten without one, so an unrelated `nonstandard_field` fix is not blocked by it; a page too deep keeps its path; a path that does not exist is never created. It backs `kb_repair`, the fixpoint applier and repair-on-write only. Every agent-facing write tool keeps `WriteConcept`'s full validation.

### Decay checks (D297)

Lint also sees a KB **decaying**: work never closed, closed work not finished, pages without the shape their template promises, open questions nobody counts, facets that stopped being facets. The checks below are problems like any other (D947), except `facet_sprawl`, an observation. A map contract tunes them with these keys, also settable through `map_update`:

| Key | Meaning | Default |
|---|---|---|
| `open_statuses: [...]` | statuses that mean "not finished" | the `in-progress`, `blocked`, `proposed`, `draft` families, `open`, `decision-needed`; never the `active` family, which means "the page is valid" in a journal and in a map alike (D321). `map_create` with `kind: journal` writes `open_statuses: [open, in-progress, blocked]`; a KB that reads `active` as open lists it |
| `open_field: <key>` | frontmatter key that carries the open/closed state of a concept of this map (D347); `open_statuses` lists its open values | `status` |
| `stale_after: <days>` | age after which an open concept is stale; a positive number of days (D907) | 60 in a journal; 30 in a map that holds work (`open_statuses` set, or a `status` vocabulary in `field_values` with an open value, D346); none in a reference map (a reference page is not stale by age). The default is computed at read time, never written to `_map.md`; `map_list` shows the effective value (`stale_after`, `stale_after_defaulted`) |
| `harvest_after: <days>` | age after which a closed journal entry is a `harvest_candidate` (D322); a positive number of days (D907) | 45 |
| `open_markers: [...]` | words that mark an open question, in the KB's language | `TODO`, `TBD`, `FIXME` |

Ageing cannot be switched off (D907): `map_update` with `stale_after` or `harvest_after` set to `-1` removes the key (back to the default above), and `0` is refused ("staleness cannot be switched off", "harvesting cannot be switched off"). A `0` already in a `_map.md` is a removed key (`contract_legacy_key`, §Maps and Journals) and reads as the default. A map that should not age its pages declares no `open_statuses` and is a reference map.

- `stale_open`: open status and `timestamp` older than the effective `stale_after` (`map_update` resets an explicit value with `-1`; `kb_status.stale_count` is a different signal, past `review_after`), unless the concept declares a `review_after` today or later: that suspends the timer (D321); a `review_after` before today does not, it makes the wait overdue (and `stale_claim` fires: both judge the date by UTC day, so neither treats the review day itself as past). `review_after` is read by one parser everywhere (`stale_claim`, `stale_open`, `wait_undated`, `work_list`, `kb_status.stale_count`): exactly `YYYY-MM-DD`, or a full RFC 3339 timestamp, which counts as its UTC day; any other value is not a date. `waiting_on` is a free-text field naming who or what blocks the work, with no vocabulary; the doctor sets both on a finding only the operator can resolve.
- `wait_undated`: a `waiting_on` with a `review_after` that is absent, empty or not a date (`YYYY-MM-DD` or RFC 3339), so the wait suspends nothing and never comes back. A `review_after` in the past is `stale_claim`'s; a page in a closed phase or retired is exempt. Checked on write; no mechanical fix (the date is a choice): set `review_after` or drop `waiting_on` (D1069).
- `status_semantics` (D321): `status` in the `active` family on a concept of a journal whose `open_statuses` does not list it, which is checked on write too; never raised in a map with `open_field`, where `status` is the lifecycle (D347). The review kind `status_reclassify` proposes the replacement.
- `closed_with_open_items`: a status of the `done` or `resolved` family with unchecked `- [ ]` items outside code and outside a section whose H2 matches the map's `procedure_headings` (default `procedure`, `steps`, `how to`: a procedure's checklist is a reusable template, D313).
- `template_section_missing` (D352): required sections of the page's template (optional ones subtracted, an alias counts as the section) the page lacks, compared folding case and accents; headings inside fenced code are ignored. Evaluated on every template-bound page of a map that declares templates (below); closed pages are exempt. No fix: an empty heading is a hollow promise.
- `open_marker` (none on a page marked `origin: external`, D1195): marker occurrences outside code, outside heading lines, outside table rows of a concept in an open phase (D313), and outside struck-through `~~text~~` (closed or cancelled, D307), whole words, case- and accent-folded; `kb_status.open_markers` totals them as `{concepts, markers}`.
- `facet_sprawl` (an observation, D947, on `_map.md`, directory-level): `tags` with at least 30 distinct values, half or more used once. The evidence, when a proposal exists, counts the variants that fold onto another value, so it matches the proposal. It carries a closed-vocabulary `proposal` (D1197), deterministic and with no edit distance: tags sharing a normalisation key (case and accents folded, `-`, `_` and spaces removed, one trailing `s` dropped when the stem keeps 3+ letters and the word does not end in `ss`) form a cluster; a cluster used 2+ times in all (`facetSprawlVocabMinUses`) becomes one value, named by its most used spelling (ties: shorter, then lexical), its other spellings are the `mapping`; a lone tag used once is in `drop`. `key` is `field_values.tags`, the lists are sorted. The doctor declares it with `map_update` (`field_values` for the values, `value_synonyms` for the mapping variants that folding does not already cover; both keys replace every existing key of their kind), and `kb_repair invalid_field_value` converges the pages (`list_value`); from then on **a new tag needs a `map_update` first**. When the contract already declares `tags` values (map-wide or for a type) there is no `proposal` (the vocabulary is the operator's), and neither when no cluster reaches the threshold: the message then lists the ten most used tags.

### Templates are page schemas (D352)

A page names the template it follows in the frontmatter field `shape` (a template slug; `shape` is a page field, never a tool parameter, unlike the `template` argument of `concept_new`). A map declares which shapes it accepts, and a template is a **closed schema**. Nothing below is evaluated, and no template is read, for a map that sets neither `templates` nor `default_template`. A map that declares either binds **every page** to one of its templates (D371, D907): there is no key that opts a page or the map out, and every bound page must carry its template's required sections.

| Map key | Meaning |
|---|---|
| `templates: [slug, ...]` | the shapes the map accepts (templates are a KB-wide library: several maps may share one, one map may hold several for one `type`) |
| `default_template: <slug>` | the one a page of the template's `type` follows when it names none; must be in `templates` (else `contract_malformed`) |

Declaring `templates` or `default_template` is what makes a map strict (the removed keys are listed in §Maps and Journals). `map_create` and `map_update` accept a slug whose `templates/<slug>.md` does not exist yet and say so in `warnings` (#2278); until it is written the map's pages report `template_missing`.

A page's template resolves in this order: its `shape` when it names an existing template; else the map's `default_template` when the page's `type` is that template's type; else `templates/<lowercased type>.md`; else none. An unresolvable `shape` falls back to the last two for the section checks, so a typo does not hide missing sections.

A template declares its schema with flat dotted keys in its own frontmatter (a nested block stays opaque to the parser); `artifact_write` refuses an unknown `x-template.*` key, a wrong value kind, a placeholder in metadata, an optional section or alias canonical that is not an H2, and an alias that is another section's name or listed twice. `concept_new` strips every one before rendering and stamps `shape`; `template_list` returns them.

A template variable can also take a list of strings from `concept_new` (D715): write `key: {{name}}` or a list item `- {{name}}` / `[a, {{name}}]` as the whole value; the caller's value decides the kind, a list anywhere else is refused. `{{timestamp}}` is the one variable with a default, today's date (`YYYY-MM-DD`, UTC), used when the caller passes none (D830).

A template's sections are its H2 headings outside fenced code or, when it has none, the H2 headings of its first fenced block: guidance prose followed by a fenced `markdown` skeleton is a supported shape (a fence with no H2 heading is not a skeleton). A section name is the heading as written, inline code included (`## Run `make gate` first`): the code mask only decides whether a line is a heading, in a template and in a page alike. `concept_new` reads the template through the same scan: for a skeleton it renders the fence's content as the page body and drops the prose around it (D830), so the page carries the sections as real headings; any other template renders its whole body. The variables of a template are those of its frontmatter and of the body it renders.

| Key | Meaning |
|---|---|
| `x-template.description` | one line |
| `x-template.required_fields` / `optional_fields` | fields the page must carry (non-empty) / may carry |
| `x-template.field_values.<field>` | allowed values; must be a subset of the map's `field_values.<field>` (else `contract_malformed` on the map) |
| `x-template.optional_sections` | H2 names a page may omit; the template's H2 headings, in order, are its sections, required = all minus these |
| `x-template.section_aliases.<Canonical H2>` | accepted alternative names |
| `x-template.open_sections` | `true`: H2 headings the template does not name are allowed (default `false`) |

On a map that declares `templates` or a `default_template`, all evaluated on the write path: `template_missing` (no `shape`, nothing resolves; fix `set_value shape` when exactly one template of the map has the page's type, or the `default_template` when the page has no type), `template_unknown` (`shape` not a slug, not a string, or no such file), `template_not_allowed` (the resolved template is not in `templates`), `template_type_mismatch` (a bound page's `type` differs from its template's: `shape` is the specific choice, `type` follows it; fix `set_value type`), `template_field_missing`, `template_field_value` (fix `set_value` when one allowed value matches after folding), `template_extra_section` (an H2 that is no section, optional section or alias; merge its text into a section or move it, never delete it; the message also names the ways out on the template side: demote the heading to `###`, or widen the template with `x-template.optional_sections` or `x-template.open_sections: true`), `template_section_alias` (fix `rename_heading` to the canonical name, none when the page has both), `template_section_order` (fix `reorder_sections`), and `template_section_missing` (above). Closed pages are exempt from `template_section_missing`, `template_field_missing` and `template_extra_section`; the binding checks still run. A map's own `index.md` is exempt from templates. A map with no `templates` is not a finding (D947): `kb_review`'s `template_proposal` proposes the ones its pages already follow.

`reorder_sections` moves whole H2 blocks into template order, keeps extra sections after the last template section in their relative order, keeps the text before the first H2 first, never treats a heading inside fenced code as a section, and normalises the blank lines between blocks; `rename_heading` rewrites one heading line. Neither writes section text. `template_missing`, `template_type_mismatch`, `template_field_value`, `template_section_order` and `template_section_alias` are among the safe repairs the heartbeat applies (`lint.AutoRepairOrder`), in that order (a reorder lists the headings as written, so it runs before the rename).

**Induction.** `kb_review` kind `template_proposal` (ranked after `duplicate_candidate`) is one item per connected set of maps and slugs (D720, #1196): the slugs a map would declare and the maps a slug spans are grouped, so every map is in exactly one item and every slug (one template file) in exactly one, and the item lists them in `templates` (`{slug, type, template, pages}`, sorted by slug; `template_slug` and `template` are filled only when it proposes exactly one). Each template is built from every page that would bind to it across the maps that would declare it: a type with at least three pages in a map with no `templates`, or with most of them unbound; the floor of three is for inducing a template, so a type whose `templates/<slug>.md` already exists is proposed from any number of pages when at least 60 % of them pass lint's template checks against it (the item then carries no `template` text). Sections are the H2 headings (folded, whitespace collapsed) present in at least 60 % of those pages, ordered by median position, optional from 50 % and at least two pages; spellings of one folded heading become aliases. When at least 60 % of the pages carry an H2 outside the induced sections (and their aliases), the text also sets `x-template.open_sections: true` and the evidence says how many pages do, so the template does not fail the pages it was induced from; a template with no section is always open (its body is `# {{title}}` only, so every heading would be an extra). A proposal whose impact covers more than half of a map's pages is re-induced in open form (the evidence says so) and not offered when it still fails more than half. Fields are required from 90 % of pages only when they are standard (`timestamp`, `provenance`, `status` or a field a map contract of the item names: required, `field_values`, `open_field`); a frequent non-standard field is declared nowhere and listed in the evidence as a hint. Optional fields are induced from 50 % and at least two. Values are the map's own list when it constrains the field (the whole list, not the part the pages use: `parked` stays in a template whose pages only use `open` and `closed`), or are proposed when there are at most eight, one repeats and every map gives the same list; a field of identifiers (every value a URL, or one value per page) is never a vocabulary. The ready `template` text of a slug is empty when `templates/<slug>.md` exists; the `map_update` arguments (`templates`, `default_template` = the map's biggest slug) are one entry per map in `map_updates` when the item spans several. The item also carries `impact`: declaring templates makes a map strict (D371), so every page of the map, whatever its type, must bind and follow one; the preview runs lint's template checks on all of them under the contract the `map_update` would produce and counts the findings they gain over those they already have (`template_missing` for the pages of another type, for one), per map with `by_check` and at most five `examples`, and the evidence says it; `unbound_types` counts, per page type, the pages that gain `template_missing`, and the evidence says why (`default_template` binds only pages of its own type). A page of its template's type binds through `default_template` as soon as the map declares it, any other type through `templates/<type>.md`; `kb_repair template_missing` only sets `shape` on a page that still resolves to nothing. The server never writes it (D14): the doctor does, with `artifact_write`. Nothing dismisses the item (D907): it closes when the map declares the templates.

### The `archived` status (D322)

`archived` is a server-reserved status, after `done`: the entry is finished **and** its durable facts have been carried into the live pages it links. It is retired like `deprecated` and `superseded` (`map_misfit` and `link_suggest` skip it), except that a live page linking it is not a `link_to_retired` finding: the harvest's dated link back is provenance (#1193). It is closed, never open, and in no synonym family: it is a lifecycle stage, not a value a KB chooses among synonyms. An archived concept stays readable and linkable but leaves the active surface: default `search` (with an archived fallback, `docs/control-plane.md`), `read_cost`, the `atlas_overview` structure graph and the `map_oversize` count. The other graph tools still show it; `deprecated` and `superseded` concepts still count in `read_cost`. The bundled `cartographer-kb-doctor` skill does the harvest: facts into live pages with a dated link back, `status: archived` with a header line, one `reference` digest per quarter. Nothing is deleted or moved. The status is allowed on any concept, not only in a journal: it is the harvest outcome for journal entries and also what `concept_archive` (D344) writes into the archive map, so no check flags it elsewhere. A retired page that stays in a live map gets no `index_incomplete` or `orphan` finding (D826). Where a retired concept went, when and why is not in the page: `concept_archive` and `supersede` log it (`concept_archive: <src> -> <dst> (<status>[, <reason>])`, `supersede: <src> → <dst>`) and `kb.Retirements` reads the root `log.md` back (the reason is one line: `concept_archive` collapses line breaks, and the parser also reads an older multi-line title), which is how `GET /api/ui/v1/kbs/{kb}/retired` (D820), and the Activity timeline's retired rows on it (D1146), tell the story of a page archived before it existed.

`digest_missing` (D1069, whole-graph, category `maps`, inactive when no map is a journal): an archived entry of a journal is covered when a concept of type `digest` in the same journal links it. One finding per (journal, calendar quarter of the entry's `timestamp`; entries without a parseable one form an `undated` group), on the group's first entry in id order, naming the count and the conventional `<journal>/archive-<year>-q<n>`. No mechanical fix: the digest has content (outcome and lessons per entry).

### Review keys (D298)

`kb_review` (`docs/control-plane.md`) builds the doctor's work list from the graph, the lint findings and the search index. These contract keys, also settable through `map_update`, tell it where the KB keeps what the server must not guess:

| Key | Meaning | Default |
|---|---|---|
| `promote_to: <map>` | the map a journal's reusable procedures belong in: a concept with 5+ consecutive numbered items, or an H2 matching `procedure_headings`, and no link into it is a `promotion_candidate` | none: no promotion candidates |
| `procedure_headings: [...]` | H2 prefixes that mark a procedure, in the KB's language, matched case- and accent-folded; the unchecked items under them are neither `work_list` items nor `closed_with_open_items` | `procedure`, `steps`, `how to` |
| `glossary: true` | this map is where the KB defines its terms: a term used in any of its concepts is never a `glossary_gap` | off: only `glossary.yaml` defines terms |
| `work_map: <map>` | the existing map where this map's work belongs (D302): a concept here with unchecked items or an open-phase status and no link into it is `scattered_work`; a name that is no map is `contract_malformed` | none: work may live anywhere |

**Built-in, not configurable (D345).** `duplicate_candidate` skips period series, sibling variants told apart by a qualifier (`lint.QualifierSiblings`), a satellite whose added title words are its own id segment (`qualifiedSatellite`) and the entries of a `kind: journal` map (their titles share words by construction) and the pages of `shape: ingest-unit` (D2339), `zombie_work` reads only origin/dependency sections, whose headings are a fixed English and Italian list (no contract key: the `map_update` catalogue budget, D285). A KB in another language writes its origin section under one of those headings, or retargets the link; a duplicate pair is closed by linking each page to the other (D854), except a satellite pair, which links never close, which keeps later pairings of either page visible.

**Work items (D302).** A work item is a concept in an open phase for its map (`open_statuses`, else the defaults; never `active`, D321; the `draft` family only where `open_statuses` lists it, since it marks a page still being written), of any type, or an unchecked `- [ ]` item outside code in any concept, whatever its status, except under an H2 that matches the map's `procedure_headings`: a procedure's checklist is a reusable template, as for `closed_with_open_items` (D313). With `open_field` the state is that field's value, falling back to `status` for a concept without it; `archived` still closes, and any other non-open value is closed (D347); `work_list` entries then carry `state`. A concept is also work by what it is, whatever its status (D948), and then carries a `reason` in `work_list`: `contradiction` (an open `Contradiction`: no `resolution_status`, or `open`), `gap` (an open `Contradiction` of kind `missing_context` or `open_question`, D273) or `review` (a page whose `review_after` has passed, unless it is open by its status already or finished: a done or resolved status, `archived`, `deprecated` or `superseded`, which have nothing left to check); it has `open_phase: true`, counts in `open_concepts` and `by_reason`, and not in `by_status`. `work_list` returns them read-only; staleness is `stale_open`'s threshold, extended to a concept whose unchecked items are that old. Nothing moves an item between states: the guidance (preamble and default `instructions.md`) tells the agent to set `in-progress` when it starts executing, and the server infers no transition from prose or patches (D302).

**Nothing dismisses a review item (D907).** There is no `lint_ignore`, no state kept outside the KB: `kb_review` lists what the pages are, and an item goes when the page state it asks for is written, in the same commit that explains why. `zombie_work`: close the page or retarget the link to the retired concept. `duplicate_candidate`: merge the pair, or link each page to the other (D854). `harvest_candidate`: harvest the entry, then archive it (D322). `lesson_unpromoted` (D1078): a live page of a non-journal map links the archived entry (not a digest, not another journal entry, not a retired page), or the entry carries the header `> Archived YYYY-MM-DD: no durable lessons.`. `index_unclassified` (D1078): the entries leave the `## New pages` section of the map's curated index (moved under another heading, or the section removed). `lint_judgement`: fix the page until the check no longer reports it. `repeated_fact`: keep the fact in one concept and link to it. `read_hotspot`: split the page. `glossary_gap`: define the term in `glossary.yaml` or in a `glossary: true` map; a multi-word canonical or alias in `glossary.yaml` defines each of its words too (a forbidden form does not). `map_naming`: give the maps' titles one shape, or a poor title a better one. `status_reclassify`: set the status the item proposes. `scattered_work`: create the concept in the `work_map` and link the page to it. `promotion_candidate`: create the procedure in `promote_to` and link it. `template_proposal`: declare the templates in the map. `observation` (D947): the page state the generated table in §Observations names for its `check`: split the page, link the group in, move the page, declare the vocabulary.

A finding whose remedy is mechanical carries `fix: {kind, field, to?}`; the kinds of each check are in §Check catalogue (`FixKinds`), and the rest carry none. `lint.CheckConcept` computes the concept-level checks of one concept without walking the KB (every concept-level check the registry marks `OnWrite`); `Run` calls the same function (`conceptFindings`), and the write tools return its result.

`machine_path` has no allow-list a map can extend (D907); a KB lists the path prefixes of the remote hosts it documents in `remote_path_prefixes` of its `settings.yaml` (§The KB's own settings), and a path under one is not flagged: a client-local path (`/Users/…`, `/home/…`, `~/…`, `C:\Users\…`) outside a URL is a finding (only when it starts at a path boundary: `inventories/home/x` or `a/Users/b` is a relative path, not a home path), apart from the fixed tool paths above, and the page is fixed by writing `{{repo:<key>}}` or `{{path:<name>}}` (declared in `paths.yaml`, §The path placeholder registry) or `$HOME` where the path is the reader's own. The finding names every path it found and has no auto-fix: which placeholder a path stands for is the author's call.

The two "too big" numbers are related, and both are constants (§Cost thresholds): the `concept_oversize` observation fires at **half** the size (30,000 bytes) at which `concept_read` degrades to an outline (60,000), so the observation appears in `kb_review` before reads change shape (it is never raised at write time), and the
message names both bounds. For a satellite the message does not advise `concept_expand` — the write
path caps depth at three segments, so that remedy is structurally unavailable — and names splitting
into sibling satellites instead.

### Artifact checks (D316)

Lint also covers what a KB ships beside its concepts. The KB-level ones run
only in a whole-KB lint, and their findings name the artifact file (`skills/<name>/SKILL.md`,
`agents/<name>.md`, `instructions.md`), never a concept.

- `artifact_unprefixed` (D1865): a skill or agent whose name does not start with the
  KB's `artifact_prefix` plus a hyphen (`acme` requires `acme-review-mr`; the bare `acme` lacks it).
  Reported only when the KB sets the key; an unset key checks nothing. The message gives the new name
  and both edits (the directory or file, and `name:`). There is no fix kind: a rename also moves the
  artifact's usage history and every `requires` or prose reference to it, so it is a person's. A write
  that introduces an unprefixed skill or agent into a KB that set the key is refused; a KB that sets
  the key over existing artifacts gets findings, not refusals. Hooks, MCP descriptors and instructions
  are not checked.
- `artifact_unused` (D1043): a skill or agent never invoked since it was added, or last used more
  than `usage_stale_days` ago, by the clients' usage reports (`.cartographer/usage.json`, below).
  The fix is a person's (delete it, or fix its description so a client selects it), so there is no
  fix kind and a write is never refused for it. A KB with no usage reports yields nothing; "never"
  needs the artifact's first commit to be older than the threshold (no history, no finding); a
  catalogue load is not a use. Whole-KB lint only, and the lint cache stamp includes `usage.json`
  and the UTC date.
- `skill_invalid`: `skill.Validate` would refuse the skill (unreadable frontmatter, name
  rules, name ≠ directory, no description), or a `skills/<dir>` has no `SKILL.md`.
- `skill_warning`: `skill.Validate`'s warnings (description over 1024 characters, body over
  500 lines).
- `legacy_skill_name` (fix `move_skill`, D958): `skills/<dir>` carries the name a bundled skill had
  before the `cartographer-` prefix (`kb-create`, `kb-conflict-resolve`, `kb-doctor`, `kb-import`,
  `kb-ingest`). The copy and the bundled skill would reach one agent twice under two names, so the
  repair moves the directory to the new name and sets its `name`, keeping the body. When the new
  name exists too, the message says both copies stay: merging two diverged skills is a person's job.
  A folder that holds a hidden entry (a nested `.git` above all; a `.DS_Store` is junk and goes with
  it) is skipped with the entry named, like any artifact path (`control-plane.md` §KB-root artifacts).
- `legacy_tool_name` (fix `strip_tool_prefix`): a pre-D288 prefixed tool name
  (`<kb>__search`, e.g. kb_a__search) in a skill, agent or `instructions.md` (Markdown, text, scripts and config
  files; stylesheets are skipped, a BEM class has the same shape). A client's own MCP tool name,
  `mcp__<server>__<tool>` (Claude Code, Codex), is never flagged: it is current, not a prefix. The message names the mounted KB
  the prefix most likely meant, so the agent adds `kb: "<name>"`; the fix only strips the prefix.
- `skill_broken_ref`: a `tools/`, `scripts/` or `skills/` path in a skill's code (fenced
  block or inline code — prose is not scanned) that exists neither under the KB root nor in the
  skill's directory. The MCP methods `tools/list` and `tools/call` are protocol, not paths.
- `skill_git_command`: a skill's code runs `git add|commit|push|pull|merge|rebase|reset|checkout|stash`;
  the KB is written only through MCP tools. `git clone`, `status`, `log` are reads. A step that
  targets another repository names it, `git -C <repo> pull`, which is not matched: that is how the
  finding closes, since nothing accepts it (D907).
- `missing_instructions` (KB-level, no path): more than 10 concepts and no `instructions.md`.
- `junk_file`: a junk file git tracks, or would add at the next commit (`git ls-files
  --cached --others --exclude-standard`), outside an expanded concept's assets. Fix `untrack`
  (`kb_repair`): `git rm --cached` of the tracked match in one commit, the working-tree file left alone;
  not an unattended repair. `junk_asset` covers the assets (§Assets).
- `symlinked_path` (D1025, unscoped runs only): a symlink anywhere under `data/` or `services/`, found by walking the disk. Concept paths never follow a link: `concept_read`, `concept_write`, `concept_delete` and the locate step of move/expand refuse a symlink on the path (a map directory, the file, an expanded `index.md`, a dangling link included) with `invalid_path`, and the graph walk does not list a symlinked `.md`, so the concept is simply absent. Remove the link with `git rm`. No write can create one, so the check is not avoidable at write.
- `secret_ref_broken` (per concept, avoidable at write, no fix): a `secret_refs` entry whose `secrets/…` file is not in the KB or, when the file is a sops document (key names stay in clear), whose pointer names no key of it, or an entry that can never resolve: a malformed one (no `=` or `#`, an empty name, file or pointer, an empty entry, or a scalar instead of a list; the message shows `NAME=secrets/file.sops.yaml#/json-pointer`), a file that is not a canonical `secrets/<name>` path (a `..` segment, an absolute path) or a pointer that does not start with `/` (a `hook:` reference is not judged). Nothing is decrypted. The message names the reference, the KB-relative file and the pointer, never a server path; the fix is to correct the reference or create the value with `secret_set`.
- `sops_format_mismatch` (also per concept): a `sops decrypt` (or `-d`)
  piped to `jq` or `python3 … json.load` without `--output-type json` in code — sops prints YAML by
  default. `sops_missing_file` (same scope): with a `secrets/` directory in the KB, a
  `sops decrypt secrets/…` naming a file that does not exist. Nothing is decrypted or read.
- `cross_kb_path`: an artifact hard-codes a sibling KB's root (or
  `~/cartographer-data/<name>`). The server injects the siblings' roots when it mounts more than
  one KB (`kb.KB.SiblingRoots`); a single-KB server has none and pays nothing.
- `skill_missing_perimeter`: `instructions.md` declares `perimeter` and a skill's
  description does not contain it (case-insensitive substring, so `ops` matches `DevOps`).
- `legacy_path` (per concept, fix `replace_prefix`): a concept body contains
  a prefix declared in `instructions.md` `legacy_paths`. One finding per prefix found; the repair
  rewrites the occurrences that start a path, all prefixes in one pass, longest first. Code
  (fenced blocks and code spans) and URLs are never touched, nor a word that merely contains the
  prefix (`mywiki/`); a prefix without a trailing `/` must end a path segment (`/srv/app` is not
  `/srv/application`). The finding and the repair use the same matcher, so a repaired page is clean.

The Atlas Artifacts panel shows these findings beside each artifact (`docs/deployment.md`).

## Artifact usage (`.cartographer/usage.json`, D326)

`<root>/.cartographer/usage.json` holds the usage clients reported for the KB's skills and
agents: one row per (artifact, provider) with `last_used` and `count`. Like the rest of
`.cartographer/` it is **local state, never committed** (excluded through `.git/info/exclude`)
and not replicated between servers: "is this skill used?" is a question about one operator's
machines. Losing it loses nothing durable; the next `sync` of each client rebuilds it. On a data
dir that does not survive a restart, `kb_status.usage` reports `no_data` with `no_report_since`
(the server's start) until then (D333, `docs/deployment.md` §State and volumes). It feeds
the `usage` section of `kb_status` and the Atlas Artifacts panel's "Last used"
column, and lint reads it for `artifact_unused` (§Artifact checks, D1043). Written only by `POST /api/component/v1/usage` (or its 0.28 alias `/api/usage`) (`docs/control-plane.md` §Usage reports).

## The path placeholder registry (`paths.yaml`)

A KB may declare, in `paths.yaml` at its root (beside `instructions.md`), the
`{{path:<key>}}`/`{{repo:<key>}}` keys its concepts and artifacts cite (D263):

```yaml
paths:
  claude-home: {description: Claude Code's per-user directory, default: ~/.claude}
repos:
  kb-tools: {description: the tooling repository, remote: gitlab.example.com/team/kb-tools, default: ~/src/kb-tools}
```

A key is any non-empty text without `{`, `}`, a backtick or `|`, and without a control character or whitespace other than a space (the grammar `cartographer paths set` shares; the parser reads any key without braces, D2489) (`claude-home`, `shared_drive`, a repo's `host/owner/name`); `description` is required; `default` is optional and must be
`~`/`$HOME`-anchored (an absolute or relative path, or a `..` segment, is refused); `remote` is
optional on repo keys only, a clone URL or `host/owner/name`, stored normalized; `bind` is optional
on repo keys only, a boolean: a repository a KB declares is bound to that KB for every provider in
workspace scope (only with a `remote:`, which the clone's origin must match: the file is unsigned), and `bind: false` keeps the placeholder without binding it (D1019, `sync.md`
§Workspace scope), for a repository the KB only cites. It is written with
git or `artifact_write` (validated strictly: any malformed entry refuses the write, naming it) and
read tolerantly (a malformed entry is left out). It is not a concept and is never materialized on a
client: `sync_pull` serves it as data, and the client uses it to resolve keys
(`docs/sync.md` §The KB's placeholder registry).

`lint` checks the registry as follows; every check below but `missing_registry` and `hook_invalid` applies only when the file exists:

- `unknown_placeholder` (per concept): the concept cites a key not declared
  under the matching kind. One finding per concept, naming every undeclared key; the keys come from
  the graph cache's placeholder facet.
- `missing_registry` (KB level, D314): placeholders are cited but `paths.yaml` does not exist. One finding on `paths.yaml` with the count; creating the file closes it. A `paths.yaml` that exists but is unreadable gives `contract_malformed`, not this.
- `unused_placeholder` (on `paths.yaml`, whole-KB lint only): a declared key no concept and no
  artifact (`skills/`, `agents/`, `hooks/`, `mcp/`, `instructions.md`) cites.
- `requires_invalid` and `degraded_name_collision` (artifact checks, whole-KB lint only, D1656): `requires_invalid` reports a `requires` declaration that `artifact_write` would refuse, with the very call the write gate makes (`provisioning.ValidateRequires`): in a skill's `SKILL.md`, an agent's frontmatter or a hook's `hook.json` (the hook still registers, only the declaration is ignored), and a `requires` key in `instructions.md` or an `mcp/*.json` descriptor, where it has no meaning. A reference to an artifact that exists nowhere is not a finding. `degraded_name_collision` reports `agents/X.md` next to `skills/X/`, on the agent path: on a client without subagents the real skill wins and the agent is not degraded.
- `hook_invalid` (on `hooks/<name>/hook.json`, whole-KB lint only): a hook whose `hook.json` `artifact_write` would now refuse (invalid JSON, missing `event`/`command`, a command outside the hook's directory) or warn about (an event outside the declared vocabulary, which never fires if misspelled), so hooks written before that validation surface. Independent of `paths.yaml`: it applies to every KB with a `hooks/` directory ([D284](decisions/D284-hook-json-is-validated-against-one-declared-event-vocabulary.md)).
- `mcp_invalid` (on `mcp/<name>.json`, whole-KB lint only): a descriptor `artifact_write` would now refuse (no or unsupported `type`, a missing url, a literal secret, invalid JSON), so a descriptor written before that validation or edited by git surfaces. `sync_pull` leaves it out with an issue naming it and serves the rest of the KB (#2219). Independent of `paths.yaml`.
- `contract_malformed` (on `paths.yaml`): a malformed entry, or a file that is not a YAML
  mapping at all — in which case no key is reported undeclared.

`machine_path` also names the declared key whose `default` is a prefix of the flagged path, e.g.
`~/.claude/settings.json` → "use `{{path:claude-home}}/settings.json`". It stays one finding per
concept but names every other disallowed path in it ("and 2 more here: …"), without the prose
punctuation that follows a path, so fixing the first is not how the author learns of the next.

## The KB's own settings (`settings.yaml`)

How a KB behaves lives in the KB, not in the server that mounts it (D746): five people mounting the same KB get the same behaviour. `settings.yaml` at the KB root, beside
`paths.yaml`, is the **only** place a KB's policy is set (D906): the server's `kbs[]` keeps the keys of the machine
(`name`, `remote`) and the optional `branch` override. It carries seven keys (`depends_on`, the KBs this KB needs, is in `docs/kb-relations.md`; `contains`, the KBs it groups, takes the same items, is read from the default branch only and binds nothing; its `remote` is a `host/owner/name` or a clone URL with a host, so a `file://` remote cannot be a relation target), and the write gate, the safe repairs and the doctor's cadence are not among them (D907):

- `usage_stale_days`: days a skill or agent may go unused by every client before `kb_status.usage` counts it as stale
  (and `artifact_unused` flags it in Health, D1043). Default 42, minimum 7, and no value turns the signal off: a value under 7 is raised
  to 7 with a finding (`kb_status` `settings_findings`, a startup warning), and `0` or a negative
  number is read as the default (the realignment resets a `0` by dropping the key);
- `artifact_prefix` (D1865): the scope word every skill and agent of the KB must start
  with, followed by a hyphen. A slug of lowercase letters, digits and single hyphens, at most 32
  characters, without the trailing hyphen; anything else is a `settings_findings` entry and the key is
  ignored. Absent: nothing is checked and no output changes. It is enforced by the `artifact_unprefixed`
  lint check (§Artifact checks) and keeps a KB's `review-mr` from being selected in a session on
  another project or shadowed by a repository's agent of the same name;
- `remote_path_prefixes` (D2413): absolute path prefixes of the remote hosts the KB documents; `machine_path` skips a path under one, by segment (`/srv/app` covers `/srv/app/x`, not `/srv/appX`); a home root or above (`/home/user`, `C:\Users\user`) or a bad item is reported and left out, and a client-local path under a declared prefix is not flagged;
- `descent`: `full` (default) or `projected`, what the KB lets the readers of its descendants receive of it, in `docs/kb-inheritance.md`; read from the default branch only, like `depends_on`;
- how changes land: `branch`, the branch Cartographer commits and pushes to, in place of the
  remote's default one (D335, D903). It is a decision of the team that owns the KB, the same
  for every server that mounts it, unless one server overrides it for itself with `kbs[].branch`
  (D1093), and then the KB's `branch` is not read by that server. It is read **only from the
  `settings.yaml` committed on the remote's default branch** (the working copy's file is parsed
  and shown, but changes nothing until it reaches the default branch), the first push creates the
  branch when the remote lacks it, and a name git would not accept is a finding. A `settings.yaml` on the default branch that does not parse and carries a top-level `branch` key (quoted or not) refuses writes until it is fixed there; one without the key is ignored by this reading. A git failure while reading the file refuses writes too, never counts as "no `branch`".

Two things are derived and have no key (D906). A KB **declares secrets** when at least one YAML
file directly under `secrets/` carries sops metadata (read, never decrypted): a mount of such a KB
without an age key reports `capabilities.secrets: missing key` and warns at startup, instead of a
silent `disabled`; `kb_status` adds a `hint` (D1191) naming the recipient the KB expects and whether a
key file in `credentials_dir` holds it; the key is resolved on every read, so a file added there loads
on the next call, with no restart. A KB's **MCP descriptors** (`mcp/<name>.json`) are always distributable: no list
names them; each client still approves a descriptor before installing it (`docs/sync.md` §MCP
servers).

Names, values and defaults are in `config.example.yaml`'s KB sections and in the file `kb create`
writes (`cartographer config --all` lists them). The keys bound to one machine (`remote`, `name`) stay in the server's `kbs[]`; naming one in
`settings.yaml` is a finding. `branch` has both homes: the KB's is the team's, and the server's `kbs[].branch` overrides it for that server alone (D1093). A key that is not a setting any more is a removed key (`kb.SettingsRetired` lists each with what to use instead: the server git profile and its forge keys, the `author_*` and `committer_*` identity keys, the machine secrets of the server's credentials directory, the always-on artifact-write and MCP-allowlist keys, `secrets`, `write_gate`, `auto_repair`, `repair_on_write` and the `doctor_*` keys). Each is ignored with a finding that names what to use, and
dropped when the server realigns the file; `git_profile: server`, which cannot be honoured, makes
the KB refuse to mount. The realignment is one commit by the server, through the normal write
path, so it is revertible (`docs/deployment.md` §Upgrades, schema migration, and repo growth); a KB created by
`kb create` starts with no key set.

**One home (D906).** The effective value is the KB's `settings.yaml` if it sets the key, else the
default. A key of the server's `kbs[]` that is a KB's setting (`usage_stale_days`, …) is a removed key there: it is ignored with a warning that names the KB file,
and dropped when the server realigns its file (`docs/deployment.md` §Upgrades, schema migration, and repo growth). The
origin of a value that comes from the file is `kb` in `cartographer config` and the Atlas settings
page. There is no local override: an operator who disagrees with a KB's policy changes the KB or
does not mount it. A KB without the file runs on the defaults, on every server; a discovered KB
reads it like a configured one.

The parser is tolerant, like `paths.yaml`'s: invalid YAML ignores the whole file (one finding);
an unknown key, a server-only key or an invalid value ignores that entry (one finding each,
`contract_malformed` on `settings.yaml`, and `kb_status` `settings_findings`).

The server re-reads the file when it changes: after a pull that moves HEAD and before a write
(`KB.RefreshSettings`). The per-KB policy is one immutable `kb.Policy` snapshot replaced whole (`KB.SetPolicy`) and read through `KB.Policy()`, so a refresh never races a reader and a tool call that takes one snapshot never mixes two policies (D775).

No MCP tool writes `settings.yaml` (`artifact_write` does not whitelist it): it changes the
behaviour of every mount, so it goes through git review like a Map contract. `kb create` writes
it commented out, rendered from the schema and already in the form the server's realignment would write, so the first `serve` makes no commit. The server itself rewrites an existing file only to realign
it (D903): at mount, when it holds a removed key, in one commit of the server's, and never when the file has
uncommitted edits.

## The glossary (`glossary.yaml`)

A KB may declare its terminology in `glossary.yaml` at its root ([D276](decisions/D276-a-kb-glossary-expands-search-and-flags-forbidden-terms.md)):

```yaml
terms:
  - canonical: Home Assistant
    aliases: [HA, hass]
    forbidden: [HomeAssistant]
```

`canonical` is required; `aliases` and `forbidden` are optional lists; no other key is accepted.
Every term is a non-empty string of at most 80 bytes. Terms are compared lowercased and
diacritic-folded (the folding `search` uses, D246): the same folded string may not belong to two
canonicals, nor be both an alias and forbidden. Like `paths.yaml` it is written with git or
`artifact_write` (strict: any malformed entry refuses the write, naming it), read tolerantly (a
malformed entry is left out, the earlier term keeping a contested string), and never materialized on
a client.

- **Search expansion.** A query containing a canonical or an alias as a whole-word phrase also runs
  with that phrase replaced by each other member of its group — forbidden terms never expand. At most
  8 queries run, the original first, and a variant is never re-expanded; hits are merged by id keeping
  the best score. The response names the variants in `expanded_to`, and a miss is recorded only when
  every variant came back empty. A KB without the file searches exactly as before.
- **Lint.** `forbidden_term` (per concept): the body uses a forbidden term as a whole word outside fenced and
  inline code (the masking the link graph uses, D150): a migration note quotes an old name in inline code. One finding per distinct term, naming the
  canonical. A malformed entry is `contract_malformed` (on `glossary.yaml`, whole-KB lint only).

## Extended concept types

`Service`, `Contradiction`, `Source` and `digest` are the types the server keys on (D853,
`internal/kb/keyedtype.go`): `Source` and `Contradiction` match exactly, `Service` (D158) and
`digest` (D322) in any case. `unknown_type` does not report them outside a strict map, with or
without a template, so the page `source_register` writes is never drift.
`validate()` enforces the normal frontmatter/layout rules and, in a strict Map (one with a non-empty `concept_types`, D907),
that the type is present in the Map's `concept_types` palette. It does not
validate a nested per-type grammar.

- A `Service` commonly carries flat fields such as `kind`, `base_url` and
  `secrets_source` or `secret_refs`; secrets may be owned by any concept, not
  only a Service. See [skills, services and secrets](skills-services-secrets.md).
- The contradiction tools use `resolution_status`, `contradiction_kind`,
  `involves` and `reason`.
- **Knowledge gaps (D273).** A `Contradiction` whose `contradiction_kind` is
  `missing_context` (the KB lacks information it should have) or `open_question`
  (a question raised and not yet answered) records something *unknown* rather
  than two claims that disagree. It has the same lifecycle (`resolution_status:
  open` → `resolved` or `wontfix`: the only vocabulary, #2187), but it never blocks
  `commit_gate` or `gate_check`, whatever its `involves`, and `involves` is
  optional (a question may concern a page that does not exist yet). `kb_status`
  counts open gaps apart from open contradictions (`open_gaps`).
  Close a Contradiction or a gap with `concept_patch` setting `resolution_status: resolved`
  (or `wontfix`) and a `resolution`, and `resolution_date`; the advanced `conflict_resolve`
  does the same but is not in `tools/list` (callable by name). `status` does not close it,
  and any `resolution_status` other than a missing, empty or `open` one counts as closed (a missing or empty one is open; the gate only warns). The lint check
  `contradiction_status` flags a value outside `open`, `resolved`, `wontfix` and a closing
  `status` (`done`, `resolved`…) beside an open one.
  The Surveyor's synthesis task (D1263) writes its hypotheses this way: `provenance`
  lists the concepts the hypothesis rests on, `involves` the ones it is about, and three
  optional keys that the server does not interpret mark it: `origin: synthesis`,
  `confidence: low | medium | high` and, set by whoever closes it, `resolution_outcome:
  confirmed | rejected` (`resolution` stays the prose). `work_list where origin=synthesis`
  lists them; a rejected one is never proposed again.
- **The source ledger (D278).** A `Source` records one primary source the KB has
  absorbed (document, transcript, ticket, thread, web page, dataset), so the KB
  can answer *already ingested?*, *what is pending?*, *where does this claim come
  from?* and *what depends on this source?*. It lives in a journal (`sources` by
  default, created with `map_create(name: "sources", kind: "journal")`;
  `source_register` never creates it). Into an existing journal the first
  `source_register` writes `templates/source.md` when absent and, when the map
  holds `Source` concepts only and each already follows the template, declares
  `templates: [source]` and `default_template: source` on it (D1072); an existing
  template, or a map that already declares templates, is never touched, and the
  response says so in `notes`. A registration goes through the write gate and, when the journal's index is curated, adds the entry in the same commit (#1297); lint does not ask a `Source` for outgoing links (`orphan`). Frontmatter: `title`, `source_kind` (free
  string), optional `locator` (a URL or a `{{path:<key>}}` placeholder, never a
  machine path), optional `sha256` (lowercase hex of the original bytes, computed
  by the agent), `timestamp` (the source's own date), `ingest_status`
  (`pending` \| `ingested` \| `skipped`) and `ingested_at`. The body is the
  agent's distillation (key facts, decisions, open questions); keeping the
  original is optional, as an asset of the expanded concept (D106, D270) — the
  server never fetches or copies anything. **Citation:** a concept cites a source
  by listing its ConceptID in `provenance`; an entry that is an existing Source ID
  is a source citation, anything else (URLs, free text) stays a plain note.
  **Dedup** (`source_register`): `sha256` decides when both sides have one,
  otherwise an exact `locator` match; a title match is not a duplicate. Marking a
  source ingested is a plain `concept_patch` of its frontmatter. `lint` reports an
  `ingested` Source nobody cites as `source_uncited`; **trust** is a convention of the bundled skills, not a server key: a Source carries a free `authority` field and the KB lists its levels, highest first, as `field_values.Source.authority` of the ledger journal, so lint checks the value and `map_list` shows the order; the server neither ranks nor propagates it (pages inherit it through `provenance` when an agent reads them);
  `concept_delete` of a cited Source needs `force: true`; `kb_status` counts
  sources by status (`sources`).
  **Shape and how to read it (D1201).** The optional `source_shape`
  (`document`, the default when absent, `collection`, `feed` or `system`: a live
  read-only system observed through snapshots) says what kind of space the
  `locator` points to and sits beside `source_kind`, which stays free text.
  `connector` and `recipe` are the **names** of a connector and a recipe in the
  Surveyor's configuration, never a path or a command. For a collection, feed or
  system the `locator` is the URL or `{{path:<key>}}` placeholder of the space,
  repository, feed or system. A `locator`, `connector` or `recipe` that is a URL
  with a password, or with a username under http(s) (a token as username; `ssh://git@host/...` is fine), or a secret-named query parameter
  (`token`, `password`, `api_key`...) is refused: credentials live in the connector's configuration or in sops, never in
  the ledger. Dedup is unchanged: such a source normally has no `sha256`, so it
  dedups by exact `locator`. An existing `templates/source.md` is not rewritten;
  the new fields are optional and a KB with the old template keeps working.
  **Feed fields (D1262).** A Source with `source_shape: feed` carries the state of
  its polling in its own frontmatter, written by the Surveyor only with `if_match`
  (the stale write is the lease between replicas): `feed_cursor` (opaque string
  owned by the recipe, at most 1024 bytes), `feed_checked_at` (RFC 3339),
  `feed_interval` (a Go duration; absent means the poll task's default),
  `feed_include` (a list of globs the recipe interprets), `feed_error`
  (`<code>: <detail>`, one line, removed on success) and `feed_retry_after` (RFC 3339: when a feed whose last poll
  failed for a reason that may pass is polled again, ahead of its interval; it counts only while it is later than
  `feed_checked_at`, and a success removes it). They are optional in the
  template; `source_register` has no parameter for them on purpose (a feed is
  registered once, the cursor is the Surveyor's). Clearing `feed_cursor` makes the
  next poll list everything again.
  **System Sources (D1372).** A Source with `source_shape: system` is one Source per
  system, its `locator` an opaque label (a group is not a Source). It carries the same
  feed fields, but the state is a file: the asset `system-state.jsonl` of the Source
  (a `{"version":1}` header, then one JSON line per group sorted by key: `key`, `title`,
  `revision`, `observed_at`, `snapshot`), and `feed_cursor` holds the sha256 of its bytes.
  The first state write expands the Source (same ID) and links the file from its body; the
  extension is outside the list indexed into search (D277). A file that does not match
  `feed_cursor` is untrusted and rebuilt, not repaired. The Surveyor diffs a listing against
  it and creates one `IngestUnit` per changed group with four optional fields:
  `observed_group` (the key), `observed_revision` (16 hex, for a removal the group's
  last revision), `observed_change` (`added` \| `modified` \| `removed`) and
  `observed_at` (RFC 3339); its body holds the brief, `## Change` (a line diff), `## Observed`
  (the snapshot) and for a removal `## Last observed`. A newer unit marks the group's
  still-`open` ones `skipped` with `superseded_by`. A vanished group is information: its
  owner page is marked "observed absent since <date>" and a gap is recorded, never a delete.
  `feed_error` adds `identity_not_read_only`, `check_failed`, `empty_listing`, `state_error` and
  `groups_failed` (state saved, some groups owed). Cursor and state are written only after
  the units exist, so a crash re-lists and creates only what is missing.
- **Ingest plan and units (D1201).** An ingest campaign is concepts, so it can be
  resumed, extended with new sources and executed by several agents at once.
  `IngestPlan` (one per campaign) has required `status`
  (`open` \| `in-progress` \| `done`) and optional `sources`, `maps`, `timestamp` (`sources` and `source` below are the types' own keys: lint never renames them to `provenance`);
  its body holds the Map layout, the subject-ownership table and the extraction
  rules. `IngestUnit` (one per unit of work) has required `source` (a Source
  ID), `targets` (concept IDs to patch or create), `extract` and `verify`
  (one-line strings), `executor` (`any` \| `large` \| `human`) and `status`
  (`draft` \| `open` \| `in-progress` \| `done` \| `skipped` \| `blocked`), and optional
  `plan`, `claimed_by`, `claimed_at` (RFC3339), `review_after` (`YYYY-MM-DD`, the
  lease), `waiting_on`, `timestamp`, `content_asset` (the name of an asset of the
  unit holding the Source's text, which the Surveyor's poll stages for an entry a
  recipe returned inline, #1262) and, for a system Source, `observed_group`,
  `observed_revision`, `observed_change`, `observed_at`; the bundled ingest-plan reviewer also writes `review_verdict` (`pass` \| `fail`), `reviewed_by` and `reviewed_at` (RFC3339), which no lint check rejects; its body is the self-contained brief and, for a unit the Surveyor's poll writes, carries a `Plan: [[<plan id>]]` link (`plan` in the frontmatter is not a graph edge, so without the link the write gate refuses the unit as an `orphan` once its map has other pages; and its creating write asks for `index_entry`, or a map with a curated index refuses it as `index_incomplete`; a refused unit's log line names the gate's checks, `unit_refused (write_gate: orphan)`). Both
  are keyed types (D853), so lint never calls them unknown. `ingest_setup` writes
  `templates/ingest-plan.md` and `templates/ingest-unit.md` when absent and
  declares nothing on any map. **Claim protocol**, which uses no tool of its own:
  1. *Queue:* `work_list(where: ["type=IngestUnit"], fields: [status, executor,
     review_after, claimed_by, source, plan])`. Claimable is `status: open`, or
     `status: in-progress` whose `review_after` is before today (UTC); the
     executor filters on `executor` (`any` plus its own class, never `human`).
     `draft`, `blocked`, `done` and `skipped` are not claimable. An `in-progress`
     unit is open by its status, so a passed lease is not a `review` entry: the
     claimer decides from the fields.
  2. *Claim:* read the unit's `content_hash` (`concept_list` with the
     `content_hash` field, or `concept_read`), then `concept_patch(id, if_match,
     frontmatter: {status: in-progress, claimed_by, claimed_at, review_after})`.
     Success is the claim. `stale_write` means someone wrote the unit first:
     re-read, re-evaluate, take the next unit, never retry with the new hash
     blindly.
  3. *Re-claim:* an `in-progress` unit whose lease passed is claimed like an
     `open` one; the hash is the guard, `claimed_by` / `claimed_at` are
     overwritten and git history keeps who had it.
  4. *Release:* `status: done` with `unset: [review_after]` (a closed unit with a
     past date is not work); an unfixable failure is `status: blocked` with
     `waiting_on` and `review_after`.
  5. *Lease:* per **day**: a claim on day D with `review_after: D` expires at
     00:00 UTC of D+1, and a shorter lease is not expressible (`claimed_at` is
     informative). A longer job renews with a `concept_patch` of `review_after`
     under its own `if_match`.

  `claimed_by` is self-declared and a claim is not authorization: executors are
  isolated by token scope, not by this field.

Concept references are path-based. There is no separate immutable UID layer,
so use `concept_move` with backlink rewriting when an ID changes.

## Multi-concept refactors

A refactor that touches several concepts at once (renaming a shared field,
realigning summaries and companion pages) has three server-side primitives,
chosen by scope: `concept_patch`'s own `edits` array batches several edits
against **one** concept in one commit (D76); `concept_move` batches renames
with backlink rewriting across the whole KB (D72); `concept_batch` batches
`write`/`patch`/`delete` operations across several **distinct** concepts as one
atomic logical operation — one commit, one summary `log.md` entry, and a
full rollback of every already-written file if any later step (including an
index update) fails (D125). Sequential `concept_write`/`concept_patch` calls
remain the right tool for independent, unrelated edits; `concept_batch`
exists so an interrupted multi-page refactor cannot leave a partially
realigned KB.
A `delete` in a batch (D1327) is the way to remove pages that link each other, or to remove a page and relink its
linkers in one commit: a link from a page the batch deletes does not block it, and a linker the batch writes or
patches is judged on its content after the batch; only a linker still linking it, outside that, refuses the batch. An expanded concept goes the same way, with all its satellites listed in the batch and no asset (#1359).

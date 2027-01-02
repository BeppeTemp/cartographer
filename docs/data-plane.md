# Data Plane — the Knowledge Base model

The data plane is the **source of truth**: UTF-8 `.md` files with YAML frontmatter, organized in a fixed hierarchy, versioned in git. The Go server holds no critical state: everything can be rebuilt from the files.

## Hierarchy

| Level | Name | What it is | OKF mapping |
|---|---|---|---|
| 1 | **Atlas** | A self-contained knowledge base; an instance hosts one or more | OKF bundle = git repository |
| 2 | **Map** / **Journal** | Map: a thematic domain with mixed `concept_types` (e.g. `smart-home`, `infra`). Journal: a chronological, append-oriented log (e.g. `incidents`, `notes`) | Top-level subdirectory, described by `_map.md` (`kind: map\|journal`) |
| 3 | **Concept** | A single knowledge page | `.md` file with frontmatter |

There is no intermediate categorization level (D77): category navigation is the job of curated `index.md` files, `search`, and the graph — not the filesystem. A growing concept becomes an **expanded concept** — a *state*, not a level: `concept_expand` turns `map/name.md` into `map/name/index.md` **without changing the ConceptID** (ID resolution tries `<id>.md` and then `<id>/index.md`, so no backlink breaks), and from there the concept can grow with `map/name/child` satellites and assets. Expansion is the prerequisite for owning assets. Expansion is also allowed in journals (e.g. a heavy incident with attachments). `concept_collapse` is its inverse (D160): `map/name/index.md` becomes `map/name.md` under the same ConceptID, so no inbound link changes. It refuses while the directory still holds satellites, assets or anything else besides `index.md` (a hidden file) — none would have a home after the collapse — and names them. `concept_merge` folds a satellite into its own parent, rebasing the merged body's relative links and redirecting every inbound link, including those from sibling satellites; both are `advanced`, i.e. callable by name but not advertised in `tools/list`.

Depth is **enforced on the write path** (D72 WP4): a ConceptID under `data/` has at most 3 segments (`map/concept/child`, where the third segment only exists inside an expanded concept); deeper writes are rejected. Reads are unaffected (legacy KBs remain readable). If a write implicitly creates a new expansion directory (e.g. `concept_move` into a nested path), the server also generates the `index.md` stub (`type: Index`, title from the name, listing the page that created the directory so neither is an orphan, D907) — so `index_get`'s progressive disclosure never breaks; `kb_repair` writes the stub of a legacy folder under its own name (`expanded_missing_index` → `write_index_stub`, only on an explicit call). A write below a flat page is refused: with `map/name.md` on disk, `map/name/child` is written only once the parent is expanded: a page that exists, by `concept_expand`; a parent the same `concept_batch` creates, by an `expand` operation in that batch, after its write (D100013). `concept_move` refuses such a target before moving anything, unless the same call moves the parent away. `expanded_ambiguous` therefore only comes from an edit outside the server or from an older server, and `kb_repair` finishes the expansion when `index.md` is the generated stub (`lint.md`). Lint defends the semantics of the hierarchy (D77 WP4): `expanded_missing_index` (a directory with no `index.md`), `expanded_ambiguous` (both `<id>.md` and `<id>/index.md` exist: writes are blocked until one form is removed), `expanded_as_category` (many children not linked from the concept's index: the directory is being used as a taxonomy) and `legacy_archive_descriptor` (a pre-D77 `_archive.md` descriptor). The size of a map or of a concept is an observation, not a lint check (`lint.md` §Observations, D947): `map_oversize` (a map with more top-level concepts than its threshold, D313: a thematic split is preferable to a subfolder; satellites of an expanded concept and every journal entry are not counted, a journal never fires) and `concept_oversize` (D78: a concept beyond the byte threshold, a candidate for `concept_expand` into a dossier) reach only `kb_review`.

Every KB (Atlas) is split into two planes: the **conceptual root** (`data/`), which holds maps, journals, and concepts; and the support folders (`skills/`, `services/`, `agents/`, `hooks/`, `mcp/`, `templates/`, `secrets/`), which sit directly under the KB root. KBs are **isolated**: no cross-links between different KBs.

## What makes a folder a KB

`data/index.md` is necessary, not sufficient. A mounted tree is **foreign** (a code repository that happens to
carry a KB-shaped `data/`) when it came from discovery under `data` or from a `kbs[]` remote clone, its root holds
a code manifest by exact file name (`go.mod`, `package.json`, `Cargo.toml`, `pyproject.toml`, `setup.py`,
`pom.xml`, `build.gradle`, `build.gradle.kts`, `composer.json`, `Gemfile`, `mix.exs`, `Package.swift`,
`CMakeLists.txt`, `deno.json`) and holds neither `instructions.md` nor `settings.yaml` (the two files only a KB
owns). A foreign tree is **scaffold-only** when `data/` holds no concept page (a `.md` that is not
`index.md`/`log.md`/`_map.md`/`_archive.md`, or the `index.md` of an expanded concept).

| foreign | scaffold-only | outcome |
|---|---|---|
| no | any | mounted, no flag |
| yes | yes | not mounted, reason `foreign_tree`, unless `kbs[].allow_foreign` |
| yes | no | mounted; `kb_status` carries `foreign_tree` |

The check is an accident guard, not a security boundary: a manifest outside the table is a false negative (D2774). A `--kb`/`CARTOGRAPHER_KB` folder is never judged. A Makefile, Dockerfile or CI config is not a manifest: a KB
repository legitimately has them. The check is read-only and runs before the KB is opened. `kb list` shows the same
judgement (`foreign_tree`, `scaffold_only`, a `FOREIGN` column) without opening anything.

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

`templates/` is outside `WalkConcepts`: templates have no ConceptID and are never indexed, linted or added to the graph. A template is a KB-only artifact, not a provisioning kind: it is maintained through `artifact_*`, discovered with `template_list`, and used once by `concept_new`; it never affects a provisioning manifest or its revision. A server plugin can supply templates with a map contract as a preset (`preset_list`), which the writer applies through the same tools. A template is also a closed page schema that a map's pages bind to (`lint.md` §Templates are page schemas).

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

`instructions.md` is read on demand through `kb_guide` by default (the managed block is brief, D1182; a rule that must always reach the agent goes behind `block: full`, §Where a rule that must always reach the agent goes below, and the `instructions_binding_on_demand` observation of `kb_review` tells the author of a long short-form file); a KB that puts `<!-- cartographer: block: full -->` on its leading lines keeps it folded into the client instructions with its frontmatter discarded (D61). It also reaches a connection that has no managed block: the server sends it, behind its scope sentence, in `initialize` to any caller with access to the KB (D1097; a symlinked file is not read). Both paths read at most 64 KiB of it: past that the text is cut at a line boundary and ends with a marker saying how many bytes were left out, and `artifact_write` refuses a larger body (D1110; a push can still bring one in). Two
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
closed by fixing the artifact it names (`lint.md` §No check can be switched off).

`paths.yaml` is likewise KB-only data, not a concept and not a provisioning artifact: the KB's
declared placeholder vocabulary, maintained through `artifact_*` or git and served to clients by
`sync_pull` (§The path placeholder registry below). `glossary.yaml` is KB-only data too, read
only by `search` and `lint` on the server (§The glossary below).

### Where a rule that must always reach the agent goes

- The short form carries no rule text, only routing, maps and skill names. `kb_guide` returns the rest, and a model that does not call it never sees it.
- A rule that must hold in every session goes in the KB's `instructions.md` with `<!-- cartographer: block: full -->` on a leading line, kept short: the text is paid on every model call, and `status` warns when the block passes 16 KiB. `<!-- cartographer: rules: locked -->` also keeps the text in the block and adds the lineage guarantee (KBs that depend on this one cannot override its keyed directives).
- A keyed directive (`<!-- cartographer:directive:<key>:<value> -->`) is a collision marker, not a delivery: it travels only inside text that is already in the block, so in the short form it reaches nobody.
- What stays on demand is reference, procedures and history: put them in concepts, not in `instructions.md`.
- A connection with no managed block gets the file in `initialize` behind its scope sentence (D1097); this section is about provisioned clients.

`kb_review` lists `instructions_binding_on_demand` for a short-form `instructions.md` whose body is over 1024 bytes (size only, `docs/lint.md` §Observations); writing the marker closes it.

### Assets

An **asset** is a regular, non-Markdown file inside an expanded concept directory: a CSV inventory, script, screenshot, document, or other dossier evidence. `asset_read`, `asset_list`, `asset_write`, and `asset_delete` use raw-byte SHA-256 `if_match` tokens; text and base64 preserve both UTF-8 and binary content. Asset paths are relative to the expanded owner, cannot be hidden, escape it, or end in `.md`, and are capped at 10 MiB — the largest file still worth versioning in git (D270): `asset_write` refuses a larger one and `asset_read` will not return it. Files also reach an expanded concept through git, so the listing never fails on one it can describe: hidden files and directories (`.DS_Store`, `.gitkeep`) are not assets and are skipped, and a file above the cap is listed with `oversized: true` and can still be deleted.

**Searchable text (D277).** `search` indexes the text of an owner's assets into the owner's own document, so a value that lives only in an inventory CSV, a config or a script finds the owner; the file is then found with `asset_list` and `asset_read`. An asset is indexed only if all hold: its extension is one of `.txt .csv .tsv .json .yaml .yml .toml .ini .conf .cfg .sh .ps1 .py .go .sql .xml .log`; it is not `oversized`; it is valid UTF-8 without NUL bytes, of which the first 256 KiB count (the rest is ignored). Binary formats (PDF, DOCX, images) are not extracted — that needs a dependency; write their content into the concept instead. The indexed text is the assets in path order, each as `<path>\n<text>`, so a path is searchable too. Changes are detected by stat signature (path, size, mtime), not by content, so an asset edited in place on disk is picked up by the next `search`.

An asset is **not** a concept: it has no frontmatter or ConceptID, is never emitted by `WalkConcepts`, validated as OKF, or made a graph node. Its text is searchable through its owner (D277, below); the asset itself is never a search hit. A dossier document can link to it with a relative Markdown file link; an image asset embedded that way (`![alt](diagram.svg)`) is shown in the Atlas (D2506). Lint reports a junk asset (`__pycache__/…`, `*.pyc`, see `data/.gitignore` above) as `junk_asset` (delete it with `asset_delete`) and never as `orphan_asset`, an uncited asset as `orphan_asset`, one above the cap as `oversized_asset`, and an owner whose assets cannot be listed (a symlink or special file inside it) as `unlistable_assets` rather than aborting the run. Moving an expanded concept moves its assets with it; inbound links from outside that directory to an asset are not rewritten. Deleting one requires explicit `force: true` when assets remain.

**Byte signatures.** For a fixed list of extensions the leading bytes of an asset must match the extension (`kb.CheckAssetSignature`; the last extension of the name, case-insensitive; an extension not in the list takes any bytes):

| Extension | Accepted |
|---|---|
| `.png` | `\x89PNG\r\n\x1a\n` at 0 |
| `.jpg`, `.jpeg` | `FF D8 FF` at 0 |
| `.gif` | `GIF87a` or `GIF89a` at 0 |
| `.webp` | `RIFF` at 0 and `WEBP` at 8 |
| `.avif` | `ftyp` at 4 with the major brand `avif` or `avis` at 8 |
| `.pdf` | `%PDF-` within the first 1024 bytes |
| `.zip` | `PK\x03\x04` at 0, or `PK\x05\x06` (an empty archive) |
| `.docx`, `.xlsx`, `.pptx` | the zip signatures, or the OLE2 signature `0xD0CF11E0A1B11AE1` at 0 (a password-protected Office file) |

A mismatch is an `*AssetSignatureError` (`errors.Is(err, kb.ErrAssetSignature)`, never `okf.ErrInvalidPath`) that names the extension and what the bytes are: `empty`, `png`, `jpeg`, `gif`, `webp`, `avif`, `pdf`, `zip`, `encrypted office document`, `svg`, `xml`, `text` or `binary data`, and never a byte of the content. This is a mislabel check on the leading bytes, not a content scan: a polyglot (a PNG followed by a ZIP tail) passes, `%PDF-` is accepted anywhere in the first 1024 bytes as PDF readers do, a file is judged by the rule of its own extension (an `.svg` that quotes `%PDF-` in a `<title>` is still an SVG), the kind a refusal names is read from the first 1024 bytes on every path (so a longer XML document named `.png` is `text` for `asset_write`, `concept_transfer` and lint alike), nothing is decompressed. `kb.CheckAssetAt` reads at most 1024 bytes of a file and skips a symlink, a non-regular file and one above the cap.

`.svg` joins the table and is judged by shape, on the whole file (at most the cap): a UTF-16 content (BOM) is converted and a UTF-8 BOM skipped, then exactly one root element named `svg` (any namespace) with nothing after it but whitespace, comments and processing instructions. An XML declaration, a DOCTYPE with an internal subset and entities, an entity the decoder does not know and any declared charset (read as Latin-1 for structure) are fine; a second element, text, an HTML page, an empty file or a decoding error is a mismatch, named `xml`, `text`, `empty` or `binary data`. Script inside an SVG is not judged; serving is unchanged (D2078). A refused file is not stored: there is no quarantine state or folder. The check runs in `WriteAsset` (so `asset_write`) and in the preflight of `concept_transfer`, which copies assets verbatim and refuses the whole transfer; `concept_batch` and the artifact tools write no assets. Existing files that git brought are not touched; lint reports one whose bytes do not match as `asset_signature` (on top of `orphan_asset` when uncited), reading at most its first 1024 bytes (the whole file for an `.svg`, at most the cap) and skipping a symlink or a file above the cap.

## Maps and Journals

Every map/journal declares its kind and the palette of allowed concepts in the `_map.md` descriptor:

```yaml
---
type: Map
title: Smart Home
description: Devices and automations at home   # optional, one line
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

`description` says what the map is for: optional, written by `map_create` and `map_update` (`""` removes it), one line of at most 140 characters. It is not a contract key: it checks nothing, a missing one is no finding and changing it loosens no rule.

The contract has one shape, keyed by type: `required_fields.<Type>` and `field_values.<Type>.<field>`, where `<Type>` is a concept type or `*` for every type. `map_list` returns `required_fields` and `field_values` for each map in that shape, so a client can check a value before writing (D343); the contract stays a lint check, not a write gate. `map_create` and `map_update` take `required_fields` (`{"*": [..], "Runbook": [..]}`) and `field_values` (`{"*": {"status": [..]}, "Incident": {"outcome": [..]}}`) as objects keyed the same way; an object replaces every `required_fields.*` / `field_values.*` key of the map and `{}` removes them. A type must be non-empty and have no `.`.

A **map** groups by theme, with mixed types (an Entity and a Topic from the same domain coexist: the type is a frontmatter attribute, not a position). A **journal** groups by chronology (dated concepts `YYYY-MM-DD-slug`, append-oriented). A map is **strict** (only `type`s in the palette) exactly when `concept_types` is non-empty, and flexible otherwise; the mode is derived and `map_list` reports it as `ontology_mode` (D907), so there is no `emergent` or `off` mode and nothing to set. `required_fields.*` is a map-wide lint contract; `required_fields.<Type>` adds fields for an exact, case-sensitive type. `field_values.*.<field>` restricts a frontmatter field to a list of exact strings (trimmed) on every concept; `field_values.<Type>.<field>` does the same for one type and **replaces** the `*` list for that field (the server does not merge them). A list-valued field is valid only if every element is allowed, an absent field is not checked (presence is `required_fields`' job) and an empty allowed list is a malformed key. `forbidden_fields` lists fields no concept may carry (D275). The server ships no default contract or domain vocabulary, but it owns the vocabulary of the fields it or the Surveyor writes (Source `ingest_status`, `source_shape`; IngestUnit `status`, `executor`, `observed_change`; IngestPlan `status`; `kb.ServerOwnedValues`, #2226, #2245): a `field_values` entry for them never refuses a documented value, and `missing_value_contract` never proposes one. A map with no descriptor has no contract, but a descriptor that exists and cannot be read (broken frontmatter) refuses every write that its contract would judge (`concept_write`, `concept_batch`, `concept_move`, `concept_transfer`), with a message naming `<map>/_map.md`, instead of switching the contract off in silence.

A `map_update` that **loosens** a rule (D907) — drops a required or forbidden field, a field's allowed values, the type list or the templates, or widens one — needs the write's `reason`, and `log.md` records it as `loosened: … (reason: …)`; a rule is changed because the pages should differ, not to make a finding go away. A change that only adds or tightens a rule needs none.

**Removed keys (D907).** A `_map.md` that still carries one of `lint_ignore`, `require_template`, `template_sections`, `require_index_entry`, `machine_path_allow_prefixes`, `repeated_fact_min`, `hotspot_in_degree`, `hotspot_bytes`, `oversize_bytes`, `oversize_concepts`, `title_max_length` or `ontology_mode`, the flat `required_fields: [..]` list, a flat `field_values.<field>`, or `stale_after: 0` / `harvest_after: 0`, is reported as `contract_legacy_key` on the `_map.md`; `map_list` shows them as `legacy_keys`. They take no part in the contract (a flat `required_fields` or `field_values.<field>` is still read as its `*` entry until it is moved). `kb_repair` (fix `rewrite_contract`, `kb.RealignContract`) drops the removed keys, moves the flat `required_fields` into `required_fields.*` and each flat `field_values.<field>` into `field_values.*.<field>`, and leaves every other key, the comments and the body as they are. `contract_legacy_key` is `AutoRepairSafe`, so the server's daily unattended repair realigns a KB in one commit after the upgrade; a second run finds nothing to do. Why each is gone: `lint.md` §No check can be switched off.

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

`origin: external` (trimmed, case-insensitive; any other value means nothing) marks a page whose text is a verbatim external document, not the KB's own writing: `open_marker`, `machine_path` and `title_quality` skip it, on `lint` and on the write path alike; `potential_secret` does not (a real credential inside a verbatim document is still one, D1202). `personal_data` does not skip them either, and it is not avoidable at write by itself: the KB's `personal_data` setting decides whether it refuses a write (docs/lint.md §Write gate and the KB's personal-data policy). Every structural check (links, index, frontmatter contract, templates, `title_h1_mismatch`…) still applies (D1195).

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

A name that an ignore rule of git matches (the KB's `.gitignore`, or the git ignore file of the server's user) cannot be used: the write is refused as `ignored_path` (`control-plane.md` §Read/write boundary).

**Links between concepts** (a markdown link may carry a title after its destination, `[x](a.md "T")`; the title is not part of the destination and a rewrite keeps it; both syntaxes are seen by the graph, lint, and `concept_move`'s backlink-rewrite, D72 WP0): wiki-links `[[id]]` / `[[id#section]]` with **root-relative** IDs (path from the KB root without `.md`, e.g. `[[smart-home/otbr]]`); markdown links `[text](rel/path.md)` **relative to the file** containing them; the label may hold one level of square brackets (`[Issue [RFC] x](x.md)`), and the graph, `index_incomplete` and lint all parse it with the same pattern (D720). The alias form `[[id|text]]` **is** supported (D150) and is what keeps a readable label on the one form that is base-independent; the label is preserved verbatim by `concept_move`. **Fenced code blocks and inline code spans are not scanned** (D150): a Mermaid subroutine node (`N1[["a label"]]`), a POSIX character class (`grep -E "x[[:alpha:]]"`) or a documented example link inside a fence is not a link. `concept_move` does not rewrite one either (D248): it rewrites exactly what the graph extracts. A fence closes only on a run of its own character at least as long as the opener's, in the heading readers (`concept_read` outline and `section`, `SectionHashes`, `sections_fts`) as in link masking and lint (`okf.FenceKinds`, one rule, D2654): a three-backtick line inside a four-backtick block is content, and a `#` line after it is no heading (a page whose long opener a shorter fence closed under the older rule has its headings and section hashes shift once, so a cached section `if_match` fails as `stale_write`). A markdown href that starts with a URI scheme (`tel:`, `sms:`, `data:`, `mailto:`, `kb:`, `https:`) is never a concept link: an id cannot hold a colon. Indented four-space blocks are deliberately still scanned, being indistinguishable from a list continuation. An **extensionless** href that resolves to an existing asset of the citing concept (a `Dockerfile`, a `Makefile`, a `LICENSE`) is treated as an asset citation rather than a ConceptID shorthand, so such an asset can be cited and stops being reported `orphan_asset`. A wiki-link target that starts with `kb:` (`[[kb:kb-b/ops/x]]`) names a concept of another KB, not of this one: the graph extracts it into `CrossLinks`, apart from the in-KB adjacency (`docs/cross-kb-links.md`), while lint, `concept_move` and `concept_transfer` leave it byte-identical; a markdown `kb:` href is plain text, and only the start of the target counts, `[[ops/kb:x]]` is unchanged. An old mount name in such a link (an alias) resolves to the KB's current name, and, when the page's KB declares a relation of that name, only to that relation's remote (`docs/cross-kb-links.md`). A move or archive of a page follows its cross links in the KBs the caller can write and leaves them as `broken_cross_kb_link` in the others; the rewrite never writes the self-named form `[[kb:<own name>/<id>]]`.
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
- **Lists and scalars** (D2653): an indented run under an empty key that is not only `- item` lines (a comment between items, an item that is a map) is kept whole as a `Block`, never cut at the first other line. Text after a flow list's `]` that is not a comment makes the value a plain scalar (`title: [WIP] Fix sync`). A quoted scalar spanning lines is joined as YAML folds it (a break is a space, a blank line a newline) and written on one line. A scalar read in quotes (`"1.0"`, `'true'`, `"00123"`) is written double-quoted again while its value is unchanged. `---` directly followed by `---` is an empty frontmatter block.
- A leading UTF-8 byte order mark is ignored (it disappears on the next write).
- A scalar with Unicode whitespace at either edge (non-breaking space, `\v`, `\f`, U+2000…) is written quoted, so it reads back unchanged.

The write tools (`concept_write`, `concept_batch`, `concept_patch` `frontmatter`) hold to the flat subset (D1313): a value that is a map, or a list holding a map or a list, is refused with `invalid_frontmatter` naming the key (flatten the keys or put the structure in the body); scalars and lists of scalars are unchanged. The serializer never renders an unknown type with `%v`. A JSON number in those frontmatter maps is written with the text it was sent with (`9007199254740993`, `1.10`, `1e21`), not through a float.

### Serialization guarantees

A write never leaves frontmatter that its own parser cannot read back (D309):

- A scalar is quoted whenever it holds a byte the flow-list parser treats as a delimiter or a quote —
  `'` included, so `dall'operatore` is written `"dall'operatore"`. A `\"` inside a quoted flow element
  does not close it.
- A scalar is quoted whenever an unquoted write of it would read back as another value: a YAML syntax
  indicator it starts with (`|`, `>`, `*`, `&`, `%`, `@`, a backquote, `!`, `?`), the words `=` and
  `<<`, a control character (U+0085, U+2028, U+2029 and a byte order mark included), or anything a YAML
  1.1 or 1.2 reader takes for null, a boolean or a number — `3`, `1.10`, `0x1f`, `1_000`, `.inf`,
  `.nan`, `yes`, `~` included. So `code: "0123"` and `mark: "*x*"` keep their string type, and a list
  item follows the same rule per item (D-new-frontmatter-same-string). A date (`2024-01-15`) is not a
  number or a boolean to a YAML reader and stays unquoted.
- A field the page wrote as an unquoted number or boolean (`priority: 3`, `flag: true`) stays unquoted
  for that key, also when a write changes its value; a field the page wrote in quotes (`version:
  "1.0"`) stays quoted while its value is unchanged, and a changed value follows the rules above
  (D2653, D-new-frontmatter-same-string). `concept_write` and the write of a batch over an existing
  page take that form from the page, key by key, so a page read and written back whole keeps its lines.
- A JSON number or boolean a write sends, a list item included, is written unquoted, a number with the
  text it was sent with. The numbers and booleans the server sets itself (`stale_after`,
  `harvest_after`, `glossary`, a template's open-sections key) are set as such, so their lines do not
  change.
- None of this touches the content hash: the hash renders the frontmatter through its own older
  quoting, kept apart from the writer's, so a page's hash does not change when a write adds quotes.
  No page is rewritten for the quoting rules: a line changes when its page is next written
  (D-new-frontmatter-same-string).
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
pages' own relative links** — and **both curated indexes** (D907: every curated index must list its map's concepts, so every one is maintained; a `generated` index is the server's, `lint.md` §Generated indexes), removing the source entry and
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

The lint reference — the checks of a KB, how they are generated and what each one asks of a page — moved to [lint.md](lint.md): Generated indexes (D301), Cost thresholds (D301), No check can be switched off (D907), Active checks (D371), Check catalogue (D354), Observations (D947), Conformance checks (D289), Value vocabularies (D296), Invalid pages are lint checks (D356), Decay checks (D297), Templates are page schemas (D352), The `archived` status (D322), Review keys (D298) and Artifact checks (D316).

## Artifact usage (`.cartographer/usage.json`, D326)

`<root>/.cartographer/usage.json` holds the usage clients reported for the KB's skills and
agents: one row per (artifact, provider) with `last_used` and `count`. Like the rest of
`.cartographer/` it is **local state, never committed** (excluded through `.git/info/exclude`)
and not replicated between servers: "is this skill used?" is a question about one operator's
machines. Losing it loses nothing durable; the next `sync` of each client rebuilds it. On a data
dir that does not survive a restart, `kb_status.usage` reports `no_data` with `no_report_since`
(the server's start) until then (D333, `docs/deployment.md` §State and volumes). It feeds
the `usage` section of `kb_status` and the Atlas Artifacts panel's "Last used"
column, and lint reads it for `artifact_unused` (`lint.md` §Artifact checks, D1043). Written only by `POST /api/component/v1/usage` (or its 0.28 alias `/api/usage`) (`docs/control-plane.md` §Usage reports).

## Pending import sessions (`.cartographer/import/`)

`<root>/.cartographer/import/` holds the sessions of staged imports: operations parked in chunks, outside the tracked tree, until one call applies them. Like the rest of `.cartographer/` it is local state, **never committed** and not replicated, and it is private: the directories are 0700 and the files 0600 (a chunk holds what a page can hold). The store (`internal/mcpserver/importstore.go`) keeps one session per KB: `import/open` is created exclusively and names the session and its expiry, so a second `begin`, from this process or another one on the same clone, is refused without naming the opener. A session is `import/<session>/session.json` (the principal, `opened_at`, `expires_at`, on the server's clock) and one `chunk-<n>.json` per `add`, created at the next free number whole or not at all; the staged index and the counters are derived from the chunks, no file of them exists. A session lives one hour from `begin` and is bounded (operations, bytes, chunks); a chunk past a bound is refused whole.

Two guards keep it safe. `begin` asks git whether `.cartographer/import/` is ignored and refuses when it is not (a linked worktree, whose `.git` is a file, has no `info/exclude` entry: the next write's external-changes commit would take the chunks in); a KB that is not a git repository skips the check. The directory and its parent are never followed through a link. An expired session is removed at mount, before every write handler, on every session call and by a timer armed at `begin`, so staged content does not outlive its hour on an idle server.

## The path placeholder registry (`paths.yaml`)

A KB may declare, in `paths.yaml` at its root (beside `instructions.md`), the
`{{path:<key>}}`/`{{repo:<key>}}` keys its concepts and artifacts cite (D263):

```yaml
paths:
  claude-home: {description: Claude Code's per-user directory, default: ~/.claude}
repos:
  kb-tools: {description: the tooling repository, remote: gitlab.example.com/team/kb-tools, default: ~/src/kb-tools}
```

A key is any non-empty text without `{`, `}`, a backtick or `|`, and without a control character or whitespace other than a space (the grammar `cartographer paths set` shares; the parser reads any key without braces, D2489) (`claude-home`, `shared_drive`, a repo's `host/owner/name`); `description` is required; neither `description` nor `default` holds a control character or a line break (tab included); `default` is optional and must be
`~`/`$HOME`-anchored (an absolute or relative path, or a `..` segment, is refused); `remote` is
optional on repo keys only, a clone URL or `host/owner/name`, stored normalized; `bind` is optional
on repo keys only, a boolean: a repository a KB declares is bound to that KB for every provider in
workspace scope (only with a `remote:`, which the clone's origin must match: the file is unsigned), and `bind: false` keeps the placeholder without binding it (D1019, `sync.md`
§Workspace scope), for a repository the KB only cites. It is written with
git or `artifact_write` (validated strictly: any malformed entry refuses the write, naming it) and
read tolerantly (a malformed entry is left out). A `default` with a control character is such an entry. A `description` with one, as a file already on disk may have (a `|` block of several lines), keeps its entry: it is served on one line, each run of control characters and spaces turned into one space, and it is reported (`artifact_write` refuses the file until it is fixed). It is not a concept and is never materialized on a
client: `sync_pull` serves it as data, and the client uses it to resolve keys
(`docs/sync.md` §The KB's placeholder registry).

`lint` checks the registry as follows; every check below but `missing_registry` and `hook_invalid` applies only when the file exists:

- `unknown_placeholder` (per concept): the concept cites a key not declared
  under the matching kind. One finding per concept, naming every undeclared key; the keys come from
  the graph cache's placeholder facet.
- `missing_registry` (KB level, D314): placeholders are cited but `paths.yaml` does not exist. One finding on `paths.yaml` with the count; creating the file closes it. A `paths.yaml` that exists but is unreadable gives `contract_malformed`, not this.
- `unused_placeholder` (on `paths.yaml`, whole-KB lint only): a declared key no concept and no
  artifact (`skills/`, `agents/`, `hooks/`, `mcp/`, `instructions.md`) cites.
- `requires_invalid` and `degraded_name_collision` (artifact checks, whole-KB lint only, D1656): `requires_invalid` reports a `requires` declaration that `artifact_write` would refuse, with the very call the write gate makes (`provisioning.ValidateRequires`): in a skill's `SKILL.md`, an agent's frontmatter or a hook's `hook.json` (the hook still registers, only the declaration is ignored), and a `requires` key in `instructions.md` or an `mcp/*.json` descriptor, where it has no meaning. A skill's invalid `run_env` (the call of the write gate, `ValidateFrontmatterRunEnv`: duplicate or bad name, malformed reference, a literal that looks like a secret, a name that loads code, over the cap) is reported by the same check as `skill "<name>": invalid run_env`, naming the variable and never its value. A reference to an artifact that exists nowhere is not a finding. It also refuses a bad `env:` variable name, an unknown `os:` value and a second `os:` entry, and a bad `bin:` name; none of the three forms is ever a `requires_unresolved` or `requires_undeclared` observation. `degraded_name_collision` reports `agents/X.md` next to `skills/X/`, on the agent path: on a client without subagents the real skill wins and the agent is not degraded.
- `hook_invalid` (on `hooks/<name>/hook.json`, whole-KB lint only): a hook whose `hook.json` `artifact_write` would now refuse (invalid JSON, missing `event`/`command`, a command outside the hook's directory) or warn about (an event outside the declared vocabulary, which never fires if misspelled), so hooks written before that validation surface. Independent of `paths.yaml`: it applies to every KB with a `hooks/` directory ([D284](decisions/D284-hook-json-is-validated-against-one-declared-event-vocabulary.md)).
- `mcp_invalid` (on `mcp/<name>.json`, whole-KB lint only): a descriptor `artifact_write` would now refuse (no or unsupported `type`, a missing url, a literal secret, invalid JSON), so a descriptor written before that validation or edited by git surfaces. `sync_pull` leaves it out with an issue naming it and serves the rest of the KB (#2219). Independent of `paths.yaml`.
- `contract_malformed` (on `paths.yaml`): a malformed entry, or a file that is not a YAML
  mapping at all — in which case no key is reported undeclared. An entry whose only fault is a
  control character in its `description` is reported and stays, on one line: its key is declared.

`machine_path` also names the declared key whose `default` is a prefix of the flagged path, e.g.
`~/.claude/settings.json` → "use `{{path:claude-home}}/settings.json`". It stays one finding per
concept but names every other disallowed path in it ("and 2 more here: …"), without the prose
punctuation that follows a path, so fixing the first is not how the author learns of the next.

## The KB's own settings (`settings.yaml`)

How a KB behaves lives in the KB, not in the server that mounts it (D746): five people mounting the same KB get the same behaviour. `settings.yaml` at the KB root, beside
`paths.yaml`, is the **only** place a KB's policy is set (D906): the server's `kbs[]` keeps the keys of the machine
(`name`, `remote`) and the optional `branch` override. It carries these keys (`depends_on`, the KBs this KB needs, is in `docs/kb-relations.md`; `contains`, the KBs it groups, takes the same items, is read from the default branch only and binds nothing; its `remote` is a `host/owner/name` or a clone URL with a host, so a `file://` remote cannot be a relation target), and the write gate, the safe repairs and the doctor's cadence are not among them (D907):

- `usage_stale_days`: days a skill or agent may go unused by every client before `kb_status.usage` counts it as stale
  (and `artifact_unused` flags it in Health, D1043). Default 42, minimum 7, and no value turns the signal off: a value under 7 is raised
  to 7 with a finding (`kb_status` `settings_findings`, a startup warning), and `0` or a negative
  number is read as the default (the realignment resets a `0` by dropping the key);
- `artifact_prefix` (D1865): the scope word every skill and agent of the KB must start
  with, followed by a hyphen. A slug of lowercase letters, digits and single hyphens, at most 32
  characters, without the trailing hyphen; anything else is a `settings_findings` entry and the key is
  ignored. Absent: nothing is checked and no output changes. It is enforced by the `artifact_unprefixed`
  lint check (`lint.md` §Artifact checks) and keeps a KB's `review-mr` from being selected in a session on
  another project or shadowed by a repository's agent of the same name;
- `remote_path_prefixes` (D2413): absolute path prefixes of the remote hosts the KB documents; `machine_path` skips a path under one, by segment (`/srv/app` covers `/srv/app/x`, not `/srv/appX`); a home root or above (`/home/user`, `C:\Users\user`) or a bad item is reported and left out, and a client-local path under a declared prefix is not flagged;
- `personal_data`: `warn` (default), `block` or `off`, what the KB does about an email address, an IBAN or an Italian fiscal code in a page: `warn` reports the `personal_data` finding and lets the write pass, `block` makes the write gate refuse a write that introduces one, `off` evaluates nothing (`docs/lint.md` §Write gate and the KB's personal-data policy); read from the working copy, so it takes effect at once, and another value is reported and left out;
- `language`: `en` (default when absent), `it`, `es`, `fr`, `de` or `pt`, the language the KB is written in; lowercase, a single value, no region tag. Any other value is a finding that names the six and is left out, and the KB runs on `en`. Read from the working copy, and `kb_status` reports the effective code. It chooses the stopword list of the any-term pass of `search`: that pass drops the function words of this language and of English (`control-plane.md` §Search index);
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
path, so it is revertible (`docs/deployment.md` §Upgrades, schema migration, and repo growth); the commit is made
for a removed key or a reset value, and a file that would only change the schema's comments is left as
it is; a KB created by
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

The server re-reads the file when it changes: after any pull that moves HEAD (a sync, the retry of
a refused push, the merge that ends a conflict) and before a write (`KB.RefreshSettings`). The per-KB policy is one immutable `kb.Policy` snapshot replaced whole (`KB.SetPolicy`) and read through `KB.Policy()`, so a refresh never races a reader and a tool call that takes one snapshot never mixes two policies (D775).

No MCP tool writes `settings.yaml` (`artifact_write` does not whitelist it): it changes the
behaviour of every mount, so it goes through git review like a Map contract. `kb create` writes
it commented out, rendered from the schema and already in the form the server's realignment would write, so the first `serve` makes no commit. The server itself rewrites an existing file only to drop or correct a setting
(D903): at mount, when it holds a removed key or a value to reset, in one commit of the server's, and never when the file has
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
  `confidence: low | medium | high` and, set by whoever checks it, `resolution_outcome:
  confirmed | rejected | partial | unverifiable` (`resolution` stays the prose). The server
  reads none of these values. `confirmed`, `rejected` and `partial` close the item
  (`resolution_status: resolved`). `partial` also needs a new open gap for what is left,
  because a closed id is never proposed again: write it with `concept_write` (or `concept_new`
  when the KB has a template for gaps), with a new id, a gap
  `contradiction_kind` (`open_question` or `missing_context`; without one it is a contradiction,
  which blocks `commit_gate`), `resolution_status: open`, `involves` the pages still in question,
  and no `origin`, because it is no longer the Surveyor's hypothesis. `unverifiable` leaves the gap open:
  `resolution_status: open`, `status: blocked`, `waiting_on` and a `review_after` date. It is
  still listed by `work_list` and counted in `open_gaps`: the date does not hide it. A map
  whose contract lists `status` values has to allow `blocked`, or use its own blocked word.
  Closing it later also removes `status` (or sets a closed one), `waiting_on` and
  `review_after`: a blocked `status` keeps a resolved gap in `work_list`.
  `work_list where origin=synthesis` lists the open hypotheses; a closed id is never proposed
  again.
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
  machine path; one in a person's mailbox or personal drive is lost when they leave,
  so use a shared place: the doctor notes it, `lint.md` §Observations), optional `sha256` (lowercase hex of the original bytes, computed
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
  `observed_at` (RFC 3339; a feed's units carry all but `observed_change` too, and there
  `observed_revision` is the recipe's revision); its body holds the brief, `## Change` (a line diff), `## Observed`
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
  lease), `waiting_on`, `timestamp`, `observed_group`, `observed_revision` and `observed_at`
  (written on the units of a feed and of a system; on a feed `observed_group` is the entry's key and
  `observed_revision` the recipe's revision), `content_asset` (the name of an asset of the
  unit holding the Source's text, which the Surveyor's poll stages for an entry a
  recipe returned inline, #1262) and, for a system Source, `observed_change`; the bundled ingest-plan reviewer also writes `review_verdict` (`pass` \| `fail`), `reviewed_by` and `reviewed_at` (RFC3339), which no lint check rejects; its body is the self-contained brief and, for a unit the Surveyor's poll writes, carries a `Plan: [[<plan id>]]` link (`plan` in the frontmatter is not a graph edge, so without the link the write gate refuses the unit as an `orphan` once its map has other pages; and its creating write asks for `index_entry`, or a map with a curated index refuses it as `index_incomplete`; a refused unit's log line names the gate's checks, `unit_refused (write_gate: orphan)`). Both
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
index update) fails (D125). An import too large for one call stages its
operations through `import_session` and commits them as the same kind of
batch, once: one commit, one `log.md` entry (§Pending import sessions). Sequential `concept_write`/`concept_patch` calls
remain the right tool for independent, unrelated edits; `concept_batch`
exists so an interrupted multi-page refactor cannot leave a partially
realigned KB.
A `delete` in a batch (D1327) is the way to remove pages that link each other, or to remove a page and relink its
linkers in one commit: a link from a page the batch deletes does not block it, and a linker the batch writes or
patches is judged on its content after the batch; only a linker still linking it, outside that, refuses the batch. An expanded concept goes the same way, with all its satellites listed in the batch and no asset (#1359).
An `expand` operation (`WriteConceptBatch`, `BatchWriteOp.Expand`) lets a batch create a concept already expanded (`<id>/index.md`, no flat file at any point), together with children written below it in the same commit, or expand an existing flat concept; a failure after it puts the flat file back byte for byte and mode for mode.

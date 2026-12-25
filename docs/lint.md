# Lint: the checks of a KB

## Generated indexes (D301)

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

## Cost thresholds (D301)

`index: generated` is the one cost key a map sets: the server keeps the map's concept list (§Generated indexes); `curated` or `""` removes it. Every other threshold of the cost kinds is a constant (D907): no map overrides it, because a threshold a map could raise is a check a map could switch off.

| Check | Fires when | Constant |
|---|---|---|
| `repeated_fact` (review item, and the write-time finding of the written concept's map, D351) | a normalised line of at least 40 bytes is carried by at least 3 concepts (whole lines are compared, inline code included: lines that differ only in a code span are different facts, #1406); a line that is only a link or citation (no letter or digit once its links are removed, #1864; a line with wiki-links may also open with a label of one or two words, at most 30 letters and digits, before a colon, e.g. `Release: [[area/hub]]`, #2895), a line from a template, and a page's own status lines (its leading blockquote above the first H2 whatever the status, e.g. `> Archived YYYY-MM-DD: no durable lessons.` or `> Index page. ...`, #1194; on a page with a finished status (retired, in the done, resolved or deprecated family, or cancelled, rejected, merged and the like), also its first plain paragraph line above the first H2, #2072), and a list item that opens with an ISO date (a page's dated history line, #2565), are not facts; a concept of a map with `kind: journal` (D1406) or of `shape: ingest-unit` (D2339) does not count, neither as the written page nor as an owner | `repeatedFactMinBytes = 40`, `repeatedFactMinConcepts = 3` (`internal/lint/review_cost.go`) |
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

## No check can be switched off (D907)

Nothing in a KB switches a lint check off or hides a finding ([D907](decisions/D907-the-lint-cannot-be-escaped.md)). Every finding is closed by fixing the page or the map contract; a Health panel with no findings is what a finished `cartographer-kb-doctor` session leaves, and it means the pages are right, not that something was set aside. A false positive is a defect of the check: report it and the check is fixed for every KB, instead of one page silencing it. What was removed:

- `lint_ignore` in a concept's frontmatter (D159) and in a map's `_map.md` (D306), and `lint_accept` in `instructions.md` (D332, D907);
- the per-map thresholds and opt-outs: §Cost thresholds, §Decay checks, §Templates are page schemas, `data-plane.md` §Maps and Journals (**Removed keys**);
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

## Active checks (D371)

Every check runs by default, and no map or page can turn one off (D907). A check is **inactive** on a KB only when it has nothing to compare against: the template checks when no map declares `templates` or `default_template` (`template_section_missing` included), `unknown_type` without a type palette, `stale_open` when no map ages its open pages (a journal, or a map with `open_statuses` or `stale_after`), `missing_required_field` / `invalid_field_value` / `forbidden_field` when no map declares the matching key, `index_incomplete` when every map has `index: generated` (which replaces it by construction) and no map holds an expanded concept (the index of an expanded concept is always curated), `index_stale` without a generated index, `forbidden_term` without a forbidden term in `glossary.yaml`, `unknown_placeholder` / `unused_placeholder` without `paths.yaml`, `sops_missing_file` without `secrets/`, `legacy_path` without `legacy_paths` in `instructions.md`, and `source_uncited` without a `Source` concept. `lint.Inactive` computes this and `GET /api/ui/v1/kbs/<kb>/checks` reports it (`active: false` and a `reason`); an inactive check's zero in the Atlas Health coverage is greyed out, not counted clean. There is no opt-out to name: the check becomes active the moment the KB declares what it compares against. A check that would fire once per page on a map that never chose it is not made default: a map with no templates is not a finding at all, and `kb_review`'s `template_proposal` proposes the ones its pages already follow (D947).

## Check catalogue (D354)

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
| `personal_data` | concept | - | - | - | yes |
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
| `escaped_newlines` | concept | yes | `unescape_newlines` | - | yes |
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
| `kb_text_cross_ref` | graph | - | `link_text_ref` | - | - |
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
| `expanded_missing_index` | map | yes | `write_index_stub` | - | - |
| `expanded_ambiguous` | map | yes | `finish_expansion` | - | - |
| `expanded_as_category` | map | yes | - | - | - |
| `unlistable_assets` | map | yes | - | - | - |
| `oversized_asset` | map | yes | - | - | - |
| `asset_signature` | map | - | - | - | - |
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
| `kb_contains_unresolved` | kb | - | - | - | - |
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

**Text references** (`kb_text_cross_ref`): a hand-written `<name>:<id>` whose name is a mounted KB (or alias) other than this one and whose page exists there can be the link `[[kb:<name>/<id>]]`. The whole-KB lint reports it once per distinct token, with the fix `link_text_ref`; a missing page, an unmounted name, a reference in code, in a link or inside a longer token or URL is no finding. It is never evaluated by a write, never refused, never run by the unattended repairs, and shown only to a caller who reads the target KB whole (`docs/cross-kb-links.md`).

### Which checks a write could have avoided (D907)

Every other check is avoidable at write, and the write gate refuses a write that introduces one (D907). The registry field is `AvoidableAtWrite`; these are the checks it is false for, grouped by why no write can avoid them:

| Why | Checks | Reason |
|---|---|---|
| Policy, not hygiene | `personal_data` | an email address, an IBAN or an Italian fiscal code in a page: a KB that documents customers or staff legitimately holds them, so the registry never calls the finding avoidable; the KB's `personal_data` setting decides whether the write gate refuses it (§Write gate and the KB's personal-data policy) |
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
| Refused by the write path before lint | `missing_frontmatter`, `unparseable_frontmatter`, `missing_type`, `concept_too_deep`, `asset_signature` | the write is refused before it is linted, so the refusal is already the gate; `lint` reports a page, or an asset, that reached disk another way |
| Whole graph, map or KB, not evaluated by the write path | `unused_placeholder` | a `paths.yaml` key no page or artifact cites: it depends on every page |
| Depends on other KBs and on the server's mounts | `kb_relation_unresolved`, `kb_relation_cycle`, `kb_contains_cycle`, `kb_contains_unresolved`, `kb_text_cross_ref` | a `depends_on` entry of `settings.yaml` that no mounted KB matches (not mounted, another remote, no remote, the KB itself, a chain too long) or that depends back on this KB: nothing a write does resolves it, so neither blocks a write or enters `kb_repair`. They are appended to the whole-KB result of `lint`, `kb_status` and the Atlas after the cached run, never to `gate_check`, `commit_gate`, the doctor nudge or the lint history. A caller sees one only if it reads whole the KB and every KB it names (`Finding.OtherKBs`); the three unmatched reasons share one text. `kb_contains_cycle` is the same for a `contains` entry that names this KB or leads back to it through contained KBs, shown the same way. `kb_contains_unresolved` is `kb_relation_unresolved` for a `contains` entry (the same text for another remote and no remote; a contained KB that is not mounted is no finding; a walk that meets the 64-KB node cap, the cap of `kb.Descendants` too, says the chain is too long). `kb_text_cross_ref` is on demand and graph-level: its target page lives in another KB, so no write of this KB can know it; shown the same way, but it is repairable: only an explicit `kb_repair`, planned for a caller who reads the named KB whole, applies its fix |
| Not a lint finding | the review kinds (`lint.ReviewKinds`): `duplicate_candidate`, `zombie_work`, `promotion_candidate`, `glossary_gap`, `lint_judgement`, `repeated_fact`, `read_hotspot`, `scattered_work`, `status_reclassify`, `harvest_candidate`, `lesson_unpromoted`, `index_unclassified`, `template_proposal`, `map_naming`, `observation` | a `kb_review` item of the doctor's list, not gated: each closes when the pages it names are in the state it asks for (§Review keys) |

### Write gate and the KB's personal-data policy (D2789)

`personal_data` is the one check whose effect on a write is a KB setting, not a fixed rule (it amends D907 for this check only). The KB's `settings.yaml` key `personal_data` is `warn` (the default), `block` or `off`; the working copy's file counts, and no tool writes it. `warn`: the finding is in the write result and in `lint`, and the write passes. `block`: the write gate refuses a write that introduces a finding, with the `write_gate: refused` result and the finding listed without the value; a `concept_batch` with `dry_run` reports the same refusal. `off`: the check is not evaluated, so no write result, `lint.Run` or `CheckConcept` has the finding. The gate identifies a finding by its path, the check and the head of the message (kind and location: the part before ` | `), and compares `Count`: editing a line that holds a value, or moving the page, is not a new finding; adding a value, or one of another kind or location, is. A value under a frontmatter key that is not a plain name (`[a-z0-9_]+`) is located by its line, so adding or removing a frontmatter line above it changes the location and the gate reads it as a new finding in `block` mode; a value under a plain key, or in the body, keeps its location. A KB that is not a git repository has no gate: in `block` it reports the finding without refusing.

## Observations (D947)

A lint finding is a problem: there is no severity, `gate_check` passes only with none, and a write that introduces an avoidable one is refused. A check therefore stays in the lint only if it has a **definite fix**: a state of the KB that makes the finding disappear and is always better than the current one. A state a reasonable maintainer could look at and decide "this is fine as it is" is an **observation**. It is not a finding: `lint`, `gate_check`, a write's response, the safe repairs and the Atlas Health problems never carry one. `kb_review` lists it, as an item of kind `observation` whose `check` names it, so the doctor session, where a person decides, is the only place it appears. Like every review item it closes on page state, never on a dismissal (D907): the generated table says which state, and a test writes it for each observation.

An observation that no page state could close, or that another tool already reports, is not an observation but deleted: `map_without_templates` (the `template_proposal` kind proposes the templates a map's pages already follow), and the `unknown_type` finding in a map that has not adopted types (`template_proposal` again).

<!-- lint:observations:begin — generated from internal/lint/observations.go; run `go test ./internal/repodocs -run TestLintObservationsAreUpToDate -args -update` -->
| Observation | Category | Whole KB only | Why it is not a problem | The item closes when |
|---|---|---|---|---|
| `cut_concept` | links | yes | a hub that holds pages together is often the right shape of a wiki | removing or unlinking the concept disconnects fewer than 3 concepts |
| `island` | links | yes | two pages that belong only to each other are a legitimate pair | a page outside the group links into it, or one of its pages links out |
| `map_misfit` | links | yes | where a page belongs is a matter of taste once its links point elsewhere | the concept moves to the map its links point to, or its links no longer mostly point to another map |
| `concept_oversize` | pages | - | a reference table or a long procedure may be one thing at any length | the body is at most 30000 bytes |
| `locator_personal` | pages | - | a person may keep a source in a personal place on purpose, and the URL alone cannot tell every case | the locator no longer matches (the document moved and the locator is updated), or the Source is retired (concept_archive) |
| `map_oversize` | maps | yes | a map grows by construction and none of its pages is the one that is wrong | the map has at most 50 top-level concepts |
| `facet_sprawl` | maps | yes | tags are a free vocabulary, and which values to merge is an editorial call | fewer than 30 distinct tag values, or fewer than half of them used once |
| `missing_value_contract` | maps | yes | whether a field is a closed vocabulary is the map's choice, not a defect | the map declares field_values for the field |
| `moved_id_cited` | links | yes | a journal entry or a quotation keeps the ID a page had when it was written | the page no longer names the old ID outside a link, or a concept with that ID exists again |
| `requires_unresolved` | artifacts | - | the named skill, agent or hook may come from another KB bound to the same client | the entry names an artifact of this KB or of the bundle, or is removed from requires |
| `requires_undeclared` | artifacts | - | a skill may name an agent in prose without needing it; the match is a word search | the skill lists agent:<name> in requires, or its body stops naming the agent outside code |
| `instructions_binding_on_demand` | artifacts | - | a KB may keep its instructions as reference the agent reads on demand | instructions.md carries block: full or rules: locked, or its body is at most 1024 bytes |
| `skill_reads_server_config` | artifacts | - | a skill may administer a local server on purpose, and a fixed pattern list cannot tell it from one that only borrows a value | the script no longer names the server's config file or credentials directory |
| `agent_tools_foreign_vocabulary` | artifacts | - | the agent may be written for one client of that vocabulary, and the top-level list may be intended as it is | the top-level tools names no other client's tools, or the agent lists its native names in providers.<client> |
| `mcp_shell_command` | artifacts | - | an existing descriptor, skill or agent may need a pipeline or a redirection that only a shell gives it | command and args no longer name a shell interpreter with a command-string flag, in the descriptor or in the frontmatter `mcpServers` of the skill or agent |
<!-- lint:observations:end -->

`instructions_binding_on_demand` (`internal/lint/instructions_observation.go`) fires on the `instructions.md` of the KB when it is in the short form (`contract.KBInstructionsFile` answers neither `block: full` nor `rules: locked`) and its body, the text left after the leading directive run, is over 1024 bytes (`instructionsOnDemandThreshold`, above the 736-byte scaffold of `kb create`). It reads size only, never the words of the text; `preamble: none` does not change the answer; a directive line placed after prose is text. A missing or symlinked file reports nothing. The message gives the byte count and names `<!-- cartographer: block: full -->` and `<!-- cartographer: rules: locked -->`; the closers are writing either on a leading line, or cutting the body to 1024 bytes. It is a file of the KB, not a concept, so the item has an empty `concepts` and `instructions.md` in `artifact`. Where a rule that must always reach the agent goes: `docs/data-plane.md` §Where a rule that must always reach the agent goes.

`skill_reads_server_config` reads the code of a skill folder against a fixed list of four patterns (`serverConfigPatterns`, `internal/lint/server_config_observation.go`): the name `CARTOGRAPHER_CREDENTIALS_DIR` or the key `credentials_dir`; the name `CARTOGRAPHER_CONFIG`, or `serve` followed on the line by `--config`; one of the directories `/.config/cartographer/`, `/.local/share/cartographer/`, `/etc/cartographer/`, `/var/lib/cartographer/` followed by `config.yaml`, `credentials`, `tokens` or a name ending `.age`; a read verb (`cat`, `less`, `head`, `tail`, `grep`, `cp`, `source`, `open(`) on a path ending `.age`. It scans the lines of every script (execute bit, or one of `.sh .bash .zsh .py .js .mjs .ts .rb .ps1 .cmd .bat`) and the fenced code blocks of `SKILL.md`; comment lines (`#`, `//`), prose, binary files and files over 256 KiB are not scanned, and the client's `.cartographer.yaml` and the KB's own `secrets/` files are not in the list. One item per file, naming the patterns it matched; `kb_review` only, never a lint finding.

`locator_personal` (`internal/lint/locator_observation.go`) reads the `locator` of a live Source (not `deprecated`, `superseded` or `archived`), and no other field or body, against a fixed list of public URL shapes that point into one person's mailbox or drive: a host ending `-my.sharepoint.com` with a `personal` path segment; `onedrive.live.com`; `outlook.office.com`, `outlook.office365.com` or `outlook.live.com` with a path under `/mail/`; `mail.google.com` under `/mail/`; `drive.google.com` with a `my-drive` path segment; a `mailto:` address. Hosts and path words match case-insensitively, a port and a fragment are ignored, and the host rules apply to `http` and `https` only. Left out on purpose, because the URL cannot tell a person's place from a shared one: a Drive or Docs file or folder id, a short or shared link (`1drv.ms`, `dropbox.com/scl/...`), a SharePoint team site, a Box or iCloud link, a Teams or chat link. A locator with a `{{...}}` placeholder is skipped. The list is not configurable (D907). The message names the kind of place and never the locator, its host or its path; the item closes when the `locator` no longer matches or the Source is retired (`concept_archive`).

`agent_tools_foreign_vocabulary` reads the top-level `tools` of each agent of the KB (Claude Code's allow-list) against a fixed table of tool names the ledger in `harnesses.md` documents for Antigravity and Kiro (`read_file`, `write_file`, `edit_file`, `run_command`, `execute_bash` and Antigravity's retired names); one item per agent, naming each entry and its client. A Claude Code name or a name outside the table is never reported, so the list is a floor, not a validator. It is the only coverage of `tools`: `providers.antigravity.tools` has its own `artifact_write` warning.

`mcp_shell_command` (R133a) reports an `mcp/<name>.json` whose stdio command is a shell interpreter (`sh`, `bash`, `zsh`, `cmd`, `powershell`, `pwsh`... directly or behind `env` or `busybox`) with a command-string flag (`-c`, a combined `-lc`, `/c`, `-Command`...). It also reads the `mcpServers` (`mcp_servers`, `mcp-servers`) a `skills/<slug>/SKILL.md` or an `agents/<slug>.md` declares in its frontmatter, one item per file naming each server. The item names the file in `artifact`; the artifact still syncs, and `cartographer approve` shows a `shell:` line for it. Not seen, on purpose: attached `cmd` flags, PowerShell abbreviations, shells outside the list, other wrappers, `sh script.sh`, and `python -c` or `node -e`.

`moved_id_cited` reads moves from the KB's git history, nothing is stored: a commit whose subject starts with `concept_move`, `concept_archive` or `kb_repair` and that renames a concept file is a recorded move (the subject carries no old/new pair, the git rename does), within the last 200 commits that contain a rename, among the last 2000 commits; the pair is git's rename pairing (`-M`, 50 % similarity): a page rewritten a lot in the move can read as delete plus add and is then missed, and identical pages moved in one commit may be paired crosswise, so the suggested ID is git's reading of the move. A subject is the tool's name alone or followed by `: `; a commit that only starts with the name is not a move. A chain of moves is followed to the ID that exists now; an old ID whose chain ends at nothing is not reported. "Cites" is the definition of the `mentions` of a `concept_move` result: the old ID as a whole token outside links, in concepts and in artifact text files (`log.md` and indexes are not scanned); a link to the old ID is `broken_link`'s, so it is never reported twice. The item states history, so only a caller that sees the whole KB receives it; `kb_repair` does not rewrite the text, a journal or a quotation keeps its ID on purpose. An artifact scan that could not read a directory skips the observation for that run (one log line) instead of showing a KB with fewer citations than it has (#1853).

## Conformance checks (D289)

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
- `title_h1_mismatch` (fix `sync_h1` or `set_value`, D315, D357): the frontmatter `title` and the body's first `# ` heading both exist and differ. The title is the label `concept_list`, search and the Atlas show, so the heading is normally the wrong one: `kb_repair title_h1_mismatch` overwrites it with `# <title>` (plain text: formatting in the old heading goes; only the first heading, never one in a code fence; a heading holding a literal `\n` outside code is left as written, since the line is a double-encoded body, not a heading). When the title is the one `title_quality` rejects (decorative characters, over-long, a status word, a forbidden term) and the heading is not, the heading is the good side: the fix is `set_value title` with the heading's text. When both fail the predicate there is no fix (judgement). `title_quality` and this check share one predicate (`titleTextIssues`).
- `missing_title` (fix `set_value title`, D357): no title. The fix is the first heading when it passes the `title_quality` predicate, else, for a file name that is a slug, the name with `-` and `_` turned into spaces and the first letter upper-cased; a heading that fails the predicate and a non-slug name give no fix.
- `repeated_link` (fix `unlink_repeat`, D357): the same target linked more than once in one paragraph (a list item or heading is its own paragraph; code and images are skipped; `duplicate_link` covers text against "See also"). One finding per target; the fix keeps the first link in each paragraph and turns the later ones into their label text.
- `escaped_newlines` (fix `unescape_newlines`, explicit `kb_repair` only): a body that went through JSON twice, so line breaks show as the characters `\n` (or `\r\n`), and quotes as `\"`. It is a double-encoding signature, not the bare presence of `\n`: at least two literal breaks outside code, more of them than the page's real line breaks, and at least one followed by what starts a line (another break, a heading, a list marker, a capital letter). A Windows or UNC path, LaTeX (`\nabla`), a lone `\"` or a regex explained in a laid-out page are not reported. One finding per page, with a constant message and `Count` the number of breaks; the fix carries no copy of the body. `kb_repair` rewrites the breaks to real newlines and `\"` to `"`, and only when the check is named: it is not auto-repair safe (no write or background repair applies it) and `check: "*"` leaves it out. Text inside code spans and fences is left as written; a fence opened mid-line after a literal `\n` is read as a code span, so its content is not touched. On a flagged page every `\n`, `\r\n` and `\"` outside code spans is rewritten, including a legitimate one in prose (a Windows path `C:\new`): that is why the repair is named, never part of `"*"`, and dry run first.
- `unknown_type` (fix `set_value type` when one known type matches case-insensitively, else judgement, D357): a `type` outside the KB's palette, the union of the types its `templates/*.md` declare and the `concept_types` of its strict maps. A KB with an empty palette (no template with a literal type, no strict map) is not checked. A type with no case-insensitive match is reported only where the page's map has adopted types (`concept_types`, so strict, or `templates`), and its message names the fix: declare the template that `kb_review kind=template_proposal` proposes. In a map that has adopted neither, an undeclared type is the KB's declaration to make and not a finding (D947, superseding D688): `template_proposal` proposes the template. The types the server keys on (`kb.IsKeyedType`, D853) are exempt when no declared type matches them in any case and the page's map is not strict; in a strict map that does not list one the finding stays, with the fix "add it to the map's `concept_types` (`map_update`), or move the page". A strict map checks against its own `concept_types`, not the palette: a type another strict map declares is still reported there, with the same fix (#896). A KB with no palette gets its `type` case variants from `value_case_variant`.
- `value_case_variant` (fix `set_value status` or `type` to the majority spelling, D357): a `status` or `type` that equals case-folded a different spelling used by more concepts KB-wide. A tie reports both sides and fixes neither. A `status` is counted only in a map whose contract does not constrain it (`invalid_field_value` owns a constrained one). For a `type`, the majority is judged among the palette spellings (those `unknown_type` accepts) when there are any, else among those the server keys on (`kb.IsKeyedType`), else among those the page's own map names (strict `concept_types` or a per-type key; this also picks among several palette or server-keyed ones), else among those any map's per-type key names, when there are any: such a spelling wins over the majority, and a server-keyed one also over the spelling the page's map names. A page `unknown_type` already reports, or whose own map names its spelling (strict `concept_types` or a per-type key), gets no `type` finding. Role rules match a type byte for byte, so when a rule of the KB (of a token or a proxy group) selects by a `type` in any case, the finding's message says so (`an access rule selects pages by this type`), and only a `kb_repair` that names `value_case_variant` (alone or in a list), without `unattended`, applies the fix. The unattended repairs, `kb repair --apply` and `check: "*"` leave it, and a repair that does answers `held_back` with the count. The check is not evaluated at write, so no write is refused for it.
- `unmapped_folder` (on the folder, fix `scaffold_map`, D357): a top-level `data/` folder that holds concepts and has no `_map.md` (nor legacy `_archive.md`): `map_list` shows it with no title or kind and no contract applies. The message names the closest declared Maps and `map_create`. A write that puts a page in such a folder is refused by the write gate when the KB declares at least one Map (a KB with none is legacy and unjudged); editing a page already there is not (D2206), and the reserved `services/` namespace is never one (#2223). A hand-made `data/` folder with a reserved Map name (a clone, an import) is reported once, with no fix, whatever it holds: its pages are invisible to `concept_list` and `lint`, `map_list` does not list it, and the message says to rename the folder, e.g. with `concept_move` of its pages (#2710). The fix writes the descriptor `map_create` writes for `kind: map` (`type: Map`, `title` from the folder name, no contract; `index.md` and `log.md` only when missing), through the same KB function (`ScaffoldMap`). It repairs folders, not concepts: the response of `kb_repair` says `found_folders`, and repair-on-write never runs it.
- `expanded_missing_index` (fix `write_index_stub`): a folder directly under a Map holds pages or assets and no `index.md` (the folder may keep a legacy non-slug name). `kb_repair` writes a stub (`type: Index`, a title from the folder name, quoted when YAML needs it, one entry per direct page, sorted; none for an assets-only folder) through `ScaffoldExpandedIndex`. It never overwrites: a folder with an `index.md` or a sibling `<folder>.md` is skipped with the reason, a symlink on the path is refused, and so is a directory entry whose name differs in case. Only an explicit `kb_repair` applies it, never the background repair.
- `expanded_ambiguous` carries the fix `finish_expansion` only when `<id>/index.md` is still the stub the server generates: that frontmatter, the heading, and entries exactly as the server writes them (`- [name](name.md)`); a changed label is text somebody wrote. `kb_repair` then moves `<id>.md` into `index.md`, rebased as `concept_expand` does, adds an entry for each page of the folder it does not link, and removes the flat file; a failure leaves both files as they were. Any other `index.md` holds text somebody wrote: no fix, merge the two by hand. Only an explicit `kb_repair` applies it, never the background repair.
- `stray_file` (no fix, D357): a non-Markdown regular file in `data/` outside any expanded concept (at the top of `data/` or directly in a map), neither junk (`junk_file`) nor hidden. Moving or deleting it is judgement, so it is a `lint_judgement` review item.
- `title_quality` (fix `set_value title` for the decorative-characters case only, D315, D366): the title carries a decorative character (emoji and pictographs only: the Unicode Emoji property, regional indicators, variation selectors and the zero-width joiner; the text dingbats `✓ ✗ ❯ ➜` and ASCII symbols, the degree sign and the registered, copyright and trade-mark signs are part of the title), is longer than 100 characters (`defaultTitleMaxLength`, a constant: no map changes it, D907), holds a lifecycle word (`attivo`, `active`, `dismesso`, `deprecated`, `draft`, `superseded`, `preparazione`, `archiviato`, `archived`, `declassato`, whole words, only where a status sits: the title's last word or a trailing `(…)` or `[…]`, so "Backup — redundancy of the active pool" is clean) while the concept has a `status` field, holds one of the map's `forbidden_title_terms`, or the concept's own slug starts `YYYY-MM` in a map that is not `kind: journal`. A page marked `origin: external` gets none (D1195). One finding per rule that fires; a KB that wants it stricter promotes nothing here, it fixes the titles. Only the decorative case has a fix (auto-repair safe, D366): the title without those characters and with the whitespace collapsed, when something is left; the heading follows through `title_h1_mismatch` in the same fixpoint. Length, status word, forbidden term and date slug are wording judgements and keep none.
- `mangled_placeholder` (no fix, D314): the body holds a `` `repo:key` `` or `` `path:key` `` code span followed within 40 characters by "between double braces" (or its Italian/French forms): a `{{…}}` placeholder an import unwrapped into prose. Fenced blocks and lines containing `{{` are skipped.
- `potential_secret` (no fix, D1202; the matcher is the leaf package `internal/secretscan`, a leaf any client package may import, so a new token format is a row there): a known token format (GitHub, GitLab, Anthropic, OpenAI, AWS access key id, Slack, Google API key, Stripe or age key, each with its real length and charset) or a PEM private-key header whose next non-empty line holds at least 16 base64 characters, in the body (code fences included) or anywhere in the frontmatter: every value (nested blocks included) and every raw line, even one the parser drops (a list item after a scalar, a `#` comment). A placeholder does not match (the part after the prefix, ignoring `_` and `-`, is one repeated character, or holds a run of `x`, `X` or `*`), and a bare PEM header quoted in documentation is not a finding. Pages marked `origin: external` are scanned too. It is avoidable at write (D907), so a write that introduces one is refused, and nothing accepts it or auto-repairs it. The message names the kind and the location (`body line N`, the frontmatter field, or `frontmatter line N` for a line outside any parsed value), never the matched text. The fix: move the value to the KB's `secrets/` (SOPS-encrypted), or rewrite an example as a placeholder; when the page has git history the message adds that the value is already there and must be rotated (a new page, never committed, gets no such claim).
- `personal_data` (no fix, D2788; the matcher is the leaf package `internal/personaldata`, which returns a kind and a line and never the value): an email address, an IBAN (its country's length and a mod-97 remainder of 1, single spaces between groups of four accepted) or an Italian fiscal code (upper case, omocodia accepted, check character valid) in the body or anywhere in the frontmatter. The body is scanned outside fenced code blocks (the one fence rule): a fence holds logs, configuration and examples, so a real value pasted into one is not found, while an inline code span is scanned. The frontmatter is scanned line by line, nested blocks and lines the parser drops included, and pages marked `origin: external` are scanned too. An address on a reserved documentation domain (`example.com`, `.net`, `.org` and subdomains, `.example`, `.invalid`, `.test`, `.localhost`), an SSH login (a local part of exactly `git`: `git@host`, `ssh -T git@host`, `git@host:org/repo.git` in any shape), a repository address (`user@host:org/repo.git`), URL userinfo (`https://user@host/`) and a systemd template unit (`user@1000.service`, in any unit type but `.target`, a real top-level domain) are not findings; a `noreply@` address is. A lowercase IBAN or fiscal code is not matched. One finding per kind and location (`body`, `frontmatter field "<key>"` for a plain top-level key, otherwise `frontmatter line N`, so an address used as a key is never echoed), with `Count` the occurrences. The message is `personal data: <kind> in <where>`, then ` | ` and the detail (the count and the body lines): the part before ` | ` is the finding's stable head (`lint.PersonalDataHead`). It names the kind and the location, never the matched text. It is not avoidable at write by the registry: the KB's `personal_data` setting decides what it does (§Write gate and the KB's personal-data policy). The detectors, the fence rule and the no-echo rule are in D2788. A pinned server plugin can add kinds (`<plugin>/<kind>`, `docs/plugins-server-data.md`); a lint run from the command line, without the server's config, does not have them.

`broken_link` and `duplicate_link` carry mechanical fixes (D295). `broken_link` in the `index.md` of an expanded concept carries `rebase_link` (`field` the href, `to` the rewritten href) when the link resolves against the pre-expansion file `<id>.md`, which is how a link that predates `concept_expand` reads. `duplicate_link` is one finding per repeated target, and carries `drop_link_item` (`field` the exact list line) when that item is a single link and nothing else: the link stays in the text, the item goes, and a section left with no item loses its heading — unless the page's template requires that H2 (by name or alias, and not among its optional sections) or a deeper heading follows it, in which case the empty heading stays (D827); a line of prose under a links heading is enough to keep the section, and the `duplicate_link` and `template_section_missing` messages say so. The links section ends at the first following heading of any level, so a `###` under it is text: its links are not the section's, and the repair never edits it (D827). An item with any other word keeps no fix — the word may be the reason. A `rebase_link` with an empty `to` (D310) is a link that resolves to the concept itself: the repair keeps the label and drops the link syntax. `broken_link` also carries `rewrite_wiki_link` for `[[map/]]` of an existing map. `index_link_form` (D310) flags a link spelled `<concept>/index` where the concept exists: a markdown href gets `rebase_link` to the relative `<concept>.md`, a wiki-link `rewrite_wiki_link` (`field` the old ID, `to` the new; alias and anchor are kept). `reciprocal_link_item` (D301) carries the same fix for a link-only item whose target links back to the concept from its text — a back-link only in the target's own links section does not count, so a mutual pair listed only in the two links sections is never flagged and repairing it can never drop the edge (D309): backlinks keep the edge navigable both ways, so the item is a second write for an edge the server already exposes. It is an efficiency choice the operator makes with `kb_repair reciprocal_link_item` (the heartbeat never runs it), not conformance debt, and refines D287 without reverting it: only reciprocated items go, the section stays. `map_misfit` names only a map whose contract admits the concept's type (a strict map's `concept_types`); with no admitting majority there is no finding.

## Value vocabularies (D296)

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

## Invalid pages are lint checks (D356)

`validate` reports what the write path would refuse about a page; lint reports the same facts so the repair, the heartbeat, `kb_review` and the doctor see them. `validate` itself is unchanged.

- `missing_frontmatter`: no frontmatter block (an empty file included). Fix `add_frontmatter`: `type` is the resolved type, `title` the first H1, else the file stem with `-`/`_` turned into spaces. No fix when the type does not resolve.
- `missing_type`: a block with no `type` (delimiters and zero keys are this, not `missing_frontmatter`). Fix `set_value type` with the resolved type.
- `unparseable_frontmatter`: the block does not parse. Fix `quote_value`: only when exactly one line fails, the lines after it are plain top-level entries, and double-quoting that line's value (escaping `"` and `\`) makes the block parse with the same key set.
- `concept_too_deep`: more than three ID segments outside `services/`. No fix (where a page belongs is judgement): a `lint_judgement` item.
- `nonslug_file_name`: the file stem (the directory name of an expanded concept) is not `^[a-z0-9]+(-{1,2}[a-z0-9]+)*$`, or is a Windows device name (a valid slug, so no fix: rename it with `concept_move`). Fix `move` to the slugified ID (`ß`/`ẞ` → `ss`, `æ`/`Æ` → `ae`, `œ`/`Œ` → `oe`, `þ`/`Þ` → `th`, `ĳ`/`Ĳ` → `ij` before lowercase accent folding; runs of other characters → `-`), applied through `concept_move`'s code path so inbound links are rewritten; `CrossConcept`, stage 2 of the heartbeat. No fix, and a message naming it, when the target exists.
- `empty_concept`: no non-whitespace body. No fix: nothing is ever deleted automatically; a `lint_judgement` item.

These checks are evaluated by `Run` only, not by a write's own `findings`; a write that would produce `missing_frontmatter`, `unparseable_frontmatter`, `missing_type` or `concept_too_deep` is refused before it lints. **Type resolution**, shared by both type fixes: the type used by every typed page of the map, when there are at least two and they all agree; otherwise none (the map's `default_template` type comes first once a map declares one). A majority is not enough: a wrong `type` silently changes contracts. Pages without a type are neither votes nor disagreement.

**Repairs may write an invalid page as long as they do not make it worse.** `kb.RepairConcept` has `WriteConcept`'s path resolution, lock and stale guard, but accepts a write when the validation errors after are a subset of those before: a page with no `type` may be rewritten without one, so an unrelated `nonstandard_field` fix is not blocked by it; a page too deep keeps its path; a path that does not exist is never created. It backs `kb_repair`, the fixpoint applier and repair-on-write only. Every agent-facing write tool keeps `WriteConcept`'s full validation.

## Decay checks (D297)

Lint also sees a KB **decaying**: work never closed, closed work not finished, pages without the shape their template promises, open questions nobody counts, facets that stopped being facets. The checks below are problems like any other (D947), except `facet_sprawl`, an observation. A map contract tunes them with these keys, also settable through `map_update`:

| Key | Meaning | Default |
|---|---|---|
| `open_statuses: [...]` | statuses that mean "not finished" | the `in-progress`, `blocked`, `proposed`, `draft` families, `open`, `decision-needed`; never the `active` family, which means "the page is valid" in a journal and in a map alike (D321). `map_create` with `kind: journal` writes `open_statuses: [open, in-progress, blocked]`; a KB that reads `active` as open lists it |
| `open_field: <key>` | frontmatter key that carries the open/closed state of a concept of this map (D347); `open_statuses` lists its open values | `status` |
| `stale_after: <days>` | age after which an open concept is stale; a positive number of days (D907) | 60 in a journal; 30 in a map that holds work (`open_statuses` set, or a `status` vocabulary in `field_values` with an open value, D346); none in a reference map (a reference page is not stale by age). The default is computed at read time, never written to `_map.md`; `map_list` shows the effective value (`stale_after`, `stale_after_defaulted`) |
| `harvest_after: <days>` | age after which a closed journal entry is a `harvest_candidate` (D322); a positive number of days (D907) | 45 |
| `open_markers: [...]` | words that mark an open question, in the KB's language | `TODO`, `TBD`, `FIXME` |

Ageing cannot be switched off (D907): `map_update` with `stale_after` or `harvest_after` set to `-1` removes the key (back to the default above), and `0` is refused ("staleness cannot be switched off", "harvesting cannot be switched off"). A `0` already in a `_map.md` is a removed key (`contract_legacy_key`, `data-plane.md` §Maps and Journals) and reads as the default. A map that should not age its pages declares no `open_statuses` and is a reference map.

- `stale_open`: open status and `timestamp` older than the effective `stale_after` (`map_update` resets an explicit value with `-1`; `kb_status.stale_count` is a different signal, past `review_after`), unless the concept declares a `review_after` today or later: that suspends the timer (D321); a `review_after` before today does not, it makes the wait overdue (and `stale_claim` fires: both judge the date by UTC day, so neither treats the review day itself as past). `review_after` is read by one parser everywhere (`stale_claim`, `stale_open`, `wait_undated`, `work_list`, `kb_status.stale_count`): exactly `YYYY-MM-DD`, or a full RFC 3339 timestamp, which counts as its UTC day; any other value is not a date. `waiting_on` is a free-text field naming who or what blocks the work, with no vocabulary; the doctor sets both on a finding only the operator can resolve.
- `wait_undated`: a `waiting_on` with a `review_after` that is absent, empty or not a date (`YYYY-MM-DD` or RFC 3339), so the wait suspends nothing and never comes back. A `review_after` in the past is `stale_claim`'s; a page in a closed phase or retired is exempt. Checked on write; no mechanical fix (the date is a choice): set `review_after` or drop `waiting_on` (D1069).
- `status_semantics` (D321): `status` in the `active` family on a concept of a journal whose `open_statuses` does not list it, which is checked on write too; never raised in a map with `open_field`, where `status` is the lifecycle (D347). The review kind `status_reclassify` proposes the replacement.
- `closed_with_open_items`: a status of the `done` or `resolved` family with unchecked `- [ ]` items outside code and outside a section whose H2 matches the map's `procedure_headings` (default `procedure`, `steps`, `how to`: a procedure's checklist is a reusable template, D313).
- `template_section_missing` (D352): required sections of the page's template (optional ones subtracted, an alias counts as the section) the page lacks, compared folding case and accents; headings inside fenced code are ignored. Evaluated on every template-bound page of a map that declares templates (below); closed pages are exempt. No fix: an empty heading is a hollow promise.
- `open_marker` (none on a page marked `origin: external`, D1195): marker occurrences outside code, outside heading lines, outside table rows of a concept in an open phase (D313), and outside struck-through `~~text~~` (closed or cancelled, D307), whole words, case- and accent-folded; `kb_status.open_markers` totals them as `{concepts, markers}`.
- `facet_sprawl` (an observation, D947, on `_map.md`, directory-level): `tags` with at least 30 distinct values, half or more used once. The evidence, when a proposal exists, counts the variants that fold onto another value, so it matches the proposal. It carries a closed-vocabulary `proposal` (D1197), deterministic and with no edit distance: tags sharing a normalisation key (case and accents folded, `-`, `_` and spaces removed, one trailing `s` dropped when the stem keeps 3+ letters and the word does not end in `ss`) form a cluster; a cluster used 2+ times in all (`facetSprawlVocabMinUses`) becomes one value, named by its most used spelling (ties: shorter, then lexical), its other spellings are the `mapping`; a lone tag used once is in `drop`. `key` is `field_values.tags`, the lists are sorted. The doctor declares it with `map_update` (`field_values` for the values, `value_synonyms` for the mapping variants that folding does not already cover; both keys replace every existing key of their kind), and `kb_repair invalid_field_value` converges the pages (`list_value`); from then on **a new tag needs a `map_update` first**. When the contract already declares `tags` values (map-wide or for a type) there is no `proposal` (the vocabulary is the operator's), and neither when no cluster reaches the threshold: the message then lists the ten most used tags.

## Templates are page schemas (D352)

A page names the template it follows in the frontmatter field `shape` (a template slug; `shape` is a page field, never a tool parameter, unlike the `template` argument of `concept_new`). A map declares which shapes it accepts, and a template is a **closed schema**. Nothing below is evaluated, and no template is read, for a map that sets neither `templates` nor `default_template`. A map that declares either binds **every page** to one of its templates (D371, D907): there is no key that opts a page or the map out, and every bound page must carry its template's required sections.

| Map key | Meaning |
|---|---|
| `templates: [slug, ...]` | the shapes the map accepts (templates are a KB-wide library: several maps may share one, one map may hold several for one `type`) |
| `default_template: <slug>` | the one a page of the template's `type` follows when it names none; must be in `templates` (else `contract_malformed`) |

Declaring `templates` or `default_template` is what makes a map strict (the removed keys are listed in `data-plane.md` §Maps and Journals). `map_create` and `map_update` accept a slug whose `templates/<slug>.md` does not exist yet and say so in `warnings` (#2278); until it is written the map's pages report `template_missing`.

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

## The `archived` status (D322)

`archived` is a server-reserved status, after `done`: the entry is finished **and** its durable facts have been carried into the live pages it links. It is retired like `deprecated` and `superseded` (`map_misfit` and `link_suggest` skip it), except that a live page linking it is not a `link_to_retired` finding: the harvest's dated link back is provenance (#1193). It is closed, never open, and in no synonym family: it is a lifecycle stage, not a value a KB chooses among synonyms. An archived concept stays readable and linkable but leaves the active surface: default `search` (with an archived fallback, `docs/control-plane.md`), `read_cost`, the `atlas_overview` structure graph and the `map_oversize` count. The other graph tools still show it; `deprecated` and `superseded` concepts still count in `read_cost`. The bundled `cartographer-kb-doctor` skill does the harvest: facts into live pages with a dated link back, `status: archived` with a header line, one `reference` digest per quarter. Nothing is deleted or moved. The status is allowed on any concept, not only in a journal: it is the harvest outcome for journal entries and also what `concept_archive` (D344) writes into the archive map, so no check flags it elsewhere. A retired page that stays in a live map gets no `index_incomplete` or `orphan` finding (D826). Where a retired concept went, when and why is not in the page: `concept_archive` and `supersede` log it (`concept_archive: <src> -> <dst> (<status>[, <reason>])`, `supersede: <src> → <dst>`) and `kb.Retirements` reads the root `log.md` back (the reason is one line: `concept_archive` collapses line breaks, and the parser also reads an older multi-line title), which is how `GET /api/ui/v1/kbs/{kb}/retired` (D820), and the Activity timeline's retired rows on it (D1146), tell the story of a page archived before it existed.

`digest_missing` (D1069, whole-graph, category `maps`, inactive when no map is a journal): an archived entry of a journal is covered when a concept of type `digest` in the same journal links it. One finding per (journal, calendar quarter of the entry's `timestamp`; entries without a parseable one form an `undated` group), on the group's first entry in id order, naming the count and the conventional `<journal>/archive-<year>-q<n>`. No mechanical fix: the digest has content (outcome and lessons per entry). An entry the Surveyor doctor's `archive` rule archives raises it for its quarter until an operator session or the `cartographer-kb-doctor` skill writes the Digest: the rule patches only the entry and the pages it links.

## Review keys (D298)

`kb_review` (`docs/control-plane.md`) builds the doctor's work list from the graph, the lint findings and the search index. These contract keys, also settable through `map_update`, tell it where the KB keeps what the server must not guess:

| Key | Meaning | Default |
|---|---|---|
| `promote_to: <map>` | the map a journal's reusable procedures belong in: a concept with 5+ consecutive numbered items, or an H2 matching `procedure_headings`, and no link into it is a `promotion_candidate` | none: no promotion candidates |
| `procedure_headings: [...]` | H2 prefixes that mark a procedure, in the KB's language, matched case- and accent-folded; the unchecked items under them are neither `work_list` items nor `closed_with_open_items` | `procedure`, `steps`, `how to` |
| `glossary: true` | this map is where the KB defines its terms: a term used in any of its concepts is never a `glossary_gap` | off: only `glossary.yaml` defines terms |
| `work_map: <map>` | the existing map where this map's work belongs (D302): a concept here with unchecked items or an open-phase status and no link into it is `scattered_work`; a name that is no map is `contract_malformed` | none: work may live anywhere |

**Built-in, not configurable (D345).** `duplicate_candidate` skips period series, sibling variants told apart by a qualifier (`lint.QualifierSiblings`), a satellite whose added title words are its own id segment (`qualifiedSatellite`) and the entries of a `kind: journal` map (their titles share words by construction) and the pages of `shape: ingest-unit` (D2339), `zombie_work` reads only origin/dependency sections, whose headings are a fixed English and Italian list (no contract key: the `map_update` catalogue budget, D285). A KB in another language writes its origin section under one of those headings, or retargets the link; a duplicate pair is closed by linking each page to the other (D854), except a satellite pair, which links never close, which keeps later pairings of either page visible.

**Work items (D302).** A work item is a concept in an open phase for its map (`open_statuses`, else the defaults; never `active`, D321; the `draft` family only where `open_statuses` lists it, since it marks a page still being written), of any type, or an unchecked `- [ ]` item outside code in any concept, whatever its status, except under an H2 that matches the map's `procedure_headings`: a procedure's checklist is a reusable template, as for `closed_with_open_items` (D313). With `open_field` the state is that field's value, falling back to `status` for a concept without it; `archived` still closes, and any other non-open value is closed (D347); `work_list` entries then carry `state`. A concept is also work by what it is, whatever its status (D948), and then carries a `reason` in `work_list`: `contradiction` (an open `Contradiction`: no `resolution_status`, or `open`), `gap` (an open `Contradiction` of kind `missing_context` or `open_question`, D273) or `review` (a page whose `review_after` has passed, unless it is open by its status already or finished: a done or resolved status, `archived`, `deprecated` or `superseded`, which have nothing left to check); it has `open_phase: true`, counts in `open_concepts` and `by_reason`, and not in `by_status`. `work_list` returns them read-only; staleness is `stale_open`'s threshold, extended to a concept whose unchecked items are that old. Nothing moves an item between states: the guidance (preamble and default `instructions.md`) tells the agent to set `in-progress` when it starts executing, and the server infers no transition from prose or patches (D302).

**Nothing dismisses a review item (D907).** There is no `lint_ignore`, no state kept outside the KB: `kb_review` lists what the pages are, and an item goes when the page state it asks for is written, in the same commit that explains why. `zombie_work`: close the page or retarget the link to the retired concept. `duplicate_candidate`: merge the pair, or link each page to the other (D854). `harvest_candidate`: harvest the entry, then archive it (D322). `lesson_unpromoted` (D1078): a live page of a non-journal map links the archived entry (not a digest, not another journal entry, not a retired page), or the entry carries the header `> Archived YYYY-MM-DD: no durable lessons.`. `index_unclassified` (D1078): the entries leave the `## New pages` section of the map's curated index (moved under another heading, or the section removed). `lint_judgement`: fix the page until the check no longer reports it. `repeated_fact`: keep the fact in one concept and link to it. `read_hotspot`: split the page. `glossary_gap`: define the term in `glossary.yaml` or in a `glossary: true` map; a multi-word canonical or alias in `glossary.yaml` defines each of its words too (a forbidden form does not). `map_naming`: give the maps' titles one shape, or a poor title a better one. `status_reclassify`: set the status the item proposes. `scattered_work`: create the concept in the `work_map` and link the page to it. `promotion_candidate`: create the procedure in `promote_to` and link it. `template_proposal`: declare the templates in the map. `observation` (D947): the page state the generated table in §Observations names for its `check`: split the page, link the group in, move the page, declare the vocabulary, write `block: full` (or `rules: locked`) on a leading line of `instructions.md`, move the document and update the `locator`, or archive the Source.

A finding whose remedy is mechanical carries `fix: {kind, field, to?}`; the kinds of each check are in §Check catalogue (`FixKinds`), and the rest carry none. `lint.CheckConcept` computes the concept-level checks of one concept without walking the KB (every concept-level check the registry marks `OnWrite`); `Run` calls the same function (`conceptFindings`), and the write tools return its result.

`machine_path` has no allow-list a map can extend (D907); a KB lists the path prefixes of the remote hosts it documents in `remote_path_prefixes` of its `settings.yaml` (`data-plane.md` §The KB's own settings), and a path under one is not flagged: a client-local path (`/Users/…`, `/home/…`, `~/…`, `C:\Users\…`) outside a URL is a finding (only when it starts at a path boundary: `inventories/home/x` or `a/Users/b` is a relative path, not a home path), apart from the fixed tool paths above, and the page is fixed by writing `{{repo:<key>}}` or `{{path:<name>}}` (declared in `paths.yaml`, `data-plane.md` §The path placeholder registry) or `$HOME` where the path is the reader's own. The finding names every path it found and has no auto-fix: which placeholder a path stands for is the author's call.

The two "too big" numbers are related, and both are constants (§Cost thresholds): the `concept_oversize` observation fires at **half** the size (30,000 bytes) at which `concept_read` degrades to an outline (60,000), so the observation appears in `kb_review` before reads change shape (it is never raised at write time), and the
message names both bounds. For a satellite the message does not advise `concept_expand` — the write
path caps depth at three segments, so that remedy is structurally unavailable — and names splitting
into sibling satellites instead.

## Artifact checks (D316)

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
  not an unattended repair. `junk_asset` covers the assets (`data-plane.md` §Assets).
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

The Atlas Artifacts panel shows these findings beside each artifact (`docs/atlas-ui.md`).

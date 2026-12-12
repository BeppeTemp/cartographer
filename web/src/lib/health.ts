import type { CheckCatalog, ComponentRow, LintFinding, LintReport, MaintenanceInfo } from "../api/types";

/**
 * Who fixes the automatic findings (D1901): the server, unless a Surveyor holds
 * the repair. Anything unknown (no summary, an older server) is the server, so
 * the page reads as it did before.
 */
export function autoFixer(repair?: MaintenanceInfo["repair"] | null): string {
  return repair?.state === "surveyor" && repair.by ? `the ${repair.by} Surveyor` : "Cartographer";
}

/** An expected Surveyor that is silent or short of replicas: what Health warns about and the rail marks. */
export function expectedSilent(components: ComponentRow[]): ComponentRow[] {
  return components.filter((c) => c.kind === "surveyor" && c.declared && (c.state === "silent" || c.state === "degraded"));
}

/** One cause on the Health page: a check's findings, folded by message. */
export interface CheckGroup {
  check: string;
  count: number;
  /** Who acts on it (D365): all automatic, none, or some of each. */
  handler: "auto" | "doctor" | "mixed";
  /** Distinct messages, most pages first: an import's one cause repeated on
   *  a hundred pages is one line, not a hundred. */
  messages: { message: string; findings: LintFinding[] }[];
}

/** Findings grouped by check, the largest first (a finding is a problem, D947: no group outranks another). */
export function groupFindings(findings: LintFinding[]): CheckGroup[] {
  const byCheck = new Map<string, LintFinding[]>();
  for (const f of findings) (byCheck.get(f.check) ?? byCheck.set(f.check, []).get(f.check)!).push(f);
  const groups: CheckGroup[] = [];
  for (const [check, list] of byCheck) {
    const byMessage = new Map<string, LintFinding[]>();
    for (const f of list) (byMessage.get(f.message) ?? byMessage.set(f.message, []).get(f.message)!).push(f);
    const autos = list.filter((f) => f.handler === "auto").length;
    groups.push({
      check,
      count: list.length,
      handler: autos === list.length ? "auto" : autos === 0 ? "doctor" : "mixed",
      messages: [...byMessage]
        .map(([message, items]) => ({ message, findings: items }))
        .sort((a, b) => b.findings.length - a.findings.length || a.message.localeCompare(b.message)),
    });
  }
  return groups.sort((a, b) => b.count - a.count || a.check.localeCompare(b.check));
}

/** The pages (or maps, or files) a check row touches. */
export function rowSize(g: CheckGroup): number {
  return new Set(g.messages.flatMap((m) => m.findings.map((f) => f.concept ?? f.path ?? ""))).size;
}

/** The group of a finding whose check is not in the catalog (no catalog, or a check it does not list). */
export const OTHER = "other";

/**
 * The one place a category gets its colour: eight fixed slots of the theme's
 * hue wheel (tokens.css), picked to stay apart from their neighbours in the
 * catalog's order and to read in both themes. A category the table does not
 * know, and the "other" group, are the muted text colour: neutral, not a hue.
 */
const CATEGORY_HUE: Record<string, number> = {
  pages: 2,
  templates: 8,
  validity: 5,
  links: 4,
  values: 6,
  maps: 7,
  artifacts: 9,
  kb: 3,
};

/** The CSS colour of a category (`var(--hue-n)`), `var(--text-muted)` for "other" and the unknown. */
export function categoryHue(category: string): string {
  const slot = CATEGORY_HUE[category];
  return slot ? `var(--hue-${slot})` : "var(--text-muted)";
}

/** The catalog's categories in its order, then any a check names that the list leaves out, then "other". */
export function categoryOrder(catalog: CheckCatalog | null | undefined): string[] {
  const order = new Set<string>(catalog?.categories ?? []);
  for (const c of catalog?.checks ?? []) order.add(c.category);
  order.delete(OTHER);
  return [...order, OTHER];
}

/** A check's category in the catalog; "other" when the catalog is missing or does not list the check. */
export function categoryResolver(catalog: CheckCatalog | null | undefined): (check: string) => string {
  const byCheck = new Map((catalog?.checks ?? []).map((c) => [c.name, c.category]));
  return (check) => byCheck.get(check) ?? OTHER;
}

/** One category of the Health list: the check rows under its heading, the largest first. */
export interface CategoryGroup {
  category: string;
  rows: CheckGroup[];
}

/** The check groups under their categories, in catalog order ("other" last); a category without findings has no heading. */
export function groupByCategory(groups: CheckGroup[], catalog: CheckCatalog | null | undefined): CategoryGroup[] {
  const of = categoryResolver(catalog);
  const by = new Map<string, CheckGroup[]>();
  for (const g of groups) {
    const category = of(g.check);
    (by.get(category) ?? by.set(category, []).get(category)!).push(g);
  }
  // Array.sort is stable: rows of the same size keep groupFindings' order (count, then name).
  return categoryOrder(catalog)
    .filter((category) => by.has(category))
    .map((category) => ({ category, rows: [...by.get(category)!].sort((a, b) => rowSize(b) - rowSize(a)) }));
}

/** The categories of each page's problems, in catalog order: what a square of the page field is painted with. */
export function pageCategories(
  findings: LintFinding[],
  catalog: CheckCatalog | null | undefined,
): Map<string, string[]> {
  const of = categoryResolver(catalog);
  const rank = new Map(categoryOrder(catalog).map((c, i) => [c, i]));
  const byPage = new Map<string, Set<string>>();
  for (const f of findings) {
    if (!f.concept) continue;
    (byPage.get(f.concept) ?? byPage.set(f.concept, new Set()).get(f.concept)!).add(of(f.check));
  }
  const out = new Map<string, string[]>();
  for (const [page, cats] of byPage)
    out.set(
      page,
      [...cats].sort((a, b) => (rank.get(a) ?? 0) - (rank.get(b) ?? 0)),
    );
  return out;
}

/** What a check finds, in words; the check's own name for the rest. */
const LABELS: Record<string, string> = {
  unknown_type: "Pages with a type the KB does not declare",
  broken_link: "Broken links",
  broken_cross_kb_link: "Broken cross-KB links",
  kb_text_cross_ref: "References to another KB written as text",
  broken_relation: "Fields pointing to a missing page",
  orphan: "Pages nothing links to",
  junk_file: "Junk files",
  symlinked_path: "Symlinks in the KB",
  machine_path: "Paths of one machine in the text",
  potential_secret: "Secrets pasted into the text",
  nonstandard_field: "Non-standard field names",
  tool_param_field: "Tool parameters saved as fields",
  stringified_list: "Lists written as text",
  title_h1_mismatch: "Title and heading disagree",
  missing_title: "Pages without a title",
  duplicate_link: "Duplicate links",
  repeated_link: "The same link repeated in the text",
  escaped_newlines: "Text with literal \\n instead of line breaks",
  reciprocal_link_item: "Back-links the graph already has",
  bare_link_list: "Link lists without a word of context",
  link_to_retired: "Links to retired pages",
  index_lists_retired: "Indexes listing retired pages",
  index_incomplete: "Indexes missing pages",
  title_quality: "Titles to tighten",
  missing_registry: "No placeholder registry",
  skill_git_command: "Skills that run git commands",
  stale_claim: "Claims past their date",
  stale_open: "Open work untouched for a long time",
  wait_undated: "Waits with no date to come back",
  superseded_target_retired: "Supersession chains with a retired middle link",
  digest_missing: "Archived journal entries no digest covers",
  invalid_field_value: "Field values outside the vocabulary",
  missing_required_field: "Required fields missing",
  missing_frontmatter: "Pages without frontmatter",
  unparseable_frontmatter: "Frontmatter that does not parse",
  missing_type: "Pages without a type",
  empty_concept: "Empty pages",
  nonslug_file_name: "File names to normalise",
  value_case_variant: "Values spelled in different cases",
  unmapped_folder: "Folders that are not a map",
  prose_value: "Sentences where a value belongs",
  malformed_frontmatter: "Frontmatter written loosely",
  status_semantics: "Statuses the map does not use",
  contradiction_status: "Contradictions closed with a wrong status",
  mangled_placeholder: "Placeholders written out in words",
  forbidden_field: "Fields the map forbids",
  closed_with_open_items: "Closed work with open items",
  open_marker: "TODO markers left in the text",
  imported_draft: "Imported pages still drafts",
  secrets_on_non_service: "Secrets on a page that is no service",
  secret_ref_broken: "Secret references that cannot resolve",
  sops_format_mismatch: "Secret files in the wrong format",
  sops_missing_file: "Secret files that do not exist",
  legacy_path: "Paths in an old layout",
  template_section_missing: "Template sections missing",
  template_missing: "Pages without a template",
  template_unknown: "Templates that do not exist",
  template_not_allowed: "Templates the map does not allow",
  template_type_mismatch: "Type and template disagree",
  template_field_missing: "Template fields missing",
  template_field_value: "Template field values not allowed",
  template_extra_section: "Sections the template does not have",
  template_section_alias: "Sections under another name",
  template_section_order: "Sections out of order",
  concept_too_deep: "Pages nested too deep",
  index_link_form: "Index links in an odd form",
  unknown_placeholder: "Placeholders nobody declared",
  forbidden_term: "Terms the map forbids",
  source_uncited: "Sources nothing cites",
  contract_malformed: "Glossary that does not parse",
  legacy_archive_descriptor: "Archives in the old format",
  index_stale: "Generated indexes out of date",
  expanded_missing_index: "Expanded pages without an index",
  expanded_ambiguous: "Pages written twice (file and folder)",
  expanded_as_category: "Folders used as categories",
  unlistable_assets: "Asset folders that cannot be read",
  oversized_asset: "Oversized assets",
  orphan_asset: "Assets nothing uses",
  stray_file: "Stray files among the pages",
  skill_invalid: "Invalid skills",
  skill_warning: "Skill warnings",
  legacy_tool_name: "Old tool names in artifacts",
  contract_legacy_key: "Removed settings still in instructions.md",
  legacy_skill_name: "Skills under an old name",
  skill_broken_ref: "Skills pointing at nothing",
  skill_missing_perimeter: "Instructions without a perimeter",
  cross_kb_path: "Artifacts reaching into another KB",
  junk_asset: "Junk assets",
  missing_instructions: "No instructions for agents",
  artifact_unused: "Unused skills and agents",
  hook_invalid: "Invalid hooks",
  mcp_invalid: "Invalid MCP descriptors",
  kb_relation_unresolved: "Dependencies no mounted KB matches",
  kb_relation_cycle: "Dependency cycles",
  kb_contains_cycle: "Containment cycles",
  kb_contains_unresolved: "Contained KBs no mounted KB matches",
  unused_placeholder: "Placeholders nobody uses",
};

/**
 * What a check looks for, in one plain sentence: the Checks tab shows it under
 * the label, so the catalogue explains itself without a trip to the docs. A
 * check missing here shows its label alone.
 */
const HELP: Record<string, string> = {
  // Pages
  malformed_frontmatter: "Frontmatter YAML that parses only by luck: bad indentation, tabs, unquoted colons.",
  stringified_list: 'A list field written as one string ("a, b") instead of a YAML list.',
  stale_claim: "A page whose review date has passed: what it says may no longer be true.",
  status_semantics: 'An "active"-like status on a page whose map treats that status as open work.',
  contradiction_status: 'A Contradiction or gap whose resolution_status is not open, resolved or wontfix, or that carries a closing status while still open.',
  machine_path: "A path that exists only on one machine (~/…, /Users/…): use a {{repo:…}} or {{path:…}} placeholder.",
  mangled_placeholder: "A placeholder an editor rewrote in words, so it no longer resolves.",
  potential_secret: "A token or private key that looks real, pasted into the body or a field: it ends up in git history and on every client.",
  missing_title: "A page with no title field.",
  title_h1_mismatch: "The title field and the page's # heading say different things.",
  title_quality: 'A title that is too long or carries a status word ("old", "dismissed") that will go stale.',
  missing_required_field: "A field the map's contract requires is missing.",
  invalid_field_value: "A field value outside the vocabulary the map declares.",
  forbidden_field: "A field the map's contract forbids.",
  nonstandard_field: 'A synonym of a standard field ("updated" for timestamp): tools read only the standard name.',
  tool_param_field: "A tool argument saved into the frontmatter by mistake.",
  prose_value: "A sentence where a single value belongs, e.g. in status.",
  stale_open: "Open work nobody has touched for a long time.",
  wait_undated: "A page names what it waits on but no review date, so the wait is never looked at again.",
  superseded_target_retired: "A page points at a successor that was itself superseded.",
  digest_missing: "Archived entries of a journal that no digest of that journal links.",
  closed_with_open_items: "Work marked done that still has unchecked boxes.",
  open_marker: "TODO or FIXME left in the text.",
  repeated_link: "The same link written several times in one page.",
  escaped_newlines: "The text looks encoded twice: line breaks appear as the characters \\n.",
  missing_frontmatter: "A page without frontmatter: no type, no title, nothing the tools can read.",
  unparseable_frontmatter: "Frontmatter that is not valid YAML.",
  missing_type: "A page without a type.",
  concept_too_deep: "A page nested deeper than three folders.",
  nonslug_file_name: "A file name with spaces, capitals or accents: links to it break easily.",
  empty_concept: "A page with nothing in it: write it or retire it.",
  imported_draft: "A page brought in by an import and never reviewed.",
  secrets_on_non_service: "Secrets attached to a page that is not a service.",
  secret_ref_broken: "A secret_refs entry names a secret file or key that does not exist.",
  sops_format_mismatch: "An encrypted secret file whose format does not match its extension.",
  sops_missing_file: "A page cites a secret file that does not exist.",
  legacy_path: "A path written in an old KB layout.",
  // Templates
  template_section_missing: "A section the page's template expects is missing.",
  template_missing: "A page in a map with templates that follows none.",
  template_unknown: "A page names a template that does not exist.",
  template_not_allowed: "A page uses a template its map does not allow.",
  template_type_mismatch: "The page's type and its template's type disagree.",
  template_field_missing: "A field the template requires is missing.",
  template_field_value: "A field value the template does not allow.",
  template_extra_section: "A section the template does not have.",
  template_section_alias: "A template section written under another name.",
  template_section_order: "The template's sections in a different order.",
  // Links
  broken_link: "A link to a page that does not exist.",
  broken_cross_kb_link: "A link to a page that does not exist in the other KB, or that names this KB itself.",
  kb_text_cross_ref: "A reference to a page of another KB written as plain text, which can be a link the graph sees.",
  duplicate_link: "The same link listed twice in one list.",
  reciprocal_link_item: 'A "see also" entry the graph already shows as a back-link: one more thing to keep in sync.',
  bare_link_list: "A list of links with no word on why each one matters.",
  index_link_form: "An index link spelled in an unusual form (…/index.md).",
  orphan: "A page nothing links to and that links to nothing.",
  broken_relation: "A relation field (superseded_by, part_of…) pointing at a page that does not exist.",
  link_to_retired: "Live pages still linking to a retired one.",
  unknown_placeholder: "A {{repo:…}} or {{path:…}} placeholder not declared in paths.yaml.",
  forbidden_term: "A term the map's glossary says not to use.",
  source_uncited: "A registered source no page cites.",
  // Vocabularies
  unknown_type: "A type the KB does not declare.",
  value_case_variant: "One value spelled in different cases (Active, active).",
  contract_malformed: "A map's _map.md contract that does not parse.",
  // Maps and indexes
  legacy_archive_descriptor: "An archive described in the old format.",
  index_incomplete: "A page missing from its map's index.",
  index_lists_retired: "An index still listing a retired page.",
  index_stale: "A generated index out of date.",
  expanded_missing_index: "A page expanded into a folder without its index.md.",
  expanded_ambiguous: "A page that exists both as a file and as a folder.",
  expanded_as_category: "A page folder used as a category: many children its index never links.",
  unlistable_assets: "An asset folder that cannot be read.",
  oversized_asset: "An asset above the size limit.",
  orphan_asset: "An asset no page cites.",
  unmapped_folder: "A folder of pages that is not a declared map.",
  stray_file: "A non-Markdown file among the pages.",
  // Artifacts
  skill_invalid: "A skill that fails validation and no agent can load.",
  skill_warning: "A skill that loads but breaks a recommendation.",
  legacy_tool_name: "An artifact naming an old MCP tool name.",
  contract_legacy_key: "instructions.md still carries lint_accept, a key that does nothing since D907.",
  legacy_skill_name: "A skill directory under a name it was renamed from.",
  skill_broken_ref: "A skill pointing at a script or file that does not exist.",
  skill_git_command: "A skill telling the agent to run git on the KB: writes go through the tools.",
  skill_missing_perimeter: "Instructions that do not say which part of the KB they govern.",
  cross_kb_path: "An artifact hard-coding another KB's location.",
  hook_invalid: "A hook definition that does not parse.",
  mcp_invalid: "An MCP descriptor that does not validate.",
  kb_relation_unresolved: "A KB this one declares it depends on (settings.yaml) that is not mounted here, or has another remote, or the KB itself.",
  kb_relation_cycle: "A declared dependency that depends back on this KB.",
  kb_contains_cycle: "A KB this one declares it contains (settings.yaml) that contains this KB back, or the KB itself.",
  kb_contains_unresolved: "A KB this one declares it contains (settings.yaml) that has another remote or no remote here, or whose chain of contained KBs is too long to follow.",
  // KB files
  junk_file: "A system or editor file tracked in git (.DS_Store, backups).",
  symlinked_path: "A symlink under data/ or services/. Concepts and assets never follow it, so what it points to is invisible.",
  junk_asset: "A system or editor file among the assets.",
  missing_instructions: "No instructions.md telling agents how to work on this KB.",
  artifact_unused:
    "A skill or agent no client has invoked since it was added, or not for longer than usage_stale_days (Settings).",
  missing_registry: "Placeholders are cited but paths.yaml does not exist.",
  unused_placeholder: "A placeholder declared in paths.yaml that no page uses.",
};

/**
 * What a doctor session decides about a check, as the options it weighs: the
 * agenda row shows this under the label, which already says what is wrong. A
 * check missing here falls back to what it looks for.
 */
const DECIDE: Record<string, string> = {
  unknown_type: "Declare the type in the KB, or give the pages one it already has.",
  orphan: "Link each page to what it relates to, or retire it.",
  broken_link: "Point the link at the right page, or remove it.",
  broken_cross_kb_link: "Point the link at the right page of that KB, remove it, or write `[[id]]` when it names this KB.",
  broken_relation: "Point the field at the right page, or clear it.",
  index_incomplete: "Add the page to its map's index, or let the server keep the index.",
  index_lists_retired: "Drop the retired page from the index.",
  link_to_retired: "Point the sentence at what replaced the page, or say in it that the page is history.",
  bare_link_list: "Say in a few words why each link matters.",
  reciprocal_link_item: "Drop the entry and rely on the back-link, or keep both in sync.",
  title_quality: "Shorten the title or drop the status word.",
  machine_path: "Replace the path with a {{repo:…}} or {{path:…}} placeholder, or $HOME.",
  potential_secret: "Remove it or write a placeholder; move the real value to secrets/ and rotate it, since git history keeps the old one.",
  secret_ref_broken: "Correct the reference in secret_refs, or create the missing value with secret_set.",
  junk_file: "Remove the file from git.",
  symlinked_path: "Remove the link from git (git rm); commit the real file instead.",
  junk_asset: "Remove the file.",
  artifact_unused: "Delete the artifact, or fix its description so a client picks it up.",
  missing_registry: "Create paths.yaml declaring the placeholders the pages cite.",
  kb_relation_unresolved: "Mount the KB on this server, correct the name or remote in depends_on, or remove the entry.",
  kb_relation_cycle: "Remove one of the dependencies on the cycle.",
  kb_contains_cycle: "Remove one of the contains entries on the cycle.",
  kb_contains_unresolved: "Correct the name or remote in contains, or remove the entry.",
  skill_git_command: "Rewrite the step to use the tools.",
  stale_claim: "Check the page is still true, then set a new review date.",
  stale_open: "Close the work, update it, or say who it waits on.",
  wait_undated: "Set review_after to the day the wait should come back, or drop waiting_on.",
  superseded_target_retired: "Point superseded_by at the end of the chain (kb_repair does it).",
  digest_missing: "Write the quarterly digest page of the journal, linking each archived entry.",
  closed_with_open_items: "Tick or move the open boxes, or reopen the work.",
  open_marker: "Do the TODO, or turn it into a work item.",
  empty_concept: "Write the page, or retire it.",
  imported_draft: "Review the page and mark it ready, or retire it.",
  status_semantics: "Set the status the map uses for that state.",
  contradiction_status: "Set resolution_status to resolved or wontfix, with a resolution.",
  value_case_variant: "Pick one spelling for the value.",
  stray_file: "Attach the file to the page it belongs to, or remove it.",
  unmapped_folder: "Make the folder a map, or move its pages into one.",
  expanded_as_category: "Link the children from the page's index, or move them to a map.",
  source_uncited: "Cite the source where it is used, or drop it.",
  forbidden_term: "Use the term the glossary prefers.",
  template_missing: "Bind the page to its map's template.",
  template_section_missing: "Fill the section from the sources, or record what is missing.",
  template_extra_section: "Move the section's text into a template section or another page.",
};

/** How a check's findings get fixed, as the options a doctor session weighs; empty when unknown. */
export function checkFix(check: string): string {
  return DECIDE[check] ?? "";
}

/** One sentence on what a check looks for; empty when there is none. */
export function checkHelp(check: string): string {
  return HELP[check] ?? "";
}

export function checkLabel(check: string): string {
  if (LABELS[check]) return LABELS[check];
  const words = check.replace(/_/g, " ");
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** Whether a finding's path lies in the Map (the server's own scope rule: the folder or beneath it). */
export function inMap(f: { path: string }, map: string): boolean {
  return f.path === map || f.path.startsWith(`${map}/`);
}

/** The report narrowed to one Map in the page, totals recomputed; null map = whole report. */
export function filterReportByMap(report: LintReport | null, map: string | null): LintReport | null {
  if (!report || !map) return report;
  const findings = report.findings.filter((f) => inMap(f, map));
  const by_check: Record<string, number> = {};
  for (const f of findings) by_check[f.check] = (by_check[f.check] ?? 0) + 1;
  return { ...report, findings, count: findings.length, by_check };
}

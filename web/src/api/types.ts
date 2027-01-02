// Mirrors the server's /api/ui/v1 shapes (D226). Kept hand-written rather than
// generated: the surface is five routes, and a generator would be a build step
// nobody can run from `go install`.

export interface KBCapability {
  state: string;
  setting: string;
}

export interface KBSummary {
  name: string;
  status: string;
  ready: boolean;
  capabilities?: Record<string, KBCapability>;
  /** Whether this principal may open the Artifacts panel: artifacts are
   *  whole-KB resources (D238). */
  artifacts: boolean;
  /** Whether this principal may open the Secrets panel (whole-KB, like artifacts). */
  secrets?: boolean;
  /** How many concepts this principal sees in the KB, with the size above which
   *  the graph is served clustered: the mode is known before any graph request. */
  concepts_total?: number;
  cluster_threshold?: number;
}

/** One KB of the map: exactly a row of GET /kbs, with its layout layer. */
export interface KBMapNode {
  name: string;
  ready: boolean;
  concepts_total?: number;
  /** 0 for a KB with no resolved dependency, else 1 + the largest layer of its dependencies. */
  layer: number;
  relations_unavailable?: boolean;
  /** Why: `no_origin_head` (the remote has not been fetched yet, sync first) or `read_failed`. */
  relations_unavailable_reason?: string;
}

/** `from` depends on `to`. */
export interface KBMapRelation {
  from: string;
  to: string;
}

/** `count` cross-KB links from `from` to `to`, both ends readable by the caller. */
export interface KBMapLink {
  from: string;
  to: string;
  count: number;
}

/** GET /kb-map: two layers over the same nodes; the Atlas draws what it says. */
export interface KBMap {
  nodes: KBMapNode[];
  relations: KBMapRelation[];
  /** `from` contains `to`: a grouping, not a need. Absent on a server that predates it. */
  contains?: KBMapRelation[];
  links: KBMapLink[];
  /** The link budget ran out: the counts are a lower bound. */
  truncated: boolean;
}

/** An agent client an artifact is materialized for. */
export interface ArtifactClient {
  id: string;
  name: string;
  /**
   * What this client does with the artifact (D1656): native, degraded (an agent
   * installed as a skill), skipped (see reason) or unverified. Absent on a kind
   * row and from an older server.
   */
  mode?: "native" | "degraded" | "skipped" | "unverified";
  /** Why a client skips it, or why it is unverified. */
  reason?: string;
}

export interface ArtifactFile {
  path: string;
  sha256: string;
  size: number;
  executable: boolean;
  /** Detail route only: the UTF-8 text, absent when binary or truncated. */
  content?: string;
  binary?: boolean;
  truncated?: boolean;
}

export interface Artifact {
  kind: string;
  name: string;
  description?: string;
  content_hash?: string;
  /** Absent for instructions and templates, which sync does not sign. */
  signed?: boolean;
  clients: ArtifactClient[];
  files: ArtifactFile[];
  /** Concepts the artifact references explicitly ([[id]] or a written id). */
  concepts?: string[];
  /** Lint findings on this artifact's files (D316). */
  findings?: ArtifactFinding[];
  /**
   * When a client last activated the artifact (D326): ISO 8601, or null when
   * nothing reported. Absent from a server that predates the field.
   */
  last_used?: string | null;
  last_used_provider?: string | null;
  last_used_days_ago?: number | null;
  /** The only signal is a client loading a catalogue that lists it: available, not seen used. */
  last_used_catalog_only?: boolean;
}

/** One artifact lint finding (D316). */
export interface ArtifactFinding {
  path: string;
  check: string;
  message: string;
}

/** One kind of artifact a KB can hold, as provisioning describes it (D864). */
export interface KindInfo {
  kind: string;
  title: string;
  /** Where its files go in the KB; `<name>` stands for the artifact's name. */
  kb_path: string;
  /** A repository path with an anchor, "docs/sync.md#agents-and-hooks". */
  doc: string;
  /** No client receives it: it stays in the KB. */
  kb_only: boolean;
}

/** A KindInfo with what this KB ships of it: every kind comes, even one the KB has none of. */
export interface ArtifactKindInfo extends KindInfo {
  count: number;
  /** The clients that receive an artifact of this kind; empty for a KB-only kind. */
  clients: ArtifactClient[];
}

export interface ArtifactList {
  artifacts: Artifact[];
  counts: Record<string, number>;
  /**
   * Every kind a KB can hold, in reading order, whatever this KB ships (D864).
   * Absent from a server that predates it: the panel then lists only the
   * kinds that have an artifact.
   */
  kinds?: ArtifactKindInfo[];
  /** Why a skill was left out of what the KB ships. */
  issues: string[];
  /** Every artifact finding by check, including those no listed artifact owns (D316). */
  finding_counts?: Record<string, number>;
}

export interface CollectionSummary {
  name: string;
  title?: string;
  kind: string;
  concepts: number;
  expanded_concepts: number;
  /** A map that lists retired pages by design (D820); absent from an older server. */
  archive?: boolean;
  /** What the Map is for, one line; absent when the Map says nothing. */
  description?: string;
}

export interface Overview {
  collections: CollectionSummary[];
  concepts: {
    total: number;
    by_type: Record<string, number>;
    by_status: Record<string, number>;
  };
  lint: {
    total: number;
    by_check: Record<string, number>;
  };
}

export interface GraphNode {
  id: string;
  collection?: string;
  /** The frontmatter title, when the concept has one: what the UI names a
   *  node by. The id is the fallback. */
  title?: string;
  type?: string;
  status?: string;
  expanded?: boolean;
  self_link?: boolean;
  in_degree: number;
  out_degree: number;
  /** Global PageRank on the caller's visible graph (D244). */
  pagerank?: number;
  /** Rank of the node's community in GraphSnapshot.communities (D244). */
  community?: number;
}

/** One community of the visible graph, computed by the server (D244). */
export interface SnapshotCommunity {
  /** 0-based: 0 is the largest. */
  rank: number;
  size: number;
  /** The member a legend names the community after. */
  anchor: string;
  /** The anchor's title: a Map's snapshot rarely holds the anchor's node. */
  anchor_title?: string;
  /** 1..12, or 0 for singletons and the long tail. */
  slot: number;
}

export interface GraphEdge {
  source: string;
  target: string;
}

export interface BrokenTarget {
  source: string;
  target: string;
}

export interface GraphSnapshot {
  nodes: GraphNode[];
  edges: GraphEdge[];
  broken?: BrokenTarget[];
  truncated?: boolean;
  total_nodes: number;
  total_edges: number;
  total_broken?: number;
  limit: number;
  /** Covers the whole visible graph, not only the returned nodes. */
  communities?: SnapshotCommunity[];
}

/** One folded community of the visible graph (`graph/clusters`). */
export interface GraphCluster {
  /** `c:` plus the top-PageRank member; `c:~tail` for the tail. Never a concept id. */
  id: string;
  label: string;
  /** The dominant Map of its in-scope members. */
  collection?: string;
  size: number;
  slot: number;
  internal_edges: number;
  /** The tail only: how many communities it holds. */
  communities?: number;
  /** How many members pass the request's Type and Status filters; absent without a filter. */
  matching?: number;
}

/** An undirected edge between two elements, each a concept id or a cluster id. */
export interface ClusterEdge {
  source: string;
  target: string;
  /** How many links it stands for. */
  weight: number;
}

/** An unfolded cluster: `shown` of its `total` members are drawn. */
export interface ClusterUnfold {
  id: string;
  label: string;
  shown: number;
  total: number;
  /** The cluster's colour slot and dominant Map, as it was folded. */
  slot: number;
  collection?: string;
  /** The `shown` members drawn, as positions in the response's `nodes`: the ring that folds it frames them. */
  members: number[];
}

/** The link graph projected onto its communities (`GET .../graph/clusters`). */
export interface ClusterGraph {
  /** `nodes` at or below `threshold` visible concepts in scope: `nodes` and `edges` are the flat graph. */
  mode: "nodes" | "clusters";
  threshold: number;
  clusters: GraphCluster[];
  nodes: GraphNode[];
  edges: ClusterEdge[];
  unfolded: ClusterUnfold[];
  /** Requested unfolds the server could not honour: unknown ids, or no room. */
  dropped_unfolds: string[];
  communities: SnapshotCommunity[];
  total_nodes: number;
  total_edges: number;
  truncated?: boolean;
  /** The concepts of the whole KB (folded or not) that pass the request's filters; absent without one. */
  matching?: number;
}

export interface OutlineEntry {
  level: number;
  title: string;
  bytes: number;
}

/** One edge to or from a page of another KB. `state` is how the server
 *  resolved it for this caller (absent on an incoming edge: it is resolved);
 *  `unresolved` is one value for every reason, so it never says why. */
export interface CrossEdge {
  direction: "out" | "in";
  kb: string;
  id: string;
  state?: "resolved" | "missing" | "unresolved" | "out_of_scope";
}

/** GET /kbs/{kb}/graph/external: the cross-KB edges of the pages drawn. */
export interface ExternalEdges {
  edges: (CrossEdge & { from: string })[];
  limit: number;
  truncated: boolean;
}

export interface Concept {
  id: string;
  title: string;
  collection: string;
  frontmatter: Record<string, unknown>;
  body: string;
  body_bytes: number;
  outline: OutlineEntry[];
  content_hash: string;
  outbound: string[];
  inbound: string[];
  broken: string[];
  /** The edges to and from pages of other KBs, as the caller may know them;
   *  absent from a server that predates them. */
  cross?: CrossEdge[];
  /** Skills, agents and hooks that reference this concept explicitly; absent
   *  for a principal that cannot see the whole KB. */
  used_by?: { kind: string; name: string }[];
  /** The visible concepts this one replaced (they name it as superseded_by). */
  supersedes?: string[];
  /** The concept that replaced this one; "" when none, or when the caller cannot see it. */
  superseded_by?: string;
}

/** A lint finding is a problem (D947): there is no severity to carry. */
export interface LintFinding {
  path: string;
  concept?: string;
  check: string;
  message: string;
  /** Who acts on it (D365): the background repair, or the doctor session. */
  handler?: "auto" | "doctor";
}

export interface LintReport {
  findings: LintFinding[];
  count: number;
  by_check: Record<string, number>;
  /** Set while more findings follow this page; `count` is the total across pages. */
  next_cursor?: string;
}

/** GET /kbs/{kb}/search: the search tool's own response. */
export interface SearchHit {
  id: string;
  title?: string;
  snippet?: string;
  score: number;
  /** The page's status is archived (D322); a default search leaves these out. */
  archived?: boolean;
  /** The page's frontmatter type and status; absent when empty. */
  type?: string;
  status?: string;
}
export interface SearchResponse {
  query: string;
  count: number;
  /** null when nothing matched. */
  results: SearchHit[] | null;
  /** Nothing live matched, so the hits are archived pages (D322). */
  archived_fallback?: boolean;
}

/** GET /kbs/{kb}/retired (D820): what the KB retired, where it went and why. */
export interface RetiredConcept {
  id: string;
  title?: string;
  status: string;
  map?: string;
  timestamp?: string;
  /** Omitted when the caller cannot see the successor. */
  superseded_by?: string;
  superseded_by_title?: string;
  supersede_reason?: string;
  /** From the root log: absent for a status set by hand. */
  retired_at?: string;
  from?: string;
  reason?: string;
}
export interface RetiredMap {
  name: string;
  title?: string;
  kind: string;
  archive: boolean;
  retired: number;
  total: number;
}
export interface RetiredJournal {
  name: string;
  title?: string;
  harvest_after?: number;
  waiting: number;
  archived: number;
}
export interface RetiredResponse {
  concepts: RetiredConcept[];
  maps: RetiredMap[];
  journals: RetiredJournal[];
}

/** GET /kbs/{kb}/changes: changes_since's own response. */
export interface ConceptChange {
  id: string;
  change: string;
  last_at: string;
  /** The newest change in the window that was not the server's upkeep:
   *  when the content last changed. Absent when only upkeep touched it. */
  last_edit_at?: string;
  /** The author of the commit the row's time belongs to; absent on an older server. */
  last_author?: string;
  /** The token of the commit `last_author` belongs to; absent when it has none, and on an older server. */
  last_token?: string;
  /** Created inside the window, whatever its newest change was. */
  added?: boolean;
  authors?: string[];
  /** The tokens that wrote in the window, distinct, newest first, at most 8. */
  tokens?: string[];
  ops?: string[];
  reasons?: string[];
  /** Run ids of the `Surveyor-Run` trailers of the window's commits that touched it, newest first; absent when none (a self-declared hint). */
  surveyor_runs?: string[];
}
export interface ChangesResponse {
  since: string;
  commit_count: number;
  /** Per UTC day, the concept changes the caller can see: `work` and, when present, `upkeep`. */
  changes_by_day?: Record<string, { work: number; upkeep?: number }>;
  truncated?: boolean;
  concepts: ConceptChange[];
}

/** GET /kbs/{kb}/work: work_list for the caller (D302). */
export interface WorkItem {
  text: string;
  section?: string;
  line: number;
}
export interface WorkEntry {
  id: string;
  title?: string;
  type?: string;
  map?: string;
  status?: string;
  open_phase: boolean;
  /** Why a concept is work when its status does not say so. */
  reason?: "contradiction" | "gap" | "review";
  timestamp?: string;
  age_days?: number;
  stale: boolean;
  items: WorkItem[];
  /** The frontmatter values asked for with fields. */
  fields?: Record<string, string>;
}
export interface WorkResponse {
  total: number;
  open_concepts: number;
  by_status: Record<string, number>;
  by_reason?: Record<string, number>;
  by_map: Record<string, number>;
  open_items: number;
  entries: WorkEntry[];
  next_offset?: number;
}

/**
 * GET /kbs/{kb}/dashboards: the KB's dashboards (D2380). A caller
 * that cannot read the whole KB gets names only: every other field is optional.
 */
export interface DashboardListEntry {
  name: string;
  title?: string;
  widgets?: number;
  hash?: string;
  error?: string;
}
export interface DashboardList {
  dashboards: DashboardListEntry[];
}

/** One row of a resolved widget: the work entry shape, trimmed. */
export interface DashboardEntry {
  id: string;
  /** A cross-KB links entry that resolved: the name of the KB the page belongs to. */
  kb?: string;
  title?: string;
  type?: string;
  map?: string;
  status?: string;
  state?: string;
  reason?: string;
  age_days?: number;
  stale?: boolean;
  items?: WorkItem[];
  item_count?: number;
  fields?: Record<string, string>;
}
export interface DashboardGroup {
  key: string;
  total: number;
  entries?: DashboardEntry[];
}
/**
 * A widget with what it resolved to. A caller without whole-KB read gets the
 * structural keys and the resolved data only: the author strings (title,
 * text, filter, group_by...) are absent, so nothing but id and type is certain.
 */
export interface DashboardWidget {
  id: string;
  type?: string;
  title?: string;
  icon?: string;
  accent?: string;
  width?: number;
  source?: string;
  group_by?: string;
  columns?: string[];
  sort?: string;
  limit?: number;
  text?: string;
  date_field?: string;
  horizon_days?: number;
  show?: string;
  /** Why this widget cannot draw; its neighbours still do. */
  error?: string;
  entries?: DashboardEntry[];
  groups?: DashboardGroup[];
  total: number;
}
/** GET /kbs/{kb}/dashboards/{name}; a name with no file is empty, hash "". */
export interface DashboardResolved {
  name: string;
  hash?: string;
  title?: string;
  description?: string;
  widgets: DashboardWidget[];
}

/** GET /kbs/{kb}/status: the parts of kb_status the Atlas reads. The home reads
 *  open_gaps, search_misses and stale_count (omitted by the server when empty);
 *  the top bar's sync indicator reads the replication facts. */
export interface KBStatus {
  open_gaps?: {
    total: number;
    by_kind?: Record<string, number>;
    recent?: { id: string; title?: string; kind?: string; subjects?: string[] }[];
  };
  /** resolved: the same search now finds something (D319); sorted last. */
  search_misses?: { query: string; count: number; last_seen?: string; resolved?: boolean }[];
  stale_count?: number;
  /** Replication facts (D145). Absent from an older server. */
  has_remote?: boolean;
  /** `origin`, credentials already redacted by the server. */
  remote_url?: string;
  /** disabled | no_remote | clean | pending | failed | degraded. */
  push_state?: string;
  push_last_error?: string;
  /** null: no trustworthy remote-tracking comparison exists. */
  unpushed_commits?: number | null;
  /** As of the last fetch; null when unknown. */
  behind_commits?: number | null;
  /** In-process: null until the next push after a server restart (D713). */
  last_push_at?: string | null;
  last_sync_in_at?: string | null;
  /** Checked-out branch ("" on a detached HEAD); absent for a KB that is not a repository. */
  branch?: string;
  /** Where the canonical branch comes from: an opaque string, printed as received. */
  branch_source?: string;
}

/** GET /kbs/{kb}/maintenance/review (D704): the doctor's agenda beyond lint. */
export interface ReviewItem {
  kind: string;
  concepts: string[];
  evidence: string;
  suggested_action: string;
  term?: string;
  template_slug?: string;
  weight: number;
}
export interface MaintenanceReview {
  items: ReviewItem[];
}

/**
 * GET /kbs/{kb}/components (D1901): the registry's expected components that
 * name the KB plus the live ones it does not. Read-only. Types are hand-written
 * until the generated schema lands.
 */
export type SurveyorState = "idle" | "running" | "waiting" | "budget_exhausted" | "stopped";
export type ComponentState = "up" | "degraded" | "silent" | "starting" | "undeclared";
export interface SurveyorBudget {
  profile: string;
  tier?: "small" | "large";
  spent: number;
  limit: number;
}
export interface ReplicaRow {
  id: string;
  version?: string;
  protocol: number;
  protocol_skew: string;
  kind_declared: boolean;
  tasks: { kind: string; interval_seconds: number }[];
  state: SurveyorState;
  last_beat_at: string;
  interval_seconds: number;
  last_run?: { at: string; units_done: number; tokens_spent: number; commits: number };
  budgets: SurveyorBudget[];
  next_window_at?: string;
}
export interface ComponentRun {
  run_id: string;
  replica: string;
  task: string;
  kb: string;
  started_at: string;
  duration_ms: number;
  outcome: string;
  error?: string;
  tokens_spent: number;
  received_at: string;
}
/** An alarm with no `kb` carries a code and a time only: source and detail may be blank. */
export interface ComponentAlarm {
  code: string;
  kb?: string;
  source?: string;
  since?: string;
  detail?: string;
  received_at?: string;
  origin: "reported" | "server";
}
export interface ComponentRow {
  kind: string;
  name: string;
  state: ComponentState;
  declared: boolean;
  kind_declared: boolean;
  replicas: ReplicaRow[];
  min_replicas: number;
  last_seen_at: string | null;
  kbs: string[];
  runs: ComponentRun[];
  alarms: ComponentAlarm[];
}
export interface ComponentsResponse {
  protocol: number;
  min_protocol: number;
  server: { version: string; started_at: string; now?: string };
  components: ComponentRow[];
}

/** One daily counter of GET /kbs/{kb}/surveyor-history: runs of one task and outcome on one UTC day. */
export interface SurveyorHistoryRow {
  day: string;
  perimeter: string;
  task: string;
  outcome: string;
  runs: number;
  tokens: number;
  duration_ms: number;
}
/** The server's persisted daily Surveyor counters for one KB; `first_day` is the oldest day it holds for this KB. */
export interface SurveyorHistoryResponse {
  retention_days: number;
  persisted: boolean;
  first_day: string | null;
  now: string;
  days: SurveyorHistoryRow[];
}

/**
 * GET /feedback/candidates (D1925): what a Surveyor noticed that a person would
 * report. A closed vocabulary (a kind, a tool name, a short code, counts), never
 * a tool's text; `first_at`/`last_at` are the server's stamps.
 */
export interface ReportCandidate {
  id: string;
  kind: string;
  surveyor: string;
  kb?: string;
  tool?: string;
  code: string;
  count: number;
  first_at: string;
  last_at: string;
}
export interface ReportCandidateList {
  candidates: ReportCandidate[];
  destination: string;
}
/** GET /feedback/candidates/draft?id=: a redacted draft and the URL that files it. Nothing is sent. */
export interface ReportDraft {
  title: string;
  body: string;
  kind: string;
  url: string;
  /** Empty unless the destination is GitHub. */
  search_url?: string;
  /** False: the URL carries the title only and the body is pasted by hand. */
  body_in_url: boolean;
  destination: string;
}

/** GET /kbs/{kb}/feeds: Sources whose last poll failed (any shape that writes `feed_error`). */
export interface FeedRow {
  id: string;
  title?: string;
  source_shape?: string;
  recipe?: string;
  feed_checked_at?: string;
  feed_error: string;
}
export interface FeedList {
  feeds: FeedRow[];
  total: number;
}

/** The two dates of GET /kbs/{kb}/maintenance/summary the Health line reads. */
export interface MaintenanceSummary {
  last_doctor?: string;
  next_doctor?: string;
  maintenance?: MaintenanceInfo;
}
/**
 * Who repairs the KB. `since` is when the server first read this state, not
 * when the state began: never worded as "since" without saying so.
 */
export interface MaintenanceInfo {
  repair: { owner: "server" | "surveyor"; state: "server" | "surveyor" | "fallback"; by?: string; since?: string };
}

/** GET /kbs/{kb}/checks: every lint check the server runs (D365). */
export interface CheckCatalog {
  categories: string[];
  checks: {
    name: string;
    category: string;
    fixable: boolean;
    auto: boolean;
    /** False when the check cannot run on this KB (D371): `reason` says why, and a zero would not mean clean. */
    active?: boolean;
    reason?: string;
  }[];
}

/** One sops-encrypted value: the ciphertext and what the browser needs to open it. */
export interface SecretEntry {
  /** RFC 6901 pointer, list indices included. */
  pointer: string;
  /** The additional data sops authenticated the value with. */
  aad_path: string;
  /** The raw ENC[AES256_GCM,...] string. */
  enc: string;
  referenced_by: string[];
}

export interface SecretFile {
  path: string;
  entries: SecretEntry[];
  recipients: string[];
  age_stanzas: string[];
  lastmodified?: string;
  source_of: string[];
  error?: string;
}

export interface SecretList {
  files: SecretFile[];
  /** The secrets kind's descriptor (D864); absent from a server that predates it. */
  kind?: KindInfo;
}

/** One key of GET /kbs/{kb}/placeholders: a {{repo:key}} or {{path:key}}
 *  placeholder the KB declares in paths.yaml (D263) and/or cites. */
export interface PlaceholderKey {
  kind: "repo" | "path";
  key: string;
  /** Declaration fields, present only when `declared`. `remote` is a repo
   *  key's normalized "host/owner/name". */
  description?: string;
  default?: string;
  remote?: string;
  /** paths.yaml declares the key. Always false for a caller that cannot see
   *  the whole KB: the registry is withheld from it. */
  declared: boolean;
  /** Concepts (ids) the caller can see that cite the key, sorted. */
  concepts: string[];
  /** Artifacts ("kind/name") citing the key, sorted; empty for a caller that
   *  cannot see the whole KB. */
  artifacts: string[];
  /** Other KBs the caller sees whole that declare the same key with a
   *  different default. Omitted when there is none. */
  conflicts?: { kb: string; default: string }[];
}

/** GET /kbs/{kb}/placeholders: sorted by kind, then key. Declared keys that
 *  nothing cites are listed with empty `concepts` and `artifacts`. */
export interface PlaceholderList {
  /** paths.yaml exists (and the caller may read it). */
  registry: boolean;
  keys: PlaceholderKey[];
}

/** One Map or Journal contract, as the map_list tool returns it. */
export interface MapContract {
  name: string;
  title?: string;
  kind?: string;
  /** Derived from concept_types (D907): "strict" when the Map lists types,
   *  "flexible" otherwise. Not a key of _map.md. */
  ontology_mode?: string;
  concept_types?: string[];
  /** Whole-KB callers only (0 otherwise). */
  expanded_concepts: number;
  /** Effective stale_open threshold in days (D346). */
  stale_after?: number;
  /** stale_after is the default for the map's kind, not set in _map.md. */
  stale_after_defaulted?: boolean;
  /** Allowed values per frontmatter field (D343), keyed by concept type, `*`
   *  for every type (D907): a type's list replaces the `*` one for that type. */
  field_values?: Record<string, Record<string, string[]>>;
  /** The rest of the _map.md contract, as map_list returns it; every key is
   *  omitted when the contract does not set it. */
  description?: string;
  /** Required fields keyed by concept type, `*` for every type (D907). */
  required_fields?: Record<string, string[]>;
  forbidden_fields?: string[];
  /** Declared templates bind every page to one of them (D371, D907). */
  templates?: string[];
  default_template?: string;
  open_field?: string;
  open_statuses?: string[];
  open_markers?: string[];
  /** A journal's effective harvest_after in days (D322). */
  harvest_after?: number;
  harvest_after_defaulted?: boolean;
  promote_to?: string;
  procedure_headings?: string[];
  /** This Map defines the KB's terms. */
  glossary?: boolean;
  work_map?: string;
  /** "generated": the server maintains the concept list in index.md. */
  index?: string;
  /** Canonical value -> the synonyms the server treats as it. */
  value_synonyms?: Record<string, string[]>;
  /** Substrings no page title here may carry (D315). */
  forbidden_title_terms?: string[];
  /** Removed keys the descriptor still carries (D907): they take no part in
   *  the contract, and kb_repair drops them. */
  legacy_keys?: string[];
  /** Entries of _map.md the server tolerated but could not read. */
  malformed?: { key: string; reason: string }[];
}

/** GET /kbs/{kb}/maps. */
export interface MapList {
  maps: MapContract[];
}

/** One commit that changed a concept (GET /kbs/{kb}/history), newest first,
 *  following renames. */
export interface ConceptRevision {
  sha: string;
  /** RFC3339, UTC. */
  at: string;
  author: string;
  /** The token that made the write; absent when the commit records none. */
  token?: string;
  subject: string;
  /** The file's path at that commit. */
  path: string;
  agent?: string;
  moved_to?: string;
  moved_from?: string;
  reason?: string;
  accepted_findings?: string[];
}

/** GET /kbs/{kb}/history?id=&limit=. `note` is "no git history" when the KB
 *  keeps none (then `revisions` is empty). */
export interface ConceptHistory {
  id: string;
  revisions: ConceptRevision[];
  truncated: boolean;
  note?: string;
}

/** One end of a diff span: the revision the text was read at. */
export interface DiffRevision {
  sha: string;
  at: string;
  author: string;
  subject: string;
}

/** One file of a concept diff. */
export interface DiffFile {
  path: string;
  status: "added" | "modified" | "deleted" | "renamed";
  old_path?: string;
  before: string;
  after: string;
  truncated: boolean;
  binary: boolean;
}

/** GET /kbs/{kb}/diff?id=&from=&to=: the concept's text before and after a
 *  time span (D2436); the client computes the line diff. */
export interface ConceptDiff {
  id: string;
  path: string;
  from: string;
  to: string;
  base: DiffRevision | null;
  head: DiffRevision | null;
  commits: number;
  /** Every file of the concept that changed in the span, its main file first:
   *  an expanded concept is a directory (index.md, satellites, assets). */
  files: DiffFile[];
  truncated: boolean;
  note?: string;
}

/** GET /kbs/{kb}/journal?n=: the last n entries of the root log.md, as
 *  markdown ("" when there are none). Whole-KB callers only. */
export interface JournalTail {
  text: string;
}

/** One Source concept of the ledger (GET /kbs/{kb}/sources), oldest first. */
export interface SourceEntry {
  id: string;
  title?: string;
  source_kind?: string;
  /** "pending", "ingested" or "skipped". */
  ingest_status: string;
  timestamp?: string;
  /** How many visible concepts cite it in their provenance. */
  cited_by: number;
  cited_by_ids: string[];
}

/** GET /kbs/{kb}/sources?status=&limit= (status: pending by default, or "*"). */
export interface SourceList {
  sources: SourceEntry[];
}

/** One non-Markdown file of an expanded concept. */
export interface AssetEntry {
  /** Relative to the concept's folder. */
  path: string;
  size: number;
  sha256: string;
  executable: boolean;
  /** Over the asset size limit: listed, but neither readable nor writable. */
  oversized?: boolean;
}

/** GET /kbs/{kb}/assets?id=: 400 for a concept that is not expanded. */
export interface AssetList {
  id: string;
  assets: AssetEntry[];
}

/** Which layer set a setting's effective value (D743). */
export type SettingOrigin = "default" | "file" | "env" | "flag" | "kb";

export interface SettingEntry {
  key: string;
  /** Redacted by the server for a secret: "(set)" or "(unset)". */
  value: unknown;
  origin: SettingOrigin;
  description: string;
  default: string;
  /** The schema's kind of value, and the accepted values in free text. */
  type?: string;
  values?: string;
  env?: string;
  flag?: string;
  restart?: boolean;
  secret?: boolean;
}

export interface SettingsKB {
  name: string;
  entries: SettingEntry[];
  /** The KB's settings in force as its settings.yaml, commented by the schema (D818). */
  yaml?: string;
}

export interface SettingsView {
  version: string;
  latest_version?: string;
  update_channel?: string;
  server: SettingEntry[];
  /** The server's configuration in force as one commented YAML file (D818). */
  server_yaml?: string;
  kbs: SettingsKB[];
  /** The viewer's own clients, as each machine last reported them (D818). */
  clients?: SettingsClient[];
  /** What a client can set, every key at its default: shown until a client reports. */
  client_template?: { entries: SettingEntry[]; yaml?: string };
  /** The surveyors whose whole perimeter the viewer sees, as each last reported (D1259). */
  surveyors?: SettingsSurveyor[];
  /** What a surveyor can set, every key at its default: shown until a surveyor reports. */
  surveyor_template?: { entries: SettingEntry[] };
}

/** GET /extensions (D1938): a plugin's approved views and apps, and the installed plugins (the operator's). */
export interface ExtensionColumn { key: string; label: string; format: string }
export interface ExtensionView {
  plugin: string;
  name: string;
  title: string;
  description: string;
  icon: string;
  scope: "kb" | "global";
  source: { route: string; query?: Record<string, string>; items?: string };
  renderer: "table" | "list" | "stats" | "keyvalue";
  columns: ExtensionColumn[];
  limit: number;
}
export interface ExtensionApp { plugin: string; name: string; title: string; description: string; icon: string; url: string }
/** One component's copy of a plugin. Everything past `digest` is additive: an older server omits it. */
export interface ExtensionComponent {
  component: string;
  state: string;
  digest: string;
  /** The Compass that reported it (the Compass plugins report decision); absent for the other components. */
  machine?: string;
  /** The version this component holds; it can differ from the plugin's first row. */
  version?: string;
  /** Full digests of the installed and the approved tree. */
  installed?: string;
  approved?: string;
  /** The source, credentials redacted. */
  source?: string;
  /**
   * What a Compass knows of the source: a newer version tag or commit, and when the source last answered. All absent
   * is unknown (an older client, a check off or failing), never "up to date".
   */
  newer_version?: string;
  newer_commit?: string;
  source_checked_at?: string;
  /** What the plugin adds here, a count per extension point. */
  contributions?: Record<string, number>;
  /** The kinds of permission the manifest declares (kb, net, files, env): names, never values. */
  permissions?: string[];
}
export interface ExtensionPlugin {
  name: string;
  version: string;
  display_name: string;
  /** The manifest's one-line description. */
  description?: string;
  components: ExtensionComponent[];
}
/** A plugin's own Atlas page: plugin code, framed sandboxed on an opaque origin (uiapi_pluginpage.go). */
export interface ExtensionPage { plugin: string; title: string; description?: string }
/** GET /plugins/<plugin>/page: a short-lived capability URL of the page's entry document. */
export interface PluginPageURL { plugin: string; url: string; expires_at: string }
export interface Extensions {
  views: ExtensionView[];
  apps: ExtensionApp[];
  plugins: ExtensionPlugin[];
  /** The plugin pages the Atlas frames: an older server omits it. */
  pages?: ExtensionPage[];
  /** The components whose plugins the list holds: an older server omits it. */
  reported?: string[];
}

/** One surveyor perimeter's settings: a report shared by its replicas, no secret in it. */
export interface SettingsSurveyor {
  perimeter: string;
  version?: string;
  replicas: number;
  kbs: string[];
  entries: SettingEntry[];
  received_at: string;
}

/** One machine's client settings, reported by its last sync (D818). */
export interface SettingsClient {
  machine: string;
  version: string;
  server_url: string;
  entries: SettingEntry[];
  /** The machine's .cartographer.yaml as it is on disk; "" when it has none. */
  yaml: string;
  received_at: string;
  /** The connected agent clients (absent from an older client). */
  providers?: ClientProvider[];
  /** The placeholder keys the last sync met, as they resolve on the machine. */
  placeholders?: ClientPlaceholder[];
}

/** One connected agent client of a machine (D818). */
export interface ClientProvider {
  name: string;
  /** "provider": every KB under the home directory; "workspace": per bound folder. */
  scope: string;
  /** The client's global MCP entry (D737): the local stdio "bridge" that scopes a
   *  session to its folder's KBs, or the "http" server URL. */
  entry?: "bridge" | "http";
  /** "workspace" when a session sees only its folder's KBs (bridge), else "none". */
  isolation?: "workspace" | "none";
  workspaces?: { path: string; remote?: string; kbs: string[] }[];
}

/** One placeholder key as it resolves on a machine (`cartographer paths list`). */
export interface ClientPlaceholder {
  key: string;
  kbs?: string[];
  path?: string;
  reason?: string;
  description?: string;
  ignored?: boolean;
}

/** One Service concept (GET /kbs/{kb}/services), filtered to what the caller sees. */
export interface ServiceEntry {
  id: string;
  title?: string;
  status?: string;
}

export interface ServiceList {
  services: ServiceEntry[];
}

/** One open git rebase conflict (GET /kbs/{kb}/conflicts, conflicts_list). Whole-KB callers only. */
export interface GitConflict {
  /** The concept id, or the git path of a reserved file (kind "reserved"). */
  concept_id: string;
  path: string;
  kind?: string;
  files?: string[];
  detected_at?: string;
  resolution_strategy?: string;
}

/** One audit entry (GET /kbs/{kb}/audit). Admin only. */
export interface AuditEntry {
  at: string;
  phase?: string;
  principal?: string;
  transport?: string;
  tool: string;
  read_only?: boolean;
  resources?: Record<string, string>;
  outcome: string;
  duration_ms?: number;
  commit_sha?: string;
}

export interface AuditLog {
  /** False when the server keeps no audit log. */
  enabled: boolean;
  state?: string;
  entries: AuditEntry[];
}

/** One KB rule of the caller's policy (GET /whoami). Absent maps = every map. */
export interface WhoamiRule {
  kb: string;
  write: boolean;
  maps?: string[];
  journals?: string[];
  types?: string[];
  /** "r" for a rule that withholds the artifact write tools. */
  artifacts?: string;
}

/** GET /whoami: the principal behind the request and its scopes. */
export interface Whoami {
  id: string;
  admin: boolean;
  permissions: WhoamiRule[];
}

/** One release in GET /releases, newest first (D862). `body` is the release's
 *  changelog as Markdown, untrusted: it is rendered only through Markdown. */
export interface ReleaseEntry {
  version: string;
  name?: string;
  url: string;
  published_at: string;
  body: string;
  /** The server cut the body: the full text is at `url`. */
  truncated: boolean;
  prerelease: boolean;
  /** This is the release the server runs. */
  current: boolean;
}

/** GET /releases: the release history behind the version at the foot of the rail. */
export interface ReleasesView {
  current: string;
  /** A newer release than `current`, as /health reports it. */
  latest?: string;
  channel?: string;
  /** How to upgrade, when a newer release is known and the channel names a command. */
  upgrade_command?: string;
  releases: ReleaseEntry[];
  /** A refresh failed: this is the last good list. */
  stale?: boolean;
  /** No list: the update check is off on this server, or GitHub could not be reached. */
  unavailable?: "disabled" | "unreachable";
  /** The human-facing release list on GitHub, always present. */
  releases_url: string;
}

/** GET /branding (the Atlas branding decision): what a branding plugin gives the Atlas; a name is empty when not declared. */
export interface Branding {
  company: string;
  logo_light: string;
  logo_dark: string;
  version: string;
}

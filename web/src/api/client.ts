import { setServerNow } from "../lib/serverclock";
import type {
  ExternalEdges,
  ConceptDiff,
  Artifact,
  ArtifactList,
  SecretList,
  AssetList,
  ConceptHistory,
  AuditLog,
  GitConflict,
  ServiceList,
  Whoami,
  JournalTail,
  MapList,
  PlaceholderList,
  SourceList,
  SettingsView,
  Concept,
  ClusterGraph,
  GraphSnapshot,
  KBSummary,
  KBMap,
  LintReport,
  Overview,
  ChangesResponse,
  KBStatus,
  MaintenanceReview,
  RetiredResponse,
  SearchResponse,
  WorkResponse,
  DashboardList,
  DashboardResolved,
  CheckCatalog,
  ReleasesView,
  FeedList,
  MaintenanceSummary,
  ComponentsResponse,
  SurveyorHistoryResponse,
  Extensions,
  PluginPageURL,
  Branding,
  ReportCandidateList,
  ReportDraft,
} from "./types";
import {
  LIVE_ORIGIN,
  STATIC_MODE,
  liveHealthURL,
  liveURL,
  resolveSource,
  staticKey,
  staticReleases,
  staticSearch,
  staticURL,
} from "./static";

const BASE = "/api/ui/v1";

/** The public read-only API: the only prefix a plugin view may read (D1938). */
export const PUBLIC_PREFIX = "/api/v1";

/**
 * ApiError carries the server's machine-readable code so a panel can tell a
 * bad request from a missing concept without matching on prose. Status 0 means
 * the request never reached the server (offline, DNS, refused connection) --
 * a distinct state from any answer the server could give.
 */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly field?: string;

  constructor(status: number, code: string, message: string, field?: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.field = field;
  }

  get isUnauthorized(): boolean {
    return this.status === 401;
  }

  get isNotFound(): boolean {
    return this.status === 404;
  }

  get isOffline(): boolean {
    return this.status === 0;
  }
}

/**
 * The bearer token lives in this module and nowhere else.
 *
 * In memory by default. "Remember for this tab" opts into sessionStorage,
 * which dies with the tab. localStorage is never used and the token never
 * reaches a URL, a log line or an error body: a token in any of those outlives
 * the session that was given it.
 */
const SESSION_KEY = "cartographer.token";
let token: string | null = null;

export function setToken(value: string | null, remember = false): void {
  token = value;
  if (!remember) return;
  try {
    if (value === null) sessionStorage.removeItem(SESSION_KEY);
    else sessionStorage.setItem(SESSION_KEY, value);
  } catch {
    // A browser with storage disabled keeps the in-memory token; the only
    // cost is retyping it after a reload.
  }
}

/** Picks up a token remembered for this tab. An in-memory token wins: the
 *  boot after a sign-in without "remember" runs this too, and replacing the
 *  token just typed with an empty tab store signed every such user straight
 *  back out (D228). */
export function restoreToken(): string | null {
  if (token) return token;
  try {
    token = sessionStorage.getItem(SESSION_KEY);
  } catch {
    token = null;
  }
  return token;
}

export function hasToken(): boolean {
  return token !== null && token !== "";
}

export function clearToken(): void {
  token = null;
  try {
    sessionStorage.removeItem(SESSION_KEY);
  } catch {
    // Nothing to clear.
  }
}

/** The server's version, from the unauthenticated /health beside /ui/; null
 *  when it cannot be read, which the page simply leaves out. */
export async function fetchServerVersion(signal?: AbortSignal): Promise<string | null> {
  try {
    const live = STATIC_MODE && LIVE_ORIGIN && (await resolveSource()) === "live";
    const response = await fetch(
      live
        ? liveHealthURL()
        : STATIC_MODE
          ? staticURL("health")
          : new URL("../health", new URL(import.meta.env.BASE_URL, window.location.href)).pathname,
      {
        headers: { Accept: "application/json" },
        signal,
      },
    );
    if (!response.ok) return null;
    const body = (await response.json()) as { version?: unknown };
    return typeof body.version === "string" && body.version ? body.version : null;
  } catch {
    return null;
  }
}

async function get<T>(path: string, signal?: AbortSignal, base: string = BASE): Promise<T> {
  // The static demo has no public API: a view's source is a 404 there.
  if (STATIC_MODE && base !== BASE) throw new ApiError(404, "not_found", "not found");
  // Decided once per page load, before the first read (D800).
  const live = STATIC_MODE && LIVE_ORIGIN !== "" && (await resolveSource()) === "live";
  if (STATIC_MODE && !live) {
    const found = await staticSearch(path);
    if (found) return found as T;
  }
  const headers: Record<string, string> = { Accept: "application/json" };
  if (token) headers.Authorization = `Bearer ${token}`;

  let response: Response;
  try {
    // same-origin: a proxy session cookie (SSO in front of the UI) must reach the API;
    // never cross-origin, so no third party sees it.
    const url = live ? liveURL(path) : STATIC_MODE ? staticURL(staticKey(path)) : base + path;
    response = await fetch(url, { headers, signal, credentials: "same-origin" });
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    throw new ApiError(0, "offline", "Meridian is unreachable");
  }

  if (!response.ok) {
    let code = "error";
    let message = `request failed with status ${response.status}`;
    let field: string | undefined;
    try {
      const body = (await response.json()) as { error?: { code?: string; message?: string; field?: string } };
      if (body.error) {
        code = body.error.code ?? code;
        message = body.error.message ?? message;
        field = body.error.field;
      }
    } catch {
      // A non-JSON body (a proxy's error page) keeps the generic message.
    }
    throw new ApiError(response.status, code, message, field);
  }
  return (await response.json()) as T;
}

/**
 * An optional leg of a fetch: a failure is `null`, except an abort, which is
 * rethrown so the caller never writes the result of a request it cancelled.
 */
export function optional<T>(p: Promise<T>): Promise<T | null> {
  return p.catch((err: unknown) => {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    return null;
  });
}

export function fetchKBs(signal?: AbortSignal): Promise<{ kbs: KBSummary[] }> {
  return get<{ kbs: KBSummary[] }>("/kbs", signal);
}

export function fetchKBMap(signal?: AbortSignal): Promise<KBMap> {
  return get<KBMap>("/kb-map", signal);
}

export function fetchOverview(kb: string, signal?: AbortSignal): Promise<Overview> {
  return get<Overview>(`/kbs/${encodeURIComponent(kb)}/overview`, signal);
}

/** The flat view asks for every concept, up to the server's maximum: a large KB
 *  expanded is shown whole, not cut to its best-ranked part. */
export const GRAPH_ALL_NODES = 7500;

export function fetchGraph(kb: string, scope: string | null, signal?: AbortSignal): Promise<GraphSnapshot> {
  const scoped = scope ? `&scope=${encodeURIComponent(scope)}` : "";
  return get<GraphSnapshot>(`/kbs/${encodeURIComponent(kb)}/graph?limit=${GRAPH_ALL_NODES}${scoped}`, signal);
}

/** What a clustered graph request asks for besides the KB. */
export interface ClusterRequest {
  scope: string | null;
  unfold: string[];
  focus: string | null;
  /** The rail's Type and Status chips: the server counts the matches among every member. */
  types?: string[];
  statuses?: string[];
}

export function fetchGraphClusters(kb: string, req: ClusterRequest, signal?: AbortSignal): Promise<ClusterGraph> {
  const params = new URLSearchParams();
  if (req.scope) params.set("scope", req.scope);
  if (req.unfold.length > 0) params.set("unfold", req.unfold.join(","));
  if (req.focus) params.set("focus", req.focus);
  for (const t of req.types ?? []) params.append("type", t);
  for (const s of req.statuses ?? []) params.append("status", s);
  const query = params.toString();
  return get<ClusterGraph>(`/kbs/${encodeURIComponent(kb)}/graph/clusters${query ? `?${query}` : ""}`, signal);
}

export function fetchConcept(kb: string, id: string, signal?: AbortSignal): Promise<Concept> {
  return get<Concept>(`/kbs/${encodeURIComponent(kb)}/concept?id=${encodeURIComponent(id)}`, signal);
}

/** The most findings one lint page holds (the server's own ceiling); demo/export.mjs saves this first request. */
export const LINT_PAGE = 5000;

/**
 * Every finding of the KB, read a page at a time: Health groups and counts them
 * all, but a KB with tens of thousands of findings is not one response.
 */
export async function fetchLint(kb: string, signal?: AbortSignal, concept?: string): Promise<LintReport> {
  const base = `/kbs/${encodeURIComponent(kb)}/lint?limit=${LINT_PAGE}${concept ? `&concept=${encodeURIComponent(concept)}` : ""}`;
  let report = await get<LintReport>(base, signal);
  while (report.next_cursor) {
    const cursor = report.next_cursor;
    const page = await get<LintReport>(`${base}&cursor=${encodeURIComponent(cursor)}`, signal);
    // A cursor that does not move would loop forever: stop with what arrived.
    report = { ...page, findings: [...report.findings, ...page.findings], next_cursor: page.next_cursor === cursor ? undefined : page.next_cursor };
  }
  return report;
}

/**
 * One concept's findings, for the inspector: the server filters them, so a
 * live tick off Health does not read the whole report (#2621). The static
 * export has no per-concept file, so it filters the whole one in the browser.
 */
export async function fetchConceptFindings(kb: string, concept: string, signal?: AbortSignal): Promise<LintReport["findings"]> {
  if (STATIC_MODE) return (await fetchLint(kb, signal)).findings.filter((f) => f.concept === concept);
  return (await fetchLint(kb, signal, concept)).findings;
}

/**
 * The KB map's per-card summary: the lint findings and the page changes of the
 * last week the caller can see. Page changes, not commits: the commit count is a
 * whole-KB figure a partial reader gets as 0, the per-day changes are filtered
 * for it. Each half is kept when the other fails (undefined when it did).
 */
export async function fetchKBPulse(
  kb: string,
  signal?: AbortSignal,
): Promise<{ findings?: number; changes?: number }> {
  const base = `/kbs/${encodeURIComponent(kb)}`;
  const [lint, changes] = await Promise.allSettled([
    get<LintReport>(`${base}/lint?limit=1`, signal),
    get<ChangesResponse>(`${base}/changes?since=7d&limit=1`, signal),
  ]);
  return {
    findings: lint.status === "fulfilled" ? lint.value.count : undefined,
    changes:
      changes.status === "fulfilled"
        ? Object.values(changes.value.changes_by_day ?? {}).reduce((sum, d) => sum + d.work, 0)
        : undefined,
  };
}

/** includeArchived asks for archived pages too; a search leaves them out by default (D820). */
export function fetchSearch(
  kb: string,
  query: string,
  signal?: AbortSignal,
  includeArchived = false,
): Promise<SearchResponse> {
  const archived = includeArchived ? "&include_archived=1" : "";
  return get<SearchResponse>(
    `/kbs/${encodeURIComponent(kb)}/search?q=${encodeURIComponent(query)}&limit=20${archived}`,
    signal,
  );
}

/** What the KB retired, where it went and why (D820). */
export function fetchRetired(kb: string, signal?: AbortSignal): Promise<RetiredResponse> {
  return get<RetiredResponse>(`/kbs/${encodeURIComponent(kb)}/retired`, signal);
}

export function fetchChanges(kb: string, since: string, signal?: AbortSignal): Promise<ChangesResponse> {
  return get<ChangesResponse>(
    `/kbs/${encodeURIComponent(kb)}/changes?since=${encodeURIComponent(since)}&limit=500`,
    signal,
  );
}

/** The caller's open work, up to the route's cap (D302), with the kind of each contradiction. */
export function fetchWork(kb: string, signal?: AbortSignal): Promise<WorkResponse> {
  return get<WorkResponse>(`/kbs/${encodeURIComponent(kb)}/work?limit=200&fields=contradiction_kind`, signal);
}

/** The cross-KB edges of the pages the caller sees, per caller: never part of the cached graph. */
export function fetchExternalEdges(kb: string, scope: string | null, signal?: AbortSignal): Promise<ExternalEdges> {
  const q = scope ? `?scope=${encodeURIComponent(scope)}` : "";
  return get<ExternalEdges>(`/kbs/${encodeURIComponent(kb)}/graph/external${q}`, signal);
}

/** The KB's dashboards: names only for a caller that cannot read the whole KB. */
export function fetchDashboards(kb: string, signal?: AbortSignal): Promise<DashboardList> {
  return get<DashboardList>(`/kbs/${encodeURIComponent(kb)}/dashboards`, signal);
}

/** One dashboard resolved for the caller. */
export function fetchDashboard(kb: string, name: string, signal?: AbortSignal): Promise<DashboardResolved> {
  return get<DashboardResolved>(`/kbs/${encodeURIComponent(kb)}/dashboards/${encodeURIComponent(name)}`, signal);
}

/** Every lint check the server runs, by category (D365). */
export function fetchChecks(kb: string, signal?: AbortSignal): Promise<CheckCatalog> {
  return get<CheckCatalog>(`/kbs/${encodeURIComponent(kb)}/checks`, signal);
}

/** What a doctor session decides beyond lint: kb_review's proposals (D704). */
export function fetchMaintenanceReview(kb: string, signal?: AbortSignal): Promise<MaintenanceReview> {
  return get<MaintenanceReview>(`/kbs/${encodeURIComponent(kb)}/maintenance/review`, signal);
}

/** The components that concern this KB (D1901); 404 for a caller that does not see the whole KB. */
export function fetchComponents(kb: string, signal?: AbortSignal): Promise<ComponentsResponse> {
  return get<ComponentsResponse>(`/kbs/${encodeURIComponent(kb)}/components`, signal).then((res) => {
    setServerNow(res?.server?.now);
    return res;
  });
}

/** The persisted daily Surveyor run counters of the KB; 404 for a caller that does not see the whole KB, or an older server. */
export function fetchSurveyorHistory(kb: string, days: number, signal?: AbortSignal): Promise<SurveyorHistoryResponse> {
  return get<SurveyorHistoryResponse>(`/kbs/${encodeURIComponent(kb)}/surveyor-history?days=${days}`, signal);
}

/**
 * The Surveyors' report candidates the caller may see (D1925); `404 feedback_off`
 * when the operator switched feedback off. Server-wide, not per KB.
 */
export function fetchFeedbackCandidates(signal?: AbortSignal): Promise<ReportCandidateList> {
  return get<ReportCandidateList>("/feedback/candidates", signal);
}

/** A redacted draft of one candidate: a GET, pure computation on the server, nothing stored or sent. */
export function fetchFeedbackDraft(id: string, signal?: AbortSignal): Promise<ReportDraft> {
  return get<ReportDraft>(`/feedback/candidates/draft?id=${encodeURIComponent(id)}`, signal);
}

/** The Sources whose last poll failed, newest check first. */
export function fetchFeeds(kb: string, signal?: AbortSignal): Promise<FeedList> {
  return get<FeedList>(`/kbs/${encodeURIComponent(kb)}/feeds`, signal);
}

/** Last and next doctor run (the rest of the summary is not read by the Atlas). */
export function fetchMaintenanceSummary(kb: string, signal?: AbortSignal): Promise<MaintenanceSummary> {
  return get<MaintenanceSummary>(`/kbs/${encodeURIComponent(kb)}/maintenance/summary`, signal);
}

/** An opaque token that changes whenever the KB's concepts do (D337). */
export function fetchRevision(kb: string, signal?: AbortSignal): Promise<{ revision: string }> {
  return get<{ revision: string }>(`/kbs/${encodeURIComponent(kb)}/revision`, signal);
}

/** When each visible concept entered the KB (its first commit), by id. */
export function fetchBirths(kb: string, signal?: AbortSignal): Promise<{ births: Record<string, string> }> {
  return get<{ births: Record<string, string> }>(`/kbs/${encodeURIComponent(kb)}/births`, signal);
}

export function fetchStatus(kb: string, signal?: AbortSignal): Promise<KBStatus> {
  return get<KBStatus>(`/kbs/${encodeURIComponent(kb)}/status`, signal);
}

export function fetchArtifacts(kb: string, signal?: AbortSignal): Promise<ArtifactList> {
  return get<ArtifactList>(`/kbs/${encodeURIComponent(kb)}/artifacts`, signal);
}

export function fetchArtifact(kb: string, kind: string, name: string, signal?: AbortSignal): Promise<Artifact> {
  return get<Artifact>(
    `/kbs/${encodeURIComponent(kb)}/artifact?kind=${encodeURIComponent(kind)}&name=${encodeURIComponent(name)}`,
    signal,
  );
}

export function fetchSecrets(kb: string, signal?: AbortSignal): Promise<SecretList> {
  return get<SecretList>(`/kbs/${encodeURIComponent(kb)}/secrets`, signal);
}

export function fetchPlaceholders(kb: string, signal?: AbortSignal): Promise<PlaceholderList> {
  return get<PlaceholderList>(`/kbs/${encodeURIComponent(kb)}/placeholders`, signal);
}

export function fetchMaps(kb: string, signal?: AbortSignal): Promise<MapList> {
  return get<MapList>(`/kbs/${encodeURIComponent(kb)}/maps`, signal);
}

export function fetchHistory(kb: string, id: string, signal?: AbortSignal): Promise<ConceptHistory> {
  return get<ConceptHistory>(`/kbs/${encodeURIComponent(kb)}/history?id=${encodeURIComponent(id)}`, signal);
}

/** A concept's text before and after a span, for the Activity diff. */
export function fetchDiff(kb: string, id: string, from: string, to?: string, signal?: AbortSignal): Promise<ConceptDiff> {
  const q = new URLSearchParams({ id, from });
  if (to) q.set("to", to);
  return get<ConceptDiff>(`/kbs/${encodeURIComponent(kb)}/diff?${q}`, signal);
}

export function fetchJournal(kb: string, signal?: AbortSignal): Promise<JournalTail> {
  return get<JournalTail>(`/kbs/${encodeURIComponent(kb)}/journal`, signal);
}

/** The sources registered and not ingested yet: the Work page's "to ingest" column. */
export function fetchPendingSources(kb: string, signal?: AbortSignal): Promise<SourceList> {
  // The server's maximum (source_list caps at 500; its default of 50 would cut
  // the column without saying so).
  return get<SourceList>(`/kbs/${encodeURIComponent(kb)}/sources?status=pending&limit=500`, signal);
}

/** Every registered Source whatever its ingest status (the Settings Surveyor tab counts them); the server caps the list at 500. */
export function fetchAllSources(kb: string, signal?: AbortSignal): Promise<SourceList> {
  return get<SourceList>(`/kbs/${encodeURIComponent(kb)}/sources?status=*&limit=500`, signal);
}

export function fetchAssets(kb: string, id: string, signal?: AbortSignal): Promise<AssetList> {
  return get<AssetList>(`/kbs/${encodeURIComponent(kb)}/assets?id=${encodeURIComponent(id)}`, signal);
}

/** The approved views, apps and plugins; a 404 is "no extensions", any other failure rejects. */
export async function fetchExtensions(signal?: AbortSignal): Promise<Extensions> {
  try {
    const body = await get<Partial<Extensions>>("/extensions", signal);
    const list = <T,>(v: T[] | undefined) => (Array.isArray(v) ? v : []);
    return { views: list(body?.views), apps: list(body?.apps), plugins: list(body?.plugins), pages: list(body?.pages), reported: Array.isArray(body?.reported) ? body.reported : undefined };
  } catch (err) {
    // Only a 404 (an older server, the static demo) means "no extensions"; any other failure is the caller's to ride out.
    if (err instanceof ApiError && err.isNotFound) return { views: [], apps: [], plugins: [] };
    throw err;
  }
}

/** A capability URL for a plugin's sandboxed page; it lives below /ui/plugin-pages/ and nowhere else. */
export async function fetchPluginPage(plugin: string, signal?: AbortSignal): Promise<PluginPageURL> {
  const body = await get<PluginPageURL>(`/plugins/${encodeURIComponent(plugin)}/page`, signal);
  if (typeof body?.url !== "string" || !body.url.startsWith("/ui/plugin-pages/")) throw new ApiError(0, "invalid", "unexpected page URL");
  return body;
}

/** The answer of a relayed plugin tool call: the tool's text, or the text of its failure. */
export type PluginCallAnswer = { result: string } | { error: string };

/**
 * One call of a plugin's atlas=True read-only tool, made by the Atlas for the plugin's page (the page has no
 * network and no credential). The one POST of the UI API; the headers are its CSRF defences, which the server
 * checks. The plugin and the KB come from the Atlas's own state, never from the page.
 */
export async function callPluginTool(
  plugin: string,
  kb: string,
  tool: string,
  args: Record<string, unknown> | undefined,
  signal?: AbortSignal,
  onPartial?: (text: string) => void,
): Promise<PluginCallAnswer> {
  if (STATIC_MODE) throw new ApiError(404, "not_found", "not found");
  // The stream is asked for only by a caller that takes its partials (D-new-plugin-page-stream).
  const accept = onPartial ? `${STREAM_TYPE}, application/json;q=0.9` : "application/json";
  const headers: Record<string, string> = { Accept: accept, "Content-Type": "application/json", "X-Cartographer-Relay": "1" };
  if (token) headers.Authorization = `Bearer ${token}`;
  let response: Response;
  try {
    response = await fetch(`${BASE}/plugins/${encodeURIComponent(plugin)}/call`, {
      method: "POST",
      headers,
      body: JSON.stringify(args === undefined ? { kb, tool } : { kb, tool, args }),
      signal,
      credentials: "same-origin",
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    throw new ApiError(0, "offline", "Meridian is unreachable");
  }
  if (!response.ok) {
    let code = "error";
    let message = `request failed with status ${response.status}`;
    try {
      const body = (await response.json()) as { error?: { code?: string; message?: string } };
      code = body.error?.code ?? code;
      message = body.error?.message ?? message;
    } catch {
      // A non-JSON body keeps the generic message.
    }
    throw new ApiError(response.status, code, message);
  }
  // The server streams only from the first partial on: what came decides, not what was asked for.
  if (onPartial && response.headers.get("Content-Type")?.startsWith(STREAM_TYPE)) {
    return readPluginStream(response, onPartial, signal);
  }
  return (await response.json()) as PluginCallAnswer;
}

const STREAM_TYPE = "application/x-ndjson";
/** The most one partial line of the stream may take. */
const MAX_PARTIAL_LINE = 128 << 10;
/** The last line holds a whole result: 1 MiB of text, each byte at most six characters once JSON-escaped. */
const MAX_FINAL_LINE = (6 << 20) + 64;

/**
 * Reads the relay's stream: `{partial}` lines, then one `{result}` or `{error}`. A bad or oversized line, or an
 * end with no last line, fails the call; `signal` cancels the read, which ends the call on the server.
 */
async function readPluginStream(response: Response, onPartial: (text: string) => void, signal?: AbortSignal): Promise<PluginCallAnswer> {
  const failed = () => new ApiError(0, "error", "request failed");
  const aborted = () => new DOMException("aborted", "AbortError");
  if (!response.body) throw failed();
  const reader = response.body.getReader();
  const cancel = () => void reader.cancel().catch(() => {});
  signal?.addEventListener("abort", cancel);
  const decoder = new TextDecoder();
  let buffer = "";
  try {
    for (;;) {
      if (signal?.aborted) throw aborted();
      const { done, value } = await reader.read();
      if (signal?.aborted) throw aborted(); // a cancelled reader reports a plain end
      if (done) throw failed();
      const lines = (buffer + decoder.decode(value, { stream: true })).split("\n");
      buffer = lines.pop()!;
      for (const line of lines) {
        if (line.length > MAX_FINAL_LINE) throw failed();
        const message = JSON.parse(line) as Record<string, unknown> | null;
        const keys = Object.keys(message ?? {});
        const [key] = keys;
        const text = key ? message![key] : undefined;
        if (keys.length !== 1 || typeof text !== "string") throw failed();
        if (key === "result") return { result: text };
        if (key === "error") return { error: text };
        if (key !== "partial" || line.length > MAX_PARTIAL_LINE) throw failed();
        if (signal?.aborted) throw aborted();
        onPartial(text);
      }
      if (buffer.length > MAX_FINAL_LINE) throw failed();
    }
  } finally {
    signal?.removeEventListener("abort", cancel);
    cancel(); // nothing after the last line is wanted
  }
}

/** The branding the Atlas wears; a 404 is "no branding" (null), any other failure rejects. */
export async function fetchBranding(signal?: AbortSignal): Promise<Branding | null> {
  try {
    return await get<Branding>("/branding", signal);
  } catch (err) {
    if (err instanceof ApiError && err.isNotFound) return null;
    throw err;
  }
}

/** The URL of a branding file; `version` busts the cache when the plugin changes. */
export function brandingURL(file: "branding/logo-light" | "branding/logo-dark", version: string): string {
  return `${BASE}/${file}?v=${encodeURIComponent(version)}`;
}

/**
 * A file read with the bearer token, for a page whose token is in memory: a <link> or <img>
 * cannot send it. A data: URL (the page's CSP allows img-src data:, not blob:).
 */
async function fetchDataURL(url: string, what: string, signal?: AbortSignal): Promise<string> {
  const response = await fetch(url, { headers: token ? { Authorization: `Bearer ${token}` } : {}, signal, credentials: "same-origin" });
  if (!response.ok) throw new ApiError(response.status, "error", `${what}: ${response.status}`);
  const blob = await response.blob();
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(new ApiError(0, "error", `${what} unreadable`));
    reader.readAsDataURL(blob);
  });
}

export function fetchBrandingFile(url: string, signal?: AbortSignal): Promise<string> {
  return fetchDataURL(url, "branding file", signal);
}

/**
 * An image asset of a concept, by its path relative to the concept, as a data: URL. The static demo
 * exports no asset: there it rejects, and the image stays a placeholder.
 */
export function fetchAssetImage(kb: string, id: string, path: string, signal?: AbortSignal): Promise<string> {
  if (STATIC_MODE) return Promise.reject(new ApiError(404, "not_found", "not found"));
  const q = new URLSearchParams({ id, path });
  return fetchDataURL(`${BASE}/kbs/${encodeURIComponent(kb)}/asset?${q}`, "asset", signal);
}

/**
 * A view's data: one GET of the declared route as the Atlas's own principal. The server validated the
 * route at start; it is checked again so a hostile /extensions answer cannot make the Atlas read another URL.
 */
export function fetchViewSource(path: string, signal?: AbortSignal): Promise<unknown> {
  const [route = "", query = ""] = path.split("?", 2);
  const ok =
    route.startsWith(PUBLIC_PREFIX + "/") && !/[:\\\s{}#]|\/\/|\.\.|%2e|%2f|%5c/i.test(route) && !/[#\s]/.test(query);
  if (!ok) return Promise.reject(new ApiError(400, "bad_request", "this view names a route the Atlas does not read"));
  return get<unknown>(path, signal, "");
}

export function fetchSettings(signal?: AbortSignal): Promise<SettingsView> {
  return get<SettingsView>("/settings", signal);
}

export function fetchServices(kb: string, signal?: AbortSignal): Promise<ServiceList> {
  return get<ServiceList>(`/kbs/${encodeURIComponent(kb)}/services`, signal);
}

/** Whole-KB: a narrowed principal gets a 404, which callers leave out of the page. */
export function fetchConflicts(kb: string, signal?: AbortSignal): Promise<GitConflict[]> {
  return get<GitConflict[]>(`/kbs/${encodeURIComponent(kb)}/conflicts`, signal);
}

/** Admin only: any other principal gets a 404. */
export function fetchAudit(kb: string, signal?: AbortSignal): Promise<AuditLog> {
  return get<AuditLog>(`/kbs/${encodeURIComponent(kb)}/audit`, signal);
}

export function fetchWhoami(signal?: AbortSignal): Promise<Whoami> {
  return get<Whoami>("/whoami", signal);
}

/** The release history (D862). The static demo has no server to ask GitHub on
 *  its behalf, so its snapshot answers "disabled" locally; a live demo origin
 *  answers like any server. */
export async function fetchReleases(signal?: AbortSignal): Promise<ReleasesView> {
  if (STATIC_MODE && !(LIVE_ORIGIN !== "" && (await resolveSource()) === "live")) return staticReleases();
  return get<ReleasesView>("/releases", signal);
}

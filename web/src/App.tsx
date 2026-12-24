import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import {
  ApiError,
  clearToken,
  hasToken,
  fetchBirths,
  fetchChecks,
  fetchConcept,
  fetchGraph,
  fetchGraphClusters,
  fetchKBs,
  fetchKBMap,
  fetchArtifacts,
  fetchConceptFindings,
  fetchLint,
  fetchMaps,
  fetchOverview,
  fetchConflicts,
  fetchExternalEdges,
  restoreToken,
  setToken,
} from "./api/client";
import { countForSlug, typesOfSlug } from "./components/TemplateCards";
import { filterReportByMap } from "./lib/health";
import { parseCrossRef, withExternalStubs } from "./lib/crosslink";
import {
  clusterSnapshot,
  clustersAvailable,
  DEFAULT_CLUSTER_THRESHOLD,
  isClusterID,
  unfoldKey,
} from "./lib/clusters";
import type {
  KBMap as KBMapData,
  ArtifactList,
  CheckCatalog,
  ClusterGraph,
  Concept,
  ExternalEdges,
  GitConflict,
  GraphSnapshot,
  KBSummary,
  LintReport,
  MapContract,
  Overview,
} from "./api/types";
import { Artifacts } from "./components/Artifacts";
import { Secrets } from "./components/Secrets";
import { Instructions } from "./components/Instructions";
import { PageTabs } from "./components/Page";
import { MapContractPanel, MAP_PANEL_SLIDE, MAP_PANEL_WIDTH } from "./components/MapContractPanel";
import { Legend } from "./components/Legend";
import { Releases } from "./components/Releases";
import { KBMap } from "./components/KBMap";
import { Settings } from "./components/Settings";
import { AuthPrompt } from "./components/AuthPrompt";
import { CommandPalette } from "./components/CommandPalette";
import { GraphView, type ClusterView } from "./components/GraphView";
import { Inspector } from "./components/Inspector";
import { LeftRail } from "./components/LeftRail";
import { useComponents } from "./components/Surveyors";
import { ExtensionView, useExtensions } from "./components/ExtensionView";
import { PluginPage } from "./components/PluginPage";
import { expectedSilent } from "./lib/health";
import { Sheet, useMediaQuery } from "./components/Sheet";
import { Splitter } from "./components/Splitter";
import { Activity } from "./components/Activity";
import { Work } from "./components/Work";
import { NodeList } from "./components/NodeList";
import { Health } from "./components/Health";
import { Icon } from "./components/Icon";
import { PanelBoundary } from "./components/ErrorBoundary";
import { EmptyState, ErrorState, GraphSeed, ShellSkeleton } from "./components/States";
import { SyncStatusContext, useSyncStatus } from "./lib/syncstatus";
import { TopBar } from "./components/TopBar";
import {
  applyTheme,
  motionMs,
  onSystemThemeChange,
  prefersReducedMotion,
  readTheme,
  useAppliedTheme,
  type Theme,
} from "./lib/theme";
import { initialMotion } from "./lib/graph3d/motion";
import { hasWebGL } from "./lib/webgl";
import { useLiveRevision } from "./lib/live";
import { snapshotCommunities, type Communities } from "./lib/communities";
import {
  ARTIFACT_PANELS,
  artifactPanel,
  pushView,
  viewTitle,
  readViewState,
  replaceView,
  viewStateToSearch,
  type PageFilters,
  type ViewState,
} from "./lib/viewstate";
import {
  inspectorDefault,
  INSPECTOR_MIN,
  clampInspectorWidth,
  inspectorMax,
  readPanel,
  readWidth,
  writePanel,
  writeWidth,
} from "./lib/panels";

type Phase = "booting" | "auth" | "ready";
type SheetName = "nav" | "inspector" | null;

const NO_NODES: GraphSnapshot["nodes"] = [];
const NO_COMMUNITIES: Communities = { rankOf: new Map(), list: [] };

/** Below this width the rail and the inspector become modal sheets. Kept in
 *  step with the max-width: 1023px media queries in the stylesheets. */
const NARROW_QUERY = "(max-width: 1023px)";

/** How long a KB's graph waits for its artifacts before it is drawn without them: long
 *  enough that they are always drawn with it (an artifact arriving after the entrance pops
 *  in, live session), the cap only for a server that does not answer. */
const ARTIFACTS_WAIT_MS = 5000;

export function App() {
  const [phase, setPhase] = useState<Phase>("booting");
  const [authRejected, setAuthRejected] = useState(false);
  const [theme, setTheme] = useState<Theme>(readTheme);
  const [view, setView] = useState<ViewState>(() => readViewState());

  const [kbs, setKBs] = useState<KBSummary[]>([]);
  // Whether the server has /kb-map: an older one answers 404 and the entry stays hidden.
  // The probe's answer is handed to the panel, so opening it does not ask again at once.
  const [kbMapAvailable, setKBMapAvailable] = useState(true);
  // Bumps when the caller changes (a 401, a new token): what one caller read is never kept for the next.
  const [authGen, setAuthGen] = useState(0);
  const [kbMapProbe, setKBMapProbe] = useState<{ map: KBMapData; at: number } | null>(null);
  const [bootError, setBootError] = useState<unknown>(null);

  const [overview, setOverview] = useState<Overview | null>(null);
  const [snapshot, setSnapshot] = useState<GraphSnapshot | null>(null);
  // The clusters and the edges that reach one, when the graph on screen came
  // from the clustered route; `snapshot` holds only its drawn concepts.
  const [clusterGraph, setClusterGraph] = useState<ClusterGraph | null>(null);
  // Each KB's visible concept count, from its overview: what decides whether
  // its graph is clustered.
  const [kbTotals, setKBTotals] = useState<Record<string, number>>({});
  // The KB and Map the snapshot on screen was fetched for: the graph keeps its
  // layout while this holds and starts a fresh one when it changes.
  const [snapshotKey, setSnapshotKey] = useState("");
  // The KB the graph on screen belongs to, for the data effect below (read, never a dependency).
  const snapshotKeyNow = useRef("");
  snapshotKeyNow.current = snapshotKey;
  // The cross-KB edges of the pages drawn, with the KB and Map they were read
  // for: they are per caller, so they are fetched beside the graph and never
  // shown under another KB's (or Map's) name.
  const [external, setExternal] = useState<{ key: string; data: ExternalEdges } | null>(null);
  const [graphError, setGraphError] = useState<unknown>(null);
  const [graphLoading, setGraphLoading] = useState(false);

  const [concept, setConcept] = useState<Concept | null>(null);
  const [conceptError, setConceptError] = useState<unknown>(null);
  const [conceptLoading, setConceptLoading] = useState(false);

  // Held with the KB it was read for: another KB's report is never shown.
  const [lintHeld, setLintHeld] = useState<{ kb: string; report: LintReport } | null>(null);
  const [lintError, setLintError] = useState<unknown>(null);
  const [lintLoading, setLintLoading] = useState(false);
  const [conceptFindings, setConceptFindings] = useState<{ kb: string; concept: string; findings: LintReport["findings"] } | null>(null);
  const [artifacts, setArtifacts] = useState<ArtifactList | null>(null);
  const [artifactsError, setArtifactsError] = useState<unknown>(null);
  const [artifactsLoading, setArtifactsLoading] = useState(false);

  const [typeFilter, setTypeFilter] = useState<Set<string>>(new Set());
  const [statusFilter, setStatusFilter] = useState<Set<string>>(new Set());
  // The graph is the page: navigation and the node list start folded away
  // and open on demand, and the choice is remembered (lib/panels).
  // Above 1200px the page has room for three areas -- navigation, graph,
  // reading (brand kit layout) -- so the rail starts open there; below, the
  // graph keeps the width. A remembered choice wins either way.
  const [railCollapsed, setRailCollapsed] = useState(() =>
    readPanel("rail", !(window.matchMedia?.("(min-width: 1200px)").matches ?? false)),
  );
  // kb_status's knowledge signals for Health; a principal that cannot see
  // the whole KB gets a 404 and those parts are simply absent.
  const [checks, setChecks] = useState<CheckCatalog | null>(null);
  const [conflicts, setConflicts] = useState<GitConflict[] | null>(null);
  // Health's checks have answered (or failed) for the current read.
  const [healthSettled, setHealthSettled] = useState(false);
  // The KB Health's reads above belong to (D704).
  const healthKB = useRef<string | null>(null);
  const [motion, setMotion] = useState(() => initialMotion(readPanel("motion", true), prefersReducedMotion()));
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [preview, setPreview] = useState<string | null>(null);
  const [notice, setNotice] = useState<string>("");
  // The KB the link named is not mounted or not visible: the shell fell back
  // to the first KB and says so (the same words for both, so the notice
  // never tells an unauthorised reader which names exist).
  const [kbFallback, setKbFallback] = useState<string | null>(null);
  // Bumps when "Close panel" is pressed: the boundary clears even when the panel (and KB) did not change.
  const [panelResets, setPanelResets] = useState(0);
  const [offline, setOffline] = useState(false);
  const [reloadKey, setReloadKey] = useState(0);
  const [mapContracts, setMapContracts] = useState<MapContract[]>([]);
  const loadedConcept = useRef<string | null>(null);
  const narrow = useMediaQuery(NARROW_QUERY);
  const [sheet, setSheet] = useState<SheetName>(null);
  // The release history (D862) is a sheet on every viewport, opened from the
  // rail's version; it is not one of the narrow layout's panels, so leaving the narrow layout does not close it.
  const [releasesOpen, setReleasesOpen] = useState(false);

  // The reading panel's width (D239): the viewer's preference, clamped to what
  // the window can hold. A resize re-clamps what is drawn but never the stored
  // value: only a drag or a key rewrites it.
  // 0: no preference yet, so the default follows the window.
  const [inspectorPref, setInspectorPref] = useState(() => readWidth("inspector.width", 0));
  const bodyRef = useRef<HTMLDivElement>(null);
  const mainRef = useRef<HTMLElement>(null);
  // The widest panel its content can use (D281), read off a hidden probe so
  // it follows the reading measure in whatever font the browser picked.
  const readingRef = useRef<HTMLDivElement>(null);
  const [room, setRoom] = useState({ body: 0, rail: 0, reading: 0 });
  useEffect(() => {
    const body = bodyRef.current;
    const main = mainRef.current;
    if (!body || !main) return;
    const measure = () =>
      setRoom({
        body: body.clientWidth,
        rail: body.clientWidth - main.clientWidth,
        reading: readingRef.current?.offsetWidth ?? 0,
      });
    measure();
    window.addEventListener("resize", measure);
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(body);
    observer?.observe(main);
    return () => {
      window.removeEventListener("resize", measure);
      observer?.disconnect();
    };
    // `phase`: the shell, and so these refs, only exist once it is "ready".
  }, [phase, railCollapsed, narrow]);
  // Unmeasured (the first render, or a layout engine that reports no size):
  // draw the preference as is rather than squash it to the minimum.
  const measured = room.body > 0;
  // The Map the Atlas is narrowed to: its contract is docked to the canvas's
  // right edge on a wide screen, above the graph on a narrow one.
  const scopedMap =
    view.panel === "atlas" && view.scope ? (mapContracts.find((m) => m.name === view.scope) ?? null) : null;
  // The docked contract slides out rather than vanishing, so the canvas widens
  // back as smoothly as it narrowed: the Map it showed is kept for the length
  // of the slide after the Atlas leaves it.
  const [leavingMap, setLeavingMap] = useState<MapContract | null>(null);
  const lastMap = useRef<MapContract | null>(null);
  useEffect(() => {
    if (scopedMap) {
      lastMap.current = scopedMap;
      setLeavingMap(null);
      return;
    }
    const left = lastMap.current;
    lastMap.current = null;
    if (!left || narrow || prefersReducedMotion()) return;
    setLeavingMap(left);
    const timer = window.setTimeout(() => setLeavingMap(null), motionMs(MAP_PANEL_SLIDE));
    return () => window.clearTimeout(timer);
  }, [scopedMap, narrow]);
  // The strip the docked contract takes at the right edge. The reading panel
  // opens over it (a concept read is the Map's foreground), so it covers the
  // canvas only by what it is wider than the contract.
  const rightDock = !narrow && scopedMap ? MAP_PANEL_WIDTH : 0;
  const inspectorFallback = inspectorDefault(room.body, room.rail);
  const preferred = inspectorPref > 0 ? inspectorPref : inspectorFallback;
  const inspectorWidth = measured
    ? clampInspectorWidth(preferred, room.body, room.rail, room.reading)
    : Math.max(INSPECTOR_MIN, preferred);
  const inspectorLimit = measured
    ? inspectorMax(room.body, room.rail, room.reading)
    : Math.max(inspectorWidth, INSPECTOR_MIN);
  const commitInspectorWidth = useCallback((px: number) => {
    setInspectorPref(px);
    writeWidth("inspector.width", px);
  }, []);

  useEffect(() => {
    applyTheme(theme);
    if (theme !== "system") return;
    // The OS can switch under a viewer on "system" (a scheduled dark mode):
    // follow it, as the pre-paint script did on load.
    return onSystemThemeChange(() => applyTheme("system"));
  }, [theme]);
  useEffect(() => writePanel("rail", railCollapsed), [railCollapsed]);
  const toggleMotion = useCallback(() => {
    setMotion((on) => {
      writePanel("motion", !on);
      return !on;
    });
  }, []);
  const webgl = useMemo(() => hasWebGL(), []);
  // The graph is only ever drawn in 3D (D235): if it loses its context, the
  // page says so and keeps the list, as it does without WebGL at all.
  const [webglLost, setWebglLost] = useState(false);
  const markWebglLost = useCallback(() => setWebglLost(true), []);
  const appliedTheme = useAppliedTheme();
  // Leaving the narrow layout closes any sheet: on a wide screen the panels
  // are simply there, and a leftover modal would trap focus over them.
  useEffect(() => {
    if (!narrow) setSheet(null);
  }, [narrow]);

  /** A 401 anywhere returns to the prompt while keeping the view state: the
   *  user comes back to the concept they were reading, not to a blank atlas. */
  const forgetCaller = useRef<() => void>(() => {});
  const handleFailure = useCallback((err: unknown) => {
    if (err instanceof ApiError && err.isUnauthorized) {
      // Only a token that was actually sent and refused is a rejection; the
      // first call to a protected server carries none.
      const sent = hasToken();
      clearToken();
      forgetCaller.current();
      // Several requests fail at once when a token is revoked: the first
      // clears it, so the ones after it must not unsay the rejection.
      setAuthRejected((rejected) => rejected || sent);
      setPhase("auth");
      return true;
    }
    if (err instanceof ApiError && err.isOffline) setOffline(true);
    return false;
  }, []);

  const loadKBs = useCallback(async () => {
    try {
      const { kbs: list } = await fetchKBs();
      setOffline(false);
      setKBs(list);
      setBootError(null);
      setPhase("ready");
      setAuthRejected(false);
      return list;
    } catch (err) {
      if (handleFailure(err)) return null;
      setBootError(err);
      setPhase("ready");
      return null;
    }
  }, [handleFailure]);

  // Boot: try the restored tab token, then an unauthenticated call. A server
  // with auth off answers the second one, which is the local-mode experience.
  useEffect(() => {
    restoreToken();
    void loadKBs();
  }, [loadKBs, reloadKey]);

  // Resolve the KB once the list is known, without adding a history entry:
  // "which KB did we land on" is not a navigation the user made.
  useEffect(() => {
    if (kbs.length === 0) return;
    if (view.kb && kbs.some((kb) => kb.name === view.kb)) return;
    if (view.kb) setKbFallback(kbs[0]!.name);
    const next = { ...view, kb: kbs[0]!.name, scope: null, concept: null, hmap: null, dashboard: null, unfold: [], filters: {} };
    setView(next);
    replaceView(next);
  }, [kbs, view]);

  // The notice names the KB the shell fell back to: once the reader moves to
  // another KB it would name the wrong one.
  useEffect(() => {
    if (kbFallback && view.kb !== kbFallback) setKbFallback(null);
  }, [view.kb, kbFallback]);

  // Probe the KB map once there is more than one KB to relate: a 404 is an
  // older server, and the entry is hidden for the session. On the panel itself
  // the panel's own fetch answers (below), so the map is not asked for twice.
  const onKBMapPanel = view.panel === "kbmap";
  const kbMapKnown = kbMapProbe !== null;
  useEffect(() => {
    if (kbs.length < 2 || onKBMapPanel || kbMapKnown) return;
    const controller = new AbortController();
    // A response that lands after the caller changed is the old caller's: dropped.
    fetchKBMap(controller.signal)
      .then((map) => {
        if (!controller.signal.aborted) setKBMapProbe({ map, at: Date.now() });
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted && err instanceof ApiError && err.status === 404) setKBMapAvailable(false);
      });
    return () => controller.abort();
  }, [kbs.length, onKBMapPanel, kbMapKnown, authGen]);

  // Back/Forward restores everything the URL carries.
  useEffect(() => {
    const onPop = () => {
      const restored = readViewState();
      viewRef.current = restored;
      setView(restored);
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  /** The page a concept was opened from, and its scroll: the inspector's ×
   *  returns there (see closeInspector). Cleared when the inspector closes; a stale entry
   *  (another KB, another concept) is ignored there, never applied. */
  const openedFrom = useRef<{ panel: string; scroll: number; id: string; kb: string | null; dashboard: string | null; filters: PageFilters } | null>(null);
  /** The concept the reader came back from: the page reopens its diff. */
  const [returnTo, setReturnTo] = useState<string | null>(null);
  const openFromPage = useCallback(
    (panel: string) => (conceptId: string) => {
      openedFrom.current = { panel, scroll: mainRef.current?.querySelector<HTMLElement>(".page")?.scrollTop ?? 0,
        id: conceptId,
        kb: viewRef.current.kb,
        // The Work page's selected dashboard: opening a concept leaves the page, and × must come back to it.
        dashboard: panel === "work" ? viewRef.current.dashboard : null,
        filters: viewRef.current.filters,
      };
      setReturnTo(null);
      navigateRef.current({ panel: "atlas", concept: conceptId });
    },
    [],
  );

  const viewRef = useRef(view);
  // The view is changed and its history entry pushed here, outside any state
  // updater: an updater runs twice under StrictMode, which pushed two entries per
  // click. viewRef is advanced at once, so two changes in one event each read the
  // one before.
  const pushChange = useCallback((change: (current: ViewState) => ViewState) => {
    const current = viewRef.current;
    const next = change(current);
    if (next === current) return;
    viewRef.current = next;
    setView(next);
    pushView(next);
  }, []);
  const navigate = useCallback((next: Partial<ViewState>) => {
    pushChange((current) => {
      const merged = { ...current, ...next };
      // Cluster ids name one KB's communities: another KB starts folded.
      if (merged.kb !== current.kb) merged.unfold = [];
      // A dashboard name belongs to one KB, and to the Work page.
      if (merged.kb !== current.kb || merged.panel !== "work") merged.dashboard = null;
      // A concept is shown by the atlas alone: leaving it drops the selection.
      if (merged.panel !== "atlas") merged.concept = null;
      // A page's filters belong to it and to its KB; a caller returning to a page
      // passes them back (closeInspector).
      if (!("filters" in next) && (merged.kb !== current.kb || merged.panel !== current.panel)) merged.filters = {};
      return merged;
    });
  }, [pushChange]);
  // One page filter changes (null takes it out): the URL entry is rewritten, not
  // added, so Back leaves the page and a concept opened from it comes back to it
  // as it was. Two changes in a row (a Clear) each read the one before.
  const setFilters = useCallback((patch: Record<string, string | null>) => {
    setView((current) => {
      const filters = { ...current.filters };
      for (const [key, value] of Object.entries(patch)) {
        if (value) filters[key] = value;
        else delete filters[key];
      }
      const next = { ...current, filters };
      replaceView(next);
      return next;
    });
  }, []);
  const navigateRef = useRef(navigate);
  navigateRef.current = navigate;
  viewRef.current = view;

  // --- Data loading. Every request is abortable, so a fast click sequence
  // cannot let a stale response overwrite a newer one. ---

  const activeKB = view.kb;
  // The address of a page of the KB on screen, for a wiki-link in a skill or a note.
  const conceptHref = (id: string) => viewStateToSearch({ ...view, panel: "atlas", concept: id, artifact: null });
  const lintAll = lintHeld && lintHeld.kb === activeKB ? lintHeld.report : null;
  // Bumps when the KB changes under the open page (D337): every data effect
  // below lists it, so the views refetch in place without a reload.
  const live = useLiveRevision(activeKB, phase === "ready");
  // The components that concern the KB (D1901), read once: Health words who
  // maintains from them, Work lists the live ones, the rail marks a silent one.
  // A caller that cannot see the whole KB gets a 404, which is an empty list.
  const components = useComponents(activeKB, live, phase === "ready");
  // The one /status read: the top bar's badge and the Work board share it (#2621).
  const syncStatus = useSyncStatus(phase === "ready" ? activeKB : null, true, live);
  const syncStatusValue = useMemo(
    () => ({ kb: activeKB, status: syncStatus.status, hidden: syncStatus.hidden }),
    [activeKB, syncStatus.status, syncStatus.hidden],
  );
  // The plugins' approved views and apps (D1938): the rail group and the ext panel.
  const { extensions, loaded: extensionsLoaded } = useExtensions(live, phase === "ready");

  // The graph and the artifacts drawn on it land together: the canvas and the
  // diamonds change in one commit instead of one after another, and on a KB
  // switch the previous KB stays on screen (dimmed, see `switching`) until the
  // new one is complete. The overview (the rail) lands on its own: it walks
  // the lint findings, which on a large KB costs the server seconds the first
  // time, and the graph must not wait for it.
  const artifactsAllowed = kbs.find((kb) => kb.name === activeKB)?.artifacts ?? false;
  const secretsAllowed = kbs.find((kb) => kb.name === activeKB)?.secrets ?? false;
  // What the KB gives its agents, one tab per kind of thing: the agent kit
  // (skills, subagents, hooks, MCP servers), the one set of instructions read
  // as text, the templates, and the secrets for a principal that may read them.
  type ArtifactTab = "artifacts" | "instructions" | "templates" | "secrets";
  const sectionTabs = (
    <PageTabs<ArtifactTab>
      label="Artifacts section"
      tabs={(
        [
          ["artifacts", "Agent kit"],
          ["instructions", "Instructions"],
          ["templates", "Templates"],
          ["secrets", "Secrets"],
        ] as [ArtifactTab, string][]
      ).filter(([tab]) => (tab === "secrets" ? secretsAllowed : artifactsAllowed))}
      current={(ARTIFACT_PANELS.includes(view.panel) ? view.panel : "artifacts") as ArtifactTab}
      onSelect={(panel) => navigate({ panel, artifact: null })}
    />
  );
  // The last view of every KB and Map this tab has opened: going back to one
  // shows it at once, and the request below brings it up to date in place,
  // like a live refresh.
  const viewCache = useRef(
    new Map<
      string,
      { graph: GraphSnapshot; clusters: ClusterGraph | null; overview: Overview | null; artifacts: ArtifactList | null }
    >(),
  );
  // Which KB the overview on screen belongs to.
  const overviewKB = useRef<string | null>(null);
  // The overview and the artifacts depend on the KB (and a live tick or a
  // reload), not on the Map: choosing a Map refetches only the graph. This
  // names what they were last fetched for, and the latest values.
  const sideFetched = useRef("");
  // The caller changed: nothing the last one read may show for the next, so the
  // cached views, the totals and the KB map are dropped, and in-flight probes go stale.
  forgetCaller.current = () => {
    viewCache.current.clear();
    overviewKB.current = null;
    sideFetched.current = "";
    setKBTotals({});
    setKBMapProbe(null);
    setKBMapAvailable(true);
    setAuthGen((g) => g + 1);
  };
  const overviewNow = useRef<Overview | null>(null);
  overviewNow.current = overview;
  const artifactsNow = useRef<ArtifactList | null>(null);
  artifactsNow.current = artifacts;
  // Above the threshold the graph is clustered, unless the URL asks for the
  // flat one (`graph=nodes`). A KB whose size is not known yet (its overview
  // has not landed) is drawn flat until it is. The server answers the flat
  // graph in the same envelope when the Map in scope is small. The size comes
  // from the KB list the picker already loaded (`concepts_total`), so the mode
  // is known before the first graph request and the overview is not waited for.
  const clusterThreshold = useRef(DEFAULT_CLUSTER_THRESHOLD);
  const activeRow = activeKB ? kbs.find((row) => row.name === activeKB) : undefined;
  if (activeRow?.cluster_threshold) clusterThreshold.current = activeRow.cluster_threshold;
  const kbTotal = activeKB ? (kbTotals[activeKB] ?? activeRow?.concepts_total) : undefined;
  const groupable = clustersAvailable() && kbTotal !== undefined && kbTotal > clusterThreshold.current;
  // A large KB opens grouped; only the URL (?graph=nodes) shows it whole.
  const clustered = view.graph !== "nodes" && groupable;
  // One button, three steps: an open cluster folds first (Compact), then the
  // grouped KB expands whole (Expand), and the whole one groups again (Group).
  const toggleGrouping = useCallback(() => {
    if (!activeKB) return;
    // What is open is what the server drew (the legend reads the same): a
    // cluster unfolded for a selected concept counts, though not in the URL.
    const open = (clusterGraph?.unfolded.length ?? 0) > 0 || view.unfold.length > 0;
    if (clustered && open) navigate({ unfold: [], concept: null });
    else navigate({ graph: clustered ? "nodes" : null, unfold: [] });
  }, [activeKB, clustered, clusterGraph, view.unfold.length, navigate]);
  const unfoldSet = unfoldKey(view.unfold);
  const unfoldNow = useRef(view.unfold);
  unfoldNow.current = view.unfold;
  // The selected concept rides every clustered request as `focus`, so a live
  // refresh never folds it away.
  const conceptNow = useRef(view.concept);
  conceptNow.current = view.concept;
  const [focusNonce, setFocusNonce] = useState(0);
  // The Type and Status filters describe one KB's concepts: another KB starts
  // unfiltered (a Type it lacks would hide every node with its chip gone). Reset
  // while rendering, not in an effect: the graph request below reads them in
  // this same commit and must not send the previous KB's chips.
  const [filterKB, setFilterKB] = useState(activeKB);
  if (filterKB !== activeKB) {
    setFilterKB(activeKB);
    setTypeFilter(new Set());
    setStatusFilter(new Set());
  }
  // A grouped KB filters on the server (the drawn nodes are a few of its
  // concepts): the chips ride the clusters request and are part of its key.
  const filterTypes = useMemo(() => [...typeFilter].sort(), [typeFilter]);
  const filterStatuses = useMemo(() => [...statusFilter].sort(), [statusFilter]);
  const filterKey = JSON.stringify([filterTypes, filterStatuses]);
  const filtersNow = useRef({ types: filterTypes, statuses: filterStatuses });
  filtersNow.current = { types: filterTypes, statuses: filterStatuses };
  useEffect(() => {
    if (!activeKB || phase !== "ready") return;
    const controller = new AbortController();
    // The layout follows the KB, the Map and the mode (grouped or whole: two
    // layouts of one KB, so switching morphs between them); the cached view
    // also the unfold set.
    const key = `${activeKB}\u0000${view.scope ?? ""}\u0000${clustered ? "clusters" : "nodes"}`;
    const cacheKey = clustered ? `${key}\u0000clusters\u0000${unfoldSet}\u0000${filterKey}` : key;
    const sideKey = `${activeKB}\u0000${artifactsAllowed}\u0000${reloadKey}\u0000${live}`;
    const sideKnown = sideFetched.current === sideKey && overviewKB.current === activeKB;
    const cached = viewCache.current.get(cacheKey);
    if (cached) {
      setSnapshot(cached.graph);
      setClusterGraph(cached.clusters);
      setSnapshotKey(key);
      if (!sideKnown) {
        setOverview(cached.overview);
        overviewKB.current = activeKB;
        if (artifactsAllowed) setArtifacts(cached.artifacts);
      }
      setGraphError(null);
    } else if (overviewKB.current !== activeKB) {
      // Another KB's Maps must not sit in the rail beside this KB's graph.
      setOverview(null);
      overviewKB.current = null;
    }
    // Only a view with nothing to show waits dimmed (`switching`).
    setGraphLoading(!cached);
    if (artifactsAllowed && !cached) setArtifactsLoading(true);
    const overviewP = sideKnown
      ? Promise.resolve(overviewNow.current)
      : fetchOverview(activeKB, controller.signal).catch((err) => {
          if (!controller.signal.aborted) handleFailure(err);
          return null;
        });
    // The overview is shown when it lands, except during a switch: while the
    // canvas still holds another KB, this KB's Maps wait for its graph.
    let landedOverview: { ov: Overview | null } | null = null;
    let graphSettled = false;
    const showOverview = () => {
      if (!landedOverview || controller.signal.aborted) return;
      setOverview(landedOverview.ov);
      overviewKB.current = activeKB;
      const entry = viewCache.current.get(cacheKey);
      if (entry) entry.overview = landedOverview.ov;
    };
    void overviewP.then((ov) => {
      if (ov) setKBTotals((t) => (t[activeKB] === ov.concepts.total ? t : { ...t, [activeKB]: ov.concepts.total }));
      landedOverview = { ov };
      if (graphSettled || overviewKB.current === activeKB) showOverview();
    });
    const artifactsP = sideKnown
      ? Promise.resolve(artifactsAllowed ? { data: artifactsNow.current, error: null as unknown } : null)
      : artifactsAllowed
        ? fetchArtifacts(activeKB, controller.signal).then(
            (data) => ({ data, error: null as unknown }),
            (err: unknown) => ({ data: null, error: err }),
          )
        : Promise.resolve(null);
    // The artifacts do not depend on the graph: a graph that fails still
    // leaves them to show (the error stays in the graph panel), and a graph
    // that arrives first is painted without waiting for them.
    const applyArtifacts = (arts: Awaited<typeof artifactsP>) => {
      if (!artifactsAllowed) {
        setArtifacts(null);
        setArtifactsError(null);
      } else if (arts && !(controller.signal.aborted || (arts.error && handleFailure(arts.error)))) {
        setArtifacts(arts.data);
        setArtifactsError(arts.error);
      }
    };
    // One picture per KB: while another KB's graph is still on screen, this KB's
    // artifacts wait for its graph and land with it (a graph drawn with another
    // KB's artifacts, or without its own, would be pushed to the scene twice and
    // knocked). The graph waits for them, but only a moment: a slow list is added
    // when it lands.
    let deferredArtifacts: Awaited<typeof artifactsP> | undefined;
    let graphShown = false;
    const otherKBOnScreen = () => snapshotKeyNow.current !== "" && !snapshotKeyNow.current.startsWith(`${activeKB}\u0000`);
    const artifactsDone = artifactsP.then((arts) => {
      if (controller.signal.aborted) return arts;
      if (otherKBOnScreen() && !graphShown) deferredArtifacts = arts;
      else applyArtifacts(arts);
      const entry = viewCache.current.get(cacheKey);
      if (entry && arts?.data) entry.artifacts = arts.data;
      setArtifactsLoading(false);
      return arts;
    });
    const graphP = clustered
      ? fetchGraphClusters(
          activeKB,
          {
            scope: view.scope,
            unfold: unfoldNow.current,
            focus: conceptNow.current,
            types: filtersNow.current.types,
            statuses: filtersNow.current.statuses,
          },
          controller.signal,
        ).then((g) => {
          clusterThreshold.current = g.threshold;
          return { graph: clusterSnapshot(g), clusters: g };
        })
      : fetchGraph(activeKB, view.scope, controller.signal).then((graph) => ({ graph, clusters: null }));
    graphP
      .then(async ({ graph, clusters }) => {
        if (artifactsAllowed && !cached && !sideKnown) {
          await Promise.race([artifactsDone, new Promise((resolve) => setTimeout(resolve, ARTIFACTS_WAIT_MS))]);
        }
        if (controller.signal.aborted) return;
        graphShown = true;
        if (deferredArtifacts !== undefined) applyArtifacts(deferredArtifacts);
        deferredArtifacts = undefined;
        const prev = viewCache.current.get(cacheKey);
        viewCache.current.set(cacheKey, {
          graph,
          clusters,
          overview: landedOverview?.ov ?? prev?.overview ?? null,
          artifacts: prev?.artifacts ?? (sideKnown ? artifactsNow.current : null),
        });
        setSnapshot(graph);
        setClusterGraph(clusters);
        setSnapshotKey(key);
        // An unfold the server could not honour (its cluster is gone after a
        // revision, or there is no room) leaves the set: it is folded.
        const dropped = new Set(clusters?.dropped_unfolds ?? []);
        if (dropped.size > 0) {
          setView((current) => {
            if (current.kb !== activeKB || !current.unfold.some((id) => dropped.has(id))) return current;
            const next = { ...current, unfold: current.unfold.filter((id) => !dropped.has(id)) };
            replaceView(next);
            return next;
          });
        }
        setGraphError(null);
        // Only a clean read of all three is remembered: a failed overview or
        // artifacts list is fetched again on the next Map click.
        void Promise.all([overviewP, artifactsDone]).then(([ov, arts]) => {
          if (ov && !arts?.error && !controller.signal.aborted) sideFetched.current = sideKey;
        });
        setOffline(false);
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        graphShown = true;
        if (deferredArtifacts !== undefined) applyArtifacts(deferredArtifacts);
        deferredArtifacts = undefined;
        if (handleFailure(err)) return;
        setGraphError(err);
      })
      .finally(() => {
        if (controller.signal.aborted) return;
        setGraphLoading(false);
        graphSettled = true;
        showOverview();
      });
    return () => controller.abort();
  }, [activeKB, view.scope, artifactsAllowed, phase, handleFailure, reloadKey, live, clustered, unfoldSet, filterKey, focusNonce]);
  useEffect(() => {
    if (phase !== "ready" || !activeKB) return;
    const controller = new AbortController();
    const key = `${activeKB}\u0000${view.scope ?? ""}`;
    // A failed read draws no stub: the edges are an addition to the graph.
    fetchExternalEdges(activeKB, view.scope, controller.signal)
      .then((data) => {
        if (!controller.signal.aborted) setExternal({ key, data });
      })
      .catch(() => {
        if (!controller.signal.aborted) setExternal(null);
      });
    return () => controller.abort();
  }, [activeKB, view.scope, phase, reloadKey, live]);
  // A concept the clustered graph does not draw (it sits in a folded cluster),
  // whether picked in the palette, the inspector or a link, is asked for once
  // with `focus`: the server unfolds its cluster. An id it cannot see is
  // ignored there, and not asked again here.
  const focusAsked = useRef<string | null>(null);
  const undrawn =
    clusterGraph?.mode === "clusters" && view.concept && snapshot && !snapshot.nodes.some((n) => n.id === view.concept)
      ? view.concept
      : null;
  useEffect(() => {
    // Once the concept is drawn (or deselected), a later fold may hide it again
    // and must be able to ask once more.
    if (!undrawn) {
      focusAsked.current = null;
      return;
    }
    if (undrawn === focusAsked.current) return;
    focusAsked.current = undrawn;
    setFocusNonce((n) => n + 1);
  }, [undrawn]);
  // A KB switch in flight: what is on screen still belongs to the previous KB.
  const switching = graphLoading && snapshotKey !== "" && !snapshotKey.startsWith(`${activeKB}\u0000`);

  useEffect(() => {
    if (!activeKB || !view.concept || phase !== "ready") {
      loadedConcept.current = null;
      setConcept(null);
      setConceptError(null);
      return;
    }
    const controller = new AbortController();
    // A live refetch of the concept already shown keeps it on screen.
    // The key holds the KB: the same id in another KB is another page, and the
    // one on screen is not shown under the new KB while it loads.
    const id = view.concept;
    const loadedKey = `${activeKB}\u0000${id}`;
    if (loadedConcept.current !== loadedKey) {
      setConceptLoading(true);
      if (!loadedConcept.current?.startsWith(`${activeKB}\u0000`)) setConcept(null);
    }
    fetchConcept(activeKB, id, controller.signal)
      .then((data) => {
        loadedConcept.current = loadedKey;
        setConcept(data);
        setConceptError(null);
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        if (!handleFailure(err)) {
          setConcept(null);
          setConceptError(err);
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) setConceptLoading(false);
      });
    return () => controller.abort();
  }, [activeKB, view.concept, phase, handleFailure, live]);

  // The Maps' contracts, once per KB (and on a retry), for the reading panel:
  // a Map click only picks one from this list. A failure leaves the panel out.
  useEffect(() => {
    setMapContracts([]);
    if (!activeKB || phase !== "ready") return;
    const controller = new AbortController();
    fetchMaps(activeKB, controller.signal)
      .then((data) => setMapContracts(data.maps ?? []))
      .catch((err) => {
        if (!controller.signal.aborted) handleFailure(err);
      });
    return () => controller.abort();
  }, [activeKB, phase, handleFailure, reloadKey]);

  // Another KB: nothing of the previous one's findings may stay (declared
  // before the reads below, so a read for the new KB lands after this reset).
  useEffect(() => {
    setLintHeld(null);
    setLintError(null);
    setConceptFindings(null);
  }, [activeKB]);

  // The whole report is Health's alone: a live tick on any other panel must not
  // read it again (#2621). Health groups the findings itself (a finding is a
  // problem, D947), and its Map chips filter this report in the page.
  const onHealth = view.panel === "health";
  useEffect(() => {
    if (!activeKB || phase !== "ready" || !onHealth) return;
    const controller = new AbortController();
    setLintLoading(true);
    fetchLint(activeKB, controller.signal)
      .then((data) => {
        setLintHeld({ kb: activeKB, report: data });
        setLintError(null);
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        if (!handleFailure(err)) setLintError(err);
      })
      .finally(() => {
        if (!controller.signal.aborted) setLintLoading(false);
      });
    return () => controller.abort();
  }, [activeKB, phase, handleFailure, reloadKey, live, onHealth]);

  // The inspector's findings: the open concept's alone, asked of the server.
  useEffect(() => {
    if (!activeKB || phase !== "ready" || !view.concept) {
      setConceptFindings(null);
      return;
    }
    const kb = activeKB;
    const concept = view.concept;
    const controller = new AbortController();
    fetchConceptFindings(kb, concept, controller.signal)
      .then((findings) => setConceptFindings({ kb, concept, findings }))
      .catch((err) => {
        if (controller.signal.aborted) return;
        handleFailure(err);
      });
    return () => controller.abort();
  }, [activeKB, phase, handleFailure, reloadKey, live, view.concept]);

  // Artifacts are whole-KB resources (D238), loaded with the graph above: a
  // principal that cannot see the whole KB gets no panel, and a link to one
  // falls back to the atlas.
  useEffect(() => {
    if (
      !["artifacts", "instructions", "templates"].includes(view.panel) ||
      !activeKB ||
      kbs.length === 0 ||
      artifactsAllowed
    )
      return;
    const next = { ...view, panel: "atlas" as const, artifact: null };
    setView(next);
    replaceView(next);
  }, [view, activeKB, kbs, artifactsAllowed]);

  // The Secrets panel is whole-KB too: without the right, a link falls back
  // to the atlas.
  useEffect(() => {
    if (view.panel !== "secrets" || !activeKB || kbs.length === 0 || secretsAllowed) return;
    const next = { ...view, panel: "atlas" as const };
    setView(next);
    replaceView(next);
  }, [view, activeKB, kbs, secretsAllowed]);

  // The KB map has nothing to show with one KB or on a server without the
  // route: a link to it falls back to the atlas.
  useEffect(() => {
    if (view.panel !== "kbmap" || phase !== "ready" || kbs.length === 0) return;
    if (kbs.length > 1 && kbMapAvailable) return;
    const next = { ...view, panel: "atlas" as const };
    setView(next);
    replaceView(next);
  }, [view, phase, kbs, kbMapAvailable]);

  // Health's whole-KB read (D338): the git conflicts answer 404 to a principal that cannot see
  // the whole KB, which is not an error to show — the page leaves those parts out.
  useEffect(() => {
    if (view.panel !== "health" || !activeKB || phase !== "ready") {
      setChecks(null);
      setConflicts(null);
      setHealthSettled(false);
      return;
    }
    // Another KB: nothing of the previous one may stay on screen while (or if)
    // the new reads fail. A live refresh of the same KB keeps what it shows.
    if (healthKB.current !== activeKB) {
      healthKB.current = activeKB;
      setChecks(null);
      setConflicts(null);
      setHealthSettled(false);
    }
    const controller = new AbortController();
    // Whole-KB: a narrowed principal gets a 404 and no section, shown only when there is something to resolve.
    fetchConflicts(activeKB, controller.signal)
      .then((res) => setConflicts(Array.isArray(res) ? res : []))
      .catch(() => undefined);
    // The coverage list: without it Health simply leaves the section out.
    void Promise.allSettled([fetchChecks(activeKB, controller.signal).then(setChecks)]).then(() => {
      if (!controller.signal.aborted) setHealthSettled(true);
    });
    return () => controller.abort();
  }, [view.panel, activeKB, phase, handleFailure, reloadKey, live]);

  // --- Derived view ---

  const lint = useMemo(() => filterReportByMap(lintAll, view.hmap), [lintAll, view.hmap]);

  // Held with the KB and concept they were read for: another one's list is never shown.
  const inspectorFindings =
    conceptFindings && conceptFindings.kb === activeKB && conceptFindings.concept === view.concept
      ? conceptFindings.findings
      : [];

  const hiddenIds = useMemo(() => {
    const hidden = new Set<string>();
    if (!snapshot || (typeFilter.size === 0 && statusFilter.size === 0)) return hidden;
    for (const node of snapshot.nodes) {
      const typeOK = typeFilter.size === 0 || (node.type ? typeFilter.has(node.type) : false);
      const statusOK = statusFilter.size === 0 || (node.status ? statusFilter.has(node.status) : false);
      if (!typeOK || !statusOK) hidden.add(node.id);
    }
    return hidden;
  }, [snapshot, typeFilter, statusFilter]);

  const visibleNodes = useMemo(
    () => (snapshot?.nodes ?? []).filter((node) => !hiddenIds.has(node.id)),
    [snapshot, hiddenIds],
  );

  // The server's communities (D244), for the whole visible graph, not the
  // filtered view: a filter must not recolour what remains, or toggling a chip
  // reshuffles every colour.
  const communities = useMemo(() => (snapshot ? snapshotCommunities(snapshot) : NO_COMMUNITIES), [snapshot]);

  // Skills, agents and hooks that reference concepts: what the atlas can
  // draw as diamonds. Templates and instructions have no single concept.
  const graphArtifacts = useMemo(
    () =>
      (artifacts?.artifacts ?? [])
        .filter((a) => (a.kind === "skill" || a.kind === "agent" || a.kind === "hook") && a.concepts?.length)
        .map((a) => ({ kind: a.kind, name: a.name, concepts: a.concepts! })),
    [artifacts],
  );

  const nodeTitles = useMemo(
    () => new Map((snapshot?.nodes ?? []).filter((n) => n.title).map((n) => [n.id, n.title!])),
    [snapshot],
  );

  // Each history entry and tab reads as what it shows: KB · panel · concept.
  const conceptTitle = view.concept ? (concept?.id === view.concept ? concept.title : nodeTitles.get(view.concept)) : null;
  // A plugin page is "page:<plugin>"; a view is "<plugin>/<name>".
  const extPage = view.panel === "ext" ? (extensions.pages ?? []).find((p) => `page:${p.plugin}` === view.ext) : undefined;
  const extTitle =
    view.panel === "ext" ? (extPage?.title ?? extensions.views.find((v) => `${v.plugin}/${v.name}` === view.ext)?.title) : null;
  useEffect(() => {
    document.title = viewTitle(view, conceptTitle, extTitle);
  }, [view, conceptTitle, extTitle]);

  // Ctrl/Cmd+K anywhere, Escape to clear the selection.
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        setPaletteOpen(true);
      } else if (event.key === "Escape" && !paletteOpen && !event.defaultPrevented) {
        // An Escape a dialog already handled (the palette closing itself) is
        // not also a request to drop the selection: by the time it bubbles
        // here, paletteOpen may already read false.
        pushChange((current) => (current.concept ? { ...current, concept: null } : current));
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [paletteOpen]);

  const noticeTimer = useRef<number | undefined>(undefined);
  const announce = useCallback((message: string) => {
    setNotice(message);
    window.clearTimeout(noticeTimer.current);
    noticeTimer.current = window.setTimeout(() => setNotice(""), 6000);
  }, []);

  // A link to a view that is not (or no longer) approved lands on the Atlas with a notice, never an error page.
  const extView = view.panel === "ext" ? extensions.views.find((v) => `${v.plugin}/${v.name}` === view.ext) : undefined;
  useEffect(() => {
    if (view.panel !== "ext" || !extensionsLoaded || extView || extPage) return;
    const next = { ...view, panel: "atlas" as const, ext: null };
    setView(next);
    replaceView(next);
    announce("That view is not available: showing the Atlas.");
  }, [view, extensionsLoaded, extView, extPage, announce]);

  /** Follows a link to a page of another KB: that KB's Atlas, on that page. */
  const openCross = useCallback(
    (kb: string, id: string) => {
      navigate({ kb, panel: "atlas", concept: id, scope: null, artifact: null });
    },
    [navigate],
  );

  // A concept already in the URL when the shell is ready (a deep link, a
  // reload) opens the inspector sheet on a narrow screen, as a click on it
  // would: without it the reader sees only the graph. Once per load, so
  // closing the sheet does not bring it back.
  const deepLinkChecked = useRef(false);
  useEffect(() => {
    if (phase !== "ready" || deepLinkChecked.current) return;
    deepLinkChecked.current = true;
    if (narrow && view.panel === "atlas" && view.concept) setSheet("inspector");
  }, [phase, narrow, view.panel, view.concept]);

  const selectConcept = useCallback(
    (id: string | null) => {
      // A stub node of the graph stands for a page of another KB.
      const ref = id ? parseCrossRef(id) : null;
      if (ref) {
        openCross(ref.kb, ref.id);
        return;
      }
      navigate({ concept: id });
      // On a narrow screen a selection is only visible in its sheet.
      if (id && narrow) setSheet("inspector");
    },
    [navigate, narrow, openCross],
  );

  /** Closing the inspector hands focus back to the concept's row in the node
   *  list, so a keyboard user continues where they were instead of starting
   *  over from the top of the page. */
  const closeInspector = useCallback(() => {
    // Opened from a page (Activity, Work, Health): × goes back to that page,
    // where it was scrolled, instead of leaving the reader on the graph.
    const from = openedFrom.current;
    openedFrom.current = null;
    // Only while the concept opened is still the one shown: a reader who moved
    // on through the graph closes as usual.
    if (from && view.panel === "atlas" && view.concept === from.id && view.kb === from.kb) {
      setSheet(null);
      setReturnTo(from.id);
      navigate({ panel: from.panel as ViewState["panel"], concept: null, dashboard: from.panel === "work" ? from.dashboard : null, filters: from.filters });
      const restore = (tries: number) =>
        window.requestAnimationFrame(() => {
          // The page scrolls inside its own section, not the main element.
          const pane = mainRef.current?.querySelector<HTMLElement>(".page");
          if (pane) pane.scrollTop = from.scroll;
          if ((!pane || Math.abs(pane.scrollTop - from.scroll) > 2) && tries > 0) restore(tries - 1);
        });
      restore(30);
      return;
    }
    const id = view.concept;
    selectConcept(null);
    setSheet(null);
    window.requestAnimationFrame(() => {
      const row = id ? document.querySelector<HTMLElement>(`[data-concept-id="${CSS.escape(id)}"]`) : null;
      (row ?? document.getElementById("main"))?.focus();
    });
  }, [navigate, selectConcept, view.concept, view.kb, view.panel]);

  /** The palette opened a concept: on the Atlas, whatever panel it was
   *  opened from (only the Atlas shows a selection), and focus goes to the
   *  inspector's heading, not back to whatever had it before (the rail's
   *  "All"); to the page when there is no heading to take it (a narrow screen). */
  const openFromPalette = useCallback(
    (id: string) => {
      navigate({ panel: "atlas", concept: id, artifact: null });
      if (narrow) setSheet("inspector");
      window.requestAnimationFrame(() =>
        (document.querySelector<HTMLElement>(".inspector__title") ?? document.getElementById("main"))?.focus(),
      );
    },
    [navigate, narrow],
  );

  // Unfolding adds a cluster to the URL's set, a history entry Back undoes;
  // folding takes it out. A cluster the server unfolded for the selected
  // concept (focus) is not in the set: folding it lets the concept go too.
  const unfoldCluster = useCallback((id: string) => {
    pushChange((current) => {
      if (current.unfold.length === 1 && current.unfold[0] === id) return current;
      // An accordion: the cluster opened before folds as this one opens.
      return { ...current, unfold: [id] };
    });
  }, [pushChange]);
  const foldCluster = useCallback((id: string) => {
    pushChange((current) =>
      current.unfold.includes(id)
        ? { ...current, unfold: current.unfold.filter((u) => u !== id) }
        : { ...current, concept: null },
    );
  }, [pushChange]);
  const clusterView = useMemo<ClusterView | null>(
    () =>
      clusterGraph?.mode === "clusters"
        ? {
            clusters: clusterGraph.clusters,
            edges: clusterGraph.edges.filter((e) => isClusterID(e.source) || isClusterID(e.target)),
            unfolded: clusterGraph.unfolded,
            totalNodes: clusterGraph.total_nodes,
            onUnfold: unfoldCluster,
            onFold: foldCluster,
          }
        : null,
    [clusterGraph, unfoldCluster, foldCluster],
  );

  const drawnSnapshot = useMemo(
    () =>
      snapshot && external?.key === `${activeKB}\u0000${view.scope ?? ""}` ? withExternalStubs(snapshot, external.data) : snapshot,
    [snapshot, external, activeKB, view.scope],
  );

  const expandConcept = useCallback(
    (id: string) => {
      const collection = snapshot?.nodes.find((node) => node.id === id)?.collection;
      if (parseCrossRef(id)) return;
      navigate({ concept: id, scope: collection ?? view.scope });
    },
    [navigate, snapshot, view.scope],
  );

  if (phase === "booting") {
    return <ShellSkeleton label="Connecting to Cartographer" narrow={narrow} railCollapsed={railCollapsed} />;
  }

  if (phase === "auth") {
    return (
      <AuthPrompt
        rejected={authRejected}
        onSubmit={(token, remember) => {
          setToken(token, remember);
          // A new token is a new caller: forget what the last one read.
          forgetCaller.current();
          setAuthRejected(false);
          setPhase("booting");
          setReloadKey((k) => k + 1);
        }}
      />
    );
  }

  // The rail, node list and inspector are rendered in place on a wide screen
  // and inside modal sheets on a narrow one; built once here so the two
  // layouts cannot drift apart.
  const rail = (inSheet: boolean) => (
    <LeftRail
      overview={overview}
      componentAlarm={expectedSilent(components).length > 0}
      extensions={extensions}
      activeExt={view.ext ?? null}
      onExtension={(id) => {
        navigate({ panel: "ext", ext: id, artifact: null, hmap: null });
        if (inSheet) setSheet(null);
      }}
      onOpenReleases={() => setReleasesOpen(true)}
      overviewKB={snapshotKey.split("\u0000")[0]}
      scope={view.panel === "atlas" ? view.scope : null}
      panel={view.panel}
      artifactsTotal={artifactsAllowed ? (artifacts?.artifacts.length ?? 0) : null}
      secretsAllowed={secretsAllowed}
      collapsed={inSheet ? false : railCollapsed}
      collapsible={!inSheet}
      typeFilter={typeFilter}
      statusFilter={statusFilter}
      onScope={(scope) => {
        // The rail navigates, the pages filter: a Map always opens the Atlas on it.
        navigate({ panel: "atlas", scope, concept: null, artifact: null });
        if (inSheet) setSheet(null);
      }}
      onPanel={(panel) => {
        // The Atlas entry is the way home: the whole graph, wherever you were.
        navigate(
          panel === "atlas"
            ? { panel, scope: null, concept: null, artifact: null, hmap: null, ext: null }
            : { panel, artifact: null, hmap: null, ext: null },
        );
        if (inSheet) setSheet(null);
      }}
      onToggleCollapsed={() => setRailCollapsed((c) => !c)}
      onToggleType={(value) => setTypeFilter(toggle(typeFilter, value))}
      onToggleStatus={(value) => setStatusFilter(toggle(statusFilter, value))}
      onClearFilters={() => {
        setTypeFilter(new Set());
        setStatusFilter(new Set());
      }}
    />
  );

  const readingOpen = !!view.concept;
  const panelMap = scopedMap ?? leavingMap;
  const contractPanel = panelMap && (
    <MapContractPanel
      map={panelMap}
      concepts={overview?.collections.find((c) => c.name === panelMap.name)?.concepts ?? 0}
      inline={narrow}
      leaving={!scopedMap}
    />
  );

  const inspector = (
    <Inspector
      kb={activeKB}
      conceptId={view.concept}
      concept={concept}
      error={conceptError}
      loading={conceptLoading}
      findings={inspectorFindings}
      titleOf={(id) => nodeTitles.get(id)}
      onOpenArtifact={(kind, name) =>
        navigate({ panel: artifactPanel(kind), artifact: kind === "instructions" ? null : `${kind}/${name}` })
      }
      onNavigate={selectConcept}
      onOpenCross={openCross}
      crossHrefOf={(kb, id) => viewStateToSearch({ ...view, kb, concept: id, scope: null, artifact: null })}
      hrefOf={(id) => viewStateToSearch({ ...view, concept: id })}
      onPreview={setPreview}
      onClose={closeInspector}
    />
  );

  const bodyClass = [
    "shell__body",
    railCollapsed ? "shell__body--rail-collapsed" : "",
    narrow ? "shell__body--narrow" : "",
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <SyncStatusContext.Provider value={syncStatusValue}>
    <div className="shell">
      <a className="skip-link" href="#main">
        Skip to content
      </a>
      <TopBar
        kbs={kbs}
        activeKB={activeKB}
        theme={theme}
        offline={offline}
        narrow={narrow}
        hasSelection={view.panel === "atlas" && view.concept !== null}
        onKBChange={(name) => navigate({ kb: name, scope: null, concept: null, artifact: null, hmap: null })}
        onOpenKBMap={kbMapAvailable ? () => navigate({ panel: "kbmap", concept: null, artifact: null, hmap: null }) : undefined}
        onThemeChange={setTheme}
        onOpenPalette={() => setPaletteOpen(true)}
        onHome={() => navigate({ panel: "atlas", scope: null, concept: null, artifact: null })}
        onOpenNav={() => setSheet("nav")}
        onOpenInspector={() => setSheet("inspector")}
        live={live}
      />

      <div
        ref={bodyRef}
        className={bodyClass}
        data-switching={switching || undefined}
        aria-busy={switching || undefined}
      >
        <div ref={readingRef} className="inspector__measure" aria-hidden="true" />
        {!narrow && rail(false)}

        <main ref={mainRef} id="main" className="main" tabIndex={-1}>
          <p className="sr-only" role="status" aria-live="polite">
            {notice}
          </p>
          {kbFallback && (
            <div className="kb-fallback-notice" role="status">
              <span>The KB in the link is not available; showing {kbFallback}.</span>
              <button type="button" className="button button--icon" aria-label="Dismiss" onClick={() => setKbFallback(null)}>
                <Icon name="close" />
              </button>
            </div>
          )}
          <PanelBoundary resetKey={`${view.kb}|${view.panel}|${panelResets}`} onClose={() => { setPanelResets((n) => n + 1); navigate({ panel: "atlas", artifact: null, hmap: null, ext: null }); }}>
          {bootError ? (
            <ErrorState error={bootError} onRetry={() => setReloadKey((k) => k + 1)} />
          ) : kbs.length === 0 ? (
            <EmptyState
              title="No Knowledge Base is visible"
              detail="This Meridian has no KB mounted that your token can read."
            />
          ) : view.panel === "kbmap" ? (
            <KBMap
              key={reloadKey}
              initial={kbMapProbe}
              onLoaded={(map) => setKBMapProbe({ map, at: Date.now() })}
              onUnavailable={() => setKBMapAvailable(false)}
              onOpenKB={(name) =>
                navigate({ kb: name, panel: "atlas", scope: null, concept: null, artifact: null, hmap: null, unfold: [], filters: {} })
              }
            />
          ) : view.panel === "activity" && activeKB ? (
            <Activity
              kb={activeKB}
              live={live}
              collections={overview?.collections}
              components={components}
              snapshot={snapshot}
              reopen={returnTo}
              filters={view.filters}
              onFilters={setFilters}
              onOpen={openFromPage("activity")}
            />
          ) : view.panel === "work" && activeKB ? (
            <Work
              kb={activeKB}
              live={live}
              components={components}
              collections={overview?.collections}
              dashboard={view.dashboard}
              onDashboard={(dashboard) => navigate({ dashboard })}
              filters={view.filters}
              onFilters={setFilters}
              onOpen={openFromPage("work")}
              hrefOf={conceptHref}
            />
          ) : view.panel === "health" ? (
            <Health
              kb={activeKB}
              live={live}
              components={components}
              report={lint}
              checks={checks}
              conflicts={conflicts}
              pending={!healthSettled}
              scopeTitle={
                view.hmap ? overview?.collections.find((c) => c.name === view.hmap)?.title || view.hmap : null
              }
              allFindings={lintAll?.findings ?? null}
              collections={overview?.collections}
              hmap={view.hmap}
              filters={view.filters}
              onFilters={setFilters}
              onMap={(hmap) => navigate({ hmap })}
              loading={lintLoading}
              error={lintError}
              onRetry={() => setReloadKey((k) => k + 1)}
              onReveal={(conceptId, message) => {
                if (conceptId) navigate({ panel: "atlas", concept: conceptId });
                else announce(message);
              }}
            />

          ) : view.panel === "ext" ? (
            extPage ? (
              <PluginPage key={`${view.ext}\u0000${activeKB}`} page={extPage} kb={activeKB} />
            ) : extView ? (
              <ExtensionView
                key={`${view.ext}\u0000${activeKB}`}
                view={extView}
                kb={activeKB}
                live={live}
                onOpen={(conceptId) => navigate({ panel: "atlas", concept: conceptId, ext: null })}
              />
            ) : null
          ) : view.panel === "settings" ? (
            <Settings
              reloadKey={`${reloadKey}:${live}`}
              live={live}
              activeKB={activeKB ?? undefined}
              tab={view.stab ?? null}
              onTab={(id, replace) => {
                if (!replace) return navigate({ stab: id });
                const next = { ...viewRef.current, stab: id };
                setView(next);
                replaceView(next);
              }}
              onRetry={() => setReloadKey((k) => k + 1)}
              onFailure={handleFailure}
            />
          ) : view.panel === "secrets" && activeKB ? (
            <Secrets
              tabs={sectionTabs}
              kb={activeKB}
              reloadKey={`${reloadKey}:${live}`}
              titleOf={(id) => nodeTitles.get(id)}
              onOpenConcept={(id) => navigate({ panel: "atlas", concept: id })}
              onRetry={() => setReloadKey((k) => k + 1)}
              onFailure={handleFailure}
            />
          ) : view.panel === "instructions" && activeKB ? (
            <Instructions
              tabs={sectionTabs}
              kb={activeKB}
              list={artifacts}
              loading={artifactsLoading}
              error={artifactsError}
              onRetry={() => setReloadKey((k) => k + 1)}
              onFailure={handleFailure}
            />
          ) : (view.panel === "artifacts" || view.panel === "templates") && activeKB ? (
            <Artifacts
              key={view.panel}
              section={view.panel === "templates" ? "templates" : "kit"}
              tabs={sectionTabs}
              kb={activeKB}
              list={artifacts}
              loading={artifactsLoading}
              error={artifactsError}
              selected={view.artifact}
              narrow={narrow}
              onSelect={(artifact) => navigate({ artifact })}
              titleOf={(id) => nodeTitles.get(id)}
              typeCount={(slug) => countForSlug(overview?.concepts.by_type ?? {}, slug)}
              hrefOf={conceptHref}
              onOpenConcept={(id) => navigate({ panel: "atlas", concept: id, artifact: null })}
              onOpenHealth={() => navigate({ panel: "health", artifact: null, hmap: null })}
              onFilterType={(type) => {
                setTypeFilter(new Set(typesOfSlug(overview?.concepts.by_type ?? {}, type)));
                setStatusFilter(new Set());
                navigate({ panel: "atlas", concept: null, artifact: null });
              }}
              onRetry={() => setReloadKey((k) => k + 1)}
              onFailure={handleFailure}
            />
          ) : graphLoading && !snapshot ? (
            <div className="graph">
              <GraphSeed label="Loading the graph" />
            </div>
          ) : graphError ? (
            <ErrorState error={graphError} onRetry={() => setReloadKey((k) => k + 1)} />
          ) : !snapshot || (snapshot.nodes.length === 0 && !clusterView?.clusters.length) ? (
            // A Map with nothing visible reads the same whether it does not
            // exist or is hidden from this token: the server does not say which.
            <EmptyState
              title={view.scope ? `Nothing to show in Map ${view.scope}` : "This KB has no concepts yet"}
              detail={
                view.scope
                  ? "This Map does not exist, is empty, or is not visible to you."
                  : "Once concepts are written, they appear here as a graph."
              }
              action={
                view.scope ? (
                  <button
                    type="button"
                    className="button"
                    onClick={() => navigate({ panel: "atlas", scope: null, concept: null, artifact: null })}
                  >
                    Show the whole KB
                  </button>
                ) : undefined
              }
            />
          ) : (
            // A Map's contract takes its own strip beside the graph (above it on
            // a narrow screen), so the canvas is the space that is left: the
            // camera frames in it and nothing is drawn behind the panel. The
            // wrapper is always there, so the graph keeps its place in the tree
            // (and its layout) as the Atlas moves between the KB and a Map.
            <div className={narrow ? "mapsplit mapsplit--stacked" : "mapsplit"}>
              {contractPanel}
              {!webgl || webglLost ? (
                <div className="graph graph--unavailable">
                  <div className="state">
                    <p className="state__title">This browser cannot draw the graph</p>
                    <p className="state__detail">
                      The graph needs WebGL, which is turned off or missing here. Every concept is still in the list and
                      the search, and the inspector shows its links.
                    </p>
                  </div>
                  {/* Without a canvas the list is the only way to browse the
                      atlas; with one, Ctrl/Cmd+K is the keyboard path. */}
                  <NodeList nodes={visibleNodes} selected={view.concept} onSelect={selectConcept} />
                </div>
              ) : (
                <GraphView
                  snapshot={drawnSnapshot ?? snapshot}
                  layoutKey={snapshotKey}
                  loadBirths={activeKB && !view.scope ? () => fetchBirths(activeKB).then((r) => r.births) : undefined}
                  kbName={activeKB ?? undefined}
                  artifacts={graphArtifacts}
                  onOpenArtifact={(kind, name) =>
                    navigate({
                      panel: artifactPanel(kind),
                      artifact: kind === "instructions" ? null : `${kind}/${name}`,
                    })
                  }
                  communities={communities}
                  selected={view.concept}
                  hiddenIds={hiddenIds}
                  highlighted={preview}
                  themeKey={appliedTheme}
                  live={motion}
                  onToggleLive={toggleMotion}
                  cameraControls={!scopedMap}
                  occludedRight={!narrow && readingOpen ? Math.max(0, inspectorWidth - rightDock) : 0}
                  onSelect={selectConcept}
                  onExpand={expandConcept}
                  onUnavailable={markWebglLost}
                  clusterView={clusterView}
                >
                  {/* A small floating card over the canvas: the legend on the
                      whole KB, never beside an open concept; a Map's contract
                      has its own strip instead. */}
                  {(clusterGraph?.mode === "clusters"
                    ? // Grouped: the drawn nodes are a few of the KB's concepts, so
                      // the server says whether any concept matches at all.
                      clusterGraph.matching === 0 && clusterGraph.total_nodes > 0
                    : snapshot.nodes.length > 0 && visibleNodes.length === 0) && (
                    <div className="graph-filter-notice" role="status">
                      {clusterGraph?.mode === "clusters" ? clusterGraph.total_nodes : snapshot.nodes.length} concepts hidden
                      by filters.{" "}
                      <button
                        type="button"
                        className="rail__clear"
                        onClick={() => {
                          setTypeFilter(new Set());
                          setStatusFilter(new Set());
                        }}
                      >
                        Clear
                      </button>
                    </div>
                  )}
                  {external?.data.truncated && external.key === `${activeKB}\u0000${view.scope ?? ""}` && (
                    <div className="graph-filter-notice" role="status">
                      Some links to other KBs are not drawn: the list is cut.
                    </div>
                  )}
                  {!readingOpen && !scopedMap && (
                    <Legend
                      snapshot={snapshot}
                      clusters={clusterView?.clusters}
                      open={clusterView?.unfolded}
                      grouping={groupable ? { grouped: clustered, onToggle: toggleGrouping } : undefined}
                    />
                  )}
                </GraphView>
              )}
            </div>
          )}
          </PanelBoundary>
        </main>

        {view.panel === "atlas" && !narrow && readingOpen && (
          <div
            id="reading-panel"
            className="overlay overlay--inspector"
            style={{ "--inspector-width": `${inspectorWidth}px` } as CSSProperties}
          >
            <Splitter
              value={inspectorWidth}
              min={INSPECTOR_MIN}
              max={inspectorLimit}
              defaultValue={inspectorFallback}
              edge="start"
              controls="reading-panel"
              label="Resize reading panel"
              onChange={setInspectorPref}
              onCommit={commitInspectorWidth}
            />
            {inspector}
          </div>
        )}
      </div>

      {narrow && sheet === "nav" && (
        <Sheet side="start" label="Navigation" onClose={() => setSheet(null)}>
          {rail(true)}
        </Sheet>
      )}
      {narrow && sheet === "inspector" && view.panel === "atlas" && (
        <Sheet side="end" label="Inspector" closeButton={!view.concept} onClose={() => setSheet(null)}>
          {inspector}
        </Sheet>
      )}

      {releasesOpen && <Releases onClose={() => setReleasesOpen(false)} />}

      <CommandPalette
        open={paletteOpen}
        kb={activeKB}
        filteredOut={hiddenIds}
        nodes={snapshot && snapshotKey.startsWith(`${activeKB}\u0000`) ? snapshot.nodes : NO_NODES}
        onClose={() => setPaletteOpen(false)}
        onSelect={openFromPalette}
      />
    </div>
    </SyncStatusContext.Provider>
  );
}

function toggle(set: Set<string>, value: string): Set<string> {
  const next = new Set(set);
  if (next.has(value)) next.delete(value);
  else next.add(value);
  return next;
}

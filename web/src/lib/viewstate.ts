/**
 * The URL is the view state.
 *
 * KB, scope, selected concept and the active panel all live in the query
 * string, so browser Back and Forward restore what the user was looking at and
 * a link to a concept is a link someone else can open. Nothing sensitive goes
 * here: a URL is logged by proxies, pasted into chats and kept in history, so
 * the bearer token never touches it.
 */

export type Panel =
  "atlas" | "kbmap" | "activity" | "work" | "health" | "artifacts" | "instructions" | "templates" | "secrets" | "settings" | "ext";

/** The panels of the Artifacts section, one tab each. */
export const ARTIFACT_PANELS: Panel[] = ["artifacts", "instructions", "templates", "secrets"];

/**
 * The tab an artifact of a kind opens in: the KB's instructions and its
 * templates have tabs of their own, every other kind (skill, subagent, hook,
 * MCP server) is the agent kit.
 */
export function artifactPanel(kind: string): "artifacts" | "instructions" | "templates" {
  return kind === "instructions" ? "instructions" : kind === "template" ? "templates" : "artifacts";
}

/**
 * The page filters (Work, Activity, Health): short URL keys, each read only on
 * its own panel, so a filtered page is a link and Back restores it. A key that
 * is absent is the default (a Map or an author not chosen, the 7-day window,
 * the Users tab, the agenda); a switch is `1`. The App empties them when the
 * panel or the KB changes, and puts them back when the reader closes a concept
 * opened from the page.
 */
export const PAGE_FILTER_KEYS: Partial<Record<Panel, readonly string[]>> = {
  work: ["wmap", "wstatus", "wstale"],
  activity: ["since", "author", "amap", "svmap", "atab", "upkeep"],
  health: ["hview"],
};

export type PageFilters = Record<string, string>;

export interface ViewState {
  kb: string | null;
  scope: string | null;
  concept: string | null;
  panel: Panel;
  /** The selected artifact, `kind/name`: only on the agent kit and Templates panels. */
  artifact: string | null;
  /** Health's own Map filter: only on the Health panel; the rail's scope never reaches it. */
  hmap: string | null;
  /** The dashboard open in the Work page: only on the work panel; absent is the default board. */
  dashboard: string | null;
  /** The tab open in Settings: only on the settings panel; absent is the first tab. */
  stab: string | null;
  /** The plugin view open, `<plugin>/<name>`: only on the ext panel. */
  ext: string | null;
  /** `nodes` forces the flat graph on a KB above the cluster threshold; absent is clusters. */
  graph: "nodes" | null;
  /** The open cluster's id: at most one, opening another folds the first. */
  unfold: string[];
  /** The open page's own filters (`PAGE_FILTER_KEYS`). */
  filters: PageFilters;
}

export function readViewState(search: string = window.location.search): ViewState {
  const params = new URLSearchParams(search);
  const param = params.get("panel");
  // Observatory and Maintenance became Health (D338); Services became the
  // Secrets page, grouped by Service, and the pending Sources a Work column, and
  // Paths a part of Settings (D818): their old links still land there rather than on the atlas.
  let panel: Panel =
    param === "maintenance" || param === "observatory"
      ? "health"
      : // Retired was a tab of Activity: its retirements are on the timeline now.
        param === "retired"
        ? "activity"
        : param === "services"
          ? "secrets"
          : param === "sources"
            ? "work"
            : param === "paths"
              ? "settings"
              : param === "components"
                ? "settings"
                : param === "kbmap" ||
                  param === "activity" ||
                  param === "work" ||
                  param === "health" ||
                  param === "artifacts" ||
                  param === "instructions" ||
                  param === "templates" ||
                  param === "secrets" ||
                  param === "settings" ||
                  param === "ext"
                ? param
                : "atlas";
  // An artifact link from before the section had tabs (D1057) opens the tab of its kind.
  const linked = panel === "artifacts" ? params.get("artifact") : null;
  if (linked) {
    const tab = artifactPanel(linked.slice(0, linked.indexOf("/")));
    if (tab !== "artifacts") panel = tab;
  }
  return {
    kb: params.get("kb"),
    scope: params.get("scope"),
    // A concept is shown only by the atlas: on another panel nothing draws it,
    // so a link that carries one does not keep it.
    concept: panel === "atlas" ? params.get("concept") : null,
    panel,
    // An artifact without its panel is ignored, not carried to another one.
    artifact: panel === "artifacts" || panel === "templates" ? params.get("artifact") : null,
    hmap: panel === "health" ? params.get("hmap") : null,
    ext: panel === "ext" ? params.get("ext") : null,
    stab: panel === "settings" ? params.get("stab") || null : null,
    dashboard: panel === "work" ? params.get("dashboard") || null : null,
    graph: params.get("graph") === "nodes" ? "nodes" : null,
    // At most one cluster is open (an accordion): a list from an older link keeps its last.
    unfold: (params.get("unfold") ?? "").split(",").filter((id) => id.startsWith("c:")).slice(-1),
    filters: Object.fromEntries(
      (PAGE_FILTER_KEYS[panel] ?? []).flatMap((key) => {
        const value = params.get(key);
        return value ? [[key, value]] : [];
      }),
    ),
  };
}

export function viewStateToSearch(view: ViewState): string {
  const params = new URLSearchParams();
  if (view.kb) params.set("kb", view.kb);
  if (view.scope) params.set("scope", view.scope);
  if (view.concept) params.set("concept", view.concept);
  if (view.panel !== "atlas") params.set("panel", view.panel);
  if ((view.panel === "artifacts" || view.panel === "templates") && view.artifact)
    params.set("artifact", view.artifact);
  if (view.panel === "health" && view.hmap) params.set("hmap", view.hmap);
  if (view.panel === "settings" && view.stab) params.set("stab", view.stab);
  if (view.panel === "ext" && view.ext) params.set("ext", view.ext);
  if (view.panel === "work" && view.dashboard) params.set("dashboard", view.dashboard);
  if (view.graph === "nodes") params.set("graph", "nodes");
  if (view.unfold.length > 0) params.set("unfold", view.unfold.join(","));
  for (const key of PAGE_FILTER_KEYS[view.panel] ?? []) {
    const value = view.filters[key];
    if (value) params.set(key, value);
  }
  const query = params.toString();
  return query ? `?${query}` : "";
}

/**
 * pushView adds a history entry; replaceView rewrites the current one. The
 * distinction matters: selecting a concept is a navigation the user expects
 * Back to undo, while the initial "which KB did we land on" resolution is not.
 */
export function pushView(view: ViewState): void {
  const search = viewStateToSearch(view);
  // The same URL is no step to go Back to: a click on the current rail item adds none.
  if (search === window.location.search) return;
  window.history.pushState(null, "", search || window.location.pathname);
}

const PANEL_TITLES: Record<Panel, string> = {
  atlas: "Atlas",
  kbmap: "KB map",
  activity: "Activity",
  work: "Work",
  health: "Health",
  artifacts: "Agent kit",
  instructions: "Instructions",
  templates: "Templates",
  secrets: "Secrets",
  settings: "Settings",
  ext: "Extension",
};

/** The tab title of a view: `KB · panel · concept`, so each history entry reads as what it shows. */
export function viewTitle(view: ViewState, conceptTitle?: string | null, extTitle?: string | null): string {
  const panel = view.panel === "ext" && view.ext ? extTitle || view.ext : PANEL_TITLES[view.panel];
  const concept = view.panel === "atlas" ? (conceptTitle || view.concept) : null;
  return [view.kb, panel, concept].filter(Boolean).join(" · ") || "Cartographer Atlas";
}

export function replaceView(view: ViewState): void {
  window.history.replaceState(null, "", viewStateToSearch(view) || window.location.pathname);
}

import { useEffect, useState, type CSSProperties } from "react";
import { fetchServerVersion } from "../api/client";
import type { Extensions, Overview } from "../api/types";
import { ARTIFACT_PANELS, type Panel } from "../lib/viewstate";
import { collectionVar } from "../lib/palette";
import { Count } from "./Count";
import { Icon, isIconName, type IconName } from "./Icon";
import { Bone, LoadingRegion } from "./Page";

interface Props {
  overview: Overview | null;
  /** The KB the overview belongs to: a new one deals the list in again. */
  overviewKB?: string;
  scope: string | null;
  panel: Panel;
  /** The KB's artifact count, or null when this principal may not open the
   *  Artifacts panel (D238): the entry is then not drawn at all. */
  artifactsTotal: number | null;
  /** Whether this principal may open the Secrets panel (whole-KB, like Artifacts). */
  secretsAllowed?: boolean;
  /** An expected Surveyor is silent: Health's mark lights as for a problem (D1901). */
  componentAlarm?: boolean;
  /** Approved plugin views and apps (D1938): the "Extensions" group exists only when there are any; `activeExt` is `<plugin>/<name>`. */
  extensions?: Extensions;
  activeExt?: string | null;
  onExtension?(id: string): void;
  collapsed: boolean;
  /** False inside the narrow-layout sheet, which closes instead. */
  collapsible?: boolean;
  typeFilter: Set<string>;
  statusFilter: Set<string>;
  onScope(scope: string | null): void;
  onPanel(panel: Panel): void;
  onToggleCollapsed(): void;
  onToggleType(type: string): void;
  onToggleStatus(status: string): void;
  onClearFilters(): void;
  /** The server version, at the foot of the rail, opens the release history (D862). */
  onOpenReleases?(): void;
}

export function LeftRail({
  overview,
  overviewKB = "",
  scope,
  panel,
  artifactsTotal,
  secretsAllowed = false,
  componentAlarm = false,
  extensions,
  activeExt = null,
  onExtension,
  collapsed,
  collapsible = true,
  typeFilter,
  statusFilter,
  onScope,
  onPanel,
  onToggleCollapsed,
  onToggleType,
  onToggleStatus,
  onClearFilters,
  onOpenReleases,
}: Props) {
  const [version, setVersion] = useState<string | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    void fetchServerVersion(controller.signal).then(setVersion);
    return () => controller.abort();
  }, []);
  const versionLabel = version && (/^\d/.test(version) ? `v${version}` : version);
  // Health's mark is "something is wrong", not a count: the page counts in
  // kinds of issue, the overview only knows findings, and two numbers for one
  // thing read as a contradiction (D704). A finding is a problem (D947).
  const problems = overview?.lint.total ?? 0;
  const wrong = problems > 0 || componentAlarm;
  const activeCount = typeFilter.size + statusFilter.size;
  const filtersActive = activeCount > 0;
  // Type and Status filter the graph's nodes, so they exist only on the Atlas:
  // Health lists findings (some with no concept and so no type) and
  // Artifacts lists files, and neither reads the filters. The chips step aside
  // there rather than look applied while doing nothing. The selection lives
  // in App, so it is still applied on the way back to the Atlas.
  const nodeFilters = panel === "atlas";

  return (
    <nav className={`rail${collapsed ? " rail--collapsed" : ""}`} aria-label="Atlas navigation">
      <ul className="rail__panels">
        <li>
          <button
            type="button"
            className="rail__panel"
            aria-label="Atlas"
            title={collapsed ? "Atlas" : undefined}
            aria-current={panel === "atlas" ? "page" : undefined}
            onClick={() => onPanel("atlas")}
          >
            <span className="rail__glyph">
              <Icon name="atlas" />
            </span>
            <span className="rail__label">Atlas</span>
          </button>
        </li>
        <li>
          <button
            type="button"
            className="rail__panel"
            aria-label="Activity"
            title={collapsed ? "Activity" : undefined}
            aria-current={panel === "activity" ? "page" : undefined}
            onClick={() => onPanel("activity")}
          >
            <span className="rail__glyph">
              <Icon name="activity" />
            </span>
            <span className="rail__label">Activity</span>
          </button>
        </li>
        <li>
          <button
            type="button"
            className="rail__panel"
            aria-label="Work"
            title={collapsed ? "Work" : undefined}
            aria-current={panel === "work" ? "page" : undefined}
            onClick={() => onPanel("work")}
          >
            <span className="rail__glyph">
              <Icon name="work" />
            </span>
            <span className="rail__label">Work</span>
          </button>
        </li>
        <li>
          <button
            type="button"
            className="rail__panel"
            aria-label={wrong ? "Health, problems to decide" : "Health"}
            title={collapsed ? "Health" : undefined}
            aria-current={panel === "health" ? "page" : undefined}
            onClick={() => onPanel("health")}
          >
            <span className="rail__glyph">
              <Icon name="health" />
            </span>
            <span className="rail__label">Health</span>
            {wrong && <span className="rail__dot" aria-hidden="true" />}
          </button>
        </li>
        {(artifactsTotal !== null || secretsAllowed) && (
          <li>
            <button
              type="button"
              className="rail__panel"
              aria-label="Artifacts"
              title={collapsed ? "Artifacts" : undefined}
              aria-current={ARTIFACT_PANELS.includes(panel) ? "page" : undefined}
              onClick={() => onPanel("artifacts")}
            >
              <span className="rail__glyph">
                <Icon name="artifacts" />
              </span>
              <span className="rail__label">Artifacts</span>
            </button>
          </li>
        )}
        <li>
          <button
            type="button"
            className="rail__panel"
            aria-label="Settings"
            title={collapsed ? "Settings" : undefined}
            aria-current={panel === "settings" ? "page" : undefined}
            onClick={() => onPanel("settings")}
          >
            <span className="rail__glyph">
              <Icon name="settings" />
            </span>
            <span className="rail__label">Settings</span>
          </button>
        </li>
      </ul>

      {extensions && extensions.views.length + extensions.apps.length + (extensions.pages?.length ?? 0) > 0 && (
        <section className="rail__ext" aria-label="Extensions">
          <h2 className="rail__title">Extensions</h2>
          <ul className="rail__ext-list">
            {extensions.views.map((v) => {
              const id = `${v.plugin}/${v.name}`;
              return (
                <li key={id}>
                  <button
                    type="button"
                    className="rail__panel"
                    aria-label={v.title}
                    title={collapsed ? v.title : undefined}
                    aria-current={panel === "ext" && activeExt === id ? "page" : undefined}
                    onClick={() => onExtension?.(id)}
                  >
                    <RailGlyph name={v.icon} fallback="extension" label={v.title} />
                  </button>
                </li>
              );
            })}
            {(extensions.pages ?? []).map((p) => {
              const id = `page:${p.plugin}`;
              return (
                <li key={id}>
                  <button
                    type="button"
                    className="rail__panel"
                    aria-label={p.title}
                    title={collapsed ? p.title : undefined}
                    aria-current={panel === "ext" && activeExt === id ? "page" : undefined}
                    onClick={() => onExtension?.(id)}
                  >
                    <RailGlyph name="extension" fallback="extension" label={p.title} />
                  </button>
                </li>
              );
            })}
            {extensions.apps.map((a) => {
              const host = appHost(a.url);
              return (
                host && (
                  <li key={`${a.plugin}/${a.name}`}>
                    <a
                      className="rail__panel"
                      href={a.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      aria-label={`${a.title}, opens ${host} in a new tab`}
                      title={collapsed ? a.title : undefined}
                    >
                      <RailGlyph name={a.icon} fallback="extension" label={a.title} />
                    </a>
                  </li>
                )
              );
            })}
          </ul>
        </section>
      )}

      {!collapsed && (
        <div
          className="rail__scroll"
          onScroll={(event) => {
            const el = event.currentTarget;
            if (el.scrollTop > 0 !== el.hasAttribute("data-scrolled"))
              el.toggleAttribute("data-scrolled", el.scrollTop > 0);
          }}
        >
          <section className="rail__section">
            {!overview && <RailSkeleton />}
            {(["map", "journal"] as const).map((kind, groupIndex, kinds) => {
              // An archive map is listed after the live ones (D820); the sort is
              // stable, so each half keeps the server's order.
              const group = (overview?.collections ?? [])
                .filter((c) => (c.kind === "journal" ? "journal" : "map") === kind)
                .sort((a, b) => Number(a.archive === true) - Number(b.archive === true));
              if (group.length === 0) return null;
              // The whole atlas heads the first list shown: one row among the
              // others, set apart only by its mark.
              const first = kinds
                .slice(0, groupIndex)
                .every(
                  (k) => !(overview?.collections ?? []).some((c) => (c.kind === "journal" ? "journal" : "map") === k),
                );
              return (
                <div key={`${overviewKB}:${kind}`} className="rail__group">
                  <h2 className="rail__title">{kind === "journal" ? "Journals" : "Maps"}</h2>
                  <ul className="rail__collections">
                    {group.map((collection, i) => (
                      <li
                        key={collection.name}
                        className="rail__deal"
                        style={{ "--deal": i + (first ? 1 : 0) } as CSSProperties}
                      >
                        <button
                          type="button"
                          className="rail__collection"
                          title={collection.description}
                          aria-current={scope === collection.name ? "true" : undefined}
                          onClick={() => onScope(collection.name)}
                        >
                          <span
                            className="rail__swatch"
                            aria-hidden="true"
                            style={{ background: collectionVar(collection.name) }}
                          />
                          <span className="rail__collection-text">
                            <span className="rail__collection-name">{collection.title || collection.name}</span>
                            {/* Hidden from the accessibility tree: the title above already describes the button. */}
                            {collection.description && (
                              <span className="rail__collection-description" aria-hidden="true">
                                {collection.description}
                              </span>
                            )}
                          </span>
                          {/* A Map already titled as an archive (Archive, Archivio, Archiv…) needs no badge saying so. */}
                          {collection.archive && !/^archiv/i.test(collection.title || collection.name) && (
                            <span className="rail__archive">Archive</span>
                          )}
                          <span className="rail__collection-count">
                            <Count value={collection.concepts} />
                          </span>
                        </button>
                      </li>
                    ))}
                  </ul>
                </div>
              );
            })}
            {overview?.collections.length === 0 && (
              <p className="rail__empty">No Maps are visible to you in this KB.</p>
            )}
          </section>

          {nodeFilters && filtersActive && (
            <button type="button" className="rail__clear" onClick={onClearFilters}>
              <Icon name="close" size={14} />
              Clear {activeCount} filter{activeCount === 1 ? "" : "s"}
            </button>
          )}
          {nodeFilters && (
            <>
              <FilterSection
                title="Type"
                counts={overview?.concepts.by_type ?? {}}
                active={typeFilter}
                onToggle={onToggleType}
              />
              <FilterSection
                title="Status"
                counts={overview?.concepts.by_status ?? {}}
                active={statusFilter}
                onToggle={onToggleStatus}
              />
            </>
          )}
        </div>
      )}

      {/* The foot of the rail: the collapse toggle (at the top it took a whole
          row of its own above the navigation) and the server version, which is
          about the install rather than the KB, so it stays out of the top bar. */}
      {(collapsible || (versionLabel && !collapsed)) && (
        <div className="rail__foot">
          {collapsible && (
            <button
              type="button"
              className="rail__collapse button button--icon"
              onClick={onToggleCollapsed}
              aria-label={collapsed ? "Expand navigation" : "Collapse navigation"}
              aria-expanded={!collapsed}
            >
              <Icon name={collapsed ? "panel-open" : "panel-close"} />
            </button>
          )}
          {versionLabel && !collapsed && (
            <button
              type="button"
              className="rail__version"
              title="Release history"
              aria-haspopup="dialog"
              aria-label={`Meridian version ${versionLabel}: release history`}
              onClick={onOpenReleases}
            >
              {versionLabel}
            </button>
          )}
        </div>
      )}
    </nav>
  );
}

/** The host an app entry opens, or null for a URL that is not plain http(s): such an entry is not drawn. */
function appHost(url: string): string | null {
  try {
    const u = new URL(url);
    return u.protocol === "https:" || u.protocol === "http:" ? u.host : null;
  } catch {
    return null;
  }
}

/** The glyph and label of an extension entry; an icon this Atlas does not draw falls back to the default. */
function RailGlyph({ name, fallback, label }: { name: string; fallback: IconName; label: string }) {
  return (
    <>
      <span className="rail__glyph">
        <Icon name={isIconName(name) ? name : fallback} />
      </span>
      <span className="rail__label">{label}</span>
    </>
  );
}

/**
 * The Maps before the overview arrives: the shape of the list they land in,
 * in the same bones the pages load with, so the rail and the page fill in as
 * one motion.
 */
export function RailSkeleton() {
  return (
    <LoadingRegion label="Reading the Maps">
      <div className="rail__group">
        <h2 className="rail__title">
          <Bone w="34%" h={10} />
        </h2>
        <ul className="rail__collections">
          {[72, 58, 80, 64, 50].map((w, i) => (
            <li key={i}>
              <div className="rail__collection rail__collection--bone">
                <Bone w={10} h={10} className="rail__swatch" />
                <Bone w={`${w}%`} h={12} />
                <Bone w={16} h={10} className="rail__collection-count" />
              </div>
            </li>
          ))}
        </ul>
      </div>
    </LoadingRegion>
  );
}

function FilterSection({
  title,
  counts,
  active,
  onToggle,
}: {
  title: string;
  counts: Record<string, number>;
  active: Set<string>;
  onToggle(value: string): void;
}) {
  const entries = Object.entries(counts).sort((a, b) => b[1] - a[1]);
  if (entries.length === 0) return null;
  return (
    <section className="rail__section">
      <h2 className="rail__title">{title}</h2>
      <ul className="rail__chips">
        {entries.map(([value, count]) => (
          <li key={value}>
            <button type="button" className="chip" aria-pressed={active.has(value)} onClick={() => onToggle(value)}>
              {value}
              <span className="chip__count">{count}</span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

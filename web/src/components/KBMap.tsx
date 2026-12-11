import { useEffect, useRef, useState, type CSSProperties, type ReactElement } from "react";
import { ApiError, fetchKBMap, fetchKBPulse } from "../api/client";
import { currentSource, pollIntervalMs } from "../api/static";
import type { KBMap as KBMapData } from "../api/types";
import { Page, PageHeader, PageSection } from "./Page";
import { EmptyState, ErrorState } from "./States";

interface Props {
  /** A map the app fetched a moment ago: used as the first answer, and a fetch
   *  younger than one poll is not repeated at mount. */
  initial?: { map: KBMapData; at: number } | null;
  /** Opens the KB's own atlas. */
  onOpenKB(name: string): void;
  /** Each answer, so the app keeps the latest as the next panel's seed. */
  onLoaded?(map: KBMapData): void;
  /** The server has no such route (an older one): the app hides the entry. */
  onUnavailable?(): void;
}

const weekText = (n?: number) => (n === undefined ? "–" : n === 0 ? "no changes" : `${n} ${n === 1 ? "change" : "changes"} / 7d`);
const weekTitle = (n?: number) => (n === undefined ? "Page changes of the last 7 days: not available" : (n === 0 ? "No page changes in the last 7 days" : `${n} page ${n === 1 ? "change" : "changes"} in the last 7 days`));

/** The 7-day activity bar and its caption: always drawn, a placeholder until every KB has answered. */
function KBBar({ changes, answered, share, max }: { changes?: number; answered: boolean; share(n?: number): number; max: number }) {
  const known = answered && changes !== undefined;
  const label = known
    ? `${changes === 0 ? "no" : changes} page ${changes === 1 ? "change" : "changes"} in 7 days; log scale against the busiest KB (${max})`
    : answered
      ? "7-day activity not available"
      : "7-day activity loading";
  return (
    <span className="kbmap__activity">
      <span className="kbmap__bar" role="img" aria-label={label} title={label} data-state={known ? "ready" : answered ? "failed" : "loading"}>
        {known ? (changes ?? 0) > 0 && <span style={{ width: `${share(changes)}%` }} /> : !answered ? <span className="skeleton kbmap__bar-skeleton" /> : null}
      </span>
      <span className="kbmap__caption" aria-hidden="true">7-day activity</span>
    </span>
  );
}

// "relations" covers the dependencies and the contained KBs: one flag says either failed.
function unavailableText(reason?: string): string {
  if (reason === "no_origin_head") return "the remote has not been fetched yet, sync first";
  if (reason === "read_failed") return "the relations could not be read from the KB's git history; the cause is in the server log, then sync and reload";
  return "the relations could not be read; the cause is in the server log, then sync and reload";
}

/**
 * The KB map: one tree per hierarchy (a KB above the KBs under it), then the
 * standalone KBs. The server decides what is visible and what is counted; this
 * draws it. Every card has the same rows (name, pages, activity bar, week and
 * findings, relations), so a late answer or an optional row never changes a
 * card's height; the activity bars wait until every KB's figures have settled,
 * so they do not rescale one by one.
 */
export function KBMap({ initial, onOpenKB, onLoaded, onUnavailable }: Props) {
  const [map, setMap] = useState<KBMapData | null>(initial?.map ?? null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [pulse, setPulse] = useState<Record<string, { findings?: number; changes?: number }>>({});

  // Each KB's findings and week of commits, read once per set of KBs: a summary, not a live counter.
  const names = map?.nodes.filter((n) => n.ready).map((n) => n.name).join(",") ?? "";
  useEffect(() => {
    const current = names ? names.split(",") : [];
    // A KB gone from the set (unmounted, not ready) loses its figures: they must not scale the others.
    setPulse((prev) => Object.fromEntries(Object.entries(prev).filter(([k]) => current.includes(k))));
    if (!names) return;
    const controller = new AbortController();
    for (const name of current) {
      fetchKBPulse(name, controller.signal)
        .then((p) => setPulse((prev) => ({ ...prev, [name]: p })))
        // A failed read settles the KB with no figures ("–"), so the bars are not held back for ever.
        .catch(() => {
          if (!controller.signal.aborted) setPulse((prev) => ({ ...prev, [name]: {} }));
        });
    }
    return () => controller.abort();
  }, [names]);

  // A tree panel that scrolls sideways says so: `data-more` names the sides that hold more cards
  // ("start", "end" or "both"; absent when everything fits), and the CSS draws a scrollbar and an edge fade from it.
  const forest = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const root = forest.current;
    if (!root) return;
    const panels = [...root.querySelectorAll<HTMLElement>(":scope > .kbmap__tree")];
    const update = (el: HTMLElement) => {
      const start = el.scrollLeft > 1;
      const end = el.scrollLeft + el.clientWidth < el.scrollWidth - 1;
      const more = start && end ? "both" : start ? "start" : end ? "end" : "";
      if (more) el.setAttribute("data-more", more);
      else el.removeAttribute("data-more");
    };
    const cleanups = panels.map((el) => {
      const onScroll = () => update(el);
      el.addEventListener("scroll", onScroll, { passive: true });
      const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => update(el));
      observer?.observe(el);
      if (el.firstElementChild) observer?.observe(el.firstElementChild);
      update(el);
      return () => {
        el.removeEventListener("scroll", onScroll);
        observer?.disconnect();
      };
    });
    return () => cleanups.forEach((c) => c());
  }, [map]);

  // The answer carries an ETag, so a poll that finds nothing new is a 304.
  useEffect(() => {
    let stopped = false;
    let controller: AbortController | null = null;
    const load = () => {
      if (stopped || document.visibilityState !== "visible") return;
      controller?.abort();
      controller = new AbortController();
      const mine = controller;
      fetchKBMap(mine.signal)
        .then((next) => {
          if (stopped || mine.signal.aborted) return;
          setMap(next);
          setError(null);
          onLoaded?.(next);
        })
        .catch((err: unknown) => {
          if (stopped || mine.signal.aborted) return;
          setError(err);
          if (err instanceof ApiError && err.status === 404) onUnavailable?.();
        });
    };
    const interval = pollIntervalMs(currentSource());
    if (!initial || Date.now() - initial.at >= interval) load();
    const timer = window.setInterval(load, interval);
    document.addEventListener("visibilitychange", load);
    return () => {
      stopped = true;
      controller?.abort();
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", load);
    };
    // `initial` seeds the first render only: a later change must not refetch.
  }, [attempt]);

  if (error && !map) return <ErrorState error={error} onRetry={() => setAttempt((n) => n + 1)} />;
  if (!map) return <Page label="KB map" busy>{null}</Page>;
  if (map.nodes.length === 0) {
    return <EmptyState title="No Knowledge Base is visible" detail="Nothing is mounted that your token can read." />;
  }

  const byName = new Map(map.nodes.map((n) => [n.name, n]));
  // Children of each KB: the KBs that depend on it. A KB with several parents is
  // drawn under the first one and names the others.
  // Which edges make the tree: when the server reports any `contains`, the containment
  // tree (a parent contains its children) and the dependencies become chips over it;
  // otherwise the dependency tree (a KB is the parent of the KBs that depend on it).
  // An older server omits `contains`: that is none.
  const grouped = (map.contains ?? []).length > 0;
  const treeEdges = grouped
    ? (map.contains ?? []).map((r) => ({ parent: r.from, child: r.to }))
    : map.relations.map((r) => ({ parent: r.to, child: r.from }));
  const parentsOf = new Map<string, string[]>();
  for (const e of treeEdges) parentsOf.set(e.child, [...(parentsOf.get(e.child) ?? []), e.parent]);
  const needs = new Map<string, string[]>();
  for (const r of map.relations) needs.set(r.from, [...(needs.get(r.from) ?? []), r.to].sort());
  const childrenOf = new Map<string, string[]>();
  for (const [child, parents] of parentsOf) {
    const first = [...parents].sort()[0] ?? "";
    childrenOf.set(first, [...(childrenOf.get(first) ?? []), child].sort());
  }
  // A root is a KB with children and no parent, even when each of its children is
  // drawn under another parent.
  const dependentsOf = new Map<string, string[]>();
  for (const e of treeEdges) dependentsOf.set(e.parent, [...(dependentsOf.get(e.parent) ?? []), e.child]);
  const roots = map.nodes
    .filter((n) => !parentsOf.has(n.name) && dependentsOf.has(n.name))
    .map((n) => n.name)
    .sort();
  // A KB no tree reaches (a cycle of relations) is listed as standalone, never dropped.
  const reached = new Set<string>();
  const walk = (name: string) => {
    if (reached.has(name)) return;
    reached.add(name);
    for (const k of childrenOf.get(name) ?? []) walk(k);
  };
  roots.forEach(walk);
  const standalone = map.nodes
    .filter((n) => !reached.has(n.name))
    .map((n) => n.name)
    .sort();
  // One hue per hierarchy, shared by the root and every KB under it; a standalone KB is neutral.
  const family = new Map<string, number>();
  roots.forEach((root, i) => {
    const paint = (name: string) => {
      if (family.has(name)) return;
      family.set(name, (i % 12) + 1);
      for (const k of childrenOf.get(name) ?? []) paint(k);
    };
    paint(root);
  });
  // The week's page changes, against the busiest KB on a log scale: which KBs are alive right now.
  const maxChanges = Math.max(1, ...Object.values(pulse).map((p) => p.changes ?? 0));
  // Settled: every ready KB has answered (or failed); until then the bars are placeholders.
  const settled = map.nodes.filter((n) => n.ready).every((n) => pulse[n.name] !== undefined);
  const share = (n?: number) => Math.round((100 * Math.log1p(n ?? 0)) / Math.log1p(maxChanges));
  const linksFrom = new Map<string, KBMapData["links"]>();
  for (const l of map.links) linksFrom.set(l.from, [...(linksFrom.get(l.from) ?? []), l]);

  const card = (name: string) => {
    const node = byName.get(name);
    const others = (parentsOf.get(name) ?? []).slice().sort().slice(1);
    // Dependents drawn under another parent: named here, so the relation is not lost.
    const drawn = new Set(childrenOf.get(name) ?? []);
    const elsewhere = (dependentsOf.get(name) ?? []).filter((d) => !drawn.has(d)).sort();
    const out = linksFrom.get(name) ?? [];
    return (
      <button
        type="button"
        className="kbmap__card"
        data-ready={node?.ready === false ? "false" : undefined}
        data-root={childrenOf.has(name) && !parentsOf.has(name) ? "true" : undefined}
        style={family.has(name) ? ({ "--kbmap-hue": `var(--hue-${family.get(name)})` } as CSSProperties) : undefined}
        onClick={() => onOpenKB(name)}
      >
        <span className="kbmap__name" title={name}>{name}</span>
        <span className="kbmap__meta">
          {node?.concepts_total !== undefined ? `${node.concepts_total} pages` : ""}
          {node?.ready === false ? " · loading" : ""}
        </span>
        <KBBar changes={pulse[name]?.changes} answered={settled && pulse[name] !== undefined} share={share} max={maxChanges} />
        <span className="kbmap__pulse">
          <span className="kbmap__week" title={weekTitle(pulse[name]?.changes)}>
            {pulse[name] === undefined ? "–" : weekText(pulse[name].changes)}
          </span>
          {(pulse[name]?.findings ?? 0) > 0 && (
            <span className="kbmap__findings">{`${pulse[name]?.findings} finding${pulse[name]?.findings === 1 ? "" : "s"}`}</span>
          )}
        </span>
        <span className="kbmap__foot">
          {elsewhere.length > 0 && (
            <span className="kbmap__meta">{`${grouped ? "also contains" : "needed by"} ${elsewhere.join(", ")}`}</span>
          )}
          {others.length > 0 && <span className="kbmap__meta">{`${grouped ? "also in" : "also depends on"} ${others.join(", ")}`}</span>}
        {grouped && (needs.get(name) ?? []).length > 0 && (
          <span className="kbmap__links">
            {(needs.get(name) ?? []).map((d) => (
              <span key={d} className="kbmap__chip">{`needs ${d}`}</span>
            ))}
          </span>
        )}
        {out.length > 0 && (
          <span className="kbmap__links">
            {out.map((l) => (
              <span key={l.to} className="kbmap__chip">{`→ ${l.to} · ${l.count}`}</span>
            ))}
          </span>
        )}
        </span>
      </button>
    );
  };

  // Leaves of a hierarchy: the widest level never has more nodes, so they size the cards.
  const leavesOf = (name: string): number => {
    const kids = childrenOf.get(name) ?? [];
    return kids.length === 0 ? 1 : kids.reduce((sum, k) => sum + leavesOf(k), 0);
  };
  const tree = (name: string, depth: number): ReactElement => {
    const kids = childrenOf.get(name) ?? [];
    return (
      <li key={name} className="kbmap__node">
        {card(name)}
        {kids.length > 0 && <ul className="kbmap__children">{kids.map((k) => tree(k, depth + 1))}</ul>}
      </li>
    );
  };

  return (
    <Page label="KB map" className="kbmap">
      <PageHeader
        eyebrow="KB map"
        title={`${map.nodes.length} Knowledge Bases`}
        subtitle={map.truncated ? "The link counts are a lower bound: the server stopped counting." : undefined}
      />
      {roots.length > 0 && (
        <PageSection title="Hierarchies" id="kbmap-trees" count={roots.length}>
          <div className="kbmap__forest" ref={forest}>
            {roots.map((root) => (
              <ul
                key={root}
                className="kbmap__tree"
                aria-label={`Hierarchy of ${root}`}
                style={{ "--kbmap-hue": `var(--hue-${family.get(root)})`, "--kbmap-leaves": leavesOf(root) } as CSSProperties}
              >
                {tree(root, 0)}
              </ul>
            ))}
          </div>
        </PageSection>
      )}
      {standalone.length > 0 && (
        <PageSection title="Standalone" id="kbmap-standalone" count={standalone.length}>
          <div className="kbmap__grid">
            {standalone.map((name) => (
              <div key={name}>{card(name)}</div>
            ))}
          </div>
        </PageSection>
      )}
      {map.nodes.some((n) => n.relations_unavailable) && (
        <PageSection title="Relations unavailable" id="kbmap-unavailable">
          <ul aria-label="Relations unavailable">
            {map.nodes
              .filter((n) => n.relations_unavailable)
              .map((n) => (
                <li key={n.name}>{`${n.name}: ${unavailableText(n.relations_unavailable_reason)}`}</li>
              ))}
          </ul>
        </PageSection>
      )}
      {map.links.length > 0 && (
        <PageSection title="Cross-KB links" id="kbmap-links" count={map.links.length}>
          <ul aria-label="Cross-KB links">
            {map.links.map((l) => (
              <li key={`${l.from}>${l.to}`}>{`${l.from} → ${l.to} (${l.count})`}</li>
            ))}
          </ul>
        </PageSection>
      )}
    </Page>
  );
}

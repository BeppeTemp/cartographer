import { useEffect, useMemo, useState, type CSSProperties } from "react";
import { fetchArtifact } from "../api/client";
import type { Artifact, ArtifactClient, ArtifactFile, ArtifactKindInfo, ArtifactList } from "../api/types";
import { DocsLink } from "./DocsLink";
import { Markdown } from "./Markdown";
import {
  CatalogSkeleton,
  BoldCount,
  FilterChip,
  FilterChips,
  Hero,
  HeroRow,
  Page,
  PageHeader,
  TextSkeleton,
  SubtitleBone,
  TemplatesSkeleton,
  TitleBone,
} from "./Page";
import { FindingBadge } from "./FindingBadge";
import { TemplateCards } from "./TemplateCards";
import { ContentBoundary } from "./ErrorBoundary";
import { EmptyState, ErrorState } from "./States";

/** What each kind is, said once where the overview introduces it. */
const KIND_ABOUT: Record<string, string> = {
  skill: "Procedures an agent loads when its description matches the task.",
  agent: "Subagents a client can hand a task to.",
  hook: "Commands a client runs on its own events.",
  mcp: "MCP servers the KB asks its clients to connect.",
  instructions: "The KB's standing orders, written into each client's instruction file.",
  template: "The shape a new concept of a type starts from.",
};

/** Kinds in reading order: what an agent does, then what it is told. Used only
 *  when the server does not send its own list (`kinds`, D864). */
const KINDS: [string, string][] = [
  ["skill", "Skills"],
  ["agent", "Subagents"],
  ["hook", "Hooks"],
  ["mcp", "MCP servers"],
  ["instructions", "Instructions"],
  ["template", "Templates"],
];

/** Each kind's mark: a glyph and a fixed hue from the wheel, so a kind is
 *  recognised at a glance on its tile, its filter and its detail. */
const KIND_MARK: Record<string, { glyph: string; hue: string }> = {
  skill: { glyph: "◆", hue: "var(--hue-1)" },
  agent: { glyph: "◉", hue: "var(--hue-3)" },
  hook: { glyph: "↯", hue: "var(--hue-2)" },
  mcp: { glyph: "⌁", hue: "var(--hue-8)" },
  instructions: { glyph: "¶", hue: "var(--hue-5)" },
  template: { glyph: "▢", hue: "var(--hue-4)" },
};

/** The kinds each tab of the section lists: Instructions has a page of its own. */
const SECTION_KINDS: Record<"kit" | "templates", string[]> = {
  kit: ["skill", "agent", "hook", "mcp"],
  templates: ["template"],
};

function KindMark({ kind }: { kind: string }) {
  const mark = KIND_MARK[kind] ?? { glyph: "•", hue: "var(--text-muted)" };
  return (
    <span className="kind-mark" aria-hidden="true" style={{ "--kind": mark.hue } as CSSProperties}>
      {mark.glyph}
    </span>
  );
}

type Slice = "used" | "idle" | "flagged" | null;

const artifactId = (a: Pick<Artifact, "kind" | "name">) => `${a.kind}/${a.name}`;

/** The lint check that flags a skill or agent nobody uses (D1043). */
const UNUSED_CHECK = "artifact_unused";
const isUnused = (a: Artifact) => !!a.findings?.some((f) => f.check === UNUSED_CHECK);

/**
 * The "Last used" cell of a skill or agent (D326): a neutral label. Whether an
 * artifact goes unused is the server's verdict, shown in Health (D1043); the
 * card never judges by thresholds of its own. Null for kinds the scanner does
 * not follow (hooks, MCP descriptors, instructions, templates).
 */
function lastUsed(a: Artifact): { text: string } | null {
  if (a.kind !== "skill" && a.kind !== "agent") return null;
  if (a.last_used === undefined) return null; // an older server: say nothing rather than "never"
  const provider = a.last_used_provider ? ` (${a.last_used_provider})` : "";
  if (!a.last_used || a.last_used_days_ago == null) return { text: "never used" };
  const days = a.last_used_days_ago;
  const when = days === 0 ? "today" : days === 1 ? "1 day ago" : `${days} days ago`;
  // Listed in a client's catalogue but never invoked is no use: it reads as one.
  if (a.last_used_catalog_only) return { text: "never used" };
  return { text: `${when}${provider}` };
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / 1024 / 1024).toFixed(1)} MiB`;
}

/** What a client mode means, shown when the server gives no reason (D1656). */
const MODE_HINT: Record<NonNullable<ArtifactClient["mode"]>, string> = {
  native: "Installed as it is.",
  degraded: "Installed as a skill: this client has no subagents.",
  skipped: "Not installed on this client.",
  unverified: "Installed, but nobody has verified it works on this client.",
};

/**
 * The Artifacts panel (D238): what this KB ships to agent clients, for a
 * human to read. A list grouped by kind on one side, the selected artifact's
 * metadata and files on the other; the selection is URL state, so Back and a
 * shared link both work. Read-only, like the rest of the UI API.
 */
export function Artifacts({
  section = "kit",
  kb,
  list,
  loading,
  error,
  selected,
  narrow,
  onSelect,
  onRetry,
  onFailure,
  titleOf = () => undefined,
  typeCount = () => 0,
  onOpenConcept,
  hrefOf,
  onFilterType,
  onOpenHealth,
  tabs,
}: {
  /** Which tab this is: the agent kit (skills, subagents, hooks, MCP servers) or the templates. */
  section?: "kit" | "templates";
  /** The section tabs (Agent kit · Instructions · Templates · Secrets), drawn under the header. */
  tabs?: React.ReactNode;
  titleOf?(id: string): string | undefined;
  /** How many concepts carry a type: a template's reach. */
  typeCount?(type: string): number;
  onOpenConcept?(id: string): void;
  /** The Atlas address of a page of this KB, for the wiki-links of a file. */
  hrefOf?(id: string): string;
  /** Opens the atlas filtered to one concept type. */
  onFilterType?(type: string): void;
  /** Opens Health, where an unused skill or agent is listed as a problem (D1043). */
  onOpenHealth?(): void;
  kb: string;
  list: ArtifactList | null;
  loading: boolean;
  error: unknown;
  selected: string | null;
  narrow: boolean;
  onSelect(id: string | null): void;
  onRetry(): void;
  /** True when the failure was handled (a 401 sends the user to sign in). */
  onFailure(err: unknown): boolean;
}) {
  // One kind at a time, or all of them: a KB with twenty skills must not make
  // its two hooks a scroll away.
  const [kind, setKind] = useState<string | null>(null);
  const [slice, setSlice] = useState<Slice>(null);

  const own = SECTION_KINDS[section];
  const all = useMemo(() => (list?.artifacts ?? []).filter((a) => own.includes(a.kind)), [list, own]);
  // "never used" on every tile says nothing when no use was ever reported
  // (no client scanner): the subtitle says it once instead.
  const anyUse = all.some((a) => !!a.last_used);
  const inSlice = (a: Artifact, sl: Slice) => {
    const used = !!a.last_used && !a.last_used_catalog_only && !isUnused(a);
    if (sl === "used") return used;
    // Idle is every skill or agent not Used, so the two slices add up to the
    // kinds the usage scanner follows: a never-used artifact still inside the
    // threshold has no finding yet. Hooks, MCP servers, instructions and
    // templates are never used in that sense, so they are in neither.
    if (sl === "idle") return (a.kind === "skill" || a.kind === "agent") && !used;
    if (sl === "flagged") return !!a.findings?.length;
    return true;
  };
  // A slice with nothing in it is no chip any more (another KB, a live
  // refresh): the filter clears instead of leaving "no match" with nothing to unpress.
  useEffect(() => {
    if (slice === null || !list) return;
    const live = (slice === "used" || slice === "idle" ? anyUse : true) && all.some((a) => inSlice(a, slice));
    if (!live) setSlice(null);
  }, [slice, list, all, anyUse]);
  // The server lists every kind a KB can hold (D864); a server that predates
  // it sends none, and the panel lists only the kinds that have an artifact.
  const kinds = useMemo(
    () => (list?.kinds?.length ? list.kinds.filter((k) => own.includes(k.kind)) : undefined),
    [list, own],
  );
  const groups = useMemo(() => {
    const match = (a: Artifact) => inSlice(a, slice);
    // An empty kind is a section of its own only while nothing narrows the
    // list: with a filter, "no match" must still read as no match.
    const keepEmpty = !!kinds && slice === null;
    const rows: { kind: string; title: string; info?: ArtifactKindInfo }[] =
      kinds?.map((info) => ({ kind: info.kind, title: info.title, info })) ??
      KINDS.filter(([k]) => own.includes(k)).map(([k, title]) => ({ kind: k, title }));
    return rows
      .filter((r) => kind === null || r.kind === kind)
      .map((r) => ({ ...r, items: all.filter((a) => a.kind === r.kind && match(a)) }))
      .filter((g) => g.items.length > 0 || keepEmpty);
  }, [all, kind, slice, kinds, own]);
  const noun = section === "templates" ? "template" : "artifact";
  const eyebrow = section === "templates" ? "Templates" : "Agent kit";

  if (loading && !list)
    return (
      <Page label="Artifact catalog" busy className="catalog">
        <PageHeader
          eyebrow={eyebrow}
          title={<TitleBone label="Loading artifacts" />}
          subtitle={<SubtitleBone w="16ch" />}
        />
        {tabs}
        {section === "templates" ? (
          <TemplatesSkeleton label="Loading templates" />
        ) : (
          <CatalogSkeleton label="Loading artifacts" hero={[5, 3]} />
        )}
      </Page>
    );
  if (error) return <ErrorState error={error} onRetry={onRetry} />;
  if (!list) return null;
  if (!kinds && all.length === 0 && list.issues.length === 0) {
    return (
      <Page label="Artifact catalog" className="catalog">
        <PageHeader eyebrow={eyebrow} title={section === "templates" ? "No templates yet." : "No agent kit yet."} />
        {tabs}
        <EmptyState
          title={section === "templates" ? "This KB has no templates" : "This KB ships no agent kit"}
          detail={
            section === "templates"
              ? "A template is the shape a new concept of a type starts from."
              : "Skills, subagents, hooks and MCP servers appear here once the KB has them."
          }
        />
      </Page>
    );
  }

  // When every artifact of a kind goes to the same clients, the kind's
  // header says it once instead of every tile.
  const sharedClients = (items: Artifact[]) =>
    new Set(
      items.map((a) =>
        a.clients
          .map((c) => c.id)
          .sort()
          .join(","),
      ),
    ).size === 1
      ? (items[0]?.clients.length ?? 0)
      : null;
  const count = (sl: Slice) => all.filter((a) => inSlice(a, sl)).length;
  const slices: [Slice, string, number][] = (
    [
      ["used", "Recently used", anyUse ? count("used") : 0],
      ["idle", "Idle", anyUse ? count("idle") : 0],
      ["flagged", "With findings", count("flagged")],
    ] as [Slice, string, number][]
  ).filter(([, , n]) => n > 0);

  const catalog = (
    <Page label="Artifact catalog" className="catalog">
      <PageHeader
        eyebrow={eyebrow}
        title={
          section === "templates" ? (
            <>
              <BoldCount>{all.length}</BoldCount> template{all.length === 1 ? "" : "s"} shape new concepts.
            </>
          ) : (
            <>
              <BoldCount>{all.length}</BoldCount> {noun}
              {all.length === 1 ? " ships" : "s ship"} to agent clients.
            </>
          )
        }
        subtitle={
          <>
            <FindingSummary items={all} />
            {!anyUse && all.some((a) => lastUsed(a) !== null) && " · no client has reported a use yet"}
          </>
        }
      />
      {tabs}
      {(section === "kit" || slices.length > 0) && (
        <Hero label="Filters">
          {section === "kit" && (
            <HeroRow label="Kind">
              <FilterChips label="Show kind">
                <FilterChip label="All" count={all.length} pressed={kind === null} onToggle={() => setKind(null)} />
                {(
                  kinds?.map((info): [string, string] => [info.kind, info.title]) ??
                  KINDS.filter(([k]) => own.includes(k) && (list.counts[k] ?? 0) > 0)
                ).map(([k, title]) => (
                  <FilterChip
                    key={k}
                    label={title}
                    count={list.counts[k] ?? 0}
                    pressed={kind === k}
                    hue={KIND_MARK[k]?.hue}
                    mark={<KindMark kind={k} />}
                    onToggle={() => setKind(kind === k ? null : k)}
                  />
                ))}
              </FilterChips>
            </HeroRow>
          )}
          {slices.length > 0 && (
            <HeroRow label="Show">
              <FilterChips label="Show only">
                {slices.map(([sl, label, n]) => (
                  <FilterChip
                    key={sl}
                    label={label}
                    count={n}
                    pressed={slice === sl}
                    onToggle={() => setSlice(slice === sl ? null : sl)}
                  />
                ))}
              </FilterChips>
            </HeroRow>
          )}
        </Hero>
      )}
      {list.issues.length > 0 && (
        <ul className="artifacts__issues" aria-label="Artifacts left out">
          {list.issues.map((issue) => (
            <li key={issue}>{issue}</li>
          ))}
        </ul>
      )}
      <nav id="artifact-list" aria-label="Artifacts by kind">
        {groups.length === 0 && <p className="page-note">No artifact matches these filters.</p>}
        {groups.map((group) => {
          const shared = sharedClients(group.items);
          // A template is a shape, not a tool: its own cards, under the page's header.
          if (section === "templates" && group.items.length > 0)
            return (
              <TemplateCards
                key={group.kind}
                kb={kb}
                items={group.items}
                selected={selected}
                typeCount={typeCount}
                onSelect={onSelect}
                onFilterType={onFilterType}
              />
            );
          return (
            <section key={group.kind} className="catalog__group" aria-label={group.title}>
              <header className="catalog__group-head">
                <h2 className="catalog__group-title">
                  <KindMark kind={group.kind} />
                  {group.title}{" "}
                  <span className="page-section__count">{list.counts[group.kind] ?? group.items.length}</span>
                </h2>
                <p className="catalog__about">
                  {KIND_ABOUT[group.kind]}
                  {group.items.length > 0 &&
                    shared !== null &&
                    (shared === 0
                      ? " Kept in the KB, synced to no client."
                      : ` Synced to ${shared} client${shared === 1 ? "" : "s"}.`)}
                </p>
              </header>
              <ul className="catalog__tiles">
                {group.items.length === 0 && group.info && (
                  <li>
                    <EmptyKindTile info={group.info} />
                  </li>
                )}
                {group.items.map((a) => {
                  const id = artifactId(a);
                  return (
                    <li key={id}>
                      <button
                        type="button"
                        className="catalog__tile"
                        aria-current={selected === id ? "true" : undefined}
                        style={{ "--kind": KIND_MARK[a.kind]?.hue } as CSSProperties}
                        onClick={() => onSelect(selected === id ? null : id)}
                      >
                        <span className="catalog__tile-head">
                          <span className="catalog__tile-name">{a.name}</span>
                          {!!a.findings?.length && <FindingBadge count={a.findings.length} />}
                        </span>
                        {a.description && (
                          <span className="catalog__tile-desc" title={a.description}>
                            {a.description}
                          </span>
                        )}
                        {(shared === null || anyUse) && (
                          <span className="catalog__tile-foot">
                            {shared === null && (
                              <span>
                                {a.clients.length === 0
                                  ? "stays in the KB"
                                  : `${a.clients.length} client${a.clients.length === 1 ? "" : "s"}`}
                              </span>
                            )}
                            {anyUse && <LastUsed artifact={a} />}
                          </span>
                        )}
                      </button>
                    </li>
                  );
                })}
              </ul>
            </section>
          );
        })}
      </nav>
    </Page>
  );

  const detail = selected ? (
    <ArtifactDetail
      key={`${kb}:${selected}`}
      kb={kb}
      id={selected}
      narrow={narrow}
      onClose={() => onSelect(null)}
      onFailure={onFailure}
      titleOf={titleOf}
      typeCount={typeCount}
      onOpenConcept={onOpenConcept}
      hrefOf={hrefOf}
      onFilterType={onFilterType}
      onOpenHealth={onOpenHealth}
    />
  ) : null;

  if (narrow) {
    return (
      <section className="artifacts artifacts--narrow" aria-label="Artifacts">
        {selected ? detail : catalog}
      </section>
    );
  }
  // The detail opens beside the catalog, like the atlas's reading panel
  // beside the graph: the catalog stays where the reader left it.
  return (
    <section className={selected ? "artifacts artifacts--open" : "artifacts"} aria-label="Artifacts">
      {catalog}
      {detail}
    </section>
  );
}

/**
 * The place of the first artifact of a kind the KB has none of (D864): a tile
 * drawn in outline, with where its files go, which clients receive it, and the
 * docs. The path is text, never a link: it comes from the server and names a
 * folder, not a page.
 */
export function EmptyKindTile({ info }: { info: ArtifactKindInfo }) {
  return (
    <div
      className="catalog__tile catalog__tile--ghost"
      style={{ "--kind": KIND_MARK[info.kind]?.hue } as CSSProperties}
    >
      <span className="catalog__tile-head">
        <span className="catalog__tile-name">None yet</span>
      </span>
      <span className="catalog__tile-desc">
        Add one as <code>{info.kb_path}</code>.
      </span>
      {/* Which clients would receive it is the detail panel's to say: listed
          on every empty tile it buried the one line that matters. */}
      <span className="catalog__tile-foot">
        <span>{info.kb_only || info.clients.length === 0 ? "Stays in the KB" : ""}</span>
        <DocsLink doc={info.doc} />
      </span>
    </div>
  );
}

function ArtifactDetail({
  kb,
  id,
  narrow,
  onClose,
  onFailure,
  titleOf,
  typeCount,
  onOpenConcept,
  hrefOf,
  onFilterType,
  onOpenHealth,
}: {
  kb: string;
  id: string;
  narrow: boolean;
  onClose(): void;
  onFailure(err: unknown): boolean;
  titleOf(id: string): string | undefined;
  typeCount(type: string): number;
  onOpenConcept?(id: string): void;
  hrefOf?(id: string): string;
  onFilterType?(type: string): void;
  onOpenHealth?(): void;
}) {
  const [artifact, setArtifact] = useState<Artifact | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [file, setFile] = useState(0);

  useEffect(() => {
    const slash = id.indexOf("/");
    const kind = id.slice(0, slash);
    const name = id.slice(slash + 1);
    const controller = new AbortController();
    fetchArtifact(kb, kind, name, controller.signal)
      .then(setArtifact)
      .catch((err) => {
        if (controller.signal.aborted) return;
        if (!onFailure(err)) setError(err);
      });
    return () => controller.abort();
  }, [kb, id, onFailure]);

  const back = narrow ? (
    <button type="button" className="button artifacts__back" onClick={onClose}>
      Back to artifacts
    </button>
  ) : (
    <button type="button" className="artifacts__close" aria-label="Close the artifact" title="Close" onClick={onClose}>
      ×
    </button>
  );
  if (error) {
    return (
      <div className="artifacts__detail">
        {back}
        <ErrorState error={error} />
      </div>
    );
  }
  if (!artifact) {
    return (
      <div className="artifacts__detail">
        {back}
        <TextSkeleton label="Loading the artifact" lines={6} />
      </div>
    );
  }

  const current = artifact.files[Math.min(file, artifact.files.length - 1)];
  return (
    <article className="artifacts__detail" aria-label={`Artifact ${id}`}>
      {back}
      <header className="artifacts__head">
        <p className="page__eyebrow">
          <KindMark kind={artifact.kind} />
          {artifact.kind}
        </p>
        <h2 className="artifacts__name">{artifact.name}</h2>
        {artifact.description && <p className="artifacts__desc">{artifact.description}</p>}
        {/* The facts in one line of pills, the clients as a sentence: a
            table of four rows was the heaviest thing on the page. */}
        <div className="artifacts__facts">
          {artifact.signed !== undefined && (
            <span className={artifact.signed ? "pill pill--ok" : "pill"}>
              {artifact.signed ? "Signed" : "Unsigned"}
            </span>
          )}
          {artifact.content_hash && (
            <span className="pill" title={`Content hash ${artifact.content_hash}`}>
              <code>{artifact.content_hash.slice(0, 12)}</code>
            </span>
          )}
          {lastUsed(artifact) && (
            <span className="pill artifacts__used-pill">
              <span className="artifacts__fact-label">Last used</span> <LastUsed artifact={artifact} />
              {artifact.last_used && !artifact.last_used_catalog_only && (
                <>
                  {" "}
                  <time dateTime={artifact.last_used}>{artifact.last_used}</time>
                </>
              )}
            </span>
          )}
        </div>
        <p className="artifacts__clients">
          <span className="artifacts__fact-label">Synced to</span>{" "}
          {artifact.clients.length === 0 ? (
            <span className="artifacts__none">no client: it stays in the KB</span>
          ) : (
            artifact.clients.map((c, i) => (
              <span key={c.id}>
                {i > 0 && <span aria-hidden="true"> · </span>}
                <span className="artifacts__client">{c.name || c.id}</span>
                {c.mode && c.mode !== "native" && (
                  <span
                    className={`artifacts__mode artifacts__mode--${c.mode}`}
                    title={c.reason || MODE_HINT[c.mode]}
                  >
                    {c.mode}
                  </span>
                )}
              </span>
            ))
          )}
        </p>
        {/* Where the artifact meets the atlas: a template shapes every
            concept of its type; a skill or agent points agents at the
            concepts it names. */}
        {artifact.kind === "template"
          ? typeCount(artifact.name) > 0 && (
              <p className="artifacts__reach">
                <button type="button" className="button" onClick={() => onFilterType?.(artifact.name)}>
                  Show the {typeCount(artifact.name)} “{artifact.name}” concepts on the atlas
                </button>
              </p>
            )
          : !!artifact.concepts?.length && (
              <section className="artifacts__reach" aria-label="Concepts it reads">
                <h3 className="inspector__group-title">
                  Concepts it reads <span className="inspector__count">{artifact.concepts.length}</span>
                </h3>
                <ul className="inspector__links">
                  {artifact.concepts.map((cid) => (
                    <li key={cid}>
                      <button type="button" className="inspector__link" onClick={() => onOpenConcept?.(cid)}>
                        <span className="inspector__link-text">
                          <span className="inspector__link-title">{titleOf(cid) ?? cid.split("/").pop()}</span>
                          <span className="inspector__link-id">{cid}</span>
                        </span>
                      </button>
                    </li>
                  ))}
                </ul>
              </section>
            )}
      </header>

      {artifact.files.length > 1 && (
        <div className="artifacts__files" role="tablist" aria-label="Files">
          {artifact.files.map((f, i) => (
            <button
              key={f.path}
              type="button"
              role="tab"
              id={`artifact-file-${i}`}
              aria-selected={f === current}
              aria-controls="artifact-file-panel"
              className="artifacts__file-tab"
              onClick={() => setFile(i)}
            >
              {f.path.split("/").pop()}
            </button>
          ))}
        </div>
      )}
      {current && (
        <div
          id="artifact-file-panel"
          className="artifacts__file"
          role={artifact.files.length > 1 ? "tabpanel" : undefined}
          aria-labelledby={artifact.files.length > 1 ? `artifact-file-${artifact.files.indexOf(current)}` : undefined}
        >
          <p className="artifacts__path">
            <code>{current.path}</code> · {formatBytes(current.size)}
            {current.executable && " · executable"}
          </p>
          <FileContent file={current} known={{ name: artifact.name, description: artifact.description ?? "" }} hrefOf={hrefOf} onOpenConcept={onOpenConcept} />
        </div>
      )}
      {!!artifact.findings?.length && (
        <details className="artifacts__findings" open>
          <summary>
            Findings <span className="inspector__count">{artifact.findings.length}</span>
          </summary>
          <ul aria-label="Artifact findings">
            {artifact.findings.map((f, i) => (
              <li key={`${f.check}-${i}`}>
                <code>{f.check}</code> {f.message}
              </li>
            ))}
          </ul>
          {onOpenHealth && isUnused(artifact) && (
            <button type="button" className="artifacts__health-link" onClick={onOpenHealth}>
              See it in Health
            </button>
          )}
        </details>
      )}
    </article>
  );
}

function LastUsed({ artifact }: { artifact: Artifact }) {
  const used = lastUsed(artifact);
  if (!used) return null;
  return <span className="artifacts__used">{used.text}</span>;
}

/** Frontmatter as key/value rows, never rendered as Markdown. */
function splitFrontmatter(text: string): { fields: [string, string][]; body: string } | null {
  const m = /^---\r?\n([\s\S]*?)\r?\n---\r?\n?/.exec(text);
  if (!m) return null;
  const fields: [string, string][] = [];
  for (const line of m[1]!.split(/\r?\n/)) {
    const at = line.indexOf(":");
    if (at > 0 && !/^\s/.test(line)) fields.push([line.slice(0, at).trim(), line.slice(at + 1).trim()]);
    else if (fields.length > 0 && line.trim()) fields[fields.length - 1]![1] += `\n${line.trim()}`;
  }
  return { fields, body: text.slice(m[0].length) };
}

/** A YAML scalar as a reader wants it: without the quotes YAML needed. */
function unquote(v: string): string {
  const t = v.trim();
  return t.length >= 2 && ((t[0] === '"' && t.endsWith('"')) || (t[0] === "'" && t.endsWith("'"))) ? t.slice(1, -1) : t;
}

/** A value that is a list — `[a, b]`, `- a` lines, or a long comma run — as its items. */
function listOf(v: string): string[] | null {
  const t = v.trim();
  if (t.startsWith("[") && t.endsWith("]"))
    return t
      .slice(1, -1)
      .split(",")
      .map((x) => unquote(x))
      .filter(Boolean);
  const lines = t.split("\n").map((x) => x.trim());
  if (lines.length > 1 && lines.every((x) => x.startsWith("- "))) return lines.map((x) => unquote(x.slice(2)));
  const parts = t.split(/,\s*/);
  if (parts.length > 3 && parts.every((x) => /^[\w.:/@-]+$/.test(x))) return parts;
  return null;
}

const LIST_PREVIEW = 8;

/** A list value as chips, folded past a few: forty tool names are not a paragraph. */
function ListValue({ items }: { items: string[] }) {
  const [open, setOpen] = useState(false);
  const shown = open ? items : items.slice(0, LIST_PREVIEW);
  return (
    <ul className="artifacts__values">
      {shown.map((x, i) => (
        <li key={`${x}-${i}`}>
          <code>{x}</code>
        </li>
      ))}
      {items.length > LIST_PREVIEW && (
        <li>
          <button type="button" className="chip chip--more" onClick={() => setOpen(!open)}>
            {open ? "Show fewer" : `+${items.length - LIST_PREVIEW} more`}
          </button>
        </li>
      )}
    </ul>
  );
}

/** A nested value as YAML, folded to a few lines until asked for. */
function BlockValue({ text }: { text: string }) {
  const [open, setOpen] = useState(false);
  const long = text.split("\n").length > 4 || text.length > 320;
  return (
    <div className="artifacts__block" data-open={open || !long}>
      <pre>{text.replace(/^\n+/, "")}</pre>
      {long && (
        <button type="button" className="chip chip--more" onClick={() => setOpen(!open)}>
          {open ? "Show less" : "Show all"}
        </button>
      )}
    </div>
  );
}

/**
 * A file's content. Frontmatter fields the header already shows (name,
 * description) are left out of the table rather than said twice; list values
 * become chips.
 */
function FileContent({
  file,
  known = {},
  hrefOf,
  onOpenConcept,
}: {
  file: ArtifactFile;
  known?: Record<string, string>;
  hrefOf?(id: string): string;
  onOpenConcept?(id: string): void;
}) {
  if (file.binary) return <p className="artifacts__notice">Binary file — not shown.</p>;
  if (file.truncated) return <p className="artifacts__notice">Larger than 256 KiB — not shown.</p>;
  const text = file.content ?? "";
  if (!file.path.endsWith(".md")) return <pre className="artifacts__pre">{text}</pre>;
  const split = splitFrontmatter(text);
  const fields = (split?.fields ?? []).filter(
    ([key, value]) => known[key] === undefined || known[key] !== unquote(value),
  );
  return (
    <>
      {fields.length > 0 && (
        <table className="artifacts__frontmatter">
          <tbody>
            {fields.map(([key, value], i) => {
              const items = listOf(value);
              return (
                <tr key={`${key}-${i}`}>
                  <th scope="row">{key}</th>
                  <td>
                    {items ? (
                      <ListValue items={items} />
                    ) : value.includes("\n") ? (
                      <BlockValue text={value} />
                    ) : (
                      unquote(value)
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
      <ContentBoundary resetKey={file.path}>
        <Markdown hrefOf={hrefOf} onNavigate={onOpenConcept}>
          {split ? split.body : text}
        </Markdown>
      </ContentBoundary>
    </>
  );
}

/** The panel's health line (D316): every finding of the tab's artifacts, counted. */
export function FindingSummary({ items }: { items: Artifact[] }) {
  const total = items.reduce((n, a) => n + (a.findings?.length ?? 0), 0);
  if (total === 0) return <span className="artifacts__health">No artifact findings</span>;
  return (
    <span className="artifacts__health">
      {total} finding{total === 1 ? "" : "s"} across artifacts
    </span>
  );
}

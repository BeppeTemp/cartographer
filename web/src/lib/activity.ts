import type { ConceptChange } from "../api/types";

/**
 * What a change was, as a reader of the Activity page cares about it:
 * - "new": the concept was written for the first time;
 * - "edited": its content changed (a write, a patch, an edit made outside the
 *   server -- anything that is not one of the kinds below);
 * - "reorganised": it moved, was superseded or was removed;
 * - "maintenance": only the server's own upkeep touched it (auto-repair), the
 *   reader's knowledge did not change.
 */
export type ChangeKind = "new" | "edited" | "reorganised" | "maintenance";

const REORGANISING_OPS = ["concept_move", "concept_delete", "supersede"];
const MAINTENANCE_OPS = ["auto-repair", "kb_repair"];

const opName = (op: string) => op.split(":")[0]!.trim();

export function changeKind(c: Pick<ConceptChange, "change" | "ops" | "last_edit_at" | "added">): ChangeKind {
  if (c.change === "deleted") return "reorganised";
  if (c.change === "added" || c.added) return "new";
  if (c.change === "moved" || c.change === "renamed") return "reorganised";
  const ops = (c.ops ?? []).map(opName);
  // last_edit_at is the server's word on it; ops, capped at five, the
  // fallback for a server that does not send it.
  if (c.last_edit_at === undefined && ops.length > 0 && ops.every((op) => MAINTENANCE_OPS.some((m) => op.startsWith(m))))
    return "maintenance";
  if (ops.some((op) => REORGANISING_OPS.includes(op)) && !ops.some(isContentOp)) return "reorganised";
  return "edited";
}

function isContentOp(op: string): boolean {
  return !REORGANISING_OPS.includes(op) && !MAINTENANCE_OPS.some((m) => op.startsWith(m));
}

/** When a change belongs on the timeline: the last time its content changed,
 *  or, for the server's upkeep, the last time it was touched at all. */
export function changedAt(c: Pick<ConceptChange, "last_at" | "last_edit_at">): string {
  return c.last_edit_at ?? c.last_at;
}

/** The reasons worth showing for a change: the server's own upkeep says
 *  nothing about why the content changed, unless upkeep is all there is. */
export function shownReasons(c: Pick<ConceptChange, "reasons">): string[] {
  const all = c.reasons ?? [];
  const meaningful = all.filter((r) => !MAINTENANCE_OPS.some((m) => r.startsWith(m)));
  return meaningful.length ? meaningful : all;
}

/** How many content operations a change carries: how much it was worked on. */
export function workCount(c: Pick<ConceptChange, "ops">): number {
  return (c.ops ?? []).map(opName).filter(isContentOp).length;
}

/** The concept worked on most in a set of changes, if any was worked on. */
export function mostWorked<C extends Pick<ConceptChange, "id" | "ops" | "change">>(rows: C[]): { change: C; count: number } | null {
  let best: { change: C; count: number } | null = null;
  for (const c of rows) {
    const kind = changeKind(c);
    if (kind !== "edited" && kind !== "new") continue;
    const count = workCount(c);
    if (count > 0 && (!best || count > best.count)) best = { change: c, count };
  }
  return best;
}

/** One entry of the KB's log: the time `log_append` stamped it with, and what it says. */
export interface JournalEntry {
  at: string | null;
  body: string;
}

/**
 * The entries of a journal tail. log_append heads each entry with a
 * `## <timestamp>` line and writes its body as plain lines, not as prose: a
 * Markdown renderer would join them into one paragraph. Text before the first
 * dated heading is an entry without a time; a `## ` line that is not a date
 * stays in its entry's body.
 */
export function parseJournal(text: string): JournalEntry[] {
  const entries: JournalEntry[] = [];
  let current: JournalEntry | null = null;
  for (const line of text.split("\n")) {
    // Only a dated heading starts an entry: a body may hold `## ` headings of its own.
    const head = /^##\s+(\d{4}-\d{2}-\d{2}\S*)\s*$/.exec(line);
    if (head) {
      if (current) entries.push(current);
      current = { at: head[1]!, body: "" };
      continue;
    }
    current ??= { at: null, body: "" };
    current.body += `${line}\n`;
  }
  if (current) entries.push(current);
  return entries
    .map((e) => ({ at: e.at, body: e.body.replace(/^\n+|\s+$/g, "") }))
    .filter((e) => e.at !== null || e.body !== "");
}

/** A journal entry as the page draws it: a tool call recorded by the server
 *  (`concept_patch: map/concept`) is one muted line; anything an agent wrote
 *  is a note, its first line the lead and the rest its details. */
export type JournalShape =
  | { kind: "tool"; tool: string; target: string }
  | { kind: "note"; lead: string; details: string };

/** The Map of the first concept ID an entry names, among the KB's Maps: the
 *  colour its node takes, as a concept's does on the timeline. */
export function journalMap(body: string, maps: ReadonlySet<string>): string | null {
  for (const m of body.matchAll(/(?<![\w/.-])([a-z0-9][a-z0-9_-]*)\/[a-z0-9]/g)) {
    if (maps.has(m[1]!)) return m[1]!;
  }
  return null;
}

export function journalShape(body: string): JournalShape {
  const tool = /^([a-z][a-z0-9_]*):\s+(\S+)$/.exec(body);
  if (tool) return { kind: "tool", tool: tool[1]!, target: tool[2]! };
  const [first = "", ...rest] = body.split("\n");
  // The day heading already says the date an agent often opens with.
  const lead = first.replace(/^\d{4}-\d{2}-\d{2}(\s*\([^)]*\))?\s*[—–-]\s*/, "");
  return { kind: "note", lead: lead || first, details: rest.join("\n").replace(/^\n+|\s+$/g, "") };
}

/** A change author that is a Surveyor: its commits are `surveyor/<perimeter>/<replica>`. */
export function isSurveyorAuthor(author: string): boolean {
  return author === "surveyor" || author.startsWith("surveyor/");
}

/** The token to show beside an author, or nothing when it says nothing: absent,
 *  the author again, `local-admin` (a server with auth off, or its own upkeep:
 *  it names nobody) or a Surveyor's, whose author label already names it. */
export function shownToken(author: string, token: string | undefined): string | undefined {
  if (!token || token === author || token === "local-admin" || isSurveyorAuthor(author)) return undefined;
  return token;
}

/** Who a timeline row names: `by` made the change the row's time belongs to
 *  (`last_author`), `also` changed the concept earlier in the window. `authors`
 *  is what the tab shows (the people tab has dropped the Surveyor's). When the
 *  author of the newest change is not on the tab (a Surveyor on the people tab),
 *  nobody shown made it: `by` is empty and the others are `also`; the Surveyor tab
 *  keeps the Surveyor, so there it is `by`. An older server sends no `last_author`:
 *  every author is `by`. */
export function rowAuthors(c: Pick<ConceptChange, "authors" | "last_author">): { by: string[]; also: string[] } {
  const authors = c.authors ?? [];
  const last = c.last_author;
  if (!last) return { by: authors, also: [] };
  const also = authors.filter((a) => a !== last);
  return { by: authors.includes(last) ? [last] : [], also };
}

/** The change has a Surveyor among its authors. */
export function bySurveyor(c: Pick<ConceptChange, "authors">): boolean {
  return (c.authors ?? []).some(isSurveyorAuthor);
}

/** Slack around a run's own clock: the Surveyor's and the server's stamps are two clocks. */
const RUN_SLACK_MS = 5000;

/** The change's author is a Surveyor author naming the run's replica (the exact path segment, w-1 is not w-10). */
function bySurveyorReplica(c: Pick<ConceptChange, "authors">, replica: string): boolean {
  return (c.authors ?? []).some((a) => isSurveyorAuthor(a) && a.split("/").slice(1).includes(replica));
}

/**
 * The concepts a Surveyor run changed. A change that carries run ids
 * (`surveyor_runs`, from the `Surveyor-Run` trailer of the commits that wrote
 * it) is the run's when the run's id is among them and a Surveyor author of
 * the run's replica wrote it: the id is a self-declared hint, so the author
 * must agree before the link is shown. A change that carries ids not naming
 * the run is never matched by time. A change with no ids (an older commit or
 * Surveyor, a write made outside a run) falls back to the author-and-time rule:
 * a Surveyor author of the run's replica and a time inside the run (start to
 * start + duration, with slack for two clocks). The fallback is exact only for
 * what the timeline still shows as the Surveyor's (the changes route keeps each
 * concept's newest change only).
 */
export function touchedByRun(
  run: { run_id?: string; replica: string; started_at: string; duration_ms: number },
  changes: ConceptChange[],
): ConceptChange[] {
  const from = Date.parse(run.started_at) - RUN_SLACK_MS;
  const to = Date.parse(run.started_at) + run.duration_ms + RUN_SLACK_MS;
  return changes.filter((c) => {
    if (!bySurveyorReplica(c, run.replica)) return false;
    const ids = c.surveyor_runs ?? [];
    if (ids.length > 0) return run.run_id !== undefined && ids.includes(run.run_id);
    if (Number.isNaN(from)) return false;
    const at = Date.parse(changedAt(c));
    return at >= from && at <= to;
  });
}

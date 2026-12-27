import type { CrossEdge } from "../api/types";
import { isResolvedCross, parseCrossRef } from "./crosslink";

/** The parts of a syntax tree node read here. The parser's own types belong to
 *  packages this app does not list as dependencies. */
interface Node {
  type: string;
  value?: string;
  children?: Node[];
  position?: { start: { offset?: number }; end: { offset?: number } };
}

/** A `[from, to)` stretch of the source. */
type Range = readonly [number, number];

/**
 * The remark plugin that makes a body read as its source; it runs after
 * remarkGfm, whose syntax its parse must know.
 *
 * Wiki-links are rewritten in the source and the result is parsed again, not
 * rewritten in the text nodes: in a table the parser has already cut the cell
 * at the `|` of `[[id|label]]`. The first parse says what is code.
 *
 * An `html` node becomes text here because it must not reach rehype-sanitize,
 * which drops it: react-markdown turns raw nodes into text only after the
 * plugins have run.
 */
export function remarkSource(this: { parse(source: string): unknown }, { cross }: { cross: readonly CrossEdge[] }) {
  const parse = (source: string) => this.parse(source) as Node;
  return (parsed: unknown, file: unknown) => {
    // The parser skips a byte order mark, and its offsets do not count it.
    const source = String(file).replace(/^\uFEFF/, "");
    const linked = linkWikiLinks(source, cross, literalRanges(parsed as Node));
    const tree = linked === source ? (parsed as Node) : parse(linked);
    showHTML(tree);
    return tree as never;
  };
}

/** The source offsets of every code block, code span and piece of HTML, in order. */
function literalRanges(node: Node, out: Range[] = []): Range[] {
  if (node.type === "code" || node.type === "inlineCode" || node.type === "html") {
    const from = node.position?.start.offset;
    const to = node.position?.end.offset;
    if (from !== undefined && to !== undefined) out.push([from, to]);
  }
  for (const child of node.children ?? []) literalRanges(child, out);
  return out;
}

/** The parents where a bare text node is not valid. */
const FLOW_PARENTS = new Set(["root", "blockquote", "listItem", "footnoteDefinition"]);

/** Drops the closed comments of s in one walk; an opening with no end stays. */
export function stripComments(s: string): string {
  let out = "";
  let from = 0;
  for (;;) {
    const open = s.indexOf("<!--", from);
    const close = open < 0 ? -1 : s.indexOf("-->", open + 4);
    if (close < 0) return out + s.slice(from);
    out += s.slice(from, open);
    from = close + 3;
  }
}

/** Replaces every `html` node with what its author is to read: a closed comment
 *  is left out, `<br>` is a line break, anything else is its own text. */
function showHTML(node: Node): void {
  if (!node.children) return;
  node.children = node.children.flatMap((child) => {
    if (child.type !== "html") {
      showHTML(child);
      return [child];
    }
    const rest = stripComments(child.value ?? "").replace(/^\s*\n|\s+$/g, "");
    if (!rest.trim()) return [];
    const shown: Node[] = /^<br\s*\/?>$/i.test(rest.trim())
      ? [{ type: "break" }]
      : rest
          .split(/\r\n?|\n/)
          .flatMap((line, i) => [...(i > 0 ? [{ type: "break" }] : []), { type: "text", value: line }]);
    return FLOW_PARENTS.has(node.type) ? [{ type: "paragraph", children: shown }] : shown;
  });
}

/** The href a [[wiki-link]] is rewritten to before rendering, and recognised
 *  by in the link renderer. A relative path with the id percent-encoded: a
 *  fragment would be rewritten to #user-content-… by rehype-sanitize, and any
 *  ':' makes it read as a URL scheme, which sanitisation drops -- either way
 *  the link lost its href and was no longer a link. It is never followed as a
 *  URL: the renderer turns it into in-atlas navigation. */
export const CONCEPT_HREF = "concept-link/";
/** The href of a resolved cross-KB link: `cross-link/<kb>/<id>`, both percent-encoded. */
export const CROSS_HREF = "cross-link/";

/**
 * linkWikiLinks turns the KB's [[id]], [[id#section]] and [[id|label]] links
 * into Markdown links the renderer can make clickable; the label defaults to
 * the id, which is what the KB author wrote. A link that starts inside a
 * `literal` range is left as it is: code shows a wiki-link as the text it is,
 * as the server's graph sees no link inside code (D150).
 */
export function linkWikiLinks(body: string, cross: readonly CrossEdge[] = [], literal: readonly Range[] = []): string {
  const wikiLink = /\[\[([^\]|#\n]+)(#[^\]|\n]*)?(?:\|([^\]\n]+))?\]\]/g;
  let out = "";
  let done = 0;
  for (let m = wikiLink.exec(body); m; m = wikiLink.exec(body)) {
    const at = m.index;
    const inside = literal.find(([from, to]) => at >= from && at < to);
    if (inside) {
      // Search again past the code: a `[[` in it must not swallow a link after it.
      wikiLink.lastIndex = inside[1];
      continue;
    }
    out += body.slice(done, at) + rewrite(m[1]!, m[3], cross);
    done = wikiLink.lastIndex;
  }
  return out + body.slice(done);
}

/** What one wiki-link is rewritten to. */
function rewrite(id: string, label: string | undefined, cross: readonly CrossEdge[]): string {
  const text = (label ?? id).trim().replace(/[[\]]/g, "");
  // A `kb:` target is never an in-KB concept. It is a link only when the
  // server said `resolved` for it; for any other state, or none, it is the
  // text the author wrote, with no href and nothing from the other KB.
  if (id.trim().startsWith("kb:")) {
    const ref = parseCrossRef(id);
    if (!ref || !isResolvedCross(cross, ref.kb, ref.id)) return text;
    return `[${text}](${CROSS_HREF}${encodeURIComponent(ref.kb)}/${encodeURIComponent(ref.id)})`;
  }
  return `[${text}](${CONCEPT_HREF}${encodeURIComponent(id.trim())})`;
}

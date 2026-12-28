import { useEffect, useState, type MouseEvent, type ReactNode } from "react";
import ReactMarkdown from "react-markdown";
import rehypeSanitize from "rehype-sanitize";
import remarkGfm from "remark-gfm";
import type { CrossEdge } from "../api/types";
import { CONCEPT_HREF, CROSS_HREF, remarkSource } from "../lib/markdownsource";

/**
 * Concept bodies are KB content, and a KB is written by agents and by people.
 * It is rendered as untrusted input:
 *
 *  - raw HTML is never parsed (no rehype-raw): it is shown as the text the
 *    author wrote (`remarkSource`), so a <script> or an onerror attribute in a
 *    body is text, not markup;
 *  - a relative link never navigates: it opens a page of this KB, or it is
 *    the name of a file;
 *  - rehype-sanitize runs anyway, as defence in depth against a future plugin
 *    that reintroduces HTML;
 *  - external links open with noopener noreferrer and are marked, so a click
 *    leaving the atlas is a deliberate one;
 *  - remote images are not fetched. A remote image in a concept body would be
 *    the one network request this UI promises never to make, and an off-origin
 *    GET is a tracking pixel whether or not it was meant as one. An image whose
 *    relative path names an image asset of the concept itself is read from
 *    Meridian, through `loadAsset`, and shown; every other image is a
 *    placeholder.
 */
export function Markdown({
  children,
  onNavigate,
  hrefOf,
  conceptId,
  outbound,
  cross,
  onOpenCross,
  crossHrefOf,
  loadAsset,
}: {
  children: string;
  /** Called with a concept id when a [[wiki-link]] or a relative `.md` link is followed. */
  onNavigate?(id: string): void;
  /** The address of a concept in this Atlas (kb and Map included), for
   *  open-in-new-tab and copy-link; without it the href carries the concept only. */
  hrefOf?(id: string): string;
  /** The concept the body belongs to: relative `.md` links resolve against it. */
  conceptId?: string;
  /** The ids the server resolved this body's links to; picks between the two
   *  bases an expanded concept's relative link can have (D149). */
  outbound?: readonly string[];
  /** The body's edges to other KBs: a `[[kb:<name>/<id>]]` is a link only when
   *  the server resolved it here, and plain text otherwise. */
  cross?: readonly CrossEdge[];
  /** Called with the KB and the id when a resolved cross-KB link is followed. */
  onOpenCross?(kb: string, id: string): void;
  /** The Atlas address of a page of another KB, for open-in-new-tab. */
  crossHrefOf?(kb: string, id: string): string;
  /** Reads an image asset of the concept, by its path relative to the
   *  concept, as a data: URL; without it every image is a placeholder. */
  loadAsset?(path: string, signal: AbortSignal): Promise<string>;
}) {
  return (
    <div className="markdown">
      <ReactMarkdown
        remarkPlugins={[remarkGfm, [remarkSource, { cross: cross ?? [] }]]}
        rehypePlugins={[rehypeSanitize]}
        components={{
          a({ node, href, children: text, ...props }) {
            if (href?.startsWith(CROSS_HREF)) {
              const [kb, id] = href.slice(CROSS_HREF.length).split("/").map(decodeConceptTarget);
              if (!kb || !id) return <span>{text}</span>;
              return (
                <a
                  {...props}
                  href={crossHrefOf ? crossHrefOf(kb, id) : `?kb=${encodeURIComponent(kb)}&concept=${encodeURIComponent(id)}`}
                  className="markdown__wikilink"
                  onClick={(event) => {
                    if (!onOpenCross || leftToBrowser(event)) return;
                    event.preventDefault();
                    onOpenCross(kb, id);
                  }}
                >
                  {text}
                </a>
              );
            }
            const target = href?.startsWith(CONCEPT_HREF)
              ? decodeConceptTarget(href.slice(CONCEPT_HREF.length))
              : conceptId !== undefined && href
                ? resolveConceptHref(href, conceptId, outbound)
                : null;
            // No address, or an undecodable wiki-link target, is plain text: an
            // empty href is the current address, and a click would reload the Atlas.
            if (!href || (target === null && href.startsWith(CONCEPT_HREF))) return <span>{text}</span>;
            // Without a KB to open it in, a page is not a link either.
            if (target !== null && !onNavigate && !hrefOf) return <span>{text}</span>;
            if (target !== null) {
              return (
                <a
                  {...props}
                  href={hrefOf ? hrefOf(target) : `?concept=${encodeURIComponent(target)}`}
                  className="markdown__wikilink"
                  onClick={(event) => {
                    if (!onNavigate || leftToBrowser(event)) return;
                    event.preventDefault();
                    onNavigate(target);
                  }}
                >
                  {text}
                </a>
              );
            }
            // A protocol-relative "//host" leaves the origin as surely as a scheme does.
            const external = /^([a-z][a-z0-9+.-]*:|\/\/)/i.test(href);
            // The browser would resolve a relative link against /ui/, on the first KB.
            if (!external && !href.startsWith("#")) return <FileName href={href} label={textOf(node)}>{text}</FileName>;
            return (
              <a {...props} href={href} {...(external ? { target: "_blank", rel: "noopener noreferrer" } : {})}>
                {text}
                {external && (
                  <span aria-label=" (opens in a new tab)" className="markdown__external">
                    {" ↗"}
                  </span>
                )}
              </a>
            );
          },
          img({ node: _node, alt, src }) {
            const path = loadAsset && typeof src === "string" ? assetPathOf(src) : null;
            if (path !== null && loadAsset) return <AssetImage path={path} alt={alt} load={loadAsset} />;
            return <ImagePlaceholder alt={alt} src={typeof src === "string" ? src : undefined} />;
          },
        }}
      >
        {children}
      </ReactMarkdown>
    </div>
  );
}

/** A modified click, or another button, is the browser's: a new tab or window,
 *  a download. */
function leftToBrowser(e: MouseEvent): boolean {
  return e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey;
}

/** A relative link that is no page of the KB: its text and the path it names. */
function FileName({ href, label, children }: { href: string; label: string; children: ReactNode }) {
  let path = href;
  try {
    path = decodeURIComponent(href);
  } catch {
    // a malformed % stays as written
  }
  return (
    <span className="markdown__file">
      {/* by the children, not the label: an image is content with no text */}
      {children && label !== path && <>{children} </>}
      <code>{path}</code>
    </span>
  );
}

/** The text of an element of the rendered tree. */
function textOf(node: unknown): string {
  const { value, children } = (node ?? {}) as { value?: string; children?: unknown[] };
  return value ?? (children ?? []).map(textOf).join("");
}

function ImagePlaceholder({ alt, src }: { alt?: string; src?: string }) {
  return (
    <span className="markdown__image" role="img" aria-label={alt || "image"}>
      <span aria-hidden="true">image</span>
      <code>{alt || src || "unnamed"}</code>
    </span>
  );
}

/** An image asset of the concept: the placeholder until it is read, and for
 *  good when it cannot be (missing, not an image, the static demo). */
function AssetImage({ path, alt, load }: { path: string; alt?: string; load(path: string, signal: AbortSignal): Promise<string> }) {
  const [url, setURL] = useState<string | null>(null);
  useEffect(() => {
    const ctl = new AbortController();
    setURL(null);
    load(path, ctl.signal).then(
      (u) => {
        // Only a data: URL of an image reaches the DOM, whatever the server answered.
        if (!ctl.signal.aborted && u.startsWith("data:image/")) setURL(u);
      },
      () => {},
    );
    return () => ctl.abort();
  }, [path, load]);
  if (url === null) return <ImagePlaceholder alt={alt} src={path} />;
  return <img className="markdown__asset" src={url} alt={alt ?? ""} loading="lazy" />;
}

/** The image types Meridian serves as assets; it checks again. */
const ASSET_IMAGE = /\.(avif|gif|jpe?g|png|svg|webp)$/i;

/**
 * The asset path an image source names, relative to the concept: null for a
 * remote or absolute source, a path that leaves the concept's folder, or a
 * file that is not an image.
 */
export function assetPathOf(src: string): string | null {
  if (/^([a-z][a-z0-9+.-]*:|\/|#|\\)/i.test(src)) return null;
  let path = src.replace(/[?#].*$/, "");
  try {
    path = decodeURIComponent(path);
  } catch {
    return null;
  }
  const out: string[] = [];
  for (const seg of path.split("/")) {
    if (seg === "" || seg === ".") continue;
    if (seg === ".." || seg.startsWith(".") || seg.includes("\\")) return null;
    out.push(seg);
  }
  const joined = out.join("/");
  return joined && ASSET_IMAGE.test(joined) ? joined : null;
}

/** The id a rewritten wiki-link carries. A body is author-written text, so the
 *  percent-escapes may be malformed or not UTF-8 (`%FF`, a lone `%C3`):
 *  decoding must never throw during render. Such a link is not a concept link,
 *  and falls back to the plain link text (null). */
function decodeConceptTarget(encoded: string): string | null {
  try {
    return decodeURIComponent(encoded);
  } catch {
    return null;
  }
}

/**
 * The concept a relative Markdown link points at, or null when it is not one:
 * a scheme, a `//host`, a `#fragment`, or a path without `.md` that the server
 * did not resolve (`outbound`, the rule the graph uses for such a path). `/x.md` is root-relative; the others resolve against
 * the directory of the file holding the link. An expanded concept `m/c` lives
 * in `m/c/index.md`, so its links have two possible bases; the one the server
 * resolved (`outbound`) wins, else the id's directory.
 */
export function resolveConceptHref(href: string, id: string, outbound: readonly string[] = []): string | null {
  if (/^([a-z][a-z0-9+.-]*:|\/\/|#)/i.test(href)) return null;
  let path = href.replace(/[?#].*$/, "");
  try {
    path = decodeURIComponent(path);
  } catch {
    // a malformed % stays as written
  }
  if (!path) return null;
  const page = path.endsWith(".md");
  const join = (base: string[]) => {
    const parts = path.startsWith("/") ? [] : base;
    const out = [...parts];
    for (const seg of path.split("/")) {
      if (seg === "" || seg === ".") continue;
      if (seg === "..") out.pop();
      else out.push(seg);
    }
    if (page) {
      out[out.length - 1] = out.at(-1)!.slice(0, -3);
      if (out.at(-1) === "index" && out.length > 1) out.pop();
    }
    return out.join("/");
  };
  const dir = id.split("/").slice(0, -1);
  const candidates = [join(dir), join(id.split("/"))];
  return candidates.find((c) => outbound.includes(c)) ?? (page ? candidates[0]! : null);
}

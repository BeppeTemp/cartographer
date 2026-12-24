---
topic: architecture
---

# D-new-atlas-body-is-its-source — The Atlas reads a page as its source, and a link in it stays in the KB

**Decision.** In a body rendered by the Atlas, raw HTML becomes the text the author wrote before the sanitiser runs
(`<br>` is a line break, a closed comment is left out). The parser says what is code, and wiki-links are rewritten in
the source and parsed again. A relative link never navigates: it opens a page of the KB on screen or is shown as its
text and the path it names; a path without `.md` is a page only when the server resolved the body's link to it
(`outbound`). The Atlas does not open the named file.

**Why.** `rehype-sanitize` drops `html` nodes, so words in angle brackets vanished without a word. A relative link
resolved against `/ui/` and opened the first KB. The price: markup an author wrote on purpose (`<details>`, `<div>`)
is visible as text, and a body with a wiki-link is parsed twice. Images are the only assets served (D2506), so another
type of file needs a route of its own, which is not part of this.

**Alternatives rejected.**

- Rendering a list of safe tags: lets markup from a KB into the page, and `<old>` is still lost.
- Rewriting wiki-links in the text nodes: the parser has already cut a table cell at the `|` of `[[id|label]]`.
- A route that serves any asset, so that a file link opens: a new surface for KB content, separate from this defect.

**Consequences.** `rehype-sanitize` stays as the second barrier and `rehype-raw` is never added. No `html` node may
reach the sanitiser. A new caller of `Markdown` passes `hrefOf` and `onNavigate`, else a wiki-link is text.

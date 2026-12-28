import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { assetPathOf, Markdown, resolveConceptHref } from "../components/Markdown";
import { linkWikiLinks } from "../lib/markdownsource";

describe("resolveConceptHref", () => {
  it.each([
    ["page.md", "area/page"],
    ["../other/x.md", "other/x"],
    ["/x.md", "x"],
    ["sub/index.md", "area/sub"],
    ["page.md#sec", "area/page"],
  ])("%s from area/a is %s", (href, want) => {
    expect(resolveConceptHref(href, "area/a")).toBe(want);
  });
  it.each(["https://example.com/x.md", "//host/x.md", "#frag", "file.pdf", "mailto:a@example.com", "page"])(
    "leaves %s alone",
    (href) => expect(resolveConceptHref(href, "area/a")).toBeNull(),
  );
  it("decodes the path, and keeps a malformed escape as written", () => {
    expect(resolveConceptHref("my%20page.md", "area/a")).toBe("area/my page");
    expect(resolveConceptHref("bad%E0%A4%A.md", "area/a")).toBe("area/bad%E0%A4%A");
  });

  it("an expanded concept resolves against the base the server resolved", () => {
    expect(resolveConceptHref("s.md", "map/c", ["map/c/s"])).toBe("map/c/s");
    expect(resolveConceptHref("s.md", "map/c", ["map/s"])).toBe("map/s");
  });
});

describe("links in a concept body", () => {
  it("a relative .md link navigates inside the Atlas and a wiki-link carries the kb", async () => {
    const onNavigate = vi.fn();
    render(
      <Markdown
        conceptId="area/a"
        onNavigate={onNavigate}
        hrefOf={(id) => `?kb=kb-a&concept=${encodeURIComponent(id)}`}
      >
        {"[p](page.md) and [[infra/x]] and [e](https://example.com)"}
      </Markdown>,
    );
    await userEvent.click(screen.getByText("p"));
    expect(onNavigate).toHaveBeenCalledWith("area/page");
    expect(screen.getByText("infra/x").getAttribute("href")).toBe("?kb=kb-a&concept=infra%2Fx");
    expect(screen.getByText(/^e/).getAttribute("href")).toBe("https://example.com");
  });

  // AC-atlas-shows-source-2
  it.each([
    ["a ~~~ fence", "~~~\n[[a/b]]\n~~~"],
    ["a double-backtick span", "see ``[[a/b]] ` x``"],
    ["a fence longer than the one inside it", "````\n```\n[[a/b]]\n```\n[[a/b]]\n````"],
    ["a ~~~ fence that holds backticks", "~~~\n```\n[[a/b]]\n~~~"],
    ["an indented block", "text\n\n    [[a/b]]"],
    ["a fence in a nested list with a blank line", "- one\n  - two\n\n    ```\n    x\n\n    [[a/b]]\n    ```"],
    ["a fence in a quote", "> ```\n> [[a/b]]\n> ```"],
    ["a span that opens a link it does not close", "`[[` then"],
  ])("leaves a wiki-link literal in %s", (_name, code) => {
    const { container } = render(<Markdown onNavigate={() => {}}>{`${code}\n\n[[c]]`}</Markdown>);
    expect([...container.querySelectorAll("a")].map((a) => a.textContent)).toEqual(["c"]);
    expect(container.querySelector("code")!.textContent).toContain("[[");
  });

  // AC-atlas-shows-source-2
  it("leaves a shell test as written, and links a labelled wiki-link in a table", () => {
    const body = "    if [[ -f /etc/hosts ]]; then\n\n| a |\n|---|\n| [[ops/dns|the DNS]] |";
    const { container } = render(<Markdown onNavigate={() => {}}>{body}</Markdown>);
    expect(container.querySelector("pre")!.textContent).toContain("if [[ -f /etc/hosts ]]; then");
    expect(container.querySelector("td a")!.textContent).toBe("the DNS");
  });

  it("an inline span does not cross a paragraph break", () => {
    const { container } = render(<Markdown onNavigate={() => {}}>{"a `x\n\n[[a/b]] and `y`"}</Markdown>);
    expect(container.querySelector("a")!.textContent).toBe("a/b");
  });

  it("no node attribute reaches the DOM", () => {
    const { container } = render(<Markdown conceptId="a/b">{"[x](y.md) [e](https://example.com)"}</Markdown>);
    expect(container.querySelector("[node]")).toBeNull();
  });
});

describe("a malformed wiki-link target", () => {
  it.each(["%FF", "%C3", "a%C3", "%E0%A4%A"])("%s renders as plain text without throwing", (esc) => {
    const { container } = render(<Markdown conceptId="a/b">{`see [label](concept-link/${esc}) end`}</Markdown>);
    expect(container.textContent).toContain("label");
    expect(container.querySelector("a")).toBeNull();
  });
  it("a valid escape still navigates", () => {
    const { container } = render(<Markdown onNavigate={() => {}}>{"[[a b/c]]"}</Markdown>);
    expect(container.querySelector("a.markdown__wikilink")).not.toBeNull();
  });
});

// AC-cross-kb-links-21
describe("linkWikiLinks cross", () => {
  const cross = [
    { direction: "out" as const, kb: "kb-b", id: "infra/dns", state: "resolved" as const },
    { direction: "out" as const, kb: "kb-b", id: "infra/gone", state: "missing" as const },
    { direction: "out" as const, kb: "kb-b", id: "infra/hidden", state: "unresolved" as const },
    { direction: "out" as const, kb: "kb-b", id: "infra/scope", state: "out_of_scope" as const },
  ];
  it("renders a resolved link as a link to the other KB's page", () => {
    expect(linkWikiLinks("see [[kb:kb-b/infra/dns|the DNS]]", cross)).toBe("see [the DNS](cross-link/kb-b/infra%2Fdns)");
  });
  it.each(["infra/gone", "infra/hidden", "infra/scope", "infra/none"])("%s is plain text with no href", (id) => {
    expect(linkWikiLinks(`[[kb:kb-b/${id}]]`, cross)).toBe(`kb:kb-b/${id}`);
  });
  it("a link with no list, a server qualifier or in code is never a link", () => {
    expect(linkWikiLinks("[[kb:kb-b/infra/dns]]")).toBe("kb:kb-b/infra/dns");
    expect(linkWikiLinks("[[kb:kb-b@srv/infra/dns]]", cross)).toBe("kb:kb-b@srv/infra/dns");
    const { container } = render(
      <Markdown cross={cross} onOpenCross={() => {}}>{"`[[kb:kb-b/infra/dns]]`"}</Markdown>,
    );
    expect(container.querySelector("a")).toBeNull();
    expect(container.querySelector("code")!.textContent).toBe("[[kb:kb-b/infra/dns]]");
  });
  it("an in-KB link keeps its form", () => {
    expect(linkWikiLinks("[[a/b]]", cross)).toBe("[a/b](concept-link/a%2Fb)");
  });
  it("follows a resolved link into the other KB, and draws the rest as text", async () => {
    const open = vi.fn();
    const { container } = render(
      <Markdown conceptId="a/b" cross={cross} onOpenCross={open}>
        {"[[kb:kb-b/infra/dns]] and [[kb:kb-b/infra/hidden]]"}
      </Markdown>,
    );
    expect(container.querySelectorAll("a")).toHaveLength(1);
    await userEvent.click(screen.getByRole("link", { name: "kb:kb-b/infra/dns" }));
    expect(open).toHaveBeenCalledWith("kb-b", "infra/dns");
    expect(container.textContent).toContain("kb:kb-b/infra/hidden");
  });
});

describe("images in a concept body", () => {
  it.each([
    ["schema.svg", "schema.svg"],
    ["./img/shot.PNG", "img/shot.PNG"],
    ["my%20plot.webp?v=2#x", "my plot.webp"],
  ])("%s names the asset %s", (src, want) => {
    expect(assetPathOf(src)).toBe(want);
  });
  it.each([
    "https://example.com/p.png",
    "//example.com/p.png",
    "data:image/png;base64,AA",
    "/abs/p.png",
    "../other/p.png",
    "img/../../p.png",
    ".hidden/p.png",
    "notes.txt",
    "bad%E0%A4%A.png",
    "#frag",
  ])("%s names no asset", (src) => expect(assetPathOf(src)).toBeNull());

  it("shows an asset of the concept, read through loadAsset", async () => {
    const loadAsset = vi.fn().mockResolvedValue("data:image/svg+xml;base64,PHN2Zy8+");
    const { container } = render(<Markdown conceptId="area/a" loadAsset={loadAsset}>{"![schema](schema.svg)"}</Markdown>);
    // The placeholder until the read resolves, then the image itself.
    await vi.waitFor(() => expect(container.querySelector("img")).not.toBeNull());
    const img = screen.getByRole("img", { name: "schema" });
    expect(img.tagName).toBe("IMG");
    expect(img).toHaveAttribute("src", "data:image/svg+xml;base64,PHN2Zy8+");
    expect(loadAsset).toHaveBeenCalledWith("schema.svg", expect.any(AbortSignal));
  });

  it("keeps the placeholder for a remote image, a failed read and a non-image answer", async () => {
    const loadAsset = vi.fn((path: string) =>
      path === "gone.png" ? Promise.reject(new Error("404")) : Promise.resolve("data:text/html;base64,PGI+"),
    );
    const { container } = render(
      <Markdown conceptId="area/a" loadAsset={loadAsset}>
        {"![remote](https://example.invalid/p.gif) ![gone](gone.png) ![html](page.png)"}
      </Markdown>,
    );
    await vi.waitFor(() => expect(loadAsset).toHaveBeenCalledTimes(2));
    await Promise.resolve();
    expect(container.querySelector("img")).toBeNull();
    expect(screen.getAllByRole("img")).toHaveLength(3);
  });
});

describe("the text of a page is its source", () => {
  // AC-atlas-shows-source-1
  it("shows a word in angle brackets", () => {
    const { container } = render(<Markdown>{"Run rename <old> <new> now"}</Markdown>);
    expect(container.textContent).toBe("Run rename <old> <new> now");
    expect(container.querySelector("old, new")).toBeNull();
  });

  // AC-atlas-shows-source-1
  it("shows a block of HTML line under line, and renders the Markdown after it", () => {
    const body = "<details>\n<summary>Rollback</summary>\nstop it\n</details>\n\n## After";
    const { container } = render(<Markdown>{body}</Markdown>);
    expect(container.querySelector("details, summary")).toBeNull();
    const shown = container.querySelector("p")!;
    expect(shown.textContent).toBe("<details>\n<summary>Rollback</summary>\nstop it\n</details>");
    expect(shown.querySelectorAll("br")).toHaveLength(3);
    expect(screen.getByRole("heading", { name: "After" })).toBeInTheDocument();
  });

  // AC-atlas-shows-source-1
  it.each(["<br>", "<br/>", "<br />"])("%s in a table cell is a line break", (br) => {
    const { container } = render(<Markdown>{`| a |\n|---|\n| first${br}second |`}</Markdown>);
    expect(container.querySelector("td br")).not.toBeNull();
    expect(container.querySelector("td")!.textContent!.replace("\n", "")).toBe("firstsecond");
  });

  // AC-atlas-shows-source-1
  it("leaves a closed comment out and shows one that never closes", () => {
    const { container } = render(<Markdown>{"a <!-- hidden --> b\n\n<!-- gone -->\n\n<!-- open\n\nrest"}</Markdown>);
    expect(container.textContent).not.toContain("hidden");
    expect(container.textContent).not.toContain("gone");
    expect(container.textContent).toContain("<!-- open");
    expect(container.textContent).toContain("rest");
  });

  // AC-atlas-shows-source-1
  it("shows HTML in a quote and a list item, and leaves HTML in code untouched", () => {
    const { container } = render(<Markdown>{"> <b>\n\n- <i>\n\n`<br>`\n\n```\n<!-- kept -->\n```"}</Markdown>);
    expect(container.querySelector("blockquote")!.textContent).toContain("<b>");
    expect(container.querySelector("li")!.textContent).toContain("<i>");
    expect(container.querySelector("p code")!.textContent).toBe("<br>");
    expect(container.querySelector("pre")!.textContent).toContain("<!-- kept -->");
  });
});

// AC-atlas-shows-source-3
describe("a relative link stays in the page", () => {
  const show = (body: string, outbound: string[] = [], onNavigate = vi.fn()) =>
    render(
      <Markdown conceptId="area/a" outbound={outbound} onNavigate={onNavigate}>
        {body}
      </Markdown>,
    );

  it.each(["scripts/run.sh", "../ops/", "/abs/data.csv", "?kb=kb-b", "page"])("%s is the name of a file", (path) => {
    const { container } = show(`[the label](${path})`);
    expect(container.querySelector("a")).toBeNull();
    expect(container.querySelector(".markdown__file")!.textContent).toBe(`the label ${path}`);
    expect(container.querySelector(".markdown__file code")!.textContent).toBe(path);
  });

  it("a path without .md the server resolved opens that page", async () => {
    const onNavigate = vi.fn();
    show("[dns](../ops/dns)", ["ops/dns"], onNavigate);
    await userEvent.click(screen.getByRole("link", { name: "dns" }));
    expect(onNavigate).toHaveBeenCalledWith("ops/dns");
  });

  it("shows a decoded name that is its own label once", () => {
    const { container } = show("[my file.sh](my%20file.sh)");
    expect(container.querySelector(".markdown__file")!.textContent).toBe("my file.sh");
  });

  it("keeps an image inside a link to a file", () => {
    const { container } = show("[![the diagram](diagram.svg)](diagram.svg)");
    expect(container.querySelector("a")).toBeNull();
    expect(screen.getByRole("img", { name: "the diagram" })).toBeTruthy();
    expect(container.querySelector(".markdown__file > code")!.textContent).toBe("diagram.svg");
  });

  it.each(["[x](javascript:alert(1))", "[y]()"])("%s is text", (body) => {
    const { container } = show(body);
    expect(container.querySelector("a")).toBeNull();
    expect(container.textContent).toBe(body[1]);
  });

  it("a wiki-link with no KB to open it in is text", () => {
    const { container } = render(<Markdown>{"[[ops/dns]]"}</Markdown>);
    expect(container.querySelector("a")).toBeNull();
    expect(container.textContent).toBe("ops/dns");
  });
});

// AC-second-round-fixes-4
describe("a click on a concept link", () => {
  const cross = [{ direction: "out" as const, kb: "kb-b", id: "infra/dns", state: "resolved" as const }];
  const show = () => {
    const onNavigate = vi.fn();
    const onOpenCross = vi.fn();
    render(
      <Markdown cross={cross} onNavigate={onNavigate} onOpenCross={onOpenCross}>
        {"[[ops/dns]] and [[kb:kb-b/infra/dns]]"}
      </Markdown>,
    );
    return [
      [screen.getByRole("link", { name: "ops/dns" }), onNavigate],
      [screen.getByRole("link", { name: "kb:kb-b/infra/dns" }), onOpenCross],
    ] as const;
  };

  it("navigates and stops the browser's action when plain", () => {
    for (const [link, open] of show()) {
      // false: the default action was prevented.
      expect(fireEvent.click(link)).toBe(false);
      expect(open).toHaveBeenCalledOnce();
    }
  });

  it.each(["ctrlKey", "metaKey", "shiftKey", "altKey"])("is left to the browser with %s", (key) => {
    for (const [link, open] of show()) {
      expect(fireEvent.click(link, { [key]: true })).toBe(true);
      expect(open).not.toHaveBeenCalled();
    }
  });
});

import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { App } from "../App";
import { bootedVersionButton, json, openPanels, reviewSkill, stubApi } from "./fixtures";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { Markdown } from "../components/Markdown";
import { clearToken, hasToken, restoreToken, setToken } from "../api/client";

describe("markdown is rendered as untrusted content", () => {
  it("does not execute or emit raw HTML from a concept body", () => {
    const body = [
      "# Heading",
      "",
      "<script>window.__pwned = true;</script>",
      "",
      '<img src="x" onerror="window.__pwned = true">',
      "",
      "<div onclick=\"window.__pwned = true\">click</div>",
    ].join("\n");

    const { container } = render(<Markdown>{body}</Markdown>);

    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector("img")).toBeNull();
    // The handlers are shown as text: no element carries one.
    expect(container.querySelector("[onerror], [onclick]")).toBeNull();
    expect(container.textContent).toContain("<script>window.__pwned = true;</script>");
    expect((window as unknown as { __pwned?: boolean }).__pwned).toBeUndefined();
    // The heading still renders: disabling HTML must not disable Markdown.
    expect(screen.getByRole("heading", { name: "Heading" })).toBeInTheDocument();
  });

  it("marks external links noopener noreferrer and leaves internal ones alone", () => {
    const { container } = render(
      <Markdown>{"[out](https://example.invalid/page) and [in](#section)"}</Markdown>,
    );
    const external = container.querySelector('a[href="https://example.invalid/page"]');
    expect(external).toHaveAttribute("rel", expect.stringContaining("noopener"));
    expect(external).toHaveAttribute("rel", expect.stringContaining("noreferrer"));
    expect(external).toHaveAttribute("target", "_blank");

    const internal = container.querySelector('a[href="#section"]');
    expect(internal).not.toHaveAttribute("target");
  });

  it("opens a protocol-relative link in a new tab, never in the Atlas's own", () => {
    const { container } = render(<Markdown>{"[away](//example.invalid/page)"}</Markdown>);
    const link = container.querySelector('a[href="//example.invalid/page"]');
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", expect.stringContaining("noopener"));
  });

  it("never fetches a remote image", () => {
    const { container } = render(<Markdown>{"![alt](https://example.invalid/pixel.gif)"}</Markdown>);
    expect(container.querySelector("img")).toBeNull();
    expect(screen.getByRole("img", { name: "alt" })).toBeInTheDocument();
  });
});

describe("the bearer token", () => {
  beforeEach(() => {
    clearToken();
    localStorage.clear();
    sessionStorage.clear();
  });

  it("stays in memory when the viewer does not ask to be remembered", () => {
    setToken("secret-token");
    expect(hasToken()).toBe(true);
    expect(sessionStorage.getItem("cartographer.token")).toBeNull();
    expect(JSON.stringify(localStorage)).not.toContain("secret-token");
  });

  it("goes to sessionStorage, never localStorage, when remembered for the tab", () => {
    setToken("secret-token", true);
    expect(sessionStorage.getItem("cartographer.token")).toBe("secret-token");
    expect(JSON.stringify(localStorage)).not.toContain("secret-token");
  });

  it("is cleared from every store on sign-out", () => {
    setToken("secret-token", true);
    clearToken();
    expect(hasToken()).toBe(false);
    expect(sessionStorage.getItem("cartographer.token")).toBeNull();
  });

  it("survives a storage accessor that throws", () => {
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("denied");
    });
    expect(() => setToken("secret-token", true)).not.toThrow();
    expect(hasToken()).toBe(true);
    spy.mockRestore();
  });

  it("restores nothing when the tab has no stored token", () => {
    expect(restoreToken()).toBeNull();
  });

  it("keeps a token typed without 'remember' across the boot that follows sign-in", () => {
    // The sign-in reboots the app, and the boot calls restoreToken: an empty
    // tab store must not erase the token that was just entered.
    setToken("secret-token");
    expect(restoreToken()).toBe("secret-token");
    expect(hasToken()).toBe(true);
  });

  it("travels in the Authorization header, never in the URL", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ kbs: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    setToken("secret-token");

    const { fetchKBs } = await import("../api/client");
    await fetchKBs();

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).not.toContain("secret-token");
    expect((init.headers as Record<string, string>).Authorization).toBe("Bearer secret-token");
    vi.unstubAllGlobals();
  });
});

describe("an artifact's files are rendered as untrusted content", () => {
  it("keeps script in a SKILL.md, its frontmatter and a script file inert", { timeout: 10_000 }, async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=artifacts&artifact=skill%2Freview");
    const hostile = {
      ...reviewSkill,
      files: [
        {
          ...reviewSkill.files[0]!,
          content:
            '---\nname: review\ndescription: <img src=x onerror="window.__pwned = true">\n---\n# Steps\n\n<script>window.__pwned = true;</script>\n',
        },
        { path: "skills/review/run.sh", sha256: "s", size: 40, executable: true, content: "<script>window.__pwned = true;</script>" },
      ],
    };
    stubApi({ "/artifact?": () => json(hostile) });
    const user = userEvent.setup();
    render(<App />);
    // The article carries aria-label: a label lookup waits for the boot without
    // a role query (no computed styles over the whole app under css: true), with
    // the budget of a boot rather than the default 1000 ms.
    const detail = await screen.findByLabelText("Artifact skill/review", undefined, { timeout: 4000 });
    expect(detail.tagName).toBe("ARTICLE");
    expect(detail.querySelector("script, img")).toBeNull();
    // Shown as text: no element carries the handler.
    expect(detail.querySelector("[onerror]")).toBeNull();
    expect(within(detail).getByText('<img src=x onerror="window.__pwned = true">')).toBeInTheDocument();
    await user.click(within(detail).getByRole("tab", { name: "run.sh" }));
    expect(detail.querySelector("script")).toBeNull();
    expect(within(detail).getByText("<script>window.__pwned = true;</script>")).toBeInTheDocument();
    expect((window as { __pwned?: boolean }).__pwned).toBeUndefined();
    vi.unstubAllGlobals();
  });
});

describe("a release's changelog is rendered as untrusted content (D862)", () => {
  it("keeps script, an onerror image and a javascript: link inert, and refuses a non-https release URL", { timeout: 10_000 }, async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a");
    localStorage.clear();
    sessionStorage.clear();
    openPanels();
    const hostile = {
      current: "1.2.3",
      releases_url: "javascript:window.__pwned = true",
      releases: [
        {
          version: "1.2.3",
          url: "javascript:window.__pwned = true",
          published_at: "2026-09-02T10:00:00Z",
          truncated: true,
          prerelease: false,
          current: true,
          body: [
            "### Features",
            "",
            "<script>window.__pwned = true;</script>",
            "",
            '<img src=x onerror="window.__pwned = true">',
            "",
            "[click](javascript:window.__pwned = true) and ![pixel](https://example.invalid/p.gif)",
          ].join("\n"),
        },
      ],
    };
    stubApi({ "/health": () => json({ version: "1.2.3" }), "/releases": () => json(hostile) });
    const user = userEvent.setup();
    render(<App />);
    // The version sits at the foot of the left rail.
    // A label lookup for the boot (no role query, no computed styles over the
    // whole app), and the dialog read synchronously once the click has landed.
    await user.click(await bootedVersionButton(/Meridian version v1\.2\.3/));
    const sheet = screen.getByRole("dialog", { name: "Releases" });
    await within(sheet).findByRole("heading", { name: "Features" });

    expect(sheet.querySelector("script, img")).toBeNull();
    expect(sheet.querySelector("[onerror], [onclick]")).toBeNull();
    expect(sheet.textContent).toContain("<script>window.__pwned = true;</script>");
    // Shown, if at all, as text; and no link anywhere carries a javascript: target.
    for (const a of sheet.querySelectorAll("a")) expect(a.getAttribute("href") ?? "").not.toMatch(/^javascript:/i);
    // The server-supplied release URL is not followed unless it is https: the
    // heading is plain text and the truncation notice has no link.
    expect(within(sheet).getByRole("heading", { name: "v1.2.3" }).querySelector("a")).toBeNull();
    expect(within(sheet).queryByRole("link", { name: /GitHub/ })).toBeNull();
    expect((window as { __pwned?: boolean }).__pwned).toBeUndefined();
    vi.unstubAllGlobals();
  });
});

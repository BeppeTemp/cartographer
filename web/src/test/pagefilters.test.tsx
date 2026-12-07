import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { readViewState, viewStateToSearch } from "../lib/viewstate";
import { json, stubApi } from "./fixtures";

const work = {
  total: 3,
  open_concepts: 3,
  by_status: { open: 2, "in-progress": 1 },
  by_map: { infra: 2, notes: 1 },
  open_items: 0,
  entries: [
    { id: "infra/a", title: "Alpha", type: "Task", map: "infra", status: "open", open_phase: true, stale: true, age_days: 90, items: [] },
    { id: "infra/b", title: "Beta", type: "Topic", map: "infra", status: "in-progress", open_phase: true, stale: false, items: [] },
    { id: "notes/c", title: "Gamma", type: "Note", map: "notes", status: "open", open_phase: true, stale: false, items: [] },
  ],
};

const NOW = Date.now();
const ago = (days: number) => new Date(NOW - days * 86_400_000).toISOString();
const change = (id: string, authors: string[]) => ({
  id,
  change: "modified",
  last_at: ago(0),
  last_edit_at: ago(0),
  authors,
  ops: ["concept_write"],
});
const changes = {
  since: "7d",
  commit_count: 3,
  concepts: [change("infra/alpha", ["agent-a"]), change("infra/beta", ["bob-lee"]), change("notes/gamma", ["agent-a"])],
};

describe("the page filters in the URL", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("reads and writes each page's keys on its own panel only", () => {
    const work = readViewState("?kb=kb-a&panel=work&wmap=infra&wstale=1&author=x");
    expect(work.filters).toEqual({ wmap: "infra", wstale: "1" });
    expect(viewStateToSearch(work)).toBe("?kb=kb-a&panel=work&wmap=infra&wstale=1");
    // Another panel carries none, and drops the ones a stale state holds.
    expect(readViewState("?kb=kb-a&wmap=infra").filters).toEqual({});
    expect(viewStateToSearch({ ...work, panel: "health" })).toBe("?kb=kb-a&panel=health");
    expect(readViewState("?panel=activity&since=30d&author=bob-lee&atab=surveyor&upkeep=1&amap=infra&svmap=notes").filters).toEqual({
      since: "30d",
      author: "bob-lee",
      atab: "surveyor",
      upkeep: "1",
      amap: "infra",
      svmap: "notes",
    });
    expect(readViewState("?panel=health&hview=checks").filters).toEqual({ hview: "checks" });
  });

  it("keeps Work's filters through opening a concept and closing it, and from a link", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=work&wmap=infra");
    stubApi({ "/work": () => json(work) });
    const user = userEvent.setup();
    render(<App />);
    const panel = await screen.findByRole("region", { name: "Open work" });
    // The link's Map is not dropped while the board loads.
    await within(panel).findByText("Alpha");
    expect(within(panel).queryByText("Gamma")).not.toBeInTheDocument();
    expect(window.location.search).toContain("wmap=infra");

    const byStatus = within(panel).getByRole("list", { name: "Filter by status" });
    await user.click(within(byStatus).getByRole("button", { name: /^in-progress/ }));
    expect(window.location.search).toContain("wstatus=in-progress");
    // A switch is `1`, and off it leaves the link.
    await user.click(within(panel).getByRole("checkbox", { name: /^Stale only/ }));
    expect(window.location.search).toContain("wstale=1");
    await user.click(within(panel).getByRole("checkbox", { name: /^Stale only/ }));
    expect(window.location.search).not.toContain("wstale");

    await user.click(within(panel).getByText("Beta"));
    expect(window.location.search).toContain("concept=infra%2Fb");
    expect(window.location.search).not.toContain("wmap=");
    await user.click(await screen.findByRole("button", { name: "Close inspector" }));
    await waitFor(() => expect(window.location.search).toContain("panel=work"));
    expect(window.location.search).toContain("wmap=infra");
    expect(window.location.search).toContain("wstatus=in-progress");
    const back = await screen.findByRole("region", { name: "Open work" });
    // The same list: Beta alone, its chip still pressed.
    expect(within(back).getByText("Beta")).toBeInTheDocument();
    expect(within(back).queryByText("Alpha")).not.toBeInTheDocument();
    expect(within(within(back).getByRole("list", { name: "Filter by status" })).getByRole("button", { name: /^in-progress/ })).toHaveAttribute("aria-pressed", "true");
  });

  it("does not carry a page's filters to another page", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=work&wmap=infra");
    stubApi({ "/work": () => json(work), "/changes": () => json(changes) });
    const user = userEvent.setup();
    render(<App />);
    await screen.findByRole("region", { name: "Open work" });
    await user.click(await screen.findByRole("button", { name: "Activity" }));
    await waitFor(() => expect(window.location.search).toContain("panel=activity"));
    expect(window.location.search).not.toContain("wmap=");
  });

  it("keeps Activity's window, author and Map in the link and through a concept", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=activity&since=30d&author=agent-a");
    // The first diff is refused (the row opens the concept instead); the page
    // that comes back reopens that row's diff, and gets it.
    let refuse = true;
    const m = stubApi({
      "/changes": () => json(changes),
      "/diff": () =>
        refuse
          ? json({ error: { code: "not_found", message: "not found" } }, 404)
          : json({ id: "infra/alpha", path: "infra/alpha.md", commits: 1, files: [{ path: "infra/alpha.md", status: "modified", before: "a\n", after: "b\n" }] }),
    });
    const user = userEvent.setup();
    render(<App />);
    const band = await screen.findByRole("region", { name: "Summary and filters" });
    // The window is the link's, and so is the request it sends.
    expect(m.mock.calls.some((c) => String(c[0]).includes("since=30d"))).toBe(true);
    expect(within(band).getByRole("button", { name: /^agent-a/ })).toHaveAttribute("aria-pressed", "true");
    expect(document.querySelectorAll(".timeline__entry")).toHaveLength(2);

    await user.click(screen.getByRole("button", { name: /infra\/alpha/ }));
    await waitFor(() => expect(window.location.search).toContain("concept=infra%2Falpha"));
    refuse = false;
    await user.click(await screen.findByRole("button", { name: "Close inspector" }));
    await waitFor(() => expect(window.location.search).toContain("panel=activity"));
    expect(window.location.search).toContain("since=30d");
    expect(window.location.search).toContain("author=agent-a");
    const again = await screen.findByRole("region", { name: "Summary and filters" });
    expect(within(again).getByRole("button", { name: /^agent-a/ })).toHaveAttribute("aria-pressed", "true");
    expect(document.querySelectorAll(".timeline__entry")).toHaveLength(2);
  });

  it("keeps a linked author while its window loads over the previous window's data", async () => {
    // bob-lee changed things only in the 30-day answer: the 7-day data on screen would prune him.
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=activity");
    const week = { ...changes, concepts: [change("infra/alpha", ["agent-a"])] };
    const m = stubApi({ "/changes": () => json(week) });
    const base = m.getMockImplementation()!;
    m.mockImplementation(async (url: string) => {
      if (!String(url).includes("since=30d")) return base(url);
      await new Promise((r) => setTimeout(r, 150));
      return json(changes);
    });
    render(<App />);
    await screen.findByRole("region", { name: "Summary and filters" });
    act(() => {
      window.history.pushState(null, "", "/ui/?kb=kb-a&panel=activity&since=30d&author=bob-lee");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 50));
    });
    expect(window.location.search).toContain("author=bob-lee");
    const band = await screen.findByRole("button", { name: /^bob-lee/ });
    expect(band).toHaveAttribute("aria-pressed", "true");
    expect(window.location.search).toContain("author=bob-lee");
  });

  it("puts Health's view in the link, and Back restores it", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=health");
    stubApi({ "/checks": () => json({ categories: ["pages"], checks: [{ name: "orphan", category: "pages", fixable: false, auto: false }] }) });
    const user = userEvent.setup();
    render(<App />);
    await user.click(await screen.findByRole("button", { name: /What Health checks/ }));
    expect(window.location.search).toContain("hview=checks");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("What Cartographer checks");
    // A link to the view lands on it.
    act(() => {
      window.history.pushState(null, "", "/ui/?kb=kb-a&panel=health");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await screen.findByRole("button", { name: /What Health checks/ });
    act(() => {
      window.history.pushState(null, "", "/ui/?kb=kb-a&panel=health&hview=checks");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await waitFor(() => expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("What Cartographer checks"));
  });
});

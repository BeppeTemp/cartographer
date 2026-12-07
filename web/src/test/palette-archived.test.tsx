import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CommandPalette } from "../components/CommandPalette";
import type { GraphNode } from "../api/types";
import { json, stubApi } from "./fixtures";

/** The palette keeps archived pages out of a search unless asked (D820). */
describe("the command palette and archived pages", () => {
  afterEach(() => vi.unstubAllGlobals());

  const live = { id: "notes/quokka-live", title: "Quokka live", score: 2 };
  const old = { id: "archive/quokka", title: "Quokka rota", score: 1, archived: true };

  it("re-runs the query with include_archived and badges archived hits", async () => {
    const fetchMock = stubApi();
    const route = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string) => {
      if (!url.includes("/search?")) return route(url);
      const archived = url.includes("include_archived=1");
      return json({ query: "quokka", count: archived ? 2 : 1, results: archived ? [live, old] : [live] });
    });
    const user = userEvent.setup();
    render(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    await user.type(screen.getByRole("textbox", { name: /search concepts/i }), "quokka");
    await screen.findByRole("option", { name: /Quokka live/ });
    const urls = () => fetchMock.mock.calls.map((c) => String(c[0]));
    expect(urls().some((u) => u.includes("/search?"))).toBe(true);
    expect(urls().some((u) => u.includes("include_archived"))).toBe(false);
    expect(screen.queryByRole("option", { name: /Quokka rota/ })).not.toBeInTheDocument();

    const toggle = screen.getByRole("button", { name: "Include archived" });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    const archivedRow = await screen.findByRole("option", { name: /Quokka rota/ });
    expect(within(archivedRow).getByText("Archived")).toBeInTheDocument();
    expect(
      within(await screen.findByRole("option", { name: /Quokka live/ })).queryByText("Archived"),
    ).not.toBeInTheDocument();
    expect(urls().some((u) => u.includes("include_archived=1"))).toBe(true);
  });

  it("says nothing live matched when the server falls back to archived pages", async () => {
    stubApi({
      "/search": () => json({ query: "quokka", count: 1, results: [old], archived_fallback: true }),
    });
    const user = userEvent.setup();
    render(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    await user.type(screen.getByRole("textbox", { name: /search concepts/i }), "quokka");
    expect(await screen.findByText("Nothing live matched: these are archived pages.")).toBeInTheDocument();
    expect(screen.getByText("Archived")).toBeInTheDocument();
  });

  it("starts each opening without the toggle pressed", async () => {
    stubApi({ "/search": () => json({ query: "quokka", count: 0, results: null }) });
    const user = userEvent.setup();
    const { rerender } = render(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    await user.click(screen.getByRole("button", { name: "Include archived" }));
    expect(screen.getByRole("button", { name: "Include archived" })).toHaveAttribute("aria-pressed", "true");
    rerender(<CommandPalette open={false} kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    rerender(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    expect(screen.getByRole("button", { name: "Include archived" })).toHaveAttribute("aria-pressed", "false");
  });

  // The snapshot lists archived pages too; a title match must not bring them
  // back while a search leaves them out.
  it("keeps archived pages out of the title matches until the toggle is on", async () => {
    stubApi({ "/search": () => json({ query: "quokka", count: 0, results: null }) });
    const nodes: GraphNode[] = [
      { id: "notes/quokka-live", title: "Quokka live", status: "active", collection: "notes", in_degree: 0, out_degree: 0 },
      { id: "archive/quokka", title: "Quokka rota", status: "archived", collection: "archive", in_degree: 0, out_degree: 0 },
    ];
    const user = userEvent.setup();
    render(<CommandPalette open kb="kb-a" nodes={nodes} onClose={vi.fn()} onSelect={vi.fn()} />);
    await user.type(screen.getByRole("textbox", { name: /search concepts/i }), "quokka");
    expect(await screen.findByRole("option", { name: /Quokka live/ })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /Quokka rota/ })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Include archived" }));
    const archived = await screen.findByRole("option", { name: /Quokka rota/ });
    expect(within(archived).getByText("Archived")).toBeInTheDocument();
  });
});

describe("the command palette while the server answers", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("keeps the previous hits with Searching until the next answer, and has no empty state for an empty query", async () => {
    const fetchMock = stubApi();
    const route = fetchMock.getMockImplementation()!;
    let release: (() => void) | undefined;
    fetchMock.mockImplementation(async (url: string) => {
      if (!url.includes("/search?")) return route(url);
      if (url.includes("q=quokkaa")) await new Promise<void>((r) => (release = r));
      return json({ query: "quokka", count: 1, results: [{ id: "notes/quokka-live", title: "Quokka live", score: 2 }] });
    });
    const user = userEvent.setup();
    render(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    const input = screen.getByRole("textbox", { name: /search concepts/i });
    // Empty query, no nodes: nothing to say.
    expect(screen.queryByText(/No concept matches/)).not.toBeInTheDocument();
    await user.type(input, "quokka");
    await screen.findByRole("option", { name: /Quokka live/ });
    await user.type(input, "a");
    // The row stays while the new query is pending.
    expect(await screen.findByText(/Searching/)).toBeInTheDocument();
    expect(screen.getByRole("option", { name: /Quokka live/ })).toBeInTheDocument();
    await vi.waitFor(() => expect(release).toBeDefined());
    release!();
    await vi.waitFor(() => expect(screen.queryByText(/Searching/)).not.toBeInTheDocument());
  });

  it("shows Searching, not No concept matches, before the first answer", async () => {
    const fetchMock = stubApi();
    const route = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string) => {
      if (!url.includes("/search?")) return route(url);
      await new Promise(() => undefined);
      return json({});
    });
    const user = userEvent.setup();
    render(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    await user.type(screen.getByRole("textbox", { name: /search concepts/i }), "folded");
    expect(screen.getByText(/Searching/)).toBeInTheDocument();
    expect(screen.queryByText(/No concept matches/)).not.toBeInTheDocument();
  });
});

describe("the command palette when a search fails", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("drops the previous query's hits", async () => {
    const fetchMock = stubApi();
    const route = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string) => {
      if (!url.includes("/search?")) return route(url);
      if (url.includes("q=quokkaa")) return json({ error: { code: "internal", message: "boom" } }, 500);
      return json({ query: "quokka", count: 1, results: [{ id: "notes/quokka-live", title: "Quokka live", score: 2 }] });
    });
    const user = userEvent.setup();
    render(<CommandPalette open kb="kb-a" nodes={[]} onClose={vi.fn()} onSelect={vi.fn()} />);
    const input = screen.getByRole("textbox", { name: /search concepts/i });
    await user.type(input, "quokka");
    await screen.findByRole("option", { name: /Quokka live/ });
    await user.type(input, "a");
    await vi.waitFor(() => expect(screen.queryByRole("option", { name: /Quokka live/ })).not.toBeInTheDocument());
    expect(screen.queryByText(/Searching/)).not.toBeInTheDocument();
  });
});

describe("the command palette and the Type and Status filters", () => {
  it("lists a filtered-out page, marked", () => {
    const node = (id: string) => ({ id, title: id, type: "Note", status: "active", in_degree: 0, out_degree: 0 }) as GraphNode;
    render(
      <CommandPalette
        open
        nodes={[node("a/one"), node("a/two")]}
        filteredOut={new Set(["a/two"])}
        onClose={vi.fn()}
        onSelect={vi.fn()}
      />,
    );
    expect(screen.getByRole("option", { name: /a\/one/ })).not.toHaveAttribute("data-filtered");
    const hidden = screen.getByRole("option", { name: /a\/two/ });
    expect(hidden).toHaveAttribute("data-filtered", "true");
    expect(within(hidden).getByText("Filtered out")).toBeInTheDocument();
  });
});

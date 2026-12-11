import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { clearToken } from "../api/client";
import type { KBMap as KBMapData } from "../api/types";
import { readViewState, viewStateToSearch } from "../lib/viewstate";
import { json, overview, stubApi } from "./fixtures";
import { sceneStub } from "./sceneStub";

const kbRow = (name: string) => ({ name, status: "normal", ready: true, artifacts: true });
const twoKBs = () => json({ kbs: [kbRow("core-kb"), kbRow("kb-a")] });
const map: KBMapData = {
  nodes: [
    { name: "core-kb", ready: true, layer: 0 },
    { name: "kb-a", ready: true, layer: 1 },
  ],
  relations: [{ from: "kb-a", to: "core-kb" }],
  links: [{ from: "kb-a", to: "core-kb", count: 3 }],
  truncated: false,
};

/** A KB's stubbed findings and week of page changes; `fail` makes its lint answer 500. */
type Pulse = Record<string, { findings: number; changes: number; fail?: boolean }>;

/** The default stub, with two KBs, (optionally) a KB map answered, and each KB's findings and week of page changes. */
function stub(kbMap: KBMapData | null, kbs = true, pulse: Pulse = {}) {
  const fetchMock = stubApi();
  const base = fetchMock.getMockImplementation()!;
  fetchMock.mockImplementation(async (url: string) => {
    if (kbs && url.endsWith("/kbs")) return twoKBs();
    if (kbMap && url.endsWith("/kb-map")) return json(kbMap);
    const kb = /\/kbs\/([^/]+)\/(lint|changes)\?/.exec(url);
    const p = kb ? pulse[decodeURIComponent(kb[1] ?? "")] : undefined;
    if (kb && p) {
      if (kb[2] === "lint") {
        return p.fail ? json({ error: "lint: run" }, 500) : json({ findings: [], count: p.findings, by_check: {} });
      }
      // commit_count stays 0, as the server answers a partial reader: the card counts page changes.
      const byDay = p.changes > 0 ? { "2026-01-02": { work: p.changes - 1 }, "2026-01-03": { work: 1, upkeep: 4 } } : undefined;
      return json({ since: "7d", commit_count: 0, concepts: [], changes_by_day: byDay });
    }
    return base(url);
  });
  return fetchMock;
}

function open(search: string) {
  window.history.replaceState(null, "", `/ui/${search}`);
  localStorage.clear();
  sessionStorage.clear();
  localStorage.setItem("cartographer.panel.rail", "0");
}

beforeEach(() => sceneStub.reset());
afterEach(() => {
  vi.unstubAllGlobals();
  sceneStub.reset();
});

// AC-atlas-kb-map-9
describe("KBMap", () => {
  it("says why a KB's relations are unavailable", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub({
      ...map,
      nodes: [
        { name: "core-kb", ready: true, layer: 0, relations_unavailable: true, relations_unavailable_reason: "no_origin_head" },
        { name: "kb-a", ready: true, layer: 0, relations_unavailable: true, relations_unavailable_reason: "read_failed" },
      ],
    });
    render(<App />);
    const list = await screen.findByRole("list", { name: "Relations unavailable" });
    expect(list).toHaveTextContent("core-kb: the remote has not been fetched yet, sync first");
    expect(list).toHaveTextContent("kb-a: the relations could not be read");
    expect(list).toHaveTextContent("then sync and reload");
  });

  it("draws a hierarchy per root KB with its dependents under it, the rest standalone, and a click opens that KB", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub(
      { ...map, nodes: [...map.nodes, { name: "work-kb", ready: true, layer: 0 }] },
      true,
      { "core-kb": { findings: 2, changes: 5 }, "kb-a": { findings: 0, changes: 0 } },
    );
    const user = userEvent.setup();
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    const root = within(tree).getByRole("button", { name: /^core-kb/ });
    // The dependent sits in the root's children, below it.
    const child = within(tree).getByRole("button", { name: /^kb-a/ });
    expect(root.closest("li")?.querySelector(".kbmap__children")).toContainElement(child);
    expect(child).toHaveTextContent("→ core-kb · 3");
    const standalone = screen.getByRole("region", { name: /^Standalone/ });
    expect(within(standalone).getByRole("button", { name: /^work-kb/ })).toBeInTheDocument();
    expect(within(standalone).queryByRole("button", { name: /^core-kb/ })).toBeNull();
    expect(screen.getByRole("list", { name: "Cross-KB links" })).toHaveTextContent("kb-a → core-kb (3)");
    expect(screen.queryByRole("checkbox")).toBeNull();

    // Each card says how its week went once the KB's lint and changes answer.
    await waitFor(() => expect(root).toHaveTextContent("5 changes / 7d"));
    expect(root).toHaveTextContent("2 findings");
    await waitFor(() => expect(child).toHaveTextContent("no changes"));
    expect(child).not.toHaveTextContent("finding");

    // Opening a KB leaves the map for that KB's atlas: the state of the map is not kept.
    await user.click(child);
    expect(window.location.search).toContain("kb=kb-a");
    expect(window.location.search).not.toContain("panel=");
    await waitFor(() => expect(screen.queryByRole("list", { name: "Hierarchy of core-kb" })).toBeNull());
  });

  it("sizes a hierarchy by its leaves and says a quiet week in words", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub(map, true, { "core-kb": { findings: 0, changes: 0 }, "kb-a": { findings: 0, changes: 0 } });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    // One chain of two KBs: one leaf, which the CSS divides the panel's width by.
    expect(tree.style.getPropertyValue("--kbmap-leaves")).toBe("1");
    await waitFor(() => expect(tree).toHaveTextContent("no changes"));
  });

  it("reserves the pulse rows before the answers, labels the bar, and scales only once all settled", async () => {
    open("?kb=core-kb&panel=kbmap");
    const fetchMock = stub(map, true, { "core-kb": { findings: 1, changes: 5 }, "kb-a": { findings: 0, changes: 1 } });
    const inner = fetchMock.getMockImplementation()!;
    // Deferred answers: the test, not the scheduler, decides when each KB's pulse arrives.
    const deferred = () => {
      let release: () => void = () => undefined;
      const gate = new Promise<void>((r) => (release = r));
      return { gate, release };
    };
    const rootGate = deferred();
    const childGate = deferred();
    fetchMock.mockImplementation(async (url: string) => {
      if (/\/kbs\/core-kb\/(changes|lint)\?/.test(url)) await rootGate.gate;
      if (/\/kbs\/kb-a\/(changes|lint)\?/.test(url)) await childGate.gate;
      return inner(url);
    });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    const root = within(tree).getByRole("button", { name: /^core-kb/ });
    const child = within(tree).getByRole("button", { name: /^kb-a/ });
    // Before the answers: placeholder rows, no figure.
    expect(root.querySelector(".kbmap__bar")).not.toBeNull();
    expect(root.querySelector(".kbmap__pulse")).not.toBeNull();
    expect(root).toHaveTextContent("–");
    rootGate.release();
    // One KB has answered, the other not: no bar is scaled yet.
    await waitFor(() => expect(root).toHaveTextContent("5 changes / 7d"));
    expect(root.querySelector(".kbmap__bar")).toHaveAttribute("data-state", "loading");
    expect(root).toHaveTextContent("1 finding");
    expect(root).not.toHaveTextContent("1 findings");
    childGate.release();
    await waitFor(() => expect(child).toHaveTextContent("1 change / 7d"));
    expect(child).not.toHaveTextContent("1 changes");
    const bar = root.querySelector(".kbmap__bar");
    expect(bar).toHaveAttribute("data-state", "ready");
    expect(bar).toHaveAttribute("role", "img");
    expect(bar).toHaveAttribute("aria-label", "5 page changes in 7 days; log scale against the busiest KB (5)");
    expect(root).toHaveTextContent("7-day activity");
  });

  it("shows a dash for a KB whose pulse cannot be read", async () => {
    open("?kb=core-kb&panel=kbmap");
    const fetchMock = stub(map, true, { "core-kb": { findings: 0, changes: 3 }, "kb-a": { findings: 0, changes: 0 } });
    const inner = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes("/kbs/kb-a/changes") || url.includes("/kbs/kb-a/lint")) return json({ error: "x" }, 500);
      return inner(url);
    });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    const child = within(tree).getByRole("button", { name: /^kb-a/ });
    await waitFor(() => expect(child.querySelector(".kbmap__bar")).toHaveAttribute("data-state", "failed"));
    expect(child.querySelector(".kbmap__week")).toHaveTextContent("–");
  });

  it("keeps the week of a KB whose lint fails", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub(map, true, { "core-kb": { findings: 0, changes: 3, fail: true }, "kb-a": { findings: 0, changes: 0 } });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    const root = within(tree).getByRole("button", { name: /^core-kb/ });
    await waitFor(() => expect(root).toHaveTextContent("3 changes / 7d"));
    expect(root).not.toHaveTextContent("finding");
  });

  it("draws a chain deeper than eight KBs whole", async () => {
    open("?kb=core-kb&panel=kbmap");
    const names = Array.from({ length: 11 }, (_, i) => `kb-${String.fromCharCode(97 + i)}`);
    stub({
      nodes: names.map((name, i) => ({ name, ready: true, layer: i })),
      relations: names.slice(1).map((name, i) => ({ from: name, to: names[i]! })),
      links: [],
      truncated: false,
    });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of kb-a" });
    expect(within(tree).getByRole("button", { name: /^kb-k/ })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /^Standalone/ })).toBeNull();
  });

  it("places a KB with two parents once, under the first, naming the other", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub({
      nodes: [
        { name: "core-kb", ready: true, layer: 0 },
        { name: "kb-a", ready: true, layer: 0 },
        { name: "work-kb", ready: true, layer: 1 },
      ],
      relations: [
        { from: "work-kb", to: "kb-a" },
        { from: "work-kb", to: "core-kb" },
      ],
      links: [],
      truncated: false,
    });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    expect(within(tree).getByRole("button", { name: /^work-kb/ })).toHaveTextContent("also depends on kb-a");
    expect(screen.getAllByRole("button", { name: /^work-kb/ })).toHaveLength(1);
    // The other parent is a root too, never standalone, and names the dependent drawn elsewhere.
    const other = screen.getByRole("list", { name: "Hierarchy of kb-a" });
    expect(within(other).getByRole("button", { name: /^kb-a/ })).toHaveTextContent("needed by work-kb");
    expect(screen.queryByRole("region", { name: /^Standalone/ })).toBeNull();
    // No cross link: no list for them.
    expect(screen.queryByRole("list", { name: "Cross-KB links" })).toBeNull();
  });

  it("lists the KBs of a cycle as standalone instead of dropping them", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub({
      nodes: [
        { name: "core-kb", ready: true, layer: 0 },
        { name: "kb-a", ready: true, layer: 0 },
      ],
      relations: [
        { from: "kb-a", to: "core-kb" },
        { from: "core-kb", to: "kb-a" },
      ],
      links: [],
      truncated: false,
    });
    render(<App />);
    const standalone = await screen.findByRole("region", { name: /^Standalone/ });
    expect(within(standalone).getByRole("button", { name: /^core-kb/ })).toBeInTheDocument();
    expect(within(standalone).getByRole("button", { name: /^kb-a/ })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /^Hierarchies/ })).toBeNull();
  });
});

// AC-kb-contains-13, AC-kb-contains-14, AC-kb-contains-15
describe("KBMap with contained KBs", () => {
  const node = (name: string) => ({ name, ready: true, layer: 0 });

  it("draws the containment tree with each dependency as a chip over it", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub({
      nodes: [node("parent-kb"), node("kb-a"), node("kb-b")],
      relations: [{ from: "kb-b", to: "kb-a" }],
      contains: [
        { from: "parent-kb", to: "kb-a" },
        { from: "parent-kb", to: "kb-b" },
      ],
      links: [],
      truncated: false,
    });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of parent-kb" });
    expect(within(tree).getAllByRole("button")).toHaveLength(3);
    expect(screen.getAllByRole("button", { name: /^kb-b/ })).toHaveLength(1);
    // The dependency is a chip on the card that needs it, and there is no dependency tree.
    expect(within(tree).getByRole("button", { name: /^kb-b/ })).toHaveTextContent("needs kb-a");
    expect(within(tree).getByRole("button", { name: /^kb-a/ })).not.toHaveTextContent("needs");
    expect(screen.queryByRole("list", { name: "Hierarchy of kb-a" })).toBeNull();
    expect(screen.queryByRole("region", { name: /^Standalone/ })).toBeNull();
  });

  it("draws a KB under two parents once, under the first, naming the other, and a cycle as standalone", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub({
      nodes: [node("a-parent"), node("b-parent"), node("child"), node("loop-x"), node("loop-y"), node("lone")],
      relations: [],
      contains: [
        { from: "b-parent", to: "child" },
        { from: "a-parent", to: "child" },
        { from: "loop-x", to: "loop-y" },
        { from: "loop-y", to: "loop-x" },
      ],
      links: [],
      truncated: false,
    });
    render(<App />);
    const first = await screen.findByRole("list", { name: "Hierarchy of a-parent" });
    expect(within(first).getByRole("button", { name: /^child/ })).toHaveTextContent("also in b-parent");
    expect(screen.getAllByRole("button", { name: /^child/ })).toHaveLength(1);
    // The other parent is a root and names the child drawn elsewhere.
    const other = screen.getByRole("list", { name: "Hierarchy of b-parent" });
    expect(within(other).getByRole("button", { name: /^b-parent/ })).toHaveTextContent("also contains child");
    const standalone = screen.getByRole("region", { name: /^Standalone/ });
    for (const name of ["loop-x", "loop-y", "lone"]) {
      expect(within(standalone).getByRole("button", { name: new RegExp(`^${name}`) })).toBeInTheDocument();
    }
  });

  it("draws the dependency tree as before when contains is empty or absent", async () => {
    open("?kb=core-kb&panel=kbmap");
    stub({ ...map, contains: [] });
    render(<App />);
    const tree = await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    expect(within(tree).getByRole("button", { name: /^kb-a/ })).toBeInTheDocument();
    expect(within(tree).getByRole("button", { name: /^kb-a/ })).not.toHaveTextContent("needs");
    expect(within(tree).getByRole("button", { name: /^core-kb/ })).not.toHaveTextContent("also contains");
  });
});

// AC-atlas-kb-map-10
describe("the KB map entry and its URL", () => {
  it("round-trips panel=kbmap and keeps kb", () => {
    const view = { ...readViewState("?kb=kb-a&panel=kbmap") };
    expect(view.panel).toBe("kbmap");
    expect(view.kb).toBe("kb-a");
    expect(viewStateToSearch(view)).toBe("?kb=kb-a&panel=kbmap");
  });

  it("is a button with two KBs, absent with one, and hidden by a 404 from an older server", async () => {
    open("?kb=core-kb");
    stub(map);
    const user = userEvent.setup();
    const first = render(<App />);
    const entry = await screen.findByRole("button", { name: "KB map" });
    await user.click(entry);
    expect(window.location.search).toContain("panel=kbmap");
    first.unmount();

    open("?kb=kb-a");
    stubApi();
    const single = render(<App />);
    await screen.findByRole("button", { name: /Search concepts/ });
    expect(screen.queryByRole("button", { name: "KB map" })).toBeNull();
    single.unmount();

    open("?kb=core-kb");
    stub(null); // /kb-map answers 404 by default
    render(<App />);
    await screen.findByRole("button", { name: /Search concepts/ });
    await waitFor(() => expect(screen.queryByRole("button", { name: "KB map" })).toBeNull());
  });
});

describe("a link to the KB map where there is nothing to map", () => {
  it("falls back to the atlas with one KB and on a server without the route", async () => {
    open("?kb=kb-a&panel=kbmap");
    stubApi();
    const single = render(<App />);
    await waitFor(() => expect(window.location.search).not.toContain("panel=kbmap"));
    single.unmount();

    open("?kb=core-kb&panel=kbmap");
    stub(null); // two KBs, /kb-map answers 404
    render(<App />);
    await waitFor(() => expect(window.location.search).not.toContain("panel=kbmap"));
    expect(screen.queryByRole("list", { name: "Hierarchy of core-kb" })).toBeNull();
  });

  it("asks for the map once when the app's probe is fresh", async () => {
    open("?kb=core-kb&panel=kbmap");
    const fetchMock = stubApi();
    const base = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string) => {
      if (url.endsWith("/kbs")) return twoKBs();
      if (url.endsWith("/kb-map")) return json(map);
      return base(url);
    });
    render(<App />);
    await screen.findByRole("list", { name: "Hierarchy of core-kb" });
    expect(fetchMock.mock.calls.filter(([url]) => String(url).endsWith("/kb-map"))).toHaveLength(1);
  });
});

describe("the KB map after a token change", () => {
  afterEach(() => clearToken());

  it("never shows the previous caller's map and asks again", async () => {
    open("?kb=core-kb");
    const fetchMock = stubApi();
    const base = fetchMock.getMockImplementation()!;
    const mapOf = (names: string[]): KBMapData => ({
      nodes: names.map((name, layer) => ({ name, ready: true, layer })),
      relations: [],
      links: [],
      truncated: false,
    });
    let revoked = false;
    // Alice's /kb-map answer is held back: it lands after bob has signed in.
    let releaseAlice: () => void = () => {};
    const aliceGate = new Promise<void>((resolve) => (releaseAlice = resolve));
    const as = (init: unknown) => ((init as { headers?: Record<string, string> } | undefined)?.headers?.Authorization ?? "");
    fetchMock.mockImplementation(async (url: string, init?: unknown) => {
      const who = as(init);
      const unauthorized = () => json({ error: { code: "unauthorized", message: "no" } }, 401);
      if (url.endsWith("/kbs")) return who ? twoKBs() : unauthorized();
      if (url.endsWith("/kb-map") && who.includes("alice")) {
        await aliceGate;
        return json(mapOf(["core-kb", "alice-only"]));
      }
      if (url.endsWith("/kb-map")) return json(mapOf(["core-kb", "kb-a"]));
      if (revoked && url.includes("/kbs/kb-a/graph")) return unauthorized();
      return base(url);
    });
    const user = userEvent.setup();
    render(<App />);
    const signIn = async (who: string) => {
      await user.type(await screen.findByLabelText(/bearer token/i), who);
      await user.click(screen.getByRole("button", { name: /open the atlas/i }));
    };
    const mapCalls = (who: string) =>
      fetchMock.mock.calls.filter((call) => String(call[0]).endsWith("/kb-map") && as((call as unknown[])[1]).includes(who)).length;

    await signIn("alice");
    await waitFor(() => expect(mapCalls("alice")).toBe(1));

    // Alice's token is revoked while she reads another KB: the prompt returns.
    revoked = true;
    window.history.pushState(null, "", "/ui/?kb=kb-a");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await screen.findByLabelText(/bearer token/i);
    revoked = false;
    await signIn("bob");

    // Alice's in-flight answer lands now, for a caller who has gone.
    releaseAlice();
    await new Promise((resolve) => setTimeout(resolve, 20));
    await user.click(await screen.findByRole("button", { name: "KB map" }));
    await within(await screen.findByRole("region", { name: /^Standalone/ })).findByRole("button", { name: /^kb-a/ });
    expect(screen.queryByText("alice-only")).toBeNull();
    expect(mapCalls("bob")).toBeGreaterThanOrEqual(1);
  });
});

describe("the cached views after a token change", () => {
  afterEach(() => clearToken());

  it("never show the previous caller's overview for the next", async () => {
    open("?kb=core-kb");
    const fetchMock = stubApi();
    const base = fetchMock.getMockImplementation()!;
    let revoked = false;
    const as = (init: unknown) => ((init as { headers?: Record<string, string> } | undefined)?.headers?.Authorization ?? "");
    const hang = () => new Promise<Response>(() => {});
    fetchMock.mockImplementation(async (url: string, init?: unknown) => {
      const who = as(init);
      if (url.endsWith("/kbs")) return who ? twoKBs() : json({ error: { code: "unauthorized", message: "no" } }, 401);
      if (url.includes("/kbs/core-kb/graph") && url.includes("scope=") && revoked && who.includes("alice")) {
        return json({ error: { code: "unauthorized", message: "no" } }, 401);
      }
      if (url.includes("/kbs/core-kb/overview")) {
        if (who.includes("bob")) return hang();
        return json({
          ...overview,
          collections: [{ name: "infra", title: "Alice Private", kind: "map", concepts: 2, expanded_concepts: 0 }],
        });
      }
      if (who.includes("bob") && url.includes("/kbs/core-kb/graph")) return hang();
      return base(url);
    });
    const user = userEvent.setup();
    render(<App />);
    await user.type(await screen.findByLabelText(/bearer token/i), "alice");
    await user.click(screen.getByRole("button", { name: /open the atlas/i }));
    expect((await screen.findAllByText("Alice Private")).length).toBeGreaterThan(0);

    revoked = true;
    window.history.pushState(null, "", "/ui/?kb=core-kb&scope=infra");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await screen.findByLabelText(/bearer token/i);
    revoked = false;
    await user.type(screen.getByLabelText(/bearer token/i), "bob");
    await user.click(screen.getByRole("button", { name: /open the atlas/i }));
    await screen.findByRole("button", { name: /Search concepts/ });
    // Back to the view alice had open: the cached branch must be empty for bob.
    window.history.pushState(null, "", "/ui/?kb=core-kb");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByText("Alice Private")).toBeNull();
  });
});

// AC-atlas-kb-map-11
describe("external stub click", () => {
  it("a resolved stub opens the target page of its KB, an unresolved edge is not drawn at all", async () => {
    open("?kb=core-kb");
    const fetchMock = stubApi();
    const base = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (url: string) => {
      if (url.endsWith("/kbs")) return twoKBs();
      if (url.includes("/kbs/core-kb/graph/external")) {
        return json({
          edges: [
            { from: "infra/a", direction: "out", kb: "kb-a", id: "ops/runbook", state: "resolved" },
            { from: "infra/a", direction: "out", kb: "kb-a", id: "ops/gone", state: "missing" },
          ],
          limit: 2000,
          truncated: false,
        });
      }
      return base(url);
    });
    render(<App />);
    await waitFor(() => expect(sceneStub.calls.data.some((c) => c.positions.has("kb:kb-a/ops/runbook"))).toBe(true));
    expect(sceneStub.calls.data.some((c) => c.positions.has("kb:kb-a/ops/gone"))).toBe(false);

    act(() => sceneStub.callbacks!.onSelect("kb:kb-a/ops/runbook"));
    expect(window.location.search).toContain("kb=kb-a");
    expect(window.location.search).toContain("concept=ops%2Frunbook");
    expect(window.location.search).not.toContain("panel=");
  });
});

import { act, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import type { KBStatus } from "../api/types";
import { json, openPanels, stubApi } from "./fixtures";

// A controllable live tick: bump() is a new revision of the open KB.
const live = vi.hoisted(() => ({ bump: () => {} }));
vi.mock("../lib/live", async () => {
  const React = await import("react");
  return {
    useLiveRevision: () => {
      const [tick, setTick] = React.useState(0);
      live.bump = () => setTick((t) => t + 1);
      return tick;
    },
  };
});

const status: KBStatus = {
  has_remote: true,
  remote_url: "https://example.com/team/kb-a.git",
  push_state: "clean",
  unpushed_commits: 0,
  behind_commits: 0,
  last_push_at: null,
  last_sync_in_at: null,
  branch: "main",
  branch_source: "custom-source",
};

const urls = (m: ReturnType<typeof stubApi>) => m.mock.calls.map((c) => String(c[0]));
const wholeLint = (m: ReturnType<typeof stubApi>) => urls(m).filter((u) => u.includes("/lint") && !u.includes("concept="));
const conceptLint = (m: ReturnType<typeof stubApi>) => urls(m).filter((u) => u.includes("/lint") && u.includes("concept="));
const statusCalls = (m: ReturnType<typeof stubApi>) => urls(m).filter((u) => u.includes("/status"));

describe("a live tick refetches only what the open view shows (#2621)", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    openPanels();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("does not read the whole lint report off Health, and asks the open concept's findings alone", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&concept=infra%2Fa");
    const m = stubApi();
    render(<App />);
    await screen.findByTestId("graph-view");
    await waitFor(() => expect(conceptLint(m).length).toBe(1));
    expect(conceptLint(m)[0]).toContain("concept=infra%2Fa");
    act(() => live.bump());
    await waitFor(() => expect(conceptLint(m).length).toBe(2));
    expect(wholeLint(m)).toEqual([]);
  });

  it("reads the whole report on Health, again on a tick", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=health");
    const m = stubApi();
    render(<App />);
    await screen.findByRole("region", { name: "Health" });
    await waitFor(() => expect(wholeLint(m).length).toBe(1));
    act(() => live.bump());
    await waitFor(() => expect(wholeLint(m).length).toBe(2));
  });

  it("reads /status once per tick for the badge and the Work board together", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=work");
    const m = stubApi({ "/status": () => json(status), "/work": () => json({ entries: [], total: 0 }) });
    render(<App />);
    await screen.findByRole("region", { name: /work/i });
    await waitFor(() => expect(statusCalls(m).length).toBeGreaterThan(0));
    const before = statusCalls(m).length;
    act(() => live.bump());
    await waitFor(() => expect(statusCalls(m).length).toBeGreaterThan(before));
    // Let anything else a tick started settle, then count.
    await new Promise((r) => setTimeout(r, 50));
    expect(statusCalls(m).length - before).toBe(1);
  });
});

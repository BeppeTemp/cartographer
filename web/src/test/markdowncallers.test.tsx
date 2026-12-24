import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { json, reviewSkill, stubApi } from "./fixtures";

// AC-atlas-shows-source-4
describe("a wiki-link outside a concept body says which KB", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
  });
  afterEach(() => vi.unstubAllGlobals());

  const address = "?kb=kb-a&concept=infra%2Fdns";

  it("in a SKILL.md opens the page in the same KB, and a file is no link", { timeout: 10_000 }, async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=artifacts&artifact=skill%2Freview");
    const skill = {
      ...reviewSkill,
      files: [{ ...reviewSkill.files[0]!, content: "See [[infra/dns]] and [the script](scripts/run.sh).\n" }],
    };
    stubApi({ "/artifact?": () => json(skill) });
    render(<App />);
    const link = await screen.findByText("infra/dns", { selector: "a" }, { timeout: 4000 });
    expect(link).toHaveAttribute("href", address);
    expect(screen.getByText("scripts/run.sh").closest("a")).toBeNull();
    await userEvent.click(link);
    await waitFor(() => expect(window.location.search).toBe(address));
  });

  it("in a dashboard's note has the same address", { timeout: 10_000 }, async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=work&dashboard=week");
    const board = { name: "week", hash: "h", widgets: [{ id: "n", type: "note", total: 0, text: "See [[infra/dns]]." }] };
    stubApi({
      "/dashboards/": () => json(board),
      "/dashboards": () => json({ dashboards: [{ name: "week" }] }),
      "/work": () => json({ entries: [], total: 0 }),
    });
    render(<App />);
    const link = await screen.findByText("infra/dns", { selector: "a" }, { timeout: 4000 });
    expect(link).toHaveAttribute("href", address);
    await userEvent.click(link);
    await waitFor(() => expect(window.location.search).toBe(address));
  });
});

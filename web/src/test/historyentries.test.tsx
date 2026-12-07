import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { openPanels, stubApi } from "./fixtures";

// The history entries and the tab title follow the view (#2623).
describe("history entries and the page title", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    openPanels();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("adds one entry per click under StrictMode, none for the current item, and titles the tab", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a");
    stubApi();
    const user = userEvent.setup();
    render(
      <StrictMode>
        <App />
      </StrictMode>,
    );
    const rail = await screen.findByRole("navigation", { name: "Atlas navigation" });
    const start = window.history.length;
    const health = within(rail).getByRole("button", { name: /Health/ });
    await user.click(health);
    await waitFor(() => expect(window.location.search).toContain("panel=health"));
    expect(window.history.length).toBe(start + 1);
    expect(document.title).toBe("kb-a · Health");
    await user.click(within(rail).getByRole("button", { name: /Health/ }));
    expect(window.history.length).toBe(start + 1);
  });

  it("drops the concept when the rail leaves the atlas", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&concept=infra%2Fa");
    stubApi();
    const user = userEvent.setup();
    render(<App />);
    const rail = await screen.findByRole("navigation", { name: "Atlas navigation" });
    await user.click(within(rail).getByRole("button", { name: /Health/ }));
    await waitFor(() => expect(window.location.search).toContain("panel=health"));
    expect(window.location.search).not.toContain("concept=");
  });
});

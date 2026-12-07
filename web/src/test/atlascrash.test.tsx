import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { stubApi } from "./fixtures";

// The atlas panel itself throws: "Close panel" cannot change panel= (there is
// none), so the boundary must clear by its own counter.
const crash = vi.hoisted(() => ({ on: true }));
vi.mock("../components/GraphView", () => ({
  GraphView: () => {
    if (crash.on) throw new Error("graph exploded");
    return <p>graph is back</p>;
  },
}));

beforeEach(() => {
  crash.on = true;
  window.history.replaceState(null, "", "/ui/?kb=kb-a");
  localStorage.clear();
  sessionStorage.clear();
});
afterEach(() => vi.restoreAllMocks());

describe("the atlas panel throwing", () => {
  it("Close panel clears the boundary although the panel did not change", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    stubApi();
    const user = userEvent.setup();
    render(<App />);
    await screen.findByText("This panel could not be displayed");
    expect(screen.getByRole("banner")).toBeInTheDocument();
    crash.on = false;
    await user.click(screen.getByRole("button", { name: "Close panel" }));
    await waitFor(() => expect(screen.getByText("graph is back")).toBeInTheDocument());
    expect(new URLSearchParams(window.location.search).has("panel")).toBe(false);
  });
});

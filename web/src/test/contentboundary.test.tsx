import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ContentBoundary, PanelBoundary } from "../components/ErrorBoundary";

function Boom(): never {
  throw new Error("bad content");
}

describe("ContentBoundary", () => {
  it("a throwing child leaves its siblings mounted and clears when the key changes", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const { rerender } = render(
      <div>
        <p>shell</p>
        <ContentBoundary resetKey="a">
          <Boom />
        </ContentBoundary>
      </div>,
    );
    expect(screen.getByText("shell")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("could not be displayed");
    rerender(
      <div>
        <p>shell</p>
        <ContentBoundary resetKey="b">
          <p>fine</p>
        </ContentBoundary>
      </div>,
    );
    expect(screen.getByText("fine")).toBeTruthy();
  });
});

describe("PanelBoundary", () => {
  it("a throwing panel leaves the shell up and closes through its action", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const onClose = vi.fn();
    render(
      <div>
        <p>shell</p>
        <PanelBoundary resetKey="kb|settings" onClose={onClose}>
          <Boom />
        </PanelBoundary>
      </div>,
    );
    expect(screen.getByText("shell")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("bad content");
    screen.getByRole("button", { name: "Close panel" }).click();
    expect(onClose).toHaveBeenCalled();
  });
});

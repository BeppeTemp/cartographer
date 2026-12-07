import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PageHeader } from "../components/Page";

afterEach(() => vi.restoreAllMocks());

describe("PageHeader", () => {
  it("renders its help without nesting block elements in a paragraph", () => {
    const err = vi.spyOn(console, "error").mockImplementation(() => {});
    const { container } = render(<PageHeader eyebrow="Work" title="Open work" help={<p>What this page shows.</p>} />);
    expect(screen.getByText("What this page shows.")).toBeTruthy();
    expect(container.querySelector("p .page__help")).toBeNull();
    const nesting = err.mock.calls.filter((c) => String(c[0]).includes("cannot be a descendant"));
    expect(nesting).toEqual([]);
  });
});

import { render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

vi.mock("../api/client", () => ({
  fetchPluginPage: vi.fn().mockResolvedValue({ plugin: "acme", url: "/ui/plugin-pages/cap/index.html", expires_at: "" }),
}));

import { PluginPage } from "../components/PluginPage";

describe("PluginPage", () => {
  it("frames the page sandboxed: scripts only, never the Atlas's origin", async () => {
    render(<PluginPage page={{ plugin: "acme", title: "Acme" }} kb="kb-a" />);
    const frame = await waitFor(() => screen.getByTitle("Acme"));
    expect(frame.tagName).toBe("IFRAME");
    expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
    expect(frame.getAttribute("src")).toBe("/ui/plugin-pages/cap/index.html");
    expect(frame.getAttribute("referrerpolicy")).toBe("no-referrer");
  });

  it("asks for a KB before it frames anything", () => {
    render(<PluginPage page={{ plugin: "acme", title: "Acme" }} kb={null} />);
    expect(screen.getByText("Pick a Knowledge Base")).toBeTruthy();
    expect(document.querySelector("iframe")).toBeNull();
  });
});

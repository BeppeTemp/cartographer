import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Extensions } from "../api/types";
import { PluginsPanel } from "../components/Plugins";
import { releaseURL } from "../lib/pluginsource";
import { exactTime } from "../lib/time";

// AC-newer-plugin-in-atlas-3
describe("releaseURL", () => {
  it.each<[string, string | undefined, string | undefined]>([
    ["https://github.com/o/r.git", "v1.1.0", "https://github.com/o/r/releases/tag/v1.1.0"],
    ["https://github.com/o/r/", undefined, "https://github.com/o/r"],
    ["https://gitlab.com/g/s/r.git", "v1.1.0", "https://gitlab.com/g/s/r/-/releases/v1.1.0"],
    ["https://codeberg.org/o/r", "1.1.0", "https://codeberg.org/o/r/releases/tag/1.1.0"],
    ["git@github.com:o/r.git", "v1.1.0", "https://github.com/o/r/releases/tag/v1.1.0"],
    ["ssh://git@gitlab.com/o/r.git", undefined, "https://gitlab.com/o/r"],
    ["https://git.example.com:8443/t/r.git", "v1.1.0", "https://git.example.com:8443/t/r"],
    ["https://github.com/o/r", "v1.0.0/../../x", "https://github.com/o/r/releases/tag/v1.0.0%2F..%2F..%2Fx"],
    ["https://github.com/o/r", "..", undefined],
    ["http://github.com/o/r", "v1.1.0", undefined],
    ["javascript:alert(1)", "v1.1.0", undefined],
    ["https://user@github.com/o/r", "v1.1.0", undefined],
    ["https://github.com/../x", "v1.1.0", undefined],
    ["https://github.com/o/%2e%2e/x", undefined, undefined],
    ["https://github.com/o/r?a=1", undefined, undefined],
    ["https://github.com/o/r#a", undefined, undefined],
    ["https://github.com/o/r x", undefined, undefined],
    ["https://github.com/o/r\n", undefined, undefined],
    ["https://github.com\\@evil.example.com/o/r", undefined, undefined],
    ["git@git.example.com:t/r.git", "v1.1.0", undefined],
    ["ssh://git@github.com:2222/o/r", undefined, undefined],
    ["/home/user/plugins/r", undefined, undefined],
  ])("%s %s", (source, version, want) => expect(releaseURL(source, version)).toBe(want));
});

// AC-plugin-commit-link-1
describe("releaseURL with a newer commit", () => {
  const sha = "0123456789abcdef0123456789abcdef01234567";
  it.each<[string, string]>([
    ["https://github.com/o/r.git", `https://github.com/o/r/commit/${sha}`],
    ["git@github.com:o/r.git", `https://github.com/o/r/commit/${sha}`],
    ["https://gitlab.com/g/s/r.git", `https://gitlab.com/g/s/r/-/commit/${sha}`],
    ["ssh://git@gitlab.com/g/s/r.git", `https://gitlab.com/g/s/r/-/commit/${sha}`],
    ["https://codeberg.org/o/r", `https://codeberg.org/o/r/commit/${sha}`],
    ["ssh://git@codeberg.org/o/r.git", `https://codeberg.org/o/r/commit/${sha}`],
    ["https://git.example.com/t/r.git", "https://git.example.com/t/r"],
  ])("%s", (source, want) => expect(releaseURL(source, undefined, sha)).toBe(want));

  it.each([sha.slice(1), sha.toUpperCase(), `${sha.slice(0, 20)}/${sha.slice(21)}`, `${sha}0`])(
    "keeps %s out of the address",
    (commit) => expect(releaseURL("https://github.com/o/r", undefined, commit)).toBe("https://github.com/o/r"),
  );

  it("prefers the release of a version", () =>
    expect(releaseURL("https://github.com/o/r", "v1.1.0", sha)).toBe("https://github.com/o/r/releases/tag/v1.1.0"));
});

const source = "https://github.com/o/r.git";
const comp = (machine: string, more: object = {}) => ({ component: "compass", machine, state: "active", digest: "c".repeat(12), source, ...more });
const extensions: Extensions = {
  views: [],
  apps: [],
  reported: ["meridian", "compass"],
  plugins: [
    {
      name: "acme",
      version: "1.0.0",
      display_name: "Acme",
      components: [
        { component: "meridian", state: "approved", digest: "d".repeat(12) },
        comp("laptop-a", { newer_version: "v0.5.0", source_checked_at: "2026-01-02T03:04:05Z" }),
        comp("laptop-b", { newer_commit: "abc1234".padEnd(40, "0"), source: "/home/user/r" }),
        comp("laptop-c", { source_checked_at: "2026-01-02T03:04:05Z" }),
        comp("old-client"),
      ],
    },
  ],
};

// AC-newer-plugin-in-atlas-4
describe("a newer version at the source", () => {
  it("is shown per machine in the rows, and the three cases in the sheet", async () => {
    render(<PluginsPanel extensions={extensions} error={null} onRetry={() => {}} operatorOnly={false} />);
    const compass = screen.getByRole("region", { name: "Plugins on Compass" });
    const link = within(compass).getByRole("link", { name: "Open the page of Acme v0.5.0" });
    expect(link).toHaveAttribute("href", "https://github.com/o/r/releases/tag/v0.5.0");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(link.closest("button")).toBeNull();
    // No address for a folder: plain text. Nothing on the rows of the other machines.
    expect(within(compass).getByText(/commit abc1234 available/)).toBeInTheDocument();
    expect(within(compass).getAllByRole("link")).toHaveLength(1);
    expect(within(compass).getAllByText(/available/)).toHaveLength(2);
    expect(within(compass).queryByText(/up to date|unknown/)).toBeNull();

    await userEvent.click(within(compass).getAllByRole("button", { name: /Acme/ })[0]!);
    const on = (machine: string) => within(screen.getByRole("region", { name: `Acme on Compass (${machine})` }));
    expect(on("laptop-a").getByRole("link", { name: "Open the page of Acme v0.5.0" })).toBeInTheDocument();
    expect(on("laptop-a").getByText("cartographer update check")).toBeInTheDocument();
    expect(on("laptop-b").getByText("cartographer plugin update acme")).toBeInTheDocument();
    // The date itself: an age from a machine's clock would read "just now" when it is ahead.
    expect(on("laptop-c").getByText(`up to date, checked ${exactTime("2026-01-02T03:04:05Z")}`)).toBeInTheDocument();
    expect(on("old-client").getByText("unknown")).toBeInTheDocument();
    expect(on("old-client").queryByText(/up to date/)).toBeNull();
    expect(within(screen.getByRole("region", { name: "Acme on Meridian" })).queryByText("At the source")).toBeNull();
  });
});

describe("the plugin panel", () => {
  // AC-plugin-commit-link-2
  it("keeps its content inside the container with the margin", async () => {
    render(<PluginsPanel extensions={extensions} error={null} onRetry={() => {}} operatorOnly={false} />);
    await userEvent.click(screen.getAllByRole("button", { name: /Acme/ })[0]!);
    const dialog = screen.getByRole("dialog", { name: "Plugin Acme" });
    const panel = dialog.querySelector(".plugins__panel")!;
    // Besides the Sheet's own close button, the container is all the sheet holds.
    expect([...dialog.children].filter((child) => !child.matches(".sheet__close"))).toEqual([panel]);
    expect(panel).toContainElement(within(dialog).getByRole("heading", { level: 2, name: "Acme" }));
  });

  it("links a newer commit to its page", () => {
    const newer = "abc1234".padEnd(40, "0");
    const followsBranch: Extensions = { ...extensions, plugins: [{ name: "acme", display_name: "", version: "1.0.0", components: [comp("laptop-a", { newer_commit: newer })] }] };
    render(<PluginsPanel extensions={followsBranch} error={null} onRetry={() => {}} operatorOnly={false} />);
    expect(screen.getByRole("link", { name: "Open the page of acme commit abc1234" })).toHaveAttribute("href", `https://github.com/o/r/commit/${newer}`);
  });
});

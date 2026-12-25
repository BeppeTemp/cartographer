import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { PluginsPanel } from "../components/Plugins";
import { formatValue, humanBytes } from "../components/Settings";
import { json, stubApi } from "./fixtures";

const SETTINGS = {
  version: "v1.2.3",
  latest_version: "v1.3.0",
  update_channel: "homebrew",
  server: [
    {
      key: "git.sync",
      value: false,
      origin: "env",
      description: "When a remote is configured, fetch and pull before and push after each write.",
      default: "true",
      env: "CARTOGRAPHER_GIT_SYNC",
      restart: true,
    },
    { key: "git.autocommit", value: true, origin: "default", description: "Create a git commit.", default: "true" },
    { key: "auth.tokens", value: "(set)", origin: "file", description: "Bearer tokens.", default: "[]", secret: true },
  ],
  kbs: [
    {
      name: "kb-a",
      entries: [{ key: "kbs[].usage_stale_days", value: 30, origin: "file", description: "Days before an unused skill is reported.", default: "42" }],
      yaml: "usage_stale_days: 30 # from the server's kbs[] entry\n\n# --- available settings ---\n",
    },
  ],
  server_yaml: "git:\n  sync: false # from CARTOGRAPHER_GIT_SYNC\n  # --- available settings ---\n  # autocommit: true\n",
};

/** The page opens on the viewer's client: the server's keys are one tab away. */
async function openServer(user: ReturnType<typeof userEvent.setup>) {
  const tabs = await screen.findByRole("tablist", { name: "Settings of" });
  await user.click(within(tabs).getByRole("tab", { name: /^Meridian/ }));
}

describe("the Settings panel", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings");
    localStorage.clear();
    localStorage.setItem("cartographer.panel.rail", "0");
    sessionStorage.clear();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("lists each key with its value, origin, override and restart marker, grouped, and never a secret", async () => {
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    await openServer(user);
    // Every group is open: its keys are read without a click.
    const git = await screen.findByRole("list", { name: "Git settings" });
    expect(screen.getByRole("heading", { name: "Git" })).toBeVisible();
    const sync = within(git).getByText("git.sync").closest("li")!;
    // A boolean reads as a switch.
    expect(within(sync).getByLabelText("Value of git.sync")).toHaveTextContent("off");
    // What it does is on the row; the default, the override and the restart open with it.
    expect(within(sync).getByText(/fetch and pull before/)).toBeVisible();
    expect(within(sync).queryByText("CARTOGRAPHER_GIT_SYNC")).toBeNull();
    await user.click(within(sync).getByText("git.sync"));
    // The table says the default and who set it.
    expect(within(sync).getByText("environment")).toBeVisible();
    expect(within(sync).getByText("CARTOGRAPHER_GIT_SYNC")).toBeVisible();
    expect(within(sync).getByText(/after Meridian restarts/)).toBeVisible();
    const tokens = within(screen.getByRole("list", { name: "Access settings" })).getByText("auth.tokens").closest("li")!;
    expect(within(tokens).getByLabelText("Value of auth.tokens")).toHaveTextContent("(set)");
  });

  it("finds a key by name, description, value or override, opening the groups that hold it", async () => {
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    await openServer(user);
    await screen.findByRole("list", { name: "Git settings" });
    await user.type(screen.getByRole("searchbox", { name: "Search settings" }), "bearer");
    const access = screen.getByRole("list", { name: "Access settings" });
    expect(within(access).getByText("auth.tokens")).toBeVisible();
    expect(screen.queryByRole("list", { name: "Git settings" })).toBeNull();
    await user.clear(screen.getByRole("searchbox", { name: "Search settings" }));
    await user.type(screen.getByRole("searchbox", { name: "Search settings" }), "nothing like it");
    expect(screen.getByText(/No setting matches/)).toBeInTheDocument();
  });

  it("has a tab for the server and one for the selected KB only, each readable or as its YAML file", async () => {
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    // The page opens on the viewer's client; a tab names the component and, under
    // it, what it is (client, server…), with no count.
    expect(within(tabs).getAllByRole("tab").map((t) => t.firstElementChild?.textContent)).toEqual(["Compass", "Meridian", "Knowledge Base", "Surveyor", "Plugins"]);
    expect(within(tabs).getAllByRole("tab").map((t) => t.querySelector(".settings__tab-role")?.textContent).slice(0, 2)).toEqual(["client", "server"]);
    expect(within(tabs).getByRole("tab", { name: /^Compass\b/ })).toHaveAttribute("aria-selected", "true");
    await user.click(within(tabs).getByRole("tab", { name: /Knowledge Base/ }));
    const writes = screen.getByRole("list", { name: "KB kb-a Maintenance settings" });
    expect(within(writes).getByText("usage_stale_days")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "YAML" }));
    const file = screen.getByLabelText("kb-a/settings.yaml");
    expect(file).toHaveTextContent("usage_stale_days: 30 # from the server's kbs[] entry");
    await user.click(within(tabs).getByRole("tab", { name: /^Meridian/ }));
    const server = screen.getByLabelText("config.yaml");
    expect(server).toHaveTextContent("sync: false # from CARTOGRAPHER_GIT_SYNC");
    // Select-all with the pointer over the file selects the file, not the page.
    await user.hover(server);
    await user.keyboard("{Control>}a{/Control}");
    expect(window.getSelection()?.toString()).toBe(server.textContent);
  });

  it("opens Compass for a report with a folder bound to no KB (kbs null) and no entries", async () => {
    stubApi({
      "/settings": () =>
        json({
          ...SETTINGS,
          clients: [
            {
              machine: "laptop",
              version: "v-client",
              server_url: "http://example.com/mcp",
              received_at: "2026-10-16T10:00:00Z",
              yaml: "",
              providers: [
                {
                  name: "claude",
                  scope: "workspace",
                  isolation: "workspace",
                  workspaces: [
                    { path: "$HOME/none", kbs: null },
                    { path: "$HOME/work", kbs: ["kb-a"] },
                  ],
                },
              ],
            },
          ],
        }),
    });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Compass/ }));
    expect(screen.getByRole("heading", { name: "laptop" })).toBeInTheDocument();
    expect(screen.queryByText("The Atlas UI stopped")).toBeNull();
  });

  it("shows the viewer's own client as its sync reported it, or says it has not reported yet", async () => {
    stubApi({
      "/settings": () =>
        json({
          ...SETTINGS,
          clients: [
            {
              machine: "laptop",
              version: "v-client",
              server_url: "http://example.com/mcp",
              received_at: "2026-10-16T10:00:00Z",
              yaml: "server_url: http://example.com/mcp\n",
              providers: [
                {
                  name: "claude",
                  scope: "workspace",
                  isolation: "workspace",
                  workspaces: [{ path: "$HOME/work", kbs: ["kb-a"] }],
                },
              ],
              placeholders: [{ key: "repo:infra", kbs: ["kb-a"], path: "$HOME/src/infra" }],
              entries: [
                { key: "server.url", value: "http://example.com/mcp", origin: "file", description: "MCP endpoint.", default: "x" },
                { key: "placeholders.paths", value: {}, origin: "default", description: "Name to path.", default: "{}" },
                { key: "update_check", value: true, origin: "default", description: "Look up releases.", default: "true" },
                {
                  key: "providers",
                  value: { claude: { kbs: ["kb-a"] }, codex: { scope: "workspace" } },
                  origin: "file",
                  description: "The settings of each provider.",
                  default: "{}",
                },
                {
                  key: "knowledge_bases",
                  value: { "kb-a": { identity: "User <user@example.com>", signing_keys: ["k1"] } },
                  origin: "file",
                  description: "The settings of each KB.",
                  default: "{}",
                },
              ],
            },
          ],
        }),
    });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Compass/ }));
    expect(screen.getByRole("heading", { name: "laptop" })).toBeInTheDocument();
    expect(screen.getByText(/Compass v-client · reported/)).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Compass Connection settings" })).toHaveTextContent("server.url");
    expect(screen.getByRole("list", { name: "Compass Local paths settings" })).toHaveTextContent("placeholders.paths");
    expect(screen.getByRole("list", { name: "Compass Updates & sync settings" })).toHaveTextContent("update_check");
    // A map is a table under its row, its size beside the key.
    expect(screen.getByLabelText("Value of providers")).toHaveTextContent("2 entries");
    expect(screen.getByLabelText("Entries of providers")).toHaveTextContent("codex");
    expect(screen.getByRole("list", { name: "Compass KB options settings" })).toHaveTextContent("knowledge_bases");
    // Below the settings, one section per KB with its own client settings, named by their YAML key.
    const kbA = screen.getByRole("list", { name: "Compass settings of kb-a" });
    expect(within(kbA).getByLabelText("Value of providers.<agent>.kbs")).toHaveTextContent("claude");
    // The identity and the pins of the KB come out of the knowledge_bases group.
    expect(within(kbA).getByLabelText("Value of knowledge_bases.kb-a.identity")).toHaveTextContent("User <user@example.com>");
    expect(within(kbA).getByLabelText("Value of knowledge_bases.kb-a.signing_keys")).toHaveTextContent("1 pinned");
    // A value with keys is a table under its row, one key a line.
    const where = within(kbA).getByLabelText("Entries of providers.<agent>.workspaces");
    expect(where).toHaveTextContent("claude");
    expect(where).toHaveTextContent("$HOME/work");
    const paths = within(kbA).getByLabelText("Entries of paths");
    expect(paths).toHaveTextContent("repo:infra");
    expect(paths).toHaveTextContent("$HOME/src/infra");
    // the KBs are pills, the active one picked
    const picker = screen.getByRole("group", { name: "Knowledge bases on this machine" });
    expect(within(picker).getByRole("button", { name: "kb-a" })).toHaveAttribute("aria-pressed", "true");
    await user.click(screen.getByRole("button", { name: "YAML" }));
    expect(screen.getByLabelText(".cartographer.yaml")).toHaveTextContent("server_url: http://example.com/mcp");
  });

  it("lists a surveyor's reported settings with its replicas, or the template and a note when none reported", async () => {
    const entries = [
      { key: "name", value: "team-a", origin: "file", description: "Perimeter name.", default: '""' },
      { key: "models[].api_key_env", value: "CLOUD_API_KEY", origin: "file", description: "Key variable.", default: '""' },
    ];
    stubApi({
      "/settings": () =>
        json({
          ...SETTINGS,
          surveyors: [
            { perimeter: "team-a", version: "v9", replicas: 2, kbs: ["kb-a"], entries, received_at: "2026-10-16T10:00:00Z" },
          ],
          surveyor_template: { entries },
        }),
    });
    const user = userEvent.setup();
    const first = render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Surveyor\b/ }));
    expect(screen.getByRole("heading", { name: "team-a" })).toBeInTheDocument();
    expect(screen.getByText(/Surveyor v9 · 2 replicas · kb-a · reported/)).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Surveyor General settings" })).toHaveTextContent("team-a");
    expect(screen.getByRole("list", { name: "Surveyor models settings" })).toHaveTextContent("models[].api_key_env");
    expect(screen.getByText(/Surveyor v9 · 2 replicas · kb-a · reported/)).toBeInTheDocument();
    // No raw file reaches the page: the YAML view says so.
    await user.click(screen.getByRole("button", { name: "YAML" }));
    expect(screen.getByText(/there is no YAML to show/)).toBeInTheDocument();
    first.unmount();

    stubApi({
      "/settings": () => json({ ...SETTINGS, surveyors: [], surveyor_template: { entries } }),
    });
    render(<App />);
    const tabs2 = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs2).getByRole("tab", { name: /^Surveyor\b/ }));
    expect(screen.getByText(/No Surveyor has reported/)).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Surveyor General settings" })).toBeInTheDocument();
  });

  it("shows an unset surveyor name as the perimeter's name, under General", async () => {
    const entries = [
      { key: "name", value: "", origin: "default", description: "Perimeter name.", default: '""' },
      { key: "models[].api_key_env", value: "KEY", origin: "file", description: "Key.", default: '""' },
    ];
    stubApi({
      "/settings": () =>
        json({ ...SETTINGS, surveyors: [{ perimeter: "team-a", replicas: 1, kbs: ["kb-a"], entries, received_at: "2026-10-16T10:00:00Z" }] }),
    });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Surveyor\b/ }));
    const general = screen.getByRole("list", { name: "Surveyor General settings" });
    expect(general).toHaveTextContent("team-a");
    expect(general).not.toHaveTextContent("(empty)");
    expect(screen.queryByRole("list", { name: "Surveyor name settings" })).toBeNull();
  });

  it("keeps two surveyors of the same perimeter name apart", async () => {
    const row = (replicas: number, value: string) => ({
      perimeter: "team-a",
      replicas,
      kbs: ["kb-a"],
      entries: [{ key: "name", value, origin: "file", description: "Perimeter name.", default: '""' }],
      received_at: "2026-10-16T10:00:00Z",
    });
    stubApi({ "/settings": () => json({ ...SETTINGS, surveyors: [row(1, "one-a"), row(3, "two-b")] }) });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    const surveyorTabs = within(tabs).getAllByRole("tab", { name: /^Surveyor\ ·\ team\-a\b/ });
    expect(surveyorTabs).toHaveLength(2);
    await user.click(surveyorTabs[1]!);
    expect(screen.getByText(/^Surveyor · 3 replicas · kb-a · reported/)).toBeInTheDocument();
    expect(within(tabs).getAllByRole("tab", { selected: true }).map((t) => t.id)).toHaveLength(1);
    expect(screen.getByRole("list", { name: "Surveyor General settings" })).toHaveTextContent("two-b");
  });

  it("shows what a client can set before any client of the viewer has reported", async () => {
    const template = {
      entries: [{ key: "workspaces", value: {}, origin: "default", description: "Which KBs a provider receives.", default: "{}" }],
      yaml: "# --- available settings: uncomment a key to set it ---\n# workspaces:\n#   claude: []\n",
    };
    stubApi({ "/settings": () => json({ ...SETTINGS, client_template: template }) });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Compass\b/ }));
    // workspaces is set per KB: it reads in each KB's section, under its YAML key.
    expect(screen.queryByRole("list", { name: "Compass Agents settings" })).toBeNull();
    expect(
      within(screen.getByRole("list", { name: "Compass settings of kb-a" })).getByLabelText("Value of providers.<agent>.workspaces"),
    ).toHaveTextContent("everywhere");
    await user.click(screen.getByRole("button", { name: "YAML" }));
    expect(screen.getByLabelText(".cartographer.yaml")).toHaveTextContent("# workspaces:");
  });

  it("reaches the panel from the rail", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a");
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Settings" }));
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    expect(within(tabs).getByRole("tab", { name: /^Compass\b/ })).toHaveAttribute("aria-selected", "true");
    expect(window.location.search).toContain("panel=settings");
  });

  it("says so when the settings cannot be read", async () => {
    stubApi({ "/settings": () => json({ error: { code: "internal", message: "internal error" } }, 500) });
    render(<App />);
    expect(await screen.findByRole("button", { name: /retry|try again/i })).toBeInTheDocument();
  });

  it("says a byte count in the unit it fills", () => {
    expect(humanBytes(67108864)).toBe("64 MiB");
    expect(humanBytes(1536)).toBe("1.5 KiB");
    expect(humanBytes(12)).toBe("12 B");
  });

  it("formats lists and empty values", () => {
    expect(formatValue([])).toBe("(none)");
    expect(formatValue(["a", "b"])).toBe("a, b");
    expect(formatValue("")).toBe("(empty)");
    expect(formatValue(false)).toBe("false");
  });
});

describe("the Plugins tab", () => {
  afterEach(() => vi.unstubAllGlobals());
  beforeEach(() => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings");
    localStorage.clear();
    sessionStorage.clear();
  });
  const comp = (component: string, state: string, digest = "") => ({ component, state, digest });
  const open = async (user: ReturnType<typeof userEvent.setup>) => {
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Plugins\b/ }));
  };

  it("says so when no plugin is installed", async () => {
    stubApi({ "/settings": () => json(SETTINGS), "/whoami": () => json({ id: "op", admin: true, permissions: [] }) });
    await open(userEvent.setup());
    expect(await screen.findByText("No plugin installed.")).toBeInTheDocument();
    expect(screen.getAllByText("Not reported.")).toHaveLength(2);
    expect(screen.getByRole("heading", { name: "Plugins" })).toBeInTheDocument();
  });

  it("groups plugins by component, shows what each brings and opens the detail on click, with no approve button", async () => {
    const full = "a".repeat(12) + "b".repeat(52);
    stubApi({
      "/settings": () => json(SETTINGS),
      "/extensions": () =>
        json({
          views: [{ plugin: "acme", name: "board", title: "Board", description: "", icon: "", scope: "global", source: { route: "/api/v1/kbs/{kb}/x" }, renderer: "table", columns: [], limit: 10 }],
          apps: [{ plugin: "acme", name: "dash", title: "Dash", description: "", icon: "", url: "https://dash.example.com/" }],
          reported: ["meridian", "compass"],
          plugins: [
            {
              name: "acme", version: "1.2.0", display_name: "Acme", description: "Team forks",
              components: [
                { ...comp("meridian", "approved", full), contributions: { views: 1, apps: 1 }, permissions: ["net"] },
                { ...comp("compass", "changed", full), machine: "laptop-a", installed: full, approved: "d".repeat(64), source: "https://example.com/acme.git", newer_version: "v9.9.0", contributions: { agents: 2, skills: 3 } },
              ],
            },
            { name: "solo", version: "0.1.0", display_name: "Solo", components: [{ ...comp("compass", "pending approval", full), machine: "laptop-b" }] },
          ],
        }),
    });
    const user = userEvent.setup();
    await open(user);
    const meridian = screen.getByRole("region", { name: "Plugins on Meridian" });
    const acmeMeridian = within(meridian).getByRole("listitem", { name: "Acme on Meridian" });
    expect(acmeMeridian).toHaveTextContent("approved");
    expect(acmeMeridian).toHaveTextContent("Team forks");
    expect(acmeMeridian).toHaveTextContent("1 app · 1 view");
    expect(within(acmeMeridian).getByText("aaaaaaaaaaaa")).toHaveAttribute("title", full);
    const compass = screen.getByRole("region", { name: "Plugins on Compass" });
    expect(within(compass).getByText("laptop-a")).toBeInTheDocument();
    expect(within(compass).getByText("laptop-b")).toBeInTheDocument();
    expect(within(compass).getByRole("listitem", { name: "Acme on Compass" })).toHaveTextContent("2 agents · 3 skills");
    expect(within(compass).getByRole("listitem", { name: "Acme on Compass" })).toHaveTextContent("installed tree differs from the approved one");
    expect(within(compass).getByRole("link", { name: "→ v9.9.0 available" })).toHaveAttribute("target", "_blank");
    expect(within(meridian).queryByRole("link")).toBeNull();
    expect(within(compass).queryByText(/not on /)).toBeNull();
    expect(within(screen.getByRole("region", { name: "Plugins on Surveyor" })).getByText("Not reported.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /approve/i })).toBeNull();
    await user.click(within(meridian).getByRole("button", { name: /Acme 1\.2\.0/ }));
    const sheet = screen.getByRole("dialog", { name: "Plugin Acme" });
    expect(within(sheet).getByText("https://dash.example.com/")).toBeInTheDocument();
    // The URLs a plugin declares stay text; the one link is the newer version's, rebuilt from the source.
    const link = within(sheet).getByRole("link");
    expect(link).toHaveTextContent("→ v9.9.0 available");
    expect(link).toHaveAttribute("href", "https://example.com/acme");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(within(sheet).getByText("/api/v1/kbs/{kb}/x")).toBeInTheDocument();
    expect(within(sheet).getByText("d".repeat(64))).toBeInTheDocument();
    expect(within(sheet).getByText("https://example.com/acme.git")).toBeInTheDocument();
    expect(within(sheet).getByText("net")).toBeInTheDocument();
  });

  it("keeps the sheet on the current plugin of the list, and closes it when the plugin leaves", async () => {
    const plugin = (version: string) => ({
      name: "acme", version, display_name: "Acme", description: "Team forks",
      components: [{ component: "meridian", state: "approved", version, digest: "a".repeat(64) }],
    });
    const ext = (version: string | null) =>
      ({ views: [], apps: [], reported: ["meridian"], plugins: version ? [plugin(version)] : [] }) as never;
    const view = (version: string | null) => <PluginsPanel extensions={ext(version)} error={null} onRetry={() => {}} operatorOnly={false} />;
    const user = userEvent.setup();
    const { rerender } = render(view("1.0.0"));
    await user.click(screen.getByRole("button", { name: /Acme 1\.0\.0/ }));
    expect(within(screen.getByRole("dialog", { name: "Plugin Acme" })).getAllByText(/1\.0\.0/).length).toBeGreaterThan(0);
    rerender(view("1.1.0"));
    const current = within(screen.getByRole("dialog", { name: "Plugin Acme" }));
    expect(current.getAllByText(/1\.1\.0/).length).toBeGreaterThan(0);
    expect(current.queryByText(/1\.0\.0/)).toBeNull();
    rerender(view(null));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("names the machine of a lone Compass and says the others reported nothing", async () => {
    stubApi({
      "/settings": () => json(SETTINGS),
      "/extensions": () =>
        json({
          views: [],
          apps: [],
          reported: ["meridian", "compass"],
          plugins: [{ name: "acme", version: "1.0.0", display_name: "Acme", components: [{ component: "compass", machine: "laptop-a", state: "active", digest: "c".repeat(12) }] }],
        }),
    });
    await open(userEvent.setup());
    const compass = await screen.findByRole("region", { name: "Plugins on Compass" });
    const cell = within(compass).getByRole("listitem", { name: "Acme on Compass" });
    expect(cell).toHaveTextContent("laptop-a");
    expect(cell).toHaveTextContent("active");
    expect(cell).toHaveTextContent("newer version: unknown");
    expect(cell).not.toHaveTextContent("up to date");
    expect(within(screen.getByRole("region", { name: "Plugins on Meridian" })).getByText("No plugin installed.")).toBeInTheDocument();
  });

  it("says up to date only when the client's check of the source answered with nothing newer", () => {
    const view = (more: object) => {
      const component = { component: "compass", state: "active", digest: "", ...more };
      const extensions = { views: [], apps: [], reported: ["compass"], plugins: [{ name: "acme", version: "1.0.0", components: [component] }] } as never;
      return <PluginsPanel extensions={extensions} error={null} onRetry={() => {}} operatorOnly={false} />;
    };
    const { rerender } = render(view({ newer_checked: true }));
    expect(screen.getByText("up to date")).toBeInTheDocument();
    rerender(view({ newer_checked: true, newer_version: "not a version" }));
    expect(screen.getByText("newer version: unknown")).toBeInTheDocument();
  });

  it("says Compass reported when it did and holds no plugin", async () => {
    stubApi({
      "/settings": () => json(SETTINGS),
      "/whoami": () => json({ id: "op", admin: true, permissions: [] }),
      "/extensions": () => json({ views: [], apps: [], plugins: [], reported: ["meridian", "compass"] }),
    });
    await open(userEvent.setup());
    const compass = await screen.findByRole("region", { name: "Plugins on Compass" });
    expect(within(compass).getByText("No plugin installed.")).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Plugins on Surveyor" })).getByText("Not reported.")).toBeInTheDocument();
  });

  it("tells a narrowed token that the list is the operator's, not that nothing is installed", async () => {
    stubApi({
      "/settings": () => json(SETTINGS),
      "/whoami": () => json({ id: "agent-a", admin: false, permissions: [{ kb: "kb-a", write: false }] }),
    });
    await open(userEvent.setup());
    expect(await screen.findByText("Visible to the operator only.")).toBeInTheDocument();
  });
});

describe("the Plugins tab when a read fails", () => {
  afterEach(() => vi.unstubAllGlobals());
  beforeEach(() => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings");
    localStorage.clear();
    sessionStorage.clear();
  });

  it("shows an error with a retry, never 'no plugin installed', and recovers", async () => {
    let fail = true;
    stubApi({
      "/settings": () => json(SETTINGS),
      "/extensions": () =>
        fail
          ? json({ error: { code: "internal", message: "boom" } }, 500)
          : json({ views: [], apps: [], plugins: [{ name: "acme", version: "1.0.0", display_name: "Acme", components: [] }] }),
    });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Plugins\b/ }));
    const retry = await screen.findByRole("button", { name: /try again/i });
    expect(screen.queryByText("No plugin installed.")).toBeNull();
    fail = false;
    await user.click(retry);
    expect(await screen.findByRole("region", { name: "Plugins on Meridian" })).toBeInTheDocument();
  });

  it("words an empty list neutrally when the caller's identity is unknown", async () => {
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await user.click(within(tabs).getByRole("tab", { name: /^Plugins\b/ }));
    expect(await screen.findByText("Visible to the operator only.")).toBeInTheDocument();
  });
});

describe("the Surveyor tab is always present", () => {
  afterEach(() => vi.unstubAllGlobals());
  beforeEach(() => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings");
    localStorage.clear();
    sessionStorage.clear();
  });

  it("stands with no surveyors and no template from an older server", async () => {
    stubApi({ "/settings": () => json(SETTINGS) });
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    await userEvent.setup().click(within(tabs).getByRole("tab", { name: /^Surveyor\b/ }));
    expect(screen.getByText(/No Surveyor has reported/)).toBeInTheDocument();
  });
});

describe("the Settings tabs", () => {
  it("keep the tab in the URL, and move with the arrow keys as a roving tablist", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings");
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    const all = within(tabs).getAllByRole("tab");
    expect(all.filter((t) => t.tabIndex === 0)).toHaveLength(1);
    expect(all[0]).toHaveAttribute("aria-controls", "settings-tabpanel");
    expect(document.getElementById("settings-tabpanel")).toHaveAttribute("role", "tabpanel");

    all[0]!.focus();
    await user.keyboard("{ArrowRight}");
    expect(new URLSearchParams(window.location.search).get("stab")).toBe("server");
    expect(within(tabs).getByRole("tab", { selected: true })).toHaveTextContent("Meridian");
    expect(document.activeElement).toBe(within(tabs).getByRole("tab", { selected: true }));
    await user.keyboard("{End}");
    expect(new URLSearchParams(window.location.search).get("stab")).toBe("plugins");
    await user.keyboard("{Home}");
    expect(within(tabs).getByRole("tab", { selected: true })).toHaveTextContent("Compass");
  });

  it("walks with the arrow keys without adding history entries, a click adds one", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings");
    stubApi({ "/settings": () => json(SETTINGS) });
    const user = userEvent.setup();
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    const before = window.history.length;
    within(tabs).getAllByRole("tab")[0]!.focus();
    await user.keyboard("{ArrowRight}{ArrowRight}");
    expect(window.history.length).toBe(before);
    await user.click(within(tabs).getByRole("tab", { name: /^Compass/ }));
    expect(window.history.length).toBe(before + 1);
  });

  it("open on the tab a link names", async () => {
    window.history.replaceState(null, "", "/ui/?kb=kb-a&panel=settings&stab=server");
    stubApi({ "/settings": () => json(SETTINGS) });
    render(<App />);
    const tabs = await screen.findByRole("tablist", { name: "Settings of" });
    expect(within(tabs).getByRole("tab", { selected: true })).toHaveTextContent("Meridian");
  });
});

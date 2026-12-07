import { createContext, useContext, useEffect, useRef, useState, type CSSProperties } from "react";
import { SourceFile } from "./SourceFile";
import { fetchExtensions, fetchPlaceholders, fetchSettings, fetchWhoami } from "../api/client";
import { PluginsPanel } from "./Plugins";
import { age, exactTime } from "../lib/time";
import { SourcesBlock } from "./Surveyors";
import { CompassStatus, MeridianStatus, SurveyorStatus } from "./Components";
import type {
  Extensions,
  PlaceholderList,
  SettingEntry,
  SettingOrigin,
  SettingsClient,
  SettingsKB,
  SettingsSurveyor,
  SettingsView,
  Whoami,
  WhoamiRule,
} from "../api/types";
import { Bone, Page, PageHeader, Segmented, SettingsSkeleton, SubtitleBone, TitleBone } from "./Page";
import { ErrorState } from "./States";

/** A value as a person reads it: lists joined, maps as `key: value`, empty said out loud. */
export function formatValue(value: unknown): string {
  if (Array.isArray(value)) return value.length === 0 ? "(none)" : value.map(formatValue).join(", ");
  if (value === "" || value === null || value === undefined) return "(empty)";
  if (typeof value === "object") {
    const entries = Object.entries(value);
    return entries.length === 0 ? "(none)" : entries.map(([k, v]) => `${k}: ${formatValue(v)}`).join(" · ");
  }
  return String(value);
}

/** The items a list or a map shows as chips: a map's entries read `key: value`. */
function items(value: unknown): string[] | null {
  if (Array.isArray(value)) return value.map(formatValue);
  if (value && typeof value === "object") return Object.entries(value).map(([k, v]) => `${k}: ${formatValue(v)}`);
  return null;
}

/** A home directory shown as `~`: the page names this machine's paths, and the
 *  user's own home adds nothing but width. */
export function tildify(text: string): string {
  return text
    .replace(/(^|[\s:→])(?:\/Users|\/home)\/[^/\s]+(?=\/|$|\s)/g, "$1~")
    .replace(/(^|[\s:→])C:\\Users\\[^\\\s]+/gi, "$1~");
}

/** Whether the values on screen are this machine's (a client's report): only
 *  then is a home directory the viewer's own, and shown as `~`. */
const ClientValues = createContext(false);
function useHome(): (text: string) => string {
  return useContext(ClientValues) ? tildify : (text) => text;
}

/** Past this many characters an item, or past this many items a list, no
 *  longer fits beside the description: the row puts its values on their own
 *  full-width lines under it. */
const WIDE_ITEM = 36;
const TALL_LIST = 4;
function isWide(list: readonly string[] | null): boolean {
  return !!list && (list.length > TALL_LIST || list.some((v) => tildify(v).length > WIDE_ITEM));
}

/** A sha256/sha1 digest is unreadable whole: its first 12 hex, the rest in the tooltip. */
function shortDigest(text: string): string {
  return text.replace(/\b([0-9a-f]{12})[0-9a-f]{28,}\b/g, "$1…");
}

/** One item of a list: a `key: value` or `key → value` entry shows its key
 *  muted before the value, so a long path wraps under itself. */
function Item({ text }: { text: string }) {
  const t = shortDigest(useHome()(text));
  const m = /^([^\s:→]+(?::[^\s:→]+)?)(: | → )(.+)$/.exec(t);
  return (
    <span className="settings__item" title={t === text ? undefined : text}>
      {m ? (
        <>
          <span className="settings__item-key">{`${m[1]}${(m[2] ?? "").trimEnd()}`}</span>{" "}
          <span className="settings__item-val">{m[3]}</span>
        </>
      ) : (
        t
      )}
    </span>
  );
}

/** Where a value comes from, in words. */
const ORIGIN_LABEL: Record<SettingOrigin, string> = {
  default: "default",
  file: "config file",
  env: "environment",
  flag: "flag",
  kb: "KB file",
};

interface Group {
  title: string;
  /** One sentence: what the group governs. */
  intro: string;
}

/** The server's keys, grouped by their first path segment. */
const SERVER_GROUPS: Record<string, Group> = {
  general: { title: "General", intro: "Where Meridian listens, what it mounts and whether it looks for updates." },
  auth: { title: "Access", intro: "Who may call Meridian, with which token, and what each role reaches." },
  git: { title: "Git", intro: "How every write becomes a commit, and how commits reach the remotes." },
  audit: { title: "Audit", intro: "The tamper-evident log of every call Meridian answers." },
  sops: { title: "Secrets", intro: "How Meridian decrypts the KBs' sops-encrypted secrets." },
  web: { title: "Atlas", intro: "The web UI this page is part of." },
};

/** A KB's keys, grouped by what they govern. */
const KB_GROUPS: [Group, (key: string) => boolean][] = [
  [
    { title: "Mount", intro: "Where the KB lives, its name, and the remote it follows." },
    (k) => ["path", "name", "remote"].includes(k),
  ],
  [
    { title: "Git", intro: "How this KB's commits are authored and where they land." },
    (k) => /^(ssh_key|known_hosts|author_|committer_|git_|github_)/.test(k),
  ],
  [{ title: "Maintenance", intro: "When an unused skill or agent is reported." }, (k) => /^usage_stale_days/.test(k)],
  [{ title: "Secrets & signing", intro: "How this KB's secrets are decrypted and its artifacts signed." }, () => true],
];

/** The client's keys (.cartographer.yaml), grouped by what they govern. */
/** The client keys that are set per KB: shown in each KB's section, not in the groups. */
// The keys read per KB in the client's Knowledge bases section. `clients` stays
// in Agents as well: besides the KBs it holds each agent's config_dirs.
const PER_KB = ["identities", "workspaces", "signing_keys", "mcp_approvals"];
/** The keys of a file written before the groups; the groups carry the same settings. */
const FLAT_AGENT_KEYS = ["scopes", "clients", "unbound_access"];

const CLIENT_GROUPS: [Group, (key: string) => boolean][] = [
  [
    { title: "Connection", intro: "" },
    (k) => /^server\./.test(k) || ["server_url", "server_name", "auth", "token", "allow_insecure_http"].includes(k),
  ],
  [{ title: "Agents", intro: "" }, (k) => k === "providers" || k === "defaults.unbound_access" || FLAT_AGENT_KEYS.includes(k)],
  [{ title: "KB options", intro: "" }, (k) => k === "knowledge_bases" || k === "kb_options"],
  [
    { title: "Local paths", intro: "" },
    (k) => /^placeholders\./.test(k) || ["search_roots", "paths", "ignored_paths"].includes(k),
  ],
  [{ title: "Updates & sync", intro: "" }, () => true],
];

type Mode = "readable" | "yaml";

/**
 * The Settings page (D743, D818): how this server and the KBs the viewer can
 * see are configured, read-only. One tab for the server and one per KB; each
 * reads two ways. Readable: the keys grouped by what they govern, each with
 * its effective value, where that value comes from, what it does, its default,
 * the values it accepts and how to override it. YAML: the configuration in
 * force as the one file it amounts to, every key documented by the schema
 * (D747), the ones left at their default commented out. A secret is redacted
 * by the server; nothing here changes a setting, agents and operators do.
 */
export function Settings({
  reloadKey,
  live = 0,
  activeKB,
  tab: tabParam = null,
  onTab,
  onRetry,
  onFailure,
}: {
  /** The tab the URL names (`stab=`); absent opens the first. */
  tab?: string | null;
  /** The reader picked a tab: the shell writes it to the URL, so Back and a shared link return to it. */
  onTab?(id: string, replace?: boolean): void;
  /** Changes when the server moves under the page: the settings are read again. */
  reloadKey: string;
  /** Bumps on a live event: the components' status is read again. */
  live?: number;
  /** The KB picked in the top bar: its tab comes first after the server's. */
  activeKB?: string;
  onRetry(): void;
  onFailure(err: unknown): boolean;
}) {
  const [view, setView] = useState<SettingsView | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(true);
  const [localTab, setLocalTab] = useState("client");
  // The URL owns the tab when the shell gives it a handler; else it is local state.
  const tab = onTab ? (tabParam ?? "client") : localTab;
  // A click on a tab is a navigation (Back returns); an arrow key walking along the tablist only replaces the entry.
  const keyMove = useRef(false);
  const setTab = (id: string) => (onTab ? onTab(id, keyMove.current) : setLocalTab(id));
  const [mode, setMode] = useState<Mode>("readable");
  const [query, setQuery] = useState("");

  // Who is looking: a read of the caller's own policy, left out when it fails.
  const [who, setWho] = useState<Whoami | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    fetchWhoami(controller.signal)
      .then(setWho)
      .catch(() => undefined);
    return () => controller.abort();
  }, [reloadKey]);

  // The installed plugins: null until the first answer; a failed read keeps the last good list and says so,
  // with a retry, so an outage never reads as "no plugin installed".
  const [extensions, setExtensions] = useState<Extensions | null>(null);
  const [extError, setExtError] = useState<unknown>(null);
  const [extTry, setExtTry] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    fetchExtensions(controller.signal)
      .then((data) => {
        setExtensions(data);
        setExtError(null);
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setExtError(err);
      });
    return () => controller.abort();
  }, [reloadKey, extTry]);

  useEffect(() => {
    const controller = new AbortController();
    fetchSettings(controller.signal)
      .then((data) => {
        setView(data);
        setError(null);
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted || onFailure(err)) return;
        setError(err);
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
    // onFailure is a fresh closure each render of the shell; the reload key is the trigger.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reloadKey]);

  // The header's controls need no data: they stand from the first frame, so
  // the page does not shift when the settings arrive.
  const headerActions = (
    <>
      {mode === "readable" && (
        <input
          className="page-search"
          type="search"
          aria-label="Search settings"
          placeholder="Search settings"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
        />
      )}
      <Segmented<Mode>
        label="Show as"
        value={mode}
        options={[
          ["readable", "Readable"],
          ["yaml", "YAML"],
        ]}
        onChange={setMode}
      />
    </>
  );

  if (loading && !view)
    return (
      <Page label="Settings" busy className="settings">
        <PageHeader
          eyebrow="Settings"
          title={<TitleBone label="Loading settings" />}
          subtitle={<SubtitleBone />}
          actions={headerActions}
        />
        <div className="settings__bar">
          <div className="inspector__tabs settings__tabs" aria-hidden="true">
            {[44, 40, 92].map((w, i) => (
              <span key={i} className="inspector__tab">
                <Bone line w={w} />
              </span>
            ))}
          </div>
        </div>
        <SettingsSkeleton label="Loading settings" />
      </Page>
    );
  // A failed refetch leaves a loaded page in place, with a note; the full-page error is for no data.
  if (error && !view) return <ErrorState error={error} onRetry={onRetry} />;
  if (!view) return null;

  // The KB picked in the top bar, and only that one: another KB's settings
  // are a pick away.
  const selected = view.kbs.find((k) => k.name === activeKB) ?? view.kbs[0];
  const kb = tab === "kb" ? selected : undefined;
  const clients = view.clients ?? [];
  // The page opens on the viewer's own client: the first machine that reported, else the template.
  const client = tab.startsWith("client")
    ? (clients.find((c) => `client:${c.machine}` === tab) ?? clients[0] ?? null)
    : undefined;
  // A surveyor tab opens on its perimeter; with none reported, on the template.
  const surveyors = view.surveyors ?? [];
  // Tabs are keyed by position: two principals can run the same perimeter name.
  const plugins = tab === "plugins";
  const surveyor = tab.startsWith("surveyor") ? (surveyors[Number(tab.split(":")[1])] ?? surveyors[0] ?? null) : undefined;
  const surveyorId = surveyor ? `surveyor:${surveyors.indexOf(surveyor)}` : "surveyor";
  const current = plugins
    ? "plugins"
    : surveyor !== undefined
      ? surveyorId
      : client !== undefined
        ? client
          ? `client:${client.machine}`
          : "client"
        : kb
          ? "kb"
          : "server";

  return (
    <Page label="Settings" className="settings">
      <PageHeader
        eyebrow="Settings"
        title={
          plugins
            ? "Plugins"
            : surveyor !== undefined
            ? (surveyor?.perimeter ?? "Surveyor")
            : client !== undefined
              ? (client?.machine ?? "Compass")
              : kb
                ? kb.name
                : "Meridian"
        }
        subtitle={
          <>
            {plugins
              ? "What each component has installed. Approval happens on the component."
              : surveyor !== undefined
              ? surveyor
                ? <>{`Surveyor${surveyor.version ? ` ${surveyor.version}` : ""} · ${surveyor.replicas} replica${surveyor.replicas === 1 ? "" : "s"} · ${surveyor.kbs.length > 3 ? `${surveyor.kbs.length} KBs` : surveyor.kbs.join(", ")} · reported `}
                  <Reported at={surveyor.received_at} />
                </>
                : "No Surveyor has reported: every key at its default"
              : client
                ? <>{`Compass ${client.version} · reported `}<Reported at={client.received_at} /></>
                : kb
                  ? "This Knowledge Base's configuration, read-only"
                  : "The configuration Meridian runs with, read-only"}
            {/* Who is looking: not on Plugins or a Surveyor, whose header is about another principal. */}
            {who && !plugins && surveyor === undefined && (
              <>
                {" · "}
                <Who who={who} />
              </>
            )}
          </>
        }
        actions={plugins ? undefined : headerActions}
      />

      {error != null && (
        <p className="page-note" role="status">
          Could not refresh the settings; showing the last loaded.
        </p>
      )}

      <div className="settings__bar">
        <div className="inspector__tabs settings__tabs" role="tablist" aria-label="Settings of" onKeyDown={(e) => {
            keyMove.current = true;
            try {
              onTabsKey(e);
            } finally {
              keyMove.current = false;
            }
          }}>
          {clients.length === 0 ? (
            <Tab id="client" current={current === "client"} onSelect={setTab} role="client">
              Compass
            </Tab>
          ) : (
            clients.map((c) => (
              <Tab
                key={c.machine}
                id={`client:${c.machine}`}
                current={current === `client:${c.machine}`}
                onSelect={setTab}
                role="client"
              >
                {clients.length === 1 ? "Compass" : `Compass · ${c.machine}`}
              </Tab>
            ))
          )}
          <Tab id="server" current={current === "server"} onSelect={setTab} role="server">
            Meridian
          </Tab>
          {selected && (
            <Tab id="kb" current={current === "kb"} onSelect={setTab}>
              Knowledge Base
            </Tab>
          )}
          {(surveyors.length ? surveyors : [null]).map((w, i) => {
            const id = w ? `surveyor:${i}` : "surveyor";
            return (
              <Tab key={id} id={id} current={current === id} onSelect={setTab} role="agent">
                {w && surveyors.length > 1 ? `Surveyor · ${w.perimeter}` : "Surveyor"}
              </Tab>
            );
          })}
          <Tab id="plugins" current={current === "plugins"} onSelect={setTab}>
            Plugins
          </Tab>
        </div>
      </div>

      <div role="tabpanel" id="settings-tabpanel" aria-labelledby={`settings-tab-${current}`}>
        {plugins ? (
          <PluginsPanel extensions={extensions} error={extError} onRetry={() => setExtTry((n) => n + 1)} operatorOnly={!who?.admin} />
        ) : surveyor !== undefined ? (
          <>
            {selected && <SurveyorStatus kb={selected.name} live={live} perimeter={surveyor?.perimeter} />}
            <SurveyorPanel surveyor={surveyor} template={view.surveyor_template} mode={mode} query={query} />
            <SourcesBlock kb={selected?.name ?? null} live={live} />
          </>
        ) : client !== undefined ? (
          <>
          <CompassStatus machines={client ? [client] : clients} />
          <ClientValues.Provider value={true}>
            <ClientPanel
              client={client}
              template={view.client_template}
              kbs={view.kbs.map((k) => k.name)}
              mode={mode}
              query={query}
              activeKB={selected?.name}
            />
          </ClientValues.Provider>
          </>
        ) : kb ? (
          <KBPanel kb={kb} mode={mode} query={query} />
        ) : (
          <>
            {selected && <MeridianStatus kb={selected.name} live={live} />}
            <ServerPanel entries={view.server} yaml={view.server_yaml} mode={mode} query={query} />
          </>
        )}
      </div>
    </Page>
  );
}

/** Arrow keys, Home and End move between the tabs of the tablist and select the one reached (automatic activation). */
function onTabsKey(e: React.KeyboardEvent<HTMLDivElement>) {
  const keys = ["ArrowRight", "ArrowLeft", "Home", "End"];
  if (!keys.includes(e.key)) return;
  const tabs = [...e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
  const at = tabs.indexOf(document.activeElement as HTMLButtonElement);
  if (at < 0) return;
  const to =
    e.key === "Home" ? 0 : e.key === "End" ? tabs.length - 1 : (at + (e.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
  e.preventDefault();
  tabs[to]!.focus();
  tabs[to]!.click();
}

/**
 * A tab: the component's name, and under it what it is (client, server…), so a
 * reader who does not know the names Compass and Meridian still finds the side.
 */
function Tab({
  id,
  current,
  onSelect,
  role,
  children,
}: {
  id: string;
  current: boolean;
  onSelect(id: string): void;
  role?: string;
  children: React.ReactNode;
}) {
  return (
    <button
      type="button"
      role="tab"
      id={`settings-tab-${id}`}
      aria-selected={current}
      aria-controls="settings-tabpanel"
      tabIndex={current ? 0 : -1}
      className={role ? "inspector__tab settings__tab" : "inspector__tab"}
      onClick={() => onSelect(id)}
    >
      <span>{children}</span>
      {role && " "}
      {role && <span className="settings__tab-role">{role}</span>}
    </button>
  );
}

/** When a component last reported: its age, with the exact local time in the tooltip. */
function Reported({ at }: { at: string }) {
  return (
    <time dateTime={at} title={exactTime(at)}>
      {age(at)}
    </time>
  );
}

function ServerPanel({
  entries,
  yaml,
  mode,
  query,
}: {
  entries: SettingEntry[];
  yaml?: string;
  mode: Mode;
  query: string;
}) {
  const groups = new Map<string, SettingEntry[]>();
  for (const e of entries.filter((e) => matches(e, query))) {
    const g = e.key.includes(".") ? e.key.slice(0, e.key.indexOf(".")) : "general";
    groups.set(g, [...(groups.get(g) ?? []), e]);
  }
  return (
    <>
      {mode === "yaml" ? (
        <Yaml name="config.yaml" text={yaml} />
      ) : groups.size === 0 ? (
        <NoMatch query={query} />
      ) : (
        [...groups].map(([g, rows]) => (
          <Rows
            key={g}
            group={SERVER_GROUPS[g] ?? { title: g, intro: "" }}
            entries={rows}
            label={`${SERVER_GROUPS[g]?.title ?? g} settings`}
          />
        ))
      )}
    </>
  );
}

function KBPanel({ kb, mode, query }: { kb: SettingsKB; mode: Mode; query: string }) {
  const groups = KB_GROUPS.map(([group]) => ({ group, rows: [] as SettingEntry[] }));
  for (const e of kb.entries.filter((e) => matches(e, query))) {
    const key = shortKey(e.key);
    const i = KB_GROUPS.findIndex(([, match]) => match(key));
    groups[i]!.rows.push(e);
  }
  return (
    <>
      {mode === "readable" && <Placeholders kb={kb.name} query={query} />}
      {mode === "yaml" ? (
        <Yaml name={`${kb.name}/settings.yaml`} text={kb.yaml} />
      ) : groups.every((g) => g.rows.length === 0) ? (
        <NoMatch query={query} />
      ) : (
        groups
          .filter((g) => g.rows.length > 0)
          .map(({ group, rows }) => (
            <Rows key={group.title} group={group} entries={rows} label={`KB ${kb.name} ${group.title} settings`} />
          ))
      )}
    </>
  );
}

/**
 * The viewer's own client on one machine, as its last sync reported it
 * (D818). The server keeps it for the principal that sent it and shows it to
 * that principal only.
 */
function ClientPanel({
  client,
  template,
  kbs,
  mode,
  query,
  activeKB,
}: {
  client: SettingsClient | null;
  template?: { entries: SettingEntry[]; yaml?: string };
  kbs: string[];
  mode: Mode;
  query: string;
  activeKB?: string;
}) {
  if (!client) {
    if (!template) return null;
    const groups = CLIENT_GROUPS.map(([group]) => ({ group, rows: [] as SettingEntry[] }));
    for (const e of template.entries.filter((e) => !PER_KB.includes(e.key) && matches(e, query))) {
      groups[CLIENT_GROUPS.findIndex(([, match]) => match(e.key))]!.rows.push(e);
    }
    return (
      <>
        {mode === "yaml" ? (
          <Yaml name=".cartographer.yaml" text={template.yaml} />
        ) : (
          <>
            {groups
              .filter((g) => g.rows.length > 0)
              .map(({ group, rows }) => (
                <Rows key={group.title} group={group} entries={rows} label={`Compass ${group.title} settings`} />
              ))}
            <ClientKBs kbs={kbs} client={null} entries={template.entries} activeKB={activeKB} query={query} />
            {nothingMatches(groups, kbs, query) && <NoMatch query={query} />}
          </>
        )}
      </>
    );
  }
  const groups = CLIENT_GROUPS.map(([group]) => ({ group, rows: [] as SettingEntry[] }));
  for (const e of (client.entries ?? []).filter((e) => !PER_KB.includes(e.key) && matches(e, query))) {
    groups[CLIENT_GROUPS.findIndex(([, match]) => match(e.key))]!.rows.push(e);
  }
  return (
    <>
      {mode === "yaml" ? (
        client.yaml ? (
          <Yaml name=".cartographer.yaml" text={client.yaml} />
        ) : (
          <p className="page-note">This machine has no .cartographer.yaml: every key keeps its default.</p>
        )
      ) : (
        <>
          {groups
            .filter((g) => g.rows.length > 0)
            .map(({ group, rows }) => (
              <Rows key={group.title} group={group} entries={rows} label={`Compass ${group.title} settings`} />
            ))}
          <ClientKBs kbs={kbs} client={client} entries={client.entries ?? []} activeKB={activeKB} query={query} />
          {nothingMatches(groups, kbs, query) && <NoMatch query={query} />}
        </>
      )}
    </>
  );
}

/** A surveyor perimeter's reported settings (D1259), keys grouped by first path segment so a new task kind needs no entry here. */
function SurveyorPanel({
  surveyor,
  template,
  mode,
  query,
}: {
  surveyor: SettingsSurveyor | null;
  template?: { entries: SettingEntry[] };
  mode: Mode;
  query: string;
}) {
  const source = surveyor ?? template;
  const general: SettingEntry[] = [];
  const named = new Map<string, SettingEntry[]>();
  for (const raw of (source?.entries ?? []).filter((e) => matches(e, query))) {
    // An unset `name` is the perimeter's effective one, not "(empty)".
    const e = raw.key === "name" && raw.value === "" && surveyor?.perimeter ? { ...raw, value: surveyor.perimeter } : raw;
    // A top-level key (no path) is a general setting, not a group titled with its own name.
    if (!/[.[]/.test(e.key)) general.push(e);
    else {
      const g = e.key.split(/[.[]/)[0]!;
      named.set(g, [...(named.get(g) ?? []), e]);
    }
  }
  const groups = new Map<string, SettingEntry[]>(general.length ? [["General", general]] : []);
  named.forEach((rows, g) => groups.set(g, rows));
  return mode === "yaml" ? (
    <p className="page-note">A Surveyor reports its typed values, not its file: there is no YAML to show.</p>
  ) : groups.size === 0 ? (
    <NoMatch query={query} />
  ) : (
    <>
      {[...groups].map(([g, rows]) => (
        <Rows key={g} group={{ title: g, intro: "" }} entries={rows} label={`Surveyor ${g} settings`} />
      ))}
    </>
  );
}

/** A search that matches no client key and no KB name. */
function nothingMatches(groups: { rows: SettingEntry[] }[], kbs: string[], query: string): boolean {
  const q = query.trim().toLowerCase();
  return !!q && groups.every((g) => g.rows.length === 0) && !kbs.some((kb) => kb.toLowerCase().includes(q));
}

/** A client key's map value, or an empty map. */
function mapOf(entries: SettingEntry[], key: string): Record<string, unknown> {
  const v = entries.find((e) => e.key === key)?.value;
  return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : {};
}

/** One client setting of one KB: the YAML key it lives under, what it does, its value. */
function KBSetting({
  yamlKey,
  about,
  value,
  map,
}: {
  yamlKey: string;
  about: string;
  value: string[] | string | null;
  /** A value with keys: drawn as a table under the row, its size beside the key. */
  map?: [string, unknown][];
}) {
  const home = useHome();
  const empty = !map && (value === null || (Array.isArray(value) && value.length === 0));
  return (
    <li className="settings__row" data-wide={(!map && Array.isArray(value) && isWide(value)) || undefined}>
      <div className="settings__row-head settings__row-head--static">
        <span className="settings__what">
          <code className="settings__key">{yamlKey}</code>
          <span className="settings__desc">{about}</span>
        </span>
        <span className="settings__val">
          {map ? (
            <span className="settings__value" aria-label={`Value of ${yamlKey}`}>
              {map.length} {map.length === 1 ? "entry" : "entries"}
            </span>
          ) : empty ? (
            <span className="settings__value" data-empty aria-label={`Value of ${yamlKey}`}>
              (none)
            </span>
          ) : Array.isArray(value) ? (
            <span className="settings__value settings__value--list" aria-label={`Value of ${yamlKey}`}>
              {value.map((v) => (
                <Item key={v} text={v} />
              ))}
            </span>
          ) : (
            <span className="settings__value" aria-label={`Value of ${yamlKey}`}>
              {home(value ?? "")}
            </span>
          )}
        </span>
      </div>
      {map && <MapTable entries={map} label={`Entries of ${yamlKey}`} />}
    </li>
  );
}

/**
 * The client side of every KB (D948). In .cartographer.yaml the settings that
 * concern one KB sit under the provider or the KB (providers, knowledge_bases,
 * mcp_approvals); here each KB gathers its own, each named by the YAML key it lives under, so the section explains the
 * file without its comments.
 */
function ClientKBs({
  kbs,
  client,
  entries,
  activeKB,
  query,
}: {
  kbs: string[];
  client: SettingsClient | null;
  entries: SettingEntry[];
  activeKB?: string;
  query: string;
}) {
  // The groups (knowledge_bases, providers) carry what identities, clients,
  // workspaces and signing_keys did; a client from before them still reports those.
  const kbMap = mapOf(entries, "knowledge_bases") as Record<string, { identity?: string; signing_keys?: unknown }>;
  const providerMap = mapOf(entries, "providers") as Record<
    string,
    { kbs?: string[]; workspaces?: { path: string; kbs?: string[] }[] }
  >;
  const identities: Record<string, unknown> = { ...mapOf(entries, "identities") };
  const signing: Record<string, unknown> = { ...mapOf(entries, "signing_keys") };
  for (const [name, e] of Object.entries(kbMap ?? {})) {
    if (typeof e?.identity === "string") identities[name] = e.identity;
    if (e?.signing_keys !== undefined) signing[name] = e.signing_keys;
  }
  const clientsMap = { ...(mapOf(entries, "clients") as Record<string, { kbs?: string[] }>), ...providerMap };
  const workspaces = { ...(mapOf(entries, "workspaces") as Record<string, { path: string; kbs?: string[] }[]>) };
  for (const [name, e] of Object.entries(providerMap ?? {})) if (e?.workspaces) workspaces[name] = e.workspaces;
  const approvals = mapOf(entries, "mcp_approvals");
  const providers = client?.providers ?? [];
  const names = [...kbs];
  for (const list of Object.values(workspaces))
    for (const w of list ?? []) for (const k of w.kbs ?? []) if (!names.includes(k)) names.push(k);
  names.sort((a, b) => a.localeCompare(b, "en", { numeric: true }));
  const q = query.trim().toLowerCase();
  const shown = names.filter((kb) => !q || kb.toLowerCase().includes(q));
  // The pick follows the top bar: it is dropped when the active KB changes.
  const [picked, setPicked] = useState<string | null>(null);
  useEffect(() => setPicked(null), [activeKB]);
  if (shown.length === 0) return null;
  const preferred = picked ?? activeKB;
  const kb = preferred && shown.includes(preferred) ? preferred : shown[0]!;

  const settingsOf = (kb: string) => {
    const own = identities[kb];
    const identity =
      typeof own === "string" && own
        ? own
        : typeof identities.default === "string" && identities.default
          ? `${identities.default} (default)`
          : null;
    // An agent with no clients entry, or one without a kbs key, receives every KB;
    // a present but empty kbs binds to none (clientconfig Explicit()).
    const agentNames = providers.length ? providers.map((p) => p.name) : Object.keys(clientsMap);
    const agents = agentNames.filter((a) => {
      const b = clientsMap[a];
      return !b || !("kbs" in b) || (b.kbs ?? []).includes(kb);
    });
    // Per agent, the folders it gives this KB in (or everywhere): a table, one agent a line.
    const where: Record<string, string[]> = {};
    const add = (agent: string, place: string) => (where[agent] ??= []).push(place);
    for (const p of providers.filter((p) => agents.includes(p.name))) {
      if (p.scope === "workspace") {
        for (const w of p.workspaces ?? []) if ((w.kbs ?? []).includes(kb)) add(p.name, w.path);
      } else add(p.name, "everywhere");
    }
    if (!providers.length) {
      for (const [agent, list] of Object.entries(workspaces))
        for (const w of list ?? []) if (w.kbs?.includes(kb)) add(agent, w.path);
    }
    const keys = signing[kb];
    const approved = approvals[kb];
    const paths: [string, unknown][] = (client?.placeholders ?? [])
      .filter((ph) => ph.kbs?.includes(kb))
      .map((ph) => [ph.key, ph.path ?? (ph.ignored ? "ignored" : "unresolved")]);
    return {
      identity,
      agents,
      where,
      keys: Array.isArray(keys) ? keys.length : 0,
      approved: approved && typeof approved === "object" ? Object.keys(approved) : [],
      paths,
    };
  };

  const k = settingsOf(kb);
  return (
    <Folded title="Knowledge bases" count={`${names.length} KB${names.length === 1 ? "" : "s"}`}>
      <div className="client-kbs" role="group" aria-label="Knowledge bases on this machine">
        {shown.map((name) => (
          <button
            key={name}
            type="button"
            className="chip client-kbs__pick"
            aria-pressed={name === kb}
            onClick={() => setPicked(name)}
          >
            {name}
          </button>
        ))}
      </div>
      <ul className="settings__rows" aria-label={`Compass settings of ${kb}`}>
        <KBSetting
          yamlKey={`knowledge_bases.${kb}.identity`}
          about="The git author of your writes to this KB."
          value={k.identity ?? "the repository's git identity"}
        />
        <KBSetting
          yamlKey="providers.<agent>.kbs"
          about="The agents that receive it: all of them unless their list names other KBs."
          value={client ? k.agents : "every connected agent"}
        />
        <KBSetting
          yamlKey="providers.<agent>.workspaces"
          about="Where each agent gives it to a session: everywhere, or only in the folders bound to it."
          value={Object.keys(k.where).length ? null : client ? null : "everywhere"}
          map={Object.keys(k.where).length ? Object.entries(k.where) : undefined}
        />
        {(client?.placeholders ?? []).length > 0 && (
          <KBSetting
            yamlKey="paths"
            about="Where its {{repo:…}} and {{path:…}} placeholders resolve here."
            value={null}
            map={k.paths.length ? k.paths : undefined}
          />
        )}
        <KBSetting
          yamlKey={`knowledge_bases.${kb}.signing_keys`}
          about="Public keys pinned to verify the artifacts it signs."
          value={k.keys ? `${k.keys} pinned` : null}
        />
        <KBSetting yamlKey={`mcp_approvals.${kb}`} about="Its MCP servers you approved." value={k.approved} />
      </ul>
    </Folded>
  );
}

/** The placeholder keys this KB declares in paths.yaml or cites. */
function Placeholders({ kb, query }: { kb: string; query: string }) {
  const [list, setList] = useState<PlaceholderList | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    setList(null);
    fetchPlaceholders(kb, controller.signal)
      .then(setList)
      .catch(() => setList(null));
    return () => controller.abort();
  }, [kb]);
  if (!list || list.keys.length === 0) return null;
  const q = query.trim().toLowerCase();
  const keys = list.keys.filter(
    (k) => !q || [k.key, k.description, k.default].some((t) => t?.toLowerCase().includes(q)),
  );
  if (q && keys.length === 0) return null;
  return (
    <Folded title="Placeholders" count={`${list.keys.length}`}>
      <ul className="settings__rows" aria-label={`Placeholders of ${kb}`}>
        {keys.map((k) => {
          const uses = k.concepts.length + k.artifacts.length;
          return (
            <li key={`${k.kind}:${k.key}`} className="settings__row">
              <div className="settings__row-head settings__row-head--static">
                <span className="settings__what">
                  <code className="settings__key">{`{{${k.kind}:${k.key}}}`}</code>
                  {k.description && <span className="settings__desc">{k.description}</span>}
                  <span className="settings__note">
                    {uses ? `cited ${uses} time${uses === 1 ? "" : "s"}` : "cited nowhere"}
                    {k.conflicts?.length ? ` · ${k.conflicts.map((c) => `${c.kb} says ${c.default}`).join(", ")}` : ""}
                  </span>
                </span>
                <span className="settings__val">
                  <span className="settings__value" data-empty={!(k.default ?? k.remote) || undefined}>
                    {k.default ?? k.remote ?? (k.declared ? "no default" : "not declared")}
                  </span>
                </span>
              </div>
            </li>
          );
        })}
      </ul>
    </Folded>
  );
}

/** Each group's mark, in the glyph-and-hue language of the artifact kinds. */
const GROUP_MARK: Record<string, [string, string]> = {
  General: ["◎", "var(--hue-1)"],
  Access: ["◈", "var(--hue-3)"],
  Git: ["⇅", "var(--hue-2)"],
  Audit: ["▦", "var(--hue-8)"],
  Secrets: ["✦", "var(--hue-6)"],
  "Secrets & signing": ["✦", "var(--hue-6)"],
  Atlas: ["◍", "var(--hue-5)"],
  Mount: ["⌂", "var(--hue-4)"],
  Maintenance: ["↻", "var(--hue-7)"],
  Placeholders: ["{}", "var(--hue-9)"],
  "Knowledge bases": ["▣", "var(--hue-10)"],
  Connection: ["⇄", "var(--hue-3)"],
  Agents: ["◉", "var(--hue-1)"],
  "Local paths": ["↳", "var(--hue-9)"],
  Trust: ["✓", "var(--hue-5)"],
  "Updates & sync": ["↻", "var(--hue-7)"],
};

/** A group, always open: its mark and title, what it governs, how many keys it holds. */
function Folded({ title, count, children }: { title: string; count: string; children: React.ReactNode }) {
  const [glyph, hue] = GROUP_MARK[title] ?? ["•", "var(--text-muted)"];
  return (
    <section className="settings__group" aria-label={title}>
      <header className="settings__group-head">
        <h2 className="settings__heading">
          <span className="kind-mark" aria-hidden="true" style={{ "--kind": hue } as CSSProperties}>
            {glyph}
          </span>
          {title}
        </h2>
        <span className="settings__group-count">{count}</span>
      </header>
      {children}
    </section>
  );
}

const shortKey = (key: string) => key.replace(/^kbs\[\]\./, "");

/** A key matches a search by its name, what it does, its value or how it is overridden. */
function matches(e: SettingEntry, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return [e.key, e.description, formatValue(e.value), e.env, e.flag, e.values]
    .filter(Boolean)
    .some((text) => text!.toLowerCase().includes(q));
}

function NoMatch({ query }: { query: string }) {
  return <p className="page-note settings__nomatch">No setting matches “{query.trim()}”.</p>;
}

/** One group of keys. */
function Rows({ group, entries, label }: { group: Group; entries: SettingEntry[]; label: string }) {
  return (
    <Folded title={group.title} count={`${entries.length} key${entries.length === 1 ? "" : "s"}`}>
      <ul className="settings__rows" aria-label={label}>
        {entries.map((e) => (
          <Row key={e.key} entry={e} />
        ))}
      </ul>
    </Folded>
  );
}

/** A boolean setting reads as a switch. */
function asBool(value: unknown): boolean | null {
  if (typeof value === "boolean") return value;
  if (value === "true") return true;
  if (value === "false") return false;
  return null;
}

/** A byte count in the largest binary unit it fills: 67108864 is "64 MiB". */
export function humanBytes(n: number): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let u = 0;
  let v = n;
  while (v >= 1024 && u < units.length - 1) {
    v /= 1024;
    u++;
  }
  return `${Number.isInteger(v) ? v : v.toFixed(1)} ${units[u]}`;
}

/** A map with entries: shown as a table under the row, not as chips beside it. */
function asMap(value: unknown): [string, unknown][] | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  const entries = Object.entries(value);
  return entries.length > 0 ? entries : null;
}

/**
 * A map setting as a table under its row: one line per key, the key muted on
 * the left and its value on the right — a list as chips, a `{kbs: [...]}` as
 * its KBs, a nested map as `key: value` chips, text as itself. The chips of
 * one value wrap within its cell, so `clients` reads as provider → KBs instead
 * of one line of everything.
 */
/** Past this many entries a map table shows its first MAP_FOLDED and a button for the rest. */
const MAP_FOLD = 14;
const MAP_FOLDED = 10;

function MapTable({ entries, label }: { entries: [string, unknown][]; label: string }) {
  const home = useHome();
  const [all, setAll] = useState(false);
  const folded = !all && entries.length > MAP_FOLD;
  const cell = (v: unknown) => {
    const map = asMap(v);
    const kbs =
      map && map.length === 1 && map[0]![0] === "kbs" && Array.isArray(map[0]![1]) ? (map[0]![1] as unknown[]) : null;
    const list = kbs ?? (Array.isArray(v) ? v : null);
    if (list && list.length > FOLD_CHIPS && list.every((x) => !asMap(x)))
      return <FoldedChips list={list.map((x) => formatValue(x))} noun={kbs ? "KB" : "item"} />;
    if (list)
      return list.length === 0 ? (
        <span className="settings__map-none">(none)</span>
      ) : (
        <span className="settings__map-chips">
          {list.map((x, i) =>
            asMap(x) ? (
              <span key={i} className="settings__map-sub">
                {asMap(x)!.map(([k, y]) => (
                  <Item key={k} text={`${k}: ${formatValue(y)}`} />
                ))}
              </span>
            ) : (
              <Item key={i} text={formatValue(x)} />
            ),
          )}
        </span>
      );
    if (map) return <FoldedMap entries={map} />;
    return <span className="settings__map-text">{home(formatValue(v))}</span>;
  };
  return (
    <dl className="settings__map" aria-label={label}>
      {(folded ? entries.slice(0, MAP_FOLDED) : entries).map(([k, v]) => (
        <div key={k} className="settings__map-row">
          <dt>{k}</dt>
          <dd>{cell(v)}</dd>
        </div>
      ))}
      {entries.length > MAP_FOLD && (
        <div className="settings__map-more">
          <button type="button" className="chip chip--more" aria-expanded={all} onClick={() => setAll(!all)}>
            {all ? "Show less" : `Show all ${entries.length}`}
          </button>
        </div>
      )}
    </dl>
  );
}

/** Past this many chips a map cell shows a count and the first few; the rest open on demand. */
const FOLD_CHIPS = 6;

/** A long list in a map cell: its count and first chips, the whole list one click away. */
function FoldedChips({ list, noun }: { list: string[]; noun: string }) {
  const [open, setOpen] = useState(false);
  const shown = open ? list : list.slice(0, 3);
  return (
    <span className="settings__map-chips">
      {shown.map((x, i) => (
        <Item key={i} text={x} />
      ))}
      <button type="button" className="chip chip--more" aria-expanded={open} onClick={() => setOpen(!open)}>
        {open ? "Show less" : `+${list.length - shown.length} · ${list.length} ${noun}s`}
      </button>
    </span>
  );
}

/**
 * A map value in a map table (a provider): one summary line — its plain
 * values, and how many entries each list holds — that opens to the whole of
 * it. Seven providers each with a dozen KBs and workspaces read as seven lines.
 */
function FoldedMap({ entries }: { entries: [string, unknown][] }) {
  const home = useHome();
  const [open, setOpen] = useState(false);
  const scalar = entries.filter(([, y]) => !Array.isArray(y) && !asMap(y));
  const lists = entries.filter(([, y]) => Array.isArray(y) || asMap(y));
  return (
    <div className="settings__folded" data-open={open || undefined}>
      <button type="button" className="settings__folded-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        {scalar.map(([k, y]) => {
          const full = home(formatValue(y));
          const short = shortDigest(full);
          return (
            <span key={k} className="settings__nested-tag" title={short === full ? undefined : full}>
              <span className="settings__nested-key">{k}</span> {short}
            </span>
          );
        })}
        {lists.map(([k, y]) => {
          const n = Array.isArray(y) ? y.length : asMap(y)!.length;
          return (
            <span key={k} className="settings__nested-tag">
              <strong>{n}</strong> <span className="settings__nested-key">{k}</span>
            </span>
          );
        })}
      </button>
      {open && lists.length > 0 && <NestedMap entries={lists} />}
    </div>
  );
}

/** The field a list of records is read by: its path, else its name, else its id. */
const HEAD_KEYS = ["path", "name", "id", "kb"];

/**
 * A map value inside a map table (a provider's {kbs, scope, workspaces}): one
 * line per key, the key muted, so nothing is flattened into one run of text. A
 * list of records (workspaces) becomes a list, one record a line, read by its
 * path with the rest beside it.
 */
function NestedMap({ entries }: { entries: [string, unknown][] }) {
  const home = useHome();
  const scalar = entries.filter(([, y]) => !Array.isArray(y) && !asMap(y));
  const rest = entries.filter(([, y]) => Array.isArray(y) || asMap(y));
  return (
    <div className="settings__nested">
      {scalar.length > 0 && (
        <span className="settings__nested-tags">
          {scalar.map(([k, y]) => (
            <span key={k} className="settings__nested-tag">
              <span className="settings__nested-key">{k}</span> {home(formatValue(y))}
            </span>
          ))}
        </span>
      )}
      {rest.map(([k, y]) => {
        const list = Array.isArray(y) ? y : null;
        const records = list && list.length > 0 && list.every((x) => asMap(x)) ? (list as Record<string, unknown>[]) : null;
        return (
          <div key={k} className="settings__nested-row">
            <span className="settings__nested-key">
              {k}
              {list && <span className="settings__nested-count">{list.length}</span>}
            </span>
            {records ? (
              <Records records={records} />
            ) : list ? (
              list.length === 0 ? (
                <span className="settings__map-none">(none)</span>
              ) : list.length > FOLD_CHIPS ? (
                <FoldedChips list={list.map((z) => formatValue(z))} noun={k === "kbs" ? "KB" : "item"} />
              ) : (
                <span className="settings__map-chips">
                  {list.map((z, j) => (
                    <Item key={j} text={formatValue(z)} />
                  ))}
                </span>
              )
            ) : (
              <span className="settings__map-chips">
                {asMap(y)!.map(([h, z]) => (
                  <Item key={h} text={`${h}: ${formatValue(z)}`} />
                ))}
              </span>
            )}
          </div>
        );
      })}
    </div>
  );
}

/** Past this many records (workspaces) a list shows its first RECORDS_FOLDED and a button for the rest. */
const RECORDS_FOLD = 10;
const RECORDS_FOLDED = 8;

/**
 * A list of records (a provider's workspaces) as compact rows: the record's
 * head (its path) on the left, cut with an ellipsis and whole in the tooltip
 * with the long metadata (a remote); its lists as folded chips beside it.
 */
function Records({ records }: { records: Record<string, unknown>[] }) {
  const home = useHome();
  const [all, setAll] = useState(false);
  const folded = !all && records.length > RECORDS_FOLD;
  return (
    <div className="settings__records-wrap">
      <ul className="settings__records">
        {(folded ? records.slice(0, RECORDS_FOLDED) : records).map((r, i) => {
          const head = HEAD_KEYS.find((h) => typeof r[h] === "string");
          const others = Object.entries(r).filter(([h]) => h !== head);
          const lists = others.filter(([, x]) => Array.isArray(x));
          const meta = others.filter(([, x]) => !Array.isArray(x));
          const tip = [head ? home(String(r[head])) : "", ...meta.map(([h, x]) => `${h} ${home(formatValue(x))}`)]
            .filter(Boolean)
            .join("\n");
          return (
            <li key={i} className="settings__record">
              <code className="settings__record-head" title={tip}>
                {head ? home(String(r[head])) : "—"}
              </code>
              <span className="settings__record-body">
                {lists.map(([h, x]) => {
                  const l = (x as unknown[]).map((z) => formatValue(z));
                  return l.length > FOLD_CHIPS ? (
                    <FoldedChips key={h} list={l} noun={h === "kbs" ? "KB" : "item"} />
                  ) : (
                    <span key={h} className="settings__map-chips">
                      {l.map((z, j) => (
                        <Item key={j} text={z} />
                      ))}
                    </span>
                  );
                })}
                {meta.length > 0 && (
                  <span className="settings__record-meta" title={tip}>
                    {meta.map(([h]) => h).join(" · ")}
                  </span>
                )}
              </span>
            </li>
          );
        })}
      </ul>
      {records.length > RECORDS_FOLD && (
        <button type="button" className="chip chip--more" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? "Show less" : `Show all ${records.length}`}
        </button>
      )}
    </div>
  );
}

/** A wide list under its row shows this many chips; the count of the rest follows. */
const WIDE_FOLD = 12;

/** The value as a chip: a switch for a boolean, chips for a list, a muted word for nothing. */
function Value({ entry: e }: { entry: SettingEntry }) {
  const home = useHome();
  const label = `Value of ${e.key}`;
  const b = asBool(e.value);
  if (b !== null) {
    return (
      <span
        className="settings__value settings__value--bool"
        data-on={b || undefined}
        aria-label={label}
        title={String(b)}
      >
        <span className="settings__switch" aria-hidden="true" />
        {b ? "on" : "off"}
      </span>
    );
  }
  // A map is drawn as a table under the row (Row): beside the key, its size.
  const map = asMap(e.value);
  if (map)
    return (
      <span className="settings__value" aria-label={label}>
        {map.length} {map.length === 1 ? "entry" : "entries"}
      </span>
    );
  const list = items(e.value);
  if (list && list.length > 0) {
    // A list that drops under the description has the width to show more of it:
    // up to WIDE_FOLD, the rest behind a count.
    const shown = isWide(list) ? list.slice(0, WIDE_FOLD) : list.slice(0, 3);
    return (
      <span className="settings__value settings__value--list" aria-label={label}>
        {shown.map((v, i) => (
          <Item key={i} text={v} />
        ))}
        {list.length > shown.length && <span className="settings__item">+{list.length - shown.length}</span>}
      </span>
    );
  }
  // A size in bytes reads as one (64 MiB), the exact count kept in the tooltip.
  const bytes = /_bytes$/.test(e.key) && /^\d+$/.test(String(e.value)) ? Number(e.value) : null;
  const text = bytes !== null ? humanBytes(bytes) : formatValue(e.value);
  return (
    <span
      className="settings__value"
      data-empty={text.startsWith("(") || undefined}
      aria-label={label}
      title={bytes !== null ? `${bytes} bytes` : undefined}
    >
      {home(text)}
    </span>
  );
}

/**
 * One key: its name and what it does, and at the end its value. Opening the
 * row shows its table: the default, who set it, the values it accepts, how to
 * override it, and whether a change waits for a restart.
 */
function Row({ entry: e }: { entry: SettingEntry }) {
  const [open, setOpen] = useState(false);
  const key = shortKey(e.key);
  const set = e.origin !== "default";
  return (
    <li
      className="settings__row"
      data-set={set || undefined}
      data-open={open || undefined}
      data-wide={(!asMap(e.value) && isWide(items(e.value) ?? [formatValue(e.value)])) || undefined}
    >
      <button type="button" className="settings__row-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="settings__what">
          <code className="settings__key">{key}</code>
          {e.description && <span className="settings__desc">{e.description}</span>}
        </span>
        <span className="settings__val">
          <Value entry={e} />
        </span>
      </button>
      {asMap(e.value) && <MapTable entries={asMap(e.value)!} label={`Entries of ${e.key}`} />}
      {open && (
        <dl className="settings__meta">
          <div>
            <dt>Default</dt>
            <dd>
              <code>{e.default || '""'}</code>
            </dd>
          </div>
          {set && (
            <div>
              <dt>Set by</dt>
              <dd>{ORIGIN_LABEL[e.origin] ?? e.origin}</dd>
            </div>
          )}
          {e.values && (
            <div>
              <dt>Accepts</dt>
              <dd>{e.values}</dd>
            </div>
          )}
          {e.env && (
            <div>
              <dt>Environment</dt>
              <dd>
                <code>{e.env}</code>
              </dd>
            </div>
          )}
          {e.flag && (
            <div>
              <dt>Flag</dt>
              <dd>
                <code>{e.flag}</code>
              </dd>
            </div>
          )}
          {e.restart && (
            <div>
              <dt>Applies</dt>
              <dd>after Meridian restarts: a running Meridian keeps the value it started with</dd>
            </div>
          )}
        </dl>
      )}
    </li>
  );
}

/** The line a rendered settings file puts between the keys in force and the ones it documents. */
const AVAILABLE = /^#\s*-+\s*available settings\b.*-+\s*$/i;

/**
 * A settings file, as an editor shows it: its name and a copy button above,
 * line numbers, keys set apart from values, comments muted, and the keys left
 * at their default dimmed under a divider. Select-all (Cmd/Ctrl+A) with the
 * pointer over it, or with it focused, selects the file alone.
 */
function Yaml({ name, text }: { name: string; text?: string }) {
  if (!text) return <p className="page-note">Meridian does not return the YAML view.</p>;
  const lines = text.replace(/\n$/, "").split("\n");
  const cut = lines.findIndex((l) => AVAILABLE.test(l.trim()));
  const inForce = (cut < 0 ? lines : lines.slice(0, cut)).filter((l) => /^[^\s#][^:#]*:/.test(l)).length;
  // The divider is the file's marker for the realignment, not something to read:
  // the view leaves it out, with the blank line under it.
  const shown = lines.filter(
    (l, i) => !AVAILABLE.test(l.trim()) && !(l.trim() === "" && AVAILABLE.test(lines[i - 1]?.trim() ?? "")),
  );
  return (
    <SourceFile
      name={name}
      note={`${inForce} key${inForce === 1 ? "" : "s"} set`}
      text={text}
      lines={shown}
      renderLine={(line, i) => <YamlLine key={i} line={line} />}
    />
  );
}

/** A scalar's class: a literal (number, boolean, null) or a string. */
function scalarClass(v: string): string {
  const t = v.trim();
  if (/^(true|false|null|~|-?\d+(\.\d+)?)$/.test(t)) return "yaml__lit";
  return "yaml__value";
}

function YamlLine({ line }: { line: string }) {
  const cls = "yaml__line";
  const trimmed = line.trimStart();
  // A comment is a comment, a commented-out key included: one colour for all of them.
  if (trimmed.startsWith("#")) {
    return (
      <span className={cls}>
        <span className="yaml__comment">{line}</span>
        {"\n"}
      </span>
    );
  }
  // key: value  # comment — the comment starts at the first " #" after the value (quotes are not tracked).
  const m = /^(\s*(?:- )?)([^:#]+?:)(\s.*?)?(\s+#.*)?$/.exec(line);
  if (!m) {
    return (
      <span className={cls}>
        {line}
        {"\n"}
      </span>
    );
  }
  return (
    <span className={cls}>
      {m[1]}
      <span className="yaml__key">{m[2]}</span>
      {m[3] && <span className={scalarClass(m[3])}>{m[3]}</span>}
      {m[4] && <span className="yaml__comment">{m[4]}</span>}
      {"\n"}
    </span>
  );
}

/** What a rule lets the principal reach in one KB, in plain words. */
function describeRule(rule: WhoamiRule): string {
  const scope = [
    rule.maps?.length ? `the maps ${rule.maps.join(", ")}` : "every map",
    rule.journals?.length ? `the journals ${rule.journals.join(", ")}` : null,
    rule.types?.length ? `only concepts of type ${rule.types.join(", ")}` : null,
  ]
    .filter(Boolean)
    .join("; ");
  const artifacts = rule.artifacts === "r" ? ", artifacts read-only" : "";
  return `${rule.write ? "can read and write" : "can read"} ${scope}${artifacts}`;
}

/** Who is looking, in a few words: the principal and what it reaches. */
function Who({ who }: { who: Whoami }) {
  const name = who.id ? <strong>{who.id}</strong> : "an unnamed principal";
  return (
    <span className="settings__who" aria-label="Who is looking">
      signed in as {name}
      {who.admin
        ? ", administrator"
        : who.permissions.length === 0
          ? ", with no KB on this Meridian"
          : `: ${who.permissions.map((rule) => `in ${rule.kb} you ${describeRule(rule)}`).join("; ")}`}
    </span>
  );
}

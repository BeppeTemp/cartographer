/**
 * The Atlas's line icons: 24x24, 1.5px stroke in currentColor, round caps --
 * the lineal family of the brand kit, drawn here rather than taken from an
 * icon set whose licence the project would have to carry. Decorative by
 * default: the control that holds one carries the accessible name.
 */
export type IconName =
  | "atlas"
  | "activity"
  | "work"
  | "health"
  | "components"
  | "artifacts"
  | "key"
  | "paths"
  | "extension"
  | "maps"
  | "sources"
  | "services"
  | "settings"
  | "panel-open"
  | "panel-close"
  | "list"
  | "motion"
  | "pause"
  | "grow"
  | "download"
  | "search"
  | "chevron"
  | "sun"
  | "moon"
  | "auto"
  | "info"
  | "plus"
  | "minus"
  | "fit"
  | "close"
  | "check"
  | "repair"
  | "doctor"
  | "person"
  | "eye"
  | "eye-off"
  | "copy"
  | "lock"
  | "unlock"
  | "alert"
  | "offline";

const PATHS: Record<IconName, string> = {
  // Three places and the routes between them.
  atlas: "M6.5 7.5 L16.5 5.5 M6.5 7.5 L10 17 M16.5 5.5 L10 17 M16.5 5.5 L19 13",
  // A pulse over a baseline: the health of the atlas.
  health: "M3 12h4l2-5 4 10 2-5h6",
  // Three stacked layers: what is deployed.
  components: "M12 4 4 8l8 4 8-4-8-4Z M4 12l8 4 8-4 M4 16l8 4 8-4",
  // A packed box: what the KB ships to its agents.
  // Sliders: how the server is configured.
  settings: "M4 7h10 M14 7a2 2 0 1 0 4 0 2 2 0 1 0-4 0 M18 7h2 M4 17h2 M6 17a2 2 0 1 0 4 0 2 2 0 1 0-4 0 M10 17h10",
  // A key: the secrets a KB keeps encrypted.
  key: "M10.5 12.5a4 4 0 1 1 1.5-1.5 M11 12l8.5 8.5 M16 17l2-2 M13.5 14.5l1.5-1.5",
  // Two links of a chain: a name tied to a place on this machine.
  paths: "M10 14a3.5 3.5 0 0 0 5 0l3-3a3.5 3.5 0 0 0-5-5l-1 1 M14 10a3.5 3.5 0 0 0-5 0l-3 3a3.5 3.5 0 0 0 5 5l1-1",
  // A puzzle piece: what a plugin adds to the Atlas.
  extension: "M4.5 8h4V6.5a1.8 1.8 0 1 1 3.6 0V8H16v4h1.5a1.8 1.8 0 1 1 0 3.6H16V20H4.5z",
  // Folders side by side: the Maps and their contracts.
  maps: "M3.5 7.5h6l2 2h9v9h-17z M3.5 7.5v-2h6l2 2",
  // A page with lines and a corner folded: a source document.
  sources: "M6 3.5h8l4 4v13H6z M14 3.5v4h4 M9 12h6 M9 15.5h6",
  // Two stacked server slabs: the services the KB documents.
  services: "M4.5 5h15v5.5h-15z M4.5 13.5h15V19h-15z M8 7.8h.01 M8 16.3h.01",
  artifacts: "M4 8l8-4 8 4v8l-8 4-8-4z M4 8l8 4 8-4 M12 12v8",
  "panel-open": "M4 5h16v14H4z M9 5v14 M13 10l2 2-2 2",
  "panel-close": "M4 5h16v14H4z M9 5v14 M15 10l-2 2 2 2",
  list: "M9 7h11 M9 12h11 M9 17h11 M4.5 7h.01 M4.5 12h.01 M4.5 17h.01",
  motion: "M8 5.5v13l10.5-6.5z",
  pause: "M8.5 5.5v13 M15.5 5.5v13",
  // A seedling: the KB growing from its first concept.
  grow: "M12 20v-8 M12 12c0-3.5 2.5-6 6-6 0 3.5-2.5 6-6 6z M12 14c0-2.8-2-5-5-5 0 2.8 2 5 5 5z",
  // A tray with an arrow into it: save the replay as a video.
  download: "M12 4v11 M7.5 10.5 12 15l4.5-4.5 M5 19.5h14",
  activity: "M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16z M12 8v4l2.5 2.5",
  // A checklist: open items and the work still to do.
  work: "M10 7h10 M10 12h10 M10 17h10 M4 7l1.5 1.5L8 6 M4.5 12h2 M4.5 17h2",
  // A wrench: what keeps the KB in repair.
  search: "M10.5 17a6.5 6.5 0 1 0 0-13 6.5 6.5 0 0 0 0 13z M15.5 15.5 20 20",
  chevron: "M8 10l4 4 4-4",
  sun: "M12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8z M12 2.5v2 M12 19.5v2 M4.6 4.6l1.4 1.4 M18 18l1.4 1.4 M2.5 12h2 M19.5 12h2 M4.6 19.4 6 18 M18 6l1.4-1.4",
  moon: "M19.5 14.5A7.5 7.5 0 0 1 9.5 4.5a7.5 7.5 0 1 0 10 10z",
  // Half light, half dark: follow the system.
  auto: "M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16z M12 4v16",
  info: "M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16z M12 11v5 M12 8h.01",
  plus: "M12 6v12 M6 12h12",
  minus: "M6 12h12",
  fit: "M4 9V4h5 M15 4h5v5 M20 15v5h-5 M9 20H4v-5",
  close: "M7 7l10 10 M17 7L7 17",
  check: "M5.5 12.5l4 4 9-9",
  // Two arrows chasing each other: the background repair's daily round.
  repair: "M19.5 10.5A7.5 7.5 0 0 0 6 7 M5 3.5V7h3.5 M4.5 13.5A7.5 7.5 0 0 0 18 17 M19 20.5V17h-3.5",
  // A medical cross: the doctor session.
  doctor: "M9.5 4h5v5.5H20v5h-5.5V20h-5v-5.5H4v-5h5.5z",
  // A head and shoulders: the reader.
  person: "M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8z M4.5 20c.6-3.4 3.7-5.5 7.5-5.5s6.9 2.1 7.5 5.5",
  eye: "M2.5 12s3.5-6.5 9.5-6.5 9.5 6.5 9.5 6.5-3.5 6.5-9.5 6.5S2.5 12 2.5 12z M12 14.5a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5z",
  "eye-off":
    "M2.5 12s3.5-6.5 9.5-6.5 9.5 6.5 9.5 6.5-3.5 6.5-9.5 6.5S2.5 12 2.5 12z M12 14.5a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5z M4 4l16 16",
  copy: "M9 9h10.5v10.5H9z M5 15V4.5h10.5",
  lock: "M6 11h12v9H6z M8.5 11V8a3.5 3.5 0 0 1 7 0v3",
  alert: "M12 4 3.5 19h17z M12 10v4 M12 16.5h.01",
  offline: "M3.5 3.5l17 17 M7 18.5h9.5a3.5 3.5 0 0 0 1.6-6.6 M6.2 9.4A5.5 5.5 0 0 0 7 18.5 M9.5 6.2A5.5 5.5 0 0 1 17.8 10.2",
  unlock: "M6 11h12v9H6z M8.5 11V8a3.5 3.5 0 0 1 6.8-1.2",
};

const DOTS: Partial<Record<IconName, [number, number, number][]>> = {
  atlas: [
    [6.5, 7.5, 2],
    [16.5, 5.5, 2],
    [10, 17, 2],
    [19, 13, 1.5],
  ],
};

export function isIconName(name: string): name is IconName {
  return Object.prototype.hasOwnProperty.call(PATHS, name);
}

export function Icon({ name, size = 18 }: { name: IconName; size?: number }) {
  return (
    <svg
      className="icon"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.5}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      <path d={PATHS[name]} />
      {DOTS[name]?.map(([cx, cy, r]) => (
        <circle key={`${cx},${cy}`} cx={cx} cy={cy} r={r} fill="var(--surface-1)" />
      ))}
    </svg>
  );
}

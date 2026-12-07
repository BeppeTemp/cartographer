import { useEffect, useState } from "react";
import { LIVE_ORIGIN, STATIC_MODE, resolveSource, type Source } from "../api/static";
import type { KBSummary } from "../api/types";
import { useBranding } from "../lib/branding";
import type { Theme } from "../lib/theme";
import { Icon, type IconName } from "./Icon";
import { KBPicker } from "./KBPicker";
import { SyncIndicator } from "./SyncIndicator";

interface Props {
  kbs: KBSummary[];
  activeKB: string | null;
  theme: Theme;
  offline: boolean;
  /** Below 1,024px: navigation and the inspector live in sheets this bar
   *  opens. */
  narrow?: boolean;
  hasSelection?: boolean;
  onKBChange(name: string): void;
  /** Opens the KB map; absent (an older server without the route) or one KB hides the entry. */
  onOpenKBMap?(): void;
  onThemeChange(theme: Theme): void;
  onOpenPalette(): void;
  /** The brand leads back to the atlas: the whole graph (All), nothing selected. */
  onHome?(): void;
  onOpenNav?(): void;
  onOpenInspector?(): void;
  /** The live revision tick (D337): the sync indicator refetches when it moves. */
  live?: number;
}

const THEME_ICON: Record<Theme, IconName> = {
  dark: "moon",
  light: "sun",
  system: "auto",
};

/** The palette shortcut as the platform writes it: Command on a Mac (the handler accepts both), Ctrl elsewhere. */
export function shortcutHint(platform: string = typeof navigator === "undefined" ? "" : navigator.platform): string {
  return /^(Mac|iPhone|iPad|iPod)/i.test(platform) ? "⌘K" : "Ctrl K";
}

export function TopBar({
  kbs,
  activeKB,
  theme,
  offline,
  narrow = false,
  hasSelection = false,
  onKBChange,
  onOpenKBMap,
  onThemeChange,
  onOpenPalette,
  onHome,
  onOpenNav,
  onOpenInspector,
  live = 0,
}: Props) {
  const nextTheme: Record<Theme, Theme> = { system: "light", light: "dark", dark: "system" };
  // On the Pages build the session reads the live demo or, when it does not
  // answer, the exported snapshot (D800); the badge says which.
  const [source, setSource] = useState<Source | null>(null);
  // A branding plugin's logo, shown before the Cartographer mark (the Atlas branding decision); null leaves the bar as it was.
  const logo = useBranding();
  useEffect(() => {
    if (STATIC_MODE && LIVE_ORIGIN) void resolveSource().then(setSource);
  }, []);

  return (
    <header className="topbar">
      {narrow && (
        <button
          type="button"
          className="button button--icon"
          onClick={onOpenNav}
          aria-label="Open navigation"
          aria-haspopup="dialog"
        >
          <Icon name="list" />
        </button>
      )}
      <button type="button" className="topbar__brand" onClick={onHome} aria-label="Cartographer — back to the atlas, all Maps">
        {logo && (
          <>
            <img className="topbar__logo topbar__logo--light" src={logo.light} alt={logo.company} />
            <img className="topbar__logo topbar__logo--dark" src={logo.dark} alt={logo.company} />
          </>
        )}
        {/* The brand's master SVGs (docs/brand, D232), one per theme; CSS shows
            the one for the resolved theme, so a switch never waits on a load. */}
        <img
          className="topbar__mark topbar__mark--light"
          src={`${import.meta.env.BASE_URL}brand/coordinate-pine.svg`}
          alt=""
          width={28}
          height={28}
        />
        <img
          className="topbar__mark topbar__mark--dark"
          src={`${import.meta.env.BASE_URL}brand/coordinate-sage.svg`}
          alt=""
          width={28}
          height={28}
        />
        <span className="topbar__name">Cartographer</span>
      </button>

      {kbs.length > 0 && (
        <KBPicker kbs={kbs} activeKB={activeKB} onChange={onKBChange} />
      )}
      {kbs.length > 1 && onOpenKBMap && (
        <button type="button" className="button topbar__kbmap" onClick={onOpenKBMap}>
          <span className="topbar__kbmap-icon" aria-hidden="true">
            <Icon name="maps" />
          </span>
          <span className="topbar__kbmap-text">KB map</span>
        </button>
      )}

      <button type="button" className="topbar__search field" onClick={onOpenPalette} aria-label="Search concepts">
        <Icon name="search" size={16} />
        <span className="field__placeholder">Search concepts</span>
        <kbd className="kbd">{shortcutHint()}</kbd>
      </button>

      <div className="topbar__end">
        {narrow && hasSelection && (
          <button
            type="button"
            className="button button--icon"
            onClick={onOpenInspector}
            aria-label="Open inspector"
            aria-haspopup="dialog"
          >
            <Icon name="info" />
          </button>
        )}
        {/* Whether the selected KB is all on its remote (plan 1092). A snapshot says
            nothing about a remote, so the static build draws none. */}
        {activeKB && !STATIC_MODE && <SyncIndicator kb={activeKB} live={live} />}
        {/* Being connected is the normal state and says nothing: the status
            takes room only when the server is unreachable. The live region
            stays mounted so the change is still announced. */}
        <span
          className={`topbar__status topbar__status--${offline ? "offline" : "online"}`}
          role="status"
          hidden={!offline}
        >
          <span aria-hidden="true">●</span>
          <span className="topbar__status-text">{offline ? "Disconnected" : "Connected"}</span>
        </span>
        {/* The public demo (D745) is a snapshot with no server: say so, and
            point the visitor at what they would install. */}
        {STATIC_MODE && (
          <a className="topbar__demo" href="https://github.com/BeppeTemp/cartographer#install">
            {source === "live"
              ? "Live demo"
              : source === "snapshot"
                ? "Snapshot: the live demo is unavailable"
                : "Demo snapshot"}{" "}
            · Get Cartographer
          </a>
        )}
        <button
          type="button"
          className="topbar__control topbar__control--icon"
          onClick={() => onThemeChange(nextTheme[theme])}
          aria-label={`Theme: ${theme}. Switch to ${nextTheme[theme]}.`}
          title={`Theme: ${theme}`}
        >
          <Icon name={THEME_ICON[theme]} />
        </button>
      </div>
    </header>
  );
}

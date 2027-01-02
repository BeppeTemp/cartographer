package tray

import (
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/BeppeTemp/cartographer/internal/client"
)

// Action is a menu entry the user chose.
type Action int

const (
	ActionOpenAtlas Action = iota
	ActionRestart
	ActionOpenLog
	ActionQuit
)

// ActionMenuOpened is not a menu entry: a UI reports it through onAction when
// the user is about to see the menu (macOS: the menu is opening; Windows: the
// icon was clicked or the pointer is over it), so the caller can refresh what
// the menu shows. It sits in no MenuItem, Actions.Handle ignores it and onAction
// must return at once, as for any action; it may arrive many times in a row.
const ActionMenuOpened Action = -1

// ActionOpenKB is the first of the actions that open one KB in the Atlas:
// ActionOpenKB+i opens the i-th KB of the snapshot the menu was built from.
const ActionOpenKB Action = 100

// Menu carries the text of the fixed menu entries, so both platforms say the
// same words.
type Menu struct {
	OpenAtlas string
	Restart   string
	OpenLog   string
	Quit      string
}

// DefaultMenu is the English menu.
func DefaultMenu() Menu {
	return Menu{OpenAtlas: "Open Atlas", Restart: "Restart Service", OpenLog: "Open Log", Quit: "Quit"}
}

// UI is one platform's notification-area or menu-bar implementation. Run blocks
// until the user quits, the UI fails, or updates is closed (the process was
// asked to stop: Run must then tear its icon down and return), applies each snapshot received on
// updates and calls onAction for each chosen entry. Every call into the OS
// toolkit must stay on the thread that owns it: updates cross over through the
// channel, never by calling the toolkit from the poll goroutine. onAction is
// called on the UI thread and must return promptly; long work (a restart) runs
// in its own goroutine.
type UI interface {
	Run(menu Menu, updates <-chan Snapshot, onAction func(Action)) error
}

// StatusLine is the one-line summary of a snapshot, one line because a tooltip
// holds one: the Windows tooltip, and on macOS the accessibility label of the
// icon's button, which carries no tooltip (macUI.apply says why). The menu does
// not repeat it: InfoItems says the same facts, one row each.
func StatusLine(s Snapshot) string {
	if s.Restarting {
		return "restarting…"
	}
	if !s.Checked {
		return "checking…"
	}
	client := s.Mode == ModeClient
	switch s.State {
	case StateStopped:
		if client && s.Rejected {
			return s.serverName() + ": token rejected — run cartographer reconnect"
		}
		if s.Foreign != "" {
			return "another program answers on " + s.Foreign
		}
		if client {
			return s.serverName() + ": unreachable"
		}
		return "stopped"
	case StateStarting:
		if client {
			return s.serverName() + ": starting…"
		}
		return "starting…"
	case StateNotInstalled:
		return "not installed"
	}
	parts := []string{"Cartographer"}
	if client {
		parts[0] = s.serverName()
	}
	if s.Version != "" {
		parts[0] += " " + s.Version
	}
	if s.NotReady && s.KBCount == 0 {
		parts = append(parts, "no KB mounted")
	} else if s.KBCount >= 0 {
		noun := "KBs"
		if s.KBCount == 1 {
			noun = "KB"
		}
		parts = append(parts, fmt.Sprintf("%d %s", s.KBCount, noun))
	}
	// Before the update and push parts: the Windows tooltip cuts the end.
	if s.SurveyorKBs == 1 {
		parts = append(parts, "Surveyor not working on "+s.SurveyorKB)
	} else if s.SurveyorKBs > 1 {
		parts = append(parts, fmt.Sprintf("Surveyor not working on %d KBs", s.SurveyorKBs))
	}
	if s.LatestVersion != "" {
		parts = append(parts, "update available: "+withV(s.LatestVersion))
	}
	if s.NotReady && s.KBCount != 0 {
		parts = append(parts, "not ready")
	}
	if s.PushLagKBs > 0 {
		parts = append(parts, pushLagText(s.PushLagKBs))
	}
	if s.TokenMissing {
		parts = append(parts, "token not available")
	}
	if s.NotReady {
		return strings.Join(parts, " · ")
	}
	return strings.Join(parts, " — ")
}

// serverName is how the status line names the client's server.
func (s Snapshot) serverName() string {
	if s.Server == "" {
		return "server"
	}
	return s.Server
}

// MenuItem is one row of the popup menu, in display order.
type MenuItem struct {
	Action    Action
	Text      string
	Enabled   bool
	Separator bool
	// Status marks an information row: no action. Header and Section say
	// which kind; neither is a plain line.
	Status  bool
	Header  bool // the server's state: Text, then Detail on a second line
	Section bool // the title of a group of rows
	// Detail is the header's second line.
	Detail string
	// Badge is a row's status, shown at its right edge in its Tone.
	Badge string
	// Children is a submenu: the row opens it instead of acting.
	Children []MenuItem
	// Tone is the colour of the row's status dot on a platform that draws
	// one. A platform that cannot ignores it: the text says everything.
	Tone Tone
}

// Tone is the state a row's Badge shows, which a platform maps to a colour.
type Tone int

const (
	ToneNone   Tone = iota
	ToneOK          // running, in sync
	ToneBusy        // starting, restarting, out of sync
	ToneDown        // stopped
	ToneIdle        // not installed, not checked
	ToneUpdate      // a newer release exists
)

// pushLagText is "1 KB not pushed" / "3 KBs not pushed".
func pushLagText(n int) string {
	if n == 1 {
		return "1 KB not pushed"
	}
	return fmt.Sprintf("%d KBs not pushed", n)
}

func withV(v string) string {
	if v == "" || v == "dev" || strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}

// InfoItems are the rows above the actions: the server's state with its
// version, KBs and address, a newer release, and the connected agent clients.
// The one-line StatusLine stays for the Windows tooltip and the macOS
// accessibility label; the facts only it carried — a rejected token, another
// program answering on an address, no KB mounted, the state before the first
// probe — have a row or a badge here too, so nothing is lost where no line is
// shown.
func InfoItems(s Snapshot) []MenuItem {
	head := MenuItem{Status: true, Header: true, Text: "Cartographer", Badge: "Running", Tone: ToneOK}
	switch {
	case s.Restarting:
		head.Badge, head.Tone = "Restarting…", ToneBusy
	case !s.Checked:
		// The line reads "checking…" before the first probe; the badge says
		// it too, not the zero Snapshot's "Stopped".
		head.Badge, head.Tone = "Checking…", ToneIdle
	case s.State == StateStarting:
		head.Badge, head.Tone = "Starting…", ToneBusy
	case s.NotReady:
		head.Badge, head.Tone = "Not ready", ToneBusy
	case s.State == StateStopped:
		head.Badge, head.Tone = "Stopped", ToneDown
		if s.Foreign != "" {
			head.Badge = "Port in use"
		}
		if s.Mode == ModeClient && s.Foreign == "" {
			head.Badge = "Unreachable"
			if s.Rejected {
				head.Badge = "Token rejected"
			}
		}
	case s.State == StateNotInstalled:
		head.Badge, head.Tone = "Not installed", ToneIdle
	}
	var detail []string
	if s.Version != "" {
		detail = append(detail, withV(s.Version))
	}
	if u, err := url.Parse(s.UIURL); err == nil && u.Host != "" && s.State != StateNotInstalled {
		detail = append(detail, u.Host)
	}
	head.Detail = strings.Join(detail, " · ")
	items := append([]MenuItem{head}, surveyorItems(s)...)
	// The facts the status line carries and no row said: a client whose token
	// was refused, the address another program answers on, and a server that
	// answers with nothing mounted.
	if s.Mode == ModeClient && s.Rejected && s.State == StateStopped {
		items = append(items, MenuItem{Status: true, Text: "Run `cartographer reconnect` to renew the token", Tone: ToneIdle})
	}
	if s.State == StateStopped && s.Foreign != "" {
		items = append(items, MenuItem{Status: true, Text: "Another program answers on " + s.Foreign, Tone: ToneDown})
	}
	if s.NotReady && s.KBCount == 0 {
		items = append(items, MenuItem{Status: true, Text: "No KB mounted", Tone: ToneIdle})
	}
	if s.TokenMissing {
		items = append(items, MenuItem{Status: true, Text: "Token not available", Tone: ToneIdle})
	}
	if s.PushLagKBs > 0 {
		items = append(items, MenuItem{Status: true, Text: "Commits not pushed", Badge: pushLagText(s.PushLagKBs), Tone: ToneBusy})
	}
	if s.Upgraded {
		items = append(items, MenuItem{Status: true, Text: UpgradedText, Tone: ToneUpdate})
	}
	if s.LatestVersion != "" {
		items = append(items, MenuItem{Status: true, Text: "Update available", Badge: withV(s.LatestVersion), Tone: ToneUpdate})
	}
	if s.Agents.Known {
		noAccess, approval := false, false
		items = append(items, MenuItem{Separator: true}, MenuItem{Status: true, Section: true, Text: "Agents"})
		if s.Agents.N == 0 {
			items = append(items, MenuItem{Status: true, Text: "None connected"})
		}
		for _, r := range s.Agents.Rows[:min(s.Agents.N, MaxAgents)] {
			it := MenuItem{Status: true, Text: r.Name, Badge: "Not checked", Tone: ToneIdle}
			switch r.Sync {
			case SyncOK:
				it.Badge, it.Tone = "In sync", ToneOK
			case SyncDrift:
				it.Badge, it.Tone = "Out of sync", ToneBusy
			case SyncApproval:
				it.Badge, it.Tone = "Approval pending", ToneBusy
			case SyncNoAccess:
				it.Badge, it.Tone = "No access", ToneIdle
			}
			noAccess = noAccess || r.Sync == SyncNoAccess
			approval = approval || r.Sync == SyncApproval
			items = append(items, it)
		}
		if noAccess {
			items = append(items, MenuItem{Status: true, Text: noAccessHint(runtime.GOOS), Tone: ToneIdle})
		}
		if approval {
			items = append(items, MenuItem{Status: true, Text: "Run `cartographer approve` to apply the pending artifacts", Tone: ToneIdle})
		}
	}
	if kbs := s.KBs(); len(kbs) > 0 {
		sub := make([]MenuItem, len(kbs))
		for i, name := range kbs {
			sub[i] = MenuItem{Action: ActionOpenKB + Action(i), Text: name, Enabled: s.UIURL != ""}
		}
		items = append(items, MenuItem{Separator: true},
			MenuItem{Text: fmt.Sprintf("Knowledge Bases (%d)", len(kbs)), Enabled: true, Children: sub})
	}
	return items
}

// surveyorItems are the rows of a failing Surveyor: the KB failing for
// longest, what to do about it and how many other KBs there are.
func surveyorItems(s Snapshot) []MenuItem {
	if s.SurveyorKBs == 0 {
		return nil
	}
	h := client.HealthSurveyor{Code: s.SurveyorCode}
	if s.SurveyorSince != 0 {
		h.Since = time.Unix(s.SurveyorSince, 0).UTC().Format(time.RFC3339)
	}
	items := []MenuItem{
		{Status: true, Text: "Surveyor on " + s.SurveyorKB, Badge: h.Label(), Tone: ToneBusy},
		{Status: true, Text: h.Sentence(), Tone: ToneIdle},
	}
	if more := s.SurveyorKBs - 1; more > 0 {
		noun := "KBs"
		if more == 1 {
			noun = "KB"
		}
		items = append(items, MenuItem{Status: true, Text: fmt.Sprintf("and %d more %s", more, noun), Tone: ToneIdle})
	}
	return items
}

// PlainLines is how a platform that draws text only shows an information
// row: the badge after a dash, the header's detail on a line of its own.
func PlainLines(it MenuItem) []string {
	line := it.Text
	if it.Badge != "" {
		line += " — " + it.Badge
	}
	if it.Detail != "" {
		return []string{line, it.Detail}
	}
	return []string{line}
}

// MenuItems is the menu a snapshot calls for: the information rows, then the
// actions. Atlas needs a URL, Restart needs an installed service that is not
// already restarting, Open Log needs a path. In client mode there is no
// service and no local log: those two rows are not shown at all.
func MenuItems(m Menu, s Snapshot) []MenuItem {
	if s.Mode == ModeClient {
		return append(InfoItems(s),
			MenuItem{Separator: true},
			MenuItem{Action: ActionOpenAtlas, Text: m.OpenAtlas, Enabled: s.UIURL != ""},
			MenuItem{Separator: true},
			MenuItem{Action: ActionQuit, Text: m.Quit, Enabled: true},
		)
	}
	return append(InfoItems(s),
		MenuItem{Separator: true},
		MenuItem{Action: ActionOpenAtlas, Text: m.OpenAtlas, Enabled: s.UIURL != ""},
		MenuItem{Action: ActionRestart, Text: m.Restart, Enabled: s.Installed && !s.Restarting},
		MenuItem{Action: ActionOpenLog, Text: m.OpenLog, Enabled: s.LogPath != ""},
		MenuItem{Separator: true},
		MenuItem{Action: ActionQuit, Text: m.Quit, Enabled: true},
	)
}

// truncateUTF16 cuts s to at most max UTF-16 code units without splitting a
// surrogate pair (the Windows tooltip holds 127 units).
func truncateUTF16(s string, max int) string {
	n := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if w < 0 {
			w = 1 // an invalid rune encodes as U+FFFD, one unit
		}
		if n+w > max {
			return s[:i]
		}
		n += w
	}
	return s
}

// menuCommandBase offsets action ids so they are never 0 (a dismissed menu).
const menuCommandBase = 100

// CommandID is the id a popup menu reports for the row: 0 for information
// rows, separators and submenu parents (they act on nothing and must not alias
// Action 0).
func (it MenuItem) CommandID() int {
	if it.Status || it.Separator || it.Children != nil {
		return 0
	}
	return menuCommandBase + int(it.Action)
}

// refillOpenMenu says whether a snapshot that arrives while the menu shows
// redraws it. Only a change of the Agents rows does: that is why a menu is
// refilled live (the read the opening asked for ends after it opened). Any
// other change waits for the next opening, because removing the items closes a
// KB submenu the user has open.
func refillOpenMenu(open bool, prev, next Snapshot) bool {
	return open && prev.Agents != next.Agents
}

// noAccessHint says how to let the tray read a bound workspace (#2216).
func noAccessHint(goos string) string {
	if goos == "darwin" {
		return "No access: System Settings → Privacy & Security → Files and Folders (or Full Disk Access)"
	}
	return "No access to a bound workspace: grant this process read access to it"
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/service"
	"github.com/BeppeTemp/cartographer/internal/tray"
)

// trayGOOS is the platform cmdTray checks; a package var so a test can ask for
// an unsupported one without cross-compiling.
var trayGOOS = runtime.GOOS

const (
	trayHandRunNote = "A tray run by hand lasts as long as its terminal; to keep it, run `cartographer service tray install` from the desktop session."
	trayHandRunHint = "tray: running in this terminal, so it ends when the terminal closes; to keep it, run `cartographer service tray install` from the desktop session"
)

// trayAttachedFn reports a hand-run tray: stdin and stderr are both a terminal.
// A var so a test forces it; launchd gives the tray /dev/null and no console.
var trayAttachedFn = func() bool {
	return isTerminal(os.Stdin.Fd()) && isTerminal(os.Stderr.Fd())
}

// trayTerminalHint is the one stderr line of a hand-run tray, "" otherwise.
func trayTerminalHint(logFile string) string {
	if logFile == "" && trayAttachedFn() {
		return trayHandRunHint
	}
	return ""
}

// cmdTray runs the status icon: a separate process from `serve` (D1482), so it
// stays visible, shown stopped, when the server is down and can restart it. It reads
// /health and acts only through service.Manager and the OS "open".
func cmdTray(args []string) int {
	fs := flag.NewFlagSet("tray", flag.ExitOnError)
	logFile := fs.String("log-file", "", "Append the tray's log to this file (a Scheduled Task has nowhere else to put it)")
	interval := fs.Duration("interval", tray.DefaultInterval, "How often the server is probed (minimum 1s)")
	configFlag := fs.String("config", "", "Local server config YAML (default: discovered from the installed service definition, else the standard path); passing it forces the local server, never the client config's")
	// Help is a success on every platform, so it comes before the platform check.
	if hasHelpFlag(args) {
		fmt.Fprintln(os.Stdout, "usage: cartographer tray [--log-file <path>] [--interval <duration>] [--config <path>]   (Windows and macOS only)")
		fmt.Fprintln(os.Stdout, trayHandRunNote)
		fs.SetOutput(os.Stdout)
		fs.PrintDefaults()
		return 0
	}
	// Before anything touches a file: there is no tray to run elsewhere.
	if trayGOOS != "windows" && trayGOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "Error: cartographer tray is supported on Windows and macOS only")
		return exitStatusError
	}
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}
	if *interval < tray.MinInterval {
		fmt.Fprintf(os.Stderr, "Error: --interval must be at least %s\n", tray.MinInterval)
		return exitStatusError
	}

	// Before the log is opened and the first poll runs: a second tray on macOS
	// exits 0 without a line in the shared log.
	release, second := tray.SingleInstance()
	defer release()
	if second {
		return 0
	}

	// Before the log is redirected: the line goes to the terminal that holds the
	// tray. The LaunchAgent has no terminal and the Scheduled Task passes
	// --log-file, so neither prints it.
	if h := trayTerminalHint(*logFile); h != "" {
		fmt.Fprintln(os.Stderr, h)
	}
	if *logFile != "" {
		f, err := redirectServerLog(*logFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitStatusError
		}
		defer f.Close()
		detachOwnConsole() // the tray task's console window (D1479)
	}
	var exeWatch *tray.ExeWatch
	if exe, err := os.Executable(); err == nil {
		log.Printf("tray: started from %s", exe) // the first line of tray.log: the file exists once the tray ran
		if w, err := tray.NewExeWatch(exe, log.Printf); err == nil {
			exeWatch = w
		}
	}

	ui, err := tray.NewUI()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}

	m := service.NewManager()
	statusFn := trayStatusFn(m, *configFlag)
	logf := log.Printf
	actions := tray.NewActions(m, logf)
	deps := tray.NewDeps(statusFn, trayServerLogPath())
	deps.Busy = actions.Busy
	deps.Agents = newAgentsReader(logf)
	deps.Client = trayClientTarget
	deps.ForceLocal = trayConfigPassed(fs) // a hand use: the local server, as before
	deps.Logf = logf
	if exeWatch != nil {
		deps.ExeChanged = exeWatch.Changed
		deps.OnUpgrade = trayUpgradeHook(trayGOOS)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runTray(ctx, ui, deps, *interval, actions)
}

// trayUpgradeHook is the Deps.OnUpgrade of a tray whose executable was
// replaced: exit (true) only where the service manager relaunches a tray that
// exits non-zero; nil elsewhere, where the menu shows a row instead.
func trayUpgradeHook(goos string) func() bool {
	if !tray.RelaunchesOnFailure(goos) {
		return nil
	}
	return func() bool { return true }
}

// trayStatusFn is the tray's view of the service on every tick: the light
// Manager.TrayView, which runs no scheduler command (a PowerShell or launchctl
// start every 5 s is what it replaced) and no /health probe, the tray probes
// that itself.
func trayStatusFn(m *service.Manager, configFlag string) func() (service.Status, error) {
	return func() (service.Status, error) { return m.TrayView(configFlag) }
}

// runTray polls until ctx ends or the UI returns. A signal only cancels ctx, so
// once the poll loop has ended the updates channel is closed: that is what makes
// ui.Run return (the contract on tray.UI), and the icon goes away.
func runTray(ctx context.Context, ui tray.UI, deps tray.Deps, interval time.Duration, actions *tray.Actions) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates, emit, closeUpdates := tray.Latest()
	// The menu opening asks for fresh agent rows (the UI reports
	// tray.ActionMenuOpened); the send never blocks the UI thread, and a pending
	// request already says it.
	requests := make(chan struct{}, 1)
	deps.AgentRequests = requests
	onAction := func(a tray.Action) {
		if a == tray.ActionMenuOpened {
			select {
			case requests <- struct{}{}:
			default:
			}
			return
		}
		actions.Handle(a)
	}
	var upgraded atomic.Bool
	if inner := deps.OnUpgrade; inner != nil {
		deps.OnUpgrade = func() bool {
			upgraded.Store(inner())
			return upgraded.Load()
		}
	}
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		var last *tray.Snapshot
		tray.Run(ctx, deps, interval, func(s tray.Snapshot) {
			actions.Observe(s)
			logTransition(deps.Logf, &last, s)
			emit(s)
		})
		closeUpdates()
	}()

	err := ui.Run(tray.DefaultMenu(), updates, onAction)
	cancel() // the user quit: stop polling
	<-pollDone
	actions.Wait()
	if upgraded.Load() {
		return exitStatusError // launchd's KeepAlive relaunches the tray on the new binary
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	return 0
}

// logTransition writes one tray-log line when the state or the version of the
// snapshots changes, so a menu that stays on its placeholder is told apart from
// a poll that sees nothing (#2183). State and version only: no path, no token.
func logTransition(logf func(string, ...any), last **tray.Snapshot, s tray.Snapshot) {
	if logf == nil || (*last != nil && (*last).State == s.State && (*last).Version == s.Version) {
		*last = &s
		return
	}
	*last = &s
	logf("tray: state %v version %q", s.State, s.Version)
}

// trayServerLogPath is the log "Open log" shows: the server's, per platform.
func trayServerLogPath() string {
	var p string
	var err error
	switch trayGOOS {
	case "windows":
		p, err = service.WindowsLogPath()
	case "darwin":
		p, err = service.LaunchdLogPath()
	}
	if err != nil {
		return ""
	}
	return p
}

// trayAgents is the agent-client rows of the menu: what `cartographer status`
// reports, read without the service part (the tray probes that itself). The
// poll loop calls it at start, every tray.AgentsInterval, when the server comes
// back and when the menu opens.
func trayAgents() tray.Agents { return trayAgentsLogged(nil) }

func trayAgentsLogged(onSnapshot func(statusSnapshot)) tray.Agents {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return tray.Agents{}
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || len(cfg.Agents) == 0 {
		return tray.Agents{Known: err == nil}
	}
	snap := snapshotForConfig(dir, cfg, false)
	if onSnapshot != nil {
		onSnapshot(snap)
	}
	return agentRows(snap)
}

// agentStateLog remembers each provider's last row state, so a change is logged
// once (#2356): the Agents row can say "Out of sync" while `status` says in
// sync, and the log is what tells the candidate causes apart afterwards.
type agentStateLog struct {
	mu   sync.Mutex
	last map[string]string
}

// newAgentsReader is deps.Agents: trayAgents plus one log line per state change.
func newAgentsReader(logf func(string, ...any)) func() tray.Agents {
	l := &agentStateLog{last: map[string]string{}}
	return func() tray.Agents {
		return trayAgentsLogged(func(s statusSnapshot) { l.observe(logf, s) })
	}
}

var queryRE = regexp.MustCompile(`\?[^\s,]*`)

// observe logs `tray: agent <provider> <old> -> <new>: <first reason>` for each
// connected provider whose state differs from the last read (the first read
// counts, old "none"). The reason is the status snapshot's own text, with $HOME
// shown as "~" and any URL query dropped; no token is ever in it.
func (l *agentStateLog) observe(logf func(string, ...any), s statusSnapshot) {
	if logf == nil {
		return
	}
	home, _ := os.UserHomeDir()
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[string]bool{}
	for _, p := range s.Providers {
		if !p.Connected {
			continue
		}
		seen[p.Name] = true
		state := trayAgentState(p)
		old, had := l.last[p.Name]
		l.last[p.Name] = state
		if had && old == state {
			continue
		}
		if !had {
			old = "none"
		}
		line := fmt.Sprintf("tray: agent %s %s -> %s", p.Name, old, state)
		if r := firstDriftReason(p); r != "" {
			if home != "" {
				r = strings.ReplaceAll(r, home, "~")
			}
			line += ": " + queryRE.ReplaceAllString(r, "?")
		}
		logf("%s", line)
	}
	for name := range l.last {
		if !seen[name] {
			delete(l.last, name)
		}
	}
}

// trayAgentState is the row's state as a log word.
func trayAgentState(p providerStatus) string {
	switch trayAgentRow(p).Sync {
	case tray.SyncOK:
		return "in_sync"
	case tray.SyncDrift:
		return "drift"
	case tray.SyncApproval:
		return "approval_pending"
	case tray.SyncNoAccess:
		return "no_access"
	}
	return "unknown"
}

// firstDriftReason is the first thing that makes the provider drift: a reason
// of the snapshot, else the first diverged entry's detail (the bridge command
// case) or its kind and name.
func firstDriftReason(p providerStatus) string {
	if len(p.DriftReason) > 0 {
		return p.DriftReason[0]
	}
	if len(p.Diverged) > 0 {
		d := p.Diverged[0]
		if d.Detail != "" {
			return d.Detail
		}
		return d.Kind + " " + d.Name + " " + d.Trust
	}
	return ""
}

// agentRows is the one place a status snapshot becomes the menu's rows: the
// connected providers, in the snapshot's order, up to tray.MaxAgents.
func agentRows(s statusSnapshot) tray.Agents {
	a := tray.Agents{Known: true}
	for _, p := range s.Providers {
		if !p.Connected || a.N == tray.MaxAgents {
			continue
		}
		a.Rows[a.N] = trayAgentRow(p)
		a.N++
	}
	return a
}

// trayConfigPassed reports whether --config was given explicitly: the tray then
// follows that local server config and never the client config's server.
func trayConfigPassed(fs *flag.FlagSet) bool {
	passed := false
	fs.Visit(func(f *flag.Flag) { passed = passed || f.Name == "config" })
	return passed
}

// trayClientTarget is the server of the client config, read on every tick (two
// small files, so a connect to another server is followed without restarting
// the tray). No client config file → Present false and the tray stays local; a
// file that cannot be parsed is an error, for the poll loop to keep the last
// good target. The token is resolved as sync does (literal, ${NAME}, then the
// private token file, which is what a tray started by launchd or the Task
// Scheduler can read).
func trayClientTarget() (tray.ClientTarget, error) {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return tray.ClientTarget{}, err
	}
	cfg, err := clientconfig.Load(dir)
	if errors.Is(err, os.ErrNotExist) {
		return tray.ClientTarget{}, nil
	}
	if err != nil {
		return tray.ClientTarget{}, err
	}
	target := trayTargetOf(cfg)
	if names := cfg.ServerNames(); len(names) > 1 {
		for _, name := range names[1:] {
			view, err := cfg.ForServer(name)
			if err != nil {
				return tray.ClientTarget{}, err
			}
			target.Others = append(target.Others, trayTargetOf(view))
		}
	}
	return target, nil
}

// trayTargetOf is one server's URL with its own token and TLS rules.
func trayTargetOf(cfg *clientconfig.Config) tray.ClientTarget {
	return tray.ClientTarget{
		Present:           true,
		ServerURL:         cfg.ServerURL,
		Token:             resolveToken(cfg),
		AllowInsecureHTTP: cfg.InsecureHTTPAllowed(),
		Auth:              cfg.Auth,
	}
}

// trayAgentRow maps one provider of the status snapshot. Only "in_sync" and
// "drift" are judgements (drift is told apart from a pending approval and from
// a workspace the process cannot read, #2216); every other state ("unknown" when the server, the
// manifests or the lockfile could not be read) is Not checked.
func trayAgentRow(p providerStatus) tray.AgentRow {
	row := tray.AgentRow{Name: p.Name}
	if d, ok := configurator.Lookup(configurator.Provider(p.Name)); ok && d.DisplayName != "" {
		row.Name = d.DisplayName
	}
	switch p.State {
	case "in_sync":
		row.Sync = tray.SyncOK
	case "drift":
		// Typed fields of the snapshot, never its text (#2216).
		switch {
		case len(p.NoAccess) > 0:
			row.Sync = tray.SyncNoAccess
		case p.ApprovalPending:
			row.Sync = tray.SyncApproval
		default:
			row.Sync = tray.SyncDrift
		}
	}
	return row
}

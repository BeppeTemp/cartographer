package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// Exit codes for `cartographer service status`, systemctl-like: 0 running,
// 3 installed but stopped, 4 not installed. Other subcommands (install,
// uninstall, start, stop, restart) use 0 on success, 2 on error.
const (
	exitStatusRunning      = 0
	exitStatusError        = 2
	exitStatusStopped      = 3
	exitStatusNotInstalled = 4
)

// serviceRestartFn/serviceReplaceFn are indirected through package-level vars
// so cmdServiceRestart's dispatch (plain restart vs --wait's graceful,
// version-gated replacement) is testable without a real launchctl/systemctl/task
// scheduler or a live /health endpoint.
var (
	serviceRestartFn = func() error { return service.NewManager().Restart() }
	// serviceVerifyFn waits for /health after a plain restart (#2177).
	serviceVerifyFn  = func(opts service.ReplaceOptions) error { return service.NewManager().VerifyServing(opts) }
	serviceReplaceFn = func(opts service.ReplaceOptions) error { return service.NewManager().Replace(opts) }
)

// cmdService manages the cartographer MCP server as a native per-user
// service: launchd on macOS, a systemd user unit on Linux, a Scheduled Task on
// Windows (D217).
func cmdService(args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		printServiceUsage(os.Stdout)
		return 0
	}
	target, rest := splitPositional(args, "")
	if code, done := maybeDelegateToWsl(target, rest); done {
		return code
	}

	switch target {
	case "install":
		return cmdServiceInstall(rest)
	case "uninstall":
		return cmdServiceUninstall(rest)
	case "start":
		return cmdServiceStart(rest)
	case "stop":
		return cmdServiceStop(rest)
	case "restart":
		return cmdServiceRestart(rest)
	case "status":
		return cmdServiceStatus(rest)
	case "ensure":
		return cmdServiceEnsure(rest)
	case "sync-timer":
		return cmdServiceSyncTimer(rest)
	case "tray":
		return cmdServiceTray(rest)
	default:
		fmt.Fprintln(os.Stderr, "Error: service action required")
		printServiceUsage(os.Stderr)
		return exitStatusError
	}
}

func printServiceUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: cartographer service <install|uninstall|start|stop|restart|status> [flags]")
	fmt.Fprintln(w, "       cartographer service install --config-only   (no service manager: write the config and data dir only)")
	fmt.Fprintln(w, "       cartographer service install --wsl [<distro>]   (Windows: the server runs in WSL; the server verbs then act on it)")
	fmt.Fprintln(w, "       cartographer service sync-timer <install|uninstall|status> [--interval <duration>]")
	fmt.Fprintln(w, "       cartographer service tray <install|uninstall|status>")
	fmt.Fprintln(w, "       cartographer service ensure --config <file> [--log-file <file>]   (used by the cron entries)")
	fmt.Fprintln(w, "       (service install also starts the status icon at logon; --no-tray skips it)")
	// Naming the three implementations is not trivia: it is what tells an
	// operator which tool to look with when they want to see the service
	// outside Cartographer — launchctl, systemctl, or the Task Scheduler.
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "The service is per-user and native: a launchd agent on macOS, a systemd user unit")
	fmt.Fprintln(w, "on Linux (cron where there is no systemd), a Scheduled Task on Windows. None of them needs")
	fmt.Fprintln(w, "administrator rights.")
}

// syncTimerFns are indirected so the dispatch is testable without a real
// launchctl/systemctl/PowerShell.
var (
	syncTimerInstallFn        = func(interval time.Duration) error { return service.NewManager().InstallSyncTimer(interval) }
	removeLegacyDoctorTimerFn = func() (bool, error) { return service.NewManager().RemoveLegacyDoctorTimer() }
	syncTimerUninstallFn      = func() error { return service.NewManager().UninstallSyncTimer() }
	syncTimerStatusFn         = func() (service.SyncTimerStatus, error) { return service.NewManager().SyncTimerStatus() }
)

// cmdServiceSyncTimer manages the scheduled client sync (D140): the supported
// trigger for providers with no reliable session hook. Since D325 `setup` and
// `connect` install it themselves when a connected client needs it, showing it
// in the plan first; `uninstall` here is the explicit opt-out, remembered in
// the client config so connect does not bring it back, and `install` clears
// that opt-out.
func cmdServiceSyncTimer(args []string) int {
	if hasHelpFlag(args) {
		printServiceUsage(os.Stdout)
		return 0
	}
	action, rest := splitPositional(args, "")
	switch action {
	case "install":
		fs := flag.NewFlagSet("service sync-timer install", flag.ExitOnError)
		interval := fs.Duration("interval", service.DefaultSyncInterval, "How often to run 'cartographer sync'")
		if code := noExtraArgs(fs, rest); code != 0 {
			return code
		}
		if err := service.CheckSyncInterval(*interval); err != nil {
			fmt.Fprintln(os.Stderr, "Error: --interval:", strings.TrimPrefix(err.Error(), "service: "))
			return exitStatusError
		}
		if err := syncTimerInstallFn(*interval); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitStatusError
		}
		fmt.Printf("sync timer installed (every %s)\n", *interval)
		setSyncTimerOptOut(false)
		// The timer passes no flag: an MCP descriptor still needs the approval an
		// unattended job cannot give (D906).
		fmt.Println("it runs `cartographer sync`; an MCP descriptor, a hook or an executable file still needs `cartographer approve`")
		return 0
	case "uninstall":
		if err := syncTimerUninstallFn(); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitStatusError
		}
		fmt.Println("sync timer uninstalled")
		if setSyncTimerOptOut(true) {
			fmt.Println("opt-out remembered: connect will not reinstall it (reset with `cartographer service sync-timer install`)")
		}
		return 0
	case "status":
		st, err := syncTimerStatusFn()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitStatusError
		}
		if !st.Installed {
			fmt.Println("sync timer not installed (cartographer service sync-timer install)")
			return exitStatusNotInstalled
		}
		state := "installed"
		if st.Active {
			state = "active"
		}
		if st.Interval > 0 {
			fmt.Printf("sync timer %s, every %s (%s)\n", state, st.Interval, st.Path)
		} else {
			fmt.Printf("sync timer %s (%s)\n", state, st.Path)
		}
		if st.Also != "" {
			fmt.Printf("  also installed: %s (`cartographer service sync-timer install` keeps one)\n", st.Also)
		}
		if !st.Active {
			return exitStatusStopped
		}
		return exitStatusRunning
	default:
		fmt.Fprintln(os.Stderr, "Error: sync-timer action required")
		printServiceUsage(os.Stderr)
		return exitStatusError
	}
}

// setSyncTimerOptOut persists the operator's choice about the timer (D325).
// Best effort: a client config that cannot be loaded or saved leaves the timer
// itself exactly as the command made it. A missing config file is created only
// to record an opt-out; clearing one never creates it. Reports whether the
// value was written.
func setSyncTimerOptOut(optOut bool) bool {
	return setClientOptOut(optOut, func(c *clientconfig.Config) *bool { return &c.SyncTimerOptOut })
}

// setTrayOptOut persists the operator's choice about the tray (D1482), with the
// same best-effort contract as setSyncTimerOptOut.
func setTrayOptOut(optOut bool) bool {
	return setClientOptOut(optOut, func(c *clientconfig.Config) *bool { return &c.TrayOptOut })
}

func setClientOptOut(optOut bool, field func(*clientconfig.Config) *bool) bool {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return false
	}
	release, err := lockClient(dir)
	if err != nil {
		return false
	}
	defer release()
	if _, statErr := os.Stat(clientconfig.Path(dir)); statErr != nil && !optOut {
		return false // no config to clear an opt-out in
	}
	cfg, err := clientconfig.LoadOrDefault(dir)
	if err != nil {
		return false
	}
	if *field(cfg) == optOut {
		return optOut
	}
	*field(cfg) = optOut
	return saveKeepingForm(os.Stderr, dir, cfg, nil) == nil && optOut
}

// realignClientConfigForInstall gives an older client config the same
// versioned backup a sync leaves, before the install rewrites it (#2808): the
// opt-out writers below save through clientconfig.Save, which renders the
// schema's comments. It takes the client lock for the realignment only and
// releases it before they take it again; best effort, an install never fails on it.
func realignClientConfigForInstall() {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return
	}
	if _, err := os.Stat(clientconfig.Path(dir)); err != nil {
		return // nothing to back up
	}
	release, err := lockClient(dir)
	if err != nil {
		return
	}
	defer release()
	realignClientConfig(dir)
}

func cmdServiceInstall(args []string) int {
	fs := flag.NewFlagSet("service install", flag.ExitOnError)
	defaultConfig, _ := service.ConfigPath()
	configFlag := fs.String("config", defaultConfig, "Path to the generated server config YAML")
	dataFlag := fs.String("data", defaultDataDir(), "KB data directory (only used when generating a new config)")
	httpFlag := fs.String("http", defaults.DefaultListenAddress, "HTTP listen address (only used when generating a new config)")
	noTray := fs.Bool("no-tray", false, "Do not install the status icon (tray); remembered until 'service tray install'")
	configOnly := fs.Bool("config-only", false, "Write the config and create the data directory only, install nothing (for hosts with no service manager)")
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}

	passed := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { passed[f.Name] = true })

	realignClientConfigForInstall()

	m := service.NewManager()
	opts := service.InstallOptions{
		ConfigPath:   *configFlag,
		DataDir:      *dataFlag,
		HTTPAddr:     *httpFlag,
		DataExplicit: passed["data"],
		HTTPExplicit: passed["http"],
	}
	if *configOnly {
		return serviceInstallConfigOnly(m, opts)
	}
	warnings, err := m.Install(opts)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "Warning:", escapeControl(w))
	}
	if errors.Is(err, service.ErrNoServiceManager) {
		printNoServiceManager(os.Stderr, *configFlag, false)
		return exitStatusError
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	fmt.Println("service installed and started")
	installTrayWithService(*noTray)

	dataDir := *dataFlag
	if cfg, cfgErr := config.Load(*configFlag); cfgErr == nil && cfg.Data != "" {
		dataDir = cfg.Data
	}
	printNoKBHintIfEmpty(*configFlag, dataDir)

	return exitStatusRunning
}

// serviceInstallConfigOnly writes the config and creates the data directory
// exactly as Install does, installs nothing and says how to start the server.
func serviceInstallConfigOnly(m *service.Manager, opts service.InstallOptions) int {
	warnings, configPath, dataDir, err := m.PrepareConfig(opts)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "Warning:", escapeControl(w))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	logPath := "<state dir>/server.log"
	if d, err := service.StateDir(); err == nil {
		logPath = filepath.Join(d, "server.log")
	}
	fmt.Printf("config written to %s, data directory %s; no service was installed\n", configPath, dataDir)
	fmt.Println("start the server by hand and hook it into your init system:")
	fmt.Printf("  nohup cartographer serve --config %s --log-file %s &\n", configPath, logPath)
	fmt.Println("then run `cartographer setup`: it keeps a server that already answers")
	return 0
}

// cmdServiceEnsure is what the cron backend's crontab lines run: start the
// server unless it already runs or was stopped on purpose. Silent when there is
// nothing to do; the cron lines send its output to supervisor.log.
func cmdServiceEnsure(args []string) int {
	fs := flag.NewFlagSet("service ensure", flag.ExitOnError)
	configFlag := fs.String("config", "", "Path to the server config YAML")
	logFlag := fs.String("log-file", "", "Append this command's output to this file instead of stderr")
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}
	if *configFlag == "" {
		fmt.Fprintln(os.Stderr, "Error: --config is required")
		return exitStatusError
	}
	if *logFlag != "" {
		f, err := redirectServerLog(*logFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitStatusError
		}
		defer f.Close()
	}
	if err := service.NewManager().Ensure(*configFlag); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	return 0
}

// serviceUninstallFn is Manager.Uninstall behind a test seam.
var serviceUninstallFn = func(keepTray bool) error { return service.NewManager().Uninstall(keepTray) }

func cmdServiceUninstall(args []string) int {
	fs := flag.NewFlagSet("service uninstall", flag.ExitOnError)
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}

	// A tray a client still uses survives the service: with no local service
	// it shows the server of the client config (the tray decides by itself).
	keepTray := trayInUseByClient()
	if err := serviceUninstallFn(keepTray); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	fmt.Println("service uninstalled")
	if keepTray && trayInstalledFn() {
		fmt.Println("status icon kept: it now shows the server of the client config (cartographer service tray uninstall removes it)")
	}
	return exitStatusRunning
}

func cmdServiceStart(args []string) int {
	fs := flag.NewFlagSet("service start", flag.ExitOnError)
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}

	if err := service.NewManager().Start(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	fmt.Println("service started")
	return exitStatusRunning
}

func cmdServiceStop(args []string) int {
	fs := flag.NewFlagSet("service stop", flag.ExitOnError)
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}

	if err := service.NewManager().Stop(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	fmt.Println("service stopped")
	return exitStatusRunning
}

func cmdServiceRestart(args []string) int {
	fs := flag.NewFlagSet("service restart", flag.ExitOnError)
	wait := fs.Bool("wait", false, "Gracefully replace the running service (SIGTERM) and block until /health proves the installed version is serving")
	configFlag := fs.String("config", "", "Server config YAML used to verify the replacement (default: discovered from the installed service definition, else the standard path)")
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}

	if !*wait {
		if err := serviceRestartFn(); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitStatusError
		}
		// `restarted` is a claim about the process, not about the command: the job
		// can be registered and still fail to spawn (#2177).
		if err := serviceVerifyFn(service.ReplaceOptions{ConfigPath: *configFlag, ExpectedVersion: version}); err != nil {
			fmt.Fprintln(os.Stderr, "Error: service restarted, but it is not serving:", err)
			return exitStatusError
		}
		fmt.Println("service restarted")
		return exitStatusRunning
	}

	if err := serviceReplaceFn(service.ReplaceOptions{ConfigPath: *configFlag, ExpectedVersion: version}); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	fmt.Printf("service restarted and verified running version %s\n", version)
	return exitStatusRunning
}

func cmdServiceStatus(args []string) int {
	output, remaining, err := outputFlag(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}
	fs := flag.NewFlagSet("service status", flag.ExitOnError)
	configFlag := fs.String("config", "", "Server config YAML to read the http address from (default: the standard path)")
	if code := noExtraArgs(fs, remaining); code != 0 {
		return code
	}

	st, err := service.NewManager().Status(*configFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitStatusError
	}

	s := statusSnapshot{Schema: statusSchema, Client: version, State: "running", Service: newServiceSnapshot(st), ServerURL: clientServerURL()}
	skewed, served := serviceBuildSkew(st)
	s.BuildSkew = skewed
	if !st.Installed {
		s.State = "not_installed"
	} else if !st.Running {
		s.State = "stopped"
	}
	if output == "json" {
		_ = json.NewEncoder(os.Stdout).Encode(s)
	} else {
		printServiceStatus(os.Stdout, st, s.ServerURL)
		if skewed {
			fmt.Printf("build skew: the local service runs another build of %s than this binary — run: cartographer upgrade-repair\n", served)
		}
	}

	if !st.Installed {
		return exitStatusNotInstalled
	}
	if !st.Running {
		return exitStatusStopped
	}
	return exitStatusRunning
}

// serviceBuildSkew reports whether the running local service answers /health
// with this binary's version but another build of it (#2177), and that version.
// Not judged when nothing answers, on a dev build, or when either side reports
// no build (buildid.Same).
func serviceBuildSkew(st service.Status) (bool, string) {
	if !st.Installed || !st.HealthChecked || !st.Healthy || version == "" || version == "dev" {
		return false, ""
	}
	// A /health read: st.ProbeTarget() is the health listener when TLS is on (config.TLSHealthAddr).
	hs, err := repairProbeHealthFn(st.ProbeTarget(), repairHealthProbeTimeout)
	if err != nil || hs.Status != "ok" || hs.Version != version || buildid.Same(hs.Build, buildid.Self()) {
		return false, ""
	}
	return true, hs.Version
}

// printServiceStatus renders the human view of the local native service.
//
// It prints a health verdict only for a service that exists: `healthy: false`
// next to `installed: false` describes the absence of a service, and reads as
// an outage (D174). serverURL is what the client on this machine points at,
// printed as context only when it is not this local service — a legitimate
// configuration (a local test server plus a shared one), never a warning.
func printServiceStatus(w io.Writer, st service.Status, serverURL string) {
	fmt.Fprintf(w, "binary:  %s\n", st.BinPath)
	fmt.Fprintf(w, "config:  %s\n", st.ConfigPath)
	fmt.Fprintf(w, "installed: %v\n", st.Installed)
	if st.Installed {
		fmt.Fprintf(w, "loaded:    %v (registered and not stopped; not a liveness check)\n", st.Running)
		fmt.Fprintln(w, serviceHealthLine(st))
		if len(st.ServiceEnv) > 0 {
			fmt.Fprintf(w, "env:       %s (copied from the shell at install; values not shown)\n", strings.Join(st.ServiceEnv, ", "))
		}
		if st.UIURL != "" {
			fmt.Fprintf(w, "ui:        %s\n", st.UIURL)
		}
	} else {
		fmt.Fprintln(w, "no local cartographer service is installed on this machine")
		if st.Healthy {
			// A measured fact, not a verdict (D174): the exit code stays 4.
			fmt.Fprintf(w, "  a server answers on %s but no service is installed (started by hand?)\n", st.HTTPAddr)
		} else if st.ForeignListener {
			fmt.Fprintf(w, "  %s\n", foreignListenerLine(st.ProbeTarget()))
		}
		fmt.Fprintf(w, "  install one with: cartographer service install --data %s\n", defaultDataDir())
	}
	if serverURL != "" && !isLoopbackURL(serverURL) {
		fmt.Fprintf(w, "client:  configured against %s, which is not this local service\n", serverURL)
	}
}

// foreignListenerLine says that a program other than Cartographer holds the
// server address (#1998): the port is taken, so the service cannot be the one
// answering, and no health verdict can come from it.
func foreignListenerLine(addr string) string {
	return fmt.Sprintf("another program answers on %s: not a Cartographer server (stop it, or change http: in the server config)", addr)
}

// serviceHealthLine states whether the probe ran. A skipped check is never
// rendered as `healthy: false`: nothing was measured.
func serviceHealthLine(st service.Status) string {
	if st.HealthChecked && st.ForeignListener {
		return fmt.Sprintf("healthy:   false (%s)", foreignListenerLine(st.ProbeTarget()))
	}
	if st.HealthChecked {
		return fmt.Sprintf("healthy:   %v (http %s)", st.Healthy, st.HTTPAddr)
	}
	if st.HealthSkipReason == service.HealthSkipDenied {
		return fmt.Sprintf("health:    not checked (%s)", service.DeniedMessage(st.HTTPAddr))
	}
	return fmt.Sprintf("health:    not checked (%s)", healthSkipExplanation(st.HealthSkipReason))
}

// healthSkipExplanation turns a machine-readable skip reason into the phrase
// printed to an operator. An unknown reason is passed through rather than
// swallowed.
func healthSkipExplanation(reason string) string {
	switch reason {
	case service.HealthSkipStdio:
		return "server configured for stdio transport: no endpoint to probe"
	case service.HealthSkipNoConfig:
		return "no server config at the path above"
	case service.HealthSkipUnreadableConfig:
		return "server config could not be read"
	case service.HealthSkipDenied:
		return service.DeniedMessage("")
	case service.HealthSkipNoHealthListener:
		return "TLS is on and tls.health_addr is off: the server is not probeable locally; set tls.health_addr, or probe https://... by hand"
	default:
		return reason
	}
}

// clientServerURL reports what the client config on this machine points at,
// or "" when there is none to read. `service status` inspects the local
// service only (widening it would make it ambiguous); this is the context
// that explains why a working client can coexist with an absent local
// service.
func clientServerURL() string {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return ""
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		return ""
	}
	return cfg.ServerURL
}

// defaultDataDir returns ~/cartographer-data, the default --data for
// `service install`, falling back to a relative path if the home directory
// cannot be resolved.
func defaultDataDir() string {
	return config.DefaultDataDir()
}

// trayInUseByClient reports whether the client config has a connected agent,
// the case in which `service uninstall` keeps the status icon.
func trayInUseByClient() bool {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return false
	}
	cfg, err := clientconfig.Load(dir)
	return err == nil && len(cfg.Agents) > 0
}

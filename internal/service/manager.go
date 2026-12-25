package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/procattr"
	"github.com/BeppeTemp/cartographer/internal/webui"
)

// launchdLabel/serviceLabel identify the launchd job / systemd unit.
const (
	launchdLabel  = "com.cartographer.serve"
	systemdUnit   = "cartographer.service"
	healthTimeout = 2 * time.Second

	// DefaultReplaceTimeout/DefaultReplacePollInterval bound Manager.Replace's
	// poll loop for callers (cmd/cartographer's `service restart --wait`) that
	// do not set ReplaceOptions.Timeout/PollInterval. Tests inject a shorter
	// window instead of waiting out these defaults.
	DefaultReplaceTimeout      = 30 * time.Second
	DefaultReplacePollInterval = 500 * time.Millisecond
)

// runFunc runs an external command and returns its combined output. Injected
// on Manager so tests can stub platform command execution (launchctl/
// systemctl) without running it for real.
type runFunc func(name string, args ...string) (string, error)

// osExecutable is os.Executable, indirected so tests can stub the resolved
// binary path without a real executable on disk.
var osExecutable = os.Executable

// Manager installs, starts, stops, and reports on the cartographer server
// native service (launchd on macOS, systemd user unit on Linux, a per-user
// Scheduled Task on Windows).
type Manager struct {
	run runFunc
	// proc holds the process operations the cron backend uses (spawn, liveness,
	// signals). nil means the real implementation, because tests build
	// &Manager{run: ...} literals: a test that exercises the cron backend must
	// set a fake here or it would spawn and signal real processes.
	proc *procOps
	// runOut runs a command and returns its standard output only (stderr is
	// carried in the error). nil means run: test fakes do not tell the streams apart.
	runOut runFunc
	// beforeUnload, when set, runs just before install boots the job out on
	// darwin (SwitchBinary records the repair marker there, #2885).
	beforeUnload func()
}

// stdout is for commands whose output is parsed (crontab -l): a warning on
// stderr must never become data.
func (m *Manager) stdout(name string, args ...string) (string, error) {
	if m.runOut != nil {
		return m.runOut(name, args...)
	}
	return m.run(name, args...)
}

// NewManager returns a Manager that runs real platform commands via os/exec.
func NewManager() *Manager {
	return &Manager{run: execRun, runOut: execStdout}
}

func execRun(name string, args ...string) (string, error) {
	if err := guardScheduler(name); err != nil {
		return "", err
	}
	out, err := procattr.Hide(exec.Command(name, args...)).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (output: %s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// execStdout is execRun for a command whose standard output is parsed: stderr
// is kept apart and only reaches the error.
func execStdout(name string, args ...string) (string, error) {
	if err := guardScheduler(name); err != nil {
		return "", err
	}
	cmd := procattr.Hide(exec.Command(name, args...))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (output: %s)", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// InstallOptions parametrizes Manager.Install.
type InstallOptions struct {
	// ConfigPath overrides the standard config path (ConfigPath()) when non-empty.
	ConfigPath string
	// DataDir/HTTPAddr seed a newly generated config (DefaultServerYAML).
	// Ignored (with a warning) if the config file already exists.
	DataDir  string
	HTTPAddr string
	// DataExplicit/HTTPExplicit report whether the caller passed --data/--http
	// explicitly, so Install can warn only when they would otherwise be
	// silently ignored (config already present).
	DataExplicit bool
	HTTPExplicit bool
	// KeepEnv keeps the proxy variables the service already records (the env
	// file) instead of taking them from this process's environment: a binary
	// switch or a repair must not drop or change them, only an explicit
	// `service install` does (#1966).
	KeepEnv bool
}

// resolvedConfigPath returns opts.ConfigPath if set, else the standard path.
func (o InstallOptions) resolvedConfigPath() (string, error) {
	if o.ConfigPath != "" {
		return o.ConfigPath, nil
	}
	return ConfigPath()
}

// Install generates the platform service definition (launchd plist or
// systemd unit) and (re)starts the service. It is idempotent: re-running it
// overwrites the plist/unit and restarts the service, but never touches an
// already-existing config YAML.
//
// Returns warnings to surface to the user (e.g. --data/--http ignored
// because a config file already existed) alongside any fatal error.
func (m *Manager) Install(opts InstallOptions) ([]string, error) {
	// The backend is resolved before the first write: a host with neither a
	// reachable systemd user manager nor a usable crontab must not be left with
	// a config and a data directory and a failed install.
	// A fresh probe, not the installed definition: a host that gained (or lost)
	// systemd migrates on re-install; the other backend's leftovers go below.
	backend := m.Backend()
	if goos == "linux" {
		backend = m.DetectBackend()
	}
	if goos == "linux" && backend == BackendNone {
		return nil, ErrNoServiceManager
	}
	// An existing config that the server cannot load is refused before anything
	// is stopped, written or registered (#2221): the service would start on it
	// and fail, after the running server was already gone.
	if err := m.validateExistingConfig(opts); err != nil {
		return nil, err
	}

	// An elevated shell is not refused (#1961): the task is registered for the
	// logged-in user all the same (UserId and descriptor), which is also how a
	// task an older install left owned by Administrators is handed back.
	if goos == "windows" && windowsElevated() {
		noticef("note: running elevated; the scheduled tasks are registered for %s, not for Administrators", windowsTaskUserLabel())
	}

	binPath, err := osExecutable()
	if err != nil {
		return nil, fmt.Errorf("service: resolve binary path: %w", err)
	}
	binPath = resolveStableBinPath(binPath)

	warnings, configPath, _, err := m.prepareConfig(opts)
	if err != nil {
		return warnings, err
	}

	env, err := recordEnv(configPath, opts.KeepEnv)
	if err != nil {
		return warnings, err
	}

	switch goos {
	case "darwin":
		if err := m.installDarwin(binPath, configPath, env...); err != nil {
			return warnings, sandboxRefusal(err, unitsWrittenNote)
		}
	case "linux":
		if backend == BackendCron {
			more, err := m.installCron(binPath, configPath)
			warnings = append(warnings, more...)
			if err != nil {
				return warnings, err
			}
		} else {
			if err := m.removeCronLeftover(); err != nil {
				return warnings, err
			}
			if err := m.installLinux(binPath, configPath, env...); err != nil {
				return warnings, sandboxRefusal(err, unitsWrittenNote)
			}
		}
		more, err := m.installWslSide(backend)
		return append(warnings, more...), err
	case "windows":
		if err := m.installWindows(binPath, configPath, env...); err != nil {
			return warnings, sandboxRefusal(err, taskKeptNote)
		}
	default:
		return warnings, fmt.Errorf("service: unsupported platform %q", goos)
	}

	return warnings, nil
}

// validateExistingConfig loads the config Install is about to register, when
// the file exists, with the loader the server itself uses. A file that is
// absent is generated later and valid by construction.
func (m *Manager) validateExistingConfig(opts InstallOptions) error {
	configPath, err := opts.resolvedConfigPath()
	if err != nil {
		return fmt.Errorf("service: resolve config path: %w", err)
	}
	if _, err := os.Stat(configPath); err != nil {
		return nil
	}
	if _, err := kbregistry.Load(configPath); err != nil {
		return fmt.Errorf("service: the server cannot load %s, so nothing was changed (the installed service and server are as they were): fix the file and run `cartographer service install` again: %w", configPath, err)
	}
	return nil
}

// prepareConfig resolves the config path, writes a default config when none
// exists and creates the data directory: the half of Install that does not
// depend on the platform's service manager. It returns the warnings, the
// config path and the data directory.
func (m *Manager) prepareConfig(opts InstallOptions) (warnings []string, configPath, dataDir string, err error) {
	configPath, err = opts.resolvedConfigPath()
	if err != nil {
		return nil, "", "", fmt.Errorf("service: resolve config path: %w", err)
	}
	if err := mkdirSafe(filepath.Dir(configPath)); err != nil {
		return nil, "", "", fmt.Errorf("service: create config dir: %w", err)
	}

	dataDir = opts.DataDir
	if _, err := os.Stat(configPath); err == nil {
		if opts.DataExplicit || opts.HTTPExplicit {
			warnings = append(warnings, fmt.Sprintf("config %s already exists; --data/--http are ignored (edit the file directly to change them)", configPath))
		}
		if cfg, cfgErr := config.Load(configPath); cfgErr == nil && cfg.Data != "" {
			dataDir = cfg.Data
		}
	} else if os.IsNotExist(err) {
		yamlData := DefaultServerYAML(opts.DataDir, opts.HTTPAddr)
		if err := writeSafe(configPath, []byte(yamlData)); err != nil {
			return nil, "", "", fmt.Errorf("service: write config: %w", err)
		}
	} else {
		return nil, "", "", fmt.Errorf("service: stat config: %w", err)
	}

	if dataDir != "" {
		if _, err := os.Stat(dataDir); os.IsNotExist(err) {
			if err := os.MkdirAll(dataDir, 0o755); err != nil {
				return nil, "", "", fmt.Errorf("service: create data dir: %w", err)
			}
			fmt.Fprintf(os.Stderr, "created %s\n", dataDir)
		}
	}
	return warnings, configPath, dataDir, nil
}

func (m *Manager) installDarwin(binPath, configPath string, env ...EnvVar) error {
	logPath, err := LaunchdLogPath()
	if err != nil {
		return fmt.Errorf("service: resolve log path: %w", err)
	}
	if err := mkdirSafe(filepath.Dir(logPath)); err != nil {
		return fmt.Errorf("service: create log dir: %w", err)
	}
	plistPath, err := LaunchdPlistPath()
	if err != nil {
		return fmt.Errorf("service: resolve plist path: %w", err)
	}
	if err := mkdirSafe(filepath.Dir(plistPath)); err != nil {
		return fmt.Errorf("service: create LaunchAgents dir: %w", err)
	}
	plist := RenderLaunchdPlist(binPath, configPath, logPath, env...)
	if err := writePrivateDefinition(plistPath, []byte(plist), len(env) > 0); err != nil {
		return fmt.Errorf("service: write plist: %w", err)
	}

	uid := os.Getuid()
	if m.beforeUnload != nil {
		m.beforeUnload()
	}
	if err := m.bootoutAndWait(launchdLabel, plistPath); err != nil {
		return err
	}
	if err := m.bootstrapRetry(uid, plistPath); err != nil {
		return err
	}
	return nil
}

// launchdBootstrapRetries/launchdBootstrapBackoff bound the retry of a
// `launchctl bootstrap` that fails right after a bootout (#2885); tests shorten them.
var (
	launchdBootstrapRetries = 4
	launchdBootstrapBackoff = 500 * time.Millisecond
)

// bootstrapRetry runs `launchctl bootstrap` and retries, with a growing pause,
// the transient "5: Input/output error" macOS answers while the job it just
// booted out is still being torn down. Any other error is returned at once.
func (m *Manager) bootstrapRetry(uid int, plistPath string) error {
	for i := 0; ; i++ {
		_, err := m.run("launchctl", "bootstrap", fmt.Sprintf("gui/%d", uid), plistPath)
		if err == nil {
			return nil
		}
		transient := strings.Contains(err.Error(), "Input/output error") || exitCodeIs(err, 5)
		if i >= launchdBootstrapRetries || !transient {
			return fmt.Errorf("service: launchctl bootstrap: %w", err)
		}
		time.Sleep(launchdBootstrapBackoff * time.Duration(i+1))
	}
}

// exitCodeIs reports whether err wraps a process exit with exactly this code;
// a stub that only carries the text "exit status N" is matched as a whole token.
func exitCodeIs(err error, code int) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() == code
	}
	return regexp.MustCompile(fmt.Sprintf(`exit status %d(\D|$)`, code)).MatchString(err.Error())
}

// launchdUnloadTimeout/launchdUnloadPoll bound how long bootoutAndWait waits for
// a job to leave launchd. The timeout is the server's SIGTERM drain; tests
// shorten both.
var (
	launchdUnloadTimeout = 30 * time.Second
	launchdUnloadPoll    = 250 * time.Millisecond
)

// bootoutAndWait unloads a launchd job and returns once it is really gone.
// `launchctl bootout` returns while the job is still loaded when the process
// drains on SIGTERM, and a `bootstrap` in that window fails with exit status 5
// (Input/output error, #1322). The wait polls `launchctl print`, which fails
// once the job is unregistered; on a job that was never loaded it returns at
// the first poll. A job still loaded at the deadline is a clear error naming
// the label and the manual commands. plistPath is only used in that message.
func (m *Manager) bootoutAndWait(label, plistPath string) error {
	uid := os.Getuid()
	target := fmt.Sprintf("gui/%d/%s", uid, label)
	// Best-effort: bootout fails with a non-zero exit when the job was not
	// loaded yet, which is expected on a first install.
	m.run("launchctl", "bootout", target)
	deadline := time.Now().Add(launchdUnloadTimeout)
	for {
		if _, err := m.run("launchctl", "print", target); err != nil {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("service: launchd job %s is still loaded %s after bootout (the server may be draining); run `launchctl bootout %s`, wait until `launchctl print %s` fails, then `launchctl bootstrap gui/%d %s`",
				label, launchdUnloadTimeout, target, target, uid, plistPath)
		}
		time.Sleep(launchdUnloadPoll)
	}
}

func (m *Manager) installLinux(binPath, configPath string, env ...EnvVar) error {
	unitPath, err := SystemdUnitPath()
	if err != nil {
		return fmt.Errorf("service: resolve unit path: %w", err)
	}
	if err := mkdirSafe(filepath.Dir(unitPath)); err != nil {
		return fmt.Errorf("service: create systemd user dir: %w", err)
	}
	unit := RenderSystemdUnit(binPath, configPath, env...)
	if err := writePrivateDefinition(unitPath, []byte(unit), len(env) > 0); err != nil {
		return fmt.Errorf("service: write unit: %w", err)
	}

	// `enable --now` leaves a running unit alone: the old process, binary and
	// config would stay in service under an "installed and started" message.
	_, activeErr := m.run("systemctl", "--user", "is-active", systemdUnit)
	wasActive := activeErr == nil

	if _, err := m.run("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("service: systemctl daemon-reload: %w", err)
	}
	if _, err := m.run("systemctl", "--user", "enable", "--now", systemdUnit); err != nil {
		return fmt.Errorf("service: systemctl enable --now: %w", err)
	}
	if wasActive {
		if _, err := m.run("systemctl", "--user", "restart", systemdUnit); err != nil {
			return fmt.Errorf("service: systemctl restart: %w", err)
		}
	}
	return nil
}

// Uninstall stops the service and removes the plist/unit. The config YAML
// and KB data are never touched. keepTray leaves the status icon installed:
// with no local service it follows the client config's server, so a machine
// with a connected agent still has a use for it (the caller decides).
func (m *Manager) Uninstall(keepTray bool) error {
	ClearRepairMarker()
	// The tray goes first and never blocks the server removal: a running tray
	// keeps cartographer.exe locked on Windows, and its failure is reported
	// next to the server's own result.
	var trayErr error
	if !keepTray {
		trayErr = m.UninstallTray()
	}
	// The env file goes with the definition that names it.
	var envErr error
	if cfg, cerr := m.EffectiveConfigPath(""); cerr == nil {
		if rerr := removeSafe(EnvFilePath(cfg)); rerr != nil && !os.IsNotExist(rerr) {
			envErr = fmt.Errorf("service: removed, but its env file could not be: %w", rerr)
		}
	}
	err := m.uninstallServer()
	if err == nil && envErr != nil {
		return envErr
	}
	if err == nil && trayErr != nil {
		return fmt.Errorf("service: removed, but the tray could not be: %w", trayErr)
	}
	return err
}

func (m *Manager) uninstallSystemd() error {
	unitPath, err := SystemdUnitPath()
	if err != nil {
		return fmt.Errorf("service: resolve unit path: %w", err)
	}
	if err := m.disableUnitNow(systemdUnit); err != nil {
		return err
	}
	if err := removeSafe(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("service: remove unit: %w", err)
	}
	_, err = m.run("systemctl", "--user", "daemon-reload")
	return err
}

func (m *Manager) uninstallServer() error {
	switch goos {
	case "darwin":
		plistPath, err := LaunchdPlistPath()
		if err != nil {
			return fmt.Errorf("service: resolve plist path: %w", err)
		}
		// Wait for the unload as install does: a job still draining after
		// bootout would be orphaned by the removal below (and blocks the next
		// bootstrap, #1322).
		if err := m.bootoutAndWait(launchdLabel, plistPath); err != nil {
			return err
		}
		if err := removeSafe(plistPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("service: remove plist: %w", err)
		}
		return nil
	case "linux":
		// Both definitions can be present (an interrupted migration): remove both.
		cronDef, _ := CronServerDefinitionPath()
		unit, _ := SystemdUnitPath()
		hasCron, hasUnit := fileExists(cronDef), fileExists(unit)
		var errs []error
		if hasCron {
			errs = append(errs, m.uninstallCron())
		}
		if hasUnit || (!hasCron && m.Backend() == BackendSystemd) {
			errs = append(errs, m.uninstallSystemd())
		}
		// After the server: the keep-alive only holds the distro up for it.
		if info := wslDetect(); info.Is {
			errs = append(errs, m.UninstallWslKeepAlive(info))
		}
		return errors.Join(errs...)
	case "windows":
		taskPath, err := WindowsTaskPath()
		if err != nil {
			return fmt.Errorf("service: resolve task path: %w", err)
		}
		// Stop first and wait for the exit, as bootout and `disable --now` do:
		// unregistering a task does not end its process, and the orphan kept
		// the port, index.db and server.log locked, so the data directory could
		// not be removed and the next install could not bind (#413). A survivor
		// does not keep the definition alive — removing it is what uninstall
		// means, and the scheduler could not stop that process a second time
		// either — but it is reported, since it still holds those files.
		stopErr := m.stopServeAndWait(m.serveHTTPAddr())
		if err := m.unregisterWindowsTask(windowsServeTaskName); err != nil {
			// The survivor of the stop is still worth reporting beside it.
			return errors.Join(err, stopErr)
		}
		if err := removeSafe(taskPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("service: remove task definition: %w", err)
		}
		if stopErr != nil {
			return fmt.Errorf("service: task unregistered, but its server is still running and holds its port and data files — end the cartographer.exe process (Stop-Process): %w", stopErr)
		}
		return nil
	default:
		return fmt.Errorf("service: unsupported platform %q", goos)
	}
}

// Start starts the service. On darwin it bootstraps the job into the GUI
// domain and re-enables it, because Stop disables it to defeat KeepAlive.
func (m *Manager) Start() error {
	switch goos {
	case "darwin":
		plistPath, err := LaunchdPlistPath()
		if err != nil {
			return fmt.Errorf("service: resolve plist path: %w", err)
		}
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)
		// Best-effort: fails harmlessly when the job was never disabled.
		m.run("launchctl", "enable", target)
		if m.launchdJobLoaded() {
			// Stop leaves the job registered: a bootstrap would answer
			// "Input/output error" and cost the retries, so enable + kickstart.
			_, err = m.run("launchctl", "kickstart", target)
			return err
		}
		return m.bootstrapRetry(os.Getuid(), plistPath)
	case "linux":
		if b := m.Backend(); b != BackendSystemd {
			return m.startCron(b)
		}
		_, err := m.run("systemctl", "--user", "start", systemdUnit)
		return err
	case "windows":
		// Registering first when the scheduler does not know the task is the
		// analogue of the bootstrap-then-kickstart fallback above: a task
		// unregistered by an older uninstall, or by hand, must still be
		// startable from the definition on disk.
		if !m.windowsTaskRegistered(windowsServeTaskName) {
			taskPath, err := WindowsTaskPath()
			if err != nil {
				return fmt.Errorf("service: resolve task path: %w", err)
			}
			if _, err := os.Stat(taskPath); err != nil {
				return fmt.Errorf("service: no task definition at %s (run `cartographer service install`)", taskPath)
			}
			if err := m.registerWindowsTask(windowsServeTaskName, taskPath); err != nil {
				return err
			}
		}
		return m.startWindowsTask(windowsServeTaskName)
	default:
		return fmt.Errorf("service: unsupported platform %q", goos)
	}
}

// Stop stops the service, leaving the job registered so Restart can find it.
// It used to `bootout`, which unregisters: `stop` then `restart` failed with
// "Could not find service ... in domain", and with the server down the natural
// reading was a broken installation. Disable comes first because the plist sets
// KeepAlive, so launchd would otherwise restart the process immediately;
// Uninstall keeps using bootout, which is what removing the definition means.
func (m *Manager) Stop() error {
	ClearRepairMarker() // a deliberate stop supersedes a repair's marker (#2885)
	switch goos {
	case "darwin":
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)
		if _, err := m.run("launchctl", "disable", target); err != nil {
			return err
		}
		_, err := m.run("launchctl", "kill", "SIGTERM", target)
		return err
	case "linux":
		if b := m.Backend(); b != BackendSystemd {
			return m.stopCron(b)
		}
		_, err := m.run("systemctl", "--user", "stop", systemdUnit)
		return err
	case "windows":
		return m.stopWindowsTask(windowsServeTaskName)
	default:
		return fmt.Errorf("service: unsupported platform %q", goos)
	}
}

// Restart restarts the service. On darwin it falls back to Start when the job
// is not registered: a job booted out by an older version's Stop must still be
// restartable after the upgrade, and kickstart cannot revive one.
func (m *Manager) Restart() error {
	switch goos {
	case "darwin":
		if !m.launchdJobLoaded() {
			return m.Start()
		}
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)
		// Stop disables the job; a restart must undo that or kickstart is a no-op.
		m.run("launchctl", "enable", target)
		_, err := m.run("launchctl", "kickstart", "-k", target)
		return err
	case "linux":
		if b := m.Backend(); b != BackendSystemd {
			return m.restartCron(b)
		}
		_, err := m.run("systemctl", "--user", "restart", systemdUnit)
		return err
	case "windows":
		// The start waits for the old process to exit: Stop-ScheduledTask
		// returns while it still holds the port, so the new instance died on
		// bind and the restart left the server stopped (#411, D266). Stop
		// disables the task, so a restart that did not re-enable it would stop
		// the server and leave it stopped — the D156 regression in the shape
		// this platform takes it; startWindowsTask enables first.
		if !m.windowsTaskRegistered(windowsServeTaskName) {
			return m.Start()
		}
		return m.restartWindowsServe()
	default:
		return fmt.Errorf("service: unsupported platform %q", goos)
	}
}

// launchdPrintStopped reports whether `launchctl print` output says the job is
// registered but has no process: its top-level `state = not running` (Stop
// disables the job and sends SIGTERM, and launchd never relaunches a disabled
// job). Only the job's own properties are read (one tab of indentation): the
// nested blocks carry unrelated `state =` lines. Any other state (running,
// spawn scheduled, waiting) or unparsable output counts as not stopped, so a
// prose change in launchctl cannot make a live service read as stopped.
func launchdPrintStopped(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "\tstate = "); ok {
			return strings.TrimSpace(v) == "not running"
		}
	}
	return false
}

// launchdPrintHasPID reports whether the job's own properties carry a `pid =`:
// a process is alive (absent while stopped or between spawns).
func launchdPrintHasPID(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "\tpid = ") {
			return true
		}
	}
	return false
}

// launchdLabelDisabled reports whether `launchctl print-disabled gui/<uid>`
// lists the service label as disabled (`"label" => disabled`; older macOS prints
// `=> true`). Anything else, including an absent label, is not disabled.
func launchdLabelDisabled(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(l, `"`+launchdLabel+`" =>`); ok {
			v = strings.TrimSpace(v)
			return v == "disabled" || v == "true"
		}
	}
	return false
}

// launchdJobLoaded reports whether the job is registered in the user's GUI
// domain. It branches on launchctl's exit status rather than parsing its prose,
// which is localized.
func (m *Manager) launchdJobLoaded() bool {
	_, err := m.run("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
	return err == nil
}

// EffectiveConfigPath resolves the server config path that governs the
// currently installed native service. An explicit override always wins. With
// no explicit path, the installed launchd plist / systemd unit is read and
// the argument following "serve --config" is extracted, preserving
// custom-config installations. If no service definition is installed, the
// standard ConfigPath() is used. An installed but unreadable or malformed
// definition is a contextual error, returned before any process is signaled.
func (m *Manager) EffectiveConfigPath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	switch goos {
	case "darwin":
		plistPath, err := LaunchdPlistPath()
		if err != nil {
			return "", fmt.Errorf("service: resolve plist path: %w", err)
		}
		data, err := os.ReadFile(plistPath)
		if err != nil {
			if os.IsNotExist(err) {
				return ConfigPath()
			}
			return "", fmt.Errorf("service: read installed plist %s: %w", plistPath, err)
		}
		cfgPath, err := extractPlistConfigPath(data)
		if err != nil {
			return "", fmt.Errorf("service: installed plist %s does not declare a usable config: %w", plistPath, err)
		}
		return cfgPath, nil
	case "linux":
		if linuxInstalledBackend() == BackendCron {
			return cronDefinitionConfig()
		}
		unitPath, err := SystemdUnitPath()
		if err != nil {
			return "", fmt.Errorf("service: resolve unit path: %w", err)
		}
		data, err := os.ReadFile(unitPath)
		if err != nil {
			if os.IsNotExist(err) {
				return ConfigPath()
			}
			return "", fmt.Errorf("service: read installed unit %s: %w", unitPath, err)
		}
		cfgPath, err := extractUnitConfigPath(data)
		if err != nil {
			return "", fmt.Errorf("service: installed unit %s does not declare a usable config: %w", unitPath, err)
		}
		return cfgPath, nil
	case "windows":
		taskPath, err := WindowsTaskPath()
		if err != nil {
			return "", fmt.Errorf("service: resolve task path: %w", err)
		}
		data, err := os.ReadFile(taskPath)
		if err != nil {
			if os.IsNotExist(err) {
				return ConfigPath()
			}
			return "", fmt.Errorf("service: read installed task definition %s: %w", taskPath, err)
		}
		cfgPath, err := extractTaskConfigPath(data)
		if err != nil {
			return "", fmt.Errorf("service: installed task definition %s does not declare a usable config: %w", taskPath, err)
		}
		return cfgPath, nil
	default:
		return "", fmt.Errorf("service: unsupported platform %q", goos)
	}
}

// DefinitionPath is where the service definition (plist, unit, task XML) lives.
func DefinitionPath() (string, error) {
	var path string
	var err error
	switch goos {
	case "darwin":
		path, err = LaunchdPlistPath()
	case "linux":
		if linuxInstalledBackend() == BackendCron {
			path, err = CronServerDefinitionPath()
		} else {
			path, err = SystemdUnitPath()
		}
	case "windows":
		path, err = WindowsTaskPath()
	default:
		return "", fmt.Errorf("service: unsupported platform %q", goos)
	}
	if err != nil {
		return "", fmt.Errorf("service: resolve definition path: %w", err)
	}
	return path, nil
}

// hasGoBuildDir reports whether a path component is `go-build` or a
// `go-build<digits>` directory (what `go run` and `go test` create), so a
// directory that merely contains the word does not match.
func hasGoBuildDir(p string) bool {
	for _, part := range strings.FieldsFunc(filepath.ToSlash(p), func(r rune) bool { return r == '/' }) {
		rest, ok := strings.CutPrefix(part, "go-build")
		if !ok {
			continue
		}
		if strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

// CheckStableBinary refuses a running executable the service must not be
// pointed at: one under the temp directory or a go-build cache (a `go run`
// binary, a test build: gone on the next cleanup, and nothing vouches for it),
// or a version-pinned Homebrew Caskroom or Cellar path that resolveStableBinPath could
// not map to its stable symlink (it breaks on the next `brew upgrade`). The
// error names the path; any other location, such as an install.sh copy in
// $HOME/.local/bin, is accepted.
func CheckStableBinary() error {
	exe, err := osExecutable()
	if err != nil {
		return fmt.Errorf("service: resolve binary path: %w", err)
	}
	bin := resolveStableBinPath(exe)
	check := []string{bin}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		check = append(check, resolved)
	}
	// The temp directory as named and as resolved: on Windows os.TempDir() can
	// be an 8.3 short name that EvalSymlinks expands, while a binary path built
	// from it (or never resolved, because it does not exist) keeps the short form.
	tmps := []string{filepath.Clean(os.TempDir())}
	if r, err := filepath.EvalSymlinks(tmps[0]); err == nil && r != tmps[0] {
		tmps = append(tmps, r)
	}
	for _, c := range check {
		c = filepath.Clean(c)
		for _, tmp := range tmps {
			if rel, err := filepath.Rel(tmp, c); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				return fmt.Errorf("service: %s is under the temp directory %s", bin, tmp)
			}
		}
		if hasGoBuildDir(c) {
			return fmt.Errorf("service: %s is a go-build artifact", bin)
		}
	}
	if goos != "windows" {
		slash := filepath.ToSlash(bin)
		if strings.Contains(slash, "/Caskroom/") {
			return fmt.Errorf("service: %s is a version-pinned Caskroom path, not Homebrew's stable symlink", bin)
		}
		if strings.Contains(slash, "/Cellar/") {
			return fmt.Errorf("service: %s is a version-pinned Cellar path, not Homebrew's stable symlink (or its Homebrew prefix is owned by another user or world-writable, so the link is not trusted)", bin)
		}
	}
	return nil
}

// DefinitionBinary returns the program the installed service definition runs:
// the first ProgramArguments entry of the plist, the ExecStart program of the
// unit, the Command of the task. A missing definition is os.ErrNotExist.
func (m *Manager) DefinitionBinary() (string, error) {
	path, err := DefinitionPath()
	if err != nil {
		return "", err
	}
	var extract func([]byte) (string, error)
	switch goos {
	case "darwin":
		extract = extractPlistBinary
	case "linux":
		extract = extractUnitBinary
		if linuxInstalledBackend() == BackendCron {
			extract = extractCronBinary
		}
	default:
		extract = extractTaskBinary
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("service: read installed definition %s: %w", path, err)
	}
	return extract(data)
}

func extractPlistBinary(data []byte) (string, error) {
	m := plistProgramArgsRe.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("no ProgramArguments array found")
	}
	first := plistStringRe.FindSubmatch(m[1])
	if first == nil || len(first[1]) == 0 {
		return "", fmt.Errorf("ProgramArguments has no program")
	}
	return xmlUnescape(string(first[1])), nil
}

func extractUnitBinary(data []byte) (string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		fields := splitSystemdWords(strings.TrimPrefix(line, "ExecStart="))
		if len(fields) == 0 {
			break
		}
		return fields[0], nil
	}
	return "", fmt.Errorf("no ExecStart line found")
}

func extractTaskBinary(data []byte) (string, error) {
	match := taskCommandRe.FindSubmatch(data)
	if match == nil || len(match[1]) == 0 {
		return "", fmt.Errorf("no Command element found")
	}
	return xmlUnescape(string(match[1])), nil
}

// SwitchBinary rewrites the installed service definition to run this
// executable and reloads the job, keeping the config the definition names. It
// is Install on that config with the recorded proxy variables kept (KeepEnv),
// so the whole definition is re-rendered (hand edits
// to it are replaced, directories and PATH are recreated as install does); a
// running unit is restarted by Install itself, so the new program is the one
// serving.
func (m *Manager) SwitchBinary(configPath string) error {
	sw := *m
	// Only a darwin switch unloads the job before it loads it again: the marker
	// is set once the definition is written and the unload is next, so an error
	// before that leaves none.
	if goos == "darwin" {
		sw.beforeUnload = func() {
			if err := SetRepairMarker(); err != nil {
				noticef("Warning: could not record that the service was unloaded by the repair: %v", err)
			}
		}
	}
	_, err := sw.Install(InstallOptions{ConfigPath: configPath, KeepEnv: true})
	return err
}

var (
	plistProgramArgsRe = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>(.*?)</array>`)
	plistStringRe      = regexp.MustCompile(`<string>(.*?)</string>`)
)

// extractPlistConfigPath reads the argument following "serve --config" out
// of a generated launchd plist's ProgramArguments array (see
// RenderLaunchdPlist). Returns an error if the array or the --config
// argument is missing, which callers treat as a malformed definition.
func extractPlistConfigPath(data []byte) (string, error) {
	m := plistProgramArgsRe.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("no ProgramArguments array found")
	}
	matches := plistStringRe.FindAllSubmatch(m[1], -1)
	args := make([]string, len(matches))
	for i, s := range matches {
		args[i] = xmlUnescape(string(s[1]))
	}
	return configArgAfter(args)
}

// splitSystemdWords splits an ExecStart value the way systemd.syntax does for
// what Cartographer renders: whitespace separates words, a single- or
// double-quoted run is one word, inside quotes a backslash escapes the next
// character, and %% and $$ are a literal % and $. An unquoted unit written before #1336
// splits as before.
func splitSystemdWords(s string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	started := false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0 && r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
		case quote == 0 && (r == '"' || r == '\''):
			quote, started = r, true
		case (r == '%' || r == '$') && i+1 < len(rs) && rs[i+1] == r:
			i++
			cur.WriteRune(r)
			started = true
		case quote == 0 && (r == ' ' || r == '\t'):
			if started {
				words = append(words, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if started {
		words = append(words, cur.String())
	}
	return words
}

// extractUnitConfigPath reads the argument following "serve --config" out of
// a generated systemd unit's ExecStart line (see RenderSystemdUnit).
func extractUnitConfigPath(data []byte) (string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		return configArgAfter(splitSystemdWords(strings.TrimPrefix(line, "ExecStart=")))
	}
	return "", fmt.Errorf("no ExecStart line found")
}

// configArgAfter returns the value immediately following a "--config" token
// in args, erroring if the flag is absent or has no value.
func configArgAfter(args []string) (string, error) {
	for i, a := range args {
		if a == "--config" {
			if i+1 >= len(args) || args[i+1] == "" {
				return "", fmt.Errorf("--config has no value")
			}
			return args[i+1], nil
		}
	}
	return "", fmt.Errorf("no --config argument found")
}

// HealthStatus is the decoded subset of a server's /health response used to
// prove a version-gated replacement: JSON field names match the server's
// wire format (see internal/client.Health).
type HealthStatus struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	// StartedAt identifies the serving process (D266): equal before and after
	// a replacement means the old process answered. Empty from a server that
	// predates the field.
	StartedAt string `json:"started_at,omitempty"`
	// Build names the serving executable (internal/buildid): two builds can
	// share a version. Empty from a server that predates the field.
	Build string `json:"build,omitempty"`
	// Bootstrapping is true while the process is alive but still cloning and
	// indexing its KBs (D348).
	Bootstrapping bool `json:"bootstrapping,omitempty"`
}

// errBootstrapping is ProbeHealth's answer for a process that is up but not
// done mounting its KBs. A plain error on purpose, not a healthProtocolError:
// Replace must keep polling until the new process is past bootstrap.
var errBootstrapping = errors.New("service: server is still bootstrapping its KBs")

// isReplacement reports whether after comes from a different process than
// before. Only a known previous start time can prove the contrary: an absent
// one (nothing answered before, or a server that predates the field) leaves
// the version check as the only proof, as it was.
func isReplacement(before, after HealthStatus) bool {
	return before.StartedAt == "" || after.StartedAt != before.StartedAt
}

// healthProtocolError marks a /health response that was received (HTTP 200)
// but is not well-formed proof of a healthy server: malformed JSON or a
// status other than "ok". Unlike connection failures and non-200 responses,
// this is not retried — it indicates the endpoint is not a cartographer
// server, so waiting out the timeout would not help.
type healthProtocolError struct{ err error }

func (e *healthProtocolError) Error() string { return e.err.Error() }
func (e *healthProtocolError) Unwrap() error { return e.err }

// healthMuteError wraps a failure after the TCP connection was established that
// is not a timeout (a reset, bytes that are not HTTP): the peer is not a
// Cartographer server. Callers that retry still see the cause through Unwrap;
// ProbeListener reads it as a foreign listener (#2141).
type healthMuteError struct{ err error }

func (e *healthMuteError) Error() string { return e.err.Error() }
func (e *healthMuteError) Unwrap() error { return e.err }

// healthSilentError wraps a timeout after the connection was accepted: the peer
// is silent, which a busy, starting or draining Cartographer server also is.
// ProbeListener reads it as ListenerUnresponsive, not as foreign.
type healthSilentError struct{ err error }

func (e *healthSilentError) Error() string { return e.err.Error() }
func (e *healthSilentError) Unwrap() error { return e.err }

// healthDeniedError wraps a connect the OS refused (EPERM, EACCES, WSAEACCES):
// the probe never ran, as in a sandbox without network access. ProbeListener
// reads it as ListenerDenied (#2165).
type healthDeniedError struct{ err error }

func (e *healthDeniedError) Error() string { return e.err.Error() }
func (e *healthDeniedError) Unwrap() error { return e.err }

// wsaeacces is Windows' WSAEACCES (10013), spelled as a number so no build tag
// is needed: no other platform defines an errno of that value.
const wsaeacces = syscall.Errno(10013)

// ProbeDenied reports whether err is a connect the OS refused. Callers that
// act on a failed probe (restart, install, replace) check it first: a denied
// probe measured nothing.
func ProbeDenied(err error) bool {
	var d *healthDeniedError
	return errors.As(err, &d) || deniedErrno(err)
}

func deniedErrno(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, wsaeacces)
}

// DeniedMessage is the one sentence every caller uses for a denied probe of
// addr (an empty addr reads as the server address).
func DeniedMessage(addr string) string {
	if addr == "" {
		addr = "the server address"
	}
	return fmt.Sprintf("the connection to %s was denied by the OS: is this command running in a sandbox without network access?", addr)
}

// healthTransport is the transport of ProbeHealth; nil is the default one.
// A seam for the tests: a real dial cannot be made to fail with EPERM.
var healthTransport http.RoundTripper

// ProbeHealth fetches and decodes GET http://<addr>/health, using the same
// addr normalization as healthURL (bare port or host:port). A connection
// failure or non-200 response is returned as a plain error (transient,
// callers may retry); malformed JSON or a status other than "ok" is wrapped
// in healthProtocolError (not transient — fail fast).
func ProbeHealth(addr string, timeout time.Duration) (HealthStatus, error) {
	url := healthURL(addr)
	if url == "" {
		return HealthStatus{}, fmt.Errorf("service: no http address configured")
	}
	// A connection that was accepted and then never answered (or reset) is not
	// "nothing listens": ProbeListener reads it as another program (#2141).
	var connected atomic.Bool
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return HealthStatus{}, err
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}))
	c := http.Client{Timeout: timeout, Transport: healthTransport}
	resp, err := c.Do(req)
	if err != nil {
		if !connected.Load() && deniedErrno(err) {
			return HealthStatus{}, &healthDeniedError{err}
		}
		if connected.Load() {
			var nerr net.Error
			if errors.As(err, &nerr) && nerr.Timeout() {
				return HealthStatus{}, &healthSilentError{err}
			}
			return HealthStatus{}, &healthMuteError{err}
		}
		return HealthStatus{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HealthStatus{}, fmt.Errorf("service: %s returned %s", url, resp.Status)
	}
	var hs HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&hs); err != nil {
		return HealthStatus{}, &healthProtocolError{fmt.Errorf("service: decode %s response: %w", url, err)}
	}
	if hs.Status == "ok" && hs.Bootstrapping {
		return hs, errBootstrapping
	}
	if hs.Status != "ok" {
		return hs, &healthProtocolError{fmt.Errorf("service: %s reported status %q, want \"ok\"", url, hs.Status)}
	}
	return hs, nil
}

// versionSatisfies reports whether observed proves expected is serving. An
// empty or "dev" expected version only requires a healthy response —
// development builds are not uniquely identifiable.
func versionSatisfies(observed, expected string) bool {
	return expected == "" || expected == "dev" || observed == expected
}

// ServesBuild is the one "this service already serves the expected binary"
// rule, shared by Replace and upgrade-repair: the version satisfies
// versionSatisfies and, when both sides name their build, the builds are
// equal. A missing identity on either side leaves the version alone to decide.
func ServesBuild(hs HealthStatus, expectedVersion, expectedBuild string) bool {
	if expectedVersion == "" || expectedVersion == "dev" {
		return versionSatisfies(hs.Version, expectedVersion)
	}
	return versionSatisfies(hs.Version, expectedVersion) && buildid.Same(hs.Build, expectedBuild)
}

// signalGraceful sends the platform's graceful-stop signal so the service
// manager's supervisor (launchd KeepAlive / systemd Restart=on-failure)
// relaunches it: SIGTERM lets serve.go drain in-flight HTTP requests before
// exiting, unlike Restart's launchctl kickstart -k.
//
// Windows has neither the signal nor the supervisor, so its branch does both
// halves itself — see restartWindowsServe.
func (m *Manager) signalGraceful() error {
	switch goos {
	case "darwin":
		_, err := m.run("launchctl", "kill", "SIGTERM", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
		return err
	case "linux":
		if b := m.Backend(); b != BackendSystemd {
			// A watchdog is not an immediate supervisor: the restart is the
			// whole stop-and-start (see windowstask.go restartWindowsServe).
			return m.restartCron(b)
		}
		_, err := m.run("systemctl", "--user", "restart", systemdUnit)
		return err
	case "windows":
		return m.restartWindowsServe()
	default:
		return fmt.Errorf("service: unsupported platform %q", goos)
	}
}

// ReplaceOptions parametrizes Manager.Replace.
type ReplaceOptions struct {
	// ConfigPath overrides EffectiveConfigPath's discovery when non-empty.
	ConfigPath string
	// ExpectedVersion is the binary version the caller expects to observe
	// after replacement. Empty or "dev" skips the equality check.
	ExpectedVersion string
	// ExpectedBuild is the build identity (internal/buildid) the new process
	// must report besides the version: a rebuild under the same version string
	// is otherwise taken for the replacement. Empty, or a server that does not
	// report the field, falls back to the version alone.
	ExpectedBuild string
	// Timeout bounds the poll loop; defaults to DefaultReplaceTimeout when <= 0.
	Timeout time.Duration
	// PollInterval paces retries; defaults to DefaultReplacePollInterval when <= 0.
	PollInterval time.Duration
}

// Replace gracefully replaces the already-running native service (SIGTERM,
// relaunched by the platform supervisor) and blocks until /health proves the
// expected version is serving from a new process (its started_at differs from
// the one reported before the signal, D266), or returns a timeout error. Connection
// failures, non-200 responses, and an old version are retried; a malformed
// /health response fails immediately. Zero mounted KBs do not affect this —
// /health stays 200 regardless of readiness (D84).
// The /health probes below go to config.TLSHealthAddr when TLS is on (cfg.LocalProbeAddr).
func (m *Manager) Replace(opts ReplaceOptions) error {
	configPath, err := m.EffectiveConfigPath(opts.ConfigPath)
	if err != nil {
		return err
	}
	cfg, err := kbregistry.Load(configPath)
	if err != nil {
		return fmt.Errorf("service: load config %s: %w", configPath, err)
	}
	if cfg.HTTP == "" {
		return fmt.Errorf("service: config %s has no http address configured", configPath)
	}

	// Best-effort: what answers before the signal is the process that must not
	// count as the replacement (D266). Without it an empty or "dev" expected
	// version accepted the old process still draining.
	//
	// The probes read /health on cfg.LocalProbeAddr(), the loopback health
	// listener when TLS is on (config.TLSHealthAddr): the public port would
	// answer a clear request with 400.
	probeAddr := cfg.LocalProbeAddr()
	if probeAddr == "" {
		return fmt.Errorf("service: nothing was restarted: %s", errNoHealthListener)
	}
	before, beforeErr := ProbeHealth(probeAddr, healthTimeout)
	// A denied probe cannot prove the replacement either: restarting a server
	// that cannot be told from outside would leave it unverified (#2165).
	if ProbeDenied(beforeErr) {
		return fmt.Errorf("service: nothing was restarted: %s", DeniedMessage(probeAddr))
	}

	if err := m.signalGraceful(); err != nil {
		return fmt.Errorf("service: graceful restart: %w", err)
	}

	err = m.waitServing(probeAddr, configPath, opts, before)
	if err == nil || goos != "darwin" {
		return err
	}
	// A malformed answer is a verdict, not a stalled start.
	var protoErr *healthProtocolError
	if errors.As(err, &protoErr) {
		return err
	}
	// The in-place signal did not bring the new binary up. launchd keeps a
	// launch constraint recorded for the binary the job was registered with, so
	// a replaced binary can fail to spawn (EX_CONFIG) however often the job is
	// restarted: only a bootout + bootstrap refreshes it (#2177).
	noticef("note: the in-place restart did not bring %s up on the expected build; re-registering the launchd job (bootout + bootstrap)", healthURL(probeAddr))
	if rerr := m.reregisterLaunchd(); rerr != nil {
		return fmt.Errorf("%w; re-registering the launchd job failed: %v%s", err, rerr, m.launchdStateSuffix())
	}
	if err2 := m.waitServing(probeAddr, configPath, opts, before); err2 != nil {
		return fmt.Errorf("%w (after re-registering the launchd job)%s", err2, m.launchdStateSuffix())
	}
	noticef("note: the service came up after re-registering the launchd job")
	return nil
}

// VerifyServing blocks until /health answers ok for opts.ExpectedVersion (and
// build), after a restart the caller already made: it signals nothing. A
// service configured without an HTTP address has nothing to verify. On darwin
// the error carries the job's launchctl state (#2177).
// The /health read goes to config.TLSHealthAddr when TLS is on (cfg.LocalProbeAddr).
func (m *Manager) VerifyServing(opts ReplaceOptions) error {
	configPath, err := m.EffectiveConfigPath(opts.ConfigPath)
	if err != nil {
		return err
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("service: load config %s: %w", configPath, err)
	}
	// /health is read on the loopback health listener when TLS is on
	// (config.TLSHealthAddr); with tls.health_addr off there is nothing to read.
	probeAddr := cfg.LocalProbeAddr()
	if cfg.HTTP == "" || probeAddr == "" {
		return nil
	}
	if err := m.waitServing(probeAddr, configPath, opts, HealthStatus{}); err != nil {
		return fmt.Errorf("%w%s", err, m.launchdStateSuffix())
	}
	return nil
}

// reregisterLaunchd is what `service install` does to the job, without
// touching its definition: unload it, wait until it is gone, bootstrap it.
func (m *Manager) reregisterLaunchd() error {
	plistPath, err := LaunchdPlistPath()
	if err != nil {
		return fmt.Errorf("service: resolve plist path: %w", err)
	}
	if err := m.bootoutAndWait(launchdLabel, plistPath); err != nil {
		return err
	}
	uid := os.Getuid()
	// Stop disables the job; a bootstrap of a disabled job is refused.
	m.run("launchctl", "enable", fmt.Sprintf("gui/%d/%s", uid, launchdLabel))
	if err := m.bootstrapRetry(uid, plistPath); err != nil {
		return err
	}
	return nil
}

// launchdStateSuffix renders the lines of `launchctl print` that say why a job
// does not run (its state, last exit code and job state), as a suffix for an
// error; empty off darwin or when nothing can be read.
func (m *Manager) launchdStateSuffix() string {
	if goos != "darwin" {
		return ""
	}
	out, _ := m.run("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
	var parts []string
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		for _, k := range []string{"state = ", "last exit code = ", "job state = "} {
			if strings.HasPrefix(l, k) && !strings.HasPrefix(line, "\t\t") {
				parts = append(parts, l)
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "; launchctl print: " + strings.Join(parts, ", ")
}

// waitServing polls /health until it serves opts' version and build from a
// process other than before's, or the timeout passes.
func (m *Manager) waitServing(httpAddr, configPath string, opts ReplaceOptions, before HealthStatus) error {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultReplaceTimeout
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = DefaultReplacePollInterval
	}

	endpoint := healthURL(httpAddr)
	deadline := time.Now().Add(timeout)
	var lastStatus, lastVersion, lastBuild string
	var lastErr error
	var sameProcess, bootstrapping bool
	for {
		hs, err := ProbeHealth(httpAddr, healthTimeout)
		if err != nil {
			var protoErr *healthProtocolError
			if errors.As(err, &protoErr) {
				return fmt.Errorf("service: %s did not prove a healthy replacement (endpoint %s, expected version %s): %w", configPath, endpoint, displayVersion(opts.ExpectedVersion), err)
			}
			lastErr, sameProcess = err, false
			bootstrapping = errors.Is(err, errBootstrapping)
		} else {
			bootstrapping = false
			lastStatus, lastVersion, lastBuild = hs.Status, hs.Version, hs.Build
			sameProcess = !isReplacement(before, hs)
			if ServesBuild(hs, opts.ExpectedVersion, opts.ExpectedBuild) && !sameProcess {
				return nil
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(interval)
	}
	if sameProcess {
		return fmt.Errorf("service: timed out waiting for %s to serve version %s from a new process: the one answering started at %s, before the restart (last observed version=%q)", endpoint, displayVersion(opts.ExpectedVersion), before.StartedAt, lastVersion)
	}
	if bootstrapping {
		return fmt.Errorf("service: timed out waiting for %s to serve version %s: the new process is still bootstrapping its KBs (clone and index); retry, or raise the timeout", endpoint, displayVersion(opts.ExpectedVersion))
	}
	return fmt.Errorf("service: timed out waiting for %s to serve version %s (last observed status=%q version=%q build=%q, expected build %q, last error=%v)", endpoint, displayVersion(opts.ExpectedVersion), lastStatus, lastVersion, lastBuild, opts.ExpectedBuild, lastErr)
}

// displayVersion renders an expected version for an error message, since an
// empty ExpectedVersion means "any" rather than the empty string literal.
func displayVersion(expected string) string {
	if expected == "" {
		return "(any)"
	}
	return expected
}

// Lifecycle names the three observable states of the native service, which
// two booleans cannot express without one of the four combinations being
// meaningless. A caller that reads Lifecycle never has to decide what
// Running means when Installed is false.
type Lifecycle string

const (
	// LifecycleNotInstalled: no plist/unit on disk. Nothing else is a fault.
	LifecycleNotInstalled Lifecycle = "not_installed"
	// LifecycleNotLoaded: installed, but the init system does not know it, or
	// (macOS, Windows) knows it with no process because it was stopped.
	LifecycleNotLoaded Lifecycle = "not_loaded"
	// LifecycleLoaded: registered with the init system and, on macOS and
	// Windows, not stopped — see Status.Running for exactly how much that proves.
	LifecycleLoaded Lifecycle = "loaded"
)

// errNoHealthListener is why a TLS server cannot be probed: tls.health_addr is
// off, so nothing answers /health in clear.
const errNoHealthListener = "tls.enabled is set and tls.health_addr is off: the server cannot be probed from here"

// ProbeTarget is the address a /health read of the status targets
// (config.TLSHealthAddr when TLS is on): ProbeAddr, or HTTPAddr for a Status
// that carries no ProbeAddr and no TLS. "" when TLS is on without a health listener.
func (s Status) ProbeTarget() string {
	if s.ProbeAddr == "" && !s.TLS {
		return s.HTTPAddr
	}
	return s.ProbeAddr
}

// HealthSkip* are the reasons Status did not perform the /health probe. When
// one is set, Healthy is not a verdict: nothing was measured.
const (
	// HealthSkipNoConfig: the server config does not exist yet.
	HealthSkipNoConfig = "config_missing"
	// HealthSkipUnreadableConfig: the config exists but could not be parsed.
	HealthSkipUnreadableConfig = "config_unreadable"
	// HealthSkipStdio: the server is configured for stdio transport (empty
	// http:), so there is no endpoint to probe. Substituting the default
	// listen address here would probe an address nothing listens on.
	HealthSkipStdio = "stdio_transport"
	// HealthSkipDenied: the OS refused the connection to the address (a sandbox
	// without network access): the server was not measured, #2165.
	HealthSkipDenied = "connection_denied"
	// HealthSkipNoHealthListener: TLS is on and tls.health_addr is off, so no
	// clear loopback address answers /health: the server is not probeable.
	HealthSkipNoHealthListener = "no_health_listener"
)

// Status reports the current state of the service.
//
// Healthy is meaningful ONLY when HealthChecked is true. When it is false,
// HealthSkipReason says why nothing was measured, and Healthy is the zero
// value rather than a verdict — a single boolean that conflates "unhealthy"
// with "not checked" is how an absent service came to read as an outage
// (D174).
//
// Running reports that the service is registered with the init system and not
// stopped: on darwin `launchctl print` on the label succeeded and the job is
// alive (a `pid`) or neither disabled nor `not running` (Stop leaves it
// registered, disabled and without a process); on linux `systemctl --user
// is-active`; with the cron backend the definition is installed, no stop
// marker is set and a live process of ours (or a /health answer) exists, so it
// is "registered and not stopped" there too; on Windows `Get-ScheduledTask` succeeded and the task's State is
// neither Disabled (what Stop leaves) nor Ready (no process), and an unreadable
// State counts as running. On darwin and Windows that proves the job is known
// to the scheduler and not stopped, NOT that the server answers. Callers must not present it as a liveness probe.
type Status struct {
	// BinPath is this process's executable, resolved to its stable symlink.
	BinPath string
	// ServiceBinPath is the program the installed service definition runs
	// (plist ProgramArguments[0], unit ExecStart, task Command); "" when
	// nothing is installed or the definition cannot be read.
	ServiceBinPath string
	// ServiceEnv names (never the values) the proxy variables recorded in the
	// service's env file (#1966); empty when none.
	ServiceEnv []string
	// ServiceBinWarning is why ServiceBinPath is empty for an installed
	// service (definition unreadable or malformed); "" otherwise.
	ServiceBinWarning string
	// ServiceArgsStale: the installed definition passes arguments other than
	// the ones this binary renders (#2094); see Manager.ServiceArgsStale.
	ServiceArgsStale bool
	ConfigPath       string
	HTTPAddr         string
	// ProbeAddr is where /health and /ready are read (cfg.LocalProbeAddr(),
	// config.TLSHealthAddr): HTTPAddr, or the loopback health listener when TLS
	// is on, "" when TLS is on and tls.health_addr is off. Never call /mcp on it.
	ProbeAddr string
	// TLS: the server serves TLS on HTTPAddr.
	TLS       bool
	Installed bool
	Running   bool
	Healthy   bool
	// ForeignListener: the probe ran and a program that is not a Cartographer
	// server answers on HTTPAddr (a 200 without a Cartographer /health body, or
	// another status). Healthy is false then, and the port is not free (#1998).
	ForeignListener  bool
	HealthChecked    bool
	HealthSkipReason string
	Lifecycle        Lifecycle
	// UIURL is where the embedded Atlas UI answers (D227): set only for an
	// installed service whose config is in HTTP mode with web.enabled on, so
	// an empty value never reads as "the UI is down" -- it means there is none.
	UIURL string
}

// Status inspects the service: whether its plist/unit/task definition is
// installed, whether the scheduler knows it (launchctl print / systemctl
// is-active / Get-ScheduledTask), and whether its /health endpoint responds
// (read from the config YAML's http address). The probe is best-effort and
// reports whether it ran: an absent, unreadable or stdio-transport config
// leaves HealthChecked false with a reason, never a bare Healthy: false.
func (m *Manager) Status(configPath string) (Status, error) {
	var st Status
	st.ConfigPath = configPath
	if configPath == "" {
		// The config the installed definition passes, as the tray discovers it
		// (#2179): a service installed with another --config serves that one, and
		// the default server.yaml would report the wrong port. A definition that
		// cannot be read falls back to the standard path.
		p, err := m.EffectiveConfigPath("")
		if err != nil {
			p, err = ConfigPath()
		}
		if err != nil {
			return st, fmt.Errorf("service: resolve config path: %w", err)
		}
		st.ConfigPath = p
	}
	if bin, err := osExecutable(); err == nil {
		st.BinPath = resolveStableBinPath(bin)
	}

	switch goos {
	case "darwin":
		plistPath, err := LaunchdPlistPath()
		if err != nil {
			return st, fmt.Errorf("service: resolve plist path: %w", err)
		}
		if _, err := os.Stat(plistPath); err == nil {
			st.Installed = true
		}
		if out, err := m.run("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)); err == nil {
			st.Running = true
			// A live process is running whatever the flags say: a job disabled by
			// hand still serves a binary upgrade-repair must replace. Without one,
			// Stop's own mark decides: right after it the job can read `spawn
			// scheduled` (KeepAlive throttle), so the disabled flag, not the
			// state, is the authority.
			if !launchdPrintHasPID(out) {
				if launchdPrintStopped(out) {
					st.Running = false
				} else if dis, err := m.run("launchctl", "print-disabled", fmt.Sprintf("gui/%d", os.Getuid())); err == nil && launchdLabelDisabled(dis) {
					st.Running = false
				}
			}
		}
	case "linux":
		// Only an installed cron definition selects the cron arm: with nothing
		// installed there is nothing to probe, and a systemd host keeps the
		// exact commands it always ran.
		if linuxInstalledBackend() == BackendCron {
			st.Installed = true
			st.Running = m.cronRunning(st.ConfigPath)
			break
		}
		unitPath, err := SystemdUnitPath()
		if err != nil {
			return st, fmt.Errorf("service: resolve unit path: %w", err)
		}
		if _, err := os.Stat(unitPath); err == nil {
			st.Installed = true
		}
		if _, err := m.run("systemctl", "--user", "is-active", systemdUnit); err == nil {
			st.Running = true
		}
	case "windows":
		taskPath, err := WindowsTaskPath()
		if err != nil {
			return st, fmt.Errorf("service: resolve task path: %w", err)
		}
		if _, err := os.Stat(taskPath); err == nil {
			st.Installed = true
		}
		// Registered and not stopped, as on macOS (D1014): Stop leaves the task
		// registered but Disabled, which must not read as running. The query
		// fails open, so an unreadable state counts as running.
		st.Running = m.windowsTaskRegistered(windowsServeTaskName) && !m.windowsTaskStopped(windowsServeTaskName)
	default:
		return st, fmt.Errorf("service: unsupported platform %q", goos)
	}

	if st.Installed {
		st.ServiceEnv = EnvFileNames(st.ConfigPath)
		var binErr error
		if st.ServiceBinPath, binErr = m.DefinitionBinary(); binErr != nil {
			st.ServiceBinWarning = binErr.Error()
		}
		st.ServiceArgsStale = m.ServiceArgsStale(st.ConfigPath)
	}

	switch st.Installed {
	case false:
		st.Lifecycle = LifecycleNotInstalled
	default:
		st.Lifecycle = LifecycleNotLoaded
		if st.Running {
			st.Lifecycle = LifecycleLoaded
		}
	}

	cfg, err := config.Load(st.ConfigPath)
	switch {
	case err != nil:
		st.HealthSkipReason = HealthSkipUnreadableConfig
		if _, statErr := os.Stat(st.ConfigPath); errors.Is(statErr, os.ErrNotExist) {
			st.HealthSkipReason = HealthSkipNoConfig
		}
	case cfg.HTTP == "":
		st.HealthSkipReason = HealthSkipStdio
	default:
		st.HTTPAddr = cfg.HTTP
		st.ProbeAddr, st.TLS = cfg.LocalProbeAddr(), cfg.TLS.Enabled
		st.HealthChecked = true
		// Healthy needs a Cartographer answer: another program on the port
		// is not a healthy service (#1998). A denied connect measured nothing:
		// the check is skipped with its reason, never reported unhealthy (D174).
		probe := ProbeListener(st.ProbeAddr, healthTimeout)
		if st.ProbeAddr == "" {
			probe = ListenerNone
			st.HealthChecked = false
			st.HealthSkipReason = HealthSkipNoHealthListener
		}
		switch probe {
		case ListenerCartographer:
			st.Healthy = true
		case ListenerForeign:
			st.ForeignListener = true
		case ListenerDenied:
			st.HealthChecked = false
			st.HealthSkipReason = HealthSkipDenied
		}
		if st.Installed && cfg.Web.Enabled {
			st.UIURL = webui.URL(cfg.HTTP, cfg.TLS.Enabled)
		}
	}

	return st, nil
}

// TrayView is the light view of the service the tray reads on every tick
// (D1482): the definition file's presence, the config path and the HTTP
// address and UI URL the config declares. It runs no scheduler command
// (launchctl, systemctl, PowerShell) and no /health probe -- the tray probes
// /health itself -- so a 5 s poll costs two file reads. Only ConfigPath,
// Installed, HTTPAddr and UIURL are set.
func (m *Manager) TrayView(explicitConfig string) (Status, error) {
	var st Status
	cfgPath, err := m.EffectiveConfigPath(explicitConfig)
	if err != nil {
		return st, err
	}
	st.ConfigPath = cfgPath
	defPath, err := DefinitionPath()
	if err != nil {
		return st, err
	}
	if _, err := os.Stat(defPath); err == nil {
		st.Installed = true
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || cfg.HTTP == "" {
		return st, nil // nothing to probe, as in Status
	}
	st.HTTPAddr = cfg.HTTP
	st.ProbeAddr, st.TLS = cfg.LocalProbeAddr(), cfg.TLS.Enabled
	if st.Installed && cfg.Web.Enabled {
		st.UIURL = webui.URL(cfg.HTTP, cfg.TLS.Enabled)
	}
	return st, nil
}

// checkHealth reports whether a Cartographer server answers GET
// http://<addr>/health within healthTimeout: a 200 from another program does
// not count (ProbeListener, #1998). addr may be a bare port (":39273") or
// host:port ("127.0.0.1:39273"); a bare port is normalized to a 127.0.0.1 host.
func checkHealth(addr string) bool {
	return ProbeListener(addr, healthTimeout) == ListenerCartographer
}

// healthURL builds the /health URL from a server http address, normalizing a
// bare-port address (":39273") to a 127.0.0.1 host. Returns "" if addr is empty.
func healthURL(addr string) string {
	return localURL(addr, "/health")
}

// localURL builds http://<host:port><path> from a server http address, with
// the same bare-port normalization as healthURL. Returns "" if addr is empty
// or unparseable.
func localURL(addr, path string) string {
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s%s", net.JoinHostPort(host, port), path)
}

// ProbeAuthRequired reports whether the server at addr demands a bearer
// token: an unauthenticated GET /mcp answers 401. /health cannot tell, since
// it is exempt from authentication. The request carries no credential and
// reaches no tool — the auth middleware answers before any routing — so the
// probe is side-effect free. Any status other than 401 means "no token
// needed"; a transport failure is returned as an error.
func ProbeAuthRequired(addr string, timeout time.Duration) (bool, error) {
	url := localURL(addr, "/mcp")
	if url == "" {
		return false, fmt.Errorf("service: no usable http address %q", addr)
	}
	c := http.Client{Timeout: timeout}
	resp, err := c.Get(url)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	// A TLS server read in clear answers 400: that is not "no token required".
	if resp.StatusCode == http.StatusBadRequest {
		return false, errors.New("service: the server answered 400 to a clear request: tls.enabled is set, so this check cannot read it")
	}
	return resp.StatusCode == http.StatusUnauthorized, nil
}

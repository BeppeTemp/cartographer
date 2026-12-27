package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// Exit codes for `cartographer upgrade-repair` (D121): 0 means complete
// repair or an intentional no-op; 1 means the native service replacement is
// already verified but provider sync is pending or failed; 2 means a running
// native service could not be safely replaced and verified (no sync is
// attempted in that case).
const (
	exitRepairOK             = 0
	exitRepairSyncPending    = 1
	exitRepairServiceFailure = 2
)

// repairHealthProbeTimeout bounds the single pre-check /health probe that
// decides whether the running service already serves the installed version
// (idempotent repair, no second drain). Manager.Replace uses its own bounded
// poll loop for the graceful-replacement case.
const repairHealthProbeTimeout = 2 * time.Second

// upgrade-repair's collaborators are indirected through package-level vars,
// mirroring statusServiceFn/statusHealthFn in status.go, so command tests
// exercise every state-matrix row without a real launchd/systemd service, a
// live /health endpoint, or a real sync_pull call.
var (
	repairServiceStatusFn    = func(configPath string) (service.Status, error) { return service.NewManager().Status(configPath) }
	repairEffectiveConfigFn  = func(explicit string) (string, error) { return service.NewManager().EffectiveConfigPath(explicit) }
	repairProbeHealthFn      = service.ProbeHealth
	repairReplaceFn          = func(opts service.ReplaceOptions) error { return service.NewManager().Replace(opts) }
	repairTargetDirFn        = clientconfig.TargetDir
	repairLoadClientConfigFn = clientconfig.Load
	repairRunSyncFn          = runSync
	repairSameBinaryFn       = sameExecutable
	repairCheckBinaryFn      = service.CheckStableBinary
	repairDefinitionPathFn   = service.DefinitionPath
	repairTaskOwnerFn        = func() ([]string, error) { return service.NewManager().RefreshTaskOwners() }
	repairTaskDACLFn         = func() (bool, error) { return service.NewManager().RepairServeTaskDACL() }
	repairSwitchBinaryFn     = func(configPath string) error { return service.NewManager().SwitchBinary(configPath) }
	repairStartFn            = func() error { return service.NewManager().Start() }
)

// switchFailedHint is what a failed switch of the service definition tells the
// user to do. A rerun starts the service on macOS only: nowhere else does the
// switch record the marker (service.Manager.SwitchBinary, #2885).
func switchFailedHint(goos string) string {
	hint := "the service may now be stopped because of this switch: start it with `cartographer service start`"
	if goos == "darwin" {
		hint += "; `cartographer upgrade-repair` can be rerun and starts it too"
	}
	return hint
}

// cmdUpgradeRepair implements `cartographer upgrade-repair` (D121): a
// non-interactive, idempotent command run by installers (and available for
// manual retry) after a native local package upgrade. It gracefully replaces
// an already-running, out-of-date native service and proves the installed
// version is serving before reconciling already-configured local providers
// under the ordinary `cartographer sync` policy — never `disconnect`/
// `connect`, never a one-shot trust override.
func cmdUpgradeRepair(args []string) int {
	fs := flag.NewFlagSet("upgrade-repair", flag.ExitOnError)
	configFlag := fs.String("config", "", "Server config YAML used to verify the native service (default: discovered from the installed service definition, else the standard path)")
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}
	removeLegacyDoctorTimer()

	configPath, err := repairEffectiveConfigFn(*configFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitRepairServiceFailure
	}

	st, err := repairServiceStatusFn(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitRepairServiceFailure
	}

	if st.Installed {
		// The tasks an older install registered carry no user or descriptor
		// (#1961): register the current definitions, once per run. Never an
		// error of the repair: the server it serves is fine.
		refreshed, err := repairTaskOwnerFn()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Warning: could not hand a scheduled task to your user:", err)
		}
		if len(refreshed) > 0 {
			fmt.Printf("scheduled tasks re-registered for your user: %s\n", strings.Join(refreshed, ", "))
		}
	}
	if st.Installed {
		// A task registered under an Administrators-owned descriptor stays so at
		// the same version (#2221): the live descriptor is repaired in place.
		if fixed, err := repairTaskDACLFn(); err != nil {
			fmt.Fprintln(os.Stderr, "Warning: could not repair the descriptor of the scheduled task (run `cartographer service install` from an elevated terminal):", err)
		} else if fixed {
			fmt.Println("scheduled task access repaired for your user")
		}
	}
	if !st.Installed {
		// A client-only machine's tray may still run the previous binary (an
		// in-place update moves the exe aside): refresh it. One that has none
		// gets it once (#2357, amends D1862): D1862's icon never reached a
		// client connected before that release. Never an error of the repair.
		if trayInstalledFn() {
			if err := repairEnsureTrayFn(); err != nil {
				fmt.Fprintln(os.Stderr, "Warning: could not refresh the status icon:", err)
			}
		} else {
			installClientTrayOnRepair()
		}
		fmt.Println("native service not installed — nothing to repair; this command does not sync the providers then: run `cartographer sync` for that")
		return exitRepairOK
	}
	// The tray is repaired before the stopped-service return: a stopped
	// server is exactly when a status icon is useful. A failure is a warning
	// and never changes the exit code, which is about the service.
	if err := repairEnsureTrayFn(); err != nil {
		fmt.Fprintln(os.Stderr, "Warning: could not refresh the status icon:", err)
	}
	if !st.Running && service.ClearRepairMarker() {
		// The service is down because the previous repair's switch failed after
		// unloading it, not because its user stopped it (#2885): start it.
		fmt.Println("native service was left stopped by a previous failed upgrade-repair — starting it")
		if err := repairStartFn(); err != nil {
			service.SetRepairMarker()
			fmt.Fprintln(os.Stderr, "Error:", err)
			fmt.Fprintln(os.Stderr, "native service is still stopped: start it with `cartographer service start`, then rerun `cartographer upgrade-repair`")
			return exitRepairServiceFailure
		}
		if st, err = repairServiceStatusFn(configPath); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return exitRepairServiceFailure
		}
	} else if st.Running {
		service.ClearRepairMarker() // a stale marker: the service runs
	}
	if !st.Running {
		fmt.Println("native service is stopped — leaving it stopped; start it intentionally (`cartographer service start`), then run `cartographer sync`")
		return exitRepairOK
	}

	// The service must run the binary that is repairing it: a signal makes the
	// supervisor restart the program its definition already names, so another
	// binary (an install.sh copy next to a Cask) would come back as the old
	// version and the wait for /health would time out (#1321).
	if st.ServiceBinPath == "" && st.ServiceBinWarning != "" {
		fmt.Fprintf(os.Stderr, "Warning: could not tell which binary the service runs (%s) — not checking it\n", st.ServiceBinWarning)
	}
	switched := false
	// The definition is also re-rendered when its arguments differ from the
	// ones this binary renders, not only when the program differs (#2094): a
	// task a release candidate wrote passes a flag the previous stable does not
	// know.
	differentBinary := st.ServiceBinPath != "" && !repairSameBinaryFn(st.ServiceBinPath)
	if differentBinary || st.ServiceArgsStale {
		if err := repairCheckBinaryFn(); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			fmt.Fprintf(os.Stderr, "native service runs %s; refusing to point it at this binary. Run `cartographer service install` from the installed binary you want it to run, then retry `cartographer upgrade-repair`\n", st.ServiceBinPath)
			return exitRepairServiceFailure
		}
		if differentBinary {
			fmt.Printf("native service runs %s, this binary is %s — switching the service definition to it\n", st.ServiceBinPath, st.BinPath)
		} else {
			fmt.Printf("native service definition passes arguments %s does not render — rewriting it\n", st.BinPath)
		}
		// The switch itself records the marker once it unloads the job (macOS):
		// when the load then fails the service stays stopped, and the next run starts it.
		if err := repairSwitchBinaryFn(configPath); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			fmt.Fprintln(os.Stderr, switchFailedHint(runtime.GOOS))
			return exitRepairServiceFailure
		}
		service.ClearRepairMarker()
		def, _ := repairDefinitionPathFn()
		fmt.Printf("rewrote %s for %s; hand edits to it are replaced\n", def, st.BinPath)
		switched = true
	}
	// The service definition launches this binary (it already did, or it was
	// just switched to it): only then does its build say anything.
	expectedBuild := expectedBuildFor(switched || (st.ServiceBinPath != "" && repairSameBinaryFn(st.ServiceBinPath)))
	// An empty target (TLS on, tls.health_addr off) has nothing to poll: skip the 30s wait.
	if switched && st.ProbeTarget() != "" {
		// The reloaded job starts the new binary by itself: give it time to
		// serve before ensureServiceCurrent decides, so a slow start does not
		// cost a second graceful replacement.
		// The /health reads below target st.ProbeTarget(): the health listener
		// when TLS is on (config.TLSHealthAddr); repairProviderSync keeps the public address.
		waitForVersion(st.ProbeTarget(), expectedBuild)
	}

	if err := ensureServiceCurrent(configPath, st.ProbeTarget(), expectedBuild); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return exitRepairServiceFailure
	}

	return repairProviderSync(st.HTTPAddr)
}

// repairSwitchWait/repairSwitchPoll bound waitForVersion; tests shorten them.
var (
	repairSwitchWait = 30 * time.Second
	repairSwitchPoll = 500 * time.Millisecond
)

// waitForVersion polls /health until it reports the installed version or the
// bound passes; the caller's single probe then decides what is left to do.
func waitForVersion(httpAddr, expectedBuild string) {
	deadline := time.Now().Add(repairSwitchWait)
	for time.Now().Before(deadline) {
		hs, err := repairProbeHealthFn(httpAddr, repairHealthProbeTimeout)
		if err == nil && hs.Status == "ok" && versionAlreadyCurrent(hs, expectedBuild) {
			return
		}
		if service.ProbeDenied(err) {
			return // polling cannot change a refusal
		}
		time.Sleep(repairSwitchPoll)
	}
}

// ensureServiceCurrent probes /health once and skips the graceful
// replacement entirely when it already reports the installed version
// (idempotent repair, avoids a second drain). Otherwise it calls
// Manager.Replace, which signals the process and blocks until proof.
func ensureServiceCurrent(configPath, httpAddr, expectedBuild string) error {
	hs, healthErr := repairProbeHealthFn(httpAddr, repairHealthProbeTimeout)
	if healthErr == nil && hs.Status == "ok" && versionAlreadyCurrent(hs, expectedBuild) {
		return nil
	}
	// A refused connect says nothing about the version: no restart on it (#2165).
	if service.ProbeDenied(healthErr) {
		return fmt.Errorf("native service was not checked or replaced: %s", service.DeniedMessage(httpAddr))
	}
	if err := repairReplaceFn(service.ReplaceOptions{ConfigPath: configPath, ExpectedVersion: version, ExpectedBuild: expectedBuild}); err != nil {
		return fmt.Errorf("native service could not be verified: %w", err)
	}
	return nil
}

// repairStaleServiceBeforeSync is the lazy half of D121 (D199). The Homebrew
// Cask can no longer run upgrade-repair — `postflight_steps` execute in
// Homebrew's sandbox, with a temporary HOME, the real one unreadable and the
// network denied — so the next ordinary `cartographer sync` (session-start
// hook, scheduled timer or by hand) replaces a native service still running
// the previous binary. It acts only on unambiguous evidence: an installed,
// running service whose program is this very binary, reached over the
// loopback endpoint this client syncs against, answering /health with a
// different version. A stale service that runs another binary is not
// switched (D1321): sync prints one advisory line on stdout naming
// `cartographer upgrade-repair`. Anything else — an unreachable or unhealthy service
// included — is left to sync's own diagnostics, and a failed replacement is a
// warning: the sync proceeds either way.
func repairStaleServiceBeforeSync(serverURL string) {
	if version == "" || version == "dev" {
		return
	}
	configPath, err := repairEffectiveConfigFn("")
	if err != nil {
		return
	}
	st, err := repairServiceStatusFn(configPath)
	if err != nil || !st.Installed || !st.Running {
		return
	}
	if ok, _ := upgradeRepairSyncEligible(serverURL, st.HTTPAddr); !ok {
		return
	}
	// A /health read on the health listener when TLS is on (config.TLSHealthAddr).
	hs, err := repairProbeHealthFn(st.ProbeTarget(), repairHealthProbeTimeout)
	if err != nil || hs.Status != "ok" || hs.Version == "" || versionAlreadyCurrent(hs, expectedBuildFor(true)) {
		return
	}
	// A service running another binary (an install.sh copy next to a Cask,
	// a dev build) would never report this version: replacing it would
	// restart it on every sync without ever converging. Sync never switches
	// the binary (D1321); it says so, once the service is known to be stale.
	if !repairSameBinaryFn(st.ServiceBinPath) {
		fmt.Printf("native service runs %s from another binary (%s) than this one (%s) — sync does not switch it; run: cartographer upgrade-repair\n", hs.Version, st.ServiceBinPath, st.BinPath)
		return
	}
	if hs.Version == version {
		fmt.Printf("native service runs another build of %s than this binary — replacing it gracefully\n", version)
	} else {
		fmt.Printf("native service runs %s, this binary is %s — replacing it gracefully\n", hs.Version, version)
	}
	if err := repairReplaceFn(service.ReplaceOptions{ConfigPath: configPath, ExpectedVersion: version, ExpectedBuild: expectedBuildFor(true)}); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: native service could not be verified after replacement: %v — retry with: cartographer upgrade-repair\n", err)
		return
	}
	fmt.Printf("native service now serves %s\n", version)
}

// sameExecutable reports whether binPath (the native service's program,
// Homebrew's stable symlink) resolves to the same file as this process.
func sameExecutable(binPath string) bool {
	if binPath == "" {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	selfInfo, err := os.Stat(self)
	if err != nil {
		return false
	}
	binInfo, err := os.Stat(binPath)
	if err != nil {
		return false
	}
	return os.SameFile(selfInfo, binInfo)
}

// versionAlreadyCurrent is service.Replace's own equality rule (an empty or
// "dev" version is not uniquely identifiable, so only a healthy response is
// required): the version and, when expectedBuild is not empty and the server
// reports one, the build identity must match.
func versionAlreadyCurrent(hs service.HealthStatus, expectedBuild string) bool {
	return service.ServesBuild(hs, version, expectedBuild)
}

// expectedBuildFor is the build identity a service must report to be current,
// "" when the build proves nothing: a dev or empty version (not uniquely
// identifiable) or a service whose definition launches another executable
// than this one (an RC asset in a scratch folder, a `make build`, a re-signed
// copy), whose build would never converge on this process's.
func expectedBuildFor(servicePointsHere bool) string {
	if version == "" || version == "dev" || !servicePointsHere {
		return ""
	}
	return buildid.Self()
}

// repairProviderSync loads the client config (if any) and runs the ordinary
// sync policy when the client is configured against this same native
// service over loopback HTTP. Every other case — missing config, zero
// providers, a non-loopback or different local endpoint — is a successful
// no-op: the service has already been verified, and this command never
// contacts a possibly remote server on its own initiative.
func repairProviderSync(serviceHTTPAddr string) int {
	dir, err := repairTargetDirFn()
	if err != nil {
		// The service is already proven at this point, so a client-side
		// failure is a pending sync (exit 1), never a service failure.
		fmt.Fprintln(os.Stderr, "Error:", err)
		fmt.Println("native service verified; provider sync pending — retry with: cartographer sync")
		return exitRepairSyncPending
	}

	// Lock before load, as cmdSync does (D172): runSync saves this copy.
	release, err := lockClient(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		fmt.Println("native service verified; retry with: cartographer sync")
		return exitRepairSyncPending
	}
	defer release()

	cfg, err := repairLoadClientConfigFn(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Println("no client configuration found — nothing to synchronize")
			return exitRepairOK
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		fmt.Println("native service verified; retry with: cartographer sync")
		return exitRepairSyncPending
	}

	if len(cfg.Agents) == 0 {
		fmt.Println("no agent connected — nothing to synchronize")
		return exitRepairOK
	}

	if ok, reason := upgradeRepairSyncEligible(cfg.ServerURL, serviceHTTPAddr); !ok {
		fmt.Printf("skipping provider sync: %s\n", reason)
		return exitRepairOK
	}

	res, err := repairRunSyncFn(dir, cfg, syncOptions{Locked: true})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		fmt.Println("native service verified; provider sync pending — retry with: cartographer sync")
		return exitRepairSyncPending
	}
	if len(res.Unreadable) > 0 {
		// Not pending: everything else was synced, and a retry cannot help
		// until the operator grants access (#2135).
		fmt.Printf("workspaces skipped, not readable: %s\n", strings.Join(res.Unreadable, ", "))
	}

	fmt.Println("provider sync complete — restart already-open provider sessions to pick up the repaired configuration")
	return exitRepairOK
}

// upgradeRepairSyncEligible decides whether upgrade-repair may run provider
// sync against the local native service: the client's server.url must use
// HTTP on a loopback host, carry no embedded credentials or fragment, and
// its effective port must match the native service's bind port. Anything
// else — HTTPS, a non-loopback host, a malformed URL, or a port mismatch —
// skips sync instead of contacting a possibly remote server.
func upgradeRepairSyncEligible(clientURL, serviceHTTPAddr string) (bool, string) {
	u, err := url.Parse(clientURL)
	if err != nil {
		return false, fmt.Sprintf("client servers[].url is malformed: %v", err)
	}
	if u.Scheme != "http" {
		return false, fmt.Sprintf("client servers[].url uses %q, not a loopback http endpoint", u.Scheme)
	}
	if u.User != nil {
		return false, "client servers[].url has embedded credentials"
	}
	if u.Fragment != "" {
		return false, "client servers[].url has a fragment"
	}
	if !isLoopbackHost(u.Hostname()) {
		return false, fmt.Sprintf("client servers[].url host %q is not loopback", u.Hostname())
	}

	clientPort := u.Port()
	if clientPort == "" {
		clientPort = "80" // default HTTP port for an omitted URL port
	}
	servicePort, err := serviceBindPort(serviceHTTPAddr)
	if err != nil {
		return false, fmt.Sprintf("native service http address is not usable: %v", err)
	}
	if clientPort != servicePort {
		return false, fmt.Sprintf("client port %s does not match the native service port %s", clientPort, servicePort)
	}
	return true, ""
}

// isLoopbackHost is client.IsLoopbackHost (D1023).
func isLoopbackHost(host string) bool { return client.IsLoopbackHost(host) }

// serviceBindPort extracts the port from a native service http address,
// which may be a bare port (":39273", meaning all interfaces) or host:port.
func serviceBindPort(addr string) (string, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	return port, nil
}

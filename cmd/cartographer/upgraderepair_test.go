package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// saveRepairFns snapshots every upgrade-repair collaborator var (plus the
// global `version`) and restores it on test cleanup, mirroring the
// statusServiceFn/statusHealthFn save/restore pattern in status_test.go.
// Individual tests only need to overwrite the vars relevant to the
// scenario under test.
func saveRepairFns(t *testing.T) {
	t.Helper()
	origVersion := version
	origEffective := repairEffectiveConfigFn
	origStatus := repairServiceStatusFn
	origHealth := repairProbeHealthFn
	origReplace := repairReplaceFn
	origTargetDir := repairTargetDirFn
	origLoadCfg := repairLoadClientConfigFn
	origRunSync := repairRunSyncFn
	origSame := repairSameBinaryFn
	origSwitch := repairSwitchBinaryFn
	origTaskOwner := repairTaskOwnerFn
	origTaskDACL := repairTaskDACLFn
	repairTaskDACLFn = func() (bool, error) { return false, nil }
	origCheck, origDef := repairCheckBinaryFn, repairDefinitionPathFn
	origTray := repairEnsureTrayFn
	origStart, origMarker := repairStartFn, service.RepairMarkerPath
	// Never the real state dir: the marker would land in the user's.
	markerPath := filepath.Join(t.TempDir(), "state", "upgrade-repair-stopped")
	service.RepairMarkerPath = func() (string, error) { return markerPath, nil }
	repairStartFn = func() error { t.Error("repairStartFn called unexpectedly"); return nil }
	// Never the real tray: on a Mac it would register a LaunchAgent.
	repairEnsureTrayFn = func() error { return nil }
	origWait, origPoll := repairSwitchWait, repairSwitchPoll
	// The test binary lives in a go-build/temp directory the real guard refuses.
	repairCheckBinaryFn = func() error { return nil }
	repairDefinitionPathFn = func() (string, error) { return "/home/user/Library/LaunchAgents/com.cartographer.serve.plist", nil }
	repairSwitchWait, repairSwitchPoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		repairEnsureTrayFn = origTray
		repairStartFn, service.RepairMarkerPath = origStart, origMarker
		repairCheckBinaryFn, repairDefinitionPathFn = origCheck, origDef
		repairSwitchWait, repairSwitchPoll = origWait, origPoll
		repairSameBinaryFn = origSame
		repairSwitchBinaryFn = origSwitch
		repairTaskOwnerFn = origTaskOwner
		repairTaskDACLFn = origTaskDACL
		version = origVersion
		repairEffectiveConfigFn = origEffective
		repairServiceStatusFn = origStatus
		repairProbeHealthFn = origHealth
		repairReplaceFn = origReplace
		repairTargetDirFn = origTargetDir
		repairLoadClientConfigFn = origLoadCfg
		repairRunSyncFn = origRunSync
	})
}

// failIfReplaceCalled/failIfSyncCalled install collaborators that fail the
// test if invoked, for state-matrix rows where the mandate requires that no
// restart/no sync is attempted.
func failIfReplaceCalled(t *testing.T) {
	t.Helper()
	repairReplaceFn = func(opts service.ReplaceOptions) error {
		t.Fatalf("repairReplaceFn must not be called, got opts=%+v", opts)
		return nil
	}
}

func failIfSyncCalled(t *testing.T) {
	t.Helper()
	repairRunSyncFn = func(dir string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
		t.Fatalf("repairRunSyncFn must not be called, got dir=%q cfg=%+v opts=%+v", dir, cfg, opts)
		return syncResult{}, nil
	}
}

// writeRepairClientConfig saves a client config under dir, for tests that
// let repairLoadClientConfigFn fall through to the real clientconfig.Load
// against a temp directory returned by repairTargetDirFn.
func writeRepairClientConfig(t *testing.T, dir, serverURL string, agents []string) {
	t.Helper()
	if err := clientconfig.Save(dir, &clientconfig.Config{ServerURL: serverURL, Agents: agents}); err != nil {
		t.Fatalf("clientconfig.Save: %v", err)
	}
}

// --- Row 1: service not installed ---

func TestCmdUpgradeRepair_NotInstalled(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: false}, nil
	}
	failIfReplaceCalled(t)
	failIfSyncCalled(t)

	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Errorf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	if !strings.Contains(out, "not installed") || !strings.Contains(out, "nothing to repair") {
		t.Errorf("output = %q, want it to report a no-op", out)
	}
}

// --- Row 2: service installed but stopped ---

func TestCmdUpgradeRepair_InstalledStopped(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: false}, nil
	}
	failIfReplaceCalled(t)
	failIfSyncCalled(t)

	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Errorf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	for _, want := range []string{"stopped", "cartographer service start", "cartographer sync"} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want it to contain %q", out, want)
		}
	}
}

// --- Row 3: installed+running, /health already reports the installed
// version -> no restart, in-place sync ---

func TestCmdUpgradeRepair_RunningAlreadyCurrent_NoRestart(t *testing.T) {
	saveRepairFns(t)
	dir := t.TempDir()
	version = "v1.2.3"
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
	}
	repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	failIfReplaceCalled(t)
	repairTargetDirFn = func() (string, error) { return dir, nil }
	writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp", []string{"claude"})

	var gotDir string
	var gotOpts syncOptions
	syncCalled := false
	repairRunSyncFn = func(d string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
		syncCalled = true
		gotDir, gotOpts = d, opts
		return syncResult{Revision: "rev1"}, nil
	}

	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Errorf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	if !syncCalled {
		t.Fatal("expected in-place sync to run")
	}
	if gotDir != dir {
		t.Errorf("runSync dir = %q, want %q", gotDir, dir)
	}
	// Policy options must be passed unchanged: DryRun=false,
	// and no --client narrowing (upgrade-repair always repairs every provider).
	if gotOpts.DryRun || gotOpts.NoHeal || len(gotOpts.Clients) != 0 {
		t.Errorf("runSync opts = %+v, want zero value (DryRun=false, no client filter)", gotOpts)
	}
	if !strings.Contains(out, "restart already-open provider sessions") {
		t.Errorf("output = %q, want the provider-session restart reminder", out)
	}
}

// --- Row 4: installed+running, /health absent or reports an old version ->
// repairReplaceFn is called with the correct ExpectedVersion and effective
// config path, then sync runs ---

func TestCmdUpgradeRepair_RunningOldVersion_ReplaceThenSync(t *testing.T) {
	cases := []struct {
		name   string
		health func(addr string, timeout time.Duration) (service.HealthStatus, error)
	}{
		{
			name: "health reports old version",
			health: func(addr string, timeout time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "ok", Version: "v1.2.2"}, nil
			},
		},
		{
			name: "health absent (connection error)",
			health: func(addr string, timeout time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{}, errors.New("connection refused")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			dir := t.TempDir()
			version = "v1.2.3"
			const effectiveConfigPath = "/effective/config.yaml"
			repairEffectiveConfigFn = func(explicit string) (string, error) { return effectiveConfigPath, nil }
			repairServiceStatusFn = func(configPath string) (service.Status, error) {
				return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
			}
			repairProbeHealthFn = tc.health

			var gotOpts service.ReplaceOptions
			replaceCalled := false
			repairReplaceFn = func(opts service.ReplaceOptions) error {
				replaceCalled = true
				gotOpts = opts
				return nil
			}
			repairTargetDirFn = func() (string, error) { return dir, nil }
			writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp", []string{"claude"})
			syncCalled := false
			repairRunSyncFn = func(d string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
				syncCalled = true
				return syncResult{Revision: "rev1"}, nil
			}

			out := withStdout(t, func() {
				if code := cmdUpgradeRepair(nil); code != exitRepairOK {
					t.Errorf("exit = %d, want %d", code, exitRepairOK)
				}
			})
			if !replaceCalled {
				t.Fatal("expected repairReplaceFn to be called")
			}
			if gotOpts.ExpectedVersion != "v1.2.3" {
				t.Errorf("Replace ExpectedVersion = %q, want %q", gotOpts.ExpectedVersion, "v1.2.3")
			}
			if gotOpts.ConfigPath != effectiveConfigPath {
				t.Errorf("Replace ConfigPath = %q, want %q", gotOpts.ConfigPath, effectiveConfigPath)
			}
			if !syncCalled {
				t.Error("expected sync to run after a successful replace")
			}
			if !strings.Contains(out, "restart already-open provider sessions") {
				t.Errorf("output = %q, want the provider-session restart reminder", out)
			}
		})
	}
}

// --- repairReplaceFn failure (timeout on an old version) -> exit 2, and no
// sync is attempted ---

func TestCmdUpgradeRepair_ReplaceFails_ExitServiceFailure_NoSync(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
	}
	repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{}, errors.New("connection refused")
	}
	repairReplaceFn = func(opts service.ReplaceOptions) error {
		return errors.New("timed out waiting for http://127.0.0.1:39273/health to serve version v1.2.3")
	}
	failIfSyncCalled(t)

	code := withExitCode(t, func() int { return cmdUpgradeRepair(nil) })
	if code != exitRepairServiceFailure {
		t.Errorf("exit = %d, want %d", code, exitRepairServiceFailure)
	}
}

// withExitCode runs f with stdout/stderr discarded via withStdout, returning
// only the exit code, for tests that don't need the printed text.
func withExitCode(t *testing.T, f func() int) int {
	t.Helper()
	var code int
	withStdout(t, func() { code = f() })
	return code
}

// --- effective-config / status discovery failures -> exit 2, no restart, no
// sync attempted ---

func TestCmdUpgradeRepair_EffectiveConfigError_ExitServiceFailure(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(explicit string) (string, error) {
		return "", errors.New("installed plist does not declare a usable config")
	}
	failIfReplaceCalled(t)
	failIfSyncCalled(t)

	code := withExitCode(t, func() int { return cmdUpgradeRepair(nil) })
	if code != exitRepairServiceFailure {
		t.Errorf("exit = %d, want %d", code, exitRepairServiceFailure)
	}
}

func TestCmdUpgradeRepair_ServiceStatusError_ExitServiceFailure(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{}, errors.New("service: unsupported platform")
	}
	failIfReplaceCalled(t)
	failIfSyncCalled(t)

	code := withExitCode(t, func() int { return cmdUpgradeRepair(nil) })
	if code != exitRepairServiceFailure {
		t.Errorf("exit = %d, want %d", code, exitRepairServiceFailure)
	}
}

// --- custom --config wins over discovery: the flag value must reach
// repairEffectiveConfigFn's `explicit` argument unchanged ---

func TestCmdUpgradeRepair_CustomConfigFlagWinsOverDiscovery(t *testing.T) {
	saveRepairFns(t)
	var gotExplicit string
	const customPath = "/custom/server-config.yaml"
	repairEffectiveConfigFn = func(explicit string) (string, error) {
		gotExplicit = explicit
		return explicit, nil
	}
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: false}, nil
	}
	failIfReplaceCalled(t)
	failIfSyncCalled(t)

	withStdout(t, func() { cmdUpgradeRepair([]string{"--config", customPath}) })
	if gotExplicit != customPath {
		t.Errorf("explicit config passed = %q, want %q", gotExplicit, customPath)
	}
}

// --- Row 5 + related: client eligibility variants, all installed+running
// with a health response that already matches the installed version (so the
// table isolates provider-sync eligibility from the restart decision) ---

func TestCmdUpgradeRepair_ProviderSyncEligibility(t *testing.T) {
	const serviceAddr = "127.0.0.1:39273"

	cases := []struct {
		name           string
		writeConfig    func(t *testing.T, dir string)
		wantExit       int
		wantContains   []string
		wantSyncCalled bool
	}{
		{
			name:         "missing client config",
			writeConfig:  nil,
			wantExit:     exitRepairOK,
			wantContains: []string{"no client configuration found"},
		},
		{
			name: "malformed client config",
			writeConfig: func(t *testing.T, dir string) {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				// Unclosed bracket: invalid YAML syntax, not just an
				// unreadable file, so clientconfig.Load returns a parse
				// error rather than os.ErrNotExist.
				if err := os.WriteFile(clientconfig.Path(dir), []byte("agents: [claude\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantExit:     exitRepairSyncPending,
			wantContains: []string{"cartographer sync"},
		},
		{
			name: "zero providers",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp", nil)
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"no agent connected"},
		},
		{
			name: "non-loopback host",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://cartographer.example:39273/mcp", []string{"claude"})
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"skipping provider sync", "not loopback"},
		},
		{
			name: "https scheme",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "https://127.0.0.1:39273/mcp", []string{"claude"})
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"skipping provider sync", "https"},
		},
		{
			name: "embedded credentials",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://user:pass@127.0.0.1:39273/mcp", []string{"claude"})
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"skipping provider sync", "embedded credentials"},
		},
		{
			name: "fragment",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp#section", []string{"claude"})
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"skipping provider sync", "fragment"},
		},
		{
			name: "malformed URL",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://%zz", []string{"claude"})
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"skipping provider sync", "malformed"},
		},
		{
			name: "port mismatch",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://127.0.0.1:8080/mcp", []string{"claude"})
			},
			wantExit:     exitRepairOK,
			wantContains: []string{"skipping provider sync", "does not match the native service port"},
		},
		{
			name: "eligible loopback endpoint -> in-place sync",
			writeConfig: func(t *testing.T, dir string) {
				writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp", []string{"claude"})
			},
			wantExit:       exitRepairOK,
			wantContains:   []string{"provider sync complete", "restart already-open provider sessions"},
			wantSyncCalled: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			dir := t.TempDir()
			version = "v1.2.3"
			repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(configPath string) (service.Status, error) {
				return service.Status{Installed: true, Running: true, HTTPAddr: serviceAddr}, nil
			}
			repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
			}
			failIfReplaceCalled(t)
			repairTargetDirFn = func() (string, error) { return dir, nil }
			if tc.writeConfig != nil {
				tc.writeConfig(t, dir)
			}
			syncCalled := false
			repairRunSyncFn = func(d string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
				syncCalled = true
				return syncResult{Revision: "rev1"}, nil
			}

			out := withStdout(t, func() {
				if code := cmdUpgradeRepair(nil); code != tc.wantExit {
					t.Errorf("exit = %d, want %d", code, tc.wantExit)
				}
			})
			for _, want := range tc.wantContains {
				if !strings.Contains(out, want) {
					t.Errorf("output = %q, want it to contain %q", out, want)
				}
			}
			if syncCalled != tc.wantSyncCalled {
				t.Errorf("sync called = %v, want %v", syncCalled, tc.wantSyncCalled)
			}
		})
	}
}

// --- repairTargetDirFn failure -> pending sync (exit 1), not a service
// failure, since the service was already verified ---

func TestCmdUpgradeRepair_TargetDirError_ExitSyncPending(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
	}
	repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	version = "v1.2.3"
	failIfReplaceCalled(t)
	repairTargetDirFn = func() (string, error) { return "", errors.New("resolve home dir failed") }
	failIfSyncCalled(t)

	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairSyncPending {
			t.Errorf("exit = %d, want %d", code, exitRepairSyncPending)
		}
	})
	if !strings.Contains(out, "cartographer sync") {
		t.Errorf("output = %q, want the retry hint", out)
	}
}

// --- runSync failure -> exit 1 with the underlying error and the exact
// retry command ---

func TestCmdUpgradeRepair_SyncFails_ExitSyncPending(t *testing.T) {
	saveRepairFns(t)
	dir := t.TempDir()
	version = "v1.2.3"
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
	}
	repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	failIfReplaceCalled(t)
	repairTargetDirFn = func() (string, error) { return dir, nil }
	writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp", []string{"claude"})
	repairRunSyncFn = func(d string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
		return syncResult{}, errors.New("sync_pull: server unreachable")
	}

	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairSyncPending {
			t.Errorf("exit = %d, want %d", code, exitRepairSyncPending)
		}
	})
	if !strings.Contains(out, "provider sync pending") || !strings.Contains(out, "cartographer sync") {
		t.Errorf("output = %q, want the pending-sync retry hint with the exact command", out)
	}
}

// --- loopback host equivalence, port normalization, and every rejection
// reason of upgradeRepairSyncEligible, tested directly as a pure function
// (the command-level table above already proves the wiring). ---

func TestUpgradeRepairSyncEligible(t *testing.T) {
	cases := []struct {
		name        string
		clientURL   string
		serviceAddr string
		wantOK      bool
	}{
		{"localhost equals 127.0.0.1", "http://localhost:39273/mcp", "127.0.0.1:39273", true},
		{"127.0.0.1 explicit", "http://127.0.0.1:39273/mcp", "127.0.0.1:39273", true},
		{"[::1] equals 127.0.0.1", "http://[::1]:39273/mcp", "127.0.0.1:39273", true},
		{"bare-port service addr", "http://127.0.0.1:39273/mcp", ":39273", true},
		{"omitted client port normalizes to 80", "http://127.0.0.1/mcp", "127.0.0.1:80", true},
		{"port mismatch", "http://127.0.0.1:9999/mcp", "127.0.0.1:39273", false},
		{"https rejected", "https://127.0.0.1:39273/mcp", "127.0.0.1:39273", false},
		{"embedded credentials rejected", "http://user:pass@127.0.0.1:39273/mcp", "127.0.0.1:39273", false},
		{"fragment rejected", "http://127.0.0.1:39273/mcp#x", "127.0.0.1:39273", false},
		{"non-loopback host rejected", "http://example.com:39273/mcp", "127.0.0.1:39273", false},
		{"malformed client URL rejected", "http://%zz", "127.0.0.1:39273", false},
		{"unusable service address rejected", "http://127.0.0.1:39273/mcp", "not-an-addr", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := upgradeRepairSyncEligible(tc.clientURL, tc.serviceAddr)
			if ok != tc.wantOK {
				t.Errorf("upgradeRepairSyncEligible(%q, %q) = (%v, %q), want ok=%v", tc.clientURL, tc.serviceAddr, ok, reason, tc.wantOK)
			}
			if !tc.wantOK && reason == "" {
				t.Error("expected a non-empty rejection reason")
			}
		})
	}
}

// --- Negative safety requirements: no path may call connect/disconnect,
// treat configurator removal as a disconnect, or delete the client config.
// ---

// TestCmdUpgradeRepair_SourceDoesNotReferenceConnectDisconnect statically
// enforces the D121 invariant ("no path calls disconnect, deletes
// user-owned configuration, requires a new connect") against the actual
// production file, since upgrade-repair's collaborators are narrow enough
// (service status/health/replace, client-config load, the shared sync
// runner) that a call to any connect/disconnect/removal machinery would be
// a mandate violation regardless of which state-matrix row exercises it.
func TestCmdUpgradeRepair_SourceDoesNotReferenceConnectDisconnect(t *testing.T) {
	src, err := os.ReadFile("./upgraderepair.go")
	if err != nil {
		t.Fatalf("read upgraderepair.go: %v", err)
	}
	forbidden := []string{
		"cmdConnect", "cmdDisconnect",
		"doConnect(", "doDisconnect(",
		"configurator.Remove", "removeMCPEntries",
		"os.Remove", "RemoveAll",
	}
	for _, sym := range forbidden {
		if strings.Contains(string(src), sym) {
			t.Errorf("upgraderepair.go must not reference %q", sym)
		}
	}
}

// TestCmdUpgradeRepair_ClientConfigNeverDeleted runs upgrade-repair across
// several no-op/skip/error branches and asserts the client config file on
// disk is left untouched (still present, byte-identical) — upgrade-repair
// itself must never remove or rewrite it; only the real (here stubbed)
// sync runner may do so, under ordinary sync policy.
func TestCmdUpgradeRepair_ClientConfigNeverDeleted(t *testing.T) {
	branches := []struct {
		name       string
		serverURL  string
		agents     []string
		runSyncErr error
		wantExit   int
	}{
		{name: "non-loopback skip", serverURL: "http://cartographer.example:39273/mcp", agents: []string{"claude"}, wantExit: exitRepairOK},
		{name: "eligible sync succeeds", serverURL: "http://127.0.0.1:39273/mcp", agents: []string{"claude"}, wantExit: exitRepairOK},
		{name: "eligible sync fails", serverURL: "http://127.0.0.1:39273/mcp", agents: []string{"claude"}, runSyncErr: errors.New("boom"), wantExit: exitRepairSyncPending},
	}

	for _, tc := range branches {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			dir := t.TempDir()
			version = "v1.2.3"
			repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(configPath string) (service.Status, error) {
				return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
			}
			repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
			}
			failIfReplaceCalled(t)
			repairTargetDirFn = func() (string, error) { return dir, nil }
			writeRepairClientConfig(t, dir, tc.serverURL, tc.agents)

			before, err := os.ReadFile(clientconfig.Path(dir))
			if err != nil {
				t.Fatalf("read config before: %v", err)
			}

			repairRunSyncFn = func(d string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
				if tc.runSyncErr != nil {
					return syncResult{}, tc.runSyncErr
				}
				return syncResult{Revision: "rev1"}, nil
			}

			withStdout(t, func() {
				if code := cmdUpgradeRepair(nil); code != tc.wantExit {
					t.Errorf("exit = %d, want %d", code, tc.wantExit)
				}
			})

			after, err := os.ReadFile(clientconfig.Path(dir))
			if err != nil {
				t.Fatalf("client config was removed: %v", err)
			}
			if string(after) != string(before) {
				t.Errorf("client config changed:\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

// --- D199: lazy repair from `cartographer sync` ---

// staleServiceFixture wires a running native service on loopback that runs
// this same binary and answers /health with healthVersion, and records
// whether Replace was called.
func staleServiceFixture(t *testing.T, healthVersion string) *bool {
	t.Helper()
	saveRepairFns(t)
	origSame := repairSameBinaryFn
	t.Cleanup(func() { repairSameBinaryFn = origSame })
	version = "v1.3.0"
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinPath: "/opt/homebrew/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return true }
	repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: healthVersion}, nil
	}
	replaced := false
	repairReplaceFn = func(opts service.ReplaceOptions) error {
		replaced = true
		if opts.ConfigPath != "/cfg.yaml" || opts.ExpectedVersion != "v1.3.0" {
			t.Fatalf("unexpected ReplaceOptions %+v", opts)
		}
		return nil
	}
	return &replaced
}

func TestRepairStaleServiceBeforeSync_OldVersionIsReplaced(t *testing.T) {
	replaced := staleServiceFixture(t, "v1.2.0")
	repairStaleServiceBeforeSync("http://127.0.0.1:39273/mcp")
	if !*replaced {
		t.Fatal("a running service on the previous version must be replaced")
	}
}

func TestRepairStaleServiceBeforeSync_LeavesServiceAlone(t *testing.T) {
	cases := []struct {
		name  string
		setup func()
		url   string
	}{
		{"already current", func() {}, "http://127.0.0.1:39273/mcp"},
		{"dev build", func() { version = "dev" }, "http://127.0.0.1:39273/mcp"},
		{"not installed", func() {
			repairServiceStatusFn = func(string) (service.Status, error) { return service.Status{}, nil }
		}, "http://127.0.0.1:39273/mcp"},
		{"stopped", func() {
			repairServiceStatusFn = func(string) (service.Status, error) {
				return service.Status{Installed: true, HTTPAddr: "127.0.0.1:39273"}, nil
			}
		}, "http://127.0.0.1:39273/mcp"},
		{"client syncs against a remote server", func() {}, "https://wiki.example.com/mcp"},
		{"client syncs against another local port", func() {}, "http://127.0.0.1:40000/mcp"},
		{"service runs another binary", func() { repairSameBinaryFn = func(string) bool { return false } }, "http://127.0.0.1:39273/mcp"},
		{"health unreachable", func() {
			repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{}, errors.New("connection refused")
			}
		}, "http://127.0.0.1:39273/mcp"},
		{"health not ok", func() {
			repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "degraded", Version: "v1.2.0"}, nil
			}
		}, "http://127.0.0.1:39273/mcp"},
		{"status error", func() {
			repairServiceStatusFn = func(string) (service.Status, error) { return service.Status{}, errors.New("launchctl failed") }
		}, "http://127.0.0.1:39273/mcp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			healthVersion := "v1.2.0"
			if tc.name == "already current" {
				healthVersion = "v1.3.0"
			}
			staleServiceFixture(t, healthVersion)
			failIfReplaceCalled(t)
			tc.setup()
			repairStaleServiceBeforeSync(tc.url)
		})
	}
}

func TestRepairStaleServiceBeforeSync_ReplaceFailureIsNotFatal(t *testing.T) {
	staleServiceFixture(t, "v1.2.0")
	repairReplaceFn = func(service.ReplaceOptions) error { return errors.New("timeout waiting for v1.3.0") }
	repairStaleServiceBeforeSync("http://127.0.0.1:39273/mcp") // must return, not exit or panic
}

func TestSameExecutable(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skipf("os.Executable: %v", err)
	}
	link := filepath.Join(t.TempDir(), "cartographer")
	if err := os.Symlink(self, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if !sameExecutable(link) {
		t.Error("a symlink to this binary must resolve to the same executable")
	}
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if sameExecutable(other) || sameExecutable("") || sameExecutable(filepath.Join(t.TempDir(), "missing")) {
		t.Error("a different, empty or missing path must not match")
	}
}

// A service whose definition runs another binary than the one repairing it is
// switched to this binary before the wait, on the manual path too: a signal
// only restarts the program the definition names (#1321).
func TestCmdUpgradeRepair_ServiceRunsAnotherBinary_SwitchesDefinitionFirst(t *testing.T) {
	saveRepairFns(t)
	version = "v1.2.3"
	repairEffectiveConfigFn = func(string) (string, error) { return "/effective/config.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", BinPath: "/home/user/.local/bin/cartographer", ServiceBinPath: "/opt/homebrew/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	var order []string
	repairSwitchBinaryFn = func(cfg string) error {
		order = append(order, "switch:"+cfg)
		return nil
	}
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Fatalf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	if len(order) != 1 || order[0] != "switch:/effective/config.yaml" {
		t.Fatalf("switch calls = %v", order)
	}
	if !strings.Contains(out, "rewrote /home/user/Library/LaunchAgents/com.cartographer.serve.plist for /home/user/.local/bin/cartographer; hand edits to it are replaced") {
		t.Errorf("output must say the definition was re-rendered, got %q", out)
	}
	if !strings.Contains(out, "/opt/homebrew/bin/cartographer") || !strings.Contains(out, "/home/user/.local/bin/cartographer") {
		t.Errorf("output must name both binaries, got %q", out)
	}
}

// A definition whose arguments differ from the current render (a release
// candidate's Windows task, which the previous stable cannot start) is
// re-rendered even when it runs this very binary (#2094).
func TestCmdUpgradeRepair_StaleArguments_RewritesDefinition(t *testing.T) {
	saveRepairFns(t)
	version = "v1.2.3"
	repairEffectiveConfigFn = func(string) (string, error) { return "/effective/config.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", BinPath: "/bin/cartographer", ServiceBinPath: "/bin/cartographer", ServiceArgsStale: true}, nil
	}
	repairSameBinaryFn = func(string) bool { return true }
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	var switched []string
	repairSwitchBinaryFn = func(cfg string) error { switched = append(switched, cfg); return nil }
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Fatalf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	if len(switched) != 1 || switched[0] != "/effective/config.yaml" {
		t.Fatalf("switch calls = %v", switched)
	}
	if !strings.Contains(out, "rewriting it") || !strings.Contains(out, "rewrote ") {
		t.Errorf("output must say the definition was rewritten, got %q", out)
	}
}

func TestCmdUpgradeRepair_SwitchFails_ExitServiceFailure(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, ServiceBinPath: "/opt/homebrew/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	repairSwitchBinaryFn = func(string) error { return errors.New("bootstrap failed") }
	failIfReplaceCalled(t)
	failIfSyncCalled(t)
	if code := cmdUpgradeRepair(nil); code != exitRepairServiceFailure {
		t.Fatalf("exit = %d, want %d", code, exitRepairServiceFailure)
	}
}

func TestCmdUpgradeRepair_ServiceRunsThisBinary_NoSwitch(t *testing.T) {
	saveRepairFns(t)
	version = "v1.2.3"
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinPath: "/opt/homebrew/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return true }
	repairSwitchBinaryFn = func(string) error { t.Fatal("must not switch"); return nil }
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	cmdUpgradeRepair(nil)
}

func TestCmdUpgradeRepair_UnstableBinary_RefusesSwitchWithManualCommand(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, ServiceBinPath: "/opt/homebrew/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	repairCheckBinaryFn = func() error { return errors.New("/tmp/go-build123/cartographer is a go-build artifact") }
	repairSwitchBinaryFn = func(string) error { t.Fatal("must not switch to an unstable binary"); return nil }
	failIfReplaceCalled(t)
	failIfSyncCalled(t)
	var code int
	errOut := withStderr(t, func() { code = cmdUpgradeRepair(nil) })
	if code != exitRepairServiceFailure {
		t.Fatalf("exit = %d, want %d", code, exitRepairServiceFailure)
	}
	if !strings.Contains(errOut, "go-build") || !strings.Contains(errOut, "cartographer service install") {
		t.Errorf("stderr must name the problem and the manual command, got %q", errOut)
	}
}

func TestCmdUpgradeRepair_UnreadableDefinition_Warns(t *testing.T) {
	saveRepairFns(t)
	version = "v1.2.3"
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinWarning: "no ProgramArguments array found"}, nil
	}
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	errOut := withStderr(t, func() { cmdUpgradeRepair(nil) })
	if !strings.Contains(errOut, "Warning") || !strings.Contains(errOut, "no ProgramArguments array found") {
		t.Errorf("stderr must surface the definition error, got %q", errOut)
	}
}

// After a switch the reloaded job starts the new binary on its own: the wait
// for /health absorbs a slow start, so no second Replace is issued.
func TestCmdUpgradeRepair_AfterSwitch_WaitsForHealthInsteadOfReplacing(t *testing.T) {
	saveRepairFns(t)
	version = "v1.2.3"
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinPath: "/opt/homebrew/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	repairSwitchBinaryFn = func(string) error { return nil }
	probes := 0
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		probes++
		if probes < 4 {
			return service.HealthStatus{}, errors.New("connection refused")
		}
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	failIfReplaceCalled(t)
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Fatalf("exit = %d", code)
		}
	})
}

// An installed serve task without its user's descriptor is re-registered by
// upgrade-repair; a refusal is a warning that carries the remedy, never a
// failure of the repair (#1961).
func TestUpgradeRepair_HandsTheServeTaskToItsUser(t *testing.T) {
	for _, tc := range []struct {
		name      string
		refreshed []string
		err       error
		wantOut   string
		wantErr   string
	}{
		{name: "re-registered", refreshed: []string{"Serve", "Tray"}, wantOut: "Serve, Tray"},
		{name: "refused", err: fmt.Errorf("%w: run `cartographer service install` once from an elevated terminal", service.ErrTaskAccessDenied), wantErr: "cartographer service install"},
		{name: "nothing to do"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			calls := 0
			repairTaskOwnerFn = func() ([]string, error) { calls++; return tc.refreshed, tc.err }
			repairEnsureTrayFn = func() error { return nil }
			repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(string) (service.Status, error) { return service.Status{Installed: true}, nil }
			var code int
			out := withStdout(t, func() {
				errOut := withStderr(t, func() { code = cmdUpgradeRepair(nil) })
				if !strings.Contains(errOut, tc.wantErr) {
					t.Errorf("stderr %q lacks %q", errOut, tc.wantErr)
				}
			})
			if calls != 1 || code != exitRepairOK {
				t.Errorf("calls=%d exit=%d, want 1 and %d", calls, code, exitRepairOK)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Errorf("stdout %q lacks %q", out, tc.wantOut)
			}
		})
	}
}

// #2135: a bound workspace the sync skipped because it cannot be read is
// reported, and the repair is not "pending" over it: everything else synced.
func TestCmdUpgradeRepair_ReportsSkippedUnreadableWorkspace(t *testing.T) {
	saveRepairFns(t)
	dir := t.TempDir()
	version = "v1.2.3"
	repairEffectiveConfigFn = func(explicit string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(configPath string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273"}, nil
	}
	repairProbeHealthFn = func(addr string, timeout time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok", Version: "v1.2.3"}, nil
	}
	failIfReplaceCalled(t)
	repairTargetDirFn = func() (string, error) { return dir, nil }
	writeRepairClientConfig(t, dir, "http://127.0.0.1:39273/mcp", []string{"claude"})
	repairRunSyncFn = func(string, *clientconfig.Config, syncOptions) (syncResult, error) {
		return syncResult{Unreadable: []string{"/home/user/proj"}}, nil
	}

	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Errorf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	if !strings.Contains(out, "/home/user/proj") || strings.Contains(out, "pending") {
		t.Errorf("output = %q, want the skipped workspace named and no pending sync", out)
	}
}

// D-new-health-build-identity: a rebuild keeps its version string, so the
// service reporting the installed version is current only when it also
// reports the installed build (or does not report one at all).
func TestCmdUpgradeRepair_SameVersionBuildIdentity(t *testing.T) {
	cases := []struct {
		name        string
		build       string
		wantReplace bool
	}{
		{"another build of the same version is replaced", "vcs:rebuilt-elsewhere", true},
		{"the same build is left alone", buildid.Self(), false},
		{"a server without the field keeps the version-only rule", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			version = "v1.2.3"
			repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(string) (service.Status, error) {
				return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinPath: "/opt/bin/cartographer"}, nil
			}
			repairSameBinaryFn = func(string) bool { return true }
			repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "ok", Version: "v1.2.3", Build: tc.build}, nil
			}
			var got service.ReplaceOptions
			replaced := false
			repairReplaceFn = func(opts service.ReplaceOptions) error { replaced, got = true, opts; return nil }
			repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
			withStdout(t, func() { cmdUpgradeRepair(nil) })
			if replaced != tc.wantReplace {
				t.Fatalf("replaced = %v, want %v", replaced, tc.wantReplace)
			}
			if replaced && got.ExpectedBuild != buildid.Self() {
				t.Errorf("Replace ExpectedBuild = %q, want this binary's %q", got.ExpectedBuild, buildid.Self())
			}
		})
	}
}

// A dev or empty client version proves no build: upgrade-repair must not
// replace a service over a build difference there.
func TestCmdUpgradeRepair_BuildIgnoredWhenItProvesNothing(t *testing.T) {
	cases := []struct {
		name    string
		version string
		same    bool
	}{
		{"a dev client", "dev", true},
		{"an empty version", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			version = tc.version
			repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(string) (service.Status, error) {
				return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinPath: "/opt/bin/cartographer"}, nil
			}
			repairSameBinaryFn = func(string) bool { return tc.same }
			repairSwitchBinaryFn = func(string) error { return nil }
			repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "ok", Version: tc.version, Build: "vcs:another"}, nil
			}
			failIfReplaceCalled(t)
			repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
			withStdout(t, func() { cmdUpgradeRepair(nil) })
		})
	}
}

// The lazy repair every `sync` runs acts only on a service launched by this
// binary: another path, or a dev client, never triggers a replacement, even
// when the build differs.
func TestRepairStaleServiceBeforeSync_BuildNeedsTheSameBinary(t *testing.T) {
	for _, tc := range []struct {
		name        string
		version     string
		same        bool
		wantReplace bool
	}{
		{"same binary, another build", "v1.2.3", true, true},
		{"another path", "v1.2.3", false, false},
		{"dev client", "dev", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			version = tc.version
			repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(string) (service.Status, error) {
				return service.Status{Installed: true, Running: true, HTTPAddr: "127.0.0.1:39273", ServiceBinPath: "/opt/bin/cartographer"}, nil
			}
			repairSameBinaryFn = func(string) bool { return tc.same }
			repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
				return service.HealthStatus{Status: "ok", Version: "v1.2.3", Build: "vcs:another"}, nil
			}
			replaced := false
			repairReplaceFn = func(service.ReplaceOptions) error { replaced = true; return nil }
			withStdout(t, func() { repairStaleServiceBeforeSync("http://127.0.0.1:39273/mcp") })
			if replaced != tc.wantReplace {
				t.Errorf("replaced = %v, want %v", replaced, tc.wantReplace)
			}
		})
	}
}

// A refused probe says nothing about the running version: upgrade-repair must
// not restart the service on it (#2165).
func TestEnsureServiceCurrent_DeniedProbeReplacesNothing(t *testing.T) {
	saveRepairFns(t)
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{}, &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EPERM)}
	}
	failIfReplaceCalled(t)
	err := ensureServiceCurrent("/cfg.yaml", "127.0.0.1:39273", "")
	if err == nil || !strings.Contains(err.Error(), "denied by the OS") {
		t.Errorf("err = %v, want the denied message", err)
	}
}

// #2221: at the same version the live descriptor of the task is repaired in
// place; a refusal is a warning that names the remedy, never a failure.
func TestUpgradeRepair_RepairsTheLiveTaskDescriptor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixed   bool
		err     error
		wantOut string
		wantErr string
	}{
		{name: "repaired", fixed: true, wantOut: "access repaired"},
		{name: "refused", err: errors.New("access denied"), wantErr: "service install"},
		{name: "already right"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveRepairFns(t)
			calls := 0
			repairTaskDACLFn = func() (bool, error) { calls++; return tc.fixed, tc.err }
			repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
			repairServiceStatusFn = func(string) (service.Status, error) { return service.Status{Installed: true}, nil }
			var code int
			out := withStdout(t, func() {
				errOut := withStderr(t, func() { code = cmdUpgradeRepair(nil) })
				if !strings.Contains(errOut, tc.wantErr) {
					t.Errorf("stderr %q lacks %q", errOut, tc.wantErr)
				}
			})
			if calls != 1 || code != exitRepairOK || !strings.Contains(out, tc.wantOut) {
				t.Errorf("calls=%d exit=%d out=%q", calls, code, out)
			}
			if strings.Contains(out, "nothing running was stopped") {
				t.Errorf("stdout claims nothing was stopped: %q", out)
			}
		})
	}
}

// clientOnlyTrayFixture sets a client-only machine: HOME is a temp dir holding
// a client config, the tray is never the real one.
func clientOnlyTrayFixture(t *testing.T, agents []string, installed bool) *int {
	t.Helper()
	saveRepairFns(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeRepairClientConfig(t, home, "https://example.com", agents)
	origOS, origInst, origInstalled, origStable := trayGOOS, trayInstallFn, trayInstalledFn, trayStableBinaryFn
	t.Cleanup(func() {
		trayGOOS, trayInstallFn, trayInstalledFn, trayStableBinaryFn = origOS, origInst, origInstalled, origStable
	})
	trayGOOS = "darwin"
	trayInstalledFn = func() bool { return installed }
	trayStableBinaryFn = func() error { return nil }
	calls := 0
	trayInstallFn = func() error { calls++; return nil }
	repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) { return service.Status{Installed: false}, nil }
	return &calls
}

func TestUpgradeRepair_ClientOnlyInstallsTray(t *testing.T) {
	calls := clientOnlyTrayFixture(t, []string{"claude"}, false)
	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Errorf("exit = %d", code)
		}
	})
	if *calls != 1 || !strings.Contains(out, "status icon installed") {
		t.Errorf("installs = %d, output = %q", *calls, out)
	}
}

func TestUpgradeRepair_ClientOnlyTraySkips(t *testing.T) {
	t.Run("opt-out", func(t *testing.T) {
		calls := clientOnlyTrayFixture(t, []string{"claude"}, false)
		home, _ := os.UserHomeDir()
		if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "https://example.com", Agents: []string{"claude"}, TrayOptOut: true}); err != nil {
			t.Fatal(err)
		}
		withStdout(t, func() { cmdUpgradeRepair(nil) })
		if *calls != 0 {
			t.Errorf("installed over an opt-out")
		}
	})
	t.Run("already installed", func(t *testing.T) {
		calls := clientOnlyTrayFixture(t, []string{"claude"}, true)
		withStdout(t, func() { cmdUpgradeRepair(nil) })
		if *calls != 0 {
			t.Errorf("installed over an installed tray")
		}
	})
	t.Run("no connected agent", func(t *testing.T) {
		calls := clientOnlyTrayFixture(t, nil, false)
		withStdout(t, func() { cmdUpgradeRepair(nil) })
		if *calls != 0 {
			t.Errorf("installed with no agent")
		}
	})
	t.Run("unstable binary", func(t *testing.T) {
		calls := clientOnlyTrayFixture(t, []string{"claude"}, false)
		trayStableBinaryFn = func() error { return errors.New("service: unstable") }
		withStdout(t, func() { cmdUpgradeRepair(nil) })
		if *calls != 0 {
			t.Errorf("installed from an unstable binary")
		}
	})
	t.Run("linux", func(t *testing.T) {
		calls := clientOnlyTrayFixture(t, []string{"claude"}, false)
		trayGOOS = "linux"
		withStdout(t, func() { cmdUpgradeRepair(nil) })
		if *calls != 0 {
			t.Errorf("installed on linux")
		}
	})
	t.Run("local service", func(t *testing.T) {
		calls := clientOnlyTrayFixture(t, []string{"claude"}, false)
		repairServiceStatusFn = func(string) (service.Status, error) { return service.Status{Installed: true}, nil }
		withStdout(t, func() { cmdUpgradeRepair(nil) })
		if *calls != 0 {
			t.Errorf("client path ran with a local service")
		}
	})
}

func TestUpgradeRepair_ClientOnlyTrayFailureIsAWarning(t *testing.T) {
	calls := clientOnlyTrayFixture(t, []string{"claude"}, false)
	trayInstallFn = func() error { *calls++; return errors.New("no gui") }
	var code int
	withStdout(t, func() { code = cmdUpgradeRepair(nil) })
	if code != exitRepairOK || *calls != 1 {
		t.Errorf("exit = %d, installs = %d", code, *calls)
	}
}

// TLS on with tls.health_addr off: the probe target is empty, so the switch
// wait does not spin for the whole repairSwitchWait.
func TestWaitAfterSwitch_NoHealthListenerSkipsWait(t *testing.T) {
	saveRepairFns(t)
	repairSwitchWait, repairSwitchPoll = 10*time.Second, 10*time.Millisecond
	repairEffectiveConfigFn = func(string) (string, error) { return "/cfg.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, TLS: true, HTTPAddr: "0.0.0.0:443", BinPath: "/new/cartographer", ServiceBinPath: "/old/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	repairSwitchBinaryFn = func(string) error { return nil }
	repairReplaceFn = func(service.ReplaceOptions) error { return nil }
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{}, errors.New("connection refused")
	}
	start := time.Now()
	withExitCode(t, func() int { return cmdUpgradeRepair(nil) })
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %s with no health listener", d)
	}
}

// A stale service running another binary is not switched by sync, but sync
// names the command that does (#2831).
func TestRepairStaleServiceBeforeSync_OtherBinaryNamesUpgradeRepair(t *testing.T) {
	staleServiceFixture(t, "v1.2.0")
	failIfReplaceCalled(t)
	repairSameBinaryFn = func(string) bool { return false }
	out, serr := "", ""
	out = withStdout(t, func() { serr = withStderr(t, func() { repairStaleServiceBeforeSync("http://127.0.0.1:39273/mcp") }) })
	if serr != "" {
		t.Errorf("the advisory belongs on stdout, stderr got %q", serr)
	}
	if !strings.Contains(out, "cartographer upgrade-repair") || !strings.Contains(out, "another binary") {
		t.Errorf("sync must name upgrade-repair for a stale service on another binary, got %q", out)
	}
}

// A service on another binary that already reports the current version has
// nothing to repair: sync stays silent.
func TestRepairStaleServiceBeforeSync_OtherBinaryAlreadyCurrentIsSilent(t *testing.T) {
	staleServiceFixture(t, "v1.3.0")
	failIfReplaceCalled(t)
	repairSameBinaryFn = func(string) bool { return false }
	out := withStdout(t, func() { repairStaleServiceBeforeSync("http://127.0.0.1:39273/mcp") })
	if out != "" {
		t.Errorf("a current service must not be mentioned, got %q", out)
	}
}

// #2885: a switch whose reload failed leaves the service stopped; the error
// says so and a marker makes the next run start it.
func TestCmdUpgradeRepair_SwitchFailure_NamesStart(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, ServiceBinPath: "/opt/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	repairSwitchBinaryFn = func(string) error { return errors.New("bootstrap failed: 5: Input/output error") }
	stderr := withStderr(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairServiceFailure {
			t.Fatalf("exit = %d, want %d", code, exitRepairServiceFailure)
		}
	})
	for _, want := range []string{"stopped because of this switch", switchFailedHint(runtime.GOOS)} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
}

func TestCmdUpgradeRepair_SwitchOK_ClearsMarker(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: true, ServiceBinPath: "/opt/bin/cartographer"}, nil
	}
	repairSameBinaryFn = func(string) bool { return false }
	// The real switch records the marker as it unloads the job.
	repairSwitchBinaryFn = func(string) error { return service.SetRepairMarker() }
	repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) {
		return service.HealthStatus{Status: "ok"}, nil
	}
	repairTargetDirFn = func() (string, error) { return t.TempDir(), nil }
	withStdout(t, func() { cmdUpgradeRepair(nil) })
	p, _ := service.RepairMarkerPath()
	if _, err := os.Stat(p); err == nil {
		t.Error("marker still present after a successful switch")
	}
}

func TestCmdUpgradeRepair_StoppedWithMarker_StartsService(t *testing.T) {
	saveRepairFns(t)
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	service.SetRepairMarker()
	started := false
	repairStartFn = func() error { started = true; return nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: started}, nil
	}
	out := withStdout(t, func() { cmdUpgradeRepair(nil) })
	if !started {
		t.Fatalf("service not started; output = %q", out)
	}
	if p, _ := service.RepairMarkerPath(); fileExistsForTest(p) {
		t.Error("marker kept after a successful start")
	}
}

func TestCmdUpgradeRepair_StoppedWithoutMarker_StaysStopped(t *testing.T) {
	saveRepairFns(t) // repairStartFn fails the test when called
	repairEffectiveConfigFn = func(string) (string, error) { return "/c.yaml", nil }
	repairServiceStatusFn = func(string) (service.Status, error) {
		return service.Status{Installed: true, Running: false}, nil
	}
	out := withStdout(t, func() {
		if code := cmdUpgradeRepair(nil); code != exitRepairOK {
			t.Errorf("exit = %d, want %d", code, exitRepairOK)
		}
	})
	if !strings.Contains(out, "leaving it stopped") {
		t.Errorf("output = %q", out)
	}
}

func fileExistsForTest(p string) bool { _, err := os.Stat(p); return err == nil }

func TestSwitchFailedHint(t *testing.T) {
	for goos, rerun := range map[string]bool{"darwin": true, "linux": false, "windows": false} {
		got := switchFailedHint(goos)
		if !strings.Contains(got, "`cartographer service start`") {
			t.Errorf("%s: no `service start` in %q", goos, got)
		}
		if strings.Contains(got, "upgrade-repair") != rerun {
			t.Errorf("%s: rerun named = %v, want %v: %q", goos, !rerun, rerun, got)
		}
	}
}

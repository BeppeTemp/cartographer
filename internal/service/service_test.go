package service

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"github.com/BeppeTemp/cartographer/internal/wsl"
)

func TestRenderLaunchdPlist(t *testing.T) {
	out := RenderLaunchdPlist("/usr/local/bin/cartographer", "/home/x/.config/cartographer/server.yaml", "/home/x/Library/Logs/cartographer/server.log")
	for _, want := range []string{
		"<key>Label</key>",
		"<string>com.cartographer.serve</string>",
		"<string>/usr/local/bin/cartographer</string>",
		"<string>serve</string>",
		"<string>--config</string>",
		"<string>/home/x/.config/cartographer/server.yaml</string>",
		"<key>RunAtLoad</key>",
		"<true/>",
		"<key>KeepAlive</key>",
		"<key>StandardOutPath</key>",
		"<key>StandardErrorPath</key>",
		"<string>/home/x/Library/Logs/cartographer/server.log</string>",
		"<key>CARTOGRAPHER_SUPERVISED</key>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plist missing %q\n---\n%s", want, out)
		}
	}
}

func TestRenderSystemdUnit(t *testing.T) {
	out := RenderSystemdUnit("/usr/local/bin/cartographer", "/home/x/.config/cartographer/server.yaml")
	for _, want := range []string{
		"[Unit]",
		"Description=Cartographer MCP server",
		"[Service]",
		"ExecStart=/usr/local/bin/cartographer serve --config /home/x/.config/cartographer/server.yaml",
		"Restart=on-failure",
		"Environment=CARTOGRAPHER_SUPERVISED=1",
		"[Install]",
		"WantedBy=default.target",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("unit missing %q\n---\n%s", want, out)
		}
	}
}

func TestDefaultServerYAML(t *testing.T) {
	out := DefaultServerYAML("/home/x/cartographer-data", defaults.DefaultListenAddress)
	for _, want := range []string{
		`http: "127.0.0.1:39273"`,
		`data: "/home/x/cartographer-data"`,
		"cartographer service install",
		"config.example.yaml",
		"credentials_dir:",
		"# --- available settings: uncomment a key to set it ---",
		"Directory with every secret file",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("yaml missing %q\n---\n%s", want, out)
		}
	}
	// The author and committer keys are removed (D904), and the secrets are files
	// of credentials_dir (D905): the file must not offer them.
	for _, gone := range []string{"author_name", "author_email", "committer_name", "committer_email",
		"ssh_key", "known_hosts:", "token_dir", "age_key", "artifact_signing_seed"} {
		if strings.Contains(out, gone) {
			t.Errorf("yaml still offers the removed key %q", gone)
		}
	}
	path := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load generated YAML: %v", err)
	}
	if cfg.HTTP != defaults.DefaultListenAddress || cfg.Data != "/home/x/cartographer-data" {
		t.Fatalf("loaded generated YAML = %+v", cfg)
	}
}

// A fresh local service writes a self-documenting file (D747): the keys it sets
// carry their schema comment, and loading it is unaffected by the comments.
func TestDefaultServerYAMLIsDocumentedAndLoadsLikeThePlainOne(t *testing.T) {
	dir := t.TempDir()
	for _, addr := range []string{defaults.DefaultListenAddress, ":39273"} {
		out := DefaultServerYAML("/d", addr)
		if !strings.Contains(out, "# Listen address of the HTTP transport") {
			t.Errorf("%s: http is not documented:\n%s", addr, out)
		}
		path := filepath.Join(dir, "c.yaml")
		if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		want := config.Default()
		want.HTTP, want.Data = addr, "/d"
		if IsLoopbackListenAddr(addr) {
			want.Auth.Mode = "off"
		}
		want.Origins = cfg.Origins // which layer set what is covered in internal/config
		if !reflect.DeepEqual(cfg, want) {
			t.Errorf("%s: commented file loads as %+v, want %+v", addr, cfg, want)
		}
	}
}

// TestDefaultServerYAMLAudit: a fresh install has an operation log inside its
// data directory, with the default retention (D325) and rotation size: the
// file does not set audit.log, the log is always on under data (D905).
func TestDefaultServerYAMLAudit(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(path, []byte(DefaultServerYAML(dataDir, defaults.DefaultListenAddress)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Audit.Log != "" {
		t.Errorf("audit.log = %q, want it unset", cfg.Audit.Log)
	}
	if want := filepath.Join(dataDir, "audit", "audit.log"); cfg.AuditLogPath() != want {
		t.Errorf("AuditLogPath() = %q, want %q", cfg.AuditLogPath(), want)
	}
	if cfg.Audit.RetentionDays != config.DefaultAuditRetentionDays {
		t.Errorf("retention_days = %d, want %d", cfg.Audit.RetentionDays, config.DefaultAuditRetentionDays)
	}
	if cfg.Audit.MaxSegmentBytes != config.DefaultAuditMaxSegmentBytes {
		t.Errorf("max_segment_bytes = %d, want %d", cfg.Audit.MaxSegmentBytes, config.DefaultAuditMaxSegmentBytes)
	}
}

// TestDefaultServerYAMLAuthMode: a loopback server pins auth.mode "off" so a
// CARTOGRAPHER_TOKENS meant for another server cannot turn authentication on
// (D268); an address reachable from the network keeps "auto" and with it the
// env tokens, since there "off" would expose the server.
func TestDefaultServerYAMLAuthMode(t *testing.T) {
	cases := []struct {
		addr     string
		wantMode string
	}{
		{"127.0.0.1:39273", "off"},
		{"localhost:39273", "off"},
		{"[::1]:39273", "off"},
		{":39273", "auto"},
		{"0.0.0.0:39273", "auto"},
		{"192.0.2.10:39273", "auto"},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			t.Setenv("CARTOGRAPHER_TOKENS", "remote-token")
			t.Setenv("CARTOGRAPHER_AUTH", "")
			path := filepath.Join(t.TempDir(), "server.yaml")
			if err := os.WriteFile(path, []byte(DefaultServerYAML("/data", tc.addr)), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatalf("config.Load: %v", err)
			}
			config.FromEnv(cfg)
			if cfg.Auth.Mode != tc.wantMode {
				t.Errorf("auth.mode = %q, want %q", cfg.Auth.Mode, tc.wantMode)
			}
			if len(cfg.Auth.Tokens) != 1 {
				t.Errorf("env tokens = %d, want 1: the env merge itself is unchanged", len(cfg.Auth.Tokens))
			}
		})
	}
}

func TestProbeAuthRequired(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
	}{{http.StatusUnauthorized, true}, {http.StatusOK, false}, {http.StatusMethodNotAllowed, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "" {
				t.Errorf("probe hit %s with Authorization %q", r.URL.Path, r.Header.Get("Authorization"))
			}
			w.WriteHeader(tc.status)
		}))
		got, err := ProbeAuthRequired(strings.TrimPrefix(srv.URL, "http://"), time.Second)
		srv.Close()
		if err != nil || got != tc.want {
			t.Errorf("status %d: ProbeAuthRequired = %v, %v; want %v", tc.status, got, err, tc.want)
		}
	}
	if _, err := ProbeAuthRequired("", time.Second); err == nil {
		t.Error("an empty address must be an error, not a verdict")
	}
}

// withTestHome redirects userHomeDir/goos for the duration of the test, and
// neutralises getenv so the Windows paths resolve through their documented
// fallback instead of through whatever %APPDATA% the host happens to have. A
// test that wants the environment reads it back with withTestEnv.
func withTestHome(t *testing.T, os_ string) string {
	t.Helper()
	home := t.TempDir()
	origHome, origGOOS, origGetenv := userHomeDir, goos, getenv
	userHomeDir = func() (string, error) { return home, nil }
	goos = os_
	getenv = func(string) string { return "" }
	// Every tool is "installed" unless a test says otherwise (the backend
	// probe and RemoveLegacyDoctorTimer ask lookPath), and the account's home is
	// not the temp HOME, so a Linux test is a sandboxed one: systemd, files
	// only (#683).
	origLook, origAcct := lookPath, accountHome
	lookPath = func(n string) (string, error) { return "/usr/bin/" + n, nil }
	accountHome = func() (string, error) { return "/nonexistent-account-home", nil }
	// Not in WSL, whatever the host is: a suite run inside a distro must not
	// register a keep-alive task (wslkeepalive_test.go pretends when it needs to).
	origWSL := wslDetect
	wslDetect = func() wsl.Info { return wsl.Info{} }
	origUnload, origUnloadPoll := launchdUnloadTimeout, launchdUnloadPoll
	launchdUnloadTimeout, launchdUnloadPoll = 50*time.Millisecond, time.Millisecond
	origBackoff := launchdBootstrapBackoff
	launchdBootstrapBackoff = time.Microsecond
	t.Cleanup(func() {
		launchdBootstrapBackoff = origBackoff
		lookPath, accountHome, wslDetect = origLook, origAcct, origWSL
		userHomeDir, goos, getenv = origHome, origGOOS, origGetenv
		launchdUnloadTimeout, launchdUnloadPoll = origUnload, origUnloadPoll
	})
	// The rest of the host a Windows stop consults (D266): a real dial would
	// reach whatever the test machine has listening on the default port, the
	// production budgets would make a never-exiting stub cost half a minute,
	// and the fallback notice would land in the test output.
	origAnswers, origDrain, origKill, origPoll, origSleep, origNotice := serveAddrAnswers, windowsDrainTimeout, windowsKillTimeout, windowsDrainPoll, windowsSleep, noticef
	serveAddrAnswers = func(string) bool { return false }
	origListener := listenerAt
	listenerAt = func(string) ListenerState { return ListenerNone }
	windowsDrainTimeout, windowsKillTimeout, windowsDrainPoll = 50*time.Millisecond, 50*time.Millisecond, time.Millisecond
	// The waits count polls, not elapsed time (#1339): no real sleep, so a
	// slow runner cannot exhaust a budget before a fake process has exited.
	windowsSleep = func(time.Duration) {}
	noticef = func(string, ...any) {}
	t.Cleanup(func() {
		listenerAt = origListener
		serveAddrAnswers, windowsDrainTimeout, windowsKillTimeout, windowsDrainPoll, windowsSleep, noticef = origAnswers, origDrain, origKill, origPoll, origSleep, origNotice
	})
	return home
}

// withTestEnv makes getenv answer from a map for the duration of the test.
func withTestEnv(t *testing.T, env map[string]string) {
	t.Helper()
	orig := getenv
	getenv = func(k string) string { return env[k] }
	t.Cleanup(func() { getenv = orig })
}

func TestConfigPath(t *testing.T) {
	home := withTestHome(t, "darwin")
	got, err := ConfigPath()
	if err != nil {
		t.Fatalf("ConfigPath: %v", err)
	}
	want := filepath.Join(home, ".config", "cartographer", "server.yaml")
	if got != want {
		t.Errorf("ConfigPath() = %q, want %q", got, want)
	}
}

func TestLaunchdPaths(t *testing.T) {
	home := withTestHome(t, "darwin")
	plist, err := LaunchdPlistPath()
	if err != nil {
		t.Fatalf("LaunchdPlistPath: %v", err)
	}
	if want := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist"); plist != want {
		t.Errorf("LaunchdPlistPath() = %q, want %q", plist, want)
	}
	logPath, err := LaunchdLogPath()
	if err != nil {
		t.Fatalf("LaunchdLogPath: %v", err)
	}
	if want := filepath.Join(home, "Library", "Logs", "cartographer", "server.log"); logPath != want {
		t.Errorf("LaunchdLogPath() = %q, want %q", logPath, want)
	}
}

func TestSystemdUnitPath(t *testing.T) {
	home := withTestHome(t, "linux")
	got, err := SystemdUnitPath()
	if err != nil {
		t.Fatalf("SystemdUnitPath: %v", err)
	}
	want := filepath.Join(home, ".config", "systemd", "user", "cartographer.service")
	if got != want {
		t.Errorf("SystemdUnitPath() = %q, want %q", got, want)
	}
}

// stubRunner records every invocation and returns "" with a nil error,
// simulating a successful launchctl/systemctl call.
type stubRunner struct {
	calls [][]string
	fail  map[string]bool // command name (joined with " ") -> force error
	// unloaded models launchd: after a bootout the job is gone, so `print`
	// fails until the next bootstrap (what bootoutAndWait waits for).
	unloaded bool
}

func (s *stubRunner) run(name string, args ...string) (string, error) {
	call := append([]string{name}, args...)
	s.calls = append(s.calls, call)
	key := strings.Join(call, " ")
	if name == "launchctl" && len(args) > 0 {
		switch args[0] {
		case "bootout":
			s.unloaded = true
		case "bootstrap":
			s.unloaded = false
		case "print":
			if s.unloaded {
				return "", errNotLoaded
			}
		}
	}
	for pat := range s.fail {
		if strings.Contains(key, pat) {
			return "", errNotLoaded
		}
	}
	return "", nil
}

var errNotLoaded = &stubError{"not loaded"}

type stubError struct{ msg string }

func (e *stubError) Error() string { return e.msg }

func newTestManager() (*Manager, *stubRunner) {
	s := &stubRunner{}
	return &Manager{run: s.run}, s
}

func TestInstall_GeneratesConfigAndPlist_Darwin(t *testing.T) {
	home := withTestHome(t, "darwin")
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "cartographer")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origExecutable := osExecutable
	osExecutable = func() (string, error) { return binPath, nil }
	t.Cleanup(func() { osExecutable = origExecutable })

	dataDir := filepath.Join(home, "cartographer-data")
	m, stub := newTestManager()
	warnings, err := m.Install(InstallOptions{DataDir: dataDir, HTTPAddr: "127.0.0.1:39273"})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("unexpected warnings on fresh install: %v", warnings)
	}

	configPath := filepath.Join(home, ".config", "cartographer", "server.yaml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("config not written: %v", err)
	}
	if !strings.Contains(string(data), `data: `+strconv.Quote(dataDir)) {
		t.Errorf("config content = %q, want data: %s", data, strconv.Quote(dataDir))
	}
	if _, err := os.Stat(dataDir); err != nil {
		t.Errorf("data dir not created: %v", err)
	}

	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
	if _, err := os.Stat(plistPath); err != nil {
		t.Fatalf("plist not written: %v", err)
	}

	var gotBootstrap bool
	for _, c := range stub.calls {
		if len(c) > 1 && c[0] == "launchctl" && c[1] == "bootstrap" {
			gotBootstrap = true
		}
	}
	if !gotBootstrap {
		t.Errorf("expected launchctl bootstrap call, got calls: %v", stub.calls)
	}
}

// TestInstall_PrefersStableCaskroomSymlink covers the D83 fix: the plist
// must record the stable Homebrew symlink, not the versioned Caskroom path
// os.Executable() resolves to (which brew upgrade removes on every version
// bump, breaking the service until `service install` is re-run).
func TestInstall_PrefersStableCaskroomSymlink(t *testing.T) {
	home := withTestHome(t, "darwin")

	// Fake Caskroom layout: the real binary lives under a versioned dir,
	// and a stable symlink (mirroring /opt/homebrew/bin/cartographer)
	// points at it.
	caskDir := filepath.Join(home, "Caskroom", "cartographer", "0.1.0")
	if err := os.MkdirAll(caskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realBin := filepath.Join(caskDir, "cartographer")
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	stableSymlink := filepath.Join(home, "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(stableSymlink), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, stableSymlink); err != nil {
		t.Fatal(err)
	}

	origSymlinks := stableBinSymlinks
	stableBinSymlinks = []string{stableSymlink}
	t.Cleanup(func() { stableBinSymlinks = origSymlinks })

	origExecutable := osExecutable
	// os.Executable() as invoked returns the versioned Caskroom path.
	osExecutable = func() (string, error) { return realBin, nil }
	t.Cleanup(func() { osExecutable = origExecutable })

	m, _ := newTestManager()
	if _, err := m.Install(InstallOptions{DataDir: filepath.Join(home, "data"), HTTPAddr: "127.0.0.1:39273"}); err != nil {
		t.Fatalf("Install: %v", err)
	}

	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
	plist, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("plist not written: %v", err)
	}
	if !strings.Contains(string(plist), stableSymlink) {
		t.Errorf("plist = %q, want it to contain the stable symlink %q", plist, stableSymlink)
	}
	if strings.Contains(string(plist), realBin) {
		t.Errorf("plist = %q, must not contain the versioned Caskroom path %q", plist, realBin)
	}
}

// TestInstall_PrefersStableLinuxbrewSymlink: on Linux os.Executable returns the
// resolved keg file, so no fixed literal matches it; the prefix is derived from
// the Cellar path and its bin/ symlink recorded (Linuxbrew, any prefix).
func TestInstall_PrefersStableLinuxbrewSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linuxbrew layout: the unit's ExecStart is quoted for a unix path")
	}
	home := withTestHome(t, "linux")
	prefix := filepath.Join(home, ".linuxbrew")
	kegBin := filepath.Join(prefix, "Cellar", "cartographer", "0.30.0", "bin")
	if err := os.MkdirAll(kegBin, 0o755); err != nil {
		t.Fatal(err)
	}
	realBin := filepath.Join(kegBin, "cartographer")
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(prefix, "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, stable); err != nil {
		t.Fatal(err)
	}
	origExecutable := osExecutable
	osExecutable = func() (string, error) { return realBin, nil }
	t.Cleanup(func() { osExecutable = origExecutable })

	if got := resolveStableBinPath(realBin); got != stable {
		t.Fatalf("resolveStableBinPath = %q, want %q", got, stable)
	}
	m, _ := newTestManager()
	if _, err := m.Install(InstallOptions{DataDir: filepath.Join(home, "data"), HTTPAddr: "127.0.0.1:39273"}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	unit, err := os.ReadFile(filepath.Join(home, ".config", "systemd", "user", "cartographer.service"))
	if err != nil {
		t.Fatalf("unit not written: %v", err)
	}
	if !strings.Contains(string(unit), "ExecStart="+stable+" ") {
		t.Errorf("unit = %q, want ExecStart with %q", unit, stable)
	}
	if strings.Contains(string(unit), "/Cellar/") {
		t.Errorf("unit = %q, must not hold the versioned Cellar path", unit)
	}
}

// The opt/ link is the second stable form; a keg with no link stays as is.
func TestResolveStableBinPath_LinuxbrewOptAndNone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linuxbrew layout: the unit's ExecStart is quoted for a unix path")
	}
	withTestHome(t, "linux")
	prefix := t.TempDir()
	realBin := filepath.Join(prefix, "Cellar", "cartographer", "1.0", "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(realBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveStableBinPath(realBin); got != realBin {
		t.Errorf("no link: got %q, want unchanged", got)
	}
	opt := filepath.Join(prefix, "opt", "cartographer", "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(opt), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, opt); err != nil {
		t.Fatal(err)
	}
	if got := resolveStableBinPath(realBin); got != opt {
		t.Errorf("opt link: got %q, want %q", got, opt)
	}
}

func TestInstall_ExistingConfigNotOverwritten_WarnsOnExplicitFlags(t *testing.T) {
	home := withTestHome(t, "darwin")
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "cartographer")
	os.WriteFile(binPath, []byte("x"), 0o755)
	origExecutable := osExecutable
	osExecutable = func() (string, error) { return binPath, nil }
	t.Cleanup(func() { osExecutable = origExecutable })

	configPath := filepath.Join(home, ".config", "cartographer", "server.yaml")
	os.MkdirAll(filepath.Dir(configPath), 0o755)
	customDataDir := filepath.Join(home, "custom")
	// A generated service must never migrate this persisted pre-D112 endpoint.
	existing := "http: \"127.0.0.1:8080\"\ndata: " + customDataDir + "\n"
	if err := os.WriteFile(configPath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	m, _ := newTestManager()
	warnings, err := m.Install(InstallOptions{DataDir: filepath.Join(home, "data"), HTTPAddr: defaults.DefaultListenAddress, DataExplicit: true, HTTPExplicit: true})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(warnings) == 0 {
		t.Error("expected a warning when --data is explicit but config already exists")
	}

	got, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != existing {
		t.Errorf("existing config was modified: %q", got)
	}
	if _, err := os.Stat(customDataDir); err != nil {
		t.Errorf("existing config's data dir not created: %v", err)
	}
}

func TestInstall_Idempotent(t *testing.T) {
	home := withTestHome(t, "darwin")
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "cartographer")
	os.WriteFile(binPath, []byte("x"), 0o755)
	origExecutable := osExecutable
	osExecutable = func() (string, error) { return binPath, nil }
	t.Cleanup(func() { osExecutable = origExecutable })

	m, _ := newTestManager()
	opts := InstallOptions{DataDir: filepath.Join(home, "data"), HTTPAddr: "127.0.0.1:39273"}
	if _, err := m.Install(opts); err != nil {
		t.Fatalf("first Install: %v", err)
	}
	if _, err := m.Install(opts); err != nil {
		t.Fatalf("second Install: %v", err)
	}
}

func TestUninstall_RemovesPlist(t *testing.T) {
	home := withTestHome(t, "darwin")
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
	os.MkdirAll(filepath.Dir(plistPath), 0o755)
	os.WriteFile(plistPath, []byte("<plist/>"), 0o644)

	m, stub := newTestManager()
	if err := m.Uninstall(false); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Errorf("plist still present after uninstall")
	}
	var gotBootout bool
	for _, c := range stub.calls {
		if len(c) > 1 && c[0] == "launchctl" && c[1] == "bootout" {
			gotBootout = true
		}
	}
	if !gotBootout {
		t.Errorf("expected launchctl bootout call, got %v", stub.calls)
	}
}

// keepTray leaves the status icon a client still uses: the service goes, the
// tray definition stays; without it both go.
func TestUninstall_KeepTray(t *testing.T) {
	for _, keep := range []bool{true, false} {
		home := withTestHome(t, "darwin")
		plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
		trayPath := filepath.Join(home, "Library", "LaunchAgents", trayLaunchdLabel+".plist")
		os.MkdirAll(filepath.Dir(plistPath), 0o755)
		os.WriteFile(plistPath, []byte("<plist/>"), 0o644)
		os.WriteFile(trayPath, []byte("<plist/>"), 0o644)

		m, _ := newTestManager()
		if err := m.Uninstall(keep); err != nil {
			t.Fatalf("Uninstall(%v): %v", keep, err)
		}
		if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
			t.Errorf("keep=%v: the service definition must go", keep)
		}
		if _, err := os.Stat(trayPath); (err == nil) != keep {
			t.Errorf("keep=%v: tray definition present=%v", keep, err == nil)
		}
	}
}

func TestUninstall_ConfigNotTouched(t *testing.T) {
	home := withTestHome(t, "darwin")
	configPath := filepath.Join(home, ".config", "cartographer", "server.yaml")
	os.MkdirAll(filepath.Dir(configPath), 0o755)
	os.WriteFile(configPath, []byte("data: /data\n"), 0o644)

	m, _ := newTestManager()
	if err := m.Uninstall(false); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Errorf("config was removed by Uninstall: %v", err)
	}
}

// launchctlPrintRunning and launchctlPrintStopped are the shape of `launchctl print gui/<uid>/<label>`: the job's
// own properties sit one tab deep, nested blocks (here the event trigger) carry
// their own, unrelated `state =` lines.
const launchctlPrintRunning = "gui/501/com.cartographer.serve = {\n\tactive count = 1\n\tpath = /Users/user/Library/LaunchAgents/com.cartographer.serve.plist\n\ttype = LaunchAgent\n\tstate = running\n\n\tprogram = /usr/local/bin/cartographer\n\tpid = 4242\n\tevent triggers = {\n\t\tcom.example => {\n\t\t\tstate = not running\n\t\t}\n\t}\n}\n"

const launchctlPrintStopped = "gui/501/com.cartographer.serve = {\n\tactive count = 0\n\tpath = /Users/user/Library/LaunchAgents/com.cartographer.serve.plist\n\ttype = LaunchAgent\n\tstate = not running\n\n\tprogram = /usr/local/bin/cartographer\n\tlast exit code = 0\n}\n"

const launchctlPrintDisabledOff = "disabled services = {\n\t\"com.example.other\" => disabled\n\t\"com.cartographer.serve\" => enabled\n}\n"
const launchctlPrintDisabledOn = "disabled services = {\n\t\"com.example.other\" => enabled\n\t\"com.cartographer.serve\" => disabled\n}\n"

// printRunner answers `launchctl print` with out and `print-disabled` with dis.
type printRunner struct{ out, dis string }

func (p printRunner) run(name string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "print-disabled" {
		return p.dis, nil
	}
	return p.out, nil
}

// A stopped macOS service stays registered (disabled): Status must report it
// stopped, or `service status` never exits 3 and upgrade-repair tries to replace
// a job launchd will not relaunch (#1006).
func TestStatus_Darwin_StoppedVsRunning(t *testing.T) {
	for _, tc := range []struct {
		name, out, dis string
		running        bool
	}{
		{"running", launchctlPrintRunning, launchctlPrintDisabledOff, true},
		{"stopped", launchctlPrintStopped, launchctlPrintDisabledOn, false},
		{"stopped, state not yet settled", "gui/501/x = {\n\tstate = spawn scheduled\n}\n", launchctlPrintDisabledOn, false},
		{"not running but enabled", launchctlPrintStopped, launchctlPrintDisabledOff, false},
		{"spawn scheduled, enabled", "gui/501/x = {\n\tstate = spawn scheduled\n}\n", launchctlPrintDisabledOff, true},
		{"alive but disabled by hand", launchctlPrintRunning, launchctlPrintDisabledOn, true},
		{"unparsable output", "something else", "something else", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := withTestHome(t, "darwin")
			plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
			os.MkdirAll(filepath.Dir(plistPath), 0o755)
			os.WriteFile(plistPath, []byte("<plist/>"), 0o644)
			m := &Manager{run: printRunner{tc.out, tc.dis}.run}
			st, err := m.Status(filepath.Join(home, "server.yaml"))
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if !st.Installed || st.Running != tc.running {
				t.Errorf("Installed=%v Running=%v, want true/%v", st.Installed, st.Running, tc.running)
			}
		})
	}
}

func TestStatus_NotInstalled(t *testing.T) {
	withTestHome(t, "darwin")
	m, stub := newTestManager()
	stub.fail = map[string]bool{"launchctl print": true}

	st, err := m.Status("")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Installed {
		t.Error("Installed should be false with no plist on disk")
	}
	if st.Running {
		t.Error("Running should be false when launchctl print fails")
	}
}

func TestStatus_InstalledAndRunning(t *testing.T) {
	home := withTestHome(t, "darwin")
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
	os.MkdirAll(filepath.Dir(plistPath), 0o755)
	os.WriteFile(plistPath, []byte("<plist/>"), 0o644)

	configPath := filepath.Join(home, ".config", "cartographer", "server.yaml")
	os.MkdirAll(filepath.Dir(configPath), 0o755)
	// A service installed before D112 may still listen on 8080; status reports
	// the persisted value rather than substituting the new default.
	os.WriteFile(configPath, []byte("http: \"127.0.0.1:8080\"\n"), 0o644)

	m, _ := newTestManager() // stub run() succeeds unconditionally
	st, err := m.Status(configPath)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Installed {
		t.Error("Installed should be true, plist is on disk")
	}
	if !st.Running {
		t.Error("Running should be true, stub run() succeeds")
	}
	if st.HTTPAddr != "127.0.0.1:8080" {
		t.Errorf("HTTPAddr = %q, want preserved 127.0.0.1:8080", st.HTTPAddr)
	}
}

func TestHealthURL(t *testing.T) {
	cases := map[string]string{
		"":                  "",
		":39273":            "http://127.0.0.1:39273/health",
		"127.0.0.1:39273":   "http://127.0.0.1:39273/health",
		"0.0.0.0:9090":      "http://0.0.0.0:9090/health",
		"not-a-valid-value": "",
	}
	for addr, want := range cases {
		if got := healthURL(addr); got != want {
			t.Errorf("healthURL(%q) = %q, want %q", addr, got, want)
		}
	}
}

// TestStatus_UIURL: the UI address is reported only for an installed service
// in HTTP mode with web.enabled on (D227). An empty value must mean "there is
// no UI", never "the UI is down".
func TestStatus_UIURL(t *testing.T) {
	cases := []struct {
		name      string
		installed bool
		config    string
		want      string
	}{
		{"installed, web on by default", true, "http: \"127.0.0.1:39273\"\n", "http://127.0.0.1:39273/ui/"},
		{"installed, web disabled", true, "http: \"127.0.0.1:39273\"\nweb:\n  enabled: false\n", ""},
		{"installed, stdio transport", true, "kb: /tmp/kb\n", ""},
		{"not installed", false, "http: \"127.0.0.1:39273\"\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := withTestHome(t, "darwin")
			if tc.installed {
				plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
				os.MkdirAll(filepath.Dir(plistPath), 0o755)
				os.WriteFile(plistPath, []byte("<plist/>"), 0o644)
			}
			configPath := filepath.Join(home, "server.yaml")
			if err := os.WriteFile(configPath, []byte(tc.config), 0o644); err != nil {
				t.Fatal(err)
			}
			m, _ := newTestManager()
			st, err := m.Status(configPath)
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if st.UIURL != tc.want {
				t.Errorf("UIURL = %q, want %q", st.UIURL, tc.want)
			}
		})
	}
}

// AC-tls-native-19: with tls.enabled the status UI address (hence the tray's)
// is https; with it off it is the http one.
func TestStatusUIURLHTTPSWithTLS(t *testing.T) {
	for _, tc := range []struct{ name, config, want string }{
		{"tls on", "http: \"127.0.0.1:39273\"\ntls:\n  enabled: true\n", "https://127.0.0.1:39273/ui/"},
		{"tls off", "http: \"127.0.0.1:39273\"\n", "http://127.0.0.1:39273/ui/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := withTestHome(t, "darwin")
			plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
			os.MkdirAll(filepath.Dir(plistPath), 0o755)
			os.WriteFile(plistPath, []byte("<plist/>"), 0o644)
			configPath := filepath.Join(home, "server.yaml")
			if err := os.WriteFile(configPath, []byte(tc.config), 0o644); err != nil {
				t.Fatal(err)
			}
			m, _ := newTestManager()
			st, err := m.Status(configPath)
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if st.UIURL != tc.want {
				t.Errorf("UIURL = %q, want %q", st.UIURL, tc.want)
			}
		})
	}
}

// TestUnsupportedPlatform is the canary for a GOOS this package has no branch
// for: every method must refuse it outright rather than half-work. It used to
// use "windows", which is now a supported platform (D217) — the guarantee is
// about the *default* case, so it needs a GOOS that is genuinely unhandled.
// Go builds for plan9, so it is a real value rather than a made-up one.
func TestUnsupportedPlatform(t *testing.T) {
	withTestHome(t, "plan9")
	m, _ := newTestManager()
	if _, err := m.Install(InstallOptions{}); err == nil {
		t.Error("Install on unsupported platform should error")
	}
	if err := m.Uninstall(false); err == nil {
		t.Error("Uninstall on unsupported platform should error")
	}
	if err := m.Start(); err == nil {
		t.Error("Start on unsupported platform should error")
	}
	if err := m.Stop(); err == nil {
		t.Error("Stop on unsupported platform should error")
	}
	if err := m.Restart(); err == nil {
		t.Error("Restart on unsupported platform should error")
	}
	if _, err := m.Status(""); err == nil {
		t.Error("Status on unsupported platform should error")
	}
	if _, err := m.EffectiveConfigPath(""); err == nil {
		t.Error("EffectiveConfigPath on unsupported platform should error")
	}
	if err := m.signalGraceful(); err == nil {
		t.Error("signalGraceful on unsupported platform should error")
	}
	if err := m.InstallSyncTimer(0); err == nil {
		t.Error("InstallSyncTimer on unsupported platform should error")
	}
	if err := m.UninstallSyncTimer(); err == nil {
		t.Error("UninstallSyncTimer on unsupported platform should error")
	}
	if _, err := m.SyncTimerStatus(); err == nil {
		t.Error("SyncTimerStatus on unsupported platform should error")
	}
}

// --- WP1: EffectiveConfigPath, Replace ---------------------------------

func TestEffectiveConfigPath_ExplicitOverrideWins(t *testing.T) {
	withTestHome(t, "darwin")
	m, _ := newTestManager()
	got, err := m.EffectiveConfigPath("/explicit/server.yaml")
	if err != nil {
		t.Fatalf("EffectiveConfigPath: %v", err)
	}
	if got != "/explicit/server.yaml" {
		t.Errorf("EffectiveConfigPath = %q, want the explicit override", got)
	}
}

func TestEffectiveConfigPath_NoInstalledDefinitionUsesStandardPath(t *testing.T) {
	home := withTestHome(t, "darwin")
	m, _ := newTestManager()
	got, err := m.EffectiveConfigPath("")
	if err != nil {
		t.Fatalf("EffectiveConfigPath: %v", err)
	}
	want := filepath.Join(home, ".config", "cartographer", "server.yaml")
	if got != want {
		t.Errorf("EffectiveConfigPath = %q, want standard path %q", got, want)
	}
}

func TestEffectiveConfigPath_DiscoversGeneratedDarwinPlist(t *testing.T) {
	home := withTestHome(t, "darwin")
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
	os.MkdirAll(filepath.Dir(plistPath), 0o755)
	custom := filepath.Join(home, "custom", "server.yaml")
	plist := RenderLaunchdPlist("/usr/local/bin/cartographer", custom, filepath.Join(home, "log"))
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}

	m, _ := newTestManager()
	got, err := m.EffectiveConfigPath("")
	if err != nil {
		t.Fatalf("EffectiveConfigPath: %v", err)
	}
	if got != custom {
		t.Errorf("EffectiveConfigPath = %q, want the plist's --config argument %q", got, custom)
	}
}

func TestEffectiveConfigPath_DiscoversGeneratedLinuxUnit(t *testing.T) {
	home := withTestHome(t, "linux")
	unitPath := filepath.Join(home, ".config", "systemd", "user", "cartographer.service")
	os.MkdirAll(filepath.Dir(unitPath), 0o755)
	custom := filepath.Join(home, "custom", "server.yaml")
	unit := RenderSystemdUnit("/usr/local/bin/cartographer", custom)
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}

	m, _ := newTestManager()
	got, err := m.EffectiveConfigPath("")
	if err != nil {
		t.Fatalf("EffectiveConfigPath: %v", err)
	}
	if got != custom {
		t.Errorf("EffectiveConfigPath = %q, want the unit's --config argument %q", got, custom)
	}
}

func TestEffectiveConfigPath_MalformedPlistFails(t *testing.T) {
	home := withTestHome(t, "darwin")
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
	os.MkdirAll(filepath.Dir(plistPath), 0o755)
	if err := os.WriteFile(plistPath, []byte("<plist><dict>not a real definition</dict></plist>"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, _ := newTestManager()
	if _, err := m.EffectiveConfigPath(""); err == nil {
		t.Error("EffectiveConfigPath should fail on a malformed installed plist")
	}
}

func TestEffectiveConfigPath_MalformedUnitFails(t *testing.T) {
	home := withTestHome(t, "linux")
	unitPath := filepath.Join(home, ".config", "systemd", "user", "cartographer.service")
	os.MkdirAll(filepath.Dir(unitPath), 0o755)
	if err := os.WriteFile(unitPath, []byte("[Unit]\nDescription=broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, _ := newTestManager()
	if _, err := m.EffectiveConfigPath(""); err == nil {
		t.Error("EffectiveConfigPath should fail on a malformed installed unit")
	}
}

// healthServer starts an httptest server whose /health handler returns
// statuses in sequence (repeating the last one once exhausted), and reports
// how many requests it received.
type healthServer struct {
	*httptest.Server
	requests int32
}

func newHealthServer(t *testing.T, responses ...func(w http.ResponseWriter)) *healthServer {
	t.Helper()
	hs := &healthServer{}
	var idx int32
	hs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hs.requests, 1)
		i := atomic.AddInt32(&idx, 1) - 1
		if int(i) >= len(responses) {
			i = int32(len(responses) - 1)
		}
		responses[i](w)
	}))
	t.Cleanup(hs.Close)
	return hs
}

func healthOK(version string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(HealthStatus{Status: "ok", Version: version})
	}
}

func healthNonOK() func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }
}

func healthMalformed() func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("not json"))
	}
}

// writeReplaceConfig writes a minimal config YAML pointing at srv's address
// and returns its path.
func writeReplaceConfig(t *testing.T, home, httpAddr string) string {
	t.Helper()
	configPath := filepath.Join(home, ".config", "cartographer", "server.yaml")
	os.MkdirAll(filepath.Dir(configPath), 0o755)
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("http: %q\n", httpAddr)), 0o644); err != nil {
		t.Fatal(err)
	}
	return configPath
}

func serverAddr(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestReplace_DarwinSendsLaunchctlKillSIGTERM(t *testing.T) {
	home := withTestHome(t, "darwin")
	srv := newHealthServer(t, healthOK("v1.2.3"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, stub := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	var gotKill bool
	for _, c := range stub.calls {
		if len(c) >= 2 && c[0] == "launchctl" && c[1] == "kill" {
			gotKill = true
			if !(len(c) >= 3 && c[2] == "SIGTERM") {
				t.Errorf("launchctl kill call = %v, want SIGTERM", c)
			}
		}
		if len(c) >= 2 && c[0] == "launchctl" && c[1] == "kickstart" {
			t.Errorf("Replace must not use launchctl kickstart -k, got %v", c)
		}
	}
	if !gotKill {
		t.Errorf("expected a launchctl kill call, got %v", stub.calls)
	}
}

func TestReplace_LinuxSelectsSystemctlRestart(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthOK("v1.2.3"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, stub := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	var gotRestart bool
	for _, c := range stub.calls {
		if len(c) >= 3 && c[0] == "systemctl" && c[1] == "--user" && c[2] == "restart" {
			gotRestart = true
		}
	}
	if !gotRestart {
		t.Errorf("expected a systemctl --user restart call, got %v", stub.calls)
	}
}

func TestReplace_RetriesConnectionRefusal(t *testing.T) {
	home := withTestHome(t, "linux")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens on addr from here on: connection refused

	configPath := writeReplaceConfig(t, home, addr)
	m, _ := newTestManager()
	start := time.Now()
	err = m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 100 * time.Millisecond, PollInterval: 20 * time.Millisecond})
	if err == nil {
		t.Fatal("Replace should fail when the server is never reachable")
	}
	if elapsed := time.Since(start); elapsed < 80*time.Millisecond {
		t.Errorf("connection refusal should be retried until the timeout (~100ms), took %s", elapsed)
	}
}

func TestReplace_RetriesNonOKThenOldVersionThenMatches(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthNonOK(), healthOK("v1.0.0"), healthOK("v1.2.3"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, _ := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: time.Second, PollInterval: 5 * time.Millisecond}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := atomic.LoadInt32(&srv.requests); got < 3 {
		t.Errorf("expected at least 3 requests (non-200, old version, match), got %d", got)
	}
}

func TestReplace_MatchingVersionSucceeds(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthOK("v1.2.3"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, _ := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
}

func TestReplace_DevVersionRequiresHealthOnly(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthOK("v9.9.9")) // different from "dev", must still succeed
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, _ := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "dev", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace with dev expected version: %v", err)
	}
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace with empty expected version: %v", err)
	}
}

func TestReplace_MalformedHealthFailsFast(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthMalformed())
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, _ := newTestManager()
	start := time.Now()
	err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 30 * time.Second, PollInterval: 10 * time.Millisecond})
	if err == nil {
		t.Fatal("Replace should fail on a malformed /health response")
	}
	// The bound only tells "verdict at the first answer" from "retried until
	// Timeout": a loaded Windows runner took 2s for one probe (#2839).
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("malformed /health should fail fast, took %s", elapsed)
	}
}

func TestReplace_TimeoutIncludesLastObserved(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthOK("v1.0.0")) // never matches expected
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, _ := newTestManager()
	err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 50 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	if err == nil {
		t.Fatal("Replace should time out when the version never matches")
	}
	for _, want := range []string{serverAddr(srv.Server), "v1.2.3", "v1.0.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("timeout error = %q, want it to contain %q", err, want)
		}
	}
}

func TestReplace_ZeroKBsMatchingHealthSucceeds(t *testing.T) {
	// /health is 200 status:"ok" regardless of mounted KBs (D84); Replace
	// must not require a kbs field or any KB-related content.
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthOK("v1.2.3"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))

	m, _ := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace with zero mounted KBs: %v", err)
	}
}

func TestReplace_MalformedConfigFailsBeforeSignaling(t *testing.T) {
	home := withTestHome(t, "linux")
	configPath := filepath.Join(home, "server.yaml")
	if err := os.WriteFile(configPath, []byte("not: [valid yaml"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, stub := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3"}); err == nil {
		t.Fatal("Replace should fail on a malformed config")
	}
	if len(stub.calls) != 0 {
		t.Errorf("Replace must not signal the process before the config is validated, got calls: %v", stub.calls)
	}
}

func TestReplace_RefusedRegistryFailsBeforeSignaling(t *testing.T) {
	home := withTestHome(t, "linux")
	configPath := filepath.Join(home, "server.yaml")
	for _, block := range []string{"registry: {}\n", "registry:\n  kb: kb-a\n  remotes: [\"https://git.example.com\"]\n"} {
		if err := os.WriteFile(configPath, []byte("http: \"127.0.0.1:39273\"\n"+block), 0o644); err != nil {
			t.Fatal(err)
		}
		m, stub := newTestManager()
		err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3"})
		if err == nil || !strings.Contains(err.Error(), "registry") {
			t.Errorf("%q: Replace = %v, want the block's error", block, err)
		}
		if len(stub.calls) != 0 {
			t.Errorf("%q: Replace signalled the process: %v", block, stub.calls)
		}
	}
}

func TestReplace_MissingHTTPAddrFailsBeforeSignaling(t *testing.T) {
	home := withTestHome(t, "linux")
	configPath := filepath.Join(home, "server.yaml")
	if err := os.WriteFile(configPath, []byte("data: /tmp/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, stub := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath}); err == nil {
		t.Fatal("Replace should fail when the config has no http address")
	}
	if len(stub.calls) != 0 {
		t.Errorf("Replace must not signal the process without an http address, got calls: %v", stub.calls)
	}
}

func TestRestart_Darwin_UsesKickstartK(t *testing.T) {
	withTestHome(t, "darwin")
	m, stub := newTestManager()
	if err := m.Restart(); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	// print (is it loaded?) → enable (Stop disables) → kickstart -k.
	if len(stub.calls) != 3 {
		t.Fatalf("Restart calls = %v, want 3", stub.calls)
	}
	if stub.calls[0][1] != "print" {
		t.Errorf("first call = %v, want launchctl print", stub.calls[0])
	}
	last := stub.calls[2]
	if last[0] != "launchctl" || last[1] != "kickstart" || last[2] != "-k" {
		t.Errorf("last call = %v, want launchctl kickstart -k", last)
	}
}

// stop must not unregister the job: bootout made `stop` then `restart` fail
// with "Could not find service ... in domain" (D156).
func TestStop_Darwin_KeepsTheJobRegistered(t *testing.T) {
	withTestHome(t, "darwin")
	m, stub := newTestManager()
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	var names []string
	for _, c := range stub.calls {
		names = append(names, strings.Join(c[:2], " "))
		if c[1] == "bootout" {
			t.Errorf("Stop must not bootout: %v", stub.calls)
		}
	}
	// disable defeats KeepAlive, then SIGTERM stops the process.
	if len(stub.calls) != 2 || stub.calls[0][1] != "disable" || stub.calls[1][1] != "kill" {
		t.Errorf("Stop calls = %v, want launchctl disable then launchctl kill (%v)", stub.calls, names)
	}
}

// A job booted out by an older version's Stop is not registered, and kickstart
// cannot revive one: restart must fall back to start.
func TestRestart_Darwin_FallsBackToStartWhenNotLoaded(t *testing.T) {
	withTestHome(t, "darwin")
	m, stub := newTestManager()
	stub.fail = map[string]bool{"launchctl print": true}
	if err := m.Restart(); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	var bootstrapped bool
	for _, c := range stub.calls {
		if c[1] == "bootstrap" {
			bootstrapped = true
		}
		if c[1] == "kickstart" && len(c) > 2 && c[2] == "-k" {
			t.Errorf("must not kickstart an unregistered job: %v", stub.calls)
		}
	}
	if !bootstrapped {
		t.Errorf("Restart calls = %v, want a launchctl bootstrap fallback", stub.calls)
	}
}

// Removing the definition is what uninstall means, so bootout stays there.
func TestUninstall_Darwin_StillBootsOut(t *testing.T) {
	withTestHome(t, "darwin")
	m, stub := newTestManager()
	_ = m.Uninstall(false)
	var found bool
	for _, c := range stub.calls {
		if c[1] == "bootout" {
			found = true
		}
	}
	if !found {
		t.Errorf("Uninstall calls = %v, want a launchctl bootout", stub.calls)
	}
}

func TestRestart_Linux_UsesSystemctlRestart(t *testing.T) {
	withTestHome(t, "linux")
	m, stub := newTestManager()
	if err := m.Restart(); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if len(stub.calls) != 1 || stub.calls[0][0] != "systemctl" || stub.calls[0][1] != "--user" || stub.calls[0][2] != "restart" {
		t.Errorf("plain Restart calls = %v, want systemctl --user restart", stub.calls)
	}
}

// --- Scheduled sync trigger (D140) ---

func TestRenderSyncUnits(t *testing.T) {
	plist := RenderSyncLaunchdPlist("/opt/homebrew/bin/cartographer", "/home/u/Library/Logs/cartographer/sync.log", 30*time.Minute)
	for _, want := range []string{
		"<string>com.cartographer.sync</string>",
		"<string>/opt/homebrew/bin/cartographer</string>",
		"<string>sync</string>",
		"<key>StartInterval</key>\n\t<integer>1800</integer>",
		"sync.log",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing %q:\n%s", want, plist)
		}
	}
	// The unattended job must never grant a trust the user did not give.
	if strings.Contains(plist, "auto-trust") {
		t.Errorf("the sync timer must not pass --auto-trust:\n%s", plist)
	}
	if got := intervalFromPlist(plist); got != 30*time.Minute {
		t.Errorf("intervalFromPlist = %v, want 30m", got)
	}

	unit := RenderSyncSystemdService("/usr/local/bin/cartographer")
	if !strings.Contains(unit, "ExecStart=/usr/local/bin/cartographer sync\n") || !strings.Contains(unit, "Type=oneshot") {
		t.Errorf("unexpected sync unit:\n%s", unit)
	}
	if strings.Contains(unit, "auto-trust") {
		t.Errorf("the sync unit must not pass --auto-trust:\n%s", unit)
	}

	timer := RenderSyncSystemdTimer(15 * time.Minute)
	for _, want := range []string{"OnUnitActiveSec=900s", "Persistent=true", "WantedBy=timers.target"} {
		if !strings.Contains(timer, want) {
			t.Errorf("timer missing %q:\n%s", want, timer)
		}
	}
	if got := intervalFromTimerUnit(timer); got != 15*time.Minute {
		t.Errorf("intervalFromTimerUnit = %v, want 15m", got)
	}
}

func TestSyncTimerInstallIsIdempotentAndUninstallable(t *testing.T) {
	home := t.TempDir()
	oldHome, oldGoos, oldExec, oldGetenv := userHomeDir, goos, osExecutable, getenv
	userHomeDir = func() (string, error) { return home, nil }
	osExecutable = func() (string, error) { return "/usr/local/bin/cartographer", nil }
	// getenv too, and not only for determinism: on the Windows runner the real
	// %LOCALAPPDATA% is set, so leaving it live would make this test write the
	// task definition into the runner's actual user profile instead of into the
	// temp home it just created.
	getenv = func(string) string { return "" }
	t.Cleanup(func() { userHomeDir, goos, osExecutable, getenv = oldHome, oldGoos, oldExec, oldGetenv })

	for _, platform := range []string{"darwin", "linux", "windows"} {
		t.Run(platform, func(t *testing.T) {
			goos = platform
			var calls []string
			unloaded := false
			m := &Manager{run: func(name string, args ...string) (string, error) {
				calls = append(calls, name+" "+strings.Join(args, " "))
				if name == "launchctl" && len(args) > 0 {
					switch args[0] {
					case "bootout":
						unloaded = true
					case "bootstrap":
						unloaded = false
					case "print":
						if unloaded {
							return "", errNotLoaded
						}
					}
				}
				return "active", nil
			}}

			paths := func() []string {
				switch platform {
				case "darwin":
					p, _ := SyncLaunchdPlistPath()
					return []string{p}
				case "windows":
					p, _ := SyncWindowsTaskPath()
					return []string{p}
				}
				svc, _ := SyncSystemdServicePath()
				timer, _ := SyncSystemdTimerPath()
				return []string{svc, timer}
			}()

			if err := m.InstallSyncTimer(20 * time.Minute); err != nil {
				t.Fatalf("InstallSyncTimer: %v", err)
			}
			for _, p := range paths {
				if _, err := os.Stat(p); err != nil {
					t.Fatalf("expected %s to exist: %v", p, err)
				}
			}
			st, err := m.SyncTimerStatus()
			if err != nil {
				t.Fatalf("SyncTimerStatus: %v", err)
			}
			if !st.Installed || st.Interval != 20*time.Minute {
				t.Errorf("status = %+v, want installed with a 20m interval", st)
			}

			// Installing again overwrites and re-registers, never errors.
			if err := m.InstallSyncTimer(20 * time.Minute); err != nil {
				t.Fatalf("second InstallSyncTimer: %v", err)
			}

			if err := m.UninstallSyncTimer(); err != nil {
				t.Fatalf("UninstallSyncTimer: %v", err)
			}
			for _, p := range paths {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("%s survived uninstall", p)
				}
			}
			// Uninstalling what is not installed is a success.
			if err := m.UninstallSyncTimer(); err != nil {
				t.Errorf("second UninstallSyncTimer: %v", err)
			}
			if len(calls) == 0 {
				t.Error("no platform command was run")
			}
		})
	}
}

// The client-side timer must never collide with the server unit's files.
func TestSyncTimerFilesAreDistinctFromServerService(t *testing.T) {
	home := t.TempDir()
	oldHome, oldGetenv := userHomeDir, getenv
	userHomeDir = func() (string, error) { return home, nil }
	getenv = func(string) string { return "" }
	t.Cleanup(func() { userHomeDir, getenv = oldHome, oldGetenv })

	serverPlist, _ := LaunchdPlistPath()
	syncPlist, _ := SyncLaunchdPlistPath()
	serverUnit, _ := SystemdUnitPath()
	syncTimer, _ := SyncSystemdTimerPath()
	syncService, _ := SyncSystemdServicePath()
	serverTask, _ := WindowsTaskPath()
	syncTask, _ := SyncWindowsTaskPath()
	serverLog, _ := WindowsLogPath()
	syncLog, _ := SyncWindowsLogPath()
	trayPlist, _ := TrayLaunchdPlistPath()
	trayTask, _ := TrayWindowsTaskPath()
	trayLog, _ := TrayWindowsLogPath()
	for _, pair := range [][2]string{
		{serverPlist, trayPlist}, {syncPlist, trayPlist},
		{serverTask, trayTask}, {syncTask, trayTask},
		{serverLog, trayLog}, {syncLog, trayLog},
		{serverPlist, syncPlist},
		{serverUnit, syncTimer},
		{serverUnit, syncService},
		{serverTask, syncTask},
		{serverLog, syncLog},
	} {
		if pair[0] == pair[1] {
			t.Errorf("the sync timer reuses the server's file: %s", pair[0])
		}
	}
}

// A launchd job and a systemd user unit inherit a minimal PATH, so a
// Homebrew-installed sops is invisible to them and every secret resolution
// fails from the definition `service install` itself generated (D156).
func TestServicePATH(t *testing.T) {
	t.Run("binary directory comes first", func(t *testing.T) {
		got := servicePATH("/opt/mytools/bin/cartographer")
		if !strings.HasPrefix(got, "/opt/mytools/bin:") {
			t.Errorf("PATH = %q, want it to start with the binary's own directory", got)
		}
	})

	t.Run("includes package manager and platform prefixes", func(t *testing.T) {
		got := servicePATH("/usr/local/bin/cartographer")
		for _, want := range []string{"/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
			if !strings.Contains(got, want) {
				t.Errorf("PATH = %q, want it to contain %q", got, want)
			}
		}
	})

	t.Run("no duplicate when the binary sits in a known prefix", func(t *testing.T) {
		got := servicePATH("/opt/homebrew/bin/cartographer")
		if n := strings.Count(got, "/opt/homebrew/bin"); n != 1 {
			t.Errorf("PATH = %q, want /opt/homebrew/bin exactly once, got %d", got, n)
		}
	})

	t.Run("no empty element without a binary path", func(t *testing.T) {
		got := servicePATH("")
		if got == "" || strings.Contains(got, "::") || strings.HasPrefix(got, ":") {
			t.Errorf("PATH = %q, want a non-empty list with no empty element", got)
		}
	})
}

func TestRenderedDefinitionsCarryTheSamePATH(t *testing.T) {
	bin := "/opt/homebrew/bin/cartographer"
	want := servicePATH(bin)

	plist := RenderLaunchdPlist(bin, "/tmp/server.yaml", "/tmp/server.log")
	for _, frag := range []string{"<key>EnvironmentVariables</key>", "<key>PATH</key>", "<string>" + want + "</string>"} {
		if !strings.Contains(plist, frag) {
			t.Errorf("plist missing %q\n---\n%s", frag, plist)
		}
	}

	unit := RenderSystemdUnit(bin, "/tmp/server.yaml")
	if !strings.Contains(unit, "Environment=PATH="+want) {
		t.Errorf("unit missing Environment=PATH=%s\n---\n%s", want, unit)
	}
}

// TestStatus_Lifecycle pins the three observable states. Two booleans admit
// a fourth combination (not installed but "running") that means nothing;
// Lifecycle is what callers should read.
func TestStatus_Lifecycle(t *testing.T) {
	cases := []struct {
		name      string
		installed bool
		loaded    bool
		want      Lifecycle
	}{
		{"absent", false, false, LifecycleNotInstalled},
		{"installed but unknown to launchd", true, false, LifecycleNotLoaded},
		{"loaded", true, true, LifecycleLoaded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := withTestHome(t, "darwin")
			if tc.installed {
				plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.cartographer.serve.plist")
				os.MkdirAll(filepath.Dir(plistPath), 0o755)
				os.WriteFile(plistPath, []byte("<plist/>"), 0o644)
			}
			m, stub := newTestManager()
			if !tc.loaded {
				stub.fail = map[string]bool{"launchctl print": true}
			}
			st, err := m.Status(filepath.Join(home, "absent.yaml"))
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if st.Lifecycle != tc.want {
				t.Errorf("Lifecycle = %q, want %q", st.Lifecycle, tc.want)
			}
		})
	}
}

// TestStatus_HealthCheckSkipped: every path that cannot probe reports that it
// did not, instead of leaving a bare Healthy: false that reads as an outage.
func TestStatus_HealthCheckSkipped(t *testing.T) {
	cases := []struct {
		name       string
		writeConf  bool
		conf       string
		wantReason string
	}{
		{"no config", false, "", HealthSkipNoConfig},
		{"unreadable config", true, "http: \"unterminated\n", HealthSkipUnreadableConfig},
		{"stdio transport", true, "kb: /tmp/kb\n", HealthSkipStdio},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := withTestHome(t, "darwin")
			configPath := filepath.Join(home, "server.yaml")
			if tc.writeConf {
				if err := os.WriteFile(configPath, []byte(tc.conf), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			m, _ := newTestManager()
			st, err := m.Status(configPath)
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if st.HealthChecked {
				t.Error("HealthChecked should be false: there was nothing to probe")
			}
			if st.HealthSkipReason != tc.wantReason {
				t.Errorf("HealthSkipReason = %q, want %q", st.HealthSkipReason, tc.wantReason)
			}
			// An empty http: means stdio, not "apply the default": reporting
			// the default listen address would probe an address nothing
			// listens on.
			if st.HTTPAddr != "" {
				t.Errorf("HTTPAddr = %q, want empty", st.HTTPAddr)
			}
			if st.Healthy {
				t.Error("Healthy must stay false when no probe ran")
			}
		})
	}
}

// TestStatus_HealthChecked: with an address configured the probe runs, and
// says so, even when the server is not up.
func TestStatus_HealthChecked(t *testing.T) {
	home := withTestHome(t, "darwin")
	configPath := filepath.Join(home, "server.yaml")
	// Port 1 on loopback: nothing listens, the probe runs and fails fast.
	if err := os.WriteFile(configPath, []byte("http: \"127.0.0.1:1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _ := newTestManager()
	st, err := m.Status(configPath)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.HealthChecked {
		t.Error("HealthChecked should be true: an address was configured")
	}
	if st.HealthSkipReason != "" {
		t.Errorf("HealthSkipReason = %q, want empty", st.HealthSkipReason)
	}
	if st.Healthy {
		t.Error("Healthy should be false: nothing listens on 127.0.0.1:1")
	}
	if st.HTTPAddr != "127.0.0.1:1" {
		t.Errorf("HTTPAddr = %q", st.HTTPAddr)
	}
}

func healthOKStartedAt(version, startedAt string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(HealthStatus{Status: "ok", Version: version, StartedAt: startedAt})
	}
}

// D266: a version check cannot tell the replacement from the old process still
// answering before it exits — with a dev or empty expected version it accepts
// anything healthy. The process's start time, read before the signal, can.
func TestReplace_WaitsForANewProcess(t *testing.T) {
	t.Run("the old process answering is not the replacement", func(t *testing.T) {
		home := withTestHome(t, "linux")
		srv := newHealthServer(t, healthOKStartedAt("v1.2.3", "t0"))
		configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))
		m, _ := newTestManager()
		err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "dev", Timeout: 50 * time.Millisecond, PollInterval: 5 * time.Millisecond})
		if err == nil {
			t.Fatal("Replace accepted the process that answered before the restart")
		}
		if !strings.Contains(err.Error(), "new process") || !strings.Contains(err.Error(), "t0") {
			t.Errorf("error = %v, want it to say the pre-restart process is still answering", err)
		}
	})
	t.Run("a new start time is the proof", func(t *testing.T) {
		home := withTestHome(t, "linux")
		// First response is the pre-signal probe; then the old process twice.
		srv := newHealthServer(t, healthOKStartedAt("v1.2.3", "t0"), healthOKStartedAt("v1.2.3", "t0"), healthOKStartedAt("v1.2.3", "t0"), healthOKStartedAt("v1.2.3", "t1"))
		configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))
		m, _ := newTestManager()
		if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: time.Second, PollInterval: 5 * time.Millisecond}); err != nil {
			t.Fatalf("Replace: %v", err)
		}
		if got := atomic.LoadInt32(&srv.requests); got < 4 {
			t.Errorf("Replace accepted a response from the old process (%d requests)", got)
		}
	})
}

func TestIsReplacement(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		want          bool
	}{
		{"", "", true}, // nothing answered before, or a server predating the field
		{"", "t1", true},
		{"t0", "t1", true},
		{"t0", "", true}, // the replacement predates the field: a different process
		{"t0", "t0", false},
	} {
		if got := isReplacement(HealthStatus{StartedAt: tc.before}, HealthStatus{StartedAt: tc.after}); got != tc.want {
			t.Errorf("isReplacement(%q, %q) = %v, want %v", tc.before, tc.after, got, tc.want)
		}
	}
}

func TestDialAddr(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:39273": "127.0.0.1:39273",
		":39273":          "127.0.0.1:39273",
		"0.0.0.0:39273":   "127.0.0.1:39273", // dialing 0.0.0.0 fails on Windows
		"[::]:39273":      "127.0.0.1:39273",
		"example.com:80":  "example.com:80",
		"":                "",
		"no-port":         "",
	} {
		if got := dialAddr(in); got != want {
			t.Errorf("dialAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

// D348: a process that is up but still cloning/indexing answers /health with
// bootstrapping:true. Replace must keep polling through it, not stop (protocol
// error) and not accept it as the replacement.
func TestReplace_RetriesThroughBootstrapping(t *testing.T) {
	home := withTestHome(t, "linux")
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) <= 3 {
			fmt.Fprint(w, `{"status":"ok","version":"v1.2.3","bootstrapping":true,"phase":"cloning"}`)
			return
		}
		fmt.Fprint(w, `{"status":"ok","version":"v1.2.3"}`)
	}))
	defer srv.Close()
	configPath := writeReplaceConfig(t, home, serverAddr(srv))

	m, _ := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 2 * time.Second, PollInterval: 5 * time.Millisecond}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := atomic.LoadInt32(&n); got < 4 {
		t.Errorf("Replace accepted a bootstrapping answer after %d probes", got)
	}
}

func TestReplace_TimeoutNamesBootstrapping(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok","version":"v1.2.3","bootstrapping":true}`)
	}))
	defer srv.Close()
	configPath := writeReplaceConfig(t, home, serverAddr(srv))

	m, _ := newTestManager()
	err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 100 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "still bootstrapping") {
		t.Fatalf("want a timeout naming bootstrapping, got %v", err)
	}
}

// bootstrapStub is a fake launchctl whose job stays loaded for `drain` print
// polls after a bootout (the server draining on SIGTERM), failing a bootstrap
// issued while it is still loaded exactly as launchd does (exit status 5).
type bootstrapStub struct {
	drain     int
	loaded    bool
	polls     int
	calls     []string
	badBoot   bool
	neverGone bool
}

func (b *bootstrapStub) run(name string, args ...string) (string, error) {
	b.calls = append(b.calls, args[0])
	switch args[0] {
	case "bootout":
		b.polls = 0
	case "print":
		if b.loaded {
			b.polls++
			if !b.neverGone && b.polls > b.drain {
				b.loaded = false
			}
		}
		if b.loaded {
			return "", nil
		}
		return "", errNotLoaded
	case "bootstrap":
		if b.loaded {
			b.badBoot = true
			return "", &stubError{"Bootstrap failed: 5: Input/output error"}
		}
		b.loaded = true
	}
	return "", nil
}

func TestInstallDarwin_WaitsForJobToUnloadBeforeBootstrap(t *testing.T) {
	withTestHome(t, "darwin")
	launchdUnloadTimeout = time.Second
	b := &bootstrapStub{drain: 3, loaded: true}
	m := &Manager{run: b.run}
	if err := m.installDarwin("/bin/cartographer", "/cfg.yaml"); err != nil {
		t.Fatalf("installDarwin: %v", err)
	}
	if b.badBoot {
		t.Fatal("bootstrap ran while the job was still loaded")
	}
	if b.polls < 4 {
		t.Errorf("polled %d times, want it to wait through the drain", b.polls)
	}
}

func TestInstallDarwin_FirstInstallDoesNotWait(t *testing.T) {
	withTestHome(t, "darwin")
	b := &bootstrapStub{}
	m := &Manager{run: b.run}
	if err := m.installDarwin("/bin/cartographer", "/cfg.yaml"); err != nil {
		t.Fatalf("installDarwin: %v", err)
	}
	if !b.loaded {
		t.Error("the job must be bootstrapped")
	}
}

func TestInstallDarwin_JobNeverUnloads_ClearError(t *testing.T) {
	withTestHome(t, "darwin")
	b := &bootstrapStub{loaded: true, neverGone: true}
	m := &Manager{run: b.run}
	err := m.installDarwin("/bin/cartographer", "/cfg.yaml")
	if err == nil {
		t.Fatal("want an error when the job stays loaded")
	}
	for _, want := range []string{launchdLabel, "launchctl bootout", "launchctl bootstrap"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	for _, c := range b.calls {
		if c == "bootstrap" {
			t.Error("bootstrap was attempted on a job that never unloaded")
		}
	}
}

func TestInstallSyncTimerDarwin_WaitsForJobToUnload(t *testing.T) {
	withTestHome(t, "darwin")
	launchdUnloadTimeout = time.Second
	oldExec := osExecutable
	osExecutable = func() (string, error) { return "/bin/cartographer", nil }
	t.Cleanup(func() { osExecutable = oldExec })
	b := &bootstrapStub{drain: 3, loaded: true}
	m := &Manager{run: b.run}
	if err := m.InstallSyncTimer(20 * time.Minute); err != nil {
		t.Fatalf("InstallSyncTimer: %v", err)
	}
	if b.badBoot {
		t.Fatal("bootstrap ran while the sync timer job was still loaded")
	}
}

func TestDefinitionBinary(t *testing.T) {
	for _, platform := range []string{"darwin", "linux", "windows"} {
		t.Run(platform, func(t *testing.T) {
			withTestHome(t, platform)
			m, _ := newTestManager()
			if _, err := m.DefinitionBinary(); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("no definition: err = %v, want ErrNotExist", err)
			}
			var path, content string
			switch platform {
			case "darwin":
				path, _ = LaunchdPlistPath()
				content = RenderLaunchdPlist("/opt/homebrew/bin/cartographer", "/cfg.yaml", "/log")
			case "linux":
				path, _ = SystemdUnitPath()
				content = RenderSystemdUnit("/opt/homebrew/bin/cartographer", "/cfg.yaml")
			case "windows":
				path, _ = WindowsTaskPath()
				content = RenderWindowsTaskXML("/opt/homebrew/bin/cartographer", "/cfg.yaml", "/log", "", "")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := m.DefinitionBinary()
			if err != nil || got != "/opt/homebrew/bin/cartographer" {
				t.Fatalf("DefinitionBinary = %q, %v", got, err)
			}
		})
	}
}

func TestSwitchBinary_RewritesDefinitionToRunningExecutable(t *testing.T) {
	withTestHome(t, "darwin")
	launchdUnloadTimeout = time.Second
	oldExec := osExecutable
	osExecutable = func() (string, error) { return "/home/user/.local/bin/cartographer", nil }
	t.Cleanup(func() { osExecutable = oldExec })
	plist, _ := LaunchdPlistPath()
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(cfg, []byte("data: "+t.TempDir()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte(RenderLaunchdPlist("/opt/homebrew/bin/cartographer", cfg, "/log")), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &bootstrapStub{loaded: true, drain: 2}
	m := &Manager{run: b.run}
	if err := m.SwitchBinary(cfg); err != nil {
		t.Fatalf("SwitchBinary: %v", err)
	}
	got, err := m.DefinitionBinary()
	if err != nil || got != "/home/user/.local/bin/cartographer" {
		t.Fatalf("definition binary = %q, %v", got, err)
	}
	if b.badBoot || !b.loaded {
		t.Errorf("job must be reloaded after the wait, badBoot=%v loaded=%v", b.badBoot, b.loaded)
	}
}

func TestUninstallDarwin_WaitsForJobToUnloadBeforeRemovingPlist(t *testing.T) {
	withTestHome(t, "darwin")
	launchdUnloadTimeout = time.Second
	plist, _ := LaunchdPlistPath()
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &bootstrapStub{drain: 3, loaded: true}
	m := &Manager{run: b.run}
	if err := m.Uninstall(false); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if b.loaded || b.polls < 4 {
		t.Errorf("uninstall must wait through the drain, loaded=%v polls=%d", b.loaded, b.polls)
	}
	// A job that never unloads keeps its plist: removing it would orphan the job.
	if err := os.WriteFile(plist, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stuck := &Manager{run: (&bootstrapStub{loaded: true, neverGone: true}).run}
	launchdUnloadTimeout = 20 * time.Millisecond
	if err := stuck.Uninstall(false); err == nil {
		t.Fatal("want an error for a job that never unloads")
	}
	if _, err := os.Stat(plist); err != nil {
		t.Errorf("plist must stay: %v", err)
	}
}

func TestSwitchBinary_Linux_RestartsTheUnit(t *testing.T) {
	withTestHome(t, "linux")
	oldExec := osExecutable
	osExecutable = func() (string, error) { return "/home/user/.local/bin/cartographer", nil }
	t.Cleanup(func() { osExecutable = oldExec })
	cfg := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(cfg, []byte("data: "+t.TempDir()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, stub := newTestManager()
	if err := m.SwitchBinary(cfg); err != nil {
		t.Fatalf("SwitchBinary: %v", err)
	}
	restarted := false
	for _, c := range stub.calls {
		if strings.Join(c, " ") == "systemctl --user restart "+systemdUnit {
			restarted = true
		}
	}
	if !restarted {
		t.Errorf("the running unit must be restarted, calls = %v", stub.calls)
	}
	got, err := m.DefinitionBinary()
	if err != nil || got != "/home/user/.local/bin/cartographer" {
		t.Fatalf("definition binary = %q, %v", got, err)
	}

	m2, stub2 := newTestManager()
	stub2.fail = map[string]bool{"restart": true}
	err = m2.SwitchBinary(cfg)
	if err == nil || !strings.Contains(err.Error(), "systemctl restart") {
		t.Fatalf("restart failure must surface, got %v", err)
	}
}

func TestCheckStableBinary(t *testing.T) {
	withTestHome(t, "linux")
	oldExec := osExecutable
	t.Cleanup(func() { osExecutable = oldExec })
	for name, tc := range map[string]struct {
		path string
		bad  bool
	}{
		"temp dir":       {filepath.Join(os.TempDir(), "x", "cartographer"), true},
		"go build":       {"/home/user/.cache/go-build/ab/cartographer", true},
		"go-build123":    {"/home/user/x/go-build123/b001/cartographer", true},
		"go-builder":     {"/home/user/go-builder/bin/cartographer", false},
		"caskroom":       {"/opt/homebrew/Caskroom/cartographer/1.0/cartographer", true},
		"cellar":         {"/home/linuxbrew/.linuxbrew/Cellar/cartographer/1.0/bin/cartographer", true},
		"linuxbrew link": {"/home/linuxbrew/.linuxbrew/bin/cartographer", false},
		"install.sh":     {"/home/user/.local/bin/cartographer", false},
		"homebrew link":  {"/opt/homebrew/bin/cartographer", false},
	} {
		osExecutable = func() (string, error) { return tc.path, nil }
		err := CheckStableBinary()
		if (err != nil) != tc.bad {
			t.Errorf("%s: err = %v, want error=%v", name, err, tc.bad)
		}
	}
}

// A binary or config path with a space must survive the unit round trip
// (#1336): quoted by the renderer, one word for both extractors.
func TestSystemdUnit_PathsWithSpacesRoundTrip(t *testing.T) {
	bin, cfg := "/home/user/My Apps/cartographer", `/home/user/my "conf"/100%/$HOME dir/server.yaml`
	unit := RenderSystemdUnit(bin, cfg)
	if !strings.Contains(unit, `ExecStart="/home/user/My Apps/cartographer" serve --config "`) {
		t.Errorf("ExecStart paths must be quoted, got:\n%s", unit)
	}
	gotBin, err := extractUnitBinary([]byte(unit))
	if err != nil || gotBin != bin {
		t.Errorf("binary = %q, %v, want %q", gotBin, err, bin)
	}
	gotCfg, err := extractUnitConfigPath([]byte(unit))
	if err != nil || gotCfg != cfg {
		t.Errorf("config = %q, %v, want %q", gotCfg, err, cfg)
	}
	if !strings.Contains(RenderSyncSystemdService(bin), `ExecStart="/home/user/My Apps/cartographer" sync`) {
		t.Error("the sync unit must quote its binary too")
	}
	// A unit written before the quoting still parses.
	old := "[Service]\nExecStart=/usr/local/bin/cartographer serve --config /etc/c.yaml\n"
	if b, _ := extractUnitBinary([]byte(old)); b != "/usr/local/bin/cartographer" {
		t.Errorf("legacy binary = %q", b)
	}
	if c, _ := extractUnitConfigPath([]byte(old)); c != "/etc/c.yaml" {
		t.Errorf("legacy config = %q", c)
	}
}

// TrayView reads the definition file and the config; the stub runner fails the
// test on any call, so a scheduler command in the tray's tick cannot return.
func TestTrayView_RunsNoCommand(t *testing.T) {
	for _, plat := range []string{"darwin", "linux", "windows"} {
		t.Run(plat, func(t *testing.T) {
			home := withTestHome(t, plat)
			m := &Manager{run: func(name string, args ...string) (string, error) {
				t.Fatalf("TrayView ran %s %v", name, args)
				return "", nil
			}}
			cfg := filepath.Join(home, "server.yaml")
			if err := os.WriteFile(cfg, []byte("http: \"127.0.0.1:39999\"\nweb:\n  enabled: true\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			st, err := m.TrayView(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if st.Installed || st.HTTPAddr != "127.0.0.1:39999" || st.UIURL != "" || st.ConfigPath != cfg {
				t.Errorf("not installed: %+v", st)
			}
			def, err := DefinitionPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(def), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(def, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			st, err = m.TrayView(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if !st.Installed || st.UIURL == "" || st.Running || st.HealthChecked {
				t.Errorf("installed: %+v", st)
			}
		})
	}
}

// A reinstall on Linux restarts a unit that was active, so the installed
// definition and the running process agree; a first install starts it once
// (`enable --now`) and restarts nothing.
func TestInstall_Linux_RestartsAnActiveUnit(t *testing.T) {
	withTestHome(t, "linux")
	oldExec := osExecutable
	osExecutable = func() (string, error) { return "/home/user/.local/bin/cartographer", nil }
	t.Cleanup(func() { osExecutable = oldExec })
	cfg := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(cfg, []byte("data: "+t.TempDir()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	joined := func(s *stubRunner) []string {
		var out []string
		for _, c := range s.calls {
			out = append(out, strings.Join(c, " "))
		}
		return out
	}

	first, stub := newTestManager()
	stub.fail = map[string]bool{"is-active": true} // not running yet
	if _, err := first.Install(InstallOptions{ConfigPath: cfg}); err != nil {
		t.Fatal(err)
	}
	for _, c := range joined(stub) {
		if strings.Contains(c, " restart ") {
			t.Errorf("a first install must not restart: %v", joined(stub))
		}
	}

	again, stub2 := newTestManager() // is-active succeeds: the unit runs
	if _, err := again.Install(InstallOptions{ConfigPath: cfg}); err != nil {
		t.Fatal(err)
	}
	calls := joined(stub2)
	reload, restart := -1, -1
	for i, c := range calls {
		switch c {
		case "systemctl --user daemon-reload":
			reload = i
		case "systemctl --user restart " + systemdUnit:
			restart = i
		}
	}
	if reload < 0 || restart < reload {
		t.Errorf("want restart after daemon-reload, calls = %v", calls)
	}
}

// A path is user data: R&D, a space or an angle bracket must leave both
// launchd plists well-formed, and the readers must give the path back.
func TestLaunchdPlists_EscapeXML(t *testing.T) {
	bin := "/Users/user/R&D <x>/bin/cartographer"
	cfg := "/Users/user/R&D <x>/server.yaml"
	logp := "/Users/user/R&D/Logs/server&.log"
	serve := RenderLaunchdPlist(bin, cfg, logp)
	syncPlist := RenderSyncLaunchdPlist(bin, logp, time.Hour)

	for name, doc := range map[string]string{"serve": serve, "sync": syncPlist} {
		var strs []string
		dec := xml.NewDecoder(strings.NewReader(doc))
		dec.Strict = true
		dec.Entity = nil
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s plist is not well-formed XML: %v", name, err)
			}
			if cd, ok := tok.(xml.CharData); ok && strings.Contains(string(cd), "R&D") {
				strs = append(strs, string(cd))
			}
		}
		if len(strs) == 0 {
			t.Errorf("%s plist: the decoded path was not found", name)
		}
	}

	if got, err := extractPlistBinary([]byte(serve)); err != nil || got != bin {
		t.Errorf("extractPlistBinary = %q, %v, want %q", got, err, bin)
	}
	if got, err := extractPlistBinary([]byte(syncPlist)); err != nil || got != bin {
		t.Errorf("extractPlistBinary(sync) = %q, %v, want %q", got, err, bin)
	}
	if got, err := extractPlistConfigPath([]byte(serve)); err != nil || got != cfg {
		t.Errorf("extractPlistConfigPath = %q, %v, want %q", got, err, cfg)
	}
}

func TestLaunchdPlists_PassPlutil(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("plutil is macOS only")
	}
	plutil, err := exec.LookPath("plutil")
	if err != nil {
		t.Skip("plutil not found")
	}
	bin := "/Users/user/R&D <x>/bin/cartographer"
	for name, doc := range map[string]string{
		"serve": RenderLaunchdPlist(bin, "/Users/user/R&D/server.yaml", "/tmp/s&.log"),
		"sync":  RenderSyncLaunchdPlist(bin, "/tmp/s&.log", time.Hour),
	} {
		p := filepath.Join(t.TempDir(), name+".plist")
		if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(plutil, "-lint", p).CombinedOutput(); err != nil {
			t.Errorf("%s: plutil -lint: %v\n%s", name, err, out)
		}
	}
}

// A `systemctl disable --now` that fails on a unit that stays enabled must not
// end in a deleted unit file and an "uninstalled" report; on a unit that is
// simply not installed it still succeeds.
func TestUninstall_Linux_FailedDisableOfAnEnabledUnitIsAnError(t *testing.T) {
	home := withTestHome(t, "linux")
	unitPath := filepath.Join(home, ".config", "systemd", "user", "cartographer.service")
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitPath, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &stubRunner{fail: map[string]bool{"disable --now": true}} // is-enabled still succeeds
	m := &Manager{run: s.run}
	err := m.Uninstall(false)
	if err == nil || !strings.Contains(err.Error(), "still enabled") {
		t.Fatalf("Uninstall = %v, want an error saying the unit is still enabled", err)
	}
	if _, statErr := os.Stat(unitPath); statErr != nil {
		t.Errorf("the unit file was removed although the unit is still enabled: %v", statErr)
	}

	// Disabled but not stopped: the file must stay while the service runs.
	s3 := &stubRunner{fail: map[string]bool{"disable --now": true, "is-enabled": true}}
	err = (&Manager{run: s3.run}).Uninstall(false)
	if err == nil || !strings.Contains(err.Error(), "could not be stopped") {
		t.Fatalf("Uninstall with a unit that stays active = %v, want an error", err)
	}
	if _, statErr := os.Stat(unitPath); statErr != nil {
		t.Errorf("the unit file was removed while the service still runs: %v", statErr)
	}

	s2 := &stubRunner{fail: map[string]bool{"disable --now": true, "is-enabled": true, "is-active": true}}
	if err := (&Manager{run: s2.run}).Uninstall(false); err != nil {
		t.Errorf("Uninstall of a unit systemd does not know = %v, want success", err)
	}
}

// The sync unit carries a PATH (#1715): the binary's directory first, then the
// installing shell's absolute directories, so a timer run finds the provider
// binaries sync probes. A directory the unit syntax cannot hold (space, quote,
// backslash, $) is left out.
func TestSyncUnitsCarryPATH(t *testing.T) {
	if os.PathListSeparator != ':' {
		t.Skip("unix PATH list")
	}
	t.Setenv("PATH", "/home/u/.opencode/bin:rel/bin:/with space/bin:/with\\back/bin:/with$dollar/bin:/home/u/.local/bin:/usr/bin")
	const bin = "/home/u/.local/bin/cartographer"
	want := "/home/u/.local/bin:/home/u/.opencode/bin:/usr/bin:/opt/homebrew/bin:/usr/local/bin:/opt/local/bin:/bin:/usr/sbin:/sbin"

	unit := RenderSyncSystemdService(bin)
	if !strings.Contains(unit, "Environment=PATH="+want+"\nExecStart=") {
		t.Errorf("sync unit lacks the PATH line:\n%s", unit)
	}
	plist := RenderSyncLaunchdPlist(bin, "/tmp/sync.log", 30*time.Minute)
	if !strings.Contains(plist, "<key>EnvironmentVariables</key>\n\t<dict>\n\t\t<key>PATH</key>\n\t\t<string>"+want+"</string>") {
		t.Errorf("sync plist lacks EnvironmentVariables/PATH:\n%s", plist)
	}
	if got := intervalFromPlist(plist); got != 30*time.Minute {
		t.Errorf("intervalFromPlist = %v, want 30m", got)
	}
}

func healthBuild(version, startedAt, build string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(HealthStatus{Status: "ok", Version: version, StartedAt: startedAt, Build: build})
	}
}

// D-new-health-build-identity: a rebuild keeps its version string, so the
// version alone cannot prove the replacement serves the expected binary.
func TestReplace_ComparesTheBuildIdentity(t *testing.T) {
	replace := func(t *testing.T, expectedBuild string, answers ...func(http.ResponseWriter)) error {
		t.Helper()
		home := withTestHome(t, "linux")
		srv := newHealthServer(t, answers...)
		configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))
		m, _ := newTestManager()
		return m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", ExpectedBuild: expectedBuild, Timeout: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond})
	}
	t.Run("same version, another build: not the replacement", func(t *testing.T) {
		err := replace(t, "vcs:new", healthBuild("v1.2.3", "t0", "vcs:old"), healthBuild("v1.2.3", "t1", "vcs:old"))
		if err == nil || !strings.Contains(err.Error(), "vcs:old") {
			t.Fatalf("Replace accepted a new process serving the old build, err = %v", err)
		}
	})
	t.Run("same version and build from a new process", func(t *testing.T) {
		if err := replace(t, "vcs:new", healthBuild("v1.2.3", "t0", "vcs:old"), healthBuild("v1.2.3", "t1", "vcs:new")); err != nil {
			t.Fatalf("Replace: %v", err)
		}
	})
	t.Run("a server without the field falls back to the version", func(t *testing.T) {
		if err := replace(t, "vcs:new", healthBuild("v1.2.3", "t0", ""), healthBuild("v1.2.3", "t1", "")); err != nil {
			t.Fatalf("Replace: %v", err)
		}
	})
	t.Run("no expected build falls back to the version", func(t *testing.T) {
		if err := replace(t, "", healthBuild("v1.2.3", "t0", "vcs:old"), healthBuild("v1.2.3", "t1", "vcs:old")); err != nil {
			t.Fatalf("Replace: %v", err)
		}
	})
}

func TestServesBuild_DevAndEmptyVersionsIgnoreTheBuild(t *testing.T) {
	hs := HealthStatus{Status: "ok", Version: "v9", Build: "vcs:old"}
	for _, v := range []string{"", "dev"} {
		if !ServesBuild(hs, v, "vcs:new") {
			t.Errorf("ServesBuild with expected version %q compared the build", v)
		}
	}
	if ServesBuild(hs, "v9", "vcs:new") {
		t.Error("a release version with another build must not be current")
	}
}

// launchdFallbackStub is a fake launchctl for #2177: `kill` does nothing (the
// job is in "spawn failed"), and a bootstrap after a bootout makes the health
// server answer from then on. print reports the failing state until then.
type launchdFallbackStub struct {
	stubRunner
	bootstrapped bool
	onBoot       func()
	bootFail     bool
}

func (s *launchdFallbackStub) run(name string, args ...string) (string, error) {
	out, err := s.stubRunner.run(name, args...)
	if name == "launchctl" && len(args) > 0 {
		switch args[0] {
		case "bootstrap":
			if s.bootFail {
				return "", errNotLoaded
			}
			s.bootstrapped = true
			if s.onBoot != nil {
				s.onBoot()
			}
		case "print":
			if err == nil && !s.bootstrapped {
				return "gui/501/x = {\n\tstate = spawn scheduled\n\tlast exit code = 78: EX_CONFIG\n\tjob state = spawn failed\n\tevent triggers = {\n\t\tstate = waiting\n\t}\n}", nil
			}
		}
	}
	return out, err
}

func TestReplace_DarwinReregistersTheJobWhenTheRestartDoesNotServe(t *testing.T) {
	home := withTestHome(t, "darwin")
	var up int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt32(&up) == 0 {
			fmt.Fprint(w, `{"status":"ok","version":"v1.0.0","started_at":"t0"}`)
			return
		}
		fmt.Fprint(w, `{"status":"ok","version":"v1.2.3","started_at":"t1"}`)
	}))
	defer srv.Close()
	configPath := writeReplaceConfig(t, home, serverAddr(srv))
	var notes []string
	oldNotice := noticef
	noticef = func(f string, a ...any) { notes = append(notes, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() { noticef = oldNotice })

	stub := &launchdFallbackStub{onBoot: func() { atomic.StoreInt32(&up, 1) }}
	m := &Manager{run: stub.run}
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 100 * time.Millisecond, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	var kill, boot, bootstrap int
	for _, c := range stub.calls {
		if len(c) < 2 || c[0] != "launchctl" {
			continue
		}
		switch c[1] {
		case "kill":
			kill++
		case "bootout":
			boot++
		case "bootstrap":
			bootstrap++
		}
	}
	if kill != 1 || boot != 1 || bootstrap != 1 {
		t.Errorf("kill=%d bootout=%d bootstrap=%d, want one of each (%v)", kill, boot, bootstrap, stub.calls)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "re-registering") {
		t.Errorf("notices = %q, want the path taken to be reported", notes)
	}
}

func TestReplace_DarwinFallbackFailureNamesTheLaunchctlState(t *testing.T) {
	home := withTestHome(t, "darwin")
	srv := newHealthServer(t, healthOK("v1.0.0"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))
	oldNotice := noticef
	noticef = func(string, ...any) {}
	t.Cleanup(func() { noticef = oldNotice })

	stub := &launchdFallbackStub{bootFail: true}
	m := &Manager{run: stub.run}
	err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 50 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	if err == nil {
		t.Fatal("Replace reported success for a service that never came up")
	}
	for _, want := range []string{"re-registering the launchd job failed", "spawn failed", "EX_CONFIG"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "state = waiting") {
		t.Errorf("error = %v, must not quote the nested event trigger state", err)
	}
}

func TestReplace_LinuxDoesNotReregister(t *testing.T) {
	home := withTestHome(t, "linux")
	srv := newHealthServer(t, healthOK("v1.0.0"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))
	m, stub := newTestManager()
	if err := m.Replace(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 50 * time.Millisecond, PollInterval: 10 * time.Millisecond}); err == nil {
		t.Fatal("want a timeout")
	}
	for _, c := range stub.calls {
		if c[0] == "launchctl" {
			t.Errorf("unexpected launchctl call %v", c)
		}
	}
}

func TestVerifyServing(t *testing.T) {
	home := withTestHome(t, "darwin")
	srv := newHealthServer(t, healthOK("v1.0.0"))
	configPath := writeReplaceConfig(t, home, serverAddr(srv.Server))
	stub := &launchdFallbackStub{}
	m := &Manager{run: stub.run}
	err := m.VerifyServing(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.2.3", Timeout: 50 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "spawn failed") {
		t.Fatalf("VerifyServing = %v, want a timeout naming the launchctl state", err)
	}
	for _, c := range stub.calls {
		if len(c) > 1 && (c[1] == "bootout" || c[1] == "kill" || c[1] == "kickstart") {
			t.Errorf("VerifyServing must signal nothing, got %v", c)
		}
	}
	if err := m.VerifyServing(ReplaceOptions{ConfigPath: configPath, ExpectedVersion: "v1.0.0", Timeout: time.Second, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Errorf("VerifyServing on a serving version: %v", err)
	}
}

// A config the server cannot load is refused before anything is stopped,
// written or registered, on every platform (#2221): the Windows case is a
// double-quoted path with `\U`, an invalid YAML escape.
func TestInstall_UnloadableConfigIsRefusedBeforeAnythingChanges(t *testing.T) {
	for _, goosName := range []string{"darwin", "linux", "windows"} {
		t.Run(goosName, func(t *testing.T) {
			for _, broken := range []string{
				"data: \"C:\\Users\\user\\data\"\n",
				"registry: {}\n",
				"registry:\n  kb: kb-a\n  remotes: [\"https://git.example.com\"]\n",
			} {
				home := withTestHome(t, goosName)
				cfgPath := filepath.Join(home, "server.yaml")
				if err := os.WriteFile(cfgPath, []byte(broken), 0o644); err != nil {
					t.Fatal(err)
				}
				m, stub := newTestManager()
				_, err := m.Install(InstallOptions{ConfigPath: cfgPath, DataDir: filepath.Join(home, "data"), HTTPAddr: "127.0.0.1:39273"})
				if err == nil || !strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), cfgPath) {
					t.Fatalf("Install = %v, want a refusal naming the file and that nothing changed", err)
				}
				if len(stub.calls) != 0 {
					t.Errorf("a refused install ran commands: %v", stub.calls)
				}
				if got, _ := os.ReadFile(cfgPath); string(got) != broken {
					t.Errorf("the config was rewritten: %q", got)
				}
				if _, err := os.Stat(filepath.Join(home, "data")); err == nil {
					t.Error("the data directory was created")
				}
			}
		})
	}
}

// A bootstrap right after bootout can answer "5: Input/output error" while the
// old job is torn down: it is retried, any other error is not (#2885).
func TestBootstrapRetry_TransientThenOK(t *testing.T) {
	withTestHome(t, "darwin")
	n := 0
	m := &Manager{run: func(name string, args ...string) (string, error) {
		n++
		if n < 3 {
			return "", errors.New("launchctl bootstrap: exit status 5 (output: Bootstrap failed: 5: Input/output error)")
		}
		return "", nil
	}}
	if err := m.bootstrapRetry(501, "x.plist"); err != nil {
		t.Fatalf("bootstrapRetry = %v, want nil after retries", err)
	}
	if n != 3 {
		t.Errorf("bootstrap ran %d times, want 3", n)
	}
}

func TestBootstrapRetry_OtherErrorImmediateAndPersistentBounded(t *testing.T) {
	withTestHome(t, "darwin")
	n := 0
	m := &Manager{run: func(string, ...string) (string, error) {
		n++
		return "", errors.New("exit status 113: Could not find service")
	}}
	if err := m.bootstrapRetry(501, "x.plist"); err == nil || n != 1 {
		t.Fatalf("other error: err=%v calls=%d, want an error after 1 call", err, n)
	}
	// 50 is not 5.
	n = 0
	m.run = func(string, ...string) (string, error) { n++; return "", errors.New("exit status 50") }
	if err := m.bootstrapRetry(501, "x.plist"); err == nil || n != 1 {
		t.Fatalf("exit status 50: err=%v calls=%d, want no retry", err, n)
	}
	n = 0
	m.run = func(string, ...string) (string, error) {
		n++
		return "", errors.New("Bootstrap failed: 5: Input/output error")
	}
	if err := m.bootstrapRetry(501, "x.plist"); err == nil || n != launchdBootstrapRetries+1 {
		t.Fatalf("persistent: err=%v calls=%d, want %d calls and an error", err, n, launchdBootstrapRetries+1)
	}
}

// Start's bootstrap shares the retry (#2885).
func TestStart_Darwin_RetriesTransientBootstrap(t *testing.T) {
	withTestHome(t, "darwin")
	n := 0
	m := &Manager{run: func(name string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "print" {
			return "", errors.New("Could not find service") // not loaded
		}
		if len(args) > 0 && args[0] == "bootstrap" {
			n++
			if n < 2 {
				return "", errors.New("exit status 5 (output: Bootstrap failed: 5: Input/output error)")
			}
		}
		return "", nil
	}}
	if err := m.Start(); err != nil || n != 2 {
		t.Fatalf("Start = %v after %d bootstraps, want nil after 2", err, n)
	}
}

// The repair marker is set only once the switch is about to unload the job,
// and a deliberate stop or uninstall clears it (#2885).
func TestSwitchBinary_Darwin_MarkerOnlyAtUnload(t *testing.T) {
	withTestHome(t, "darwin")
	p := filepath.Join(t.TempDir(), "marker")
	orig := RepairMarkerPath
	RepairMarkerPath = func() (string, error) { return p, nil }
	t.Cleanup(func() { RepairMarkerPath = orig })
	exists := func() bool { _, err := os.Stat(p); return err == nil }

	// An error before the unload leaves none.
	m := &Manager{run: func(string, ...string) (string, error) { return "", nil }}
	plist, _ := LaunchdPlistPath()
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(plist)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(plist), []byte("x"), 0o600); err != nil { // a file where the dir goes
		t.Fatal(err)
	}
	if err := m.SwitchBinary(filepath.Join(t.TempDir(), "config.yaml")); err == nil {
		t.Fatal("switch succeeded, want an error before the unload")
	}
	_ = os.Remove(filepath.Dir(plist))
	if exists() {
		t.Error("marker set although the switch failed before the unload")
	}
	// The hook is what installDarwin calls right before bootout.
	var order []string
	m2 := &Manager{run: func(name string, args ...string) (string, error) {
		if len(args) > 0 {
			order = append(order, args[0]+":"+fmt.Sprint(exists()))
		}
		return "", nil
	}, beforeUnload: func() { _ = SetRepairMarker() }}
	_ = m2.installDarwin("/usr/local/bin/cartographer", filepath.Join(t.TempDir(), "c.yaml"))
	if len(order) == 0 || order[0] != "bootout:true" {
		t.Errorf("calls = %v, want the marker present at the first bootout", order)
	}
	if !exists() {
		t.Fatal("marker missing after the unload")
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Error("Stop kept the marker")
	}
	_ = SetRepairMarker()
	_ = m.Uninstall(true)
	if exists() {
		t.Error("Uninstall kept the marker")
	}
}

// A job Stop left registered is kickstarted at once: no bootstrap, no retry sleep (#2885).
func TestStart_Darwin_LoadedJobKickstartsWithoutBootstrap(t *testing.T) {
	withTestHome(t, "darwin")
	var calls []string
	m := &Manager{run: func(name string, args ...string) (string, error) {
		if len(args) > 0 {
			calls = append(calls, args[0])
		}
		return "", nil // print succeeds: the job is loaded
	}}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if c == "bootstrap" {
			t.Fatalf("calls = %v, want no bootstrap for a loaded job", calls)
		}
	}
	if calls[len(calls)-1] != "kickstart" {
		t.Errorf("calls = %v, want a final kickstart", calls)
	}
}

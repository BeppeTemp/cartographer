package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"time"

	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/service"
)

func TestServiceHelpUsesStdoutAndSucceeds(t *testing.T) {
	out := withStdout(t, func() {
		if code := cmdService([]string{"--help"}); code != 0 {
			t.Errorf("exit = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "Usage: cartographer service") {
		t.Fatalf("help = %q", out)
	}
}

func TestServiceWithoutActionFails(t *testing.T) {
	if code := cmdService(nil); code != exitStatusError {
		t.Errorf("exit = %d, want %d", code, exitStatusError)
	}
}

// withServiceRestartStubs stubs serviceRestartFn/serviceReplaceFn for the
// duration of the test, restoring the originals on cleanup.
func withServiceRestartStubs(t *testing.T, restart func() error, replace func(service.ReplaceOptions) error) {
	t.Helper()
	origRestart, origReplace, origVerify := serviceRestartFn, serviceReplaceFn, serviceVerifyFn
	serviceVerifyFn = func(service.ReplaceOptions) error { return nil }
	t.Cleanup(func() { serviceVerifyFn = origVerify })
	if restart != nil {
		serviceRestartFn = restart
	}
	if replace != nil {
		serviceReplaceFn = replace
	}
	t.Cleanup(func() { serviceRestartFn, serviceReplaceFn = origRestart, origReplace })
}

func TestCmdServiceRestart_PlainIsBackwardCompatible(t *testing.T) {
	var gotRestart, gotReplace bool
	withServiceRestartStubs(t,
		func() error { gotRestart = true; return nil },
		func(service.ReplaceOptions) error { gotReplace = true; return nil },
	)

	out := withStdout(t, func() {
		if code := cmdServiceRestart(nil); code != exitStatusRunning {
			t.Errorf("exit = %d, want %d", code, exitStatusRunning)
		}
	})
	if !gotRestart {
		t.Error("plain restart should call serviceRestartFn")
	}
	if gotReplace {
		t.Error("plain restart must not call serviceReplaceFn (backward compatible)")
	}
	if !strings.Contains(out, "service restarted") {
		t.Errorf("output = %q, want it to report the plain restart", out)
	}
}

// #2177: the plain restart claims success only once /health serves.
func TestCmdServiceRestart_PlainVerifiesHealth(t *testing.T) {
	withServiceRestartStubs(t, func() error { return nil }, nil)
	serviceVerifyFn = func(service.ReplaceOptions) error {
		return errors.New("timed out; launchctl print: state = spawn scheduled")
	}
	var code int
	out := withStdout(t, func() { code = cmdServiceRestart(nil) })
	if code != exitStatusError {
		t.Errorf("exit = %d, want %d", code, exitStatusError)
	}
	if strings.Contains(out, "service restarted") {
		t.Errorf("output = %q, must not claim a restart that is not serving", out)
	}
}

func TestCmdServiceRestart_PlainErrorReturnsExitStatusError(t *testing.T) {
	withServiceRestartStubs(t, func() error { return errors.New("boom") }, nil)
	if code := cmdServiceRestart(nil); code != exitStatusError {
		t.Errorf("exit = %d, want %d", code, exitStatusError)
	}
}

func TestCmdServiceRestart_WaitUsesReplaceWithVersionAndConfig(t *testing.T) {
	var gotOpts service.ReplaceOptions
	var gotReplace bool
	withServiceRestartStubs(t,
		func() error { t.Fatal("--wait must not call the plain restart path"); return nil },
		func(opts service.ReplaceOptions) error { gotReplace = true; gotOpts = opts; return nil },
	)

	oldVersion := version
	version = "v1.2.3"
	t.Cleanup(func() { version = oldVersion })

	out := withStdout(t, func() {
		if code := cmdServiceRestart([]string{"--wait", "--config", "/custom/server.yaml"}); code != exitStatusRunning {
			t.Errorf("exit = %d, want %d", code, exitStatusRunning)
		}
	})
	if !gotReplace {
		t.Fatal("--wait should call serviceReplaceFn")
	}
	if gotOpts.ConfigPath != "/custom/server.yaml" {
		t.Errorf("ReplaceOptions.ConfigPath = %q, want /custom/server.yaml", gotOpts.ConfigPath)
	}
	if gotOpts.ExpectedVersion != "v1.2.3" {
		t.Errorf("ReplaceOptions.ExpectedVersion = %q, want v1.2.3", gotOpts.ExpectedVersion)
	}
	if !strings.Contains(out, "v1.2.3") {
		t.Errorf("output = %q, want it to report the verified version", out)
	}
}

func TestCmdServiceRestart_WaitPrintsSuccessOnlyAfterProof(t *testing.T) {
	withServiceRestartStubs(t, nil, func(service.ReplaceOptions) error { return errors.New("timed out waiting for /health") })

	if code := cmdServiceRestart([]string{"--wait"}); code != exitStatusError {
		t.Errorf("exit = %d, want %d", code, exitStatusError)
	}
}

// TestPrintServiceStatus covers what the D174 rework is about: never a health
// verdict on a service that does not exist, never a claim of a live process,
// and the one context line that explains a remote client.
func TestPrintServiceStatus(t *testing.T) {
	cases := []struct {
		name      string
		st        service.Status
		serverURL string
		want      []string
		absent    []string
	}{
		{
			name:   "not installed",
			st:     service.Status{Lifecycle: service.LifecycleNotInstalled, HealthSkipReason: service.HealthSkipNoConfig},
			want:   []string{"installed: false", "no local cartographer service is installed", "cartographer service install"},
			absent: []string{"healthy:", "health:", "loaded:"},
		},
		{
			name:   "installed with an http address",
			st:     service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthChecked: true, Healthy: true, HTTPAddr: "127.0.0.1:39273"},
			want:   []string{"installed: true", "loaded:    true", "healthy:   true (http 127.0.0.1:39273)"},
			absent: []string{"running:", "not checked"},
		},
		{
			name: "installed with the embedded UI",
			st:   service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthChecked: true, Healthy: true, HTTPAddr: "127.0.0.1:39273", UIURL: "http://127.0.0.1:39273/ui/"},
			want: []string{"ui:        http://127.0.0.1:39273/ui/"},
		},
		{
			name:   "installed without the embedded UI",
			st:     service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthChecked: true, Healthy: true, HTTPAddr: "127.0.0.1:39273"},
			absent: []string{"ui:"},
		},
		{
			name:   "installed, stdio transport",
			st:     service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthSkipReason: service.HealthSkipStdio},
			want:   []string{"health:    not checked", "stdio transport"},
			absent: []string{"healthy:"},
		},
		{
			name:   "installed, config unreadable",
			st:     service.Status{Installed: true, Lifecycle: service.LifecycleNotLoaded, HealthSkipReason: service.HealthSkipUnreadableConfig},
			want:   []string{"loaded:    false", "health:    not checked", "could not be read"},
			absent: []string{"healthy:"},
		},
		{
			name:      "remote client is context, not a warning",
			st:        service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthChecked: true},
			serverURL: "https://cartographer.example.com/mcp",
			want:      []string{"client:  configured against https://cartographer.example.com/mcp"},
			absent:    []string{"warning", "Error"},
		},
		{
			name:      "loopback client gets no context line",
			st:        service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthChecked: true},
			serverURL: "http://127.0.0.1:39273/mcp",
			absent:    []string{"client:"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sb strings.Builder
			printServiceStatus(&sb, tc.st, tc.serverURL)
			got := sb.String()
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("output missing %q:\n%s", w, got)
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(got, a) {
					t.Errorf("output should not contain %q:\n%s", a, got)
				}
			}
		})
	}
}

// TestServiceSnapshotContract: `service status --output json` is consumed by
// scripts. New fields are fine, renamed or re-meaning ones are not.
func TestServiceSnapshotContract(t *testing.T) {
	st := service.Status{Installed: true, Running: true, Healthy: true, HTTPAddr: ":39273", Lifecycle: service.LifecycleLoaded, HealthChecked: true}
	b, err := json.Marshal(newServiceSnapshot(st))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{
		"installed":      true,
		"running":        true,
		"healthy":        true,
		"http_addr":      ":39273",
		"lifecycle":      "loaded",
		"health_checked": true,
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	if _, present := got["ui_url"]; present {
		t.Errorf("ui_url must be omitted when there is no UI: %s", b)
	}
	// The UI address is additive (D227): a new key, nothing renamed.
	b, _ = json.Marshal(newServiceSnapshot(service.Status{Installed: true, UIURL: "http://127.0.0.1:39273/ui/"}))
	got = map[string]any{}
	json.Unmarshal(b, &got)
	if got["ui_url"] != "http://127.0.0.1:39273/ui/" {
		t.Errorf("ui_url snapshot = %s", b)
	}
	// A skipped check must be visible next to the bool it invalidates.
	b, _ = json.Marshal(newServiceSnapshot(service.Status{Lifecycle: service.LifecycleNotInstalled, HealthSkipReason: service.HealthSkipStdio}))
	got = map[string]any{}
	json.Unmarshal(b, &got)
	if got["health_checked"] != false || got["health_skip_reason"] != "stdio_transport" {
		t.Errorf("skipped check snapshot = %s", b)
	}
}

// The usage text is where an operator learns which tool to look with when they
// want to see the service outside Cartographer. All three implementations must
// be named — a Windows user told only about launchd and systemd concludes the
// command does not apply to them (D217).
func TestPrintServiceUsage_NamesEveryPlatform(t *testing.T) {
	var buf bytes.Buffer
	printServiceUsage(&buf)
	out := buf.String()
	for _, want := range []string{"launchd", "systemd", "Scheduled Task", "sync-timer", "administrator rights"} {
		if !strings.Contains(out, want) {
			t.Errorf("service usage missing %q:\n%s", want, out)
		}
	}
}

func TestPrintServiceStatus_AnsweringServerWithoutServiceIsAFact(t *testing.T) {
	var sb strings.Builder
	printServiceStatus(&sb, service.Status{Healthy: true, HealthChecked: true, HTTPAddr: "127.0.0.1:39273"}, "")
	if !strings.Contains(sb.String(), "a server answers on 127.0.0.1:39273 but no service is installed") {
		t.Errorf("missing the line:\n%s", sb.String())
	}
	sb.Reset()
	printServiceStatus(&sb, service.Status{HealthChecked: true, HTTPAddr: "127.0.0.1:39273"}, "")
	if strings.Contains(sb.String(), "a server answers") {
		t.Errorf("line printed with nothing answering:\n%s", sb.String())
	}
}

// A program that is not Cartographer on the server address is named, never
// shown as healthy and never as "nothing answers" (#1998).
func TestPrintServiceStatus_ForeignListener(t *testing.T) {
	st := service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthChecked: true, ForeignListener: true, HTTPAddr: "127.0.0.1:39273"}
	var sb strings.Builder
	printServiceStatus(&sb, st, "")
	out := sb.String()
	for _, want := range []string{"healthy:   false", "another program answers on 127.0.0.1:39273", "change http: in the server config"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "healthy:   true") {
		t.Errorf("a foreign listener printed as healthy:\n%s", out)
	}
	js, err := json.Marshal(newServiceSnapshot(st))
	if err != nil || !strings.Contains(string(js), `"foreign_listener":true`) || !strings.Contains(string(js), `"healthy":false`) {
		t.Errorf("json = %s, %v", js, err)
	}

	sb.Reset()
	printServiceStatus(&sb, service.Status{HealthChecked: true, ForeignListener: true, HTTPAddr: "127.0.0.1:39273"}, "")
	if !strings.Contains(sb.String(), "another program answers on 127.0.0.1:39273") || strings.Contains(sb.String(), "a server answers") {
		t.Errorf("not installed, foreign listener:\n%s", sb.String())
	}
	if js, _ := json.Marshal(newServiceSnapshot(service.Status{HealthChecked: true})); strings.Contains(string(js), "foreign_listener") {
		t.Errorf("the field is not additive-and-omitted when false: %s", js)
	}
}

func TestServiceInstallConfigOnly_WritesConfigAndStartsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := filepath.Join(home, ".config", "cartographer", "server.yaml")
	data := filepath.Join(home, "data")
	var code int
	out := withStdout(t, func() {
		code = cmdServiceInstall([]string{"--config-only", "--config", cfg, "--data", data})
	})
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if _, err := os.Stat(cfg); err != nil {
		t.Errorf("config not written: %v", err)
	}
	if fi, err := os.Stat(data); err != nil || !fi.IsDir() {
		t.Errorf("data dir not created: %v", err)
	}
	if !strings.Contains(out, "serve --config "+cfg) {
		t.Errorf("manual command missing:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local")); err == nil {
		t.Error("--config-only wrote state: it must install nothing")
	}
}

func TestPrintServiceStatus_ListsTheRecordedEnvironmentNamesOnly(t *testing.T) {
	var sb strings.Builder
	printServiceStatus(&sb, service.Status{Installed: true, ServiceEnv: []string{"HTTPS_PROXY", "SSL_CERT_FILE"}}, "")
	if !strings.Contains(sb.String(), "env:       HTTPS_PROXY, SSL_CERT_FILE") {
		t.Errorf("missing the env line:\n%s", sb.String())
	}
	sb.Reset()
	printServiceStatus(&sb, service.Status{Installed: true}, "")
	if strings.Contains(sb.String(), "env:") {
		t.Errorf("env line with nothing recorded:\n%s", sb.String())
	}
}

func TestApplyEnvFileSetsOnlyTheListedNamesAndLogsNoValue(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("CARTOGRAPHER_TEST_OTHER", "")
	path := filepath.Join(t.TempDir(), "service.env")
	if err := os.WriteFile(path, []byte("HTTPS_PROXY=http://user:pw@proxy.example.com\nCARTOGRAPHER_TEST_OTHER=topsecret\nbroken-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	applyEnvFile(path, false)
	if got := os.Getenv("HTTPS_PROXY"); got != "http://user:pw@proxy.example.com" {
		t.Errorf("HTTPS_PROXY = %q", got)
	}
	if got := os.Getenv("CARTOGRAPHER_TEST_OTHER"); got != "" {
		t.Errorf("an unlisted name was set: %q", got)
	}
	if !strings.Contains(logs.String(), "ignored CARTOGRAPHER_TEST_OTHER") {
		t.Errorf("the ignored key is not logged: %q", logs.String())
	}
	for _, leak := range []string{"topsecret", "broken-secret", "pw@"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("log leaks %q: %s", leak, logs.String())
		}
	}
}

// A probe the OS refused is a skipped check, never `healthy: false` (#2165, D174).
func TestPrintServiceStatus_DeniedProbeIsNotChecked(t *testing.T) {
	st := service.Status{Installed: true, Running: true, Lifecycle: service.LifecycleLoaded, HealthSkipReason: service.HealthSkipDenied, HTTPAddr: "127.0.0.1:39273"}
	var sb strings.Builder
	printServiceStatus(&sb, st, "")
	out := sb.String()
	if !strings.Contains(out, "health:    not checked (the connection to 127.0.0.1:39273 was denied by the OS: is this command running in a sandbox without network access?)") {
		t.Errorf("missing the denied line:\n%s", out)
	}
	if strings.Contains(out, "healthy:") {
		t.Errorf("a denied probe printed a verdict:\n%s", out)
	}
	js, err := json.Marshal(newServiceSnapshot(st))
	if err != nil || !strings.Contains(string(js), `"health_checked":false`) || !strings.Contains(string(js), `"health_skip_reason":"connection_denied"`) {
		t.Errorf("json = %s, %v", js, err)
	}
}

// #2177: `service status` compares the running service's build with this
// binary's, on every platform.
func TestServiceBuildSkew(t *testing.T) {
	oldVersion, oldProbe := version, repairProbeHealthFn
	version = "v1.2.3"
	t.Cleanup(func() { version, repairProbeHealthFn = oldVersion, oldProbe })
	up := service.Status{Installed: true, HealthChecked: true, Healthy: true, HTTPAddr: "127.0.0.1:1"}
	for name, tc := range map[string]struct {
		st   service.Status
		hs   service.HealthStatus
		want bool
	}{
		"another build":     {up, service.HealthStatus{Status: "ok", Version: "v1.2.3", Build: "vcs:other"}, true},
		"same build":        {up, service.HealthStatus{Status: "ok", Version: "v1.2.3", Build: buildid.Self()}, false},
		"no build reported": {up, service.HealthStatus{Status: "ok", Version: "v1.2.3"}, false},
		"another version":   {up, service.HealthStatus{Status: "ok", Version: "v1.2.2", Build: "vcs:other"}, false},
		"not healthy":       {service.Status{Installed: true}, service.HealthStatus{Status: "ok", Version: "v1.2.3", Build: "vcs:other"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			repairProbeHealthFn = func(string, time.Duration) (service.HealthStatus, error) { return tc.hs, nil }
			if got, _ := serviceBuildSkew(tc.st); got != tc.want {
				t.Errorf("serviceBuildSkew = %v, want %v", got, tc.want)
			}
		})
	}
}

// With TLS on the probe reads the health listener: the messages name it, not
// the public port, and a TLS server without a health listener is explained.
func TestPrintServiceStatus_TLSProbeTarget(t *testing.T) {
	st := service.Status{Installed: true, HealthChecked: true, ForeignListener: true, TLS: true, HTTPAddr: "0.0.0.0:443", ProbeAddr: "127.0.0.1:8081"}
	var sb strings.Builder
	printServiceStatus(&sb, st, "")
	if out := sb.String(); !strings.Contains(out, "answers on 127.0.0.1:8081") || strings.Contains(out, "answers on 0.0.0.0:443") {
		t.Errorf("installed:\n%s", out)
	}
	sb.Reset()
	st.Installed = false
	printServiceStatus(&sb, st, "")
	if out := sb.String(); !strings.Contains(out, "answers on 127.0.0.1:8081") || strings.Contains(out, "answers on 0.0.0.0:443") {
		t.Errorf("not installed:\n%s", out)
	}
	if err := installedForeignListenerError(st); !strings.Contains(err.Error(), "127.0.0.1:8081") || strings.Contains(err.Error(), "0.0.0.0:443") {
		t.Errorf("connect error = %v", err)
	}

	sb.Reset()
	printServiceStatus(&sb, service.Status{Installed: true, TLS: true, HTTPAddr: "0.0.0.0:443", HealthSkipReason: service.HealthSkipNoHealthListener}, "")
	if out := sb.String(); strings.Contains(out, "no_health_listener") || !strings.Contains(out, "set tls.health_addr") {
		t.Errorf("skip reason not explained:\n%s", out)
	}
}

// #2808: `service install` rewrites an older client config (the opt-out writers
// save with the schema's comments), so it leaves the versioned backup a sync does.
func TestServiceInstallBacksUpAnOlderClientConfig(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	old := "update: {check: false}\n"
	writeClientConfig(t, home, old)
	cfg := filepath.Join(home, ".config", "cartographer", "server.yaml")
	withStdout(t, func() {
		if code := cmdServiceInstall([]string{"--config-only", "--config", cfg, "--data", filepath.Join(home, "data")}); code != 0 {
			t.Fatalf("exit = %d", code)
		}
	})
	baks, _ := filepath.Glob(clientconfig.Path(home) + ".bak-*")
	if len(baks) != 1 {
		t.Fatalf("backups = %v, want one", baks)
	}
	if kept, _ := os.ReadFile(baks[0]); !strings.Contains(string(kept), old) {
		t.Errorf("the backup is not the original:\n%s", kept)
	}
}

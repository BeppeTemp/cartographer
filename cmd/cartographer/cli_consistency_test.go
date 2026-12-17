package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// deadServerURL is an MCP URL on a port nobody listens on: the default endpoint
// may have a real server behind it on a maintainer machine.
func deadServerURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "http://" + addr + "/mcp"
}

// pointClientAt rewrites the saved client config's server URL.
func pointClientAt(t *testing.T, dir, url string) {
	t.Helper()
	cfg := loadClientCfg(t, dir)
	cfg.ServerURL = url
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
}

// #1283: a binding to a KB the server does not mount is refused when the server
// answers, and the config is left as it was.
func TestClientBindRefusesAKBTheServerDoesNotMount(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"kb-a"},{"name":"kb-b"}]}`)
	defer srv.Close()
	dir := writeClientCfg(t, []string{"claude"}, []string{"kb-a"}, nil)
	pointClientAt(t, dir, srv.URL+"/mcp")

	var code int
	errOut := withStderr(t, func() { code = cmdClient([]string{"bind", "claude", "nokb"}) })
	if code != 2 || !strings.Contains(errOut, "does not mount nokb") {
		t.Fatalf("bind of an unmounted KB = %d, stderr %q; want 2 and the refusal", code, errOut)
	}
	if _, explicit := loadClientCfg(t, dir).BoundKBs("claude"); explicit {
		t.Error("the refused bind was saved")
	}

	// A duplicate in the list is stored once.
	withStdout(t, func() { code = cmdClient([]string{"bind", "claude", "kb-b,kb-b"}) })
	if kbs, _ := loadClientCfg(t, dir).BoundKBs("claude"); strings.Join(kbs, ",") != "kb-b" {
		t.Errorf("bound = %v, want kb-b once", kbs)
	}
}

func TestWorkspaceBindRefusesAndDedupes(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"kb-a"},{"name":"kb-b"}]}`)
	defer srv.Close()
	dir := writeClientCfg(t, []string{"claude"}, []string{"kb-a"}, nil)
	pointClientAt(t, dir, srv.URL+"/mcp")
	ws := t.TempDir()

	var code int
	errOut := withStderr(t, func() { code = cmdWorkspaceBind([]string{"claude", ws, "--kb", "nokb"}) })
	if code != 2 || !strings.Contains(errOut, "does not mount nokb") {
		t.Fatalf("workspace bind of an unmounted KB = %d, stderr %q", code, errOut)
	}
	if n := len(loadClientCfg(t, dir).Workspaces["claude"]); n != 0 {
		t.Errorf("the refused bind left %d workspace binding(s)", n)
	}

	withStdout(t, func() { code = cmdWorkspaceBind([]string{"claude", ws, "--kb", "kb-b,kb-b"}) })
	if code != 0 {
		t.Fatalf("bind exit = %d", code)
	}
	got := loadClientCfg(t, dir).Workspaces["claude"]
	if len(got) != 1 || strings.Join(got[0].KBs, ",") != "kb-b" {
		t.Errorf("workspaces = %+v, want one binding to kb-b once", got)
	}
}

// With no server the binding goes through, with a warning that the check was skipped.
func TestWorkspaceBindWithoutServerWarnsAndProceeds(t *testing.T) {
	dir := writeClientCfg(t, []string{"claude"}, nil, nil)
	pointClientAt(t, dir, deadServerURL(t))
	var code int
	errOut := withStderr(t, func() {
		withStdout(t, func() { code = cmdWorkspaceBind([]string{"claude", t.TempDir(), "--kb", "nokb"}) })
	})
	if code != 0 || !strings.Contains(errOut, "could not check that the server mounts nokb") {
		t.Errorf("exit %d, stderr %q; want 0 and the skipped-check warning", code, errOut)
	}
}

func TestWorkspaceUnbindOfAPathNeverBoundFails(t *testing.T) {
	dir := writeClientCfg(t, []string{"claude"}, nil, nil)
	pointClientAt(t, dir, deadServerURL(t))
	var code int
	out := withStdout(t, func() {
		errOut := withStderr(t, func() { code = cmdWorkspaceUnbind([]string{"claude", t.TempDir()}) })
		if !strings.Contains(errOut, "no workspace binding") {
			t.Errorf("stderr = %q", errOut)
		}
	})
	if code != 1 || strings.Contains(out, "unbound") {
		t.Errorf("exit %d, stdout %q; want 1 and no \"unbound\"", code, out)
	}
}

// #1283: -h is a success on every subcommand and prints usage without "Error:".
func TestHelpFlagExitsZeroEverywhere(t *testing.T) {
	setHome(t, t.TempDir())
	for _, args := range [][]string{
		{"agents", "-h"}, {"status", "-h"}, {"approve", "-h"}, {"approve", "revoke", "-h"},
		{"config", "-h"}, {"mcp", "-h"}, {"mcp", "probe", "-h"}, {"client", "bind", "-h"}, {"client", "update", "--help"},
		{"workspace", "bind", "-h"}, {"workspace", "unbind", "-h"}, {"update", "check", "-h"},
		{"service", "sync-timer", "-h"}, {"call", "-h"}, {"run", "-h"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var code int
			var errOut string
			out := withStdout(t, func() { errOut = withStderr(t, func() { code = run(args) }) })
			if code != 0 {
				t.Errorf("exit = %d, want 0", code)
			}
			if strings.Contains(out+errOut, "Error:") || strings.Contains(out+errOut, "unknown flag") {
				t.Errorf("help reads as an error:\n%s%s", out, errOut)
			}
			if !strings.Contains(strings.ToLower(out+errOut), "usage") {
				t.Errorf("no usage printed:\n%s%s", out, errOut)
			}
		})
	}
}

// #1283: agents and status judge "reachable" the same way.
func TestAgentsJSONReachableMatchesStatus(t *testing.T) {
	dir := writeClientCfg(t, []string{"claude"}, nil, nil)
	_ = dir
	old := statusHealthFn
	t.Cleanup(func() { statusHealthFn = old })
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	out := withStdout(t, func() { cmdAgents([]string{"--output", "json"}) })
	if !strings.Contains(out, `"reachable":true`) {
		t.Errorf("agents --output json with a live server:\n%s", out)
	}
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return nil, fmt.Errorf("down") }
	out = withStdout(t, func() { cmdAgents([]string{"--output", "json"}) })
	if !strings.Contains(out, `"reachable":false`) {
		t.Errorf("agents --output json with the server down:\n%s", out)
	}
}

// #1283: `paths set` echoes the id, kind included.
func TestPathsSetEchoesTheKind(t *testing.T) {
	writeClientCfg(t, []string{"claude"}, nil, nil)
	out := withStdout(t, func() {
		withStderr(t, func() {
			if code := cmdPaths([]string{"set", "repo:cart", t.TempDir()}); code != 0 {
				t.Errorf("exit = %d", code)
			}
		})
	})
	if !strings.HasPrefix(out, "paths: repo:cart -> ") {
		t.Errorf("echo = %q, want it to start with \"paths: repo:cart -> \"", out)
	}
}

// #1271: a sync timer refused for a non-account HOME is said as such, not as a failure.
func TestEnsureSyncTimerSandboxHomeIsNotAWarning(t *testing.T) {
	stubTimer(t, false)
	syncTimerInstallFn = func(time.Duration) error {
		return fmt.Errorf("%w (HOME=/x, account home /y)", service.ErrSandboxHome)
	}
	dir := t.TempDir()
	writeOptOut(t, dir, false)
	var out string
	errOut := withStderr(t, func() {
		out = withStdout(t, func() { ensureSyncTimer(dir, []string{"kiro"}, false) })
	})
	if !strings.Contains(out, "sync timer not installed: HOME is not this account's home (expected in tests)") {
		t.Errorf("stdout = %q", out)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want nothing", errOut)
	}
}

// #1271: kb list with no server says it is not running and how to start it.
func TestKBListNoServerNamesTheStartCommand(t *testing.T) {
	_, err := mountedKBNames(strings.TrimSuffix(deadServerURL(t), "/mcp"))
	if err == nil {
		t.Fatal("expected a connection error")
	}
	line := mountErrorLine(err)
	if !strings.Contains(line, "server is not running") || !strings.Contains(line, "cartographer service start") {
		t.Errorf("line = %q", line)
	}
	if strings.Contains(line, "refused") {
		t.Errorf("the raw error leaked: %q", line)
	}
	if other := mountErrorLine(fmt.Errorf("status 500")); !strings.Contains(other, "status 500") {
		t.Errorf("other failures keep their text: %q", other)
	}
}

// #1304: a provider that is not connected cannot be bound to a workspace, with
// the message `client bind` gives.
func TestWorkspaceBindRefusesAProviderThatIsNotConnected(t *testing.T) {
	dir := writeClientCfg(t, []string{"codex"}, nil, nil)
	var code int
	errOut := withStderr(t, func() { code = cmdWorkspaceBind([]string{"claude", t.TempDir(), "--kb", "kb-a"}) })
	if code != 2 || !strings.Contains(errOut, "claude is not connected (connected: codex)") {
		t.Fatalf("exit %d, stderr %q; want 2 and the client bind refusal", code, errOut)
	}
	if n := len(loadClientCfg(t, dir).Workspaces["claude"]); n != 0 {
		t.Errorf("the refused bind left %d workspace binding(s)", n)
	}
}

// #1304: no data directory is "no KB yet" with the same server guidance, exit 0,
// and nothing is created.
func TestKBListWithoutADataDirSaysThereIsNoKBYet(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "cartographer-data")
	var code int
	out := withStdout(t, func() {
		code = cmdKBList([]string{"--data", absent, "--config", filepath.Join(t.TempDir(), "none.yaml")})
	})
	if code != 0 || !strings.Contains(out, "no KB yet") || !strings.Contains(out, "cartographer kb create") {
		t.Errorf("exit %d, output %q", code, out)
	}
	if _, err := os.Stat(absent); err == nil {
		t.Error("kb list created the data dir")
	}
	var buf bytes.Buffer
	printKBRows(&buf, absent, nil, syscall.ECONNREFUSED)
	if !strings.Contains(buf.String(), "cartographer service start") {
		t.Errorf("an empty listing hides the server guidance: %q", buf.String())
	}
}

var helpUsageLine = regexp.MustCompile(`(?im)^\s*(?:usage:\s*)?cartographer((?: [a-z][a-z0-9-]*)+)`)

// #2200: help is a success on every command of the tree. The tree is read from
// the help itself: each usage line names the subcommands one level down, so a
// new subcommand is walked without a list to update. The test binary runs as the
// CLI in a child process (TestMain), because a flag set that exits the process
// on -h would end this one.
func TestEveryCommandHelpIsASuccess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{"hook", "plugin", "tray", "wsl"} // dispatched, not in the usage table
	for _, c := range subcommands {
		if c.name != "help" && c.name != "version" {
			roots = append(roots, c.name)
		}
	}
	seen := map[string]bool{}
	var walk func(path []string)
	walk = func(path []string) {
		key := strings.Join(path, " ")
		if seen[key] || len(path) > 4 {
			return
		}
		seen[key] = true
		cmd := exec.Command(exe, append([]string{"--run-cli"}, append(slices.Clone(path), "-h")...)...)
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "USERPROFILE="+t.TempDir())
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		runErr := cmd.Run()
		all := stdout.String() + stderr.String()
		if runErr != nil || strings.Contains(all, "Error:") || !strings.Contains(strings.ToLower(all), "usage") {
			t.Errorf("cartographer %s -h: err=%v\n%s", key, runErr, all)
			return
		}
		for _, m := range helpUsageLine.FindAllStringSubmatch(all, -1) {
			words := strings.Fields(m[1])
			if len(words) > len(path) && slices.Equal(words[:len(path)], path) {
				walk(words[:len(path)+1])
			}
		}
	}
	for _, r := range roots {
		walk([]string{r})
	}
	for _, want := range []string{"surveyor source test", "kb secrets", "plugin install", "service tray"} {
		if !seen[want] {
			t.Errorf("the walk never reached %q: the usage text stopped naming it", want)
		}
	}
}

// #2430: a name in --exclude is checked like a bound KB: one the server does not
// mount is a typo that would exclude nothing, so the bind is refused and the
// config is left as it was, for a client bind and a workspace bind alike.
func TestBindExcludeRefusesAKBTheServerDoesNotMount(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"kb-a"},{"name":"kb-b"}]}`)
	defer srv.Close()
	dir := writeClientCfg(t, []string{"claude"}, []string{"kb-a"}, nil)
	pointClientAt(t, dir, srv.URL+"/mcp")
	ws := t.TempDir()

	var code int
	errOut := withStderr(t, func() { code = cmdClient([]string{"bind", "claude", "kb-a", "--exclude", "nokb"}) })
	if code != 2 || !strings.Contains(errOut, `KB "nokb" in --exclude`) {
		t.Fatalf("client bind --exclude nokb = %d, stderr %q; want 2 and the refusal", code, errOut)
	}
	if _, explicit := loadClientCfg(t, dir).BoundKBs("claude"); explicit {
		t.Error("the refused bind was saved")
	}
	errOut = withStderr(t, func() { code = cmdWorkspaceBind([]string{"claude", ws, "--kb", "kb-a", "--exclude", "nokb"}) })
	if code != 2 || !strings.Contains(errOut, `KB "nokb" in --exclude`) {
		t.Fatalf("workspace bind --exclude nokb = %d, stderr %q", code, errOut)
	}
	if n := len(loadClientCfg(t, dir).Workspaces["claude"]); n != 0 {
		t.Errorf("the refused bind left %d workspace binding(s)", n)
	}
	// A mounted name is still accepted.
	withStdout(t, func() { code = cmdClient([]string{"bind", "claude", "kb-a", "--exclude", "kb-b"}) })
	if code != 0 {
		t.Errorf("client bind --exclude kb-b = %d, want 0", code)
	}
}

// connect checks --exclude against the server's list too.
func TestResolveConnectKBsRefusesAnUnmountedExclude(t *testing.T) {
	cfg := clientconfig.Default()
	facts := serverFacts{Listed: true, Names: []string{"kb-a", "kb-b"}}
	opts := connectOptions{Providers: []string{"claude"}, KBs: []string{"kb-a"}, Exclude: []string{"nokb"}}
	if _, err := resolveConnectKBs(cfg, opts, facts, nil); err == nil || !strings.Contains(err.Error(), `does not mount KB "nokb" in --exclude`) {
		t.Errorf("unmounted exclude accepted: %v", err)
	}
	opts.Exclude = []string{"kb-b"}
	if _, err := resolveConnectKBs(cfg, opts, facts, nil); err != nil {
		t.Errorf("mounted exclude refused: %v", err)
	}
}

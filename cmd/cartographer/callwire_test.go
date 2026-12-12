package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/testtree"
)

// wireStub is a routed server: /health says so, /mcp/routed answers JSON-RPC.
// status, when not 0, answers every /mcp/routed request with it.
type wireStub struct {
	srv    *httptest.Server
	mu     sync.Mutex
	urls   []string
	auths  []string
	status int
}

func newWireStub(t *testing.T, status int) *wireStub {
	t.Helper()
	w := &wireStub{status: status}
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = rw.Write([]byte(`{"status":"ok","version":"test","mount_mode":"routed","routed_path":"/mcp/routed"}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		w.urls = append(w.urls, r.URL.String())
		w.auths = append(w.auths, r.Header.Get("Authorization"))
		w.mu.Unlock()
		if w.status != 0 {
			rw.WriteHeader(w.status)
			return
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		var result any
		switch body["method"] {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "stub", "version": "0"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "search", "description": "Search.", "inputSchema": map[string]any{"type": "object"}}}}
		default:
			result = textResult("ok", false)
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": result})
	}))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *wireStub) seen() (urls, auths []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.urls...), append([]string(nil), w.auths...)
}

// AC: AC-call-without-config-8
// A call with --url, --token-env and --kb needs no config file and no
// --provider, sends kbs=kb-a and the bearer of the named variable, and writes
// no file; the read-only $HOME half pins it on POSIX.
func TestCallWritesNothingWithoutConfig(t *testing.T) {
	home := targetEnv(t)
	stub := newWireStub(t, 0)
	wd := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	t.Setenv("WIRE_TOKEN", "tok-wire")
	t.Chdir(wd)
	snap := func() []testtree.Tree {
		var all []testtree.Tree
		for _, d := range []string{home, wd, tmp} {
			tr, err := testtree.Capture(d)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, tr)
		}
		return all
	}
	before := snap()
	code, out, errOut := runCall(t, "", "--url", stub.srv.URL, "--allow-insecure-http", "--token-env", "WIRE_TOKEN", "--kb", "kb-a", "search", "query=x")
	if code != 0 || out != "ok\n" {
		t.Fatalf("exit %d stdout %q stderr %q", code, out, errOut)
	}
	urls, auths := stub.seen()
	if len(urls) == 0 {
		t.Fatal("no request reached the server")
	}
	for i, u := range urls {
		if !strings.Contains(u, "kbs=kb-a") || auths[i] != "Bearer tok-wire" {
			t.Errorf("request %s auth %q", u, auths[i])
		}
	}
	if code, _, e := runCall(t, "", "--url", stub.srv.URL, "--kb", "kb-a", "--list"); code != 0 {
		t.Errorf("--list with no token: exit %d: %s", code, e)
	}
	if !reflect.DeepEqual(before, snap()) {
		t.Error("cartographer call --url wrote a file under $HOME, the working directory or $TMPDIR")
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the read-only HOME half needs POSIX permissions and a non-root user")
	}
	if err := os.Chmod(home, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o755) })
	if code, _, e := runCall(t, "", "--url", stub.srv.URL, "search", "query=x"); code != 0 {
		t.Errorf("read-only HOME: exit %d: %s", code, e)
	}
}

// With no server anywhere and no provider the usage is printed (exit 2); with a
// provider and no server the error names the three ways out.
func TestCallWithoutConfigNeedsAServer(t *testing.T) {
	targetEnv(t)
	if code, _, e := runCall(t, "", "--list"); code != 2 || !strings.Contains(e, "usage: cartographer call") {
		t.Errorf("exit %d stderr %q", code, e)
	}
	if code, _, e := runCall(t, "", "--provider", "claude", "--list"); code != 2 || !strings.Contains(e, "no server: pass --url") {
		t.Errorf("exit %d stderr %q", code, e)
	}
}

// AC: AC-call-without-config-6
// A 401 in a fixed-scope run says to pass --token-env, and no token value
// reaches the output of a failing run.
func TestCallFixedUnauthorizedHint(t *testing.T) {
	targetEnv(t)
	stub := newWireStub(t, http.StatusUnauthorized)
	t.Setenv("WIRE_TOKEN", "tok-secret-wire")
	_, _, e := runCall(t, "", "--url", stub.srv.URL, "--allow-insecure-http", "--list")
	if !strings.Contains(e, "--token-env <VAR>") {
		t.Errorf("no hint without a token: %q", e)
	}
	_, out, e := runCall(t, "", "--url", stub.srv.URL, "--allow-insecure-http", "--token-env", "WIRE_TOKEN", "--list")
	if strings.Contains(e+out, "tok-secret-wire") || strings.Contains(e, "pass --token-env <VAR>") {
		t.Errorf("token leaked or hint given with a token: %q", e)
	}
}

// AC: AC-call-without-config-9
// mcp --url answers initialize and tools/list with no config, no provider, no
// plugin or state read (the home does not exist), and sends no provisioned
// marker.
func TestMCPFixedScopeWithoutConfig(t *testing.T) {
	targetEnv(t)
	setHome(t, filepath.Join(t.TempDir(), "missing"))
	stub := newWireStub(t, 0)
	oldIn, oldOut := mcpStdin, mcpStdout
	defer func() { mcpStdin, mcpStdout = oldIn, oldOut }()
	var out bytes.Buffer
	mcpStdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	mcpStdout = &out
	var code int
	errOut := withStderr(t, func() {
		code = cmdMCP([]string{"--url", stub.srv.URL, "--allow-insecure-http", "--kb", "kb-a"})
	})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out.String(), `"id":1`) || !strings.Contains(out.String(), `"search"`) {
		t.Fatalf("stdout: %s", out.String())
	}
	urls, _ := stub.seen()
	if len(urls) == 0 {
		t.Fatal("no request reached the server")
	}
	for _, u := range urls {
		if strings.Contains(u, "provisioned") || !strings.Contains(u, "kbs=kb-a") {
			t.Errorf("request %s", u)
		}
	}
}

// AC: AC-call-without-config-13
// A bad target is a usage error (exit 2) before the first protocol line.
func TestCmdMCPBadTargetExits2(t *testing.T) {
	targetEnv(t)
	oldIn, oldOut := mcpStdin, mcpStdout
	defer func() { mcpStdin, mcpStdout = oldIn, oldOut }()
	mcpStdin, mcpStdout = strings.NewReader(""), io.Discard
	var code int
	withStderr(t, func() { code = cmdMCP([]string{"--url", "http://example.com"}) })
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}

// A token pasted as --token-env can start with a letter and pass the name
// check: no message echoes it, neither the error nor the --list hint.
//
// AC: AC-call-without-config-6
func TestTokenEnvArgumentIsNeverEchoed(t *testing.T) {
	targetEnv(t)
	stub := newWireStub(t, 0)
	const pasted = "a3f9c2d1e8b7"
	t.Setenv(pasted, "")
	code, out, errOut := runCall(t, "", "--url", stub.srv.URL, "--token-env", pasted, "--list")
	if code != 2 || strings.Contains(out+errOut, pasted) {
		t.Errorf("exit %d, output echoes the argument: %q %q", code, out, errOut)
	}
	hint := directFlagsUsed(&directFlags{URL: stub.srv.URL, TokenEnv: pasted})
	if strings.Contains(hint, pasted) || !strings.Contains(hint, "--token-env <VAR>") {
		t.Errorf("hint = %q", hint)
	}
}

// A configured run keeps what it did before: it loads plugins, and a fixed-scope
// run does not.
//
// AC: AC-call-without-config-10
func TestConfigRunLoadsPluginsAndFixedRunDoesNot(t *testing.T) {
	home := targetEnv(t)
	stub := newWireStub(t, 0)
	cfg := bridgeConfigFor(t, "claude")
	cfg.ServerURL = stub.srv.URL + "/mcp"
	cfg.ServerRoutedPath = "/mcp/routed"
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	cfgTarget, err := resolveTarget(&directFlags{}, "claude", t.TempDir())
	if err != nil || !cfgTarget.Plugins || cfgTarget.Fixed != nil {
		t.Fatalf("config run: %v %+v", err, cfgTarget)
	}
	fixed, err := resolveTarget(&directFlags{URL: stub.srv.URL}, "", t.TempDir())
	if err != nil || fixed.Plugins || fixed.Fixed == nil {
		t.Fatalf("fixed run: %v %+v", err, fixed)
	}
}

// A configured mcp answers initialize at start-up even when its token file is
// unsafe or its server is unreachable and records no routed path: each request
// reports those, as before the target resolution existed.
func TestConfiguredMCPStartsWithUnsafeTokenAndDeadServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an unsafe token file mode needs POSIX permissions")
	}
	home := targetEnv(t)
	cfg := bridgeConfigFor(t, "claude")
	cfg.ServerURL = "http://127.0.0.1:1/mcp"
	cfg.ServerRoutedPath = ""
	cfg.Token = "${WIRE_CFG_TOKEN}"
	ws := t.TempDir()
	if err := cfg.BindWorkspace("claude", ws, nil); err != nil { // --no-kb: answered locally
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WIRE_CFG_TOKEN", "")
	tokenFile := clientconfig.TokenPath(home)
	if err := os.WriteFile(tokenFile, []byte("tok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokenFile, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	oldIn, oldOut := mcpStdin, mcpStdout
	defer func() { mcpStdin, mcpStdout = oldIn, oldOut }()
	var out bytes.Buffer
	mcpStdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}` + "\n")
	mcpStdout = &out
	var code int
	errOut := withStderr(t, func() { code = cmdMCP([]string{"--provider", "claude"}) })
	if code != 0 || !strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("exit %d stdout %q stderr %q", code, out.String(), errOut)
	}
}

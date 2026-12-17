package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/testtree"
)

// healthStub answers /health (routed or not) and records the Authorization
// header of each request.
type healthStub struct {
	srv  *httptest.Server
	mu   sync.Mutex
	auth []string
}

func newHealthStub(t *testing.T, routed bool) *healthStub {
	t.Helper()
	h := &healthStub{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.auth = append(h.auth, r.Header.Get("Authorization"))
		h.mu.Unlock()
		if routed {
			_, _ = w.Write([]byte(`{"status":"ok","version":"test","mount_mode":"routed","routed_path":"/mcp/routed"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"test"}`))
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *healthStub) headers() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.auth...)
}

// targetEnv isolates $HOME and the variables the target reads.
func targetEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	for _, v := range []string{"CARTOGRAPHER_SERVER_URL", "CARTOGRAPHER_TOKENS", "CARTOGRAPHER_CA_FILE", "CARTOGRAPHER_ALLOW_INSECURE_HTTP"} {
		t.Setenv(v, "")
	}
	return home
}

func writeDirectConfig(t *testing.T, home, url string) {
	t.Helper()
	cfg := clientconfig.Default()
	cfg.ServerURL = url
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
}

// AC: AC-call-without-config-3
func TestResolveTargetNoConfigWritesNothing(t *testing.T) {
	home := targetEnv(t)
	stub := newHealthStub(t, true)
	wd := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("DIRECT_TOKEN", "tok-direct")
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
	for _, viaEnv := range []bool{false, true} {
		f := &directFlags{TokenEnv: "DIRECT_TOKEN"}
		if viaEnv {
			t.Setenv("CARTOGRAPHER_SERVER_URL", stub.srv.URL)
		} else {
			f.URL = stub.srv.URL
		}
		tg, err := resolveTarget(f, "", wd)
		if err != nil {
			t.Fatal(err)
		}
		if tg.Cfg.ServerURL != stub.srv.URL || tg.Token != "tok-direct" || tg.Cfg.ServerRoutedPath != "/mcp/routed" || tg.Fixed == nil || tg.Plugins {
			t.Errorf("target = %+v", tg)
		}
	}
	if !reflect.DeepEqual(before, snap()) {
		t.Error("resolving a target wrote a file")
	}
}

// AC: AC-call-without-config-4
func TestResolveTargetPrecedence(t *testing.T) {
	home := targetEnv(t)
	cfgStub := newHealthStub(t, true)
	flagStub := newHealthStub(t, true)
	envStub := newHealthStub(t, true)

	// env URL used with no config file
	t.Setenv("CARTOGRAPHER_SERVER_URL", envStub.srv.URL)
	tg, err := resolveTarget(&directFlags{}, "claude", t.TempDir())
	if err != nil || tg.Cfg.ServerURL != envStub.srv.URL {
		t.Fatalf("env only: %v %+v", err, tg)
	}
	// with a config, the env URL is ignored
	writeDirectConfig(t, home, cfgStub.srv.URL)
	path := clientconfig.Path(home)
	raw, _ := os.ReadFile(path)
	tg, err = resolveTarget(&directFlags{AllowInsecure: true, CAFile: ""}, "claude", t.TempDir())
	if err != nil || tg.Cfg.ServerURL != cfgStub.srv.URL || tg.Fixed != nil || !tg.Plugins {
		t.Fatalf("config + env: %v %+v", err, tg)
	}
	// the flag wins over both
	tg, err = resolveTarget(&directFlags{URL: flagStub.srv.URL}, "claude", t.TempDir())
	if err != nil || tg.Cfg.ServerURL != flagStub.srv.URL {
		t.Fatalf("flag: %v %+v", err, tg)
	}
	after, _ := os.ReadFile(path)
	if string(raw) != string(after) {
		t.Error("the config file changed")
	}
}

func TestResolveTargetNoServer(t *testing.T) {
	targetEnv(t)
	if _, err := resolveTarget(&directFlags{}, "claude", t.TempDir()); err == nil || !strings.Contains(err.Error(), "no server: pass --url") {
		t.Errorf("err = %v", err)
	}
}

// AC: AC-call-without-config-16
func TestResolveTargetTokenOnlyForTokenEnv(t *testing.T) {
	targetEnv(t)
	stub := newHealthStub(t, true)
	t.Setenv("CARTOGRAPHER_TOKENS", "server-table")
	t.Setenv("DIRECT_TOKEN", "tok-direct")
	if _, err := resolveTarget(&directFlags{URL: stub.srv.URL}, "", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, a := range stub.headers() {
		if a != "" {
			t.Errorf("an Authorization header was sent without --token-env: %q", a)
		}
	}
	if _, err := resolveTarget(&directFlags{URL: stub.srv.URL, TokenEnv: "DIRECT_TOKEN"}, "", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	sent := false
	for _, a := range stub.headers() {
		sent = sent || a == "Bearer tok-direct"
	}
	if !sent {
		t.Error("--token-env did not send the bearer")
	}
}

// AC: AC-call-without-config-6
func TestResolveTargetRefusesATokenValue(t *testing.T) {
	targetEnv(t)
	stub := newHealthStub(t, true)
	const secret = "sk-live-0123456789"
	// a hex token starts with a letter and passes the name check: it must not
	// be echoed by the "unset or empty" error either.
	for _, v := range []string{secret, "$DIRECT_TOKEN", "my-token", "a3f9c2d1e8b7"} {
		_, err := resolveTarget(&directFlags{URL: stub.srv.URL, TokenEnv: v}, "", t.TempDir())
		if err == nil || strings.Contains(err.Error(), v) {
			t.Errorf("--token-env %q: err = %v", v, err)
		}
	}
	t.Setenv("EMPTY_TOKEN", "")
	if _, err := resolveTarget(&directFlags{URL: stub.srv.URL, TokenEnv: "EMPTY_TOKEN"}, "", t.TempDir()); err == nil || !strings.Contains(err.Error(), "unset or empty") || strings.Contains(err.Error(), "EMPTY_TOKEN") {
		t.Errorf("empty variable: %v", err)
	}
}

func TestResolveTargetRefusesKBQueryAndPassword(t *testing.T) {
	targetEnv(t)
	for _, u := range []string{"http://127.0.0.1:1/mcp?kb=kb-a", "http://user:pw@127.0.0.1:1/mcp"} {
		_, err := resolveTarget(&directFlags{URL: u}, "", t.TempDir())
		if err == nil || strings.Contains(err.Error(), "pw@") {
			t.Errorf("%s: err = %v", u, err)
		}
	}
	if _, err := resolveTarget(&directFlags{URL: "http://127.0.0.1:1", KBs: repeatedString{"all"}}, "", t.TempDir()); err == nil {
		t.Error("--kb all accepted")
	}
}

// AC: AC-call-without-config-5
func TestResolveTargetInsecureHTTP(t *testing.T) {
	targetEnv(t)
	_, err := resolveTarget(&directFlags{URL: "http://example.com/mcp"}, "", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "--allow-insecure-http") || !strings.Contains(err.Error(), "CARTOGRAPHER_ALLOW_INSECURE_HTTP=1") {
		t.Fatalf("err = %v", err)
	}
	// Accepted past the gate: the error is then the transport's, not the refusal.
	t.Setenv("CARTOGRAPHER_ALLOW_INSECURE_HTTP", "1")
	if _, err := resolveTarget(&directFlags{URL: "http://example.invalid/mcp"}, "", t.TempDir()); err != nil && strings.Contains(err.Error(), "refusing") {
		t.Errorf("env opt-in refused: %v", err)
	}
	t.Setenv("CARTOGRAPHER_ALLOW_INSECURE_HTTP", "")
	if _, err := resolveTarget(&directFlags{URL: "http://example.invalid/mcp", AllowInsecure: true}, "", t.TempDir()); err != nil && strings.Contains(err.Error(), "refusing") {
		t.Errorf("flag opt-in refused: %v", err)
	}
	// https is accepted by the gate (the host does not resolve: a transport error).
	if _, err := resolveTarget(&directFlags{URL: "https://example.invalid/mcp"}, "", t.TempDir()); err != nil && strings.Contains(err.Error(), "refusing") {
		t.Errorf("https refused: %v", err)
	}
}

// AC: AC-call-without-config-7
func TestResolveTargetDiscoversRoutedPath(t *testing.T) {
	home := targetEnv(t)
	routed := newHealthStub(t, true)
	writeDirectConfig(t, home, routed.srv.URL+"/mcp")
	tg, err := resolveTarget(&directFlags{}, "claude", t.TempDir())
	if err != nil || tg.Cfg.ServerRoutedPath != "/mcp/routed" {
		t.Fatalf("%v %+v", err, tg)
	}
	if reloaded, _ := clientconfig.Load(home); reloaded == nil || reloaded.ServerRoutedPath != "" {
		t.Error("the discovered path was written")
	}
	old := newHealthStub(t, false)
	writeDirectConfig(t, home, old.srv.URL+"/mcp")
	// A config run leaves a not-routed server to the requests, which answer
	// "no routed endpoint ..." (see TestCallConfigRunKeepsPerRequestErrors).
	if tg, err := resolveTarget(&directFlags{}, "claude", t.TempDir()); err != nil || tg.Cfg.ServerRoutedPath != "" {
		t.Errorf("not routed: %v", err)
	}
}

func TestResolveTargetCAFileMissingNamesFlag(t *testing.T) {
	targetEnv(t)
	stub := newHealthStub(t, true)
	missing := filepath.Join(t.TempDir(), "absent.pem")
	_, err := resolveTarget(&directFlags{URL: stub.srv.URL, CAFile: missing}, "", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "--ca-file") {
		t.Errorf("err = %v", err)
	}
}

// AC: AC-call-without-config-15
func TestResolveTargetFixedScopeOnlyWithoutConfig(t *testing.T) {
	home := targetEnv(t)
	stub := newHealthStub(t, true)
	tg, err := resolveTarget(&directFlags{URL: stub.srv.URL, KBs: repeatedString{"kb-b,kb-a"}}, "", t.TempDir())
	if err != nil || tg.Fixed == nil || !reflect.DeepEqual(tg.Fixed.KBs, []string{"kb-a", "kb-b"}) {
		t.Fatalf("%v %+v", err, tg)
	}
	// With a config and no --url, --kb narrows: no fixed scope.
	cfg := clientconfig.Default()
	cfg.ServerURL = stub.srv.URL + "/mcp"
	cfg.ServerRoutedPath = "/mcp/routed"
	cfg.KnownKBs = []string{"kb-a", "kb-b"}
	ws := t.TempDir()
	cfg.Agents = []string{"claude"}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb-a", "kb-b"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	tg, err = resolveTarget(&directFlags{KBs: repeatedString{"kb-a"}}, "claude", ws)
	if err != nil || tg.Fixed != nil || !reflect.DeepEqual(tg.Narrow, []string{"kb-a"}) {
		t.Fatalf("%v %+v", err, tg)
	}
	// AC: AC-call-without-config-13 (the refusal; the exit code is the command's)
	if _, err := resolveTarget(&directFlags{KBs: repeatedString{"kb-z"}}, "claude", ws); err == nil || !strings.Contains(err.Error(), "kb-a, kb-b") {
		t.Errorf("outside the scope: %v", err)
	}
}

func TestResolveTargetUnsetLongTokenEnvSaysItLooksLikeAValue(t *testing.T) {
	targetEnv(t)
	stub := newHealthStub(t, true)
	const pasted = "a3f9c2d1e8b7a3f9c2d1e8b7a3f9"
	_, err := resolveTarget(&directFlags{URL: stub.srv.URL, TokenEnv: pasted}, "", t.TempDir())
	if err == nil || strings.Contains(err.Error(), pasted) || !strings.Contains(err.Error(), "NAME of a variable") || !strings.Contains(err.Error(), "looks like a token value") {
		t.Errorf("err = %v", err)
	}
}

func TestResolveTargetHealth401WithoutTokenSaysToPassTokenEnv(t *testing.T) {
	targetEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	_, err := resolveTarget(&directFlags{URL: srv.URL}, "", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "pass --token-env <VAR>") {
		t.Errorf("err = %v", err)
	}
}

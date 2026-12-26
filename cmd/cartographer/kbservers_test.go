package main

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

type kbFake struct {
	mu   sync.Mutex
	url  string
	seen []string // "<Authorization> <path>?<query> <body>"
}

func newKBFake(t *testing.T) *kbFake {
	f := &kbFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"test"}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, r.Header.Get("Authorization")+" "+r.URL.String()+" "+string(raw))
		f.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": textResult("ok", false)})
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL + "/mcp"
	return f
}

// twoKBServers saves a client file with s1 (kb-a, shared) and s2 (kb-b,
// shared) and binds the returned folder to every KB.
func twoKBServers(t *testing.T) (a, b *kbFake, ws string) {
	a, b = newKBFake(t), newKBFake(t)
	home, ws := t.TempDir(), t.TempDir()
	setHome(t, home)
	cfg := clientconfig.Default()
	cfg.Servers = []clientconfig.Server{
		{Name: "s1", URL: a.url, Auth: true, Token: "token-one"},
		{Name: "s2", URL: b.url, Auth: true, Token: "token-two"},
	}
	cfg.ServerName, cfg.ServerURL, cfg.Auth, cfg.Token = "s1", a.url, true, "token-one"
	perServer := map[string][]string{"s1": {"kb-a", "shared"}, "s2": {"kb-b", "shared"}}
	var views []*clientconfig.Config
	for _, s := range []string{"s1", "s2"} {
		v, err := cfg.ForServer(s)
		if err != nil {
			t.Fatal(err)
		}
		v.KnownKBs, v.ServerRoutedPath = perServer[s], "/mcp/routed"
		views = append(views, v)
	}
	names, _ := clientconfig.KBNames(perServer)
	cfg.MergeServers(views, names, perServer)
	cfg.Agents = []string{"claude"}
	if err := cfg.BindWorkspace("claude", ws, names); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	return a, b, ws
}

func checkReached(t *testing.T, label string, want, other *kbFake, token string) {
	t.Helper()
	if len(want.seen) == 0 || len(other.seen) != 0 {
		t.Fatalf("%s: reached %d, the other %d", label, len(want.seen), len(other.seen))
	}
	for _, line := range want.seen {
		if !strings.HasPrefix(line, "Bearer "+token+" ") {
			t.Errorf("%s: wrong token: %s", label, line)
		}
	}
	want.seen = nil
}

// AC-client-multi-server-26
func TestCall_ServerOfTheKB(t *testing.T) {
	a, b, ws := twoKBServers(t)
	for _, c := range []struct {
		name, server string
		args         []string
	}{
		{"kb of s2", "s2", []string{"search", "kb=kb-b"}},
		{"--kb of s2", "s2", []string{"search", "--kb", "kb-b"}},
		{"qualified", "s2", []string{"search", "kb=s2/shared"}},
		{"ambiguous", "s1", []string{"search", "kb=shared"}},
		{"ambiguous --kb", "s1", []string{"search", "--kb", "shared"}},
	} {
		code, _, errOut := runCall(t, "", append([]string{"--provider", "claude", "--dir", ws}, c.args...)...)
		if code != 0 || !strings.Contains(errOut, "server: "+c.server+"\n") {
			t.Fatalf("%s: code %d, stderr %s", c.name, code, errOut)
		}
		if c.server == "s1" {
			checkReached(t, c.name, a, b, "token-one")
		} else {
			checkReached(t, c.name, b, a, "token-two")
		}
	}
}

// AC-client-multi-server-26
func TestWatch_ServerOfTheKB(t *testing.T) {
	a, b, _ := twoKBServers(t)
	var errOut string
	withStdout(t, func() {
		errOut = withStderr(t, func() { run([]string{"watch", "--kb", "s2/shared", "--once"}) })
	})
	if !strings.Contains(errOut, "server: s2\n") || len(b.seen) == 0 || !strings.Contains(b.seen[0], "/kbs/shared/events") {
		t.Fatalf("stderr %s, seen %v", errOut, b.seen)
	}
	checkReached(t, "watch", b, a, "token-two")
}

// AC-client-multi-server-26
func TestKBCommands_ResolveServerOfKB(t *testing.T) {
	a, b, _ := twoKBServers(t)
	cfg, err := loadClientConfigOrDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ server, kb, url, bare string }{
		{"", "kb-b", b.url, "kb-b"},
		{"", "s2/shared", b.url, "shared"},
		{"s2", "shared", b.url, "shared"},
		{"", "", a.url, ""},
		{"", "unknown", a.url, "unknown"},
	} {
		view, kb, err := kbServer(cfg, c.server, c.kb)
		if err != nil || view.ServerURL != c.url || kb != c.bare {
			t.Errorf("kbServer(%q, %q) = %v %q %v", c.server, c.kb, view, kb, err)
		}
	}
	if _, _, err := kbServer(cfg, "", "shared"); err == nil {
		t.Error("an ambiguous name must be refused")
	}
	if got := localSpellings(cfg, "shared"); len(got) != 1 || got[0] != "s1/shared" {
		t.Errorf("localSpellings(shared) = %v", got)
	}
}

// Options follow the KB under every local spelling, and a bare entry another
// server's KB of the same name shares is copied, never moved or dropped.
func TestRenameKBOptions_Spellings(t *testing.T) {
	read := clientconfig.KBOption{Access: clientconfig.KBAccessRead}
	for name, c := range map[string]struct {
		options    map[string]clientconfig.KBOption
		old, newer string
		want       []string
	}{
		"qualified, renamed": {map[string]clientconfig.KBOption{"s1/kb-a": read}, "kb-a", "kb-x", []string{"s1/kb-x"}},
		"qualified, dropped": {map[string]clientconfig.KBOption{"s1/kb-a": read}, "kb-a", "", nil},
		"shared, renamed":    {map[string]clientconfig.KBOption{"shared": read}, "shared", "kb-x", []string{"s1/kb-x", "shared"}},
		"shared, dropped":    {map[string]clientconfig.KBOption{"shared": read, "s1/shared": read}, "shared", "", []string{"shared"}},
	} {
		t.Run(name, func(t *testing.T) {
			twoKBServers(t)
			cfg, err := loadClientConfigOrDefault()
			if err != nil {
				t.Fatal(err)
			}
			cfg.KBOptions = c.options
			renameKBOptions(cfg, c.old, c.newer)
			if got := slices.Sorted(maps.Keys(cfg.KBOptions)); !slices.Equal(got, c.want) {
				t.Errorf("options = %v, want %v", got, c.want)
			}
		})
	}
}

// A new name another server serves must not merge the two KBs' options.
func TestRenameKBOptions_NewNameServedElsewhere(t *testing.T) {
	read := clientconfig.KBOption{Access: clientconfig.KBAccessRead}
	off := false
	theirs := clientconfig.KBOption{Artifacts: &off}
	for name, options := range map[string]map[string]clientconfig.KBOption{
		"new name has options": {"kb-a": read, "kb-b": theirs},
		"new name has none":    {"kb-a": read},
	} {
		t.Run(name, func(t *testing.T) {
			twoKBServers(t)
			cfg, err := loadClientConfigOrDefault()
			if err != nil {
				t.Fatal(err)
			}
			_, hadTheirs := options["kb-b"]
			cfg.KBOptions = options
			renameKBOptions(cfg, "kb-a", "kb-b")
			want := map[string]clientconfig.KBOption{"s1/kb-b": read}
			if hadTheirs {
				want["s2/kb-b"] = theirs
			}
			if !maps.Equal(cfg.KBOptions, want) {
				t.Errorf("options = %+v, want %+v", cfg.KBOptions, want)
			}
		})
	}
}

// A binding of the renamed KB must keep naming the local server's one.
func TestRewriteBindings_NewNameServedElsewhere(t *testing.T) {
	twoKBServers(t)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-a"}}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := rewriteBindings("kb-a", "kb-b"); err != nil {
		t.Fatal(err)
	}
	if cfg, err = clientconfig.Load(dir); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Clients["claude"].KBs; !slices.Equal(got, []string{"s1/kb-b"}) {
		t.Errorf("bound = %v, want [s1/kb-b]", got)
	}
}

// With a remote server first, the KB's own server decides what "local" means.
func TestCheckLocalTarget_ServerOfTheKB(t *testing.T) {
	_, _, _ = twoKBServers(t)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].URL, cfg.ServerURL = "https://example.com/mcp", "https://example.com/mcp"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(t.TempDir(), "none.yaml")
	for _, c := range []struct {
		run  func([]string) int
		args []string
	}{
		{cmdKBRename, []string{"kb-b", "kb-x"}},
		{cmdKBUnmount, []string{"kb-b"}},
		{cmdKBReauthor, []string{"kb-b"}},
	} {
		var errOut string
		withStdout(t, func() {
			errOut = withStderr(t, func() { c.run(append([]string{"--config", none}, c.args...)) })
		})
		// kb-b is s2's, and s2 is on this machine.
		if strings.Contains(errOut, "this machine's client points at") {
			t.Errorf("refused as remote: %s", errOut)
		}
	}
}

// With nothing naming the old KB, a rename onto a name another server serves
// must still move that server's bare options, or they stop applying to it.
func TestKBRename_MovesTheOtherServersOptions(t *testing.T) {
	twoKBServers(t)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	read := clientconfig.KBOption{Access: clientconfig.KBAccessRead}
	cfg.KBOptions = map[string]clientconfig.KBOption{"kb-b": read}
	cfg.Workspaces = nil
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	index := filepath.Join(data, "kb-a", "data", "index.md")
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("# kb-a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(t.TempDir(), "none.yaml")
	var code int
	withStdout(t, func() {
		withStderr(t, func() { code = cmdKBRename([]string{"--config", none, "--data", data, "kb-a", "kb-b"}) })
	})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if cfg, err = clientconfig.Load(dir); err != nil {
		t.Fatal(err)
	}
	if want := map[string]clientconfig.KBOption{"s2/kb-b": read}; !maps.Equal(cfg.KBOptions, want) {
		t.Errorf("options = %+v, want %+v", cfg.KBOptions, want)
	}
}

// The derived binding and the consent follow the local KB, not the bare name
// another server answers to.
func TestRewriteBindings_DerivedNewNameServedElsewhere(t *testing.T) {
	twoKBServers(t)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "r")
	state := clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"claude": {{Path: repo, Remote: "example.com/owner/r", KBs: []string{"kb-a"}, Sources: []clientconfig.DerivedSource{{KB: "kb-a", Key: "r"}}}},
	}}
	if err := clientconfig.SaveDerived(dir, state); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.SaveConsent(dir, []clientconfig.DerivedConsent{{KB: "kb-a", Path: repo, Remote: "example.com/owner/r"}}); err != nil {
		t.Fatal(err)
	}
	if err := rewriteBindings("kb-a", "kb-b"); err != nil {
		t.Fatal(err)
	}
	got := clientconfig.LoadDerived(dir).Bindings["claude"]
	if len(got) != 1 || !slices.Equal(got[0].KBs, []string{"s1/kb-b"}) || got[0].Sources[0].KB != "s1/kb-b" {
		t.Errorf("derived = %+v, want s1/kb-b", got)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if consent := cfg.Consent(); len(consent) != 1 || consent[0].KB != "s1/kb-b" {
		t.Errorf("consent = %+v, want s1/kb-b", consent)
	}
}

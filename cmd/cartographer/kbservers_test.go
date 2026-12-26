package main

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	names, _ := clientconfig.KBNames(perServer, nil)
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

// localIs says f is the server of this machine: two loopback servers serving a
// name are told apart by the port of the local server's config.
func localIs(t *testing.T, f *kbFake) {
	t.Helper()
	u, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(config, []byte("http: 127.0.0.1:"+u.Port()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	localServerConfig = config
	t.Cleanup(func() { localServerConfig = "" })
}

// calls are the tools/call requests f received.
func (f *kbFake) calls() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, line := range f.seen {
		if strings.Contains(line, `"method":"tools/call"`) {
			n++
		}
	}
	return n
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

// AC-client-multi-server-26: a write never takes the first of the servers that
// serve a bare name.
func TestCall_WriteOfASharedNameIsRefused(t *testing.T) {
	a, b, ws := twoKBServers(t)
	for name, c := range map[string][]string{
		"argument": {"concept_write", "kb=shared"},
		"--kb":     {"concept_write", "--kb", "shared"},
		"both":     {"concept_write", "kb=shared", "--kb", "shared"},
	} {
		code, out, errOut := runCall(t, "", append([]string{"--provider", "claude", "--dir", ws}, c...)...)
		if code == 0 || !strings.Contains(out+errOut, "s1/shared or s2/shared") || a.calls()+b.calls() != 0 {
			t.Errorf("%s: code %d, wrote %d and %d: %s%s", name, code, a.calls(), b.calls(), out, errOut)
		}
	}
	in := `{"tool":"concept_write","arguments":{"kb":"shared"}}` + "\n"
	if code, out, _ := runCall(t, in, "--provider", "claude", "--dir", ws, "--batch", "-"); code == 0 || a.calls()+b.calls() != 0 {
		t.Errorf("batch: code %d: %s", code, out)
	}
	a.seen, b.seen = nil, nil
	if code, out, errOut := runCall(t, "", "--provider", "claude", "--dir", ws, "concept_write", "kb=s2/shared"); code != 0 {
		t.Errorf("qualified: %d %s%s", code, out, errOut)
	}
	if a.calls() != 0 || b.calls() != 1 {
		t.Errorf("qualified write: %d and %d", a.calls(), b.calls())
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
	localIs(t, a)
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
			a, _, _ := twoKBServers(t)
			localIs(t, a)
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
		{cmdKBAttach, []string{"kb-b", "--remote", "https://example.com/owner/kb.git"}},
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

// AC-client-multi-server-26
func TestCall_NoKBUsesTheFirstServer(t *testing.T) {
	a, b, ws := twoKBServers(t)
	code, out, errOut := runCall(t, "", "--provider", "claude", "--dir", ws, "search")
	if code != 0 || out != "ok\n" || !strings.Contains(errOut, "server: s1\n") {
		t.Fatalf("call: code %d, stdout %q, stderr %s", code, out, errOut)
	}
	checkReached(t, "call", a, b, "token-one")
	// watch follows one KB and refuses a run with none: nothing is reached.
	var watched int
	withStderr(t, func() { watched = run([]string{"watch", "--once"}) })
	if watched != 2 || len(a.seen)+len(b.seen) != 0 {
		t.Fatalf("watch with no KB: code %d, reached %v %v", watched, a.seen, b.seen)
	}
}

// AC-client-multi-server-26: with one server nothing is added.
func TestCallAndWatch_OneServerUnchanged(t *testing.T) {
	a := newKBFake(t)
	home := t.TempDir()
	setHome(t, home)
	cfg := clientconfig.Default()
	cfg.ServerURL, cfg.ServerRoutedPath = a.url, "/mcp/routed"
	cfg.Auth, cfg.Token, cfg.KnownKBs = true, "token-one", []string{"kb-a"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCall(t, "", "--provider", "claude", "--dir", t.TempDir(), "search", "kb=kb-a")
	if code != 0 || out != "ok\n" || errOut != "" {
		t.Fatalf("call: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	withStdout(t, func() {
		errOut = withStderr(t, func() { run([]string{"watch", "--kb", "kb-a", "--once"}) })
	})
	if strings.Contains(errOut, "server: ") {
		t.Errorf("watch: stderr %s", errOut)
	}
}

// The messages name the knowledge_bases keys that change, and the move of
// another server's entry is said before it happens.
func TestKBOptionMessages_NameTheKeys(t *testing.T) {
	a, _, _ := twoKBServers(t)
	localIs(t, a)
	read := clientconfig.KBOption{Access: clientconfig.KBAccessRead}
	editConfig(t, os.Getenv("HOME"), func(c *clientconfig.Config) {
		c.KBOptions = map[string]clientconfig.KBOption{"shared": read, "s1/shared": read, "kb-b": read}
	})
	var out strings.Builder
	printUnmountPreflight(&out, &unmountPlan{Name: "shared", Options: kbOptionMoves("shared", "")[:1]})
	wantAll(t, out.String(), "removing knowledge_bases.s1/shared\n")
	if got := kbOptionMoves("shared", ""); len(got) != 1 {
		t.Errorf("unmount changes %+v, want s1/shared only", got)
	}
	out.Reset()
	printRenamePreflight(&out, &renamePlan{Old: "shared", New: "kb-b", Options: kbOptionMoves("shared", "kb-b"), Theirs: theirKBOptionRefs("shared", "kb-b")})
	wantAll(t, out.String(),
		"moving knowledge_bases.kb-b, another server's, to knowledge_bases.s2/kb-b\n",
		"moving knowledge_bases.s1/shared to knowledge_bases.s1/kb-b\n",
		"copying knowledge_bases.shared to knowledge_bases.s1/kb-b\n")
}

// An unmounted KB of a shared name leaves no consent or derived binding.
func TestRemoveBindings_SharedNameDropsDerived(t *testing.T) {
	a, _, _ := twoKBServers(t)
	localIs(t, a)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "r")
	state := clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"claude": {{Path: repo, Remote: "example.com/owner/r", KBs: []string{"s1/shared"}, Sources: []clientconfig.DerivedSource{{KB: "s1/shared", Key: "r"}}}},
	}}
	if err := clientconfig.SaveDerived(dir, state); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.SaveConsent(dir, []clientconfig.DerivedConsent{{KB: "s1/shared", Path: repo, Remote: "example.com/owner/r"}}); err != nil {
		t.Fatal(err)
	}
	if err := removeBindings("shared"); err != nil {
		t.Fatal(err)
	}
	if got := clientconfig.LoadDerived(dir).Bindings["claude"]; len(got) != 0 {
		t.Errorf("derived = %+v, want none", got)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if consent := cfg.Consent(); len(consent) != 0 {
		t.Errorf("consent = %+v, want none", consent)
	}
}

// Each line of a batch reaches the server of its own KB.
func TestCallBatch_EachLineItsServer(t *testing.T) {
	a, b, ws := twoKBServers(t)
	in := `{"tool":"search","arguments":{"kb":"kb-b"}}` + "\n" +
		`{"tool":"search","arguments":{"kb":"shared"}}` + "\n" +
		`{"tool":"search","arguments":{"kb":"s2/shared"}}` + "\n" +
		`{"tool":"search","arguments":{}}` + "\n"
	code, out, errOut := runCall(t, in, "--provider", "claude", "--dir", ws, "--batch", "-")
	if code != 0 || strings.Count(errOut, "server: s1\n") != 1 || strings.Count(errOut, "server: s2\n") != 1 {
		t.Fatalf("code %d, stdout %s, stderr %s", code, out, errOut)
	}
	if len(a.seen) != 2 || len(b.seen) != 2 {
		t.Fatalf("reached s1 %v, s2 %v", a.seen, b.seen)
	}
	for f, token := range map[*kbFake]string{a: "token-one", b: "token-two"} {
		for _, line := range f.seen {
			if !strings.HasPrefix(line, "Bearer "+token+" ") {
				t.Errorf("wrong token: %s", line)
			}
		}
	}
}

// mcp --kb is checked against the KBs of every server.
func TestResolveTarget_MCPKBOfAnyServer(t *testing.T) {
	_, _, ws := twoKBServers(t)
	for _, kb := range []string{"kb-b", "s2/kb-b", "s2/shared"} {
		if _, err := resolveTarget(&directFlags{KBs: []string{kb}}, "claude", ws); err != nil {
			t.Errorf("--kb %s: %v", kb, err)
		}
	}
	_, err := resolveTarget(&directFlags{KBs: []string{"shared"}}, "claude", ws)
	if err == nil || !strings.Contains(err.Error(), "s1/shared or s2/shared") {
		t.Errorf("--kb shared: %v", err)
	}
}

// An identity of <server>/<kb> authors the writes to that server's KB.
func TestCLIAuthor_QualifiedIdentity(t *testing.T) {
	twoKBServers(t)
	_, cfg, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Identities = map[string]string{
		"s2/shared": "Two <two@example.com>",
		"shared":    "Bare <bare@example.com>",
	}
	view, kb, err := kbServer(cfg, "", "s2/shared")
	if err != nil {
		t.Fatal(err)
	}
	if got := cliAuthor(view, kb, "", io.Discard); got != "Two <two@example.com>" {
		t.Errorf("author = %q", got)
	}
}

// With both servers on this machine the local one of a KB is the one that serves
// it, not the first: rename and unmount find <server>/<kb> of the second.
func TestKBRenameUnmount_KBOfTheSecondLocalServer(t *testing.T) {
	read := clientconfig.KBOption{Access: clientconfig.KBAccessRead}
	for name, c := range map[string]struct {
		newName string
		want    []string
		options []string
	}{
		"rename":  {"kb-x", []string{"s2/kb-x"}, []string{"s2/kb-x"}},
		"unmount": {"", nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			twoKBServers(t)
			dir, err := clientconfig.TargetDir()
			if err != nil {
				t.Fatal(err)
			}
			editConfig(t, dir, func(cfg *clientconfig.Config) {
				if err := cfg.Bind("claude", "s2/kb-b"); err != nil {
					t.Fatal(err)
				}
				cfg.KBOptions = map[string]clientconfig.KBOption{"s2/kb-b": read}
			})
			if refs := bindingRefs("kb-b"); !slices.Contains(refs, "providers.claude") {
				t.Errorf("bindingRefs = %v", refs)
			}
			if err := rewriteBindings("kb-b", c.newName); err != nil {
				t.Fatal(err)
			}
			cfg, err := clientconfig.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Clients["claude"].KBs; !slices.Equal(got, c.want) {
				t.Errorf("binding = %v, want %v", got, c.want)
			}
			if got := slices.Sorted(maps.Keys(cfg.KBOptions)); !slices.Equal(got, c.options) {
				t.Errorf("options = %v, want %v", got, c.options)
			}
		})
	}
}

// Of two loopback servers serving a name, the one on the local config's port is
// this machine's; a tunnel on another port keeps its bindings.
func TestKBRename_TheLocalServerIsTheOneOnItsPort(t *testing.T) {
	_, b, _ := twoKBServers(t)
	t.Cleanup(func() { localServerConfig = "" })
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg := loadFor(t, dir)
	config := filepath.Join(t.TempDir(), "server.yaml")
	write := func(port string) {
		if err := os.WriteFile(config, []byte("http: 127.0.0.1:"+port+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(b.url)
	if err != nil {
		t.Fatal(err)
	}
	write(u.Port())
	localServerConfig = config
	if got := localSpellings(cfg, "shared"); !slices.Equal(got, []string{"s2/shared"}) {
		t.Errorf("spellings = %v", got)
	}
	// Neither is on the port: nothing is rewritten and the command says why.
	write("1")
	if got := localSpellings(cfg, "shared"); len(got) != 0 {
		t.Errorf("spellings = %v, want none", got)
	}
	for _, run := range []func() int{
		func() int { return cmdKBRename([]string{"--config", config, "shared", "kb-x"}) },
		func() int { return cmdKBUnmount([]string{"--config", config, "shared"}) },
	} {
		var code int
		errOut := withStderr(t, func() { code = run() })
		if code != 2 || !strings.Contains(errOut, "s1 (") || !strings.Contains(errOut, "s2 (") {
			t.Errorf("code %d: %s", code, errOut)
		}
	}
}

func TestClientListAndShow_AllMeansEveryServer(t *testing.T) {
	twoKBServers(t)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	editConfig(t, dir, func(cfg *clientconfig.Config) {
		if err := cfg.BindAll("claude"); err != nil {
			t.Fatal(err)
		}
	})
	for _, args := range [][]string{{"list"}, {"show", "claude"}} {
		out := withStdout(t, func() { cmdClient(args) })
		wantAll(t, out, "kb-a", "kb-b")
	}
}

// A state file that is gone costs no server its routed endpoint.
func TestCall_LearnsTheRoutedEndpointOfTheServerAsked(t *testing.T) {
	var reached []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"test","mount_mode":"routed","routed_path":"/mcp/routed","kbs":[{"name":"shared"}]}`))
			return
		}
		var m struct{ ID any }
		_ = json.NewDecoder(r.Body).Decode(&m)
		reached = append(reached, r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": textResult("ok", false)})
	}))
	t.Cleanup(server.Close)
	a, _, ws := twoKBServers(t)
	dir, err := clientconfig.TargetDir()
	if err != nil {
		t.Fatal(err)
	}
	editConfig(t, dir, func(cfg *clientconfig.Config) { cfg.Servers[1].URL = server.URL + "/mcp" })
	if err := os.Remove(clientconfig.StatePath(dir)); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCall(t, "", "--provider", "claude", "--dir", ws, "search", "kb=s2/shared")
	if code != 0 || len(reached) == 0 || slices.ContainsFunc(reached, func(p string) bool { return p != "/mcp/routed" }) || a.calls() != 0 {
		t.Errorf("code %d, reached %v: %s%s", code, reached, out, errOut)
	}
}

// A write that names no KB never takes the first of several servers.
func TestCall_AWriteWithNoKBIsRefused(t *testing.T) {
	a, b, ws := twoKBServers(t)
	for name, args := range map[string][]string{
		"alone": {"--provider", "claude", "--dir", ws, "concept_write", "id=x"},
		"batch": {"--provider", "claude", "--dir", ws, "--batch", "-"},
	} {
		in := ""
		if name == "batch" {
			in = `{"tool":"concept_write","arguments":{"id":"x"}}` + "\n"
		}
		code, out, errOut := runCall(t, in, args...)
		if code == 0 || !strings.Contains(out+errOut, "pass kb=") || a.calls()+b.calls() != 0 {
			t.Errorf("%s: code %d, wrote %d and %d: %s%s", name, code, a.calls(), b.calls(), out, errOut)
		}
	}
	// The remedy: name it.
	if code, out, errOut := runCall(t, "", "--provider", "claude", "--dir", ws, "concept_write", "id=x", "kb=kb-b"); code != 0 || a.calls() != 0 || b.calls() != 1 {
		t.Errorf("kb=: code %d, wrote %d and %d: %s%s", code, a.calls(), b.calls(), out, errOut)
	}
}

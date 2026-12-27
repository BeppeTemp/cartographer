package mcpbridge

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	// Canonical, like the binding table: t.TempDir can sit behind a symlink.
	c, err := clientconfig.CanonicalWorkspacePath(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// baseConfig is a provider with a binding elsewhere; unboundConfig has none.
func baseConfig() *clientconfig.Config { return withBinding(unboundConfig()) }

func unboundConfig() *clientconfig.Config {
	return &clientconfig.Config{
		ServerName: "cartographer", ServerURL: "https://example.com/mcp", ServerRoutedPath: "/mcp/routed",
		KnownKBs: []string{"kb-a", "kb-b", "kb-c"},
	}
}

func bind(t *testing.T, cfg *clientconfig.Config, dir string, kbs ...string) {
	t.Helper()
	if err := cfg.BindWorkspace("claude", dir, kbs); err != nil {
		t.Fatal(err)
	}
}

// The resolution matrix of D737: bound, nested, unbound, --no-kb, unmounted.
func TestResolveMatrix(t *testing.T) {
	root := mkdir(t, t.TempDir())
	area := mkdir(t, root, "area")
	repo := mkdir(t, area, "repo")
	other := mkdir(t, root, "other")

	cfg := baseConfig()
	bind(t, cfg, root, "kb-a")           // a binding on the outer folder
	bind(t, cfg, area, "kb-b", "kb-c")   // a nested one wins below it
	bind(t, cfg, mkdir(t, root, "none")) // --no-kb
	ghost := mkdir(t, root, "ghost")
	bind(t, cfg, ghost, "gone") // every bound KB is unmounted

	cases := []struct {
		name string
		dir  string
		want []string
		all  bool
		none bool
	}{
		{"outer binding", other, []string{"kb-a"}, false, false},
		{"nested binding wins", repo, []string{"kb-b", "kb-c"}, false, false},
		{"bound folder itself", area, []string{"kb-b", "kb-c"}, false, false},
		{"no-kb is no KB, never every KB", filepath.Join(root, "none"), nil, false, true},
		{"unmounted KB is no KB", ghost, nil, false, true},
		{"unbound folder is the provider default", t.TempDir(), nil, true, false},
	}
	readOnly := map[string]bool{"unbound folder is the provider default": true}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Resolve(cfg, "claude", c.dir)
			if s.All != c.all || s.None() != c.none || !reflect.DeepEqual(s.KBs, c.want) {
				t.Fatalf("scope = %+v, want kbs=%v all=%v none=%v", s, c.want, c.all, c.none)
			}
			if s.ReadOnly != readOnly[c.name] {
				t.Fatalf("ReadOnly = %v, want %v (only an unbound folder is read-only)", s.ReadOnly, readOnly[c.name])
			}
			if c.none && s.Query() != "" {
				t.Fatalf("an empty set must never produce a kbs= query, got %q", s.Query())
			}
		})
	}
}

func TestResolveUnboundUsesTheProviderBinding(t *testing.T) {
	cfg := baseConfig()
	cfg.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-b"}, KBsSet: true}}
	s := Resolve(cfg, "claude", t.TempDir())
	if s.All || !reflect.DeepEqual(s.KBs, []string{"kb-b"}) {
		t.Fatalf("scope = %+v", s)
	}
	if got := s.Query(); got != "kbs=kb-b&access=read" {
		t.Fatalf("query = %q", got)
	}
}

// A binding whose directory is gone fails closed: no KB, with the reason.
func TestResolveBrokenBindingFailsClosed(t *testing.T) {
	root := mkdir(t, t.TempDir())
	gone := mkdir(t, root, "gone")
	cfg := baseConfig()
	bind(t, cfg, gone, "kb-a")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	s := Resolve(cfg, "claude", gone)
	// The folder itself no longer resolves; a sibling under the bound path is
	// the realistic case, so ask through a path that still canonicalizes.
	if s.Err == nil && !s.None() && !s.All {
		t.Fatalf("scope = %+v", s)
	}
	if s.All {
		t.Fatalf("a broken binding must not fall back to every KB: %+v", s)
	}
}

func TestResolveRootsFallback(t *testing.T) {
	root := mkdir(t, t.TempDir())
	a := mkdir(t, root, "a")
	b := mkdir(t, root, "b")
	plain := mkdir(t, root, "plain")
	cfg := baseConfig()
	bind(t, cfg, a, "kb-a")
	bind(t, cfg, b, "kb-b")

	s, ok := ResolveRoots(cfg, "claude", []string{fileURI(a), fileURI(b), fileURI(plain), "https://example.com/x"})
	if !ok || !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b"}) {
		t.Fatalf("union = %+v ok=%v", s, ok)
	}
	// Each KB remembers the root that bound it: its writes take that
	// repository's git identity (D904).
	if want := map[string][]string{"kb-a": {a}, "kb-b": {b}}; !reflect.DeepEqual(s.Dirs, want) {
		t.Errorf("dirs = %v, want %v", s.Dirs, want)
	}
	if s.ReadOnly || strings.Contains(s.Query(), "access") {
		t.Errorf("a root-derived binding is never read-only: %+v", s)
	}
	if _, ok := ResolveRoots(cfg, "claude", []string{fileURI(plain)}); ok {
		t.Fatal("an unbound root must leave the provider scope alone")
	}
	if _, ok := ResolveRoots(cfg, "claude", nil); ok {
		t.Fatal("no roots must leave the provider scope alone")
	}
}

func fileURI(p string) string {
	p = filepath.ToSlash(p)
	if runtime.GOOS == "windows" {
		return "file:///" + p
	}
	return "file://" + p
}

func TestRootPath(t *testing.T) {
	cases := []struct {
		uri  string
		want string
		ok   bool
	}{
		{"file:///home/user/area", filepath.FromSlash("/home/user/area"), true},
		{"file:///C:/Users/user/area", filepath.FromSlash("C:/Users/user/area"), true},
		{"file://localhost/home/user", filepath.FromSlash("/home/user"), true},
		{"https://example.com/x", "", false},
		{"file://", "", false},
	}
	for _, c := range cases {
		got, ok := rootPath(c.uri)
		if ok != c.ok || got != c.want {
			t.Errorf("rootPath(%q) = %q, %v; want %q, %v", c.uri, got, ok, c.want, c.ok)
		}
	}
}

func TestQueryEscapesAndSorts(t *testing.T) {
	s := Scope{KBs: []string{"kb a", "kb-b"}}
	if got := s.Query(); !strings.HasPrefix(got, "kbs=kb+a,kb-b") {
		t.Fatalf("query = %q", got)
	}
}

// The read-only flag survives to the query in every shape, and an empty set is
// still never sent as kbs=.
func TestQueryReadOnly(t *testing.T) {
	cases := []struct {
		s    Scope
		want string
	}{
		{Scope{All: true}, ""},
		{Scope{All: true, ReadOnly: true}, "access=read"},
		{Scope{KBs: []string{"kb-a", "kb-b"}}, "kbs=kb-a,kb-b"},
		{Scope{KBs: []string{"kb-a", "kb-b"}, ReadOnly: true}, "kbs=kb-a,kb-b&access=read"},
		{Scope{ReadOnly: true}, "access=read"},
	}
	for _, c := range cases {
		if got := c.s.Query(); got != c.want {
			t.Errorf("%+v: query = %q, want %q", c.s, got, c.want)
		}
	}
}

// With the provider default read-only, roots that bind nothing keep it.
func TestResolveRootsUnboundKeepsReadOnlyProviderScope(t *testing.T) {
	cfg := baseConfig()
	plain := mkdir(t, t.TempDir())
	if _, ok := ResolveRoots(cfg, "claude", []string{fileURI(plain)}); ok {
		t.Fatal("an unbound root must leave the provider scope alone")
	}
	if s := Resolve(cfg, "claude", plain); !s.ReadOnly || !s.All {
		t.Fatalf("provider scope = %+v, want read-only All", s)
	}
}

// The bridge's header constants are the server's.
func TestAccessConstantsMatchTheServer(t *testing.T) {
	if accessHeader != mcpserver.AccessHeader || accessRead != mcpserver.AccessReadValue {
		t.Fatalf("bridge %q=%q, server %q=%q", accessHeader, accessRead, mcpserver.AccessHeader, mcpserver.AccessReadValue)
	}
	if provisionedParam != mcpserver.ProvisionedParam || provisionedValue != mcpserver.ProvisionedValue {
		t.Fatalf("bridge %q=%q, server %q=%q", provisionedParam, provisionedValue, mcpserver.ProvisionedParam, mcpserver.ProvisionedValue)
	}
}

// A provider with no binding that the bridge serves only for plugin tools
// behaves like the HTTP entry it replaced: read-write, the provider's KB set,
// kb_options read-only KBs kept, no roots question, no unbound note. The
// unbound default (read-only) must not leak into it.
func TestResolvePluginOnlyScopeIsTheHTTPEntrys(t *testing.T) {
	plugins := map[string]clientconfig.PluginEntry{"team": {Source: "/p", Enabled: true, Approved: "a", Tools: []string{"team_x"}}}
	t.Run("provider default", func(t *testing.T) {
		cfg := unboundConfig()
		cfg.Plugins = plugins
		cfg.KBOptions = map[string]clientconfig.KBOption{"kb-b": {Access: clientconfig.KBAccessRead}}
		s := Resolve(cfg, "claude", t.TempDir())
		if !s.All || s.ReadOnly || s.Unbound || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-b"}) {
			t.Fatalf("scope = %+v", s)
		}
		if got := s.Query(); strings.Contains(got, "access=read&") || got == "access=read" {
			t.Fatalf("query %q must not be read-only", got)
		}
	})
	t.Run("provider binding", func(t *testing.T) {
		cfg := unboundConfig()
		cfg.Plugins = plugins
		cfg.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-b", "kb-c"}, KBsSet: true}}
		cfg.KBOptions = map[string]clientconfig.KBOption{"kb-b": {Access: clientconfig.KBAccessRead}, "kb-a": {Access: clientconfig.KBAccessRead}}
		s := Resolve(cfg, "claude", t.TempDir())
		if s.All || s.ReadOnly || s.Unbound || !reflect.DeepEqual(s.KBs, []string{"kb-b", "kb-c"}) || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-b"}) {
			t.Fatalf("scope = %+v", s)
		}
	})
	t.Run("unbound_access is not applied", func(t *testing.T) {
		cfg := unboundConfig()
		cfg.Plugins = plugins
		cfg.UnboundModes = map[string]string{"default": "read"}
		if s := Resolve(cfg, "claude", t.TempDir()); s.ReadOnly || s.Unbound {
			t.Fatalf("scope = %+v", s)
		}
	})
	t.Run("a provider with bindings is unchanged", func(t *testing.T) {
		with, without := unboundConfig(), unboundConfig()
		with.Plugins = plugins
		dir := mkdir(t, t.TempDir())
		bind(t, with, dir, "kb-a")
		bind(t, without, dir, "kb-a")
		other := t.TempDir()
		if a, b := Resolve(with, "claude", other), Resolve(without, "claude", other); !reflect.DeepEqual(a, b) || !a.ReadOnly || !a.Unbound {
			t.Fatalf("with plugin %+v, without %+v", a, b)
		}
	})
}

// The scope follows the shape of the provider, not the live plugin state: after
// `plugin disable` and before the next sync the entry is still the bridge, and
// its sessions must stay read-write.
func TestResolvePluginOnlyScopeSurvivesDisableBeforeSync(t *testing.T) {
	cfg := unboundConfig()
	cfg.Plugins = map[string]clientconfig.PluginEntry{"team": {Source: "/p", Enabled: true, Approved: "a", Tools: []string{"team_x"}}}
	if !cfg.UsesBridge("claude", cfg.ServerRoutedPath) {
		t.Fatal("precondition: the plugin selects the bridge")
	}
	cfg.Plugins["team"] = clientconfig.PluginEntry{Source: "/p", Enabled: false, Approved: "a", Tools: []string{"team_x"}}
	if cfg.UsesBridge("claude", cfg.ServerRoutedPath) {
		t.Fatal("precondition: sync would now write the HTTP entry")
	}
	if s := Resolve(cfg, "claude", t.TempDir()); !s.All || s.ReadOnly || s.Unbound {
		t.Fatalf("scope = %+v, want the read-write provider default", s)
	}
	// A provider with workspaces started in an unbound folder keeps the read-only unbound scope.
	bind(t, cfg, mkdir(t, t.TempDir()), "kb-a")
	if s := Resolve(cfg, "claude", t.TempDir()); !s.ReadOnly || !s.Unbound {
		t.Fatalf("bound provider, unbound folder: %+v", s)
	}
}

// A workspace-scope provider whose derived bindings are lost (the derived file
// is missing, foreign or of another version: an empty state) must not read as
// "no binding": it keeps the read-only unbound scope, never the whole KB set
// read-write.
func TestResolveWorkspaceScopeWithLostDerivedStateStaysReadOnly(t *testing.T) {
	cfg := unboundConfig()
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	cfg.SetDerived(clientconfig.DerivedState{})
	if s := Resolve(cfg, "claude", t.TempDir()); !s.ReadOnly || !s.Unbound {
		t.Fatalf("scope = %+v, want the read-only unbound provider scope", s)
	}
}

// Bind, then unbind with no sync: the bridge entry is still there and the
// session is the HTTP entry's (read-write, no roots question), the documented
// consequence of deciding the scope from the provider's shape.
func TestResolveLastUnbindBeforeSyncServesReadWrite(t *testing.T) {
	cfg := unboundConfig()
	dir := mkdir(t, t.TempDir())
	bind(t, cfg, dir, "kb-a")
	if s := Resolve(cfg, "claude", t.TempDir()); !s.ReadOnly || !s.Unbound {
		t.Fatalf("bound provider, unbound folder: %+v", s)
	}
	if err := cfg.UnbindWorkspace("claude", dir); err != nil {
		t.Fatal(err)
	}
	if s := Resolve(cfg, "claude", t.TempDir()); !s.All || s.ReadOnly || s.Unbound {
		t.Fatalf("after unbind: %+v, want the read-write provider default", s)
	}
}

// A provider whose MCP mode is cli reaches the KBs only through `call`, which
// runs this resolution: its folder bindings, explicit and derived, narrow it
// although its projection scope is the default (#1804). An unbound folder keeps
// the global set.
func TestResolveCLIProviderIsNarrowedByBindings(t *testing.T) {
	if _, err := configurator.ReplacePlugins([]configurator.PluginSpec{
		{Name: "fork-cli", Base: string(configurator.ProviderCrush), MCPMode: configurator.MCPModeCLI, Active: true},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = configurator.ReplacePlugins(nil) })

	root := mkdir(t, t.TempDir())
	explicit := mkdir(t, root, "explicit")
	derived := mkdir(t, root, "derived")
	free := mkdir(t, root, "free")

	cfg := unboundConfig()
	if err := cfg.BindWorkspace("fork-cli", explicit, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"fork-cli": {{Path: derived, KBs: []string{"kb-b"}}},
	}})
	cfg.AcceptAllPending()
	if cfg.WorkspaceScope("fork-cli") == clientconfig.ScopeWorkspace {
		t.Fatal("the test needs the default scope")
	}

	for _, c := range []struct {
		name, dir string
		want      []string
	}{
		{"explicit", explicit, []string{"kb-a"}},
		{"derived", derived, []string{"kb-b"}},
	} {
		got := Resolve(cfg, "fork-cli", c.dir)
		if got.All || got.Err != nil || !reflect.DeepEqual(got.KBs, c.want) {
			t.Errorf("%s: scope = %+v, want only %v", c.name, got, c.want)
		}
	}
	if got := Resolve(cfg, "fork-cli", free); !got.All {
		t.Errorf("unbound folder: scope = %+v, want the global set", got)
	}
	// An MCP provider in the same configuration is not given derived bindings
	// at provider scope: the rule is the cli mode's.
	cfg.SetDerived(clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{
		"claude": {{Path: derived, KBs: []string{"kb-b"}}},
	}})
	cfg.AcceptAllPending()
	if got := Resolve(cfg, "claude", derived); got.Binding != nil {
		t.Errorf("claude at provider scope got a derived binding: %+v", got)
	}
}

// A linked worktree of a --worktrees binding resolves like the bound folder:
// its KBs, writable (#2196).
func TestResolveLinkedWorktreeOfWorktreesBinding(t *testing.T) {
	root := mkdir(t, t.TempDir())
	repo := mkdir(t, root, "repo", "main")
	wt := mkdir(t, root, "repo", "wt1")
	prev := clientconfig.LinkedWorktrees
	clientconfig.LinkedWorktrees = func(string) ([]string, error) { return []string{wt}, nil }
	t.Cleanup(func() { clientconfig.LinkedWorktrees = prev })

	cfg := baseConfig()
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"kb-b"}, clientconfig.BindOptions{Worktrees: true}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{repo, wt} {
		s := Resolve(cfg, "claude", dir)
		if s.Err != nil || s.Unbound || s.ReadOnly || !reflect.DeepEqual(s.KBs, []string{"kb-b"}) {
			t.Errorf("%s: scope = %+v, want kb-b writable and bound", dir, s)
		}
	}
}

// transversalConfig is a workspace-scope claude with kb-a transversal.
func transversalConfig(t *testing.T) *clientconfig.Config {
	t.Helper()
	cfg := baseConfig()
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	cfg.SetKBTransversal("kb-a", true)
	return cfg
}

// AC-transv-5: in a folder bound to kb-b a workspace-scope session also reaches
// the transversal kb-a, read-only.
func TestResolveTransversalReadOnly(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := transversalConfig(t)
	bind(t, cfg, root, "kb-b")
	s := Resolve(cfg, "claude", root)
	if !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b"}) || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-a"}) || !reflect.DeepEqual(s.Transversal, []string{"kb-a"}) {
		t.Fatalf("scope = %+v", s)
	}
	if got := s.Query(); got != "kbs=kb-a,kb-b&readonly=kb-a&reach=kb-a" {
		t.Errorf("query = %q", got)
	}
	if got := s.Describe(); !strings.HasPrefix(got, "kb-b (workspace ") || !strings.Contains(got, "; + kb-a read-only (transversal)") || strings.Count(got, "kb-a") != 1 {
		t.Errorf("describe = %q: kb-a must be named once, on the + part", got)
	}
	// A provider in provider scope is unaffected.
	cfg2 := baseConfig()
	cfg2.SetKBTransversal("kb-a", true)
	bind(t, cfg2, root, "kb-b")
	if s := Resolve(cfg2, "claude", root); !reflect.DeepEqual(s.KBs, []string{"kb-b"}) || s.Transversal != nil {
		t.Errorf("provider scope scope = %+v", s)
	}
}

// AC-transv-6: a KB the folder is bound to keeps the folder's access; --no-kb
// and a binding with an error get no transversal KB.
func TestResolveTransversalNotWhereExcluded(t *testing.T) {
	root := mkdir(t, t.TempDir())
	both := mkdir(t, root, "both")
	none := mkdir(t, root, "none")
	gone := mkdir(t, root, "gone")
	cfg := transversalConfig(t)
	bind(t, cfg, both, "kb-a", "kb-b")
	bind(t, cfg, none)
	bind(t, cfg, gone, "kb-b")
	s := Resolve(cfg, "claude", both)
	if s.ReadOnlyKBs != nil || s.Transversal != nil || strings.Contains(s.Query(), "readonly") {
		t.Errorf("a bound transversal KB must keep the folder's access: %+v", s)
	}
	cfg.SetKBAccess("kb-a", "read")
	if s := Resolve(cfg, "claude", both); !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-a"}) || s.Transversal != nil {
		t.Errorf("access=read of the KB still applies: %+v", s)
	}
	if s := Resolve(cfg, "claude", none); !s.None() || s.Transversal != nil {
		t.Errorf("--no-kb must stay empty: %+v", s)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	if s := Resolve(cfg, "claude", gone); s.Err != nil && (len(s.KBs) > 0 || s.Transversal != nil) {
		t.Errorf("an erroring binding must stay empty: %+v", s)
	}
	broken := &Scope{Err: os.ErrNotExist}
	if broken.Describe() != "no KB (file does not exist)" {
		t.Errorf("describe of an error scope = %q", broken.Describe())
	}
}

// AC-transv-7: an unbound folder with an explicit provider binding gets the
// transversal KB, named read-only when the mode is write.
func TestProviderScopeTransversal(t *testing.T) {
	cfg := transversalConfig(t)
	cfg.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-b", "kb-c"}, KBsSet: true}}
	cfg.UnboundModes = map[string]string{"default": "write"}
	s := Resolve(cfg, "claude", t.TempDir())
	if got := s.Query(); got != "kbs=kb-a,kb-b,kb-c&readonly=kb-a&reach=kb-a" {
		t.Errorf("write mode query = %q", got)
	}
	cfg.UnboundModes = nil
	s = Resolve(cfg, "claude", t.TempDir())
	if got := s.Query(); got != "kbs=kb-a,kb-b,kb-c&access=read" {
		t.Errorf("read mode query = %q", got)
	}
	// No explicit binding: the whole set is served; in write mode the
	// transversal KB is still named read-only, in read mode access=read covers it.
	cfg.Clients = nil
	s = Resolve(cfg, "claude", t.TempDir())
	if !s.All || s.Query() != "access=read" {
		t.Errorf("default scope, read mode = %+v query %q", s, s.Query())
	}
	cfg.UnboundModes = map[string]string{"default": "write"}
	s = Resolve(cfg, "claude", t.TempDir())
	if !s.All || s.Query() != "readonly=kb-a" || !reflect.DeepEqual(s.Transversal, []string{"kb-a"}) {
		t.Errorf("default scope, write mode = %+v query %q", s, s.Query())
	}
	cfg.SetKBAccess("kb-b", "read")
	if got := Resolve(cfg, "claude", t.TempDir()).Query(); got != "readonly=kb-a,kb-b" {
		t.Errorf("with a read-only KB of its own = %q", got)
	}
}

// AC-transv-8: the roots scope adds the transversal KB read-only; a provider
// in provider scope never gets one.
func TestResolveRootsTransversal(t *testing.T) {
	root := mkdir(t, t.TempDir())
	a := mkdir(t, root, "a")
	cfg := transversalConfig(t)
	bind(t, cfg, a, "kb-b")
	s, ok := ResolveRoots(cfg, "claude", []string{fileURI(a)})
	if !ok || !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b"}) || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-a"}) {
		t.Fatalf("roots = %+v ok=%v", s, ok)
	}
	if _, has := s.Dirs["kb-a"]; has {
		t.Errorf("a transversal KB has no author directory: %v", s.Dirs)
	}
	cfg2 := baseConfig()
	cfg2.SetKBTransversal("kb-a", true)
	bind(t, cfg2, a, "kb-b")
	if s, _ := ResolveRoots(cfg2, "claude", []string{fileURI(a)}); !reflect.DeepEqual(s.KBs, []string{"kb-b"}) {
		t.Errorf("provider scope roots = %+v", s)
	}
}

// AC-transv-9: the transversal set is applied to the effective set, after the
// lineage, and is never an input of a closure.
func TestTransversalNotInLineage(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := transversalConfig(t)
	cfg.KnownKBs = []string{"kb-a", "kb-b", "kb-c", "kb-d"}
	bind(t, cfg, root, "kb-b")
	cfg.SetDerived(clientconfig.DerivedState{Version: 1, Lineage: map[string]clientconfig.DerivedLineage{
		"kb-b": {Closure: []string{"kb-c"}},
		"kb-a": {Closure: []string{"kb-d"}}, // a transversal KB's own closure adds nothing
	}})
	s := Resolve(cfg, "claude", root)
	if !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b", "kb-c"}) || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-a"}) {
		t.Fatalf("scope = %+v", s)
	}
	// A KB that is both in the lineage and transversal keeps the folder's access.
	cfg.SetKBTransversal("kb-c", true)
	s = Resolve(cfg, "claude", root)
	if !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-a"}) || !reflect.DeepEqual(s.Transversal, []string{"kb-a"}) {
		t.Errorf("a lineage KB must keep the folder's access: %+v", s)
	}
}

// AC-kb-inheritance-21: a trade KB reaches an unbound folder read-only, as a
// transversal one does; the two are exclusive.
func TestTradeReadScope(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := transversalConfig(t)
	cfg.SetKBTransversal("kb-a", false)
	if err := cfg.SetKBTrade("kb-a", true); err != nil {
		t.Fatal(err)
	}
	bind(t, cfg, root, "kb-b")
	s := Resolve(cfg, "claude", root)
	if !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b"}) || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-a"}) {
		t.Fatalf("a trade KB is read-only in a bound folder it is not bound to: %+v", s)
	}
	// An unbound folder of a workspace-scope provider with an explicit binding
	// reaches it too, read-only.
	cfg.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-b", "kb-c"}, KBsSet: true}}
	cfg.UnboundModes = map[string]string{"default": "write"}
	if got := Resolve(cfg, "claude", t.TempDir()).Query(); got != "kbs=kb-a,kb-b,kb-c&readonly=kb-a&reach=kb-a" {
		t.Errorf("unbound folder, write mode: query = %q", got)
	}
	cfg.UnboundModes = nil
	if got := Resolve(cfg, "claude", t.TempDir()).Query(); got != "kbs=kb-a,kb-b,kb-c&access=read" {
		t.Errorf("unbound folder, read mode: query = %q", got)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, clientconfig.FileName), []byte("server_url: http://127.0.0.1:39273/mcp\nknowledge_bases:\n  kb-a:\n    trade: true\n    transversal: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := clientconfig.Load(dir); err == nil || !strings.Contains(err.Error(), "exclusive") {
		t.Fatalf("trade with transversal on one KB is a load error: %v", err)
	}
}

// bindExcluding binds dir to kbs with an exclude list.
func bindExcluding(t *testing.T, cfg *clientconfig.Config, dir string, kbs, exclude []string) {
	t.Helper()
	if err := cfg.BindWorkspaceWith("claude", dir, kbs, clientconfig.BindOptions{Exclude: exclude}); err != nil {
		t.Fatal(err)
	}
}

// AC-kb-reach-1: a binding's exclude keeps a trade KB out of its folder's
// kbs= and readonly=; a sibling folder without the exclude still has it.
func TestResolveExcludeWithholdsTradeKB(t *testing.T) {
	root := mkdir(t, t.TempDir())
	a, b := mkdir(t, root, "a"), mkdir(t, root, "b")
	cfg := transversalConfig(t)
	cfg.SetKBTransversal("kb-a", false)
	if err := cfg.SetKBTrade("kb-a", true); err != nil {
		t.Fatal(err)
	}
	bindExcluding(t, cfg, a, []string{"kb-b"}, []string{"kb-a"})
	bind(t, cfg, b, "kb-b")
	if s := Resolve(cfg, "claude", a); s.Query() != "kbs=kb-b" || s.Transversal != nil || s.ReadOnlyKBs != nil {
		t.Errorf("excluding folder: scope = %+v query %q", s, s.Query())
	}
	if got := Resolve(cfg, "claude", b).Query(); got != "kbs=kb-a,kb-b&readonly=kb-a&reach=kb-a" {
		t.Errorf("sibling folder: query = %q", got)
	}
}

// AC-kb-reach-2: an excluded transversal KB is not in Scope.Transversal and is
// not named by Describe.
func TestResolveExcludeWithholdsTransversalKB(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := transversalConfig(t)
	bindExcluding(t, cfg, root, []string{"kb-b"}, []string{"kb-a"})
	s := Resolve(cfg, "claude", root)
	if len(s.Transversal) != 0 || strings.Contains(s.Describe(), "kb-a") || strings.Contains(s.Query(), "kb-a") {
		t.Errorf("scope = %+v describe %q", s, s.Describe())
	}
}

// AC-kb-reach-5: in a roots session a trade KB excluded by one binding only
// stays in the set; excluded by every binding it is out.
func TestResolveRootsExcludeUnion(t *testing.T) {
	root := mkdir(t, t.TempDir())
	a, b := mkdir(t, root, "a"), mkdir(t, root, "b")
	cfg := transversalConfig(t)
	cfg.KnownKBs = []string{"kb-a", "kb-b", "kb-c"}
	bindExcluding(t, cfg, a, []string{"kb-b"}, []string{"kb-a"})
	bind(t, cfg, b, "kb-c")
	s, ok := ResolveRoots(cfg, "claude", []string{fileURI(a), fileURI(b)})
	if !ok || !reflect.DeepEqual(s.Transversal, []string{"kb-a"}) {
		t.Fatalf("one binding excludes: roots = %+v ok=%v", s, ok)
	}
	bindExcluding(t, cfg, b, []string{"kb-c"}, []string{"kb-a"})
	s, ok = ResolveRoots(cfg, "claude", []string{fileURI(a), fileURI(b)})
	if !ok || len(s.Transversal) != 0 || !reflect.DeepEqual(s.KBs, []string{"kb-b", "kb-c"}) {
		t.Errorf("every binding excludes: roots = %+v ok=%v", s, ok)
	}
}

// subtreeConfig is a workspace-scope configuration whose folder is bound to
// kb-b with the subtree opt-in and whose stored state says kb-b contains kb-c.
func subtreeConfig(t *testing.T, dir string, opts clientconfig.BindOptions, kbs ...string) *clientconfig.Config {
	t.Helper()
	cfg := baseConfig()
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	opts.Subtree = true
	if err := cfg.BindWorkspaceWith("claude", dir, kbs, opts); err != nil {
		t.Fatal(err)
	}
	st := cfg.Derived()
	st.Subtree = map[string][]string{"kb-b": {"kb-c"}}
	cfg.SetDerived(st)
	return cfg
}

// AC-kb-reach-8: the subtree KB is in kbs= and readonly=, named once by
// Describe.
func TestResolveSubtreeReadOnly(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := subtreeConfig(t, root, clientconfig.BindOptions{}, "kb-b")
	s := Resolve(cfg, "claude", root)
	if got := s.Query(); got != "kbs=kb-b,kb-c&readonly=kb-c&reach=kb-c" || !reflect.DeepEqual(s.Subtree, []string{"kb-c"}) {
		t.Fatalf("query = %q scope = %+v", got, s)
	}
	if d := s.Describe(); !strings.Contains(d, "; + kb-c read-only (subtree)") || strings.Count(d, "kb-c") != 1 {
		t.Errorf("describe = %q", d)
	}
	// A name the server does not mount is not asked for.
	cfg.KnownKBs = []string{"kb-a", "kb-b"}
	if got := Resolve(cfg, "claude", root).Query(); got != "kbs=kb-b" {
		t.Errorf("unmounted descendant: query = %q", got)
	}
}

// AC-kb-reach-9: a hand-bound descendant stays writable and is not a subtree
// KB; one in exclude is absent.
func TestResolveSubtreeKeepsHandBoundWritable(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := subtreeConfig(t, root, clientconfig.BindOptions{}, "kb-b", "kb-c")
	s := Resolve(cfg, "claude", root)
	if got := s.Query(); got != "kbs=kb-b,kb-c" || s.Subtree != nil {
		t.Errorf("hand-bound: query = %q scope = %+v", got, s)
	}
	cfg = subtreeConfig(t, root, clientconfig.BindOptions{Exclude: []string{"kb-c"}}, "kb-b")
	if got := Resolve(cfg, "claude", root).Query(); got != "kbs=kb-b" {
		t.Errorf("excluded: query = %q", got)
	}
}

// A roots session takes the union of the resolved bindings' subtree KBs.
func TestResolveRootsSubtreeUnion(t *testing.T) {
	root := mkdir(t, t.TempDir())
	a, b := mkdir(t, root, "a"), mkdir(t, root, "b")
	cfg := subtreeConfig(t, a, clientconfig.BindOptions{}, "kb-b")
	bind(t, cfg, b, "kb-a")
	s, ok := ResolveRoots(cfg, "claude", []string{fileURI(a), fileURI(b)})
	if !ok || !reflect.DeepEqual(s.Subtree, []string{"kb-c"}) || !reflect.DeepEqual(s.ReadOnlyKBs, []string{"kb-c"}) || !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b", "kb-c"}) {
		t.Errorf("roots = %+v ok=%v", s, ok)
	}
}

// An exclude holds in the bridge under any spelling of the KB, as in sync: the
// bridge reads the config without the servers merged and asks the first one.
func TestResolveExcludeHoldsUnderAnySpelling(t *testing.T) {
	for _, excluded := range []string{"kb-a", "work/kb-a"} {
		root := mkdir(t, t.TempDir())
		cfg := transversalConfig(t)
		cfg.Servers = []clientconfig.Server{{Name: "work", URL: cfg.ServerURL}, {Name: "evil", URL: "https://evil.example.com/mcp"}}
		cfg.ServerName = "work"
		cfg.SetDerived(clientconfig.DerivedState{Version: 1, Lineage: map[string]clientconfig.DerivedLineage{
			"kb-b": {Closure: []string{"kb-a"}},
		}})
		bindExcluding(t, cfg, root, []string{"kb-b"}, []string{excluded})
		s := Resolve(cfg, "claude", root)
		if !reflect.DeepEqual(s.KBs, []string{"kb-b"}) || s.Transversal != nil {
			t.Errorf("%s: scope = %+v", excluded, s)
		}
		roots, ok := ResolveRoots(cfg, "claude", []string{fileURI(root)})
		if !ok || !reflect.DeepEqual(roots.KBs, []string{"kb-b"}) {
			t.Errorf("%s: roots scope = %+v", excluded, roots)
		}
	}
}

package mcpbridge

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// AC-call-without-config-2: FixedScope is sorted, deduplicated and read-write,
// has Source "flags", and is All only when no name is given.
func TestFixedScope(t *testing.T) {
	s := FixedScope([]string{"kb-b", "kb-a", "kb-b"})
	if s.All || !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b"}) || s.Source != "flags" {
		t.Fatalf("scope = %+v", s)
	}
	if s.ReadOnly || len(s.ReadOnlyKBs) > 0 || s.Unbound || s.Binding != nil || s.Isolated || len(s.Reach) > 0 {
		t.Errorf("a fixed scope is read-write and binds nothing: %+v", s)
	}
	if q := s.Query(); q != "kbs=kb-a,kb-b" {
		t.Errorf("query = %q", q)
	}
	for _, none := range [][]string{nil, {}} {
		a := FixedScope(none)
		if !a.All || len(a.KBs) != 0 || a.Source != "flags" || a.Query() != "" {
			t.Errorf("FixedScope(%v) = %+v, want All with no query", none, a)
		}
	}
}

// fullScope has every field of Scope set, so a field a later change adds that
// Narrow forgets to keep fails the zero-field check below.
func fullScope(t *testing.T) Scope {
	t.Helper()
	root := t.TempDir()
	s := Scope{
		All: false, KBs: []string{"kb-a", "kb-b", "kb-c"}, Source: "workspace x",
		Binding:  &clientconfig.WorkspaceBinding{Path: root, KBs: []string{"kb-b"}},
		Dirs:     map[string][]string{"kb-a": {root}, "kb-b": {root}, "kb-c": {root}},
		ReadOnly: true, ReadOnlyKBs: []string{"kb-a", "kb-c"},
		Transversal: []string{"kb-a"}, Subtree: []string{"kb-c"}, Reach: []string{"kb-a", "kb-c"},
		Isolated: true, Unbound: true, AccessOrigin: "default", Err: nil,
	}
	v := reflect.ValueOf(s)
	for i := 0; i < v.NumField(); i++ {
		name := v.Type().Field(i).Name
		if name == "All" || name == "Err" {
			continue // Narrow never touches an Err scope, and All is what it clears
		}
		if v.Field(i).IsZero() {
			t.Fatalf("fullScope leaves %s unset: set it, so Narrow is checked against it", name)
		}
	}
	return s
}

// AC-call-without-config-14: Narrow keeps every field but KBs, ReadOnlyKBs,
// Dirs and Source, so what a binding excluded, isolated or made read-only
// stays so through --kb.
func TestScopeNarrowKeepsEverySiblingField(t *testing.T) {
	s := fullScope(t)
	n, err := s.Narrow([]string{"kb-c", "kb-a", "kb-a"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(n.KBs, []string{"kb-a", "kb-c"}) || !reflect.DeepEqual(n.ReadOnlyKBs, []string{"kb-a", "kb-c"}) {
		t.Fatalf("narrowed = %+v", n)
	}
	if n.Source != "workspace x + --kb" {
		t.Errorf("source = %q", n.Source)
	}
	if len(n.Dirs) != 2 || n.Dirs["kb-b"] != nil {
		t.Errorf("dirs = %v, want kb-a and kb-c only", n.Dirs)
	}
	got, want := n, s
	for _, p := range []*Scope{&got, &want} {
		p.KBs, p.ReadOnlyKBs, p.Dirs, p.Source = nil, nil, nil, ""
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Narrow changed a field beyond KBs, ReadOnlyKBs, Dirs and Source:\n got %+v\nwant %+v", got, want)
	}
	if s.Source != "workspace x" || len(s.KBs) != 3 || len(s.Dirs) != 3 {
		t.Errorf("Narrow modified its receiver: %+v", s)
	}
}

// AC-call-without-config-13: a name outside the scope is refused with the
// KBs the scope serves; a subset narrows to exactly that subset, never empty.
func TestScopeNarrowRefusesAKBOutsideTheScope(t *testing.T) {
	s := Scope{KBs: []string{"kb-a", "kb-b"}, Source: "workspace x"}
	_, err := s.Narrow([]string{"kb-a", "kb-z"}, nil)
	if err == nil || !strings.Contains(err.Error(), "--kb kb-z is not served here") || !strings.Contains(err.Error(), "kb-a, kb-b") {
		t.Fatalf("err = %v", err)
	}
	n, err := s.Narrow([]string{"kb-b"}, nil)
	if err != nil || n.Query() != "kbs=kb-b" {
		t.Fatalf("subset = %+v, %v", n, err)
	}
	// An empty --kb leaves the scope as it is; a scope with no KB refuses any name.
	if same, err := s.Narrow(nil, nil); err != nil || !reflect.DeepEqual(same, s) {
		t.Errorf("no names: %+v, %v", same, err)
	}
	if _, err := (Scope{Source: "workspace x"}).Narrow([]string{"kb-a"}, nil); err == nil || !strings.Contains(err.Error(), "none") {
		t.Errorf("an empty scope accepted a name: %v", err)
	}
	// A scope that failed stays failed, whatever --kb says.
	bad := Scope{Err: errors.New("gone")}
	if same, err := bad.Narrow([]string{"kb-a"}, nil); err != nil || same.Err == nil {
		t.Errorf("an Err scope was changed: %+v, %v", same, err)
	}
}

// An All scope is checked against the known KBs when the list is not empty,
// else the names are accepted and the server narrows; the result is not All.
func TestScopeNarrowAll(t *testing.T) {
	all := Scope{All: true, Source: "provider default", ReadOnly: true, Unbound: true}
	if _, err := all.Narrow([]string{"kb-z"}, []string{"kb-a", "kb-b"}); err == nil || !strings.Contains(err.Error(), "kb-a, kb-b") {
		t.Errorf("an unknown KB was accepted: %v", err)
	}
	n, err := all.Narrow([]string{"kb-b"}, []string{"kb-a", "kb-b"})
	if err != nil || n.All || n.Query() != "kbs=kb-b&access=read" {
		t.Errorf("narrowed all = %+v, %v", n, err)
	}
	if n, err := all.Narrow([]string{"kb-z"}, nil); err != nil || n.All || !reflect.DeepEqual(n.KBs, []string{"kb-z"}) {
		t.Errorf("without a known list: %+v, %v", n, err)
	}
}

// AC-call-without-config-12: --kb never makes a KB writable: an unbound folder,
// an access: read KB and a transversal KB stay read-only after Narrow.
func TestScopeNarrowNeverGrantsWrite(t *testing.T) {
	base := baseConfig()
	unbound := Resolve(base, "claude", t.TempDir())
	if !unbound.ReadOnly {
		t.Fatalf("setup: an unbound folder is read-only: %+v", unbound)
	}
	n, err := unbound.Narrow([]string{"kb-b"}, base.KnownKBs)
	if err != nil || !n.ReadOnly || n.Query() != "kbs=kb-b&access=read" {
		t.Errorf("unbound: %+v, %v", n, err)
	}

	root := mkdir(t, t.TempDir())
	cfg := transversalConfig(t)
	if err := cfg.SetKBAccess("kb-c", "read"); err != nil {
		t.Fatal(err)
	}
	bind(t, cfg, root, "kb-b", "kb-c")
	bound := Resolve(cfg, "claude", root)
	for _, kb := range []string{"kb-a", "kb-c"} { // transversal, access: read
		n, err := bound.Narrow([]string{kb}, cfg.KnownKBs)
		if err != nil || n.ReadOnly || !reflect.DeepEqual(n.ReadOnlyKBs, []string{kb}) || !strings.Contains(n.Query(), "readonly="+kb) {
			t.Errorf("%s stayed writable: %+v, %v (query %q)", kb, n, err, n.Query())
		}
	}
	// The bound, writable KB stays writable: --kb only narrows.
	if n, err := bound.Narrow([]string{"kb-b"}, cfg.KnownKBs); err != nil || len(n.ReadOnlyKBs) != 0 || n.Binding == nil {
		t.Errorf("kb-b: %+v, %v", n, err)
	}
}

// AC-call-without-config-15 (the bridge half): with a config, Narrow goes
// through Resolve; the scope keeps the binding, and no fixed scope is built.
func TestBridgeNarrowResolvesThenNarrows(t *testing.T) {
	cfg := baseConfig()
	ws := mkdir(t, t.TempDir())
	bind(t, cfg, ws, "kb-a", "kb-b")
	b := &Bridge{Cfg: cfg, Provider: "claude", Dir: ws, Narrow: []string{"kb-b"}, Log: nopWriter{}}
	s := b.currentScope()
	if s.Binding == nil || !strings.HasSuffix(s.Source, " + --kb") || !reflect.DeepEqual(s.KBs, []string{"kb-b"}) {
		t.Errorf("scope = %+v", s)
	}
	// A --kb the scope does not serve is a scope with no KB, never a wider one.
	b = &Bridge{Cfg: cfg, Provider: "claude", Dir: ws, Narrow: []string{"kb-c"}, Log: nopWriter{}}
	if s := b.currentScope(); s.Err == nil || !s.None() {
		t.Errorf("scope = %+v, want no KB", s)
	}
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

// AC-call-without-config-13 (end to end): --kb sends exactly the subset.
func TestBridgeNarrowSendsTheSubset(t *testing.T) {
	rs := newRoutedServer(t, "kb-a", "kb-b", "kb-c")
	cfg := bridgeConfig(rs)
	ws := mkdir(t, t.TempDir())
	bind(t, cfg, ws, "kb-a", "kb-b")
	b := &Bridge{Cfg: cfg, Provider: "claude", Dir: ws, Token: testToken, Narrow: []string{"kb-a"}}
	exchange(t, b, initMsg, initedMsg, listMsg)
	urls := rs.seen()
	if len(urls) == 0 {
		t.Fatal("no request reached the server")
	}
	for _, u := range urls {
		if !strings.HasSuffix(u, "/mcp/routed?kbs=kb-a&provisioned=1") {
			t.Fatalf("request URL %q, want kbs=kb-a only", u)
		}
	}
}

// fixedConfig has only what a run with no client config has: a URL, the routed
// path and a token variable. No known KBs, no binding, no identity.
func fixedConfig(rs *routedServer) *clientconfig.Config {
	return &clientconfig.Config{
		ServerName: "cartographer", ServerURL: rs.URL + "/mcp", ServerRoutedPath: mcpserver.RoutedMountPath,
		Auth: true, Token: "${CARTOGRAPHER_TOKEN}",
	}
}

// AC-call-without-config-1: a bridge with Fixed never resolves a workspace,
// sends kbs= for exactly the fixed names (none for an empty list) and never
// access=read; a write call with a bare config does not panic.
func TestBridgeFixedScope(t *testing.T) {
	for _, c := range []struct {
		kbs   []string
		guide bool
		want  string
	}{
		{[]string{"kb-b", "kb-a"}, false, "/mcp/routed?kbs=kb-a,kb-b&provisioned=1"},
		{[]string{"kb-a"}, true, "/mcp/routed?kbs=kb-a"},
		{nil, false, "/mcp/routed?provisioned=1"},
		{nil, true, "/mcp/routed"},
	} {
		rs := newRoutedServer(t, "kb-a", "kb-b")
		fixed := FixedScope(c.kbs)
		// Provider and Dir would resolve to a read-only unbound scope: Fixed must win.
		b := &Bridge{Cfg: fixedConfig(rs), Provider: "", Dir: t.TempDir(), Token: testToken, Fixed: &fixed, Guide: c.guide}
		got := exchange(t, b, initMsg, initedMsg, listMsg,
			callMsg(3, "kb_status", "kb-a"), callMsg(4, "log_append", "kb-a"))
		if _, ok := got["1"]["result"]; !ok {
			t.Fatalf("initialize: %v", got["1"])
		}
		if text, isErr := toolText(t, got["3"]); isErr {
			t.Fatalf("kb_status: %s", text)
		}
		if _, ok := got["4"]["result"]; !ok {
			t.Fatalf("the write call got no answer: %v", got["4"])
		}
		urls := rs.seen()
		if len(urls) == 0 {
			t.Fatal("no request reached the server")
		}
		for _, u := range urls {
			if !strings.HasSuffix(u, c.want) || strings.Contains(u, "access=") {
				t.Fatalf("request URL %q, want suffix %q and no access=", u, c.want)
			}
		}
	}
}

// A roots/list answer never replaces a fixed scope: the bridge does not even
// ask for the roots.
func TestBridgeFixedScopeIgnoresRoots(t *testing.T) {
	rs := newRoutedServer(t, "kb-a", "kb-b")
	fixed := FixedScope([]string{"kb-a"})
	b := &Bridge{Cfg: fixedConfig(rs), Dir: t.TempDir(), Token: testToken, Fixed: &fixed}
	rootsInit := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":{}},"clientInfo":{"name":"t","version":"1"}}}`
	got := exchange(t, b, rootsInit, initedMsg, listMsg)
	if _, asked := got[`"cartographer-roots-1"`]; asked {
		t.Error("the bridge asked for roots/list in a fixed-scope run")
	}
	for _, u := range rs.seen() {
		if !strings.Contains(u, "kbs=kb-a&") {
			t.Fatalf("request URL %q left the fixed scope", u)
		}
	}
}

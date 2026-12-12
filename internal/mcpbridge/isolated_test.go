package mcpbridge

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// isolatedConfig is a workspace-scope configuration with a transversal kb-a, a
// stored closure kb-b -> kb-c and subtree kb-b -> kb-d, and dir bound to kb-b
// with the given options.
func isolatedConfig(t *testing.T, dir string, opts clientconfig.BindOptions) *clientconfig.Config {
	t.Helper()
	cfg := baseConfig()
	cfg.KnownKBs = []string{"kb-a", "kb-b", "kb-c", "kb-d"}
	cfg.SetKBTransversal("kb-a", true)
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspaceWith("claude", dir, []string{"kb-b"}, opts); err != nil {
		t.Fatal(err)
	}
	st := cfg.Derived()
	st.Lineage = map[string]clientconfig.DerivedLineage{"kb-b": {Closure: []string{"kb-c"}}}
	st.Subtree = map[string][]string{"kb-b": {"kb-d"}}
	cfg.SetDerived(st)
	return cfg
}

// AC-kb-reach-25: an isolated binding's scope has its own KBs only, asks for
// isolation, and gets no lineage, trade, transversal or subtree KB.
func TestResolveIsolatedOwnKBsOnly(t *testing.T) {
	root := mkdir(t, t.TempDir())
	plain := isolatedConfig(t, root, clientconfig.BindOptions{Subtree: true})
	if got := Resolve(plain, "claude", root).KBs; !reflect.DeepEqual(got, []string{"kb-a", "kb-b", "kb-c", "kb-d"}) {
		t.Fatalf("setup: the ordinary binding serves %v", got)
	}
	cfg := isolatedConfig(t, root, clientconfig.BindOptions{Isolated: true})
	s := Resolve(cfg, "claude", root)
	if !s.Isolated || !reflect.DeepEqual(s.KBs, []string{"kb-b"}) || s.Transversal != nil || s.Subtree != nil || s.ReadOnlyKBs != nil {
		t.Fatalf("scope = %+v", s)
	}
	if got := s.Query(); got != "kbs=kb-b&isolated=1" {
		t.Errorf("query = %q", got)
	}
	if d := s.Describe(); !strings.Contains(d, "isolated") || strings.Contains(d, "kb-a") {
		t.Errorf("describe = %q", d)
	}
	// Never for a scope that is not a binding's: an All and an unbound one.
	if q := (Scope{All: true, Isolated: true}).Query(); q != "" {
		t.Errorf("an All scope sent %q", q)
	}
	if q := (Scope{KBs: []string{"kb-b"}, Isolated: true, Unbound: true}).Query(); strings.Contains(q, "isolated") {
		t.Errorf("an unbound scope sent %q", q)
	}
	// A --no-kb isolated... never: an empty set is closed, nothing is sent.
	if (Scope{Isolated: true}).asksIsolation() {
		t.Error("an empty set asks for isolation")
	}
}

// The strictest wins: one isolated binding among the roots makes the session
// isolated, and then no binding contributes more than its own KBs.
func TestResolveRootsIsolatedStrictestWins(t *testing.T) {
	root := mkdir(t, t.TempDir())
	a, b := mkdir(t, root, "a"), mkdir(t, root, "b")
	cfg := isolatedConfig(t, a, clientconfig.BindOptions{Isolated: true})
	if err := cfg.BindWorkspaceWith("claude", b, []string{"kb-c"}, clientconfig.BindOptions{Subtree: true}); err != nil {
		t.Fatal(err)
	}
	s, ok := ResolveRoots(cfg, "claude", []string{fileURI(a), fileURI(b)})
	if !ok || !s.Isolated || !reflect.DeepEqual(s.KBs, []string{"kb-b", "kb-c"}) || s.Transversal != nil || s.Subtree != nil {
		t.Fatalf("roots = %+v ok=%v", s, ok)
	}
	if got := s.Query(); got != "kbs=kb-b,kb-c&isolated=1" {
		t.Errorf("query = %q", got)
	}
}

// isolatedBridge is a bridge over a folder bound isolated to kb-b, against a
// server that sets Cartographer-Isolated only when confirm is true.
func isolatedBridge(t *testing.T, confirm bool) (*Bridge, *string) {
	t.Helper()
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		if confirm {
			w.Header().Set(isolatedHeader, "1")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"concept_write"}]}}`)
	}))
	t.Cleanup(srv.Close)
	cfg := withBinding(&clientconfig.Config{
		ServerName: "cartographer", ServerURL: srv.URL + "/mcp", ServerRoutedPath: mcpserver.RoutedMountPath,
		KnownKBs: []string{"kb-b", "kb-c"},
	})
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	ws := mkdir(t, t.TempDir())
	if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-b"}, clientconfig.BindOptions{Isolated: true}); err != nil {
		t.Fatal(err)
	}
	return &Bridge{Cfg: cfg, Provider: "claude", Dir: ws}, &query
}

// AC-kb-reach-26: a server that does not answer Cartographer-Isolated: 1 serves
// no tool, and the instructions say the server must be upgraded.
func TestBridgeIsolatedWithoutConfirmationServesNoTools(t *testing.T) {
	b, query := isolatedBridge(t, false)
	got := exchange(t, b, listMsg)
	if tools, _ := got["2"]["result"].(map[string]any)["tools"].([]any); len(tools) != 0 {
		t.Fatalf("tools = %v, want none", tools)
	}
	if !strings.Contains(*query, "isolated=1") {
		t.Errorf("the request did not ask for isolation: %q", *query)
	}
	if logs := b.Log.(*bytes.Buffer).String(); !strings.Contains(logs, "cannot isolate a session") {
		t.Errorf("the log does not say the server must be upgraded: %q", logs)
	}
	if ins := noKBInstructions(serverTooOldScope(b.currentScope())); !strings.Contains(ins, "upgrade it") || !strings.Contains(ins, "serves no KB") {
		t.Errorf("instructions = %q", ins)
	}
}

// A server that confirms isolation is served normally.
func TestBridgeIsolatedConfirmedServesTools(t *testing.T) {
	b, _ := isolatedBridge(t, true)
	got := exchange(t, b, listMsg)
	if tools, _ := got["2"]["result"].(map[string]any)["tools"].([]any); len(tools) != 1 {
		t.Fatalf("tools = %v, want the server's", tools)
	}
}

// While isolation is unconfirmed, an error body of the server is not relayed: an
// older server ignoring isolated=1 answers a wrong kbs list with the KBs the
// token mounts.
func TestBridgeIsolatedUnconfirmedRelaysNoErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"unknown kb in kbs: x, which mounts secret-a, secret-b"}}`)
	}))
	t.Cleanup(srv.Close)
	b, _ := isolatedBridge(t, false)
	b.Cfg.ServerURL = srv.URL + "/mcp"
	out := exchange(t, b, listMsg)
	raw := mustJSON(out)
	if strings.Contains(string(raw), "secret-") || !strings.Contains(string(raw), "HTTP 400") {
		t.Fatalf("the error body was relayed or the status lost: %s", raw)
	}
}

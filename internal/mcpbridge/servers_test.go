package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

type kbServer struct {
	mu     sync.Mutex
	tokens []string
	calls  []string // kb argument of each tools/call
	url    string
}

func newKBServer(t *testing.T) *kbServer {
	s := &kbServer{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Arguments struct{ KB string }
			}
		}
		_ = json.Unmarshal(body, &m)
		s.mu.Lock()
		s.tokens = append(s.tokens, r.Header.Get("Authorization"))
		if m.Method == "tools/call" {
			s.calls = append(s.calls, m.Params.Arguments.KB)
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{}})
	}))
	t.Cleanup(ts.Close)
	s.url = ts.URL
	return s
}

func runTwoServers(t *testing.T, calls ...string) (a, b *kbServer, out string) {
	t.Helper()
	a, b = newKBServer(t), newKBServer(t)
	cfg := &clientconfig.Config{ServerURL: a.url, ServerName: "one", ServerRoutedPath: "/mcp", KnownKBs: []string{"alpha", "work"}}
	cfg.Servers = []clientconfig.Server{{Name: "one", URL: a.url}, {Name: "two", URL: b.url}}
	two, err := cfg.ForServer("two")
	if err != nil {
		t.Fatal(err)
	}
	two.KnownKBs, two.ServerRoutedPath = []string{"beta", "work"}, "/mcp"
	cfg.MergeServers([]*clientconfig.Config{two}, nil, nil)
	var in strings.Builder
	for i, kb := range calls {
		line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": "tools/call",
			"params": map[string]any{"name": "search", "arguments": map[string]any{"kb": kb}}})
		in.Write(append(line, '\n'))
	}
	var buf bytes.Buffer
	br := &Bridge{Cfg: cfg, Provider: "claude-code", Dir: t.TempDir(), In: strings.NewReader(in.String()), Out: &buf,
		Tokens: map[string]string{"one": "tok-one", "two": "tok-two"}}
	if err := br.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, b, buf.String()
}

// AC-client-multi-server-22
func TestBridge_RoutesByKBServer(t *testing.T) {
	a, b, out := runTwoServers(t, "beta", "two/work", "work")
	if len(a.calls) != 0 || len(b.calls) != 2 {
		t.Fatalf("calls: one=%v two=%v\n%s", a.calls, b.calls, out)
	}
	if !strings.Contains(out, "one/work or two/work") {
		t.Fatalf("an ambiguous name was not refused: %s", out)
	}
}

// AC-client-multi-server-22
func TestBridge_TokenPerServer(t *testing.T) {
	a, b, out := runTwoServers(t, "alpha", "beta")
	for tok, s := range map[string]*kbServer{"Bearer tok-one": a, "Bearer tok-two": b} {
		if len(s.tokens) != 1 || s.tokens[0] != tok {
			t.Fatalf("want only %q, got %v\n%s", tok, s.tokens, out)
		}
	}
}

// Calls that dispatch from goroutines of their own still go out one at a time
// until the server confirms read-only mode: an old server, which confirms
// nothing, gets one of them.
func TestBridge_UnconfirmedReadOnlyServerGetsOneRequest(t *testing.T) {
	s := newKBServer(t)
	var out bytes.Buffer
	br := &Bridge{Cfg: &clientconfig.Config{ServerURL: s.url, ServerRoutedPath: "/mcp"}, HTTP: http.DefaultClient,
		Fixed: &Scope{All: true, ReadOnly: true}, Out: &out, Log: io.Discard, perServer: true}
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`)
	var callers sync.WaitGroup
	for range 8 {
		callers.Go(func() {
			var wg sync.WaitGroup
			br.dispatch(context.Background(), &wg, raw, message{ID: json.RawMessage("1"), Method: "tools/call"})
			wg.Wait()
			_, _ = br.exchange(context.Background(), br.currentScope(), "tools/list", nil)
		})
	}
	callers.Wait()
	if len(s.tokens) != 1 {
		t.Fatalf("the old server got %d requests\n%s", len(s.tokens), out.String())
	}
}

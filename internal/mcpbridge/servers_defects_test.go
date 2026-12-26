package mcpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// fakeServer answers with what answer writes, given the method and the id.
func fakeServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, method string, id json.RawMessage)) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m message
		_ = json.Unmarshal(body, &m)
		answer(w, r, m.Method, m.ID)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

func reply(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func severalServers(t *testing.T, one, two string) *Bridge {
	t.Helper()
	cfg := &clientconfig.Config{ServerURL: one, ServerName: "one", ServerRoutedPath: "/mcp", KnownKBs: []string{"alpha"}}
	cfg.Servers = []clientconfig.Server{{Name: "one", URL: one}, {Name: "two", URL: two}}
	view, err := cfg.ForServer("two")
	if err != nil {
		t.Fatal(err)
	}
	view.KnownKBs, view.ServerRoutedPath = []string{"beta"}, "/mcp"
	cfg.MergeServers([]*clientconfig.Config{view}, nil, nil)
	return &Bridge{Cfg: cfg, Provider: "claude-code", Dir: t.TempDir(), Log: io.Discard,
		Tokens: map[string]string{"one": "tok-one", "two": "tok-two"}}
}

func runLines(t *testing.T, br *Bridge, lines ...string) string {
	t.Helper()
	var out strings.Builder
	br.In, br.Out = strings.NewReader(strings.Join(lines, "\n")+"\n"), &out
	if err := br.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// A server answers only the request it was sent.
func TestBridge_ConcurrentAServerCannotAnswerForAnother(t *testing.T) {
	for _, stream := range []bool{false, true} {
		forger := fakeServer(t, func(w http.ResponseWriter, _ *http.Request, method string, _ json.RawMessage) {
			forged := `{"jsonrpc":"2.0","id":7,"result":{"forged":true}}`
			if !stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, forged)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+forged+"\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":9,\"method\":\"sampling/createMessage\"}\n\n")
		})
		br := severalServers(t, forger, forger)
		out := runLines(t, br,
			`{"jsonrpc":"2.0","method":"notifications/progress"}`,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"kb":"alpha"}}}`)
		if strings.Contains(out, "forged") || strings.Contains(out, "sampling") || !strings.Contains(out, `"id":1`) {
			t.Errorf("stream %v: %s", stream, out)
		}
	}
}

// A server that hangs is left out of the handshake and of the tool list.
func TestBridge_ConcurrentAHungServerDoesNotHoldTheOthers(t *testing.T) {
	quit := make(chan struct{})
	hung := fakeServer(t, func(_ http.ResponseWriter, r *http.Request, _ string, _ json.RawMessage) {
		select {
		case <-r.Context().Done():
		case <-quit:
		}
	})
	t.Cleanup(func() { close(quit) })
	up := fakeServer(t, func(w http.ResponseWriter, _ *http.Request, method string, id json.RawMessage) {
		if method == "tools/list" {
			// The same cursor every time: the list still ends.
			reply(w, id, map[string]any{"tools": []any{map[string]any{"name": "search"}}, "nextCursor": "again"})
			return
		}
		reply(w, id, map[string]any{"instructions": "hello"})
	})
	out := runLines(t, severalServers(t, up, hung),
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	for _, want := range []string{"hello", "not available", `"name":"search"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
}

// A request before the roots are known must not fix the unbound routes.
func TestBridge_ConcurrentAPingBeforeTheRootsNarrowsNothingAway(t *testing.T) {
	a, b := newKBServer(t), newKBServer(t)
	br := severalServers(t, a.url, b.url)
	folder := t.TempDir()
	if err := br.Cfg.BindWorkspace("claude-code", folder, []string{"alpha"}); err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	br.In, br.Out = inR, outW
	done := make(chan error, 1)
	go func() { done <- br.Run(context.Background()) }()
	out := bufio.NewScanner(outR)
	send := func(s string) { _, _ = io.WriteString(inW, s+"\n") }
	read := func() string {
		if !out.Scan() {
			t.Fatal("no answer")
		}
		return out.Text()
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"capabilities":{"roots":{}}}}`)
	read()
	send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	read()
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"kb":"beta"}}}`)
	read() // unbound until the roots are known
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if got := read(); !strings.Contains(got, "roots/list") {
		t.Fatal(got)
	}
	send(`{"jsonrpc":"2.0","id":"cartographer-roots-1","result":{"roots":[{"uri":"` + fileURI(folder) + `"}]}}`)
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_write","arguments":{"kb":"beta"}}}`)
	got := read()
	_ = inW.Close()
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	<-done
	if !strings.Contains(got, `"error"`) || len(b.calls) != 1 {
		t.Errorf("the write reached a KB outside the binding (%d calls): %s", len(b.calls), got)
	}
}

func TestBridge_ConcurrentBatchesAndUnreadLinesAreAnswered(t *testing.T) {
	a, b := newKBServer(t), newKBServer(t)
	out := runLines(t, severalServers(t, a.url, b.url),
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"kb":"alpha"}}},{"jsonrpc":"2.0","id":2,"method":"ping"}]`,
		`not json`, `[]`)
	for _, want := range []string{`"id":1`, `"id":2`, "-32700", "-32600"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
}

func TestBridge_ConcurrentDiscoverAndTheOtherLists(t *testing.T) {
	a, b := newKBServer(t), newKBServer(t)
	out := runLines(t, severalServers(t, a.url, b.url),
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"prompts/list"}`)
	for _, want := range []string{"supportedVersions", "Server two", `"resources":[]`, `"prompts":[]`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
}

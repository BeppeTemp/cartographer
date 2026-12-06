package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeMCP stands in for the binary: it records the requests and answers an
// initialize whose instructions are 100 bytes (12 more when provisioned is
// absent).
type fakeMCP struct {
	paths   []string
	auth    []string
	methods []string
}

func (f *fakeMCP) handler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     int64          `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	f.paths = append(f.paths, r.URL.RequestURI())
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.methods = append(f.methods, req.Method)
	n := 100
	if r.URL.Query().Get("provisioned") != "1" {
		n += 12
	}
	switch req.Method {
	case "initialize":
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"instructions":%q}}`, req.ID, strings.Repeat("x", n))
	case "tools/call":
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[],"isError":%v}}`, req.ID, req.Params["name"] == "bad")
	default:
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, req.ID)
	}
}

// AC-load-harness-3: against a fake server, the driver issues initialize with
// and without provisioned=1 on /mcp/routed, carries the bearer token, and
// returns the size of result.instructions and of the full response.
func TestClient_InitializeSizesAndEnvelope(t *testing.T) {
	f := &fakeMCP{}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	defer srv.Close()
	c := &Client{Base: srv.URL, Token: "tok"}

	plain, err := c.Initialize(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	prov, err := c.Initialize(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Instructions != 112 || prov.Instructions != 100 {
		t.Errorf("instructions %d and %d bytes, want 112 and 100", plain.Instructions, prov.Instructions)
	}
	if plain.Response <= plain.Instructions || prov.Response <= prov.Instructions {
		t.Errorf("response sizes %d and %d must include the envelope", plain.Response, prov.Response)
	}
	if got := strings.Join(f.paths, " "); got != "/mcp/routed /mcp/routed?provisioned=1" {
		t.Errorf("paths %q", got)
	}
	for _, a := range f.auth {
		if a != "Bearer tok" {
			t.Errorf("Authorization %q", a)
		}
	}
	if f.methods[0] != "initialize" {
		t.Errorf("method %q", f.methods[0])
	}
}

func TestClient_ToolCallsAndErrors(t *testing.T) {
	f := &fakeMCP{}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	defer srv.Close()
	c := &Client{Base: srv.URL, Token: "tok"}
	if _, err := c.KBStatus(context.Background(), "kb-0001"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CallTool(context.Background(), "bad", nil); err == nil {
		t.Error("a tool that answers isError must be an error")
	}
	if r, err := c.ToolsList(context.Background()); err != nil || r.Bytes == 0 {
		t.Errorf("tools/list: %v, %d bytes", err, r.Bytes)
	}
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 401) }))
	defer down.Close()
	if _, err := (&Client{Base: down.URL}).ToolsList(context.Background()); err == nil {
		t.Error("an HTTP 401 must be an error")
	}
}

func TestClient_ReadsAnSSEAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"instructions\":\"abc\"}}\n\n")
	}))
	defer srv.Close()
	sz, err := (&Client{Base: srv.URL}).Initialize(context.Background(), false)
	if err != nil || sz.Instructions != 3 {
		t.Errorf("got %+v, %v", sz, err)
	}
}

// AC-load-harness-5: the latency recorder returns p50, p95, p99 and max.
func TestSummarize_FixedSeries(t *testing.T) {
	var s []time.Duration
	for i := 100; i >= 1; i-- { // unsorted on purpose
		s = append(s, time.Duration(i)*time.Millisecond)
	}
	got := Summarize(s)
	want := Summary{N: 100, P50: 50 * time.Millisecond, P95: 95 * time.Millisecond, P99: 99 * time.Millisecond, Max: 100 * time.Millisecond}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	var r Report
	r.Observe("a", time.Second)
	r.Observe("a", 3*time.Second)
	if g := r.Summary("a"); g.N != 2 || g.Max != 3*time.Second || g.P50 != time.Second {
		t.Errorf("report summary %+v", g)
	}
	if (Summarize(nil) != Summary{}) || len(r.Names()) != 1 {
		t.Error("empty series or names wrong")
	}
}

func TestParsePS(t *testing.T) {
	for _, c := range []struct {
		in  string
		rss int64
		cpu time.Duration
	}{
		{"  12345   0:01.50\n", 12345, 1500 * time.Millisecond},
		{"900 01:02:03", 900, time.Hour + 2*time.Minute + 3*time.Second},
		{"1 2-00:00:10", 1, 48*time.Hour + 10*time.Second},
	} {
		rss, cpu, err := parsePS(c.in)
		if err != nil || rss != c.rss || cpu != c.cpu {
			t.Errorf("%q: %d %v %v", c.in, rss, cpu, err)
		}
	}
	if _, _, err := parsePS("garbage"); err == nil {
		t.Error("garbage accepted")
	}
}

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// descendantsServer answers sync_pull for team-kb. Every call's arguments are
// recorded. A server with refuse set answers a call that carries `descendants`
// like an older one: JSON-RPC -32602 naming the argument.
type descendantsServer struct {
	mu      sync.Mutex
	calls   []map[string]any
	refuse  string // the argument the server refuses ("" = none)
	extra   map[string]any
	httpSrv *httptest.Server
}

func newDescendantsServer(t *testing.T, refuse string, extra map[string]any) *descendantsServer {
	t.Helper()
	d := &descendantsServer{refuse: refuse, extra: extra}
	d.httpSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "kbs": []map[string]any{{"name": "team-kb"}}})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			ID     int `json:"id"`
			Params struct {
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.Unmarshal(raw, &req)
		d.mu.Lock()
		d.calls = append(d.calls, req.Params.Arguments)
		d.mu.Unlock()
		if d.refuse != "" {
			if _, has := req.Params.Arguments["descendants"]; has {
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{
					"code": -32602, "message": "invalid params: unknown argument(s) " + d.refuse + " for tool sync_pull"}})
				return
			}
		}
		body := map[string]any{"revision": "rev", "artifacts": []any{}, "relations": map[string]any{
			"declared": []any{}, "resolved": []any{}, "closure": []any{}, "unresolved": []any{}}}
		for k, v := range d.extra {
			body[k] = v
		}
		text, _ := json.Marshal(body)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": string(text)}}}})
	}))
	t.Cleanup(d.httpSrv.Close)
	return d
}

func (d *descendantsServer) cfg() *clientconfig.Config {
	return &clientconfig.Config{ServerURL: d.httpSrv.URL + "/mcp"}
}

// captureStderr runs f and returns what it wrote to os.Stderr.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	f()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// AC-kb-reach-15: the client records `descendants` per pulled KB, and an answer
// without the field is "unknown", never "none"; an answer that names names it
// does not trust is decoded as sent (validation is on use).
func TestPullRecordsDescendantsAsAnswered(t *testing.T) {
	answered := newDescendantsServer(t, "", map[string]any{"descendants": map[string]any{"names": []string{"client-kb", "../evil\x1b[31m"}, "truncated": true}})
	cs, failed, err := fetchCandidatesAsking(answered.cfg(), []string{"team-kb"}, map[string]bool{"team-kb": true})
	if err != nil || len(failed) > 0 {
		t.Fatalf("fetch: %v %v", err, failed)
	}
	got, ok := cs.Descendants["team-kb"]
	if !ok || len(got.Names) != 2 || got.Names[0] != "client-kb" || !got.Truncated {
		t.Fatalf("descendants = %+v (%v)", got, ok)
	}
	if args := answered.calls[0]; args["descendants"] != true || args["include_cli_skill"] != true {
		t.Fatalf("arguments = %v", args)
	}

	none := newDescendantsServer(t, "", map[string]any{"descendants": map[string]any{"names": []string{}}})
	cs, _, _ = fetchCandidatesAsking(none.cfg(), []string{"team-kb"}, map[string]bool{"team-kb": true})
	if got, ok := cs.Descendants["team-kb"]; !ok || got.Names == nil || len(got.Names) != 0 {
		t.Fatalf("an answered empty list must be recorded as none: %+v (%v)", got, ok)
	}

	older := newDescendantsServer(t, "", nil) // answers without the field
	cs, _, _ = fetchCandidatesAsking(older.cfg(), []string{"team-kb"}, map[string]bool{"team-kb": true})
	if _, ok := cs.Descendants["team-kb"]; ok {
		t.Fatalf("an answer without the field must stay unknown: %+v", cs.Descendants)
	}

	broken := newDescendantsServer(t, "", map[string]any{"descendants_unavailable": true})
	cs, _, _ = fetchCandidatesAsking(broken.cfg(), []string{"team-kb"}, map[string]bool{"team-kb": true})
	if _, ok := cs.Descendants["team-kb"]; ok || !cs.DescendantsUnavailable["team-kb"] {
		t.Fatalf("unavailable: %+v %+v", cs.Descendants, cs.DescendantsUnavailable)
	}

	// Not asked: the call carries exactly today's arguments.
	plain := newDescendantsServer(t, "", nil)
	if _, _, err := fetchCandidatesPartial(plain.cfg(), []string{"team-kb"}); err != nil {
		t.Fatal(err)
	}
	if args := plain.calls[0]; len(args) != 1 || args["include_cli_skill"] != true {
		t.Fatalf("a call that does not ask must send today's arguments only: %v", args)
	}
}

// AC-kb-reach-35: an older server refuses the argument with -32602 naming it;
// the pull is retried without it and succeeds, the subtree is unknown and one
// note is printed. Another argument named, or another error, is not retried.
func TestPullRetriesWithoutDescendantsOnAnOlderServer(t *testing.T) {
	old := newDescendantsServer(t, "descendants", nil)
	var cs candidateSet
	var failed []kbPullFailure
	var err error
	stderr := captureStderr(t, func() {
		cs, failed, err = fetchCandidatesAsking(old.cfg(), []string{"team-kb"}, map[string]bool{"team-kb": true})
	})
	if err != nil || len(failed) > 0 {
		t.Fatalf("the retry must succeed: %v %v", err, failed)
	}
	if _, ok := cs.Relations["team-kb"]; !ok {
		t.Fatal("the relations of the retried pull were not delivered")
	}
	if _, ok := cs.Descendants["team-kb"]; ok || !cs.DescendantsRefused {
		t.Fatalf("the subtree must be unknown and the refusal recorded: %+v refused=%v", cs.Descendants, cs.DescendantsRefused)
	}
	if len(old.calls) != 2 || old.calls[0]["descendants"] != true {
		t.Fatalf("calls = %v", old.calls)
	}
	if _, has := old.calls[1]["descendants"]; has {
		t.Fatalf("the retry still sends descendants: %v", old.calls[1])
	}
	if strings.Count(stderr, "predates") != 1 {
		t.Fatalf("one note expected, stderr = %q", stderr)
	}

	other := newDescendantsServer(t, "something_else", nil)
	other.refuse = "something_else"
	_, failed, _ = fetchCandidatesAsking(other.cfg(), []string{"team-kb"}, map[string]bool{"team-kb": true})
	if len(failed) != 1 || len(other.calls) != 1 {
		t.Fatalf("an error naming another argument is the pull's failure, never retried: failed=%v calls=%d", failed, len(other.calls))
	}
}

func TestRefusesDescendantsNeedsCodeAndName(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&client.RemoteError{RPCCode: -32602, Message: "JSON-RPC error -32602: invalid params: unknown argument(s) descendants for tool sync_pull"}, true},
		{&client.RemoteError{RPCCode: -32602, Message: "JSON-RPC error -32602: unknown argument(s) other"}, false},
		{&client.RemoteError{RPCCode: -32000, Message: "descendants"}, false},
		{io.EOF, false},
	} {
		if got := refusesDescendants(tc.err); got != tc.want {
			t.Errorf("refusesDescendants(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

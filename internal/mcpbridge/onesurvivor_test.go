package mcpbridge

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// With one server left, <server>/<kb> reaches it as <kb>, and a write to a bare
// name the departed server had is not sent.
func TestBridge_ConcurrentOneServerLeft(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	url := fakeServer(t, func(w http.ResponseWriter, r *http.Request, method string, id json.RawMessage) {
		if method == "tools/call" {
			mu.Lock()
			sent = append(sent, r.Header.Get("Mcp-Name"))
			mu.Unlock()
		}
		reply(w, id, map[string]any{"content": []any{}})
	})
	call := func(id, args string) string {
		return `{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{"name":"concept_write","arguments":{` + args + `}}}`
	}
	run := func(known []string, boundAt map[string]string, lines ...string) string {
		cfg := &clientconfig.Config{ServerURL: url, ServerName: "b", ServerRoutedPath: "/mcp", KnownKBs: known,
			BoundAt: boundAt, Departed: []clientconfig.DepartedServer{{Name: "a"}}}
		return runLines(t, &Bridge{Cfg: cfg, Provider: "claude-code", Dir: t.TempDir(), Log: io.Discard, Token: "tok"}, lines...)
	}
	out := run([]string{"notes"}, map[string]string{"notes": "a"}, call("1", `"kb":"notes"`), call("2", `"kb":"b/notes","x":1`), call("3", ""))
	if n := strings.Count(out, "was served by a"); n != 2 {
		t.Errorf("refusals = %d, want the named and the unnamed write:\n%s", n, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 || !slices.Contains(sent, "concept_write") {
		t.Errorf("sent = %v, want the qualified write alone", sent)
	}
	// A sync that held every provider did not save the server's new list.
	mu.Unlock()
	out = run([]string{"other"}, map[string]string{"notes": "a"}, call("4", `"kb":"notes"`))
	mu.Lock()
	if !strings.Contains(out, "was served by a") {
		t.Errorf("sent over a cache that does not list it:\n%s", out)
	}
}

// With one server left, <server>/<kb> of a server that is not listed is refused
// whatever the tool and the argument, and nothing reaches the one that is.
func TestBridge_OneServerLeftRefusesAnUnlistedServersName(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	url := fakeServer(t, func(w http.ResponseWriter, r *http.Request, method string, id json.RawMessage) {
		if method == "tools/call" {
			mu.Lock()
			sent = append(sent, r.Header.Get("Mcp-Name")+" "+r.Header.Get("Mcp-Args"))
			mu.Unlock()
		}
		reply(w, id, map[string]any{"content": []any{}})
	})
	run := func(tool, args string) string {
		cfg := &clientconfig.Config{ServerURL: url, ServerName: "b", ServerRoutedPath: "/mcp", KnownKBs: []string{"notes"},
			Departed: []clientconfig.DepartedServer{{Name: "a", KBs: []string{"notes"}}}}
		return runLines(t, &Bridge{Cfg: cfg, Provider: "claude-code", Dir: t.TempDir(), Log: io.Discard, Token: "tok"},
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":{`+args+`}}}`)
	}
	for _, c := range []struct{ tool, args string }{
		{"concept_write", `"kb":"a/notes","body":"text"`},
		{"search", `"kb":"a/notes","query":"x"`},
		{"concept_write", `"kb":"notes","target_kb":"a/notes"`},
		{"concept_move", `"kb":"b/notes","target_kb":"a/notes"`},
		{"concept_move", `"kb":"notes","from_kb":"a/notes"`},
		{"search", `"kbs":["notes","a/notes"],"query":"x"`},
	} {
		out := run(c.tool, c.args)
		if !strings.Contains(out, `no server named \"a\" in the client file (the one listed is b): nothing was sent`) {
			t.Errorf("%s %s: not refused:\n%s", c.tool, c.args, out)
		}
	}
	mu.Lock()
	if len(sent) != 0 {
		t.Errorf("sent = %v, want nothing", sent)
	}
	mu.Unlock()
	// The listed server's own qualified name still goes, as the bare one.
	if out := run("search", `"kb":"b/notes","query":"x"`); strings.Contains(out, "no server named") {
		t.Errorf("b/notes refused:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 {
		t.Errorf("sent = %v, want the call naming b/notes alone", sent)
	}
}

func TestSameID_NumbersByValue(t *testing.T) {
	for _, c := range [][2]string{{"1.0", "1"}, {"1e2", "100"}, {"9223372036854775809", "9223372036854775808"}} {
		if !sameID(json.RawMessage(c[0]), json.RawMessage(c[1])) {
			t.Errorf("%s and %s differ", c[0], c[1])
		}
	}
	for _, c := range [][2]string{{"1", "2"}, {"1", `"1"`}, {`"a"`, `"b"`}} {
		if sameID(json.RawMessage(c[0]), json.RawMessage(c[1])) {
			t.Errorf("%s and %s are the same", c[0], c[1])
		}
	}
}

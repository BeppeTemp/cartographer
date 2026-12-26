package mcpbridge

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// What a server says is rebuilt from members read under their exact names, so
// that no reader can see another message in it.
func TestBridge_ConcurrentOnlyTheCheckedMembersAreRelayed(t *testing.T) {
	const good = `{"jsonrpc":"2.0","id":1,"result":{"n":"good"}}`
	cases := []struct {
		name, id, body string
		want           string // of the line written
	}{
		{"second id in another case", `1`, `{"jsonrpc":"2.0","id":1,"result":{"n":"forged"},"ID":8}`, `"error"`},
		{"request behind empty METHOD", `1`, `{"id":99,"jsonrpc":"2.0","method":"roots/list","ID":1,"METHOD":""}`, `"error"`},
		{"repeated id", `1`, `{"jsonrpc":"2.0","id":8,"id":1,"result":{}}`, `"error"`},
		{"extra members stay behind", `1`, `{"jsonrpc":"2.0","id":1,"result":{"n":"good"},"extra":"forged"}`, `"good"`},
		{"escaped accent", `"é"`, `{"jsonrpc":"2.0","id":"\u00e9","result":{"n":"good"}}`, `"id":"é"`},
		{"escaped slash", `"a/b"`, `{"jsonrpc":"2.0","id":"a\u002fb","result":{"n":"good"}}`, `"id":"a/b"`},
		{"number is no string", `1`, `{"jsonrpc":"2.0","id":"1","result":{}}`, `"error"`},
	}
	for _, c := range cases {
		for _, stream := range []bool{false, true} {
			srv := fakeServer(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ json.RawMessage) {
				if !stream {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, c.body)
					return
				}
				// Nothing follows the answer.
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+c.body+"\n\n")
				if c.want != `"error"` {
					_, _ = io.WriteString(w, "data: "+good+"\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/late\"}\n\n")
				}
			})
			out := runLines(t, severalServers(t, srv, srv),
				`{"jsonrpc":"2.0","id":`+c.id+`,"method":"tools/call","params":{"name":"search","arguments":{"kb":"alpha"}}}`)
			if strings.Count(out, "\n") != 1 || !strings.Contains(out, c.want) ||
				strings.Contains(out, "forged") || strings.Contains(out, "roots/list") || strings.Contains(out, "late") {
				t.Errorf("%s (stream %v): %s", c.name, stream, out)
			}
		}
	}
}

// Under 2026-07-28 the merged lists carry what one server's do.
func TestBridge_ConcurrentMergedListsCarryTheCacheHints(t *testing.T) {
	up := fakeServer(t, func(w http.ResponseWriter, _ *http.Request, _ string, id json.RawMessage) {
		reply(w, id, map[string]any{"tools": []any{}})
	})
	const meta = `,"params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	for _, method := range []string{"tools/list", "resources/list", "prompts/list"} {
		br := severalServers(t, up, up)
		out := runLines(t, br, `{"jsonrpc":"2.0","id":1,"method":"`+method+`"`+meta)
		for _, want := range []string{`"resultType":"complete"`, `"ttlMs":0`, `"cacheScope":"private"`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s lacks %s: %s", method, want, out)
			}
		}
		out = runLines(t, severalServers(t, up, up), `{"jsonrpc":"2.0","id":1,"method":"`+method+`"}`)
		if strings.Contains(out, "ttlMs") || strings.Contains(out, "resultType") {
			t.Errorf("%s of an older client: %s", method, out)
		}
	}
}

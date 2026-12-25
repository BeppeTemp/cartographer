package mcpbridge

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

const loginPage = "<html><body>please sign in, page-secret</body></html>"

type stubReply struct {
	status      int
	contentType string
	body        string
}

var htmlReply = stubReply{200, "text/html; charset=utf-8", loginPage}

func stubBridge(t *testing.T, h http.HandlerFunc) *Bridge {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := withBinding(&clientconfig.Config{
		ServerName: "cartographer", ServerURL: srv.URL + "/mcp", ServerRoutedPath: mcpserver.RoutedMountPath,
		KnownKBs: []string{"kb-a"},
	})
	return &Bridge{Cfg: cfg, Provider: "claude", Dir: t.TempDir()}
}

func send(w http.ResponseWriter, r stubReply) {
	if r.contentType != "" {
		w.Header().Set("Content-Type", r.contentType)
	}
	w.WriteHeader(r.status)
	_, _ = io.WriteString(w, r.body)
}

func runRaw(t *testing.T, b *Bridge, script ...string) (string, string) {
	t.Helper()
	var out, logs bytes.Buffer
	b.In = strings.NewReader(strings.Join(script, "\n") + "\n")
	b.Out, b.Log = &out, &logs
	if err := b.Run(context.Background()); err != nil {
		t.Fatalf("run: %v\nlogs: %s", err, logs.String())
	}
	return out.String(), logs.String()
}

// AC-bridges-always-answer-1
func TestBridgeAnswersARequestWhoseReplyIsNotJSONRPC(t *testing.T) {
	cases := map[string]struct {
		reply stubReply
		want  []string
	}{
		"html":              {htmlReply, []string{"HTTP 200", "text/html"}},
		"empty":             {stubReply{200, "application/json", ""}, []string{"HTTP 200", "empty body"}},
		"accepted":          {stubReply{202, "", ""}, []string{"HTTP 202", "empty body"}},
		"no content":        {stubReply{204, "", ""}, []string{"HTTP 204", "empty body"}},
		"no result":         {stubReply{200, "application/json", `{"message":"page-secret"}`}, []string{"HTTP 200", "application/json"}},
		"gateway error":     {stubReply{200, "application/json", `{"error":"page-secret"}`}, []string{"HTTP 200", "application/json"}},
		"truncated":         {stubReply{200, "application/json", `{"jsonrpc":"2.0","id":7,"result":{"page-secret`}, []string{"HTTP 200", "application/json"}},
		"error status JSON": {stubReply{502, "application/json", `{"message":"down"}`}, []string{"HTTP 502"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(accessHeader, accessRead)
				send(w, c.reply)
			})
			out, _ := runRaw(t, b, callMsg(7, "kb_status", "kb-a"))
			if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"id":7`) || !strings.Contains(out, `"code":-32000`) {
				t.Fatalf("out = %q", out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("out %q lacks %q", out, w)
				}
			}
			if strings.Contains(out, "page-secret") {
				t.Errorf("the body was relayed: %q", out)
			}
		})
	}
}

// AC-bridges-always-answer-3
func TestBridgeLoginPageDoesNotReadAsAnOldServer(t *testing.T) {
	gateway := stubReply{200, "application/json", `{"error":"login required"}`}
	for name, c := range map[string]struct {
		first string
		page  stubReply
	}{
		"request":                     {listMsg, htmlReply},
		"notification":                {initedMsg, htmlReply},
		"request, gateway error":      {listMsg, gateway},
		"notification, gateway error": {initedMsg, gateway},
	} {
		for _, mode := range []string{"read-only", "isolated"} {
			t.Run(mode+" "+name, func(t *testing.T) {
				var hits atomic.Int32
				h := func(w http.ResponseWriter, _ *http.Request) {
					if hits.Add(1) == 1 {
						send(w, c.page)
						return
					}
					w.Header().Set(accessHeader, accessRead)
					w.Header().Set(isolatedHeader, "1")
					send(w, stubReply{200, "application/json", `{"jsonrpc":"2.0","id":3,"result":{"tools":[{"name":"kb_status"}]}}`})
				}
				b := stubBridge(t, h)
				if mode == "isolated" {
					cfg := isolatedConfig(t, b.Dir, clientconfig.BindOptions{Isolated: true})
					cfg.ServerURL, cfg.ServerRoutedPath, cfg.Auth = b.Cfg.ServerURL, mcpserver.RoutedMountPath, false
					b.Cfg = cfg
				}
				out, logs := runRaw(t, b, c.first, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
				if !strings.Contains(out, "kb_status") || strings.Contains(out+logs, "upgraded") || strings.Contains(out, "login required") {
					t.Fatalf("out = %q\nlogs = %q", out, logs)
				}
				if c.first == listMsg && !strings.Contains(out, `"id":2`) {
					t.Fatalf("the first request got no error: %q", out)
				}
			})
		}
	}
}

// AC-bridges-always-answer-4
func TestBridgeNotificationGetsNoAnswerFromAnHTMLReply(t *testing.T) {
	for name, c := range map[string]struct {
		reply stubReply
		want  string
	}{
		"html":                 {htmlReply, "HTTP 200"},
		"gateway error":        {stubReply{200, "application/json", `{"error":"login required"}`}, "HTTP 200"},
		"error status JSON":    {stubReply{502, "application/json", `{"message":"down"}`}, "HTTP 502"},
		"error status no body": {stubReply{502, "", ""}, "HTTP 502"},
	} {
		t.Run(name, func(t *testing.T) {
			b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(accessHeader, accessRead)
				send(w, c.reply)
			})
			// The second message is a reply of the client: it has an id, and
			// is owed no answer either.
			out, logs := runRaw(t, b, initedMsg, `{"jsonrpc":"2.0","id":9,"result":{}}`)
			if out != "" || !strings.Contains(logs, c.want) || strings.Contains(logs, "page-secret") {
				t.Fatalf("out = %q, logs = %q", out, logs)
			}
		})
	}
}

const nullIDError = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"batch refused"}}`

// A request gets one line, whatever the body is: never the body and an error
// beside it. A response without an id gives way to one under the request's id.
// AC-bridges-always-answer-1
func TestBridgeRequestGetsExactlyOneMessage(t *testing.T) {
	for name, c := range map[string]struct {
		reply stubReply
		want  string
	}{
		"notification as body":  {stubReply{200, "application/json", `{"jsonrpc":"2.0","method":"notifications/x"}`}, "not a JSON-RPC response"},
		"batch as body":         {stubReply{200, "application/json", `[{"jsonrpc":"2.0","id":7,"result":{}}]`}, "not a JSON-RPC response"},
		"null id":               {stubReply{200, "application/json", nullIDError}, "batch refused"},
		"null id, error status": {stubReply{400, "application/json", nullIDError}, "batch refused"},
		"null id, stream":       {stubReply{200, "text/event-stream", "data: " + nullIDError + "\n\n"}, "batch refused"},
		"batch, stream":         {stubReply{200, "text/event-stream", "data: [{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}]\n\n"}, "a batch to a single request"},
		"junk event":            {stubReply{200, "text/event-stream", "data: {\"error\":\"page-secret\"}\n\n"}, "without a response"},
	} {
		t.Run(name, func(t *testing.T) {
			b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(accessHeader, accessRead)
				send(w, c.reply)
			})
			out, _ := runRaw(t, b, callMsg(7, "kb_status", "kb-a"))
			if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"id":7`) || !strings.Contains(out, c.want) {
				t.Fatalf("out = %q", out)
			}
			// The server's message, not the hint of a proxy's page.
			if c.want == "batch refused" && strings.Contains(out, "login page") {
				t.Errorf("out = %q", out)
			}
			if strings.Contains(out, "page-secret") || strings.Contains(out, `"id":null`) {
				t.Errorf("out = %q", out)
			}
		})
	}
}

func TestBridgeStreamRelaysABatchOfCalls(t *testing.T) {
	const batch = `[{"jsonrpc":"2.0","method":"notifications/x"},{"jsonrpc":"2.0","id":"s1","method":"ping"}]`
	const answer = `{"jsonrpc":"2.0","id":7,"result":{}}`
	b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(accessHeader, accessRead)
		send(w, stubReply{200, "text/event-stream", "data: " + batch + "\n\ndata: " + answer + "\n\n"})
	})
	out, _ := runRaw(t, b, callMsg(7, "kb_status", "kb-a"))
	if out != batch+"\n"+answer+"\n" {
		t.Fatalf("out = %q", out)
	}
}

func TestBridgeBatchGetsTheNullIDErrorAsItIs(t *testing.T) {
	b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(accessHeader, accessRead)
		send(w, stubReply{200, "application/json", nullIDError})
	})
	out, _ := runRaw(t, b, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)
	if out != nullIDError+"\n" {
		t.Fatalf("out = %q", out)
	}
}

// What is not JSON-RPC is only logged, and is no verdict on the server.
// AC-bridges-always-answer-3
// AC-bridges-always-answer-4
func TestBridgeNotificationRelaysOnlyJSONRPC(t *testing.T) {
	for _, body := range []string{`1`, `null`, `[]`, `"x"`, `{"method":"x"}`} {
		for _, contentType := range []string{"application/json", "text/event-stream"} {
			t.Run(contentType+" "+body, func(t *testing.T) {
				reply := stubReply{200, contentType, body}
				stream := contentType == "text/event-stream"
				if stream {
					reply.body = "data: " + body + "\n\n"
				}
				b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
					if stream { // a stream's headers carry the verdict
						w.Header().Set(accessHeader, accessRead)
					}
					send(w, reply)
				})
				out, logs := runRaw(t, b, initedMsg)
				if out != "" || !strings.Contains(logs, "not") || b.isServerTooOld() {
					t.Fatalf("out = %q, logs = %q, too old = %v", out, logs, b.isServerTooOld())
				}
			})
		}
	}
}

// AC-bridges-always-answer-1
func TestBridgeAnswerCutInTransit(t *testing.T) {
	b := stubBridge(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(accessHeader, accessRead)
		w.Header().Set("Content-Length", "200")
		send(w, stubReply{200, "application/json", `{"jsonrpc":"2.0","id":7,"result":{}}`})
	})
	out, logs := runRaw(t, b, callMsg(7, "kb_status", "kb-a"), `{"jsonrpc":"2.0","id":9,"result":{}}`)
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"id":7`) ||
		!strings.Contains(out, "HTTP 200 with a body that broke off (application/json)") {
		t.Fatalf("out = %q", out)
	}
	if !strings.Contains(logs, "broke off") {
		t.Errorf("logs = %q", logs)
	}
}

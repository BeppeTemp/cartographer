package mcpexec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func bridgeLaunch(t *testing.T, url string) *Launch {
	t.Helper()
	desc := fmt.Sprintf(`{"type":"http","url":%q,"headers":{"Authorization":"Bearer ${secret:services/svc#TOKEN}","X-Plain":"${HOST_VAR}"}}`, url)
	l, err := Resolve(context.Background(), newDeps(desc), "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

type seen struct {
	method, session, proto, auth, plain, accept, body string
}

type rec struct {
	mu   sync.Mutex
	reqs []seen
}

func (r *rec) add(q *http.Request) seen {
	b, _ := io.ReadAll(q.Body)
	s := seen{q.Method, q.Header.Get("Mcp-Session-Id"), q.Header.Get("MCP-Protocol-Version"),
		q.Header.Get("Authorization"), q.Header.Get("X-Plain"), q.Header.Get("Accept"), string(b)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, s)
	return s
}

func runBridge(t *testing.T, l *Launch, in string) (string, string, error) {
	t.Helper()
	var out, errw bytes.Buffer
	err := l.Bridge(context.Background(), strings.NewReader(in), &out, &errw)
	return out.String(), errw.String(), err
}

func TestBridgeSessionHeadersSSEAndDelete(t *testing.T) {
	r := &rec{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		s := r.add(q)
		switch {
		case q.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(s.body, `"initialize"`):
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
		case strings.Contains(s.body, "notifications/"):
			w.WriteHeader(http.StatusAccepted)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\ndata: \"result\":{}}\n\n")
		}
	}))
	defer srv.Close()
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	out, errw, err := runBridge(t, bridgeLaunch(t, srv.URL), in)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "2025-06-18") || !strings.Contains(lines[1], "progress") || !strings.Contains(lines[2], `"id":2`) {
		t.Fatalf("output %q", out)
	}
	if len(r.reqs) != 4 {
		t.Fatalf("%d requests: %+v", len(r.reqs), r.reqs)
	}
	for i, q := range r.reqs {
		if q.auth != "Bearer "+planted || q.plain != "hv" {
			t.Fatalf("request %d headers: %+v", i, q)
		}
		if i > 0 && q.session != "sess-1" {
			t.Fatalf("request %d lost the session id", i)
		}
		if i > 0 && q.proto != "2025-06-18" {
			t.Fatalf("request %d lost the protocol version", i)
		}
		if i < 3 && q.method != http.MethodDelete && !strings.Contains(q.accept, "text/event-stream") {
			t.Fatalf("request %d Accept %q", i, q.accept)
		}
	}
	if r.reqs[3].method != http.MethodDelete {
		t.Fatalf("last request %s, want DELETE on EOF", r.reqs[3].method)
	}
	if strings.Contains(out+errw, planted) {
		t.Fatal("the secret reached out or stderr")
	}
}

func TestBridgeFailuresAreJSONRPCErrorsWithoutTheSecret(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"401": func(w http.ResponseWriter, q *http.Request) {
			w.WriteHeader(401)
			io.WriteString(w, "bad token "+planted)
		},
		"500": func(w http.ResponseWriter, q *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, "boom "+planted)
		},
		"redirect": func(w http.ResponseWriter, q *http.Request) {
			http.Redirect(w, q, "http://127.0.0.1:1/"+planted, 302)
		},
		"empty": func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(200) },
		// AC-bridges-always-answer-2
		"accepted": func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(202) },
		"html": func(w http.ResponseWriter, q *http.Request) {
			w.Header().Set("Content-Type", "text/"+planted+"; charset=utf-8")
			io.WriteString(w, "<html>"+planted+"</html>")
		},
		"truncated": func(w http.ResponseWriter, q *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, `{"jsonrpc":"2.0","id":7,`)
		},
		"json without a response": func(w http.ResponseWriter, q *http.Request) {
			io.WriteString(w, `{"message":"login required"}`)
		},
		"over the limit": func(w http.ResponseWriter, q *http.Request) {
			io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":"`+strings.Repeat("a", maxLine)+`"}`)
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			out, errw, err := runBridge(t, bridgeLaunch(t, srv.URL), `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n")
			if err != nil || strings.Count(out, `"id":7`) != 1 || !strings.Contains(out, `"code":-32000`) {
				t.Fatalf("err %v, out %.300q", err, out)
			}
			if name == "over the limit" && (len(out) > 1000 || !strings.Contains(out, "more than 16 MiB")) {
				t.Fatalf("out %.300q", out)
			}
			if strings.Contains(out+errw, planted) || strings.Contains(out+errw, "Bearer") {
				t.Fatalf("a secret leaked: %q %q", out, errw)
			}
			if name == "401" && !strings.Contains(out, "Authorization") {
				t.Fatalf("401 does not name the header: %q", out)
			}
		})
	}
}

// AC-bridges-always-answer-2
func TestBridgeStreamWithOnlyANotificationIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
	}))
	defer srv.Close()
	out, _, err := runBridge(t, bridgeLaunch(t, srv.URL), `{"jsonrpc":"2.0","id":7,"method":"tools/call"}`+"\n")
	if err != nil || !strings.Contains(out, "notifications/progress") || !strings.Contains(out, "sent no response") {
		t.Fatalf("err %v, out %q", err, out)
	}
}

// AC-bridges-always-answer-4
func TestBridgeCutReplyToANotificationIsOnlyLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Length", "200")
		io.WriteString(w, `{"jsonrpc":"2.0","method":"notifications/y"}`)
	}))
	defer srv.Close()
	out, errw, err := runBridge(t, bridgeLaunch(t, srv.URL), `{"jsonrpc":"2.0","method":"notifications/x"}`+"\n")
	if err != nil || out != "" || !strings.Contains(errw, "broke off") {
		t.Fatalf("err %v, out %q, errw %q", err, out, errw)
	}
}

// AC-bridges-always-answer-4
func TestBridgeNotificationWithAnHTMLReplyIsOnlyLogged(t *testing.T) {
	for name, body := range map[string]string{
		"html":          "<html></html>",
		"gateway error": `{"error":"login required"}`,
		"empty":         "",
		"scalar":        `1`,
		"null":          `null`,
		"empty batch":   `[]`,
		"method only":   `{"method":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				io.WriteString(w, body)
			}))
			defer srv.Close()
			out, errw, err := runBridge(t, bridgeLaunch(t, srv.URL), `{"jsonrpc":"2.0","method":"notifications/x"}`+"\n")
			if err != nil || out != "" || !strings.Contains(errw, "HTTP 200") {
				t.Fatalf("err %v, out %q, errw %q", err, out, errw)
			}
		})
	}
}

// AC-bridges-always-answer-2
func TestBridgeRequestGetsExactlyOneMessage(t *testing.T) {
	const nullID = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"refused `
	for name, c := range map[string]struct {
		contentType, body, want string
		length                  string // a Content-Length past the body cuts it
	}{
		"notification as body": {"application/json", `{"jsonrpc":"2.0","method":"notifications/x"}`, "not a JSON-RPC response", ""},
		"null id":              {"application/json", nullID + planted + `"}}`, "without an id: refused", ""},
		"null id, stream":      {"text/event-stream", "data: " + nullID + planted + `"}}` + "\n\n", "without an id: refused", ""},
		"batch, stream":        {"text/event-stream", "data: [{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}]\n\n", "a batch to a single request", ""},
		"junk event":           {"text/event-stream", "data: {\"error\":\"login\"}\n\n", "sent no response", ""},
		"cut":                  {"application/json", `{"jsonrpc":"2.0","id":7,"result":{}}`, "HTTP 200 with a body that broke off (application/json)", "200"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				w.Header().Set("Content-Type", c.contentType)
				if c.length != "" {
					w.Header().Set("Content-Length", c.length)
				}
				io.WriteString(w, c.body)
			}))
			defer srv.Close()
			out, errw, err := runBridge(t, bridgeLaunch(t, srv.URL), `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n")
			if err != nil || strings.Count(out, "\n") != 1 || !strings.Contains(out, `"id":7`) || !strings.Contains(out, c.want) {
				t.Fatalf("err %v, out %q", err, out)
			}
			if strings.Contains(out+errw, planted) || strings.Contains(out, "login page") {
				t.Fatalf("out %q, errw %q", out, errw)
			}
		})
	}
}

func TestBridgeStreamRelaysABatchOfCalls(t *testing.T) {
	const batch = `[{"jsonrpc":"2.0","method":"notifications/x"},{"jsonrpc":"2.0","id":"s1","method":"ping"}]`
	const answer = `{"jsonrpc":"2.0","id":7,"result":{}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+batch+"\n\ndata: "+answer+"\n\n")
	}))
	defer srv.Close()
	out, _, err := runBridge(t, bridgeLaunch(t, srv.URL), `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n")
	if err != nil || out != batch+"\n"+answer+"\n" {
		t.Fatalf("err %v, out %q", err, out)
	}
}

// AC-bridges-always-answer-4
func TestBridgeBatchGetsTheNullIDErrorAsItIs(t *testing.T) {
	const body = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"batch refused"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		io.WriteString(w, body)
	}))
	defer srv.Close()
	out, _, err := runBridge(t, bridgeLaunch(t, srv.URL), `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`+"\n")
	if err != nil || out != body+"\n" {
		t.Fatalf("err %v, out %q", err, out)
	}
}

func TestBridgeTransportErrorHasNoSecretAndNotificationsStaySilent(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // connection refused
	l := bridgeLaunch(t, url)
	l.secrets = append(l.secrets, "127.0.0.1") // a value inside the transport error must be scrubbed too
	out, errw, err := runBridge(t, l, `{"jsonrpc":"2.0","id":3,"method":"ping"}`+"\n"+`{"jsonrpc":"2.0","method":"notifications/x"}`+"\n")
	if err != nil || strings.Count(out, "\n") != 1 || !strings.Contains(out, `"id":3`) {
		t.Fatalf("err %v, out %q", err, out)
	}
	if strings.Contains(out+errw, "127.0.0.1") || strings.Contains(out+errw, planted) {
		t.Fatalf("leak: %q %q", out, errw)
	}
}

func TestBridgeRefusesPlainHTTPToARemoteHostAndStdio(t *testing.T) {
	l := bridgeLaunch(t, "https://example.com/mcp")
	l.URL = "http://example.com/mcp"
	if _, _, err := runBridge(t, l, ""); err == nil || strings.Contains(err.Error(), planted) {
		t.Fatalf("err %v", err)
	}
	l.Spec.Type = "stdio"
	if _, _, err := runBridge(t, l, ""); err == nil {
		t.Fatal("a stdio descriptor was bridged")
	}
}

// A request waiting on its answer does not hold back a notification or a
// client reply: they reach the server while the first is still open.
func TestBridgeForwardsWhileARequestIsInFlight(t *testing.T) {
	release := make(chan struct{})
	gotCancel := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		switch {
		case q.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(string(b), "notifications/cancelled"):
			close(gotCancel)
			w.WriteHeader(http.StatusAccepted)
		default:
			<-release // the long tool call
			io.WriteString(w, `{"jsonrpc":"2.0","id":5,"result":{}}`)
		}
	}))
	defer srv.Close()
	pr, pw := io.Pipe()
	var out, errw bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- bridgeLaunch(t, srv.URL).Bridge(context.Background(), pr, &out, &errw) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":5,"method":"tools/call"}`+"\n")
	io.WriteString(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5}}`+"\n")
	select {
	case <-gotCancel:
	case <-time.After(5 * time.Second):
		t.Fatal("the notification waited for the in-flight request")
	}
	close(release)
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBridgeOverLongLineIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	long := strings.Repeat("a", maxLine+10) + "\n"
	_, _, err := runBridge(t, bridgeLaunch(t, srv.URL), long)
	if err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("err = %v", err)
	}
}

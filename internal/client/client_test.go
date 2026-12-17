package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
)

// fakeMCPServer mimics the minimal JSON-RPC surface used by MCPClient.Call:
// tools/call → {"result": {"content": [{"type":"text","text":"<json>"}]}}.
func fakeMCPServer(t *testing.T, wantToken string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"test"}`))
			return
		}
		if wantToken != "" {
			if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
				t.Errorf("Authorization header = %q, want Bearer %s", got, wantToken)
			}
		}

		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.Method != "tools/call" {
			t.Fatalf("method = %q, want tools/call", req.Method)
		}

		kb := r.URL.Query().Get("kb")

		var payload string
		switch req.Params.Name {
		case "ok_tool":
			payload = `{"answer":42,"kb":"` + kb + `"}`
		case "err_tool":
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "boom"}},
					"isError": true,
				},
			}
			json.NewEncoder(w).Encode(resp)
			return
		case "multi_tool":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"content": []map[string]any{{"type": "text", "text": "first"}, {"type": "text", "text": "second"}}}})
			return
		default:
			http.Error(w, "unknown tool", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": payload}},
			},
		}
		json.NewEncoder(w).Encode(resp)
	}))
}

func TestCall_PreservesMultipleTextBlocks(t *testing.T) {
	srv := fakeMCPServer(t, "")
	defer srv.Close()
	raw, err := client.New(srv.URL, "").Call("multi_tool", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(raw, &got); err != nil || len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("blocks = %s, %v", raw, err)
	}
}

func TestCall_Success(t *testing.T) {
	srv := fakeMCPServer(t, "")
	defer srv.Close()

	c := client.New(srv.URL, "")
	raw, err := c.Call("ok_tool", map[string]any{})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var result struct {
		Answer int `json:"answer"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result.Answer != 42 {
		t.Errorf("Answer = %d, want 42", result.Answer)
	}
}

func TestCall_BearerToken(t *testing.T) {
	srv := fakeMCPServer(t, "secret-token")
	defer srv.Close()

	c := client.New(srv.URL, "secret-token")
	if _, err := c.Call("ok_tool", map[string]any{}); err != nil {
		t.Fatalf("Call: %v", err)
	}
}

func TestCall_ToolError(t *testing.T) {
	srv := fakeMCPServer(t, "")
	defer srv.Close()

	c := client.New(srv.URL, "")
	if _, err := c.Call("err_tool", map[string]any{}); err == nil {
		t.Fatal("expected error from err_tool, got nil")
	}
}

// TestCall_ToolError_ClassifiesAsRemoteFailed is the exact D120 regression
// scenario: the server is reachable (it returns a valid JSON-RPC response)
// but the requested tool doesn't exist there (e.g. a stale/unqualified tool
// name) — this must classify as RemoteFailed/mcp_failed, never as
// RemoteUnavailable (which would render as "server unreachable").
func TestCall_ToolError_ClassifiesAsRemoteFailed(t *testing.T) {
	srv := fakeMCPServer(t, "")
	defer srv.Close()

	c := client.New(srv.URL, "")
	_, err := c.Call("err_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteFailed {
		t.Errorf("State = %q, want %q", re.State, client.RemoteFailed)
	}
	if re.Code != client.CodeMCPFailed {
		t.Errorf("Code = %q, want %q", re.Code, client.CodeMCPFailed)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Errorf("error = %v, want it to preserve the tool's error text", err)
	}
}

func TestCall_WithKB(t *testing.T) {
	srv := fakeMCPServer(t, "")
	defer srv.Close()

	c := client.New(srv.URL, "").WithKB("homelab")
	raw, err := c.Call("ok_tool", map[string]any{})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var result struct {
		KB string `json:"kb"`
	}
	json.Unmarshal(raw, &result)
	if result.KB != "homelab" {
		t.Errorf("kb query param = %q, want homelab", result.KB)
	}
}

func TestCall_Unreachable(t *testing.T) {
	c := client.New("http://127.0.0.1:1", "")
	if _, err := c.Call("ok_tool", map[string]any{}); err == nil {
		t.Fatal("expected error for unreachable server, got nil")
	}
}

// TestCall_Unreachable_ClassifiesAsRemoteUnavailable is the dial-time
// counterpart of TestCall_ToolError_ClassifiesAsRemoteFailed: a connection
// that never reaches an HTTP server classifies as RemoteUnavailable, code
// unreachable (not dns_failed: 127.0.0.1 resolves fine, the connection is
// refused).
func TestCall_Unreachable_ClassifiesAsRemoteUnavailable(t *testing.T) {
	c := client.New("http://127.0.0.1:1", "")
	_, err := c.Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteUnavailable {
		t.Errorf("State = %q, want %q", re.State, client.RemoteUnavailable)
	}
	if re.Code != client.CodeUnreachable {
		t.Errorf("Code = %q, want %q", re.Code, client.CodeUnreachable)
	}
}

// TestCall_Unauthorized_ClassifiesAsRemoteUnavailable confirms 401 responses
// keep classifying as RemoteUnavailable/unauthorized, and that
// errors.Is(err, client.ErrUnauthorized) still works through the
// RemoteError wrapper (pre-D120 callers rely on this).
func TestCall_Unauthorized_ClassifiesAsRemoteUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "wrong-token").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteUnavailable || re.Code != client.CodeUnauthorized {
		t.Errorf("State/Code = %q/%q, want %q/%q", re.State, re.Code, client.RemoteUnavailable, client.CodeUnauthorized)
	}
	if !errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("expected errors.Is(err, client.ErrUnauthorized) through the RemoteError wrapper, got %v", err)
	}
}

// TestCall_MalformedJSONRPCResponse_ClassifiesAsRemoteFailed: a reachable
// server (HTTP 200) that returns a body that isn't valid JSON-RPC classifies
// as RemoteFailed/mcp_failed, alongside the tool-level isError:true case.
func TestCall_MalformedJSONRPCResponse_ClassifiesAsRemoteFailed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteFailed || re.Code != client.CodeMCPFailed {
		t.Errorf("State/Code = %q/%q, want %q/%q", re.State, re.Code, client.RemoteFailed, client.CodeMCPFailed)
	}
}

// TestCall_HTTPStatusFailure_ClassifiesAsRemoteUnavailable: a non-401 HTTP
// failure status (e.g. 500) classifies as RemoteUnavailable/http_failed.
func TestCall_HTTPStatusFailure_ClassifiesAsRemoteUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteUnavailable || re.Code != client.CodeHTTPFailed {
		t.Errorf("State/Code = %q/%q, want %q/%q", re.State, re.Code, client.RemoteUnavailable, client.CodeHTTPFailed)
	}
}

// A plain-text error body (http.Error ends it with a newline) is shown without
// that newline: Escape would print it as a literal `\n`. Both the tool-call and
// the health paths, whatever the server.
func TestHTTPErrorBodyTrailingNewlineIsNotShownEscaped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "conflicting kb selection", http.StatusBadRequest)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) || re.Cause == nil || re.Cause.Error() != "conflicting kb selection" {
		t.Errorf("Call: err = %v, cause %v, want the body without a newline", err, re)
	}
	_, err = client.New(srv.URL, "").Health(time.Second)
	if !errors.As(err, &re) || re.Cause == nil || re.Cause.Error() != "conflicting kb selection" {
		t.Errorf("Health: err = %v, want the body without a newline", err)
	}
}

// D128: 400 and 404 are how the 2026-07-28 transport reports a header
// mismatch, an unsupported protocol version or an unknown method. When the
// body carries the JSON-RPC error, the operator gets the code and message
// rather than a bare status.
func TestCall_JSONRPCErrorBodyOnBadRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": 1,
			"error": map[string]any{"code": -32020, "message": "Mcp-Method does not match the request method"},
		})
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteFailed || re.Code != client.CodeMCPFailed {
		t.Errorf("State/Code = %q/%q, want %q/%q", re.State, re.Code, client.RemoteFailed, client.CodeMCPFailed)
	}
	if !strings.Contains(re.Message, "-32020") || !strings.Contains(re.Message, "Mcp-Method") {
		t.Errorf("Message = %q, want it to carry the JSON-RPC code and message", re.Message)
	}
}

// A 404 with no JSON-RPC body (a reverse proxy's own page, say) keeps the
// status-based error: there is nothing better to report.
func TestCall_NonRPCBodyOnNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no such route", http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if re.State != client.RemoteUnavailable || re.Code != client.CodeHTTPFailed {
		t.Errorf("State/Code = %q/%q, want %q/%q", re.State, re.Code, client.RemoteUnavailable, client.CodeHTTPFailed)
	}
	if !strings.Contains(re.Message, "404") {
		t.Errorf("Message = %q, want the HTTP status reported", re.Message)
	}
}

func TestPing_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.Method != "server/discover" {
			t.Errorf("method = %q, want server/discover", req.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
	}))
	defer srv.Close()

	if err := client.New(srv.URL, "").Ping(2 * time.Second); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestPing_Unauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="cartographer"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	err := client.New(srv.URL, "wrong-token").Ping(2 * time.Second)
	if err == nil {
		t.Fatal("expected error for 401, got nil")
	}
	if !errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
}

func TestPing_Timeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block // hang until the client times out
	}))
	defer func() {
		close(block)
		srv.Close()
	}()

	start := time.Now()
	err := client.New(srv.URL, "").Ping(200 * time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("timeout must not be classified as unauthorized: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Ping ignored its dedicated timeout: took %v", elapsed)
	}
}

func TestPing_Unreachable(t *testing.T) {
	err := client.New("http://127.0.0.1:1", "").Ping(1 * time.Second)
	if err == nil {
		t.Fatal("expected error for unreachable server, got nil")
	}
	if errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("network error must not be classified as unauthorized: %v", err)
	}
}

func TestPing_DoesNotMutateClientTimeout(t *testing.T) {
	c := client.New("http://127.0.0.1:1", "")
	before := c.HTTP.Timeout
	_ = c.Ping(100 * time.Millisecond)
	if c.HTTP.Timeout != before {
		t.Fatalf("Ping mutated the shared HTTP client timeout: %v -> %v", before, c.HTTP.Timeout)
	}
}

func TestHealth_StripsMCPPathAndParsesVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/health" {
			t.Errorf("path = %q, want /health", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","version":"v1.2.3","kbs":[]}`))
	}))
	defer srv.Close()

	health, err := client.New(srv.URL+"/mcp", "").Health(time.Second)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Status != "ok" || health.Version != "v1.2.3" || health.Ready != nil || health.KBs == nil || len(*health.KBs) != 0 {
		t.Errorf("Health = %+v, want status=ok version=v1.2.3 ready=nil kbs=empty-present", health)
	}
}

// TestHealth_DecodesToolPrefix is D120: the client must decode each KB's
// advertised tool_prefix, and keep tolerating the older shapes (string-only
// KB list, or no tool_prefix field at all) as an empty (unprefixed) value.
func TestHealth_DecodesToolPrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta","tool_prefix":"custom_name"}]}`))
	}))
	defer srv.Close()

	health, err := client.New(srv.URL, "").Health(time.Second)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.KBs == nil || len(*health.KBs) != 2 {
		t.Fatalf("KBs = %+v, want 2 entries", health.KBs)
	}
	kbs := *health.KBs
	if kbs[0].Name != "alpha" || kbs[0].ToolPrefix != "" {
		t.Errorf("kbs[0] = %+v, want Name=alpha ToolPrefix=\"\"", kbs[0])
	}
	if kbs[1].Name != "beta" || kbs[1].ToolPrefix != "custom_name" {
		t.Errorf("kbs[1] = %+v, want Name=beta ToolPrefix=custom_name", kbs[1])
	}
}

// TestHealth_ToolPrefixAbsentOnLegacyShapes confirms both older shapes an
// existing client already tolerates — the bare string-array KB list, and an
// object KB entry that predates tool_prefix entirely — decode to an empty
// (unprefixed) ToolPrefix rather than failing.
func TestHealth_ToolPrefixAbsentOnLegacyShapes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","kbs":["alpha","beta"]}`))
	}))
	defer srv.Close()

	health, err := client.New(srv.URL, "").Health(time.Second)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.KBs == nil || len(*health.KBs) != 2 {
		t.Fatalf("KBs = %+v, want 2 entries", health.KBs)
	}
	for _, kb := range *health.KBs {
		if kb.ToolPrefix != "" {
			t.Errorf("kb %+v: ToolPrefix = %q, want empty for the legacy string-array shape", kb, kb.ToolPrefix)
		}
	}
}

func TestHealth_PreservesAbsentVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	health, err := client.New(srv.URL, "").Health(time.Second)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Version != "" {
		t.Errorf("Health.Version = %q, want empty for an older server", health.Version)
	}
}

// TestCall_Unauthorized_NamesTokenEnvWhenEmpty: the client knows which
// variable it read the token from and the variable was empty, so the 401 says
// no credential was sent rather than "check the bearer token/env var" (D222).
func TestCall_Unauthorized_NamesTokenEnvWhenEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").WithTokenEnv("CARTOGRAPHER_TOKEN").Call("ok_tool", map[string]any{})
	if err == nil {
		t.Fatal("expected a 401 error")
	}
	if !strings.Contains(err.Error(), "$CARTOGRAPHER_TOKEN is unset or empty") {
		t.Errorf("error %q does not say the named variable is unset or empty", err)
	}
	// The sentinel is what connect/status/sync match on: a message-only change
	// must never break errors.Is.
	if !errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("expected errors.Is(err, client.ErrUnauthorized), got %v", err)
	}
}

// TestCall_Unauthorized_NamesTokenEnvWhenRejected: a token was sent and
// refused, which needs a different fix from an unset variable.
func TestCall_Unauthorized_NamesTokenEnvWhenRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"test"}`))
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "wrong-token").WithTokenEnv("CARTOGRAPHER_TOKEN").Call("ok_tool", map[string]any{})
	if err == nil {
		t.Fatal("expected a 401 error")
	}
	if !strings.Contains(err.Error(), "the bearer token from $CARTOGRAPHER_TOKEN was rejected") {
		t.Errorf("error %q does not say the token from the named variable was rejected", err)
	}
	if strings.Contains(err.Error(), "unset or empty") {
		t.Errorf("error %q confuses a rejected token with a missing one", err)
	}
	if !errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("expected errors.Is(err, client.ErrUnauthorized), got %v", err)
	}
}

// TestCall_Unauthorized_NoTokenEnv_KeepsLegacyText: a caller with no variable
// name to offer gets exactly the message it got before D222.
func TestCall_Unauthorized_NoTokenEnv_KeepsLegacyText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "wrong-token").Call("ok_tool", map[string]any{})
	if err == nil {
		t.Fatal("expected a 401 error")
	}
	if !strings.Contains(err.Error(), client.ErrUnauthorized.Error()) {
		t.Errorf("error %q is not the legacy unauthorized text", err)
	}
	if !errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("expected errors.Is(err, client.ErrUnauthorized), got %v", err)
	}
}

// TestHealth_Unauthorized_NamesTokenEnv: the /health path builds its own 401
// and must carry the same diagnosis — it is the first call a sync makes.
func TestHealth_Unauthorized_NamesTokenEnv(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").WithTokenEnv("CARTOGRAPHER_TOKEN").Health(2 * time.Second)
	if err == nil {
		t.Fatal("expected a 401 error")
	}
	if !strings.Contains(err.Error(), "$CARTOGRAPHER_TOKEN is unset or empty") {
		t.Errorf("error %q does not say the named variable is unset or empty", err)
	}
	if !errors.Is(err, client.ErrUnauthorized) {
		t.Fatalf("expected errors.Is(err, client.ErrUnauthorized), got %v", err)
	}
}

// A server that accepts the request and answers too late is up: the error
// must not say it could not be reached (#348).
func TestCall_SlowServerIsNotReportedUnreachable(t *testing.T) {
	release := make(chan struct{})
	var arrivals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Counted only once the whole request is read: a deadline that falls
		// while the client still writes the body says nothing (#2416).
		io.Copy(io.Discard, r.Body)
		arrivals.Add(1)
		<-release
	}))
	defer srv.Close()
	defer close(release)

	// The message depends on the phase the client deadline falls in: only a
	// deadline after the request reached the handler is "awaiting headers".
	// On a loaded runner the deadline can fall during dial or write, so an
	// attempt whose handler never saw the request says nothing and is retried
	// with a longer budget (#2387).
	timeout := 200 * time.Millisecond
	for attempt := 0; attempt < 6; attempt++ {
		before := arrivals.Load()
		c := client.New(srv.URL+"/mcp", "")
		c.HTTP.Timeout = timeout
		_, err := c.Call("kb_status", map[string]any{})
		if err == nil {
			t.Fatal("Call succeeded against a server that never answers")
		}
		if arrivals.Load() == before {
			timeout *= 2
			continue
		}
		if msg := err.Error(); strings.Contains(msg, "could not reach") || !strings.Contains(msg, "did not answer in time") {
			t.Fatalf("error = %q, want the server named as up but slow", msg)
		}
		return
	}
	t.Fatal("the request never reached the handler within the budget")
}

// A server that accepts a connection and never answers /health, and one that
// holds a component route, are up but slow: one wording on every path, the
// RemoteError says so and still counts as a transport failure (#2425).
func TestSlowServerIsNotReportedUnreachableOnHealthAndAPI(t *testing.T) {
	release := make(chan struct{})
	var arrivals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		arrivals.Add(1)
		<-release
	}))
	defer srv.Close()
	defer close(release)

	probes := map[string]func(c *client.MCPClient, timeout time.Duration) error{
		"health": func(c *client.MCPClient, timeout time.Duration) error { _, err := c.Health(timeout); return err },
		"api": func(c *client.MCPClient, timeout time.Duration) error {
			_, err := c.ReportRuns(map[string]any{}, timeout)
			return err
		},
	}
	for name, probe := range probes {
		t.Run(name, func(t *testing.T) {
			timeout := 200 * time.Millisecond
			for attempt := 0; attempt < 6; attempt++ {
				before := arrivals.Load()
				err := probe(client.New(srv.URL+"/mcp", ""), timeout)
				if err == nil {
					t.Fatal("the probe succeeded against a server that never answers")
				}
				if arrivals.Load() == before {
					timeout *= 2 // the deadline fell before the request arrived: says nothing
					continue
				}
				var re *client.RemoteError
				if !errors.As(err, &re) || !re.Slow {
					t.Fatalf("error = %v, want a RemoteError with Slow set", err)
				}
				if msg := err.Error(); strings.Contains(msg, "could not reach") || !strings.Contains(msg, "accepted the request but did not answer in time") {
					t.Fatalf("error = %q, want the server named as up but slow", msg)
				}
				return
			}
			t.Fatal("the request never reached the handler within the budget")
		})
	}
	// A refused connection stays unreachable and not slow.
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, err := client.New(closed.URL+"/mcp", "").Health(time.Second)
	var re *client.RemoteError
	if !errors.As(err, &re) || re.Slow || !strings.Contains(err.Error(), "could not reach") {
		t.Fatalf("closed port: %v", err)
	}
}

// An https:// URL dialed at a plain-HTTP server reached it: the message says it
// speaks HTTP and names the http:// URL, never "could not reach" (#2463).
func TestHealth_PlainHTTPServerDialedOverHTTPS(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	_, err := client.New("https://"+host+"/mcp", "").Health(5 * time.Second)
	if !client.IsPlainHTTP(err) {
		t.Fatalf("want a plain-HTTP error, got %v", err)
	}
	msg := err.Error()
	if strings.Contains(msg, "could not reach") || !strings.Contains(msg, "speaks HTTP") || !strings.Contains(msg, "use http://"+host+" instead of https://"+host) {
		t.Fatalf("message: %s", msg)
	}
	if client.IsPlainHTTP(errors.New("dial tcp: connection refused")) || client.IsPlainHTTP(nil) {
		t.Fatal("IsPlainHTTP matched an unrelated error")
	}
}

// A deadline that is a bare context error (no "awaiting headers" text) after
// the whole request was written still names the server as up but slow (#2416).
// The context ends only once the handler has read the request, so no timing
// decides which phase the deadline falls in.
func TestCall_ContextDeadlineAfterRequestSentIsNotUnreachable(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(arrived)
		<-release
	}))
	defer srv.Close()
	defer close(release)

	ctx := &deadlineCtx{Context: context.Background(), done: make(chan struct{})}
	go func() {
		<-arrived
		time.Sleep(100 * time.Millisecond) // the client's write returned long before
		close(ctx.done)
	}()
	_, err := client.New(srv.URL+"/mcp", "").CallContext(ctx, "kb_status", map[string]any{})
	if err == nil {
		t.Fatal("Call succeeded against a server that never answers")
	}
	if msg := err.Error(); strings.Contains(msg, "could not reach") || !strings.Contains(msg, "did not answer in time") {
		t.Fatalf("error = %q, want the server named as up but slow", msg)
	}
}

// deadlineCtx ends with context.DeadlineExceeded when done is closed.
type deadlineCtx struct {
	context.Context
	done chan struct{}
}

func (c *deadlineCtx) Done() <-chan struct{} { return c.done }
func (c *deadlineCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// D254: latest_version is decoded when present and empty when absent.
func TestHealth_DecodesLatestVersion(t *testing.T) {
	for body, want := range map[string]string{
		`{"status":"ok","version":"v0.16.1","latest_version":"v0.17.0"}`: "v0.17.0",
		`{"status":"ok","version":"v0.16.1"}`:                            "",
	} {
		body := body
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
		health, err := client.New(srv.URL+"/mcp", "").Health(time.Second)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if health.LatestVersion != want {
			t.Errorf("%s: LatestVersion = %q, want %q", body, health.LatestVersion, want)
		}
	}
}

// D348: a bootstrapping server answers /health 200 with no KB list yet. Health
// must report "could not ask", never a value a caller could read as zero KBs.
func TestHealth_BootstrappingIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"ok","version":"v1","kbs":[],"ready":false,"bootstrapping":true,"phase":"cloning"}`))
	}))
	defer srv.Close()
	health, err := client.New(srv.URL+"/mcp", "").Health(time.Second)
	if err == nil || health != nil {
		t.Fatalf("Health = %v, %v; want an error", health, err)
	}
	if !strings.Contains(err.Error(), "bootstrapping") {
		t.Errorf("error = %v", err)
	}
}

// The author names a person, so it goes on tools/call only, and only when the
// caller set one (D904).
func TestAuthorGoesOnToolCallsOnly(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Mcp-Method")+" "+strings.Join(r.Header.Values(client.AuthorHeader), "|"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}]}}`))
	}))
	defer srv.Close()

	const who = "Zoë Pérez <zoe@example.test>"
	c := client.New(srv.URL, "").WithAuthor(who)
	if err := c.Ping(time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call("ok_tool", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"server/discover ", "tools/call " + client.EncodeAuthor(who), "tools/call "}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("author headers:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Whatever the author, what goes on the wire is visible ASCII that no client
// config reads as a template, and the server reads back the same text. A
// plain name stays readable.
func TestEncodeAuthorKeepsTheWireASCII(t *testing.T) {
	for _, author := range []string{
		"Ada Lovelace <ada@example.com>",
		"Zoë Pérez <zoe@example.test>",
		"李雷 <li@example.cn>",
		"Ada ${HOME} <ada@example.com>",
		"Ada {env:HOME} <ada@example.com>",
		"Ada $(id) <ada@example.com>",
		"Ada `id` %USERNAME% <ada@example.com>",
		" Ada <ada@example.com>",
		"=?base64?QWRh?=",
	} {
		wire := client.EncodeAuthor(author)
		for i := 0; i < len(wire); i++ {
			if c := wire[i]; c < 0x20 || c > 0x7E || strings.IndexByte("${}`%\\\"", c) >= 0 {
				t.Errorf("EncodeAuthor(%q) = %q: byte %q on the wire", author, wire, c)
				break
			}
		}
		if got, ok := client.DecodeAuthor(wire); !ok || got != author {
			t.Errorf("DecodeAuthor(%q) = %q, %v, want %q", wire, got, ok, author)
		}
	}
	for _, plain := range []string{"Ada Lovelace <ada@example.com>", "O'Brien-Smith, Jr. (ops) <ob+kb@example.com>"} {
		if got := client.EncodeAuthor(plain); got != plain {
			t.Errorf("a plain name was encoded: %q", got)
		}
	}
	if _, ok := client.DecodeAuthor("=?base64?not base64!?="); ok {
		t.Error("invalid base64 decoded")
	}
}

// #1282: a routed path given as the server URL is named in the 404 it causes.
func TestHealth_404HintsTheServerURLWhenGivenAnMCPSubpath(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	_, err := client.New(srv.URL+"/mcp/routed", "").Health(time.Second)
	if err == nil || !strings.Contains(err.Error(), "the server URL is "+srv.URL+"/mcp") {
		t.Errorf("subpath error = %v, want a hint naming %s/mcp", err, srv.URL)
	}
	_, err = client.New(srv.URL+"/mcp", "").Health(time.Second)
	if err == nil || strings.Contains(err.Error(), "the server URL is") {
		t.Errorf("plain /mcp 404 must carry no hint, got %v", err)
	}
}

// A 401 or a 5xx with a large body keeps its own classification: it must not
// read as "response over 8 MiB".
func TestCall_OversizedErrorBodyKeepsItsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("x", 9*1024*1024), http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, err := client.New(srv.URL, "").Call("ok_tool", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *client.RemoteError", err)
	}
	if strings.Contains(re.Message, "8 MiB") || re.HTTPStatus != http.StatusInternalServerError {
		t.Errorf("Message/HTTPStatus = %q/%d, want the HTTP 500 classification", re.Message, re.HTTPStatus)
	}
}

func TestRequestMeta(t *testing.T) {
	m := client.RequestMeta("v1")
	info, _ := m["io.modelcontextprotocol/clientInfo"].(map[string]any)
	if m["io.modelcontextprotocol/protocolVersion"] != client.ProtocolVersion || info["name"] != client.ClientName || info["version"] != "v1" {
		t.Errorf("RequestMeta = %v", m)
	}
	if _, ok := m["io.modelcontextprotocol/clientCapabilities"]; !ok {
		t.Error("no capabilities key")
	}
	empty, _ := client.RequestMeta("")["io.modelcontextprotocol/clientInfo"].(map[string]any)
	if empty["version"] != "unknown" {
		t.Error("empty version is not unknown")
	}
}

// TestHealth_NeverSendsTheTokenBeforeTheShapeIsKnown: /health is public. The
// first request is anonymous, the token follows only an answer shaped like a
// Cartographer server's, and a redirect never carries it elsewhere.
func TestHealth_NeverSendsTheTokenBeforeTheShapeIsKnown(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	record := func(r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
	}
	reset := func() []string { mu.Lock(); defer mu.Unlock(); s := seen; seen = nil; return s }

	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer foreign.Close()
	h, err := client.New(foreign.URL, "sekret").Health(time.Second)
	if err != nil || h.IsServer() {
		t.Fatalf("foreign: %+v, %v", h, err)
	}
	if got := reset(); len(got) != 1 || got[0] != "/health " {
		t.Errorf("foreign listener saw %q, want one anonymous request", got)
	}

	real := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Write([]byte(`{"status":"ok","version":"v1","kbs":[{"name":"kb-a"}]}`))
	}))
	defer real.Close()
	h, err = client.New(real.URL, "sekret").Health(time.Second)
	if err != nil || h.KBs == nil {
		t.Fatalf("server: %+v, %v", h, err)
	}
	if got := reset(); len(got) != 2 || got[0] != "/health " || got[1] != "/health Bearer sekret" {
		t.Errorf("server saw %q, want an anonymous request then the token", got)
	}

	// A listener that redirects /health to another origin never sees the token,
	// and the origin it points at is not sent the token either.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Write([]byte(`{"status":"ok","version":"v1"}`))
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		http.Redirect(w, r, other.URL+"/health", http.StatusFound)
	}))
	defer redir.Close()
	if _, err := client.New(redir.URL, "sekret").WithInsecureHTTP(true).Health(time.Second); err != nil {
		t.Fatalf("redirect: %v", err)
	}
	for _, g := range reset() {
		if strings.Contains(g, "sekret") {
			t.Errorf("a redirecting listener led to a request with the token: %q", g)
		}
	}

	// A same-host redirect is followed anonymously, then the token goes to the
	// URL that answered and follows no redirect.
	var self *httptest.Server
	self = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if r.URL.Path == "/health" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.Write([]byte(`{"status":"ok","version":"v1"}`))
	}))
	defer self.Close()
	if _, err := client.New(self.URL, "sekret").Health(time.Second); err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
	if got := reset(); len(got) != 3 || got[2] != "/elsewhere Bearer sekret" {
		t.Errorf("same-host redirect saw %q", got)
	}
}

// AC-surveyor-run-commit-2: the run id travels on tools/call only, and only
// when valid.
func TestSurveyorRunHeaderOnToolsCallOnly(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Mcp-Method")+" "+strings.Join(r.Header.Values(client.SurveyorRunHeader), "|"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}]}}`))
	}))
	defer srv.Close()

	c := client.New(srv.URL, "").WithSurveyorRun("replica-1-2")
	if err := c.Ping(time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call("ok_tool", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "has space", "line\nbreak", strings.Repeat("a", 97)} {
		if _, err := client.New(srv.URL, "").WithSurveyorRun(bad).Call("ok_tool", map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := "server/discover \ntools/call replica-1-2" + strings.Repeat("\ntools/call ", 4)
	if strings.Join(got, "\n") != want {
		t.Fatalf("run headers:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// The Surveyor identity travels on tools/call only, and only when valid; it is
// never an author.
func TestSurveyorHeaderOnToolsCallOnly(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Mcp-Method")+" "+strings.Join(r.Header.Values(client.SurveyorHeader), "|")+" author="+r.Header.Get(client.AuthorHeader))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}]}}`))
	}))
	defer srv.Close()

	c := client.New(srv.URL, "").WithSurveyor("perimeter/replica-1")
	if err := c.Ping(time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call("ok_tool", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "no-slash", "a/has space", "a/line\nbreak"} {
		if _, err := client.New(srv.URL, "").WithSurveyor(bad).Call("ok_tool", map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := "server/discover  author=\ntools/call perimeter/replica-1 author=" + strings.Repeat("\ntools/call  author=", 4)
	if strings.Join(got, "\n") != want {
		t.Fatalf("headers:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// TestHealth_AuthenticatedRequestOutlivesTheProbeTimeout (#2572): the timeout
// of Health bounds the anonymous probe only; a server that answers the token
// request later than that still answers.
func TestHealth_AuthenticatedRequestOutlivesTheProbeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			time.Sleep(300 * time.Millisecond)
		}
		w.Write([]byte(`{"status":"ok","version":"v1","kbs":[{"name":"kb-a"}]}`))
	}))
	defer srv.Close()
	c := client.New(srv.URL, "sekret")
	c.HTTP.Timeout = 5 * time.Second
	h, err := c.Health(100 * time.Millisecond)
	if err != nil || h.KBs == nil {
		t.Fatalf("a slow authenticated answer failed: %+v, %v", h, err)
	}
	// The anonymous probe still keeps the short timeout.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer slow.Close()
	c = client.New(slow.URL, "sekret")
	c.HTTP.Timeout = 5 * time.Second
	if _, err := c.Health(50 * time.Millisecond); err == nil {
		t.Fatal("the anonymous probe waited past its timeout")
	}
}

// AC-auth-hardening-25: a 429 on each of the three request paths states the
// Retry-After delay, is not an unauthorized error and carries no token value.
func TestCall_TooManyRequests_NamesTheDelayAndIsNotUnauthorized(t *testing.T) {
	const secret = "tok-canary-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "too many failed attempts; bearer "+secret, http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := client.New(srv.URL, secret)
	calls := map[string]func() error{
		"mcp call": func() error { _, err := c.Call("ok_tool", map[string]any{}); return err },
		"health":   func() error { _, err := c.Health(time.Second); return err },
		"api call": func() error { _, err := c.Heartbeat(map[string]any{"protocol": 1}, time.Second); return err },
	}
	for name, call := range calls {
		err := call()
		var re *client.RemoteError
		if !errors.As(err, &re) {
			t.Fatalf("%s: err = %v, want a *client.RemoteError", name, err)
		}
		if re.State != client.RemoteUnavailable || re.Code != client.CodeHTTPFailed || re.HTTPStatus != http.StatusTooManyRequests {
			t.Errorf("%s: State/Code/HTTPStatus = %q/%q/%d", name, re.State, re.Code, re.HTTPStatus)
		}
		if errors.Is(err, client.ErrUnauthorized) {
			t.Errorf("%s: a 429 reads as unauthorized", name)
		}
		if msg := err.Error(); !strings.Contains(msg, "retry in 30s") || strings.Contains(msg, secret) {
			t.Errorf("%s: error text %q must name the delay and no token", name, msg)
		}
	}
}

// A dial that never completes reached no server: with a Client.Timeout or a
// context deadline alike it is "could not reach", never "the server is up"
// (#2819). A dial that completes and then gets no headers is the slow server.
// Both are decided by the connection, so no timing picks the message.
func TestCall_DialNeverCompletesIsUnreachable(t *testing.T) {
	for _, viaContext := range []bool{false, true} {
		c := client.New("http://example.com:39900/mcp", "")
		c.AllowInsecureHTTP = true
		c.HTTP = &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}}
		var err error
		if viaContext {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			_, err = c.CallContext(ctx, "kb_status", map[string]any{})
			cancel()
		} else {
			c.HTTP.Timeout = 100 * time.Millisecond
			_, err = c.Call("kb_status", map[string]any{})
		}
		if err == nil {
			t.Fatal("Call succeeded without a connection")
		}
		var re *client.RemoteError
		if !errors.As(err, &re) || re.Slow || !strings.Contains(err.Error(), "could not reach") || strings.Contains(err.Error(), "did not answer in time") {
			t.Fatalf("viaContext=%v: error = %q (slow=%v), want could not reach", viaContext, err, re != nil && re.Slow)
		}
	}
}

func TestCall_ConnectedButNoHeadersIsSlow(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c := client.New("http://"+ln.Addr().String()+"/mcp", "")
	c.HTTP.Timeout = 300 * time.Millisecond
	_, err = c.Call("kb_status", map[string]any{})
	var re *client.RemoteError
	if !errors.As(err, &re) || !re.Slow || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("error = %v, want the server named as up but slow", err)
	}
}

package mcpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
)

func auditServer(t *testing.T, opts audit.Options) (*Server, *audit.Log, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	s := New("test")
	s.SetAuditLog(l)
	s.SetKBName("docs")
	s.SetTransport("http")
	return s, l, path
}

func auditEntries(t *testing.T, path string) []audit.Entry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []audit.Entry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e audit.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("bad audit line %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

func callTool(t *testing.T, s *Server, name, args string) ToolResult {
	t.Helper()
	return s.callTool(authLocalContext(), name, json.RawMessage(args))
}

// TestAuditRecordsAttemptAndCompletionPair is the core contract: an audited
// call leaves an attempt event before the tool runs and a completion event
// after it, both attributed to the same KB and transport.
func TestAuditRecordsAttemptAndCompletionPair(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	s.RegisterTool(Tool{
		Name: "ok_tool", ReadOnly: true,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			return textResult("fine"), nil
		},
	})

	if res := callTool(t, s, "ok_tool", `{}`); res.IsError {
		t.Fatalf("tool returned an error: %+v", res.Content)
	}

	entries := auditEntries(t, path)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want an attempt+completion pair: %+v", len(entries), entries)
	}
	if entries[0].Phase != audit.PhaseAttempt {
		t.Errorf("first entry phase = %q, want %q", entries[0].Phase, audit.PhaseAttempt)
	}
	if entries[1].Phase != audit.PhaseCompletion || entries[1].Outcome != audit.OutcomeSuccess {
		t.Errorf("second entry = %q/%q, want completion/success", entries[1].Phase, entries[1].Outcome)
	}
	for i, e := range entries {
		if e.Tool != "ok_tool" {
			t.Errorf("entry %d tool = %q", i, e.Tool)
		}
	}
}

// TestAuditRecordsDenialAttemptAndCompletionPair is the audit-of-denial
// contract (D132, issue #122): handleToolsCall returns as soon as s.authorize
// fails, before beginAuditCall would otherwise run — so a scope/permission
// denial must still leave an attempt+completion pair, with outcome
// unauthorized, via auditDenied, or a denied call would be invisible in the
// log.
func TestAuditRecordsDenialAttemptAndCompletionPair(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	called := false
	s.RegisterTool(Tool{
		Name: "guarded_tool", ReadOnly: true,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			called = true
			return textResult("should never run"), nil
		},
	})

	// A non-admin principal with no authorizer installed is fail-closed
	// (Server.authorize), the same shape a real scope denial takes.
	ctx := restrictedContext(auth.Policy{})
	tr := s.callTool(ctx, "guarded_tool", json.RawMessage(`{}`))
	if !tr.IsError {
		t.Fatalf("denied call did not return an error result: %+v", tr)
	}
	if called {
		t.Fatal("denied call reached the tool handler")
	}

	entries := auditEntries(t, path)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want a denial attempt+completion pair: %+v", len(entries), entries)
	}
	if entries[0].Phase != audit.PhaseAttempt {
		t.Errorf("first entry phase = %q, want %q", entries[0].Phase, audit.PhaseAttempt)
	}
	if entries[1].Phase != audit.PhaseCompletion || entries[1].Outcome != audit.OutcomeUnauthorized {
		t.Errorf("second entry = %q/%q, want completion/%q", entries[1].Phase, entries[1].Outcome, audit.OutcomeUnauthorized)
	}
	for i, e := range entries {
		if e.Tool != "guarded_tool" {
			t.Errorf("entry %d tool = %q, want %q", i, e.Tool, "guarded_tool")
		}
	}
}

// TestAuditBestEffortDoesNotBlockTheCall is the availability guarantee: when
// the sink is broken, the MCP call must still succeed in best_effort mode.
func TestAuditBestEffortDoesNotBlockTheCall(t *testing.T) {
	s, _, _ := auditServer(t, audit.Options{Mode: "best_effort"})
	s.RegisterTool(Tool{
		Name: "ok_tool", ReadOnly: true,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			return textResult("fine"), nil
		},
	})
	restore := audit.FailAppendsForTest()
	defer restore()

	res := callTool(t, s, "ok_tool", `{}`)
	if res.IsError {
		t.Fatalf("best_effort audit failure blocked the call: %+v", res.Content)
	}
}

// TestAuditRequiredRejectsBeforeTheToolRuns is the compliance guarantee: in
// required mode a failed attempt append must reject the call without the tool
// ever executing, so the log can never miss an operation that happened.
func TestAuditRequiredRejectsBeforeTheToolRuns(t *testing.T) {
	s, _, _ := auditServer(t, audit.Options{Mode: "required"})
	ran := false
	s.RegisterTool(Tool{
		Name: "side_effect", ReadOnly: false,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			ran = true
			return textResult("done"), nil
		},
	})
	restore := audit.FailAppendsForTest()
	defer restore()

	res := callTool(t, s, "side_effect", `{}`)
	if !res.IsError {
		t.Fatal("required mode accepted a call it could not audit")
	}
	if ran {
		t.Fatal("the tool ran despite the audit rejection — the log would be missing a real operation")
	}
}

// TestAuditUnknownToolRecordsOutcomeWithoutArguments keeps arguments of an
// unregistered tool out of the log while still recording the attempt.
func TestAuditUnknownToolRecordsOutcomeWithoutArguments(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	callTool(t, s, "no_such_tool", `{"secret":"s3cr3t"}`)

	entries := auditEntries(t, path)
	if len(entries) == 0 {
		t.Fatal("unknown tool was not audited")
	}
	last := entries[len(entries)-1]
	if last.Outcome != audit.OutcomeUnknownTool {
		t.Errorf("outcome = %q, want %q", last.Outcome, audit.OutcomeUnknownTool)
	}
	raw, _ := json.Marshal(entries)
	if strings.Contains(string(raw), "s3cr3t") {
		t.Fatal("arguments of an unknown tool leaked into the audit log")
	}
}

// TestAuditDisabledLeavesDispatchUnchanged pins the pre-D119 default: with no
// sink attached nothing is recorded and nothing fails.
func TestAuditDisabledLeavesDispatchUnchanged(t *testing.T) {
	t.Parallel()
	s := New("test")
	s.RegisterTool(Tool{
		Name: "ok_tool", ReadOnly: true,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			return textResult("fine"), nil
		},
	})
	if res := callTool(t, s, "ok_tool", `{}`); res.IsError {
		t.Fatalf("call failed with auditing off: %+v", res.Content)
	}
}

// TestClassifyOutcomeDistinguishesApplicationFromInternalErrors keeps the two
// failure kinds separable in a compliance review.
func TestClassifyOutcomeDistinguishesApplicationFromInternalErrors(t *testing.T) {
	t.Parallel()
	if got := classifyOutcome(textResult("ok"), nil); got != audit.OutcomeSuccess {
		t.Errorf("success = %q", got)
	}
	if got := classifyOutcome(errorResult("nope"), nil); got != audit.OutcomeApplicationErr {
		t.Errorf("application error = %q", got)
	}
	if got := classifyOutcome(ToolResult{}, os.ErrClosed); got != audit.OutcomeInternalErr {
		t.Errorf("internal error = %q", got)
	}
}

// The flags that decide whether a credential is decrypted and printed are
// booleans; a string-only filter dropped them silently, so D158's promise that
// reveal "is recorded in the audit trail" was never kept (D261).
func TestExtractResourcesRecordsAllowListedBooleans(t *testing.T) {
	t.Parallel()
	t.Run("secret_resolve reveal is recorded, names are not", func(t *testing.T) {
		got := extractResources("secret_resolve", json.RawMessage(`{"concept_id":"svc","names":["TOKEN"],"reveal":true}`))
		if got["reveal"] != "true" {
			t.Errorf("Resources[reveal] = %q, want \"true\" (all: %v)", got["reveal"], got)
		}
		if _, ok := got["concept_id"]; ok {
			t.Errorf("concept_id is recorded only once resolved, never from the raw call: %v", got)
		}
		if _, ok := got["names"]; ok {
			t.Errorf("secret names reached the audit: %v", got)
		}
	})

	t.Run("reveal false is recorded as false", func(t *testing.T) {
		got := extractResources("secret_resolve", json.RawMessage(`{"concept_id":"svc","reveal":false}`))
		if got["reveal"] != "false" {
			t.Errorf("Resources[reveal] = %q, want \"false\"", got["reveal"])
		}
	})

	t.Run("service_get records resolve_secrets and reveal", func(t *testing.T) {
		got := extractResources("service_get", json.RawMessage(`{"service_id":"svc","resolve_secrets":true,"reveal":true}`))
		if got["resolve_secrets"] != "true" || got["reveal"] != "true" || got["service_id"] != "" {
			t.Errorf("Resources = %v, want resolve_secrets and reveal, no service_id", got)
		}
	})

	t.Run("a boolean outside the allow-list stays absent", func(t *testing.T) {
		got := extractResources("service_get", json.RawMessage(`{"service_id":"svc","verbose":true}`))
		if _, ok := got["verbose"]; ok {
			t.Errorf("a non-allow-listed boolean reached the audit: %v", got)
		}
	})

	t.Run("other JSON types stay dropped", func(t *testing.T) {
		got := extractResources("service_get", json.RawMessage(`{"service_id":"svc","resolve_secrets":1,"reveal":null}`))
		if len(got) != 1 || got["resolve_secrets"] != auditInvalidMarker {
			t.Errorf("Resources = %v, want only resolve_secrets=%s", got, auditInvalidMarker)
		}
	})

	t.Run("a flag that is not a boolean is never logged as given", func(t *testing.T) {
		for _, raw := range []string{`"s3cr3t-value"`, `["s3cr3t-value"]`, `{"k":"s3cr3t-value"}`, `42`} {
			got := extractResources("secret_resolve", json.RawMessage(`{"concept_id":"svc","reveal":`+raw+`}`))
			if got["reveal"] != auditInvalidMarker {
				t.Errorf("reveal=%s: Resources[reveal] = %q, want %q", raw, got["reveal"], auditInvalidMarker)
			}
			for k, v := range got {
				if strings.Contains(v, "s3cr3t") {
					t.Errorf("reveal=%s: Resources[%s] carries the value: %q", raw, k, v)
				}
			}
		}
	})
}

// End to end through the dispatcher: the audit entry of a revealing
// secret_resolve call carries reveal=true (and never the requested names).
func TestAuditRecordsSecretResolveReveal(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	s.RegisterTool(Tool{
		Name:        "secret_resolve",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			return textResult("TOKEN=<redacted>"), nil
		},
	})
	callTool(t, s, "secret_resolve", `{"concept_id":"svc","names":["TOKEN"],"reveal":true}`)
	entries := auditEntries(t, path)
	if len(entries) == 0 {
		t.Fatal("no audit entries")
	}
	for _, e := range entries {
		if e.Resources["reveal"] != "true" {
			t.Errorf("entry %+v: Resources[reveal] = %q, want \"true\"", e, e.Resources["reveal"])
		}
		if _, ok := e.Resources["names"]; ok {
			t.Errorf("entry %+v carries secret names", e)
		}
	}
}

// A write by a person a trusted proxy named is recorded with the person, the
// kind (human) and the proxy token behind them (D1894, Attribution).
func TestAuditNamesThePersonTheKindAndTheToken(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	s.RegisterTool(Tool{
		Name: "w_tool", InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) { return textResult("ok"), nil },
	})
	ctx := auth.ContextWithPrincipal(authLocalContext(), auth.Principal{
		ID: "user:alice", Via: "sso", Kind: auth.KindHuman, Policy: auth.Policy{Admin: true},
	})
	if r := s.callTool(ctx, "w_tool", json.RawMessage(`{}`)); r.IsError {
		t.Fatalf("%+v", r)
	}
	for _, e := range auditEntries(t, path) {
		if e.PrincipalID != "user:alice" || e.PrincipalKind != "human" || e.Via != "sso" {
			t.Errorf("entry = %+v", e)
		}
	}
	if s, err := audit.VerifyAudit(path, "", nil, audit.VerifyOptions{}); err != nil || s.Valid != 2 {
		t.Fatalf("verify: %+v %v", s, err)
	}
}

// A string argument is recorded bounded, on a character boundary, even when the
// call is denied; a free-text query is never recorded.
func TestAuditResourcesBounded(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	s.RegisterTool(Tool{
		Name: "concept_read", ReadOnly: true,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(requestContext, json.RawMessage) (ToolResult, error) {
			return textResult("no"), nil
		},
	})
	big := strings.Repeat("é", 1<<20)
	args, _ := json.Marshal(map[string]string{"id": big})
	if tr := s.callTool(restrictedContext(auth.Policy{}), "concept_read", args); !tr.IsError {
		t.Fatalf("call not denied: %+v", tr)
	}
	entries := auditEntries(t, path)
	if len(entries) == 0 {
		t.Fatal("no entries")
	}
	for _, e := range entries {
		if got := e.Resources["id"]; len(got) > 512 || !utf8.ValidString(got) {
			t.Fatalf("resource not bounded: %d bytes, valid=%v", len(got), utf8.ValidString(got))
		}
	}
	if got := extractResources("graph_context", json.RawMessage(`{"query":"free text","ids":["a"]}`)); got["query"] != "" || got["ids"] != "a" {
		t.Fatalf("graph_context resources = %v", got)
	}
}

// The name of a tool the server does not know is recorded bounded too.
func TestAuditUnknownToolNameBounded(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	name := strings.Repeat("é", 2<<20)
	s.callTool(restrictedContext(auth.Policy{}), name, json.RawMessage(`{}`))
	entries := auditEntries(t, path)
	if len(entries) == 0 {
		t.Fatal("no entries")
	}
	for _, e := range entries {
		if len(e.Tool) > 512 || !utf8.ValidString(e.Tool) {
			t.Fatalf("tool name not bounded: %d bytes", len(e.Tool))
		}
	}
}

// AC-auth-hardening-24: a lockout appends one attempt+completion pair of tool
// auth_lockout; refused requests during the lock and concurrent failures add
// none; the chain verifies and no token value is in it.
func TestAuditAuthLockoutWritesOnePair(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "valid-token", Principal: "svc", Policy: auth.Policy{Admin: true}},
		{Token: "expired-token", Principal: "old-svc", Policy: auth.Policy{Admin: true}, ExpiresAt: time.Now().Add(-time.Hour)},
	}).RequireAuth()
	ts.OnLockout(func(ev auth.LockoutEvent) { AuditAuthLockout(l, ev) })
	h := ts.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	hit := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.RemoteAddr = "198.51.100.30:5000"
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	hit("expired-token")
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ { // concurrent failures, well past the threshold
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			hit(fmt.Sprintf("canary-guess-%d", i))
		}(i)
	}
	wg.Wait()
	for i := 0; i < 10; i++ { // refused requests during the lock
		if code := hit("valid-token"); code != http.StatusTooManyRequests {
			t.Fatalf("not locked: %d", code)
		}
	}
	entries := auditEntries(t, path)
	if len(entries) != 2 {
		t.Fatalf("%d audit entries, want one pair: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Tool != audit.ToolAuthLockout || e.Transport != "http" || e.PrincipalID != "" || e.KB != "" {
			t.Errorf("entry = %+v", e)
		}
		if e.Resources["peer"] != "198.51.100.30" || e.Resources["failures"] != "20" || e.Resources["token_ids"] != "old-svc" {
			t.Errorf("resources = %v", e.Resources)
		}
	}
	if entries[0].Phase != audit.PhaseAttempt || entries[1].Phase != audit.PhaseCompletion || entries[1].Outcome != audit.OutcomeUnauthenticated {
		t.Errorf("pair = %+v", entries)
	}
	if s, err := audit.VerifyAudit(path, "", nil, audit.VerifyOptions{}); err != nil || s.Valid != 2 {
		t.Fatalf("verify: %+v %v", s, err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "canary-guess") || strings.Contains(string(raw), "expired-token") {
		t.Fatal("a token value reached the audit log")
	}
}

// A sink that cannot be written never turns into a panic or an error for the
// caller, and a nil log is a no-op.
func TestAuditAuthLockoutSurvivesAClosedLog(t *testing.T) {
	t.Parallel()
	AuditAuthLockout(nil, auth.LockoutEvent{Peer: "192.0.2.1", Failures: 20})
	l, err := audit.OpenWithOptions(filepath.Join(t.TempDir(), "audit.jsonl"), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	AuditAuthLockout(l, auth.LockoutEvent{Peer: "192.0.2.1", Failures: 20})
}

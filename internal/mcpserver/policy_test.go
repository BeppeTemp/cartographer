package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

func restrictedContext(policy auth.Policy) context.Context {
	return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "reader", Policy: policy})
}

func TestPolicyExactReadDoesNotDiscloseForbiddenConcept(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"other"}}}})
	result := s.callTool(ctx, "concept_read", json.RawMessage(`{"id":"manutenzione/test-runbook"}`))
	b, _ := json.Marshal(result)
	if strings.Contains(string(b), "manutenzione/test-runbook") || !strings.Contains(string(b), genericNotFound) {
		t.Fatalf("forbidden exact read disclosed resource: %s", b)
	}
}

func TestPolicySearchFiltersBeforeLimit(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	hidden := filepath.Join(k.DataRoot(), "hidden")
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hidden, "secret.md"), []byte("---\ntype: Runbook\ntitle: Secret\n---\nrunbook keyword\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"manutenzione"}}}})
	result, err := s.Tools()["search"].Handler(ctx, json.RawMessage(`{"query":"runbook","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	if strings.Contains(string(b), "hidden/secret") || !strings.Contains(string(b), "manutenzione/test-runbook") {
		t.Fatalf("visibility/limit failure: %s", b)
	}
}

func TestPolicySQLiteSearchFiltersBeforeLimit(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "hidden", "secret.md"), []byte("---\ntype: Runbook\ntitle: Secret\n---\nrunbook keyword\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	for _, id := range []string{"manutenzione/test-runbook", "hidden/secret"} {
		data, err := k.ReadConcept(okf.ConceptID(id))
		if err != nil {
			t.Fatal(err)
		}
		if err := ix.Upsert(id, data.ContentHash, data.Content, ""); err != nil {
			t.Fatal(err)
		}
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{SQLIndex: ix})
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"manutenzione"}}}})
	result, err := s.Tools()["search"].Handler(ctx, json.RawMessage(`{"query":"runbook","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	if strings.Contains(string(b), "hidden/secret") || !strings.Contains(string(b), "manutenzione/test-runbook") || strings.Contains(string(b), `"count":2`) {
		t.Fatalf("SQLite visibility/limit/count failure: %s", b)
	}
}

func TestPolicyWriteRequiresProposedTypePermission(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}, Types: []string{"Runbook"}}}}
	err := authorizeTool(policy, k, "docs", "concept_write", json.RawMessage(`{"id":"manutenzione/test-runbook","frontmatter":{"type":"Secret"}}`))
	if err == nil {
		t.Fatal("type escalation was allowed")
	}
}

func TestResourceClassInventory(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	for name, tool := range s.Tools() {
		if tool.ResourceClass == "" {
			t.Fatalf("registered tool %q has no resource class", name)
		}
		if resourceClassForTool(name) != tool.ResourceClass {
			t.Fatalf("tool %q resource class %q diverges from resolver inventory", name, tool.ResourceClass)
		}
	}
}

// toolCallBodyWithArgs builds a tools/call JSON-RPC body with explicit
// arguments, unlike writeToolCallBody (httpserver_auth_test.go) which always
// sends an empty argument object.
func toolCallBodyWithArgs(name string, args map[string]any) string {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	return string(b)
}

// TestMultiKBIsolation_FineGrainedPermissionDoesNotCrossKBBoundary mounts two
// independent KBs on one MultiKBServer and grants a principal a
// fine-grained (map+type scoped, not just a legacy whole-KB scope) permission
// on only one of them. It must not see, read, or write the other KB's
// concept, even though both KBs happen to share the same concept ID.
func TestMultiKBIsolation_FineGrainedPermissionDoesNotCrossKBBoundary(t *testing.T) {
	t.Parallel()
	multi := NewMultiKBServer("test")
	kX := setupTestKB(t)
	multi.MountKB("kb-x", func(s *Server) {
		RegisterKBTools(s, kX, Deps{})
	})
	kY := setupTestKB(t)
	var srvY *Server
	multi.MountKB("kb-y", func(s *Server) {
		srvY = s
		RegisterKBTools(s, kY, Deps{})
	})
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "x-tok", Policy: auth.Policy{Permissions: []auth.Permission{
			{KB: "kb-x", Write: true, Maps: []string{"manutenzione"}, Types: []string{"Runbook"}},
		}}},
	})
	handler := ts.Middleware(multi.Handler())

	// Same-KB, in-scope access works both ways.
	rr := doMCP(handler, "kb-x", "x-tok", toolCallBodyWithArgs("concept_read", map[string]any{"id": "manutenzione/test-runbook"}))
	if tr := decodeToolResult(t, unmarshalMCPResponse(t, rr)); tr.IsError || !strings.Contains(tr.Content[0].Text, "Test Runbook") {
		t.Fatalf("in-scope kb-x read: got %+v", tr)
	}

	// A KB the token holds no grant on answers as a KB that is not mounted,
	// for a read, a write and a collection tool alike.
	ghost := doMCP(handler, "kb-ghost", "x-tok", toolCallBodyWithArgs("concept_read", map[string]any{"id": "manutenzione/test-runbook"}))
	for name, body := range map[string]string{
		"read":   toolCallBodyWithArgs("concept_read", map[string]any{"id": "manutenzione/test-runbook"}),
		"write":  toolCallBodyWithArgs("concept_write", map[string]any{"id": "manutenzione/test-runbook", "frontmatter": map[string]any{"type": "Runbook", "title": "Test Runbook"}, "body": "# Schema\noverwritten"}),
		"search": writeToolCallBody("search"),
	} {
		rr = doMCP(handler, "kb-y", "x-tok", body)
		if rr.Code != ghost.Code || strings.ReplaceAll(rr.Body.String(), "kb-y", "kb-ghost") != ghost.Body.String() || strings.Contains(rr.Body.String(), "Test Runbook") {
			t.Fatalf("%s on a KB outside the token differs from an unknown one: %d %q vs %d %q", name, rr.Code, rr.Body.String(), ghost.Code, ghost.Body.String())
		}
	}

	// The inner policy layer still answers when the front gate is bypassed (a
	// routed or in-process caller): the same generic not-found, never a name.
	inner := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "kb-x", Write: true, Maps: []string{"manutenzione"}, Types: []string{"Runbook"}}}})
	for tool, args := range map[string]map[string]any{
		"concept_read":  {"id": "manutenzione/test-runbook"},
		"concept_write": {"id": "manutenzione/test-runbook", "frontmatter": map[string]any{"type": "Runbook", "title": "Test Runbook"}, "body": "# Schema\noverwritten"},
	} {
		raw, _ := json.Marshal(args)
		res := srvY.callTool(inner, tool, raw)
		if !res.IsError || len(res.Content) == 0 || res.Content[0].Text != genericNotFound {
			t.Fatalf("%s without the front gate: want generic not-found, got %+v", tool, res)
		}
	}
	if res := srvY.callTool(inner, "search", json.RawMessage(`{"query":"runbook"}`)); !res.IsError {
		t.Fatalf("search without the front gate must be refused: %+v", res)
	}

	// The other KB's own content must be untouched by the denied write.
	data, err := kY.ReadConcept(okf.ConceptID("manutenzione/test-runbook"))
	if err != nil {
		t.Fatalf("kb-y concept unreadable after denied cross-KB write: %v", err)
	}
	if !strings.Contains(data.Content, "Il runbook di test.") {
		t.Fatalf("kb-y concept content mutated by a denied cross-KB write: %q", data.Content)
	}
}

// unmarshalMCPResponse decodes an httptest recorder body into a Response,
// failing the test on malformed JSON.
func unmarshalMCPResponse(t *testing.T, rr *httptest.ResponseRecorder) Response {
	t.Helper()
	var resp Response
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal MCP response: %v, body=%s", err, rr.Body.String())
	}
	return resp
}

func TestMissingPrincipalFailsClosedEverywhere(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	if Visible(context.Background(), k, "manutenzione/test-runbook") ||
		VisibleCollection(context.Background(), k, "manutenzione", "map") ||
		WholeVisible(context.Background(), k, false) {
		t.Fatal("missing principal acquired visibility")
	}
	if result := s.callTool(context.Background(), "concept_read", json.RawMessage(`{"id":"manutenzione/test-runbook"}`)); !result.IsError || result.Content[0].Text != genericNotFound {
		t.Fatalf("missing principal dispatch = %+v, want generic non-disclosure", result)
	}
	if err := New("test").authorize(context.Background(), "anything", json.RawMessage(`{}`)); err == nil {
		t.Fatal("nil authorizer permitted a missing principal")
	}
	if err := New("test").authorize(authLocalContext(), "anything", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("explicit local admin denied by nil authorizer: %v", err)
	}
	// The transport paths must carry the same rule: a bare HTTP/stdin context
	// has no authority, while Server.Run supplies its explicit local principal.
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"manutenzione/test-runbook"}}}`
	for name, handler := range map[string]http.Handler{
		"bare HTTP":          s.HTTPHandler(),
		"auth-disabled HTTP": auth.NewTokenStore(nil).Middleware(s.HTTPHandler()),
	} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		handler.ServeHTTP(rr, req)
		var httpResp Response
		if err := json.Unmarshal(rr.Body.Bytes(), &httpResp); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		result := decodeToolResult(t, httpResp)
		if (name == "bare HTTP" && (!result.IsError || result.Content[0].Text != genericNotFound)) || (name != "bare HTTP" && result.IsError) {
			t.Fatalf("%s = %+v", name, result)
		}
	}
	// Same rule over stdio. A session has to be opened before any method is
	// served, so the tool call is preceded by a handshake; what is under test
	// is the principal the transport supplies, not the framing.
	session := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
		initializedNotification,
		body,
	}

	// RunContext with a bare context: no authority. The refusal now lands on
	// the handshake rather than on the tool call — a caller that cannot be
	// resolved to a principal never opens a session at all, which is the same
	// fail-closed rule applied one step earlier.
	resps := runStdioSession(t, func(r io.Reader, w io.Writer) error {
		return s.RunContext(context.Background(), r, w)
	}, session[:1])
	if len(resps) != 1 {
		t.Fatalf("missing stdio context: expected 1 response, got %d", len(resps))
	}
	if resps[0].Error == nil || !strings.Contains(resps[0].Error.Message, "forbidden") {
		t.Fatalf("missing stdio context: want a forbidden handshake, got %+v", resps[0])
	}

	// Run supplies the explicit local-admin principal, so the same call passes.
	resps = runStdioSession(t, s.Run, session)
	if len(resps) != 2 {
		t.Fatalf("explicit local stdio principal: expected 2 responses, got %d", len(resps))
	}
	if result := decodeToolResult(t, resps[1]); result.IsError {
		t.Fatalf("explicit local stdio principal = %+v", result)
	}
}

// TestVisibleCollectionIgnoresTypeSelector: a role narrowed to a map and a
// type reaches that map as a collection — a collection has no type — and no
// other. Before, the empty type matched no typed rule, so such a principal saw
// no collection anywhere and the UI reported that no KB was visible (D228).
func TestVisibleCollectionIgnoresTypeSelector(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"manutenzione"}, Types: []string{"Runbook"}}}}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "narrow", Policy: policy})
	if !VisibleCollection(ctx, k, "manutenzione", "map") {
		t.Error("a map+type role must see its map as a collection")
	}
	if VisibleCollection(ctx, k, "other", "map") || VisibleCollection(ctx, k, "manutenzione", "journal") {
		t.Error("a map+type role must not see another collection")
	}
	if WholeVisible(ctx, k, false) {
		t.Error("a narrowed role must not see the whole KB")
	}
}

// Every tool of the whole-KB resource class refuses a map-scoped writer with
// the whole-KB denial: the authorizer reads the class from
// resourceClassForTool, so the two cannot drift (#1500).
func TestWholeKBClassRefusesAMapScopedToken(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}}}}
	n := 0
	for name := range s.Tools() {
		// kb_status answers a scoped caller with its own access only
		// (TestKBStatusScopedCallerGetsOnlyAccess).
		if resourceClassForTool(name) != resourceWhole || name == "kb_status" {
			continue
		}
		n++
		err := authorizeTool(policy, k, "docs", name, json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), denyNeedsWholeKB) {
			t.Errorf("%s: scoped token got %v, want %s", name, err, denyNeedsWholeKB)
		}
	}
	if n == 0 {
		t.Fatal("no whole-KB tool registered: the test proves nothing")
	}
}

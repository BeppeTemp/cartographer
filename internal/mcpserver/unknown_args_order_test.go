package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// sdkCall runs one tools/call through the SDK tool handler, the path every
// real client takes, and returns the protocol error it may answer with.
func sdkCall(t *testing.T, s *Server, ctx context.Context, name, args string) (ToolResult, error) {
	t.Helper()
	h := s.sdkToolHandler(name)
	res, err := h(ctx, &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)}})
	if err != nil {
		return ToolResult{}, err
	}
	var out ToolResult
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			out.Content = append(out.Content, ContentBlock{Type: "text", Text: tc.Text})
		}
	}
	out.IsError = res.IsError
	return out, nil
}

// #1279: a declared-hidden alias (map_create's `map`, #836) is accepted on a
// real tools/call, not only when the handler is called directly.
func TestMCPHiddenArgumentIsAcceptedOverHTTP(t *testing.T) {
	t.Parallel()
	h := openHandler(newEraServer(t))
	rr := postMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"map_create","arguments":{"map":"alias-map","title":"T"}}}`, nil)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), `"error":{`) || strings.Contains(rr.Body.String(), `"isError":true`) {
		t.Fatalf("map_create with the hidden alias `map` refused: %d %.300s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "alias-map") {
		t.Fatalf("map not created: %.300s", rr.Body.String())
	}
}

// The same through the SDK handler, and the removed search arguments keep
// their own message (D135) instead of a schema refusal.
func TestSDKHandlerAcceptsHiddenArguments(t *testing.T) {
	t.Parallel()
	s := newEraServer(t)
	res, err := sdkCall(t, s, authLocalContext(), "map_create", `{"map":"alias-two","title":"T"}`)
	if err != nil || res.IsError {
		t.Fatalf("map alias: err=%v res=%+v", err, res)
	}
	res, err = sdkCall(t, s, authLocalContext(), "search", `{"query":"x","use_semantic":true}`)
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "removed") {
		t.Fatalf("search use_semantic: err=%v res=%+v", err, res)
	}
}

// The check comes after authorization: a caller that may not use a tool is
// told so, whatever else is wrong with its arguments, and cannot probe the
// schema through the refusal.
func TestUnknownArgumentDoesNotMaskAuthorizationDenial(t *testing.T) {
	t.Parallel()
	s := newEraServer(t)
	ro := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "reader", Policy: auth.Policy{Permissions: []auth.Permission{{KB: s.PolicyKB()}}}})
	res, err := sdkCall(t, s, ro, "map_create", `{"name":"m","title":"T","bogus_key":1}`)
	if err != nil {
		t.Fatalf("a denied caller got a protocol error: %v", err)
	}
	if !res.IsError || strings.Contains(res.Content[0].Text, "bogus_key") {
		t.Fatalf("want the authorization denial, got %+v", res)
	}
}

// An authorized call with an unknown key is -32602 and is audited as a denial.
func TestUnknownArgumentIsAuditedAsDenial(t *testing.T) {
	t.Parallel()
	s, _, path := auditServer(t, audit.Options{})
	RegisterKBTools(s, setupTestKB(t), Deps{})
	_, err := sdkCall(t, s, authLocalContext(), "concept_write", `{"id":"x/y","if_mach":"abc"}`)
	var je *jsonrpc.Error
	if !errors.As(err, &je) || je.Code != jsonrpc.CodeInvalidParams || !strings.Contains(je.Message, "if_mach") {
		t.Fatalf("err = %v, want -32602 naming if_mach", err)
	}
	var denied int
	for _, e := range auditEntries(t, path) {
		if e.Tool == "concept_write" && e.Outcome == audit.OutcomeUnauthorized {
			denied++
		}
	}
	if denied == 0 {
		t.Fatalf("no denied audit record: %+v", auditEntries(t, path))
	}
}

// #2850: an unknown key that is a prefix or `_`-suffix of exactly one declared
// property gets a hint; no match leaves the text as it was; two matches, none.
func TestUnknownArgumentNamesTheDeclaredOneClose(t *testing.T) {
	t.Parallel()
	s := newEraServer(t)
	tool := &Tool{Name: "probe", InputSchema: json.RawMessage(`{"type":"object","properties":{"concept_id":{},"limit":{},"scope_a":{},"scope_b":{}}}`)}
	for _, c := range []struct{ args, want string }{
		{`{"id":"x"}`, "unknown argument(s) id for tool probe; did you mean concept_id?"},
		{`{"lim":1}`, "unknown argument(s) lim for tool probe; did you mean limit?"},
		{`{"zzz":1}`, "unknown argument(s) zzz for tool probe"},
		{`{"scope":1}`, "unknown argument(s) scope for tool probe"},
	} {
		err := s.unknownArgumentsError(tool, json.RawMessage(c.args))
		var je *jsonrpc.Error
		if !errors.As(err, &je) {
			t.Fatalf("%s: err = %v", c.args, err)
		}
		if strings.Contains(c.want, "did you mean") {
			if !strings.HasSuffix(je.Message, c.want) {
				t.Errorf("%s: %q, want suffix %q", c.args, je.Message, c.want)
			}
		} else if !strings.HasSuffix(je.Message, c.want) || strings.Contains(je.Message, "did you mean") {
			t.Errorf("%s: %q, want no hint", c.args, je.Message)
		}
	}
}

// #2850: a one-character or empty key never hints; two hinted keys each name
// theirs; the hint reaches the wire message of a real tools/call.
func TestUnknownArgumentHintEdges(t *testing.T) {
	t.Parallel()
	s := newEraServer(t)
	tool := &Tool{Name: "probe", InputSchema: json.RawMessage(`{"type":"object","properties":{"concept_id":{},"limit":{},"query":{}}}`)}
	msg := func(args string) string {
		var je *jsonrpc.Error
		if err := s.unknownArgumentsError(tool, json.RawMessage(args)); !errors.As(err, &je) {
			t.Fatalf("%s: no refusal", args)
		}
		return je.Message
	}
	for _, args := range []string{`{"q":1}`, `{"":1}`, `{"l":1}`} {
		if m := msg(args); strings.Contains(m, "did you mean") {
			t.Errorf("%s: hinted: %q", args, m)
		}
	}
	if m := msg(`{"id":1,"lim":2}`); !strings.HasSuffix(m, "; id: did you mean concept_id? lim: did you mean limit?") {
		t.Errorf("two keys: %q", m)
	}
	h := openHandler(newEraServer(t))
	rr := postMCP(t, h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"x","sect":"y"}}}`, nil)
	if !strings.Contains(rr.Body.String(), "-32602") || !strings.Contains(rr.Body.String(), "for tool concept_read; did you mean section?") {
		t.Errorf("wire: %.300s", rr.Body.String())
	}
}

// #2857: a key that equals a declared property once underscores and case are
// ignored is named; a far key still gets no hint.
func TestUnknownArgumentNamesTheDeclaredOneWithoutUnderscores(t *testing.T) {
	t.Parallel()
	s := newEraServer(t)
	tool := &Tool{Name: "probe", InputSchema: json.RawMessage(`{"type":"object","properties":{"dry_run":{},"with_hash":{},"concept_id":{}}}`)}
	for _, c := range []struct{ key, want string }{
		{"dryrun", "dry_run"},
		{"withhash", "with_hash"},
		{"conceptid", "concept_id"},
		{"DryRun", "dry_run"},
		{"concept__id", "concept_id"},
		{"zzzzz", ""},
	} {
		err := s.unknownArgumentsError(tool, json.RawMessage(`{"`+c.key+`":1}`))
		var je *jsonrpc.Error
		if !errors.As(err, &je) {
			t.Fatalf("%s: err = %v", c.key, err)
		}
		want := "unknown argument(s) " + c.key + " for tool probe"
		if c.want != "" {
			want += "; did you mean " + c.want + "?"
		}
		if !strings.HasSuffix(je.Message, want) || (c.want == "" && strings.Contains(je.Message, "did you mean")) {
			t.Errorf("%s: %q, want suffix %q", c.key, je.Message, want)
		}
	}
}

// #2857: two declared properties that fold to the same name are ambiguous, so
// a key folding onto both gets no hint.
func TestUnknownArgumentFoldingOntoTwoDeclaredGetsNoHint(t *testing.T) {
	t.Parallel()
	s := newEraServer(t)
	tool := &Tool{Name: "probe", InputSchema: json.RawMessage(`{"type":"object","properties":{"dry_run":{},"dryrun":{}}}`)}
	err := s.unknownArgumentsError(tool, json.RawMessage(`{"DryRun":1}`))
	var je *jsonrpc.Error
	if !errors.As(err, &je) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(je.Message, "did you mean") {
		t.Errorf("hinted: %q", je.Message)
	}
}

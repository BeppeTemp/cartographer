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
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

const ambiguousRefusal = "a key given twice in an object is refused"

// A repeated key is refused on every registered tool, whatever its values are.
func TestRepeatedKeyIsRefusedOnEveryTool(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}}}})
	for name, tool := range s.Tools() {
		var schema struct{ Properties map[string]any }
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(schema.Properties) == 0 {
			schema.Properties = map[string]any{"id": nil}
		}
		for prop := range schema.Properties {
			for _, value := range []string{`"a"`, `1`, `true`, `null`, `[]`, `{}`} {
				args := `{"` + prop + `":` + value + `,"` + prop + `":` + value + `}`
				res := s.callTool(ctx, name, json.RawMessage(args))
				if !res.IsError || !strings.Contains(res.Content[0].Text, ambiguousRefusal) {
					t.Errorf("%s: %s not refused: %+v", name, args, res)
				}
			}
		}
	}
}

func TestUnambiguousArguments(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]bool{
		`{}`:          true,
		`[1,{"a":1}]`: true,
		`{"id":"a","frontmatter":{"A":"x","a":"y","n":1e999,"m":{"id":1}}}`: true,
		`{"operations":[{"id":"x"},{"id":"y"}]}`:                            true,
		`{"operations":[{"frontmatter":{"A":1,"a":2}}]}`:                    true,
		`{"a":{"b":1},"c":{"b":1},"l":["x","x"]}`:                           true,
		`not json`:                                   true,
		`{"a":1,"a":1}`:                              false,
		`{"a":1,"\u0061":1}`:                         false,
		`{"a":1,"A":1}`:                              false,
		`{"A":1}`:                                    false,
		`{"frontmatter":{"a":1,"a":1}}`:              false,
		`{"frontmatter":{"l":[{"a":1,"a":1}]}}`:      false,
		`{"vars":{"a":1},"vars":{"b":1}}`:            false,
		`{"operations":[{"a":1,"a":1}]}`:             false,
		`{"operations":[{"A":1}]}`:                   false,
		`{"operations":[{"edits":[{"a":1,"a":1}]}]}`: false,
		`{"operations":[{"edits":[{"a":1,"A":1}]}]}`: false,
		`{"a":{"s":1,"ſ":1}}`:                        false,
		`{"a":{"b":{"c":[{"d":{"e":1,"e":1}}]}}}`:    false,
	} {
		if _, got := unambiguousArguments(json.RawMessage(args)); got != want {
			t.Errorf("%.80s: got %v, want %v", args, got, want)
		}
	}
}

type argumentFixture struct {
	t     *testing.T
	k     *kb.KB
	multi *MultiKBServer
	h     http.Handler
}

func newArgumentFixture(t *testing.T) argumentFixture {
	t.Helper()
	k := setupTestKB(t)
	for rel, content := range map[string]string{
		"manutenzione/index.md": "# Maintenance\n",
		"manutenzione/_map.md":  "---\ntype: Map\ntitle: Maintenance\nkind: map\n---\n",
	} {
		path := filepath.Join(k.DataRoot(), rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	multi := NewMultiKBServer("test")
	multi.MountKB("kb-x", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	other := setupTestKB(t)
	multi.MountKB("kb-y", func(s *Server) { RegisterKBTools(s, other, Deps{}) })
	if err := multi.EnableRoutedMount("test", func(*Server) {}); err != nil {
		t.Fatal(err)
	}
	rule := func(p auth.Permission) auth.Policy {
		p.KB = "kb-x"
		return auth.Policy{Permissions: []auth.Permission{p, {KB: "kb-y"}}}
	}
	store := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "limited", Policy: rule(auth.Permission{Maps: []string{"manutenzione"}})},
		{Token: "writer", Policy: rule(auth.Permission{Write: true, Maps: []string{"manutenzione"}})},
	})
	return argumentFixture{t: t, k: k, multi: multi, h: store.Middleware(multi.Handler())}
}

func (f argumentFixture) call(path, token, tool, args string) string {
	f.t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	f.h.ServeHTTP(rr, req)
	return rr.Body.String()
}

func (f argumentFixture) read(id string) *kb.ConceptData {
	f.t.Helper()
	c, err := f.k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// The rule holds on each HTTP endpoint, at every depth, and a refused call
// writes nothing. Stdio is in TestArgumentsWithoutRepetitionPass.
func TestRepeatedKeyIsRefusedOnEachEndpoint(t *testing.T) {
	t.Parallel()
	f := newArgumentFixture(t)
	const direct, routed = "/mcp?kb=kb-x", "/mcp/routed"
	before := f.read("manutenzione/test-runbook").ContentHash
	for name, c := range map[string][3]string{
		"argument":         {direct, "concept_read", `{"id":"manutenzione/test-runbook","id":"manutenzione/test-runbook"}`},
		"free-form data":   {direct, "concept_patch", `{"id":"manutenzione/test-runbook","if_match":"` + before + `","frontmatter":{"title":"A","title":"B"}}`},
		"operation":        {direct, "concept_batch", `{"operations":[{"op":"delete","id":"manutenzione/test-runbook","if_match":"` + before + `","if_match":"` + before + `"}]}`},
		"routed argument":  {routed, "concept_read", `{"kb":"kb-x","id":"manutenzione/test-runbook","id":"manutenzione/test-runbook"}`},
		"routed kb":        {routed, "concept_read", `{"kb":"kb-x","kb":"kb-x","id":"manutenzione/test-runbook"}`},
		"routed operation": {routed, "concept_batch", `{"kb":"kb-x","operations":[{"op":"delete","id":"manutenzione/test-runbook","id":"manutenzione/test-runbook"}]}`},
	} {
		if out := f.call(c[0], "writer", c[1], c[2]); !strings.Contains(out, ambiguousRefusal) {
			t.Errorf("%s: %.400s", name, out)
		}
	}
	if f.read("manutenzione/test-runbook").ContentHash != before {
		t.Error("the page changed")
	}
}

// A caller whose access is limited names the concept it reads.
func TestExactReadNeedsAnID(t *testing.T) {
	t.Parallel()
	f := newArgumentFixture(t)
	for tool, c := range map[string]struct{ args, id string }{
		"concept_read": {`{"id":""}`, "id"}, "concept_history": {`{}`, "id"}, "service_get": {`{"service_id":null}`, "service_id"},
		"asset_list": {`{"concept_id":""}`, "concept_id"}, "asset_read": {`{"path":"a.txt"}`, "concept_id"},
	} {
		out := f.call("/mcp?kb=kb-x", "limited", tool, c.args)
		if !strings.Contains(out, "forbidden: bad_arguments: ") || !strings.Contains(out, " "+c.id+" ") || !strings.Contains(out, `"isError":true`) {
			t.Errorf("%s %s: %.300s", tool, c.args, out)
		}
	}
}

// A call that repeats no key runs as sent on every transport: keys that differ
// only in case are two keys inside free-form data, and a large number stays
// exact.
func TestArgumentsWithoutRepetitionPass(t *testing.T) {
	t.Parallel()
	f := newArgumentFixture(t)
	write := func(id string) string {
		return `"id":"` + id + `","index_entry":true,"frontmatter":{"type":"Runbook","title":"T","Title":"U","big":9007199254740993},"body":"# Schema\nsee [t](test-runbook.md)\n"`
	}
	kept := func(id string) {
		t.Helper()
		if fm := f.read(id).FrontmatterRaw; !strings.Contains(fm, "9007199254740993") || !strings.Contains(fm, "Title:") {
			t.Errorf("%s: frontmatter %q", id, fm)
		}
	}
	for path, id := range map[string]string{"/mcp?kb=kb-x": "manutenzione/direct", "/mcp/routed": "manutenzione/routed"} {
		args := write(id)
		if path == "/mcp/routed" {
			args = `"kb":"kb-x",` + args
		}
		if out := f.call(path, "writer", "concept_write", "{"+args+"}"); strings.Contains(out, `"isError":true`) {
			t.Fatalf("%s: %s", path, out)
		}
		kept(id)
	}

	s := New("test")
	RegisterKBTools(s, f.k, Deps{})
	stdio := func(args string) string {
		resps := runStdioSession(t, func(r io.Reader, w io.Writer) error { return s.Run(r, w) }, []string{
			`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"concept_write","arguments":{` + args + `}}}`,
		})
		out, err := json.Marshal(resps[len(resps)-1])
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if out := stdio(write("manutenzione/stdio")); strings.Contains(out, `"isError":true`) {
		t.Fatalf("stdio: %s", out)
	}
	kept("manutenzione/stdio")
	if out := stdio(write("manutenzione/twice") + `,"body":null`); !strings.Contains(out, ambiguousRefusal) {
		t.Errorf("stdio: %s", out)
	}
}

// Import operations follow the same rule, when they are added and when the
// session is committed.
func TestImportOperationsWithARepeatedKeyAreRefused(t *testing.T) {
	t.Parallel()
	f := newArgumentFixture(t)
	op := `{"op":"write","id":"manutenzione/imported","body":"a","body":"a"}`
	out := f.call("/mcp?kb=kb-x", "writer", "import_session", `{"action":"add","session":"s","operations":[`+op+`]}`)
	if !strings.Contains(out, ambiguousRefusal) {
		t.Errorf("add: %.300s", out)
	}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "writer", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-x", Write: true}}}})
	f.k.AuthName = "kb-x"
	err := reauthorizeStaged(ctx, f.k, []importLiveOp{{raw: json.RawMessage(op)}})
	if err == nil || !strings.Contains(err.Error(), ambiguousRefusal) {
		t.Errorf("commit: %v", err)
	}
}

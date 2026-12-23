package mcpserver

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
)

// #2945: on the routed endpoint the target KB's denial comes before the
// argument checks, as on the endpoint of a single KB.
func TestRoutedDenialComesBeforeArgumentChecks(t *testing.T) {
	t.Parallel()
	l, err := audit.OpenWithOptions(filepath.Join(t.TempDir(), "audit.jsonl"), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })

	multi := NewMultiKBServer("test")
	for _, name := range []string{"kb-a", "kb-b"} {
		k := setupNamedTestKB(t, name)
		multi.MountKB(name, func(s *Server) {
			RegisterKBTools(s, k, Deps{})
			s.SetAuditLog(l)
			s.SetKBName(name)
		})
	}
	multi.MountKB("bare-kb", func(s *Server) { s.SetAuditLog(l); s.SetKBName("bare-kb") })
	skipped := NewSkippedKBs()
	skipped.Set(SkippedKB{Name: "kb-down", Reason: "clone failed"})
	multi.SetSkippedKBs(skipped)
	multi.SetKBAliases([]config.KBAlias{{From: "kb-old", To: "kb-a"}})
	if err := multi.EnableRoutedMount("test", func(s *Server) { s.SetRefusalAuditLog(l) }); err != nil {
		t.Fatal(err)
	}

	token := func(name string, write bool, maps ...string) auth.ScopedToken {
		p := auth.Policy{}
		for _, kb := range []string{"kb-a", "kb-b", "bare-kb", "kb-down"} {
			p.Permissions = append(p.Permissions, auth.Permission{KB: kb, Write: write, Maps: maps})
		}
		return auth.ScopedToken{Token: name, Principal: name, Policy: p}
	}
	h := auth.NewScopedTokenStore([]auth.ScopedToken{
		token("reader", false), token("writer", true), token("mapped", true, "other-map"), token("in-map", true, "manutenzione"),
	}).Middleware(multi.Handler())

	post := func(tok, path, tool, args string) Response {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		var resp Response
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v; %s", err, rr.Body.String())
		}
		return resp
	}
	answer := func(r Response) string {
		t.Helper()
		if r.Error != nil {
			if r.Error.Code != -32602 {
				t.Fatalf("code %d: %s", r.Error.Code, r.Error.Message)
			}
			return "-32602 " + r.Error.Message
		}
		res := decodeToolResult(t, r)
		if !res.IsError {
			return "OK"
		}
		return res.Content[0].Text
	}
	events := func() []audit.Entry {
		es, err := l.TailFunc(math.MaxInt32, nil)
		if err != nil {
			t.Fatal(err)
		}
		return es
	}

	const (
		unknown   = "-32602 invalid params: unknown argument(s) bodyy for tool concept_write"
		notObject = "-32602 invalid params: arguments of tool concept_write must be an object"
		readOnly  = "forbidden: read_only_token"
	)
	two := RoutedMountPath + "?kbs=kb-a,kb-b"
	bad := func(kb string) string { return `{` + kb + `"id":"manutenzione/x","bodyy":"y"}` }
	for _, c := range []struct {
		name, token, path, tool, args string
		want                          string // prefix
		kb                            string // KB of the audit pair
		// perKB: the endpoint of that KB answers the same call the same way.
		perKB bool
	}{
		{"read-only token", "reader", two, "concept_write", bad(`"kb":"kb-a",`), readOnly, "kb-a", true},
		{"read-only token, one-KB set", "reader", RoutedMountPath + "?kbs=kb-a", "concept_write", bad(""), readOnly, "kb-a", true},
		{"write token", "writer", two, "concept_write", bad(`"kb":"kb-a",`), unknown, "", false},
		{"map-scoped token", "mapped", two, "concept_write", bad(`"kb":"kb-a",`), "forbidden: bad_arguments: unknown argument(s) bodyy", "kb-a", true},
		{"map-scoped token, sound call in its map", "in-map", two, "concept_write", `{"kb":"kb-a","id":"manutenzione/x","frontmatter":{},"body":"b","bodyy":"y"}`, unknown, "", false},
		{"missing kb", "reader", two, "concept_write", bad(""), unknown, "", false},
		{"kb not a string", "reader", two, "concept_write", bad(`"kb":1,`), unknown, "", false},
		{"unknown kb", "reader", two, "concept_write", bad(`"kb":"nope",`), unknown, "", false},
		{"kb outside the set", "reader", two, "concept_write", bad(`"kb":"bare-kb",`), unknown, "", false},
		{"unavailable kb", "reader", RoutedMountPath, "concept_write", bad(`"kb":"kb-down",`), unknown, "", false},
		{"renamed kb", "reader", RoutedMountPath + "?kbs=kb-old,kb-b", "concept_write", bad(`"kb":"kb-old",`), readOnly, "kb-a", false},
		{"tool the KB lacks", "reader", RoutedMountPath, "concept_write", bad(`"kb":"bare-kb",`), unknown, "", false},
		{"not an object", "reader", two, "concept_write", `[1]`, notObject, "", false},
		{"not an object, every KB", "reader", RoutedMountPath, "concept_write", `"x"`, notObject, "", false},
		{"not an object, one-KB set, reader", "reader", RoutedMountPath + "?kbs=kb-a", "concept_write", `[1]`, readOnly, "kb-a", true},
		{"not an object, one-KB set, writer", "writer", RoutedMountPath + "?kbs=kb-a", "concept_write", `[1]`, "forbidden: bad_arguments: the arguments of tool concept_write", "kb-a", true},
	} {
		before := len(events())
		got := answer(post(c.token, c.path, c.tool, c.args))
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		all := events() // newest first
		added := all[:len(all)-before]
		if len(added) != 2 {
			t.Errorf("%s: %d audit events, want one denied pair: %+v", c.name, len(added), added)
		}
		for _, e := range added {
			if e.KB != c.kb || e.Phase == audit.PhaseCompletion && e.Outcome != audit.OutcomeUnauthorized {
				t.Errorf("%s: audit %+v, want a denial on KB %q", c.name, e, c.kb)
			}
		}
		if c.perKB {
			if single := answer(post(c.token, "/mcp/kb-a", c.tool, strings.Replace(c.args, `"kb":"kb-a",`, "", 1))); single != got {
				t.Errorf("%s: the KB's endpoint answers %q, routed %q", c.name, single, got)
			}
		}
	}
}

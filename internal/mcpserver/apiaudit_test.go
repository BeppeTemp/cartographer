package mcpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
)

// apiAuditHandler mounts the fixture KB with an audit sink on the KB's server
// and on the multi-KB server, the Atlas and /api/v1 both enabled.
func apiAuditHandler(t *testing.T, opts audit.Options) (http.Handler, *audit.Log, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	k := uiFixtureKB(t, "docs")
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "whole", Principal: "user", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}},
	})
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) {
		RegisterKBTools(s, k, Deps{})
		s.SetAuditLog(l)
		s.SetKBName("docs")
		s.SetTransport("http")
	})
	multi.SetAPIAuditLog(l)
	multi.EnableWeb(nil)
	multi.EnableAPI(APIConfig{MaxStreamsPerToken: 4, MaxStreams: 64})
	return ts.Middleware(multi.Handler()), l, path
}

// An HTTP read of either API leaves one attempt+completion pair with the
// principal, the KB, the route and the outcome, like a tool call.
func TestAPIAudit_ReadsAreRecorded(t *testing.T) {
	t.Parallel()
	h, _, path := apiAuditHandler(t, audit.Options{})
	cases := []struct {
		url, tool, kb, outcome string
		res                    map[string]string
	}{
		{UIAPIPrefix + "/kbs/docs/secrets", "GET " + UIAPIPrefix + "/kbs/{kb}/secrets", "docs", audit.OutcomeSuccess, nil},
		{APIPrefix + "/kbs/docs/concept?id=visible/alpha", "GET " + APIPrefix + "/kbs/{kb}/concept", "docs", audit.OutcomeSuccess, map[string]string{"id": "visible/alpha"}},
		{UIAPIPrefix + "/kbs/docs/concept?id=visible/nope", "GET " + UIAPIPrefix + "/kbs/{kb}/concept", "docs", audit.OutcomeApplicationErr, map[string]string{"id": "visible/nope"}},
		{UIAPIPrefix + "/kbs/docs/asset?id=visible/alpha&path=img/diagram.svg", "GET " + UIAPIPrefix + "/kbs/{kb}/asset", "docs", audit.OutcomeApplicationErr, map[string]string{"id": "visible/alpha", "path": "img/diagram.svg"}},
		{APIPrefix + "/kbs", "GET " + APIPrefix + "/kbs", "", audit.OutcomeSuccess, nil},
	}
	for _, c := range cases {
		before := len(auditEntries(t, path))
		rr := getUI(t, h, c.url, "whole")
		got := auditEntries(t, path)[before:]
		if len(got) != 2 {
			t.Fatalf("%s (status %d): %d audit entries, want an attempt and a completion", c.url, rr.Code, len(got))
		}
		at, done := got[0], got[1]
		if at.Phase != audit.PhaseAttempt || done.Phase != audit.PhaseCompletion || at.RequestID != done.RequestID {
			t.Fatalf("%s: not a pair: %+v / %+v", c.url, at, done)
		}
		if done.Tool != c.tool || done.KB != c.kb || done.PrincipalID != "user" || !done.ReadOnly || done.Transport != "http" {
			t.Errorf("%s: record %+v", c.url, done)
		}
		if done.Outcome != c.outcome {
			t.Errorf("%s: outcome %q, want %q (status %d)", c.url, done.Outcome, c.outcome, rr.Code)
		}
		if c.outcome == audit.OutcomeSuccess && done.ResultBytes != int64(rr.Body.Len()) {
			t.Errorf("%s: result_bytes %d, body %d", c.url, done.ResultBytes, rr.Body.Len())
		}
		for k, v := range c.res {
			if done.Resources[k] != v {
				t.Errorf("%s: resource %s=%q, want %q", c.url, k, done.Resources[k], v)
			}
		}
	}
}

// Free text and paging never enter the record: only allow-listed identifiers.
func TestAPIAudit_QueryTextIsNotRecorded(t *testing.T) {
	t.Parallel()
	h, _, path := apiAuditHandler(t, audit.Options{})
	getUI(t, h, APIPrefix+"/kbs/docs/search?q=hunter2&scope=visible&limit=3", "whole")
	for _, e := range auditEntries(t, path) {
		for k, v := range e.Resources {
			if k != "scope" || v != "visible" {
				t.Errorf("unexpected resource %s=%q", k, v)
			}
		}
	}
}

// A request that never reached a route (unknown path, hidden KB, a write
// method) records nothing: it read nothing.
func TestAPIAudit_UnroutedRequestsAreNotRecorded(t *testing.T) {
	t.Parallel()
	h, _, path := apiAuditHandler(t, audit.Options{})
	getUI(t, h, UIAPIPrefix+"/kbs/other/secrets", "whole")
	getUI(t, h, APIPrefix+"/nope", "whole")
	if n := len(auditEntries(t, path)); n != 0 {
		t.Fatalf("%d entries, want none", n)
	}
}

// In required mode a read the sink cannot record is refused before the
// handler runs, as a tool call is (AC-api-errors-keep-promise-3). Not parallel: FailAppendsForTest is global.
func TestAPIAudit_RequiredRefusesAnUnrecordedRead(t *testing.T) {
	h, _, _ := apiAuditHandler(t, audit.Options{Mode: "required"})
	restore := audit.FailAppendsForTest()
	defer restore()
	rr := getUI(t, h, UIAPIPrefix+"/kbs/docs/secrets", "whole")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503: %s", rr.Code, rr.Body.String())
	}
	var body apiErrorEnvelope
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body.Error.Code != uiCodeUnavailable {
		t.Fatalf("body %s, want code %q", rr.Body.String(), uiCodeUnavailable)
	}
}

// A route not tied to a KB is audited with no KB mounted at all (no routed
// view exists then), and in required mode refused when it cannot be recorded.
// Not parallel: FailAppendsForTest is global.
func TestAPIAudit_RoutesWithoutAKBAreAuditedWithNoKBMounted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{Mode: "required"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "whole", Principal: "user", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}},
	})
	multi := NewMultiKBServer("test")
	multi.SetAPIAuditLog(l)
	multi.EnableWeb(nil)
	h := ts.Middleware(multi.Handler())

	rr := getUI(t, h, UIAPIPrefix+"/whoami", "whole")
	got := auditEntries(t, path)
	if rr.Code != http.StatusOK || len(got) != 2 || got[1].Tool != "GET "+UIAPIPrefix+"/whoami" || got[1].Outcome != audit.OutcomeSuccess {
		t.Fatalf("status %d, entries %+v", rr.Code, got)
	}

	restore := audit.FailAppendsForTest()
	defer restore()
	if rr := getUI(t, h, UIAPIPrefix+"/whoami", "whole"); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("required mode, unrecordable read: status %d, want 503", rr.Code)
	}
}

// A handler that panics before writing is recorded as internal_error, never
// as a success, and the panic still reaches the server's recovery.
func TestAPIAudit_PanicIsRecordedAsInternalError(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	multi := NewMultiKBServer("test")
	multi.SetAPIAuditLog(l)
	rt := buildAPIRoutes([]apiRoute{{Pattern: "/boom", Tier: tierInternal}})[0]
	req := httptest.NewRequest(http.MethodGet, UIAPIPrefix+"/boom", nil)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		multi.auditAPIRead(httptest.NewRecorder(), req, UIAPIPrefix, &rt, []string{"boom"}, nil, func(http.ResponseWriter) {
			panic("handler failed")
		})
	}()
	got := auditEntries(t, path)
	if len(got) != 2 || got[1].Phase != audit.PhaseCompletion || got[1].Outcome != audit.OutcomeInternalErr {
		t.Fatalf("entries %+v, want a completion with internal_error", got)
	}
}

// The Atlas polls, and its reads are audited (D2512): the audit route shows
// tool calls by default, whatever the number of reads after them, and the
// reads only with api=1.
func TestUIAudit_APIReadsOnlyWithParameter(t *testing.T) {
	t.Parallel()
	l, err := audit.OpenWithOptions(filepath.Join(t.TempDir(), "audit.jsonl"), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	k := uiFixtureKB(t, "docs")
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{{Principal: "boss", Token: "admin", Policy: auth.Policy{Admin: true}}})
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) {
		RegisterKBTools(s, k, Deps{})
		s.SetAuditLog(l)
		s.SetKBName("docs")
	})
	multi.EnableWeb(nil)
	h := ts.Middleware(multi.Handler())

	var recWith func(i int, kbName, tool string, readOnly bool, outcome string)
	rec := func(i int, kbName, tool string) {
		t.Helper()
		recWith(i, kbName, tool, tool != "concept_read", audit.OutcomeSuccess)
	}
	recWith = func(i int, kbName, tool string, readOnly bool, outcome string) {
		t.Helper()
		_, err := l.AppendEvent(audit.Entry{
			RequestID: fmt.Sprintf("r%d", i), Phase: audit.PhaseCompletion, Outcome: outcome,
			Tool: tool, KB: kbName, PrincipalID: "someone", ReadOnly: readOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	const calls, reads = 10, 150
	for i := 0; i < calls; i++ {
		rec(i, "docs", "concept_read")
	}
	for i := 0; i < reads; i++ {
		rec(1000+i, "docs", "GET /api/ui/v1/kbs/{kb}/revision")
	}
	rec(5000, "", "GET /api/ui/v1/whoami")
	rec(5001, "", "HEAD /api/ui/v1/kbs")
	// An unknown tool call keeps the client's name and is not read-only: a
	// "GET x" name must not hide it. A failed API read shows too.
	recWith(6000, "docs", "GET x", false, audit.OutcomeUnknownTool)
	recWith(6001, "docs", "GET /api/ui/v1/kbs/{kb}/concept", true, audit.OutcomeApplicationErr)

	count := func(url string) (tools, apiReads int) {
		t.Helper()
		for _, raw := range decodeUI(t, getUI(t, h, url, "admin"))["entries"].([]interface{}) {
			tool := raw.(map[string]interface{})["tool"].(string)
			if strings.HasPrefix(tool, "GET ") || strings.HasPrefix(tool, "HEAD ") {
				apiReads++
			} else {
				tools++
			}
		}
		return
	}
	// By name the spoofed "GET x" and the failed read count as API rows, but
	// both must stay visible by default; no routine read does.
	if tools, reads := count(UIAPIPrefix + "/kbs/docs/audit"); tools != calls || reads != 2 {
		t.Fatalf("default audit = %d tool calls, %d API reads; want %d, 2", tools, reads, calls)
	}
	seen := map[string]bool{}
	for _, raw := range decodeUI(t, getUI(t, h, UIAPIPrefix+"/kbs/docs/audit", "admin"))["entries"].([]interface{}) {
		e := raw.(map[string]interface{})
		seen[e["tool"].(string)+"/"+e["outcome"].(string)] = true
	}
	if !seen["GET x/unknown_tool"] || !seen["GET /api/ui/v1/kbs/{kb}/concept/application_error"] || seen["GET /api/ui/v1/kbs/{kb}/revision/success"] {
		t.Fatalf("default audit rows = %v", seen)
	}
	if tools, got := count(UIAPIPrefix + "/kbs/docs/audit?api=1"); tools+got != 100 || got == 0 {
		t.Fatalf("api=1 audit = %d tool calls, %d API reads; want 100 rows with API reads", tools, got)
	}
}

package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

const relayPath = UIAPIPrefix + "/plugins/acme-page/call"

type relayFixture struct {
	h     http.Handler
	multi *MultiKBServer
	ran   map[string]*atomic.Int32
	audit string
	// The slow tool signals started, then waits for slowWait or for its context's
	// end, which it reports on stopped. A zero slowWait waits for the context only.
	started, stopped chan struct{}
	slowWait         time.Duration
	// emit is the body of the tool "emit", set by the stream tests.
	emit func(ctx context.Context, sink core.PageSink) (string, error)
	kb   *kb.KB // the KB mounted as kb-a
}

// relayTools registers, on kb-a, the tools the relay tests call: list (atlas,
// read-only), wr (writes), plain (read-only, no atlas), big, fail, and tools
// of other plugins.
func newRelayFixture(t *testing.T, ts *auth.TokenStore) *relayFixture {
	t.Helper()
	f := &relayFixture{ran: map[string]*atomic.Int32{}, started: make(chan struct{}, 1), stopped: make(chan struct{}, 1)}
	run := func(name, text string) PluginTool {
		c := &atomic.Int32{}
		f.ran[name] = c
		return PluginTool{Name: name, Description: "d", Params: json.RawMessage(`{"type":"object"}`),
			Run: func(ctx context.Context, args json.RawMessage, kb PluginKB) (string, error) {
				c.Add(1)
				return text, nil
			}}
	}
	mk := func(plugin string, pt PluginTool, atlas, writes bool) PluginTool {
		pt.Plugin, pt.Atlas, pt.Writes = plugin, atlas, writes
		return pt
	}
	failing := mk("acme-page", PluginTool{Name: "fail", Description: "d", Params: json.RawMessage(`{"type":"object"}`),
		Run: func(context.Context, json.RawMessage, PluginKB) (string, error) {
			return "", &relayErr{strings.Repeat("e", 5000)}
		}}, true, false)
	slow := mk("acme-page", PluginTool{Name: "slow", Description: "d", Params: json.RawMessage(`{"type":"object"}`),
		Run: func(ctx context.Context, _ json.RawMessage, _ PluginKB) (string, error) {
			f.started <- struct{}{}
			var answer <-chan time.Time
			if f.slowWait > 0 {
				answer = time.After(f.slowWait)
			}
			select {
			case <-answer:
				return "late", nil
			case <-ctx.Done():
				f.stopped <- struct{}{}
				return "", ctx.Err()
			}
		}}, true, false)
	emit := mk("acme-page", PluginTool{Name: "emit", Description: "d", Params: json.RawMessage(`{"type":"object"}`),
		Run: func(ctx context.Context, _ json.RawMessage, _ PluginKB) (string, error) {
			return f.emit(ctx, core.PageSinkFrom(ctx))
		}}, true, false)
	tools := []PluginTool{
		slow,
		emit,
		mk("acme-page", run("list", "the list"), true, false),
		mk("acme-page", run("wr", "wrote"), true, true),
		mk("acme-page", run("plain", "plain"), false, false),
		mk("acme-page", run("big", strings.Repeat("x", relayMaxResult+1)), true, false),
		failing,
		// served as acme_page_x: its plugin is "acme", whose served-name prefix is a prefix of acme-page's.
		mk("acme", run("page_x", "other"), true, false),
		mk("other", run("x", "other"), true, false),
	}
	multi := NewMultiKBServer("test")
	k := setupTestKB(t)
	f.kb = k
	f.audit = filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(f.audit, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	multi.MountKB("kb-a", func(s *Server) {
		s.SetAuditLog(l)
		RegisterKBTools(s, k, Deps{})
		RegisterPluginTools(s, k, tools)
	})
	multi.MountKB("kb-b", func(s *Server) { RegisterKBTools(s, setupTestKB(t), Deps{}) })
	multi.SetPluginPages([]*PluginPage{NewPluginPage(pagePlugin("acme-page", strings.Repeat("a", 64)))})
	multi.EnableWeb(nil)
	f.multi, f.h = multi, ts.Middleware(multi.Handler())
	return f
}

type relayErr struct{ s string }

func (e *relayErr) Error() string { return e.s }

type relayOpt func(*http.Request)

func without(h string) relayOpt { return func(r *http.Request) { r.Header.Del(h) } }
func with(h, v string) relayOpt { return func(r *http.Request) { r.Header.Set(h, v) } }

func (f *relayFixture) post(t *testing.T, path, token, body string, opts ...relayOpt) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Origin", "http://"+req.Host)
	req.Header.Set(RelayHeader, "1")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for _, o := range opts {
		o(req)
	}
	rr := httptest.NewRecorder()
	f.h.ServeHTTP(rr, req)
	return rr
}

func (f *relayFixture) call(t *testing.T, tool string, opts ...relayOpt) *httptest.ResponseRecorder {
	return f.post(t, relayPath, "", `{"kb":"kb-a","tool":"`+tool+`","args":{}}`, opts...)
}

func errCode(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	e, _ := decodeUI(t, rr)["error"].(map[string]interface{})
	c, _ := e["code"].(string)
	return c
}

func TestPluginRelay_CallsAnAtlasReadOnlyTool(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	rr := f.call(t, "list")
	if rr.Code != http.StatusOK || !strings.HasPrefix(fmt.Sprint(decodeUI(t, rr)["result"]), "the list") || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s %v", rr.Code, rr.Body, rr.Header())
	}
	if f.ran["list"].Load() != 1 {
		t.Fatal("the tool did not run once")
	}
	// The call is audited like an MCP call: an attempt and its completion.
	var n int
	for _, e := range auditEntries(t, f.audit) {
		if e.Tool == "acme_page_list" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("audit entries of the call = %d, want the pair", n)
	}
	// A tool that ran and failed is a 200 with an error, cut to 4 KiB.
	rr = f.call(t, "fail")
	body := decodeUI(t, rr)
	if msg, _ := body["error"].(string); rr.Code != http.StatusOK || len(msg) != relayMaxError {
		t.Errorf("failed tool: %d, error length %d", rr.Code, len(msg))
	}
}

// AC-second-round-fixes-3: where the doctor proposal is due, a plugin page gets
// its tool's result alone, plain and streamed, and claims no window.
func TestPluginRelay_NoDoctorProposalInThePagesResult(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	f.emit = emits("the end", nil, "part")
	if rr := f.call(t, "list"); decodeUI(t, rr)["result"] != "the list" {
		t.Errorf("plain answer: %s", rr.Body)
	}
	srv, _ := streamServer(t, f)
	_, _, last := readStream(t, send(t, srv, streamRequest(t, context.Background(), srv.URL, "emit")))
	if last["result"] != "the end" {
		t.Errorf("streamed answer: %v", last)
	}
	next := f.multi.set().servers["kb-a"].callTool(provisionedLocal(), "search", json.RawMessage(`{"query":"runbook"}`))
	if !nudged(next) {
		t.Errorf("the agent's next call got no proposal: %+v", next.Content)
	}
}

// slowRequest is a relay call of the slow tool to a real server, whose
// connection the server's read deadline and the client's abort act on.
func slowRequest(t *testing.T, ctx context.Context, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+relayPath, strings.NewReader(`{"kb":"kb-a","tool":"slow","args":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", url)
	req.Header.Set(RelayHeader, "1")
	req.Header.Set("Content-Type", "application/json")
	return req
}

// AC-plugin-page-cancel-10
func TestPluginRelay_ClientAbortCancelsTheToolContext(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	returned := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.h.ServeHTTP(w, r)
		close(returned)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := slowRequest(t, ctx, srv.URL)
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		if res, err := srv.Client().Do(req); err == nil {
			res.Body.Close()
		}
	}()
	wait := func(c <-chan struct{}, what string, d time.Duration) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(d):
			t.Fatal(what)
		}
	}
	wait(f.started, "the tool never started", 5*time.Second)
	cancel()
	wait(f.stopped, "the tool's context did not end", time.Second)
	wait(returned, "the handler did not return", 5*time.Second)
	wait(sent, "the client did not return", 5*time.Second)
	var n int
	var outcomes []string
	for _, e := range auditEntries(t, f.audit) {
		if e.Tool == "acme_page_slow" {
			n++
			if e.Outcome != "" {
				outcomes = append(outcomes, e.Outcome)
			}
		}
	}
	if n != 2 || len(outcomes) == 0 || outcomes[len(outcomes)-1] != audit.OutcomeApplicationErr {
		t.Errorf("audit: %d entries, outcomes %v, want the pair ending application_error", n, outcomes)
	}
}

// AC-plugin-page-cancel-11: net/http drops the read deadline once the body is
// read, so the server's ReadTimeout (60 s) does not cut a long call.
func TestPluginRelay_ALongCallIsNotCutByTheReadTimeout(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	f.slowWait = 700 * time.Millisecond
	srv := httptest.NewUnstartedServer(f.h)
	srv.Config.ReadTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()
	res, err := srv.Client().Do(slowRequest(t, context.Background(), srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"result":"late`) {
		t.Fatalf("%d %s %v", res.StatusCode, body, err)
	}
	if len(f.stopped) != 0 {
		t.Error("the tool's context was cancelled")
	}
}

// AC-plugin-page-calls-2
func TestPluginRelay_RefusesWritesAndNonAtlasTools(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	for _, tool := range []string{"wr", "plain"} {
		rr := f.call(t, tool)
		if rr.Code != http.StatusForbidden || errCode(t, rr) != codeNotAtlasCallable {
			t.Errorf("%s: %d %s", tool, rr.Code, rr.Body)
		}
		if f.ran[tool].Load() != 0 {
			t.Errorf("%s: its script ran", tool)
		}
	}
}

// AC-plugin-page-calls-3
func TestPluginRelay_CSRFDefences(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	cases := []struct {
		name string
		opt  relayOpt
		want int
	}{
		{"foreign origin", with("Origin", "http://evil.example"), 403},
		{"null origin", with("Origin", "null"), 403},
		{"no origin", without("Origin"), 403},
		{"no relay header", without(RelayHeader), 403},
		{"cross-site", with("Sec-Fetch-Site", "cross-site"), 403},
		{"same-site", with("Sec-Fetch-Site", "same-site"), 403},
		{"none", with("Sec-Fetch-Site", "none"), 403},
		{"same-origin", with("Sec-Fetch-Site", "same-origin"), 200},
		{"form", with("Content-Type", "application/x-www-form-urlencoded"), 415},
		{"text", with("Content-Type", "text/plain"), 415},
		{"multipart", with("Content-Type", "multipart/form-data; boundary=x"), 415},
		{"json with charset", with("Content-Type", "application/json; charset=utf-8"), 200},
	}
	for _, c := range cases {
		before := f.ran["list"].Load()
		rr := f.call(t, "list", c.opt)
		if rr.Code != c.want {
			t.Errorf("%s: %d %s", c.name, rr.Code, rr.Body)
		}
		if c.want != 200 && f.ran["list"].Load() != before {
			t.Errorf("%s: a tool ran", c.name)
		}
	}
	if rr := f.call(t, "list", without("Origin")); errCode(t, rr) != codeOriginNotAllowed {
		t.Errorf("code %q", errCode(t, rr))
	}
	if rr := f.call(t, "list", without(RelayHeader)); errCode(t, rr) != codeRelayHeader {
		t.Errorf("code %q", errCode(t, rr))
	}
}

// AC-plugin-page-calls-4
func TestPluginRelay_Caps(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	big := `{"kb":"kb-a","tool":"list","args":{"a":"` + strings.Repeat("x", relayMaxBody) + `"}}`
	if rr := f.post(t, relayPath, "", big); rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("big body: %d", rr.Code)
	}
	rr := f.call(t, "big")
	if rr.Code != http.StatusRequestEntityTooLarge || errCode(t, rr) != codeResultTooLarge {
		t.Errorf("big result: %d %s", rr.Code, rr.Body)
	}
	for name, body := range map[string]string{
		"args array":   `{"kb":"kb-a","tool":"list","args":[]}`,
		"args string":  `{"kb":"kb-a","tool":"list","args":"x"}`,
		"args null":    `{"kb":"kb-a","tool":"list","args":null}`,
		"unknown key":  `{"kb":"kb-a","tool":"list","extra":1}`,
		"not json":     `nope`,
		"no tool":      `{"kb":"kb-a"}`,
		"no kb":        `{"tool":"list"}`,
		"trailing doc": `{"kb":"kb-a","tool":"list"}{}`,
	} {
		if rr := f.post(t, relayPath, "", body); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rr.Code)
		}
	}
	if rr := f.post(t, relayPath, "", `{"kb":"kb-a","tool":"list"}`); rr.Code != http.StatusOK {
		t.Errorf("args omitted: %d", rr.Code)
	}
}

// AC-plugin-page-calls-5
func TestPluginRelay_OneNotFoundAndTokenKinds(t *testing.T) {
	t.Parallel()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "tok-admin", Policy: auth.Policy{Admin: true}},
		{Token: "tok-ro", Scopes: []auth.KBScope{{KB: "kb-a"}}},
		{Token: "tok-nogrant", Scopes: []auth.KBScope{{KB: "kb-b"}}},
		{Token: "tok-client", Scopes: []auth.KBScope{{KB: "kb-a"}}, Kind: auth.KindClient, ExpiresAt: time.Now().Add(time.Hour)},
		{Token: "tok-surveyor", Scopes: []auth.KBScope{{KB: "kb-a"}}, Kind: auth.KindSurveyor, ExpiresAt: time.Now().Add(time.Hour)},
		{Token: "tok-plugin", Scopes: []auth.KBScope{{KB: "kb-a"}}, Principal: auth.PluginPrefix + "acme-page/t1", Plugin: "acme-page"},
	})
	f := newRelayFixture(t, ts)
	body := func(kb, tool string) string { return `{"kb":"` + kb + `","tool":"` + tool + `"}` }
	var ref string
	for name, c := range map[string]struct{ path, kb, tool string }{
		"unknown tool":      {relayPath, "kb-a", "nope"},
		"another plugin":    {relayPath, "kb-a", "x"}, // served acme_page_x, registered by plugin acme
		"foreign served":    {relayPath, "kb-a", "other_x"},
		"no page":           {UIAPIPrefix + "/plugins/other/call", "kb-a", "x"},
		"unknown kb":        {relayPath, "nope", "list"},
		"a KB without tool": {relayPath, "kb-b", "list"},
	} {
		rr := f.post(t, c.path, "tok-admin", body(c.kb, c.tool))
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
		if ref == "" {
			ref = rr.Body.String()
		} else if rr.Body.String() != ref {
			t.Errorf("%s: body differs: %s", name, rr.Body)
		}
	}
	if f.ran["page_x"].Load() != 0 || f.ran["x"].Load() != 0 {
		t.Error("another plugin's tool ran")
	}
	// A token with no grant on the KB sees the same 404.
	if rr := f.post(t, relayPath, "tok-nogrant", body("kb-a", "list")); rr.Code != http.StatusNotFound || rr.Body.String() != ref {
		t.Errorf("no grant: %d %s", rr.Code, rr.Body)
	}
	// AC-plugin-page-calls-6: a read-only token calls a read-only atlas tool.
	if rr := f.post(t, relayPath, "tok-ro", body("kb-a", "list")); rr.Code != http.StatusOK {
		t.Errorf("read-only token: %d %s", rr.Code, rr.Body)
	}
	for _, tok := range []string{"tok-client", "tok-surveyor", "tok-plugin"} {
		rr := f.post(t, relayPath, tok, body("kb-a", "list"))
		if rr.Code != http.StatusForbidden || errCode(t, rr) != "wrong_token_kind" {
			t.Errorf("%s: %d %s", tok, rr.Code, rr.Body)
		}
	}
	if rr := f.post(t, relayPath, "", body("kb-a", "list")); rr.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rr.Code)
	}
}

// AC-plugin-page-calls-14: the relay reaches a plugin through its served page
// only, and does not use the page capability.
func TestPluginRelay_NeedsAServedPageNotACapability(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	// No capability was ever minted, and the call works.
	if rr := f.call(t, "list"); rr.Code != http.StatusOK {
		t.Fatalf("no capability: %d", rr.Code)
	}
	// A pin without atlas_page has no entry in pages: the same tool is unreachable.
	f.multi.SetPluginPages(nil)
	if rr := f.call(t, "list"); rr.Code != http.StatusNotFound {
		t.Fatalf("plugin without a served page: %d", rr.Code)
	}
}

func TestPluginRelay_MethodAndTable(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	rr := getUI(t, f.h, relayPath, "")
	if rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Allow") != "POST" {
		t.Errorf("GET: %d %v", rr.Code, rr.Header())
	}
	// Every other POST of the UI API keeps the read-only 405.
	other := f.post(t, UIAPIPrefix+"/kbs", "", `{}`)
	if other.Code != http.StatusMethodNotAllowed || other.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST /kbs: %d %v", other.Code, other.Header())
	}
	for _, r := range apiRoutes {
		if strings.Contains(r.Pattern, "/call") {
			t.Errorf("the relay is in the route table: %s", r.Pattern)
		}
	}
}

// AC-plugin-page-calls-9 is proven on the Atlas side, by web/src/test/pluginrelay.test.tsx (the relay
// sends the framed plugin and the open KB, and hands the page {id, result} or {id, error}).
func TestRelayAdmitsAnExplicitList(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		p    auth.Principal
		want bool
	}{
		{auth.Principal{}, true},
		{auth.Principal{Kind: auth.KindHuman}, true},
		{auth.LocalAdminPrincipal(), true},
		{auth.Principal{Kind: auth.KindClient}, false},
		{auth.Principal{Kind: auth.KindSurveyor}, false},
		{auth.Principal{Kind: "future"}, false},
		{auth.Principal{ID: auth.PluginPrefix + "acme/t1"}, false},
	} {
		if got := relayAdmits(c.p); got != c.want {
			t.Errorf("%+v: %v", c.p, got)
		}
	}
}

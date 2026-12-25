package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// uiFixtureKB builds a KB with a visible Map, a hidden Map, a backlink pair, a
// broken link and an expanded concept — everything the non-disclosure
// assertions need.
func uiFixtureKB(t *testing.T, authName string) *kb.KB {
	t.Helper()
	k := setupTestKB(t)
	k.AuthName = authName
	if err := k.CreateMap("visible", "Visible", "map", nil); err != nil {
		t.Fatal(err)
	}
	if err := k.CreateMap("hidden", "Hidden", "map", nil); err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(k.DataRoot(), rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("visible/alpha.md", "---\ntype: Runbook\ntitle: Alpha\nstatus: active\n---\nLinks [beta](beta.md), [secret](../hidden/secret.md) and [gone](nope.md).\n")
	write("visible/beta.md", "---\ntype: Note\ntitle: Beta\n---\nLinks back to [alpha](alpha.md).\n")
	write("visible/owner/index.md", "---\ntype: Note\ntitle: Owner\n---\nExpanded.\n")
	write("hidden/secret.md", "---\ntype: Runbook\ntitle: Secret\n---\nLinks [alpha](../visible/alpha.md).\n")
	return k
}

// newUIHandler mounts one KB under authName and wraps it in the token store,
// exactly as serve.go does.
func newUIHandler(t *testing.T, ts *auth.TokenStore, authName string) http.Handler {
	t.Helper()
	multi := NewMultiKBServer("test")
	k := uiFixtureKB(t, authName)
	multi.MountKB(authName, func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	// No static bundle: these tests are about the JSON API, which is useful
	// and testable without one.
	multi.EnableWeb(nil)
	return ts.Middleware(multi.Handler())
}

func getUI(t *testing.T, handler http.Handler, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func decodeUI(t *testing.T, rr *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON (%d): %s", rr.Code, rr.Body.String())
	}
	return out
}

func TestUIAPI_OpenModeServesEveryRoute(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	for _, path := range []string{
		UIAPIPrefix + "/kbs",
		UIAPIPrefix + "/kbs/docs/overview",
		UIAPIPrefix + "/kbs/docs/graph",
		UIAPIPrefix + "/kbs/docs/graph?scope=visible&limit=10",
		UIAPIPrefix + "/kbs/docs/concept?id=visible/alpha",
		UIAPIPrefix + "/kbs/docs/lint",
	} {
		rr := getUI(t, handler, path, "")
		if rr.Code != http.StatusOK {
			t.Errorf("%s: status %d, want 200: %s", path, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("%s: Content-Type %q", path, got)
		}
		if got := rr.Header().Get("Cache-Control"); !cacheControlOK(got) {
			t.Errorf("%s: Cache-Control %q, want no-store (or private, no-cache on a cached body)", path, got)
		}
		if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q", path, got)
		}
		if got := rr.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy %q", path, got)
		}
	}
}

func TestUIAPI_RequiresABearerTokenWhenAuthIsOn(t *testing.T) {
	t.Parallel()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "read-tok", Scopes: []auth.KBScope{{KB: "docs", Write: false}}},
	})
	handler := newUIHandler(t, ts, "docs")

	if rr := getUI(t, handler, UIAPIPrefix+"/kbs", ""); rr.Code != http.StatusUnauthorized {
		t.Errorf("no token: status %d, want 401", rr.Code)
	}
	if rr := getUI(t, handler, UIAPIPrefix+"/kbs", "wrong"); rr.Code != http.StatusUnauthorized {
		t.Errorf("invalid token: status %d, want 401", rr.Code)
	}
	if rr := getUI(t, handler, UIAPIPrefix+"/kbs", "read-tok"); rr.Code != http.StatusOK {
		t.Errorf("read token: status %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestUIAPI_IsReadOnly(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, UIAPIPrefix+"/kbs", nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want 405", method, rr.Code)
		}
		if got := rr.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s: Allow %q, want %q", method, got, "GET, HEAD")
		}
	}
}

func TestUIAPI_UnknownKBAndConceptReturn404NotForbidden(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	for _, path := range []string{
		UIAPIPrefix + "/kbs/nope/overview",
		UIAPIPrefix + "/kbs/docs/nope",
		UIAPIPrefix + "/kbs/docs/concept?id=visible/does-not-exist",
		UIAPIPrefix + "/unknown",
	} {
		rr := getUI(t, handler, path, "")
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, rr.Code)
		}
		body := decodeUI(t, rr)
		errObj, ok := body["error"].(map[string]interface{})
		if !ok || errObj["code"] != uiCodeNotFound {
			t.Errorf("%s: envelope = %v", path, body)
		}
	}
}

func TestUIAPI_MalformedParameters(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	for _, tc := range []struct{ path, field string }{
		{UIAPIPrefix + "/kbs/docs/graph?limit=abc", "limit"},
		{UIAPIPrefix + "/kbs/docs/search?q=x&limit=abc", "limit"},
		{UIAPIPrefix + "/kbs/docs/graph?scope=a/b", "scope"},
		// #1303: the limit is a positive integer on every route that takes one.
		{UIAPIPrefix + "/kbs/docs/search?q=a&limit=-1", "limit"},
		{UIAPIPrefix + "/kbs/docs/search?q=a&limit=0", "limit"},
		{UIAPIPrefix + "/kbs/docs/lint?limit=abc", "limit"},
		{UIAPIPrefix + "/kbs/docs/graph?limit=0", "limit"},
		{UIAPIPrefix + "/kbs/docs/changes?limit=-5", "limit"},
		{UIAPIPrefix + "/kbs/docs/work?limit=x", "limit"},
		{UIAPIPrefix + "/kbs/docs/history?id=a&limit=0", "limit"},
		{UIAPIPrefix + "/kbs/docs/sources?limit=0", "limit"},
		{UIAPIPrefix + "/kbs/docs/audit?limit=0", "limit"},
		{UIAPIPrefix + "/kbs/docs/concept", "id"},
	} {
		rr := getUI(t, handler, tc.path, "")
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400: %s", tc.path, rr.Code, rr.Body.String())
		}
		errObj := decodeUI(t, rr)["error"].(map[string]interface{})
		if errObj["code"] != uiCodeInvalidRequest || errObj["field"] != tc.field {
			t.Errorf("%s: envelope = %v, want field %q", tc.path, errObj, tc.field)
		}
	}
}

func TestUIAPI_GraphClampsAndScopes(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")

	body := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/graph?limit=999999", ""))
	if got := body["limit"].(float64); int(got) != kb.MaxGraphNodeLimit {
		t.Errorf("limit above the maximum should clamp to %d, got %v", kb.MaxGraphNodeLimit, got)
	}

	body = decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/graph?scope=visible", ""))
	for _, raw := range body["nodes"].([]interface{}) {
		node := raw.(map[string]interface{})
		if node["collection"] != "visible" {
			t.Errorf("scope=visible returned %v", node["id"])
		}
	}
	// The broken target is reported, never promoted to a node.
	broken := body["broken"].([]interface{})
	if len(broken) != 1 || broken[0].(map[string]interface{})["target"] != "visible/nope" {
		t.Errorf("broken targets = %v", broken)
	}
}

func TestUIAPI_ConceptCarriesBodyOutlineAndNeighbors(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	body := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/concept?id=visible/alpha", ""))

	if body["title"] != "Alpha" || body["collection"] != "visible" {
		t.Errorf("metadata = %v / %v", body["title"], body["collection"])
	}
	if !strings.Contains(body["body"].(string), "Links") {
		t.Errorf("body missing: %v", body["body"])
	}
	if body["content_hash"] == "" {
		t.Error("content_hash missing")
	}
	fm := body["frontmatter"].(map[string]interface{})
	if fm["type"] != "Runbook" || fm["status"] != "active" {
		t.Errorf("frontmatter = %v", fm)
	}
	outbound := body["outbound"].([]interface{})
	if len(outbound) != 2 || outbound[0] != "hidden/secret" || outbound[1] != "visible/beta" {
		t.Errorf("outbound = %v", outbound)
	}
	inbound := body["inbound"].([]interface{})
	if len(inbound) != 2 || inbound[0] != "hidden/secret" || inbound[1] != "visible/beta" {
		t.Errorf("inbound = %v", inbound)
	}
	// A link to a missing concept is not a neighbour: it is reported apart, so
	// the UI can explain it instead of rendering a chip that leads nowhere.
	broken := body["broken"].([]interface{})
	if len(broken) != 1 || broken[0] != "visible/nope" {
		t.Errorf("broken = %v", broken)
	}
}

// The panel reads both directions from one graph read (D241); a concept that
// links to itself is still not its own neighbour, and a broken link is still
// kept apart after the graph changed on disk.
func TestUIAPI_ConceptNeighborsFollowTheFiles(t *testing.T) {
	t.Parallel()
	multi := NewMultiKBServer("test")
	k := uiFixtureKB(t, "docs")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	handler := auth.NewTokenStore(nil).Middleware(multi.Handler())
	path := UIAPIPrefix + "/kbs/docs/concept?id=visible/beta"
	if got := decodeUI(t, getUI(t, handler, path, ""))["outbound"].([]interface{}); len(got) != 1 {
		t.Fatalf("outbound before = %v", got)
	}
	file := filepath.Join(k.DataRoot(), "visible", "beta.md")
	if err := os.WriteFile(file, []byte("---\ntype: Note\ntitle: Beta\n---\nSelf [me](beta.md), [gone](gone.md), [a](alpha.md).\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := decodeUI(t, getUI(t, handler, path, ""))
	if got := body["outbound"].([]interface{}); len(got) != 1 || got[0] != "visible/alpha" {
		t.Errorf("outbound = %v, want only visible/alpha", got)
	}
	if got := body["broken"].([]interface{}); len(got) != 1 || got[0] != "visible/gone" {
		t.Errorf("broken = %v", got)
	}
}

// restrictedUIHandler wires a token narrowed to the "visible" Map: the shape a
// UI must never be able to see past.
func restrictedUIHandler(t *testing.T) http.Handler {
	t.Helper()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "narrow", Policy: auth.Policy{Permissions: []auth.Permission{
			{KB: "docs", Maps: []string{"visible"}},
		}}},
	})
	return newUIHandler(t, ts, "docs")
}

func TestUIAPI_NarrowedTokenSeesNoHiddenConceptAnywhere(t *testing.T) {
	t.Parallel()
	handler := restrictedUIHandler(t)
	const hidden = "hidden/secret"

	// Not as a node, not as an edge endpoint.
	graph := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/graph", "narrow"))
	for _, raw := range graph["nodes"].([]interface{}) {
		if raw.(map[string]interface{})["id"] == hidden {
			t.Fatal("hidden concept returned as a node")
		}
	}
	for _, raw := range graph["edges"].([]interface{}) {
		e := raw.(map[string]interface{})
		if e["source"] == hidden || e["target"] == hidden {
			t.Fatalf("hidden concept returned as an edge endpoint: %v", e)
		}
	}
	// A link to it from a visible page is a broken link, as to a missing page
	// (TestDerivedViews_*): it is the visible page's own text, and tells the
	// reader nothing about whether the target exists.

	// Not in a neighbour list.
	concept := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/concept?id=visible/alpha", "narrow"))
	for _, list := range []string{"outbound", "inbound"} {
		for _, raw := range concept[list].([]interface{}) {
			if raw == hidden {
				t.Fatalf("hidden concept disclosed in %s", list)
			}
		}
	}

	// Reading it directly is a 404, never a 403: a 403 would confirm it exists.
	rr := getUI(t, handler, UIAPIPrefix+"/kbs/docs/concept?id="+hidden, "narrow")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("hidden concept: status %d, want 404", rr.Code)
	}

	// Not in a count, and not in a collection listing.
	overview := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/overview", "narrow"))
	for _, raw := range overview["collections"].([]interface{}) {
		if raw.(map[string]interface{})["name"] == "hidden" {
			t.Fatal("hidden collection listed")
		}
	}
	concepts := overview["concepts"].(map[string]interface{})
	if total := int(concepts["total"].(float64)); total != 3 {
		t.Errorf("total must count only visible concepts: got %d, want 3", total)
	}
	byType := concepts["by_type"].(map[string]interface{})
	if got, ok := byType["Runbook"]; ok && int(got.(float64)) != 1 {
		t.Errorf("by_type must exclude the hidden Runbook: got %v", got)
	}
	// The Atlas never read the overview's git block: it is not sent, to anyone.
	if _, ok := overview["git"]; ok {
		t.Error("the overview must carry no git block")
	}

	// Not in a lint finding.
	lintBody := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint", "narrow"))
	for _, raw := range lintBody["findings"].([]interface{}) {
		f := raw.(map[string]interface{})
		if strings.Contains(f["path"].(string), "hidden/") {
			t.Fatalf("lint disclosed a hidden concept: %v", f)
		}
	}
}

func TestUIAPI_NarrowedTokenSeesOnlyItsKB(t *testing.T) {
	t.Parallel()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "only-x", Scopes: []auth.KBScope{{KB: "kbx", Write: false}}},
	})
	multi := NewMultiKBServer("test")
	for _, name := range []string{"kbx", "kby"} {
		k := uiFixtureKB(t, name)
		multi.MountKB(name, func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	}
	multi.EnableWeb(nil)
	handler := ts.Middleware(multi.Handler())

	body := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs", "only-x"))
	kbs := body["kbs"].([]interface{})
	if len(kbs) != 1 || kbs[0].(map[string]interface{})["name"] != "kbx" {
		t.Fatalf("kb listing = %v", kbs)
	}
	// The other KB is not merely unlisted: it answers 404.
	if rr := getUI(t, handler, UIAPIPrefix+"/kbs/kby/overview", "only-x"); rr.Code != http.StatusNotFound {
		t.Errorf("invisible KB: status %d, want 404", rr.Code)
	}
}

// D947: a lint finding is a problem. The endpoint lists every finding with no
// severity, takes no floor, and counts them by check.
func TestUIAPI_LintListsEveryFindingWithNoSeverity(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	all := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint", ""))
	floored := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint?severity_min=error", ""))

	for _, gone := range []string{"by_severity", "severity_min"} {
		if _, ok := all[gone]; ok {
			t.Errorf("the lint endpoint still answers %s", gone)
		}
	}
	if floored["count"] != all["count"] {
		t.Errorf("a severity floor is gone, so it cannot narrow the list: %v vs %v", floored["count"], all["count"])
	}
	if int(all["count"].(float64)) != len(all["findings"].([]interface{})) {
		t.Errorf("count %v does not match the %d findings listed", all["count"], len(all["findings"].([]interface{})))
	}
	byCheck := 0
	for _, n := range all["by_check"].(map[string]interface{}) {
		byCheck += int(n.(float64))
	}
	if byCheck != int(all["count"].(float64)) {
		t.Errorf("by_check totals %d, count says %v", byCheck, all["count"])
	}
	for _, raw := range all["findings"].([]interface{}) {
		if _, ok := raw.(map[string]interface{})["severity"]; ok {
			t.Errorf("a finding carries a severity: %v", raw)
		}
	}
	// The broken link in the fixture is reported against its own concept.
	found := false
	for _, raw := range all["findings"].([]interface{}) {
		if raw.(map[string]interface{})["concept"] == "visible/alpha" {
			found = true
		}
	}
	if !found {
		t.Errorf("no finding mapped back to visible/alpha: %v", all["findings"])
	}
}

// The UI API must not shadow any endpoint that existed before it.
func TestUIAPI_DoesNotShadowExistingRoutes(t *testing.T) {
	t.Parallel()
	handler := newUIHandler(t, auth.NewTokenStore(nil), "docs")
	for _, tc := range []struct {
		path     string
		wantJSON string
		wantCode int
	}{
		{"/health", "status", http.StatusOK},
		{"/ready", "ready", http.StatusOK},
		{"/clients", "clients", http.StatusOK},
		{auth.WellKnownProtectedResourcePath, "resource", http.StatusOK},
	} {
		rr := getUI(t, handler, tc.path, "")
		if rr.Code != tc.wantCode {
			t.Errorf("%s: status %d, want %d", tc.path, rr.Code, tc.wantCode)
		}
		if !strings.Contains(rr.Body.String(), tc.wantJSON) {
			t.Errorf("%s: body does not look like its own endpoint: %s", tc.path, rr.Body.String())
		}
	}
	// A KB is reachable through /mcp/<name> exactly as before.
	req := httptest.NewRequest(http.MethodPost, "/mcp/docs", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("/mcp/docs: status %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// With the UI off, its paths are indistinguishable from any other unknown
// path: web.enabled: false has to restore the previous HTTP surface exactly.
func TestUIAPI_AbsentWhenTheWebSurfaceIsDisabled(t *testing.T) {
	t.Parallel()
	multi := NewMultiKBServer("test")
	k := uiFixtureKB(t, "docs")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	handler := auth.NewTokenStore(nil).Middleware(multi.Handler())

	for _, path := range []string{UIAPIPrefix + "/kbs", UIAPIPrefix + "/kbs/docs/overview", "/ui/", "/ui", "/"} {
		rr := getUI(t, handler, path, "")
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s with the UI disabled: status %d, want 404", path, rr.Code)
		}
	}
	// Everything that existed before still answers.
	if rr := getUI(t, handler, "/health", ""); rr.Code != http.StatusOK {
		t.Errorf("/health: status %d, want 200", rr.Code)
	}
}

// TestUIFindingConcept: only a concept file names a concept. A map's own
// index.md, log.md or descriptor is not one, and attributing its finding to a
// concept named after the map sent the Health panel to a node that does not
// exist (D228).
func TestUIFindingConcept(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"infra/gateway.md":       "infra/gateway",
		"infra/cluster/index.md": "infra/cluster",
		"infra/cluster/nodes.md": "infra/cluster/nodes",
		`infra\dns.md`:           "infra/dns",
		"infra/index.md":         "",
		"infra/log.md":           "",
		"infra/_map.md":          "",
		"infra/_archive.md":      "",
		"index.md":               "",
		"infra":                  "",
		"infra/cluster/a.png":    "",
	}
	for path, want := range cases {
		if got := uiFindingConcept(path); got != want {
			t.Errorf("uiFindingConcept(%q) = %q, want %q", path, got, want)
		}
	}
}

// Structural lint checks read the whole graph (D243): a link_to_retired on a
// visible page counts and names the hidden concepts that link it. A narrowed
// principal gets none of them; one that sees the whole KB gets them all.
func TestUIAPI_LintHidesWholeGraphChecksFromANarrowedToken(t *testing.T) {
	t.Parallel()
	k := uiFixtureKB(t, "docs")
	for rel, body := range map[string]string{
		"visible/old.md":  "---\ntype: Note\ntitle: Old\nstatus: deprecated\n---\nRetired.\n",
		"hidden/x1.md":    "---\ntype: Note\n---\nSee [old](../visible/old.md).\n",
		"hidden/x2.md":    "---\ntype: Note\n---\nSee [old](../visible/old.md).\n",
		"visible/beta.md": "---\ntype: Note\ntitle: Beta\n---\nLinks back to [alpha](alpha.md) and [hub](hub.md).\n",
	} {
		if err := os.WriteFile(filepath.Join(k.DataRoot(), filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "narrow", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"visible"}}}}},
		{Token: "whole", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}},
	})
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	handler := ts.Middleware(multi.Handler())

	whole := getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint", "whole").Body.String()
	if !strings.Contains(whole, `"link_to_retired"`) || !strings.Contains(whole, "hidden/x1") {
		t.Fatalf("a whole-KB reader should see the retired link: %s", whole)
	}
	narrow := getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint", "narrow").Body.String()
	if strings.Contains(narrow, "hidden/x") || strings.Contains(narrow, "link_to_retired") {
		t.Fatalf("a narrowed reader learns about hidden concepts: %s", narrow)
	}
}

// AC-type-spellings-7: the spellings value_case_variant counts are KB-wide, so
// a narrowed reader gets neither the finding nor a hidden page's spelling.
func TestUIAPI_LintTypeVariantHiddenFromANarrowedToken(t *testing.T) {
	t.Parallel()
	k := uiFixtureKB(t, "docs")
	for rel, body := range map[string]string{
		"hidden/r1.md":  "---\ntype: Runbook\ntitle: R1\n---\nOne.\n",
		"hidden/r2.md":  "---\ntype: Runbook\ntitle: R2\n---\nTwo.\n",
		"visible/r3.md": "---\ntype: runbook\ntitle: R3\n---\nThree.\n",
	} {
		if err := os.WriteFile(filepath.Join(k.DataRoot(), filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "narrow", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"visible"}}}}},
		{Token: "whole", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}},
	})
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	handler := ts.Middleware(multi.Handler())

	whole := getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint", "whole").Body.String()
	if !strings.Contains(whole, `"value_case_variant"`) || !strings.Contains(whole, "Runbook") {
		t.Fatalf("a whole-KB reader should see the type variant: %s", whole)
	}
	narrow := getUI(t, handler, UIAPIPrefix+"/kbs/docs/lint", "narrow").Body.String()
	if strings.Contains(narrow, "value_case_variant") || strings.Contains(narrow, "Runbook") {
		t.Fatalf("a narrowed reader learns about hidden spellings: %s", narrow)
	}
}

// #2710: a hand-made folder with a reserved name is not a Map in the Atlas
// either, as in map_list.
func TestUIAPI_OverviewSkipsAReservedNameFolder(t *testing.T) {
	t.Parallel()
	multi := NewMultiKBServer("test")
	k := uiFixtureKB(t, "docs")
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "services"), 0o755); err != nil {
		t.Fatal(err)
	}
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	handler := auth.NewTokenStore(nil).Middleware(multi.Handler())
	overview := decodeUI(t, getUI(t, handler, UIAPIPrefix+"/kbs/docs/overview", ""))
	seen := 0
	for _, raw := range overview["collections"].([]interface{}) {
		switch raw.(map[string]interface{})["name"] {
		case "services":
			t.Fatal("reserved-name folder listed as a collection")
		case "visible":
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("visible collection not listed: %v", overview["collections"])
	}
}

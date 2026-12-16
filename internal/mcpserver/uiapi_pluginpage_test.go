package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func pagePlugin(name, digest string) *core.Plugin {
	return &core.Plugin{
		Manifest: core.Manifest{Name: name, Version: "1.0.0", DisplayName: "Page " + name, Description: "A page."},
		Digest:   digest,
		Contributions: map[string][]core.Contribution{"page": {{Point: "page", Kind: "page", Name: "page", Files: []contract.ArtifactFile{
			{Path: "index.html", Content: []byte("<!doctype html><script src=app.js></script>")},
			{Path: "app.js", Content: []byte("1")},
		}}}},
	}
}

func pageHandler(t *testing.T, ts *auth.TokenStore) (http.Handler, *MultiKBServer) {
	t.Helper()
	multi := NewMultiKBServer("test")
	k := setupTestKB(t)
	multi.MountKB("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.SetPluginPages([]*PluginPage{NewPluginPage(pagePlugin("acme-page", strings.Repeat("a", 64)))})
	multi.EnableWeb(nil)
	return ts.Middleware(multi.Handler()), multi
}

func pageURL(t *testing.T, h http.Handler, token string) string {
	t.Helper()
	rr := getUI(t, h, UIAPIPrefix+"/plugins/acme-page/page", token)
	if rr.Code != http.StatusOK {
		t.Fatalf("mint: %d %s", rr.Code, rr.Body)
	}
	u, _ := decodeUI(t, rr)["url"].(string)
	if !strings.HasPrefix(u, PluginPagePrefix) || !strings.HasSuffix(u, "/index.html") {
		t.Fatalf("url %q", u)
	}
	return u
}

func TestPluginPage_FilesAreServedSandboxed(t *testing.T) {
	t.Parallel()
	h, _ := pageHandler(t, auth.NewTokenStore(nil))
	u := pageURL(t, h, "")
	for _, file := range []string{"index.html", "app.js"} {
		rr := getUI(t, h, strings.TrimSuffix(u, "index.html")+file, "")
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: %d", file, rr.Code)
		}
		csp := rr.Header().Get("Content-Security-Policy")
		if csp != pageCSP || !strings.HasPrefix(csp, "sandbox allow-scripts;") || strings.Contains(csp, "allow-same-origin") ||
			!strings.Contains(csp, "connect-src 'none'") {
			t.Errorf("%s: CSP %q", file, csp)
		}
		if rr.Header().Get("X-Content-Type-Options") != "nosniff" || rr.Header().Get("Referrer-Policy") != "no-referrer" ||
			rr.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers %v", file, rr.Header())
		}
	}
	// Static files only: no method but GET and HEAD.
	post := httptest.NewRecorder()
	h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, u, strings.NewReader("{}")))
	if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Content-Security-Policy") != pageCSP {
		t.Errorf("POST: %d", post.Code)
	}
	if ct := getUI(t, h, u, "").Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("content type %q", ct)
	}
	// A path the page does not hold, and one the family would not serve, are 404 with the same CSP.
	for _, file := range []string{"missing.js", "../index.html"} {
		rr := getUI(t, h, strings.TrimSuffix(u, "index.html")+file, "")
		if rr.Code != http.StatusNotFound || rr.Header().Get("Content-Security-Policy") != pageCSP {
			t.Errorf("%s: %d %q", file, rr.Code, rr.Header().Get("Content-Security-Policy"))
		}
	}
}

// The page path is public (the iframe cannot carry the bearer), so the
// capability is the check: tampered, expired, other digest and other plugin
// are all 404.
func TestPluginPage_CapabilityIsTheCheck(t *testing.T) {
	t.Parallel()
	_, multi := pageHandler(t, auth.NewTokenStore(nil))
	pp := &multi.pages
	now := time.Now()
	good := pp.mint("acme-page", strings.Repeat("a", 64), now.Add(time.Minute))
	if pp.open(good, now) == nil {
		t.Fatal("a fresh capability does not open")
	}
	b64, sig, _ := strings.Cut(good, ".")
	for name, c := range map[string]string{
		"tampered signature": b64 + "." + strings.Repeat("A", len(sig)),
		"no signature":       b64,
		"expired":            pp.mint("acme-page", strings.Repeat("a", 64), now.Add(-time.Second)),
		"other digest":       pp.mint("acme-page", strings.Repeat("b", 64), now.Add(time.Minute)),
		"other plugin":       pp.mint("nope", strings.Repeat("a", 64), now.Add(time.Minute)),
		"foreign key":        (&pluginPages{pages: pp.pages}).mint("acme-page", strings.Repeat("a", 64), now.Add(time.Minute)),
	} {
		if pp.open(c, now) != nil {
			t.Errorf("%s: opens", name)
		}
	}
}

// With auth on, minting needs a token; the page files do not (the capability).
func TestPluginPage_MintNeedsAToken(t *testing.T) {
	t.Parallel()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: "tok-a", Scopes: []auth.KBScope{{KB: "kb-a"}}}})
	h, _ := pageHandler(t, ts)
	if rr := getUI(t, h, UIAPIPrefix+"/plugins/acme-page/page", ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rr.Code)
	}
	if rr := getUI(t, h, UIAPIPrefix+"/plugins/other/page", "tok-a"); rr.Code != http.StatusNotFound {
		t.Fatalf("a plugin without a page: %d", rr.Code)
	}
	if rr := getUI(t, h, pageURL(t, h, "tok-a"), ""); rr.Code != http.StatusOK {
		t.Fatalf("file without a token: %d", rr.Code)
	}
	ext := decodeUI(t, getUI(t, h, UIAPIPrefix+"/extensions", "tok-a"))
	if pages, _ := ext["pages"].([]interface{}); len(pages) != 1 || pages[0].(map[string]interface{})["plugin"] != "acme-page" {
		t.Errorf("extensions pages = %v", ext["pages"])
	}
}

package auth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const (
	rmDoc   = WellKnownProtectedResourcePath
	rmPlain = `Bearer realm="cartographer"`
)

func rmStore(t *testing.T, scopes ...string) *TokenStore {
	t.Helper()
	ts, _ := mwStore(t)
	return ts.SetResourceMetadata(&ResourceMetadata{
		PublicURL:            "https://kb.example.com",
		AuthorizationServers: []string{"https://login.example.com/realms/staff"},
		Scopes:               scopes,
	})
}

func rmPointer(path string) string {
	return rmPlain + `, resource_metadata="https://kb.example.com` + rmDoc + path + `"`
}

func TestResourceMetadata_Document(t *testing.T) {
	ts := rmStore(t, "openid", "profile")
	body := func(path string) string {
		return `{"resource":"https://kb.example.com` + path + `","authorization_servers":["https://login.example.com/realms/staff"],"bearer_methods_supported":["header"],"scopes_supported":["openid","profile"]}` + "\n"
	}
	long := strings.Repeat("a", 128)
	cases := []struct {
		method, path string
		code         int
		body         string
	}{
		{"GET", rmDoc, 200, body("")},
		{"HEAD", rmDoc, 200, body("")},
		{"GET", rmDoc + "/mcp", 200, body("/mcp")},
		{"GET", rmDoc + "/mcp/routed", 200, body("/mcp/routed")},
		{"HEAD", rmDoc + "/mcp/kb-a", 200, body("/mcp/kb-a")},
		{"GET", rmDoc + "/mcp/" + long, 200, body("/mcp/" + long)},
		{"GET", rmDoc + "/mcp/" + long + "a", 404, "not found\n"},
		{"GET", rmDoc + "/", 404, "not found\n"},
		{"GET", rmDoc + "/mcp/", 404, "not found\n"},
		{"GET", rmDoc + "/mcp/a/b", 404, "not found\n"},
		{"GET", rmDoc + "/other", 404, "not found\n"},
		{"POST", rmDoc, 405, "method not allowed\n"},
		{"DELETE", rmDoc + "/mcp/routed", 405, "method not allowed\n"},
		{"OPTIONS", rmDoc + "/nope", 405, "method not allowed\n"},
	}
	badBearers(ts, "/mcp", mwPeer, DefaultRateLimitFailures, "lock")
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil); r.code != 429 {
		t.Fatalf("the peer is not locked: %d", r.code)
	}
	for _, c := range cases {
		for _, peer := range []string{"198.51.100.30:1", mwPeer} {
			for _, token := range []string{"", "wrong", "valid-token"} {
				r := mwDo(ts, c.method, c.path, peer, token, nil)
				if r.code != c.code || r.body != c.body {
					t.Errorf("%s %s peer %s token %q = %d %q, want %d %q", c.method, c.path, peer, token, r.code, r.body, c.code, c.body)
				}
				if c.code == 405 && r.hdr.Get("Allow") != "GET, HEAD" {
					t.Errorf("%s %s: Allow %q", c.method, c.path, r.hdr.Get("Allow"))
				}
				if c.code == 200 && (r.hdr.Get("Content-Type") != "application/json" || r.hdr.Get("Cache-Control") != "no-cache" || r.hdr.Get("X-Content-Type-Options") != "nosniff") {
					t.Errorf("%s %s: headers %v", c.method, c.path, r.hdr)
				}
			}
		}
	}
	if r := mwDo(ts, "GET", rmDoc+"X", "198.51.100.30:1", "", nil); r.code != 401 {
		t.Errorf("a longer name is answered here: %d", r.code)
	}
	badBearers(ts, rmDoc, "198.51.100.31:1", 3*DefaultRateLimitFailures, "doc")
	if r := mwDo(ts, "POST", "/mcp", "198.51.100.31:1", "valid-token", nil); r.code != 200 {
		t.Errorf("wrong tokens sent to the document locked the peer: %d", r.code)
	}
	if r := mwDo(rmStore(t), "GET", rmDoc, mwPeer, "", nil); strings.Contains(r.body, "scopes_supported") {
		t.Errorf("empty scopes are published: %s", r.body)
	}
}

// AC-sso-metadata-3: with the section, a token the server does not know is
// still a 401. AC-sso-metadata-4: a KB that exists and one that does not get
// the same answer apart from the name.
func TestResourceMetadata_Challenge(t *testing.T) {
	for _, scopes := range [][]string{nil, {"openid", "profile"}} {
		ts := rmStore(t, scopes...)
		suffix := ""
		if scopes != nil {
			suffix = `, scope="openid profile"`
		}
		for target, path := range map[string]string{
			"/mcp": "/mcp", "/mcp/routed": "/mcp/routed", "/mcp/kb-a": "/mcp/kb-a",
			"/mcp/no-such-kb": "/mcp/no-such-kb", "/mcp/routed?kbs=kb-a": "/mcp/routed",
		} {
			for _, method := range []string{"GET", "POST"} {
				for _, token := range []string{"", "a-provider-token", "expired-token"} {
					r := mwDo(ts, method, target, mwPeer, token, nil)
					if got := r.hdr.Get("WWW-Authenticate"); r.code != 401 || got != rmPointer(path)+suffix {
						t.Errorf("%s %s token %q = %d %q", method, target, token, r.code, got)
					}
				}
			}
		}
		for _, path := range []string{"/api/ui/v1/kbs", "/ready", "/mcp/", "/mcp/routed/", "/mcp/a/b"} {
			r := mwDo(ts, "GET", path, mwPeer, "", nil)
			if got := r.hdr.Get("WWW-Authenticate"); r.code != 401 || got != rmPlain {
				t.Errorf("%s = %d %q", path, r.code, got)
			}
			want := "unauthorized\n"
			if strings.HasPrefix(path, "/api/") {
				want = `{"error":{"code":"unauthorized","message":"unauthorized"}}` + "\n"
			}
			if r.body != want {
				t.Errorf("%s body %q", path, r.body)
			}
		}
	}

	ts := rmStore(t)
	badBearers(ts, "/mcp", mwPeer, DefaultRateLimitFailures, "lock")
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "", nil); r.code != 429 || r.hdr.Get("WWW-Authenticate") != "" {
		t.Errorf("429 = %d %q", r.code, r.hdr.Get("WWW-Authenticate"))
	}

	trusted, err := ParseTrustedAddresses([]string{"198.51.100.20/32"})
	if err != nil {
		t.Fatal(err)
	}
	proxied := NewScopedTokenStore([]ScopedToken{{Token: "proxy-token", Principal: "proxy", Proxy: true}}).
		SetProxy(&ProxyConfig{Trusted: trusted, UserHeader: "X-User", RequireUser: true}).RequireAuth().
		SetResourceMetadata(rmStore(t).ResourceMetadataConfig())
	if r := mwDo(proxied, "POST", "/mcp/routed", mwPeer, "proxy-token", nil); r.code != 401 || r.hdr.Get("WWW-Authenticate") != rmPointer("/mcp/routed") {
		t.Errorf("require_user = %d %q", r.code, r.hdr.Get("WWW-Authenticate"))
	}
	r := mwDo(proxied, "POST", "/mcp/routed", mwPeer, "proxy-token", map[string]string{"X-User": "user"})
	if r.code != 403 || r.hdr.Get("WWW-Authenticate") != "" {
		t.Errorf("a person with nothing = %d %q", r.code, r.hdr.Get("WWW-Authenticate"))
	}
}

func TestResourceMetadata_IgnoresTheRequest(t *testing.T) {
	ts := rmStore(t, "openid")
	forged := map[string]string{"X-Forwarded-Proto": "http", "X-Forwarded-Host": "other.example.com"}
	for _, path := range []string{rmDoc, rmDoc + "/mcp/routed", "/mcp/routed"} {
		a := mwDo(ts, "GET", path, mwPeer, "", nil)
		b := mwDo(ts, "GET", "http://other.example.com"+path, mwPeer, "", forged)
		if a.body != b.body || a.hdr.Get("WWW-Authenticate") != b.hdr.Get("WWW-Authenticate") {
			t.Errorf("%s follows the request: %q %q", path, b.body, b.hdr.Get("WWW-Authenticate"))
		}
	}
	for _, name := range []string{"a%22b", "a%0Ab", "a%2Fb"} {
		if r := mwDo(ts, "GET", rmDoc+"/mcp/"+name, mwPeer, "", nil); r.code != 404 || r.body != "not found\n" {
			t.Errorf("document of %s = %d %q", name, r.code, r.body)
		}
		if r := mwDo(ts, "GET", "/mcp/"+name, mwPeer, "", nil); r.hdr.Get("WWW-Authenticate") != rmPlain {
			t.Errorf("challenge of %s = %q", name, r.hdr.Get("WWW-Authenticate"))
		}
	}
}

// AC-sso-metadata-2: a client that follows the header, or builds the path form,
// gets a document whose resource is the address it called without the query.
func TestResourceMetadata_FoundByAClient(t *testing.T) {
	ts := rmStore(t)
	fetch := func(address string) string {
		t.Helper()
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct{ Resource string }
		if err := json.Unmarshal([]byte(mwDo(ts, http.MethodGet, u.Path, mwPeer, "", nil).body), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Resource
	}
	for _, called := range []string{"/mcp", "/mcp/routed", "/mcp/routed?kbs=kb-a"} {
		path, _, _ := strings.Cut(called, "?")
		want := "https://kb.example.com" + path
		header := mwDo(ts, "POST", called, mwPeer, "", nil).hdr.Get("WWW-Authenticate")
		m := regexp.MustCompile(`resource_metadata="([^"]*)"`).FindStringSubmatch(header)
		if m == nil {
			t.Fatalf("no pointer in %q", header)
		}
		if got := fetch(m[1]); got != want {
			t.Errorf("by header %s: resource %q", called, got)
		}
		if got := fetch("https://kb.example.com" + rmDoc + path); got != want {
			t.Errorf("by path %s: resource %q", called, got)
		}
	}
	if got := fetch("https://kb.example.com" + rmDoc); got != "https://kb.example.com" {
		t.Errorf("root form: %q", got)
	}
}

// AC-sso-metadata-3: without the section nothing changes.
func TestResourceMetadata_OffIsToday(t *testing.T) {
	ts := rmStore(t).SetResourceMetadata(nil)
	for _, path := range []string{"/mcp", "/mcp/routed", rmDoc + "/mcp/routed"} {
		r := mwDo(ts, "GET", path, mwPeer, "", nil)
		if r.code != 401 || r.body != "unauthorized\n" || r.hdr.Get("WWW-Authenticate") != rmPlain {
			t.Errorf("%s = %d %q %q", path, r.code, r.body, r.hdr.Get("WWW-Authenticate"))
		}
	}
}

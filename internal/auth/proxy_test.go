package auth

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func proxyStore(t *testing.T, tokenPolicy Policy, proxyTok bool) *TokenStore {
	t.Helper()
	trusted, err := ParseTrustedAddresses([]string{"192.0.2.0/24", "2001:db8::1", "127.0.0.1/32"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ProxyConfig{
		Trusted: trusted, UserHeader: "X-User", GroupsHeader: "X-Groups",
		GroupPolicies: map[string]Policy{
			"staff": {Permissions: []Permission{{KB: "kb-a", Write: true}}},
			"other": {Permissions: []Permission{{KB: "kb-b", Write: true}}},
		},
	}
	return NewScopedTokenStore([]ScopedToken{{Token: "proxy-tok", Principal: "sso", Policy: tokenPolicy, Proxy: proxyTok}}).SetProxy(cfg).RequireAuth()
}

func doProxy(store *TokenStore, peer string, hdr map[string]string) (int, Principal) {
	var got Principal
	h := store.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = PrincipalFromContext(r.Context())
	}))
	req := httptest.NewRequest("POST", "/mcp", nil)
	req.RemoteAddr = peer
	req.Header.Set("Authorization", "Bearer proxy-tok")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, got
}

func TestProxyIdentity(t *testing.T) {
	rw := Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}
	ro := Policy{Permissions: []Permission{{KB: "kb-a"}}}
	long := strings.Repeat("x", 129)
	many := strings.TrimSuffix(strings.Repeat("g,", 65), ",")
	cases := []struct {
		name     string
		policy   Policy
		proxyTok bool
		peer     string
		hdr      map[string]string
		code     int
		id       string // expected principal id
		write    bool
	}{
		{"trusted peer, proxy token", rw, true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "user:alice", true},
		{"ipv6 peer", rw, true, "[2001:db8::1]:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "user:alice", true},
		{"ipv4-mapped peer", rw, true, "[::ffff:127.0.0.1]:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "user:alice", true},
		{"untrusted peer ignores header", rw, true, "198.51.100.1:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "sso", true},
		{"not a proxy token ignores header", rw, false, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "sso", true},
		{"no header stays the token", rw, true, "192.0.2.7:1", nil, 200, "sso", true},
		{"forged X-Forwarded-For is no trust", rw, true, "198.51.100.1:1", map[string]string{"X-Forwarded-For": "192.0.2.7", "X-User": "alice", "X-Groups": "staff"}, 200, "sso", true},
		{"no mapped group", rw, true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "nobody"}, 403, "", false},
		{"no groups header value", rw, true, "192.0.2.7:1", map[string]string{"X-User": "alice"}, 403, "", false},
		{"clamp: read-only token", ro, true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "user:alice", false},
		{"clamp: KB outside the ceiling", ro, true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "other"}, 403, "", false},
		{"oversized user", rw, true, "192.0.2.7:1", map[string]string{"X-User": long, "X-Groups": "staff"}, 400, "", false},
		{"angle brackets", rw, true, "192.0.2.7:1", map[string]string{"X-User": "a<b>", "X-Groups": "staff"}, 400, "", false},
		{"control character", rw, true, "192.0.2.7:1", map[string]string{"X-User": "a\x01b", "X-Groups": "staff"}, 400, "", false},
		{"too many groups", rw, true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": many}, 400, "", false},
		{"oversized group", rw, true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": long}, 400, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, p := doProxy(proxyStore(t, c.policy, c.proxyTok), c.peer, c.hdr)
			if code != c.code {
				t.Fatalf("status %d, want %d", code, c.code)
			}
			if c.code != 200 {
				return
			}
			if p.ID != c.id || p.Policy.HasKBAccess("kb-a", true) != c.write {
				t.Fatalf("principal %+v, want id %q write %v", p, c.id, c.write)
			}
			if c.id != "sso" && (p.Via != "sso" || p.Kind != KindHuman || p.Policy.Admin) {
				t.Errorf("person principal = %+v", p)
			}
		})
	}
}

// ProxyToken says the bearer is a trusted-proxy token even when the request
// named no person (Via empty), and only then.
func TestPrincipalProxyTokenFlag(t *testing.T) {
	for _, c := range []struct {
		name     string
		proxyTok bool
		peer     string
		hdr      map[string]string
		want     bool
	}{
		{"proxy token, no identity", true, "192.0.2.7:1", nil, true},
		{"proxy token, person named", true, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, true},
		{"proxy token, untrusted peer ignores header", true, "198.51.100.1:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, true},
		{"normal token", false, "192.0.2.7:1", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, p := doProxy(proxyStore(t, Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}, c.proxyTok), c.peer, c.hdr)
			if code != 200 || p.ProxyToken != c.want {
				t.Fatalf("status %d, ProxyToken = %v, want %v (principal %+v)", code, p.ProxyToken, c.want, p)
			}
		})
	}
}

// AC-secrets-default-deny-5: a client proxy token is the ceiling of the people
// behind it, so without secrets: allow on its role they hold no secrets; a
// per-request grant never restores them.
func TestProxyClientTokenCeilingOnSecrets(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		cfg := &ProxyConfig{
			Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, UserHeader: "X-User", GroupsHeader: "X-Groups",
			GroupPolicies: map[string]Policy{"staff": {Permissions: []Permission{{KB: "kb-a", Write: true}}}},
			Grants: func(*http.Request, Principal, Identity) ([]Permission, error) {
				return []Permission{{KB: "kb-a", Write: true, NoSecrets: true}}, nil
			},
		}
		ceiling := Policy{Permissions: []Permission{{KB: "kb-a", Write: true, SecretsAllowed: allowed}}}
		store := NewScopedTokenStore([]ScopedToken{{Token: "proxy-tok", Principal: "sso", Kind: KindClient, Policy: ceiling, Proxy: true}}).SetProxy(cfg).RequireAuth()
		code, p := doProxy(store, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "staff"})
		if code != 200 || p.ID != "user:alice" {
			t.Fatalf("allow %v: status %d, principal %+v", allowed, code, p)
		}
		if p.Policy.AllowsSecrets("kb-a") != allowed || p.Policy.SecretsVisible("kb-a") != allowed {
			t.Errorf("allow %v: policy %+v", allowed, p.Policy)
		}
	}
}

func TestClampKeepsTheCeilingsRestrictions(t *testing.T) {
	ceiling := Policy{Permissions: []Permission{{KB: "kb-a", Write: true, NoSecrets: true, ReadOnlyArtifacts: true}}}
	got := Clamp(Policy{Permissions: []Permission{{KB: "kb-a", Write: true}, {KB: "kb-z", Write: true}}}, ceiling)
	if len(got.Permissions) != 1 || got.AllowsSecrets("kb-a") || got.AllowsArtifactWrite("kb-a") || !got.HasKBAccess("kb-a", true) {
		t.Fatalf("clamped = %+v", got)
	}
}

// AC-draft-only-token-4: a drafts-only ceiling is no write ceiling, so the
// person is read-only (fail-closed).
func TestClampUnderDraftsOnlyCeilingIsReadOnly(t *testing.T) {
	ceiling := Policy{Permissions: []Permission{{KB: "kb-a", Write: true, DraftsOnly: true}}}
	got := Clamp(Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}, ceiling)
	if !got.HasKBAccess("kb-a", false) || got.HasKBAccess("kb-a", true) {
		t.Fatalf("clamped = %+v", got)
	}
}

func TestParseTrustedAddressesRefusals(t *testing.T) {
	for _, bad := range [][]string{nil, {"0.0.0.0/0"}, {"::/0"}, {"not-an-ip"}, {"192.0.2.0/24", ""}} {
		if _, err := ParseTrustedAddresses(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// The person never holds an authority the ceiling lacks, secrets included, and
// a ceiling scoped to a map bounds nothing (finding: whole-KB rules only).
func TestClampNeverGrantsWhatTheCeilingLacks(t *testing.T) {
	mapped := Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}
	cases := map[string]struct {
		ceiling                       Policy
		access, write, secrets, names bool
	}{
		"plain rw":                  {Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}, true, true, true, true},
		"rw, secrets none":          {Policy{Permissions: []Permission{{KB: "kb-a", Write: true, NoSecrets: true}}}, true, true, false, false},
		"read-only, secrets none":   {Policy{Permissions: []Permission{{KB: "kb-a", NoSecrets: true}}}, true, false, false, false},
		"read-only":                 {Policy{Permissions: []Permission{{KB: "kb-a"}}}, true, false, false, true},
		"map-scoped rw is no bound": {Policy{Permissions: []Permission{{KB: "kb-a", Write: true, Maps: []string{"x"}}}}, false, false, false, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := Clamp(mapped, c.ceiling)
			if got.HasKBAccess("kb-a", false) != c.access || got.HasKBAccess("kb-a", true) != c.write ||
				got.AllowsSecrets("kb-a") != c.secrets || got.SecretsVisible("kb-a") != c.names {
				t.Fatalf("clamped = %+v", got)
			}
		})
	}
}

func TestProxyRepeatedUserHeaderAfterAnEmptyOneIs400(t *testing.T) {
	store := proxyStore(t, Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}, true)
	h := store.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest("POST", "/mcp", nil)
	req.RemoteAddr = "192.0.2.7:1"
	req.Header.Set("Authorization", "Bearer proxy-tok")
	req.Header["X-User"] = []string{"", "alice"}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// requireUserStore is proxyStore with require_user on, as a config gets it by
// default.
func requireUserStore(t *testing.T) *TokenStore {
	t.Helper()
	store := proxyStore(t, Policy{Permissions: []Permission{{KB: "kb-a", Write: true}}}, true)
	store.snap.Load().proxy.RequireUser = true
	return store
}

// A refused proxied person is the error envelope under /api/, with the status
// and message the plain text has elsewhere.
func TestProxyRefusalIsTheEnvelopeUnderAPI(t *testing.T) {
	store := requireUserStore(t)
	long := map[string]string{"X-User": strings.Repeat("a", 4096)}
	r := mwDo(store, "GET", "/api/v1/kbs", "192.0.2.7:1", "proxy-tok", long)
	if want := `{"error":{"code":"forbidden","message":"invalid identity"}}` + "\n"; r.code != 400 || r.body != want {
		t.Errorf("/api/v1: %d %q", r.code, r.body)
	}
	if r := mwDo(store, "POST", "/mcp", "192.0.2.7:1", "proxy-tok", long); r.code != 400 || r.body != "invalid identity\n" {
		t.Errorf("/mcp: %d %q", r.code, r.body)
	}
}

// With require_user a proxy token is never served as itself: every request on
// it names a person the server believes, or is refused.
func TestProxyRequireUserRefusesARequestWithoutAPerson(t *testing.T) {
	for _, c := range []struct {
		name string
		peer string
		hdr  map[string]string
		code int
		id   string
	}{
		{"person named", "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 200, "user:alice"},
		{"no header", "192.0.2.7:1", nil, 401, ""},
		{"blank header", "192.0.2.7:1", map[string]string{"X-User": "  ", "X-Groups": "staff"}, 401, ""},
		{"untrusted peer", "198.51.100.1:1", map[string]string{"X-User": "alice", "X-Groups": "staff"}, 401, ""},
		{"untrusted peer, no header", "198.51.100.1:1", nil, 401, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, p := doProxy(requireUserStore(t), c.peer, c.hdr)
			if code != c.code || p.ID != c.id {
				t.Fatalf("status %d principal %q, want %d %q", code, p.ID, c.code, c.id)
			}
		})
	}
}

// A request that outlived its authentication is rechecked under the same rule.
func TestProxyRequireUserRecheck(t *testing.T) {
	store := requireUserStore(t)
	for _, c := range []struct {
		hdr  map[string]string
		want bool
	}{{nil, false}, {map[string]string{"X-User": "alice", "X-Groups": "staff"}, true}} {
		req := httptest.NewRequest("POST", "/mcp", nil)
		req.RemoteAddr = "192.0.2.7:1"
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		if p, ok := store.recheck(req, "proxy-tok")(); ok != c.want || (ok && p.ID != "user:alice") {
			t.Errorf("headers %v: recheck = %q %v, want %v", c.hdr, p.ID, ok, c.want)
		}
	}
}

// On a public path a proxy token under require_user brings no principal: the
// identity is not resolved there, and the token is never a principal itself.
func TestProxyRequireUserPublicPathCarriesNoTokenPrincipal(t *testing.T) {
	store := requireUserStore(t)
	for _, c := range []struct {
		hdr  map[string]string
		want string
	}{{nil, ""}, {map[string]string{"X-User": "alice", "X-Groups": "staff"}, ""}} {
		var got Principal
		h := store.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = PrincipalFromContext(r.Context())
		}))
		req := httptest.NewRequest("GET", "/health", nil)
		req.RemoteAddr = "192.0.2.7:1"
		req.Header.Set("Authorization", "Bearer proxy-tok")
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || got.ID != c.want {
			t.Errorf("headers %v: status %d principal %q, want 200 %q", c.hdr, rec.Code, got.ID, c.want)
		}
	}
}

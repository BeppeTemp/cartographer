package auth

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const mwPeer = "198.51.100.20:4000"

// mwStore is a store with one valid token, one expired token and a fixed clock.
func mwStore(t *testing.T) (*TokenStore, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	ts := NewScopedTokenStore([]ScopedToken{
		{Token: "valid-token", Principal: "svc", Policy: Policy{Admin: true}},
		{Token: "expired-token", Principal: "old-svc", Policy: Policy{Admin: true}, ExpiresAt: clk.now().Add(-time.Hour)},
	}).RequireAuth()
	ts.now = clk.now
	return ts, clk
}

type mwResult struct {
	code      int
	body      string
	retry     string
	principal string
	hdr       http.Header
}

func mwDo(ts *TokenStore, method, path, peer, token string, hdr map[string]string) mwResult {
	var res mwResult
	h := ts.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res.principal = PrincipalFromContext(r.Context()).ID
	}))
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = peer
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res.code, res.body, res.retry, res.hdr = rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"), rec.Header()
	return res
}

func badBearers(ts *TokenStore, path, peer string, n int, prefix string) {
	for i := 0; i < n; i++ {
		mwDo(ts, "GET", path, peer, fmt.Sprintf("%s-%d", prefix, i), nil)
	}
}

// AC-auth-hardening-17: past the threshold the next request, with a valid
// token too, is 429 with the remaining seconds; another address is served; the
// address is accepted again after the window.
func TestMiddlewareLocksAnAddressAfterDistinctRefusals(t *testing.T) {
	ts, clk := mwStore(t)
	for i := 0; i < DefaultRateLimitFailures; i++ {
		if r := mwDo(ts, "POST", "/mcp", mwPeer, fmt.Sprintf("guess-%d", i), nil); r.code != 401 {
			t.Fatalf("refusal %d answered %d, want 401 (the failure that locks still gets 401)", i, r.code)
		}
	}
	clk.add(100 * time.Second)
	r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil)
	if r.code != 429 || r.retry != "200" {
		t.Fatalf("valid token from a locked address: %d Retry-After %q, want 429 and 200", r.code, r.retry)
	}
	if r.hdr.Get("WWW-Authenticate") != "" {
		t.Fatal("a 429 carries WWW-Authenticate")
	}
	if r := mwDo(ts, "POST", "/mcp", "198.51.100.21:1", "valid-token", nil); r.code != 200 {
		t.Fatalf("a valid token from another address answered %d", r.code)
	}
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "", nil); r.code != 429 {
		t.Fatalf("no bearer from a locked address answered %d, want 429 (the lock precedes the lookup)", r.code)
	}
	clk.add(200 * time.Second)
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil); r.code != 200 {
		t.Fatalf("after the window: %d", r.code)
	}
}

// AC-auth-hardening-18: a missing bearer and the require_user refusal never count.
func TestMiddlewareDoesNotCountMissingBearerOrRequireUser(t *testing.T) {
	ts, _ := mwStore(t)
	for i := 0; i < 100; i++ {
		if r := mwDo(ts, "POST", "/mcp", mwPeer, "", nil); r.code != 401 {
			t.Fatalf("no bearer answered %d", r.code)
		}
	}
	store := requireUserStore(t)
	for i := 0; i < 100; i++ {
		// A valid proxy token, no person named: refused by require_user.
		if r := mwDo(store, "POST", "/mcp", "203.0.113.9:1", "proxy-tok", nil); r.code != 401 {
			t.Fatalf("require_user refusal answered %d", r.code)
		}
	}
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil); r.code != 200 {
		t.Fatalf("a probing address was locked: %d", r.code)
	}
	if r := mwDo(store, "POST", "/mcp", "203.0.113.9:1", "proxy-tok", map[string]string{"X-User": "alice"}); r.code == 429 {
		t.Fatal("require_user refusals locked the address")
	}
}

// AC-auth-hardening-19: /health never answers 429, a refused bearer on it
// counts once per distinct value, a locked peer gets no principal on it.
func TestMiddlewareHealthCountsButNeverAnswers429(t *testing.T) {
	ts, _ := mwStore(t)
	for i := 0; i < 500; i++ {
		mwDo(ts, "GET", "/health", mwPeer, "same-bad-token", nil)
	}
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil); r.code != 200 {
		t.Fatalf("one bearer refused 500 times on /health locked the address: %d", r.code)
	}
	badBearers(ts, "/health", mwPeer, DefaultRateLimitFailures, "probe")
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil); r.code != 429 {
		t.Fatalf("20 distinct refusals on /health did not lock: %d", r.code)
	}
	r := mwDo(ts, "GET", "/health", mwPeer, "valid-token", nil)
	if r.code != 200 || r.principal != "" {
		t.Fatalf("/health from a locked peer: %d principal %q, want 200 and none", r.code, r.principal)
	}
	if r := mwDo(ts, "GET", "/health", "198.51.100.99:1", "valid-token", nil); r.principal != "svc" {
		t.Fatalf("/health from another address lost the principal: %q", r.principal)
	}
}

// AC-auth-hardening-20: the key is the TCP peer, never a header; loopback,
// shared and trusted peers are never locked.
func TestMiddlewareKeyIsThePeerAndExemptPeersAreNeverLocked(t *testing.T) {
	ts, _ := mwStore(t)
	shared, err := ParseAddressList("shared_addresses", []string{"203.0.113.0/28"})
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := ParseTrustedAddresses([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	ts.SetRateLimit(RateLimit{Failures: DefaultRateLimitFailures, Window: DefaultRateLimitWindow, Shared: shared}).SetProxy(&ProxyConfig{Trusted: trusted, UserHeader: "X-User"})

	hdr := map[string]string{"X-Forwarded-For": "203.0.113.1", "X-Real-IP": "127.0.0.1", "Forwarded": "for=127.0.0.1"}
	for i := 0; i < DefaultRateLimitFailures; i++ {
		mwDo(ts, "POST", "/mcp", mwPeer, fmt.Sprintf("g-%d", i), hdr)
	}
	if r := mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", hdr); r.code != 429 {
		t.Fatalf("a forwarded-for header changed the key: %d", r.code)
	}
	for _, peer := range []string{"127.0.0.1:1", "[::1]:1", "203.0.113.5:1", "192.0.2.77:1"} {
		for i := 0; i < 100; i++ {
			mwDo(ts, "POST", "/mcp", peer, fmt.Sprintf("bad-%d", i), nil)
		}
		if r := mwDo(ts, "POST", "/mcp", peer, "valid-token", nil); r.code != 200 {
			t.Fatalf("exempt peer %s answered %d after 100 bad bearers", peer, r.code)
		}
	}
	if r := mwDo(ts, "POST", "/mcp", "203.0.113.16:1", "valid-token", nil); r.code != 200 {
		t.Fatalf("an address next to the shared range answered %d", r.code)
	}
}

// AC-auth-hardening-21: an expired and an unknown token get the same 401, the
// 429 says nothing of what kind of bearer was refused, and the id of an expired
// token reaches the lockout event only.
func TestMiddlewareExpiredAndUnknownAnswerAlikeAndOnlyTheEventNamesTheID(t *testing.T) {
	ts, _ := mwStore(t)
	var ev LockoutEvent
	ts.OnLockout(func(e LockoutEvent) { ev = e })
	a := mwDo(ts, "POST", "/mcp", mwPeer, "expired-token", nil)
	b := mwDo(ts, "POST", "/mcp", mwPeer, "unknown-token", nil)
	if a.code != 401 || b.code != 401 || a.body != b.body || a.hdr.Get("WWW-Authenticate") != b.hdr.Get("WWW-Authenticate") {
		t.Fatalf("expired %+v and unknown %+v differ", a, b)
	}
	if id, ok := ts.Validate("expired-token"); ok || id != "" {
		t.Fatalf("Validate of an expired token = %q %v, want no id", id, ok)
	}
	if p, ok := ts.PrincipalOf("expired-token"); ok || p.ID != "" {
		t.Fatalf("PrincipalOf of an expired token = %+v %v", p, ok)
	}
	badBearers(ts, "/mcp", mwPeer, DefaultRateLimitFailures, "x")
	if len(ev.TokenIDs) != 1 || ev.TokenIDs[0] != "old-svc" || ev.Peer != "198.51.100.20" {
		t.Fatalf("lockout event = %+v, want the expired token's id", ev)
	}
	c := mwDo(ts, "POST", "/mcp", mwPeer, "expired-token", nil)
	d := mwDo(ts, "POST", "/mcp", mwPeer, "unknown-token", nil)
	e := mwDo(ts, "POST", "/mcp", mwPeer, "", nil)
	if c.code != 429 || c.body != d.body || c.body != e.body || c.retry != d.retry {
		t.Fatalf("429 answers differ by bearer: %+v %+v %+v", c, d, e)
	}
	if strings.Contains(c.body, "old-svc") {
		t.Fatal("a 429 body names a token id")
	}
}

// AC-api-errors-keep-promise-1: under /api/ a missing, wrong or expired token
// gets the same error envelope; /mcp keeps the plain text.
func TestMiddlewareUnauthorizedIsTheEnvelopeUnderAPI(t *testing.T) {
	ts, _ := mwStore(t)
	const want = `{"error":{"code":"unauthorized","message":"unauthorized"}}` + "\n"
	for _, path := range []string{"/api/v1/kbs", "/api/ui/v1/kbs"} {
		for _, token := range []string{"", "unknown-token", "expired-token"} {
			r := mwDo(ts, "GET", path, mwPeer, token, nil)
			if r.code != 401 || r.body != want || r.hdr.Get("Content-Type") != "application/json" || r.hdr.Get("WWW-Authenticate") == "" {
				t.Errorf("%s with token %q: %d %q %v", path, token, r.code, r.body, r.hdr)
			}
		}
	}
	r := mwDo(ts, "POST", "/mcp", mwPeer, "", nil)
	if r.code != 401 || r.body != "unauthorized\n" || !strings.HasPrefix(r.hdr.Get("Content-Type"), "text/plain") || r.hdr.Get("WWW-Authenticate") == "" {
		t.Errorf("/mcp: %d %q %v", r.code, r.body, r.hdr)
	}
}

// AC-api-errors-keep-promise-2: a locked peer gets the envelope and
// Retry-After under /api/, plain text on /mcp.
func TestMiddlewareLockedPeerIsTheEnvelopeUnderAPI(t *testing.T) {
	ts, _ := mwStore(t)
	badBearers(ts, "/mcp", mwPeer, DefaultRateLimitFailures, "guess")
	r := mwDo(ts, "GET", "/api/v1/kbs", mwPeer, "valid-token", nil)
	if r.code != 429 || r.retry == "" || r.hdr.Get("Content-Type") != "application/json" ||
		!strings.HasPrefix(r.body, `{"error":{"code":"too_many_attempts","message":"too many failed attempts`) {
		t.Errorf("/api/v1: %d Retry-After %q %q", r.code, r.retry, r.body)
	}
	r = mwDo(ts, "POST", "/mcp", mwPeer, "valid-token", nil)
	if r.code != 429 || r.retry == "" || !strings.HasPrefix(r.body, "too many failed attempts") {
		t.Errorf("/mcp: %d Retry-After %q %q", r.code, r.retry, r.body)
	}
}

// AC-auth-hardening-22: an event stream opened before the lock is not cut.
func TestRecheckSurvivesTheLockOfItsAddress(t *testing.T) {
	ts, _ := mwStore(t)
	var recheck Recheck
	h := ts.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { recheck = RecheckFromContext(r.Context()) }))
	req := httptest.NewRequest("GET", "/api/v1/events", nil)
	req.RemoteAddr = mwPeer
	req.Header.Set("Authorization", "Bearer valid-token")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if recheck == nil {
		t.Fatal("no recheck attached")
	}
	badBearers(ts, "/mcp", mwPeer, DefaultRateLimitFailures, "g")
	if r := mwDo(ts, "GET", "/mcp", mwPeer, "valid-token", nil); r.code != 429 {
		t.Fatalf("not locked: %d", r.code)
	}
	if p, ok := recheck(); !ok || p.ID != "svc" {
		t.Fatalf("recheck after the lock = %+v %v, want the principal still in force", p, ok)
	}
}

// AC-auth-hardening-23: no log line, body or event carries a token value.
func TestMiddlewareNeverWritesATokenValue(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)
	ts, _ := mwStore(t)
	var ev LockoutEvent
	ts.OnLockout(func(e LockoutEvent) { ev = e })
	var bodies strings.Builder
	for i := 0; i < DefaultRateLimitFailures+3; i++ {
		r := mwDo(ts, "POST", "/mcp", mwPeer, fmt.Sprintf("canary-value-%d", i), nil)
		bodies.WriteString(r.body)
	}
	bodies.WriteString(mwDo(ts, "POST", "/mcp", mwPeer, "expired-token", nil).body)
	for name, s := range map[string]string{"log": logs.String(), "bodies": bodies.String(), "event": fmt.Sprintf("%+v", ev)} {
		if strings.Contains(s, "canary-value") || strings.Contains(s, "expired-token") || strings.Contains(s, "valid-token") {
			t.Fatalf("a token value reached the %s: %s", name, s)
		}
	}
	if !strings.Contains(logs.String(), "auth: rate limit: peer 198.51.100.20 locked for 300s after 20 distinct refused bearers") {
		t.Fatalf("the lockout log line is missing:\n%s", logs.String())
	}
}

func TestRosterListsLiveTokensSortedWithoutValues(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	ts := NewScopedTokenStore([]ScopedToken{
		{Token: "tok-z", Principal: "zeta", Kind: KindClient, Policy: Policy{Admin: true}, ExpiresAt: now.Add(time.Hour)},
		{Token: "tok-a", Principal: "alpha", Policy: Policy{Admin: true}},
		{Token: "tok-old", Principal: "old", Kind: KindClient, Policy: Policy{Admin: true}, ExpiresAt: now.Add(-time.Second)},
	})
	ts.now = func() time.Time { return now }
	got := ts.Roster()
	if len(got) != 2 || got[0].ID != "alpha" || got[0].Kind != KindHuman || !got[0].ExpiresAt.IsZero() ||
		got[1].ID != "zeta" || got[1].Kind != KindClient || !got[1].ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("roster = %+v", got)
	}
	if s := fmt.Sprintf("%+v", got); strings.Contains(s, "tok-") {
		t.Fatalf("a token value reached the roster: %s", s)
	}
}

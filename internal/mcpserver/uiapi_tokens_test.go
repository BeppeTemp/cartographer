package mcpserver

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
)

// tokensT0 is a day ago: the calls of the test itself are audited at the real
// now and come after the seeded entries.
var tokensT0 = time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)

func tokensAt(d time.Duration) string { return tokensT0.Add(d).Format(time.RFC3339) }

// tokensFixture is a server with an audit sink and one token of each sort. The
// sink holds a call of "svc-client" at +2h, of "ci-surveyor" at +1h and of a
// person behind the "sso" proxy token at +3h; "never-used" has none.
type tokensFixture struct {
	handler http.Handler
	log     *audit.Log
	path    string
	archive string
}

func newTokensFixture(t *testing.T, opts audit.Options, withSink bool) *tokensFixture {
	t.Helper()
	dir := t.TempDir()
	f := &tokensFixture{path: filepath.Join(dir, "audit.jsonl"), archive: filepath.Join(dir, "archive")}
	opts.ArchiveDir = f.archive
	l, err := audit.OpenWithOptions(f.path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f.log = l
	for i, e := range []audit.Entry{
		{PrincipalID: "ci-surveyor", Tool: "concept_read", Timestamp: tokensT0.Add(time.Hour)},
		{PrincipalID: "svc-client", Tool: "concept_read", Timestamp: tokensT0.Add(2 * time.Hour)},
		{PrincipalID: "user:alice", Via: "sso", Tool: "search", Timestamp: tokensT0.Add(3 * time.Hour)},
		{PrincipalID: "gone-token", Tool: "concept_read", Timestamp: tokensT0.Add(4 * time.Hour)},
	} {
		e.RequestID, e.Phase = "seed-"+string(rune('a'+i)), audit.PhaseAttempt
		if _, err := l.AppendEvent(e); err != nil {
			t.Fatal(err)
		}
	}

	trusted, err := auth.ParseTrustedAddresses([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Principal: "boss", Token: "admin-tok", Policy: auth.Policy{Admin: true}, Kind: auth.KindHuman},
		{Principal: "ops", Token: "human-tok", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}}, Kind: auth.KindHuman},
		{Principal: "svc-client", Token: "client-tok", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}, Kind: auth.KindClient, ExpiresAt: tokensT0.Add(24 * 365 * time.Hour)},
		{Principal: "ci-surveyor", Token: "surveyor-tok", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}, Kind: auth.KindSurveyor, ExpiresAt: time.Now().Add(24 * 365 * time.Hour)},
		{Principal: "sso", Token: "proxy-tok", Policy: auth.Policy{Admin: true}, Kind: auth.KindHuman, Proxy: true},
		{Principal: "never-used", Token: "idle-tok", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}, Kind: auth.KindClient},
		{Principal: "gone-token", Token: "old-tok", Policy: auth.Policy{Admin: true}, ExpiresAt: time.Now().Add(-time.Hour)},
	}).SetProxy(&auth.ProxyConfig{
		Trusted: trusted, UserHeader: "X-User", GroupsHeader: "X-Groups",
		GroupPolicies: map[string]auth.Policy{"staff": {Permissions: []auth.Permission{{KB: "docs"}}}},
	}).RequireAuth()

	multi := NewMultiKBServer("test")
	k := uiFixtureKB(t, "docs")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	multi.EnableAPI(APIConfig{MaxStreamsPerToken: 4, MaxStreams: 64})
	if withSink {
		multi.SetAPIAuditLog(l)
		multi.SetTokenRoster(ts.Roster)
	}
	f.handler = ts.Middleware(multi.Handler())
	return f
}

const tokensRoute = UIAPIPrefix + "/tokens/last-use"

// AC-auth-hardening-31: 401 without a bearer, 404 to a human token with roles,
// a client, a surveyor and a person behind the trusted proxy, and to an admin
// the live roster with each last use (absent when never seen) and since.
func TestUITokensLastUse_AdminOnlyAndRoster(t *testing.T) {
	t.Parallel()
	f := newTokensFixture(t, audit.Options{}, true)

	// The admin first: a refused call of another token is audited too, and
	// would count as that token's last use.
	body := decodeUI(t, getUI(t, f.handler, tokensRoute, "admin-tok"))
	if body["enabled"] != true || body["since"] != tokensAt(time.Hour) {
		t.Fatalf("body = %v", body)
	}
	got := map[string]map[string]interface{}{}
	var order []string
	for _, raw := range body["tokens"].([]interface{}) {
		row := raw.(map[string]interface{})
		id := row["id"].(string)
		got[id] = row
		order = append(order, id)
	}
	if strings.Join(order, ",") != "boss,ci-surveyor,never-used,ops,sso,svc-client" {
		t.Fatalf("roster = %v (sorted by id, the expired token left out)", order)
	}
	if got["svc-client"]["last_use"] != tokensAt(2*time.Hour) || got["svc-client"]["kind"] != "client" || got["svc-client"]["expires_at"] == nil {
		t.Errorf("svc-client = %v", got["svc-client"])
	}
	if got["ci-surveyor"]["last_use"] != tokensAt(time.Hour) || got["ci-surveyor"]["kind"] != "surveyor" {
		t.Errorf("ci-surveyor = %v", got["ci-surveyor"])
	}
	// The person alice credited the proxy token behind her (via).
	if got["sso"]["last_use"] != tokensAt(3*time.Hour) {
		t.Errorf("sso = %v, want the person's call credited to the proxy token", got["sso"])
	}
	for _, id := range []string{"never-used", "ops"} {
		if _, has := got[id]["last_use"]; has {
			t.Errorf("%s has a last_use: %v", id, got[id])
		}
	}
	if got["boss"]["last_use"] == nil {
		t.Errorf("the admin's own audited read is not its last use: %v", got["boss"])
	}
	if _, has := got["boss"]["expires_at"]; has {
		t.Errorf("boss expires: %v", got["boss"])
	}

	if rr := getUI(t, f.handler, tokensRoute, ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no bearer: %d", rr.Code)
	}
	for _, token := range []string{"human-tok", "client-tok", "surveyor-tok", "idle-tok"} {
		if rr := getUI(t, f.handler, tokensRoute, token); rr.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", token, rr.Code)
		}
	}
	person := getUIWith(t, f.handler, tokensRoute, map[string]string{"Authorization": "Bearer proxy-tok", "X-User": "alice", "X-Groups": "staff"})
	if person.Code != http.StatusNotFound {
		t.Fatalf("a person behind the trusted proxy: %d, want 404", person.Code)
	}
	// The stable API never offers an internal route.
	if rr := getUI(t, f.handler, APIPrefix+"/tokens/last-use", "admin-tok"); rr.Code != http.StatusNotFound {
		t.Errorf("/api/v1/tokens/last-use: %d, want 404", rr.Code)
	}
}

func TestUITokensLastUse_NoSinkIsDisabled(t *testing.T) {
	t.Parallel()
	f := newTokensFixture(t, audit.Options{}, false)
	body := decodeUI(t, getUI(t, f.handler, tokensRoute, "admin-tok"))
	if body["enabled"] != false || len(body["tokens"].([]interface{})) != 0 {
		t.Fatalf("no sink: %v", body)
	}
}

// AC-auth-hardening-32: 100 calls add to the audit log only the pairs D2512
// records for the calls themselves.
func TestUITokensLastUse_WritesOnlyTheAuditPairsOfItsCalls(t *testing.T) {
	t.Parallel()
	f := newTokensFixture(t, audit.Options{}, true)
	before := len(auditEntries(t, f.path))
	const calls = 100
	for i := 0; i < calls; i++ {
		if rr := getUI(t, f.handler, tokensRoute, "admin-tok"); rr.Code != http.StatusOK {
			t.Fatalf("call %d: %d", i, rr.Code)
		}
	}
	entries := auditEntries(t, f.path)
	if len(entries) != before+2*calls {
		t.Fatalf("%d entries after %d calls from %d, want exactly %d pairs", len(entries), calls, before, calls)
	}
	for _, e := range entries[before:] {
		if e.PrincipalID != "boss" || !strings.Contains(e.Tool, "/tokens/last-use") {
			t.Fatalf("an entry that is not a pair of the route: %+v", e)
		}
	}
}

// AC-auth-hardening-32: a closed segment is read once. After the first call
// every closed segment is overwritten with bytes of the same size and its
// modification time put back: a call that read it again would fail on them.
func TestUITokensLastUse_ReadsAClosedSegmentOnce(t *testing.T) {
	t.Parallel()
	f := newTokensFixture(t, audit.Options{MaxBytes: 1}, true)
	call := func() {
		t.Helper()
		if rr := getUI(t, f.handler, tokensRoute, "admin-tok"); rr.Code != http.StatusOK {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
	}
	call()
	// The segments that exist now were all closed before the next call reads
	// them; it reads each once and caches it.
	segs, err := filepath.Glob(filepath.Join(f.archive, "*.jsonl"))
	if err != nil || len(segs) < 3 {
		t.Fatalf("segments = %v, %v", segs, err)
	}
	call()
	for _, p := range segs {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("x", int(fi.Size()))), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 100; i++ {
		if rr := getUI(t, f.handler, tokensRoute, "admin-tok"); rr.Code != http.StatusOK {
			t.Fatalf("call %d read a closed segment again: %d %s", i, rr.Code, rr.Body.String())
		}
	}
}

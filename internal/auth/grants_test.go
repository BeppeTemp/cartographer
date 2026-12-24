package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// grantStore is a proxy store whose ceiling is rw on kb-a and r on kb-b, with
// one static role: staff reads kb-a.
func grantStore(t *testing.T, prefix string, hook GrantsHook) *TokenStore {
	t.Helper()
	trusted, err := ParseTrustedAddresses([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ProxyConfig{
		Trusted: trusted, UserHeader: "X-User", GroupsHeader: "X-Groups", Grants: hook, GroupGrantPrefix: prefix,
		GroupPolicies: map[string]Policy{"staff": {Permissions: []Permission{{KB: "kb-a"}}}},
	}
	tok := ScopedToken{Token: "proxy-tok", Principal: "sso", Proxy: true, Policy: Policy{Permissions: []Permission{
		{KB: "kb-a", Write: true}, {KB: "kb-b"},
	}}}
	return NewScopedTokenStore([]ScopedToken{tok}).SetProxy(cfg).RequireAuth()
}

func grant(t *testing.T, kb, level string, maps ...string) Permission {
	t.Helper()
	p, ok := GrantPermission(kb, level, maps)
	if !ok {
		t.Fatalf("grant %s:%s %v refused", kb, level, maps)
	}
	return p
}

func grantRequest(store *TokenStore, groups string) (*httptest.ResponseRecorder, Principal) {
	return doHook(store, "192.0.2.7:1", map[string]string{"X-User": "alice", "X-Groups": groups})
}

func TestGrantPermissionRefusesAnInvalidPart(t *testing.T) {
	bad := []struct {
		kb, level string
		maps      []string
	}{
		{"", "r", nil},
		{"kb:a", "r", nil},
		{"../x", "r", nil},
		{"kb-a", "", nil},
		{"kb-a", "w", nil},
		{"kb-a", "RW", nil},
		{"kb-a", "admin", nil},
		{"kb-a", "r", []string{""}},
		{"kb-a", "r", []string{"runbooks", "x/y"}},
		{"kb-a", "r", []string{"a:b"}},
		{"kb-a", "r", []string{"a b"}},
		{"kb-a", "r", []string{strings.Repeat("m", maxGrantMap+1)}},
	}
	for _, c := range bad {
		if p, ok := GrantPermission(c.kb, c.level, c.maps); ok {
			t.Errorf("GrantPermission(%q, %q, %q) = %+v, want refused", c.kb, c.level, c.maps, p)
		}
	}
	if p := grant(t, "kb-a", "r", strings.Repeat("m", maxGrantMap)); p.Write || len(p.Maps) != 1 {
		t.Errorf("a valid map grant: %+v", p)
	}
}

// AC-grants-hook-4
func TestGrantNeverCarriesSecretsOrArtifactWrite(t *testing.T) {
	hook := func(*http.Request, Principal, Identity) ([]Permission, error) {
		return []Permission{grant(t, "kb-a", "rw")}, nil
	}
	for name, c := range map[string]struct {
		store  *TokenStore
		groups string
	}{
		"source":     {grantStore(t, "", hook), ""},
		"convention": {grantStore(t, "kb:", nil), "kb:kb-a:rw"},
	} {
		rec, p := grantRequest(c.store, c.groups)
		if rec.Code != 200 || !p.Policy.AllowsWholeKB("kb-a", true) {
			t.Fatalf("%s: code %d policy %+v", name, rec.Code, p.Policy)
		}
		if p.Policy.AllowsSecrets("kb-a") || p.Policy.SecretsVisible("kb-a") || p.Policy.AllowsArtifactWrite("kb-a") {
			t.Fatalf("%s: a grant carried secrets or artifact authority: %+v", name, p.Policy)
		}
	}
}

// AC-grants-hook-1
func TestConventionGroupIsClampedByTheProxyToken(t *testing.T) {
	// A person with no role at all signs in on the convention group alone.
	rec, p := grantRequest(grantStore(t, "kb:", nil), "kb:kb-a:rw")
	if rec.Code != 200 || p.ID != "user:alice" || !p.Policy.AllowsWholeKB("kb-a", true) {
		t.Fatalf("rw token: code %d principal %+v", rec.Code, p)
	}
	rec, p = grantRequest(grantStore(t, "kb:", nil), "kb:kb-b:rw")
	if rec.Code != 200 || !p.Policy.AllowsWholeKB("kb-b", false) || p.Policy.HasKBAccess("kb-b", true) {
		t.Fatalf("read-only token: code %d policy %+v", rec.Code, p.Policy)
	}
	// The union with group_roles: the static read and the granted write.
	rec, p = grantRequest(grantStore(t, "kb:", nil), "staff,kb:kb-a:rw")
	if rec.Code != 200 || !p.Policy.AllowsWholeKB("kb-a", true) {
		t.Fatalf("union: code %d policy %+v", rec.Code, p.Policy)
	}
}

func TestConventionMapScope(t *testing.T) {
	rec, p := grantRequest(grantStore(t, "kb:", nil), "kb:kb-a/runbooks:r")
	if rec.Code != 200 || !p.Policy.Allows("kb-a", "runbooks", "", "", false) {
		t.Fatalf("code %d policy %+v", rec.Code, p.Policy)
	}
	if p.Policy.Allows("kb-a", "other", "", "", false) || p.Policy.Allows("kb-a", "runbooks", "", "", true) {
		t.Fatalf("wider than the map read: %+v", p.Policy)
	}
}

// AC-grants-hook-2
func TestConventionGroupOutsideTheTokenGrantsNothing(t *testing.T) {
	rec, _ := grantRequest(grantStore(t, "kb:", nil), "kb:kb-c:rw")
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "no role for this user") {
		t.Fatalf("code %d body %q", rec.Code, rec.Body.String())
	}
	_, p := grantRequest(grantStore(t, "kb:", nil), "staff,kb:kb-c:rw")
	if p.Policy.HasKBAccess("kb-c", false) {
		t.Fatalf("kb-c is outside the token: %+v", p.Policy)
	}
}

// AC-grants-hook-3
func TestConventionIgnoresWhatDoesNotParse(t *testing.T) {
	bad := []string{
		"kb:kb-a", "kb:kb-a:", "kb:kb-a:w", "kb:kb-a:RW", "kb::rw", "kb:/runbooks:r",
		"kb:a:b:rw", "kb:kb.a:r", "kb:kb-a/:r", "kb:kb-a/x/y:r", "kb:kb-a/a b:r",
		"other:kb-a:rw", "KB:kb-a:rw", "kb-a:rw",
	}
	for _, g := range bad {
		if got := GrantsFromGroups([]string{g}, "kb:"); len(got) != 0 {
			t.Errorf("%q grants %+v", g, got)
		}
		rec, _ := grantRequest(grantStore(t, "kb:", nil), g)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "no role for this user") {
			t.Errorf("%q: code %d body %q", g, rec.Code, rec.Body.String())
		}
	}
	// An empty prefix is off, not "every group".
	if got := GrantsFromGroups([]string{"kb-a:rw"}, ""); len(got) != 0 {
		t.Errorf("an empty prefix grants %+v", got)
	}
}

func TestGrantsHookIsToldTheFinalIdentityAndIsClamped(t *testing.T) {
	var seen Identity
	var via Principal
	store := grantStore(t, "", func(_ *http.Request, v Principal, id Identity) ([]Permission, error) {
		seen, via = id, v
		return []Permission{grant(t, "kb-b", "rw"), grant(t, "kb-c", "rw")}, nil
	})
	rec, p := grantRequest(store, "staff")
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	if seen.User != "alice" || seen.Via != "sso" || len(seen.Groups) != 1 || via.ID != "sso" {
		t.Fatalf("the hook is told %+v via %q", seen, via.ID)
	}
	if !p.Policy.AllowsWholeKB("kb-a", false) || !p.Policy.AllowsWholeKB("kb-b", false) {
		t.Fatalf("not the union: %+v", p.Policy)
	}
	if p.Policy.HasKBAccess("kb-b", true) || p.Policy.HasKBAccess("kb-c", false) {
		t.Fatalf("not clamped to the proxy token: %+v", p.Policy)
	}
}

// AC-grants-hook-5
func TestGrantsHookFailures(t *testing.T) {
	answer := func(err error) GrantsHook {
		return func(*http.Request, Principal, Identity) ([]Permission, error) {
			return []Permission{grant(t, "kb-a", "rw")}, err
		}
	}
	rec, _ := grantRequest(grantStore(t, "", answer(ErrGrantsDenied)), "staff")
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "grants denied") {
		t.Fatalf("denied: code %d body %q", rec.Code, rec.Body.String())
	}
	rec, p := grantRequest(grantStore(t, "", answer(errors.New("boom"))), "staff")
	if rec.Code != 200 || !p.Policy.AllowsWholeKB("kb-a", false) || p.Policy.HasKBAccess("kb-a", true) {
		t.Fatalf("an unknown failure widened or refused: code %d policy %+v", rec.Code, p.Policy)
	}
}

func TestGrantsHookIsOnlyForAPerson(t *testing.T) {
	calls := 0
	store := grantStore(t, "", func(*http.Request, Principal, Identity) ([]Permission, error) {
		calls++
		return nil, nil
	})
	doHook(store, "198.51.100.1:1", map[string]string{"X-User": "alice"})
	doHook(store, "192.0.2.7:1", nil)
	if calls != 0 {
		t.Fatalf("the grants source ran %d times", calls)
	}
}

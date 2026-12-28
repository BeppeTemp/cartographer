package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/hooks/hooktest"
)

const grantsRW = `{"version":1,"grants":[{"kb":"kb-a","access":"rw"}]}`

func grantsFixture(t *testing.T, mut func(*hooks.Hook), script hooktest.Script) (*grantsCache, *hooktest.Server, *time.Time) {
	t.Helper()
	srv := hooktest.New(t, script)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "acme.token"), []byte("secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := hooks.Hook{Name: "acme/forge", Point: hooks.PointGrants, Plugin: "acme", URL: srv.URL, Credential: "acme.token",
		FailurePolicy: hooks.FailClosed, CacheTTL: time.Minute}
	if mut != nil {
		mut(&h)
	}
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now } // the cache's and the breaker's
	reg, err := hooks.NewRegistry([]hooks.Hook{h}, hooks.Options{CredentialsDir: dir, Now: clock, Approved: func(string, string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	if grantsHookFrom(reg) == nil {
		t.Fatal("no hook")
	}
	c := newGrantsCache(reg, reg.ForPoint(hooks.PointGrants)[0])
	c.now = clock
	return c, srv, &now
}

// grantsRequest sends one request of a person through the middleware: a proxy
// token that writes kb-a and reads kb-b, and group_roles giving staff a read of
// both.
func grantsRequest(t *testing.T, c *grantsCache, user, groups string) (int, auth.Principal) {
	t.Helper()
	trusted, err := auth.ParseTrustedAddresses([]string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	reader := auth.Policy{Permissions: []auth.Permission{{KB: "kb-a"}, {KB: "kb-b"}}}
	ceiling := []auth.Permission{{KB: "kb-a", Write: true}, {KB: "kb-b"}}
	store := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: "tok-sso-0123456789", Principal: "sso", Proxy: true, Policy: auth.Policy{Permissions: ceiling}}}).
		SetProxy(&auth.ProxyConfig{Trusted: trusted, UserHeader: "X-User", GroupsHeader: "X-Groups",
			GroupPolicies: map[string]auth.Policy{"staff": reader}, Grants: c.resolve}).RequireAuth()
	var got auth.Principal
	h := store.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = auth.PrincipalFromContext(r.Context())
	}))
	req := httptest.NewRequest("POST", "/mcp", nil)
	req.RemoteAddr = "192.0.2.10:5555"
	req.Header.Set("Authorization", "Bearer tok-sso-0123456789")
	req.Header.Set("X-User", user)
	req.Header.Set("X-Groups", groups)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden && got.ID != "" {
		t.Fatal("a refused request reached the handler")
	}
	return rec.Code, got
}

// AC-grants-hook-12
func TestGrantsHookGrantsAndCaches(t *testing.T) {
	c, srv, now := grantsFixture(t, nil, hooktest.Answer(grantsRW))
	buf := reloadLog(t)
	for range 2 {
		if _, p := grantsRequest(t, c, "alice", "staff,ops"); !p.Policy.HasKBAccess("kb-a", true) {
			t.Fatalf("%+v", p)
		}
	}
	grantsRequest(t, c, "alice", "ops,staff") // the same set in another order
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("%d calls inside the TTL", n)
	}
	*now = now.Add(2 * time.Minute)
	grantsRequest(t, c, "alice", "staff,ops")
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("%d calls after the TTL", n)
	}
	if n := strings.Count(buf.String(), `auth: grants for user "alice" via hook acme/forge: kb-a:rw`); n != 1 {
		t.Fatalf("an unchanged set is logged %d times:\n%s", n, buf)
	}
	dir := filepath.Join("..", "..", "docs", "schemas", "hooks")
	if err := hooktest.Validate(dir, "grants", "request", srv.Requests()[0].Body); err != nil {
		t.Fatal(err)
	}
}

// AC-grants-hook-13
func TestGrantsHookFailureIsTheStaticPolicy(t *testing.T) {
	for name, fail := range map[string]func() (int, any){
		"error":   func() (int, any) { return 500, "boom" },
		"version": func() (int, any) { return 200, `{"version":2,"grants":[{"kb":"kb-a","access":"rw"}]}` },
		"timeout": func() (int, any) { time.Sleep(200 * time.Millisecond); return 200, grantsRW },
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			down := false
			c, srv, now := grantsFixture(t, func(h *hooks.Hook) { h.Timeout = 100 * time.Millisecond }, func(hooktest.Recorded) (int, any) {
				mu.Lock()
				defer mu.Unlock()
				if down {
					return fail()
				}
				return 200, grantsRW
			})
			grantsRequest(t, c, "alice", "staff")
			mu.Lock()
			down = true
			mu.Unlock()
			*now = now.Add(2 * time.Minute) // the good answer has expired
			for range hooks.BreakerThreshold + 3 {
				code, p := grantsRequest(t, c, "alice", "staff")
				if code != 200 || !p.Policy.HasKBAccess("kb-b", false) || p.Policy.HasKBAccess("kb-a", true) {
					t.Fatalf("%d %+v", code, p)
				}
			}
			if n := len(srv.Requests()); n > 1+hooks.BreakerThreshold {
				t.Fatalf("the breaker never opened: %d calls", n)
			}
		})
	}
}

// AC-grants-hook-14
func TestGrantsHookMalformedAnswerAppliesNothing(t *testing.T) {
	entry := func(s string) string { return `{"version":1,"grants":[{"kb":"kb-a","access":"rw"},` + s + `]}` }
	for name, body := range map[string]string{
		"access":    entry(`{"kb":"kb-b","access":"admin"}`),
		"kb":        entry(`{"kb":"../x","access":"r"}`),
		"map":       entry(`{"kb":"kb-b","access":"r","maps":["a/b"]}`),
		"maps":      entry(`{"kb":"kb-b","access":"r","maps":[` + strings.Repeat(`"m",`, maxGrantMaps) + `"m"]}`),
		"no maps":   entry(`{"kb":"kb-b","access":"rw","maps":[]}`),
		"null maps": entry(`{"kb":"kb-b","access":"rw","maps":null}`),
		"too many":  `{"version":1,"grants":[` + strings.Repeat(`{"kb":"kb-a","access":"rw"},`, maxGrants) + `{"kb":"kb-a","access":"rw"}]}`,
		"non-array": `{"version":1,"grants":"kb-a"}`,
		"null":      `{"version":1,"grants":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, srv, _ := grantsFixture(t, nil, hooktest.Answer(body))
			for range 2 {
				if code, p := grantsRequest(t, c, "alice", "staff"); code != 200 || p.Policy.HasKBAccess("kb-a", true) {
					t.Fatalf("%d %+v", code, p)
				}
			}
			if n := len(srv.Requests()); n != 2 {
				t.Fatalf("a failure was cached: %d calls", n)
			}
		})
	}
	for _, body := range []string{`{"version":1}`, `{"version":1,"grants":[]}`} {
		c, srv, _ := grantsFixture(t, nil, hooktest.Answer(body))
		grantsRequest(t, c, "alice", "staff")
		grantsRequest(t, c, "alice", "staff")
		if n := len(srv.Requests()); n != 1 {
			t.Fatalf("%s: an empty answer is cached, %d calls", body, n)
		}
	}
}

// AC-grants-hook-15
func TestGrantsHookOneCallPerKey(t *testing.T) {
	release := make(chan struct{})
	c, srv, _ := grantsFixture(t, func(h *hooks.Hook) { h.Timeout = 5 * time.Second }, func(hooktest.Recorded) (int, any) {
		<-release
		return 200, grantsRW
	})
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("POST", "/mcp", nil)
			perms, err := c.resolve(r, auth.Principal{ID: "sso"}, auth.Identity{User: "alice", Groups: []string{"staff"}})
			if err != nil || len(perms) != 1 {
				t.Errorf("%v %v", perms, err)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("%d calls for one person", n)
	}
	grantsRequest(t, c, "bob", "staff")
	grantsRequest(t, c, "alice", "staff,ops")
	if n := len(srv.Requests()); n != 3 {
		t.Fatalf("an answer was shared: %d calls", n)
	}
}

func TestGrantsHookCancelledCallIsNotShared(t *testing.T) {
	arrived, release := make(chan struct{}, 2), make(chan struct{})
	c, _, _ := grantsFixture(t, func(h *hooks.Hook) { h.Timeout = 5 * time.Second }, func(hooktest.Recorded) (int, any) {
		arrived <- struct{}{}
		<-release
		return 200, grantsRW
	})
	ctx, cancel := context.WithCancel(context.Background())
	id := auth.Identity{User: "alice"}
	call := func(ctx context.Context) <-chan int {
		out := make(chan int, 1)
		go func() {
			r := httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
			perms, _ := c.resolve(r, auth.Principal{ID: "sso"}, id)
			out <- len(perms)
		}()
		return out
	}
	first := call(ctx)
	<-arrived
	second := call(context.Background())
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-first
	<-arrived // the waiter makes its own call
	close(release)
	if n := <-second; n != 1 {
		t.Fatalf("the waiter got %d grants", n)
	}
}

// AC-grants-hook-16
func TestGrantsHookDenyAndDryRun(t *testing.T) {
	c, srv, _ := grantsFixture(t, nil, hooktest.Answer(`{"version":1,"decision":"deny","reason":"disabled"}`))
	for range 2 {
		if code, _ := grantsRequest(t, c, "alice", "staff"); code != http.StatusForbidden {
			t.Fatalf("deny: %d", code)
		}
	}
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("a deny was cached: %d calls", n)
	}

	c, _, _ = grantsFixture(t, func(h *hooks.Hook) { h.Mode = hooks.ModeDryRun }, hooktest.Answer(grantsRW))
	buf := reloadLog(t)
	if code, p := grantsRequest(t, c, "alice", "staff"); code != 200 || p.Policy.HasKBAccess("kb-a", true) {
		t.Fatalf("dry run applied: %d %+v", code, p)
	}
	if !strings.Contains(buf.String(), "(dry run, not applied): kb-a:rw") {
		t.Fatalf("log:\n%s", buf)
	}
}

// AC-grants-hook-17
func TestGrantsHookIsClampedByTheProxyToken(t *testing.T) {
	c, _, _ := grantsFixture(t, nil, hooktest.Answer(
		`{"version":1,"grants":[{"kb":"kb-b","access":"rw"},{"kb":"kb-c","access":"rw"}]}`))
	code, p := grantsRequest(t, c, "alice", "other")
	if code != 200 || !p.Policy.HasKBAccess("kb-b", false) || p.Policy.HasKBAccess("kb-b", true) || p.Policy.HasKBAccess("kb-c", false) {
		t.Fatalf("%d %+v", code, p)
	}
}

func TestGrantsHookAbsentAndLogQuoting(t *testing.T) {
	if grantsHookFrom(nil) != nil {
		t.Fatal("a hook without a registry")
	}
	c, _, _ := grantsFixture(t, nil, hooktest.Answer(`{"version":1,"grants":[{"kb":"kb-a","access":"r","maps":["m\u001b"]}]}`))
	buf := reloadLog(t)
	grantsRequest(t, c, "alice", "staff")
	if s := buf.String(); strings.Contains(s, "\x1b") || !strings.Contains(s, fmt.Sprintf("kb-a:r/%q", "m\x1b")) {
		t.Fatalf("log: %q", s)
	}
}

// AC-grants-malformed-is-a-failure-1
func TestGrantsHookMalformedAnswersOpenTheBreaker(t *testing.T) {
	for _, mode := range []string{hooks.ModeEnforce, hooks.ModeDryRun} {
		t.Run(mode, func(t *testing.T) {
			c, srv, now := grantsFixture(t, func(h *hooks.Hook) { h.Mode = mode },
				hooktest.Answer(`{"version":1,"grants":[{"kb":"kb-a","access":"root","maps":["body-marker"]}]}`))
			buf := reloadLog(t)
			for range 20 {
				if code, p := grantsRequest(t, c, "alice", "staff"); code != 200 || p.Policy.HasKBAccess("kb-a", true) {
					t.Fatalf("%d %+v", code, p)
				}
			}
			if n := len(srv.Requests()); n != hooks.BreakerThreshold {
				t.Fatalf("%d calls, want %d", n, hooks.BreakerThreshold)
			}
			if n := strings.Count(buf.String(), "circuit breaker open"); n != 1 {
				t.Fatalf("%d breaker lines:\n%s", n, buf)
			}
			if !strings.Contains(buf.String(), "malformed grants answer: grant 0") || strings.Contains(buf.String(), "body-marker") {
				t.Fatalf("want the reason and not the body:\n%s", buf)
			}
			*now = now.Add(hooks.BreakerOpenFor)
			for range 3 {
				grantsRequest(t, c, "alice", "staff")
			}
			if n := len(srv.Requests()); n != hooks.BreakerThreshold+1 {
				t.Fatalf("%d calls after the window, want one probe", n-hooks.BreakerThreshold)
			}
		})
	}
}

// AC-grants-malformed-is-a-failure-2
func TestGrantsHookGoodAnswerResetsTheMalformedCount(t *testing.T) {
	var mu sync.Mutex
	body := ""
	c, srv, _ := grantsFixture(t, nil, func(hooktest.Recorded) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		return 200, body
	})
	buf := reloadLog(t)
	calls := 0
	send := func(answer string, times int) {
		mu.Lock()
		body = answer
		mu.Unlock()
		for range times {
			calls++
			grantsRequest(t, c, fmt.Sprintf("user%d", calls), "staff") // never cached
		}
	}
	const bad = `{"version":1,"grants":"all"}`
	send(bad, hooks.BreakerThreshold-1)
	send(grantsRW, 1)
	send(bad, hooks.BreakerThreshold-1)
	if n := len(srv.Requests()); n != calls || strings.Contains(buf.String(), "circuit breaker open") {
		t.Fatalf("%d of %d calls went out:\n%s", n, calls, buf)
	}
}

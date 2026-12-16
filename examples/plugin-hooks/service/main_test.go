package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/hooks/hooktest"
)

const testToken = "example-token"

var schemas = filepath.Join("..", "..", "..", "docs", "schemas", "hooks")

// newService runs the example service on loopback with a vault of one key, and
// a registry that calls it as Meridian does: the real client, the real headers.
func newService(t *testing.T) (*service, *hooks.Registry) {
	t.Helper()
	dir := t.TempDir()
	vault := filepath.Join(dir, "secrets.json")
	if err := os.WriteFile(vault, []byte(`{"prod/tickets/api":"example-token-value"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &service{token: testToken, events: filepath.Join(dir, "events.jsonl"), secrets: vault, seen: map[string]bool{}}
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "example-governance.token"), []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The 2 s default timeout is for production; a loaded Windows shard
	// exceeds it (#2509, #2515), so the test uses the maximum.
	reg, err := hooks.NewRegistry([]hooks.Hook{
		{Name: "example-governance/siem", Point: hooks.PointAuditSink, Plugin: "example-governance", URL: ts.URL + "/audit",
			Credential: "example-governance.token", FailurePolicy: hooks.FailOpen, Timeout: hooks.MaxTimeout},
		{Name: "example-governance/vault", Point: hooks.PointSecretResolver, Plugin: "example-governance", URL: ts.URL + "/secret",
			Credential: "example-governance.token", FailurePolicy: hooks.FailClosed, Timeout: hooks.MaxTimeout},
	}, hooks.Options{CredentialsDir: creds, Approved: func(p, _ string) bool { return p == "example-governance" }, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	return s, reg
}

// resolve calls ResolveSecrets and, on a deadline error, once more with a fresh
// context: the resolver is read-only. A loopback connect or accept can stall
// past the 10 s hook maximum on a shared Windows runner (#2781); the retry is
// logged with its timing, and a failure reports the elapsed time and the error
// class of every attempt, so the next occurrence is diagnosable. A refusal is
// never retried. hooks.MaxTimeout stays the documented contract.
func resolve(t *testing.T, reg *hooks.Registry, q hooks.SecretQuery, refs []hooks.SecretRef) (map[string]string, error) {
	t.Helper()
	var attempts []string
	for try := 1; ; try++ {
		start := time.Now()
		got, err := reg.ResolveSecrets(context.Background(), q, refs)
		elapsed := time.Since(start).Round(time.Millisecond)
		if err == nil || !isDeadline(err) {
			return got, err
		}
		attempts = append(attempts, "attempt "+strconv.Itoa(try)+": "+elapsed.String()+", "+errClass(err)+": "+err.Error())
		if try == 2 {
			return nil, errors.New("deadline on both attempts (" + strings.Join(attempts, "; ") + ")")
		}
		t.Logf("ResolveSecrets stalled, retrying once with a fresh context (#2781): %s", attempts[0])
	}
}

func isDeadline(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) ||
		strings.Contains(err.Error(), "deadline exceeded") || strings.Contains(err.Error(), "timeout")
}

func errClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline"
	case isDeadline(err):
		return "network timeout"
	}
	return "other"
}

// The resolver answers a known key, denies an unknown one and denies a Surveyor
// (the caller reads only `refused by the resolver`, never the hook's reason),
// through the same code path secret_resolve takes.
func TestSecretResolver(t *testing.T) {
	_, reg := newService(t)
	ref := []hooks.SecretRef{{Name: "API_TOKEN", Hook: "example-governance/vault", Key: "prod/tickets/api"}}
	human := hooks.SecretQuery{KB: "work-kb", ConceptID: "services/tickets", Principal: map[string]any{"id": "user", "kind": "human"}}
	got, err := resolve(t, reg, human, ref)
	if err != nil || got["API_TOKEN"] != "example-token-value" {
		t.Fatalf("a known key: %v %v", got, err)
	}
	ref[0].Key = "prod/unknown"
	if _, err := resolve(t, reg, human, ref); err == nil || !strings.Contains(err.Error(), "refused by the resolver") || strings.Contains(err.Error(), "unknown key") {
		t.Errorf("an unknown key must be denied and its reason not echoed to the caller: %v", err)
	}
	ref[0].Key = "prod/tickets/api"
	bot := hooks.SecretQuery{KB: "work-kb", ConceptID: "services/tickets", Principal: map[string]any{"id": "surveyor:docs", "kind": "surveyor"}}
	if _, err := resolve(t, reg, bot, ref); err == nil || !strings.Contains(err.Error(), "refused by the resolver") || strings.Contains(err.Error(), "Surveyor") {
		t.Errorf("a Surveyor must be denied and its reason not echoed to the caller: %v", err)
	}
}

// The sink delivers the chain to the service, which stores each event once and
// acknowledges the batch: the cursor moves past it.
func TestAuditSink(t *testing.T) {
	s, reg := newService(t)
	chain := []hooks.SinkEvent{
		{Hash: "h1", Entry: json.RawMessage(`{"version":2,"id":"e1","timestamp":"2026-01-01T09:59:59Z","phase":"attempt","prev_hash":"genesis","hash":"h1","tool":"concept_read"}`)},
		{Hash: "h2", Entry: json.RawMessage(`{"version":2,"id":"e2","timestamp":"2026-01-01T09:59:59Z","phase":"completion","prev_hash":"h1","hash":"h2","tool":"concept_read","outcome":"success"}`)},
	}
	src := func(cursor string, limit int) ([]hooks.SinkEvent, bool, error) {
		for i, e := range chain {
			if e.Hash == cursor {
				return chain[i+1:], false, nil
			}
		}
		return chain, false, nil
	}
	dir := t.TempDir()
	sk, err := reg.NewSink("example-governance/siem", src, nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := sk.Await(context.Background(), "h2"); err != nil {
		t.Fatalf("the service did not acknowledge the chain: %v", err)
	}
	// A redelivery of the same events (at least once) stores nothing twice.
	if err := s.storeEvents([]json.RawMessage{chain[0].Entry}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(s.events)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var ids []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e struct{ ID string }
		_ = json.Unmarshal(sc.Bytes(), &e)
		ids = append(ids, e.ID)
	}
	if strings.Join(ids, ",") != "e1,e2" {
		t.Errorf("stored %v, want each event once in chain order", ids)
	}
	cur, _ := os.ReadFile(filepath.Join(dir, "sink-example-governance.siem.cursor"))
	if strings.TrimSpace(string(cur)) != "h2" {
		t.Errorf("the cursor is %q, want h2", cur)
	}
}

// Every answer of the service fits the published schema of its point, and a
// request without the bearer or with another protocol version is refused.
func TestAnswersFitTheSchemas(t *testing.T) {
	s, _ := newService(t)
	h := s.routes()
	call := func(path, point, version, auth, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Cartographer-Hook", point)
		r.Header.Set("Cartographer-Hook-Version", version)
		r.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	audit := `{"version":1,"hook":"example-governance/siem","request_id":"0123456789abcdef0123456789abcdef","time":"2026-01-01T10:00:00Z","events":[{"version":2,"id":"5f2b","timestamp":"2026-01-01T09:59:59Z","prev_hash":"genesis","hash":"3b7e"}],"first_hash":"3b7e","last_hash":"3b7e","gap":false}`
	secret := `{"version":1,"hook":"example-governance/vault","request_id":"0123456789abcdef0123456789abcdef","time":"2026-01-01T10:00:00Z","kb":"work-kb","concept_id":"services/tickets","name":"API_TOKEN","key":"KEY","principal":{"id":"user","kind":"human","via":"","groups":null}}`
	for _, c := range []struct{ path, point, body string }{
		{"/audit", "audit_sink", audit},
		{"/secret", "secret_resolver", strings.Replace(secret, "KEY", "prod/tickets/api", 1)},
		{"/secret", "secret_resolver", strings.Replace(secret, "KEY", "prod/unknown", 1)},
	} {
		if err := hooktest.Validate(schemas, c.point, "request", []byte(c.body)); err != nil {
			t.Fatalf("the test's own request: %v", err)
		}
		w := call(c.path, c.point, "1", testToken, c.body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", c.path, w.Code, w.Body)
		}
		if err := hooktest.Validate(schemas, c.point, "response", bytes.TrimSpace(w.Body.Bytes())); err != nil {
			t.Errorf("%s: %v\n%s", c.path, err, w.Body)
		}
	}
	if w := call("/audit", "audit_sink", "1", "wrong", audit); w.Code != http.StatusUnauthorized {
		t.Errorf("a wrong bearer: status %d", w.Code)
	}
	if w := call("/audit", "audit_sink", "2", testToken, audit); w.Code != http.StatusBadRequest {
		t.Errorf("another protocol version: status %d", w.Code)
	}
	if w := call("/audit", "secret_resolver", "1", testToken, audit); w.Code != http.StatusBadRequest {
		t.Errorf("the wrong point on a route: status %d", w.Code)
	}
}

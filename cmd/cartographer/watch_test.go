package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// sseFrame is one server-sent event as apistream.go writes it.
func sseFrame(id, event, data string) string {
	var b strings.Builder
	if id != "" {
		b.WriteString("id: " + id + "\n")
	}
	b.WriteString("event: " + event + "\ndata: " + data + "\n\n")
	return b.String()
}

func changesData(head string, truncated bool, ids ...string) string {
	var cs []map[string]string
	for _, id := range ids {
		cs = append(cs, map[string]string{"id": id, "change": "modified", "last_author": "agent a", "last_at": "2026-12-18T10:00:00Z"})
	}
	raw, _ := json.Marshal(map[string]any{"from": "x", "head": head, "changes": map[string]any{"concepts": cs, "truncated": truncated}})
	return string(raw)
}

// streamServer answers each connection with the next script, and records the
// Last-Event-ID it was sent.
type streamServer struct {
	mu      sync.Mutex
	scripts []func(w http.ResponseWriter)
	seen    []string
}

func (s *streamServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n := len(s.seen)
	s.seen = append(s.seen, r.Header.Get("Last-Event-ID"))
	s.mu.Unlock()
	if n >= len(s.scripts) {
		<-r.Context().Done()
		return
	}
	s.scripts[n](w)
}

func streamOf(frames ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "retry: 10\n\n"+strings.Join(frames, ""))
	}
}

func newTestWatcher(t *testing.T, url string) (*watcher, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, log bytes.Buffer
	return &watcher{url: url, kb: "kb-a", out: &out, log: &log, hc: &http.Client{}}, &out, &log
}

func runWatcher(t *testing.T, w *watcher, d time.Duration) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return w.run(ctx)
}

func TestWatchPrintsTheScopeAndResumesFromItsCursor(t *testing.T) {
	prev := watchBackoffMax
	watchBackoffMax = 10 * time.Millisecond
	defer func() { watchBackoffMax = prev }()
	srv := &streamServer{scripts: []func(http.ResponseWriter){
		streamOf(
			sseFrame("c1", "hello", `{"head":"c1","kb":"kb-a"}`),
			sseFrame("c2", "changes", changesData("c2", false, "forum/general", "notes/x")),
			sseFrame("", "end", `{"reason":"max_age"}`),
		),
		streamOf(
			sseFrame("c3", "changes", changesData("c3", true)),
			sseFrame("", "reset", `{"head":"c9","reason":"gap"}`),
		),
	}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	w, out, _ := newTestWatcher(t, ts.URL)
	w.scope = "forum/"
	if code := runWatcher(t, w, 3*time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := "change c2 kb-a forum/general modified agent a\nreset c3 kb-a truncated\nreset c9 kb-a gap\n"
	if out.String() != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", out.String(), want)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	// The first connection has no cursor; after max_age it resumes from c2;
	// after the reset it resumes from the reset's head.
	if len(srv.seen) < 3 || srv.seen[0] != "" || srv.seen[1] != "c2" || srv.seen[2] != "c9" {
		t.Errorf("Last-Event-ID per connection: %q", srv.seen)
	}
}

func TestWatchOnceAndJSON(t *testing.T) {
	srv := &streamServer{scripts: []func(http.ResponseWriter){streamOf(
		sseFrame("c1", "hello", `{"head":"c1","kb":"kb-a"}`),
		sseFrame("c2", "changes", changesData("c2", false, "a/one", "a/two")),
	)}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	w, out, _ := newTestWatcher(t, ts.URL)
	w.once, w.json, w.cursor = true, true, "c0"
	if code := runWatcher(t, w, 5*time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	// --once ends after the whole batch: both concepts share its cursor.
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want the batch's two lines: %q", out.String())
	}
	var line map[string]string
	if err := json.Unmarshal([]byte(lines[1]), &line); err != nil {
		t.Fatalf("a JSON line: %q", lines[1])
	}
	if line["event"] != "change" || line["id"] != "a/two" || line["cursor"] != "c2" || line["author"] != "agent a" {
		t.Errorf("line %v", line)
	}
	if srv.seen[0] != "c0" {
		t.Errorf("--since is the first Last-Event-ID: %q", srv.seen[0])
	}
}

func TestWatchStopsOnWhatARetryCannotFix(t *testing.T) {
	for name, tc := range map[string]struct {
		handler func(w http.ResponseWriter)
		want    string
	}{
		"404":            {func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, "api.enabled: true"},
		"403":            {func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) }, "may not read KB kb-a"},
		"400":            {func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadRequest) }, "refused the request (HTTP 400)"},
		"401":            {func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) }, "refused the token"},
		"not a stream":   {func(w http.ResponseWriter) { w.Header().Set("Content-Type", "text/html") }, "not an event stream"},
		"token expired":  {streamOf(sseFrame("", "end", `{"reason":"token_expired"}`)), "expired or was revoked"},
		"access changed": {streamOf(sseFrame("", "end", `{"reason":"access_changed"}`)), "no longer reads it"},
	} {
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(&streamServer{scripts: []func(http.ResponseWriter){tc.handler}})
			defer ts.Close()
			w, out, log := newTestWatcher(t, ts.URL)
			if code := runWatcher(t, w, 5*time.Second); code != 2 {
				t.Fatalf("exit %d, want 2", code)
			}
			if !strings.Contains(log.String(), tc.want) || out.Len() != 0 {
				t.Errorf("stderr %q, stdout %q", log.String(), out.String())
			}
		})
	}
}

func TestWatchRetriesADroppedConnection(t *testing.T) {
	prev := watchBackoffMax
	watchBackoffMax = 10 * time.Millisecond
	defer func() { watchBackoffMax = prev }()
	srv := &streamServer{scripts: []func(http.ResponseWriter){
		func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) },
		streamOf(sseFrame("c1", "hello", `{"head":"c1","kb":"kb-a"}`)), // then the connection drops
		streamOf(sseFrame("c2", "changes", changesData("c2", false, "x/y"))),
	}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	w, out, log := newTestWatcher(t, ts.URL)
	w.once = true
	if code := runWatcher(t, w, 5*time.Second); code != 0 {
		t.Fatalf("exit %d; stderr %s", code, log.String())
	}
	if out.String() != "change c2 kb-a x/y modified agent a\n" || srv.seen[2] != "c1" {
		t.Errorf("stdout %q, cursors %q", out.String(), srv.seen)
	}
	if !strings.Contains(log.String(), "status 502") || !strings.Contains(log.String(), "reconnecting") {
		t.Errorf("stderr %q", log.String())
	}
}

func TestWatchUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"--kb", "a,b"}, {"--kb", "a", "extra"}, {"--kb", "a", "--output", "xml"},
		{"--kb", "a", "--url", "http://127.0.0.1:1", "--once", "--since", "a b\nc"},
		{"--kb", "all"}, {"--kb", "a b"}} {
		if code := cmdWatch(args); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}

// A truncated batch prints what it carries in scope, then a reset that --scope
// never filters; a 429 is retried at its Retry-After; an empty hello id keeps
// the cursor the run had.
func TestWatchTruncationRetryAfterAndAnEmptyHello(t *testing.T) {
	srv := &streamServer{scripts: []func(http.ResponseWriter){
		func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		},
		streamOf(
			sseFrame("", "hello", `{"head":"","kb":"kb-a"}`),
			sseFrame("c5", "changes", changesData("c5", true, "other/x", "forum/y")),
		),
	}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	w, out, log := newTestWatcher(t, ts.URL)
	w.scope, w.cursor, w.once = "forum/", "c4", true
	start := time.Now()
	if code := runWatcher(t, w, 5*time.Second); code != 0 {
		t.Fatalf("exit %d; stderr %s", code, log.String())
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Error("the 429 was retried before its Retry-After")
	}
	if want := "change c5 kb-a forum/y modified agent a\nreset c5 kb-a truncated\n"; out.String() != want {
		t.Errorf("stdout %q, want %q", out.String(), want)
	}
	if srv.seen[1] != "c4" {
		t.Errorf("the retry lost the cursor: %q", srv.seen)
	}
}

// An older server shows some readers no cursor: a reconnection without one
// says that changes may be missing.
func TestWatchResetsAfterAReconnectionWithNoCursor(t *testing.T) {
	prev := watchBackoffMax
	watchBackoffMax = 10 * time.Millisecond
	defer func() { watchBackoffMax = prev }()
	hello := sseFrame("", "hello", `{"head":"","kb":"kb-a"}`)
	srv := &streamServer{scripts: []func(http.ResponseWriter){
		streamOf(hello, sseFrame("", "end", `{"reason":"max_age"}`)),
		streamOf(hello),
	}}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	w, out, log := newTestWatcher(t, ts.URL)
	w.once = true
	if code := runWatcher(t, w, 5*time.Second); code != 0 {
		t.Fatalf("exit %d; stderr %s", code, log.String())
	}
	if out.String() != "reset - kb-a reconnected\n" {
		t.Errorf("stdout %q", out.String())
	}
	if !strings.Contains(log.String(), "the token can read yet") || strings.Contains(log.String(), "empty KB") {
		t.Errorf("stderr %q", log.String())
	}
}

// A reset with no cursor prints "-", and --since takes it as none.
func TestWatchDashIsNoCursor(t *testing.T) {
	srv := &streamServer{scripts: []func(http.ResponseWriter){streamOf(
		sseFrame("", "reset", `{"head":"","reason":"unknown_cursor"}`),
	)}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","mount_mode":"routed","routed_path":"/mcp/routed"}`))
			return
		}
		srv.ServeHTTP(w, r)
	}))
	defer ts.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = pw
	defer func() { os.Stdout = stdout }()
	code := cmdWatch([]string{"--url", ts.URL + "/mcp", "--kb", "kb-a", "--since", "-", "--once"})
	_ = pw.Close()
	raw, _ := io.ReadAll(pr)
	if out := string(raw); code != 0 || out != "reset - kb-a unknown_cursor\n" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.seen) != 1 || srv.seen[0] != "" {
		t.Errorf("Last-Event-ID: %q", srv.seen)
	}
}

// An event that never decodes ends the run, --once passes over a batch with
// nothing in scope, and a Retry-After date is honoured.
func TestWatchUndecodableOnceOutOfScopeAndRetryDate(t *testing.T) {
	prev := watchBackoffMax
	watchBackoffMax = 10 * time.Millisecond
	t.Cleanup(func() { watchBackoffMax = prev })
	bad := streamOf(sseFrame("c2", "changes", `not json`))
	ts := httptest.NewServer(&streamServer{scripts: []func(http.ResponseWriter){bad, bad, bad}})
	defer ts.Close()
	w, _, log := newTestWatcher(t, ts.URL)
	if code := runWatcher(t, w, 5*time.Second); code != 2 || !strings.Contains(log.String(), "3 times in a row") {
		t.Errorf("exit %d, stderr %q", code, log.String())
	}

	ts2 := httptest.NewServer(&streamServer{scripts: []func(http.ResponseWriter){streamOf(
		sseFrame("c2", "changes", changesData("c2", false, "other/x")),
		sseFrame("c3", "changes", changesData("c3", false, "forum/y")),
	)}})
	defer ts2.Close()
	w, out, _ := newTestWatcher(t, ts2.URL)
	w.scope, w.once, w.cursor = "forum/", true, "c1"
	if code := runWatcher(t, w, 5*time.Second); code != 0 || out.String() != "change c3 kb-a forum/y modified agent a\n" {
		t.Errorf("exit %d, stdout %q", code, out.String())
	}

	for _, v := range []string{time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), "86400", "9300000000"} {
		ts3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", v)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		w, _, _ = newTestWatcher(t, ts3.URL)
		var ra *watchRetryAfter
		if err := w.connect(context.Background()); !errors.As(err, &ra) || ra.after != watchRetryAfterMax {
			t.Errorf("Retry-After %q: %v, %+v", v, err, ra)
		}
		ts3.Close()
	}
}

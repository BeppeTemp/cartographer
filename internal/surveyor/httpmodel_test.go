package surveyor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const canary = "sk-canary-0123456789"

func TestRetryWait(t *testing.T) {
	tr := &transport{retryDelay: time.Second}
	for _, c := range []struct {
		n    int
		hdr  string
		want time.Duration
	}{
		{0, "", time.Second}, {1, "", 2 * time.Second},
		{0, "5", 5 * time.Second}, {0, "999", 30 * time.Second},
		{0, "Wed, 21 Oct 2026 07:28:00 GMT", time.Second}, // date form ignored
	} {
		if got := tr.retryWait(c.n, c.hdr); got != c.want {
			t.Errorf("retryWait(%d,%q) = %v, want %v", c.n, c.hdr, got, c.want)
		}
	}
}

func newTestTransport(t *testing.T, url string, opts ...Option) *transport {
	t.Helper()
	tr, err := newTransport(url, canary, "m", append(opts, WithRetryDelay(time.Millisecond)))
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestTransport_RetryThenSuccess(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(503 - calls%2*74) // 502 then 503/429 mix
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	out, err := newTestTransport(t, srv.URL).post(context.Background(), "/x", nil, []byte("{}"))
	if err != nil || string(out) != "ok" || calls != 3 {
		t.Fatalf("out=%q err=%v calls=%d", out, err, calls)
	}
}

func TestTransport_ExhaustedFinalAndAuth(t *testing.T) {
	for _, c := range []struct {
		status, calls int
		auth          bool
	}{{500, 3, false}, {400, 1, false}, {401, 1, true}, {403, 1, true}} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(strings.Repeat("x", 5000) + canary))
		}))
		_, err := newTestTransport(t, srv.URL).post(context.Background(), "/x", nil, []byte("{}"))
		srv.Close()
		if err == nil || calls != c.calls || errors.Is(err, ErrModelAuth) != c.auth {
			t.Errorf("status %d: err=%v calls=%d", c.status, err, calls)
		}
		if err != nil && (strings.Contains(err.Error(), canary) || len(err.Error()) > 700) {
			t.Errorf("status %d: error not capped/scrubbed (len %d)", c.status, len(err.Error()))
		}
	}
}

func TestTransport_CancelMidBackoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	tr, _ := newTransport(srv.URL, canary, "m", []Option{WithRetryDelay(time.Minute)})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start := time.Now()
	if _, err := tr.post(ctx, "/x", nil, nil); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestTransport_URLGateAndRedirect(t *testing.T) {
	if _, err := newTransport("http://example.com/v1", "k", "m", nil); err == nil {
		t.Error("plain http to a non-loopback host accepted")
	}
	if _, err := newTransport("http://example.com/v1", "k", "m", []Option{WithAllowInsecureHTTP(true)}); err != nil {
		t.Errorf("opt-in refused: %v", err)
	}
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("x-api-key") + r.Header.Get("Authorization")
		_, _ = w.Write([]byte("ok"))
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	h := map[string]string{"x-api-key": canary, "Authorization": "Bearer " + canary}
	if _, err := newTestTransport(t, redir.URL).post(context.Background(), "/x", h, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if leaked != "" {
		t.Errorf("credential followed the redirect: %q", leaked)
	}
}

// The key echoed across the 512-byte cut must not leave a prefix of itself.
func TestTransport_KeyStraddlingTheErrorCutIsScrubbed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(strings.Repeat("x", maxErrorBody-8) + canary))
	}))
	defer srv.Close()
	_, err := newTestTransport(t, srv.URL).post(context.Background(), "/x", nil, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), canary[:6]) {
		t.Errorf("a prefix of the key survived the cut: %v", err)
	}
}

func TestTransport_InsecureRefusalNamesTheSurveyorOverride(t *testing.T) {
	_, err := newTransport("http://example.com/v1", "k", "m", nil)
	if err == nil || !strings.Contains(err.Error(), "WithAllowInsecureHTTP") ||
		strings.Contains(err.Error(), "connect") || strings.Contains(err.Error(), "bearer") {
		t.Fatalf("err = %v", err)
	}
}

func TestTransport_CallerClientWithoutTimeoutGetsTheDefault(t *testing.T) {
	caller := &http.Client{}
	tr, err := newTransport("http://127.0.0.1:1", "k", "m", []Option{WithHTTPClient(caller)})
	if err != nil {
		t.Fatal(err)
	}
	if tr.hc.Timeout != defaultTimeout || caller.Timeout != 0 {
		t.Errorf("timeout = %v (caller's %v)", tr.hc.Timeout, caller.Timeout)
	}
	short, _ := newTransport("http://127.0.0.1:1", "k", "m", []Option{WithHTTPClient(&http.Client{Timeout: time.Second})})
	if short.hc.Timeout != time.Second {
		t.Errorf("a caller's own timeout was replaced: %v", short.hc.Timeout)
	}
}

func TestTransport_ServerErrorsAndTimeoutsAreUnavailable(t *testing.T) {
	for _, status := range []int{500, 502, 529} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		_, err := newTestTransport(t, srv.URL).post(context.Background(), "/x", nil, []byte("{}"))
		srv.Close()
		if !errors.Is(err, ErrModelUnavailable) {
			t.Errorf("status %d: %v is not ErrModelUnavailable", status, err)
		}
	}
	for _, status := range []int{400, 404, 429} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		_, err := newTestTransport(t, srv.URL).post(context.Background(), "/x", nil, []byte("{}"))
		srv.Close()
		if errors.Is(err, ErrModelUnavailable) {
			t.Errorf("status %d: a refused request is not an outage: %v", status, err)
		}
	}
	// A refused connection is a transport failure.
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	if _, err := newTestTransport(t, url).post(context.Background(), "/x", nil, []byte("{}")); !errors.Is(err, ErrModelUnavailable) {
		t.Errorf("transport failure: %v", err)
	}
}

// A client-side timeout may still be billed by the provider: each timed-out
// attempt is charged an estimate, and a refused request is charged nothing.
func TestComplete_TimedOutAttemptsAreCharged(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	m, err := NewOpenAI(srv.URL, "", "m", WithHTTPClient(&http.Client{Timeout: 30 * time.Millisecond}), WithRetryDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := m.Complete(context.Background(), Request{Messages: []Message{{Role: RoleUser, Text: strings.Repeat("x", 4000)}}})
	if err == nil || !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if resp.Usage.InputTokens < 3*1000 || !resp.Usage.Estimated {
		t.Errorf("usage = %+v, want an estimate for each of %d timed-out attempts", resp.Usage, maxAttempts)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	defer bad.Close()
	m, _ = NewOpenAI(bad.URL, "", "m", WithRetryDelay(time.Millisecond))
	if resp, err = m.Complete(context.Background(), Request{}); err == nil || resp.Usage != (Usage{}) {
		t.Errorf("a refused request was charged: %+v %v", resp.Usage, err)
	}
}

// A call that answers after a timed-out attempt still pays for that attempt (#2633).
func TestComplete_TimedOutAttemptBeforeAnAnswerIsCharged(t *testing.T) {
	var n int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
	}))
	defer srv.Close()
	defer close(release)
	m, err := NewOpenAI(srv.URL, "", "m", WithHTTPClient(&http.Client{Timeout: 100 * time.Millisecond}), WithRetryDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := m.Complete(context.Background(), Request{Messages: []Message{{Role: RoleUser, Text: strings.Repeat("x", 4000)}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage.InputTokens < 1000+10 || !resp.Usage.Estimated {
		t.Errorf("usage = %+v, want the timed-out attempt added", resp.Usage)
	}
}

package surveyor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const canary = "sk-canary-0123456789"

// logSink collects what a model client writes to the Surveyor's log: the one
// place the endpoint's own text of a failed call may be quoted.
type logSink struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *logSink) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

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

// headerServer records the headers of every request and answers ok.
func headerServer(t *testing.T) (*httptest.Server, *[]http.Header) {
	t.Helper()
	got := &[]http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = append(*got, r.Header.Clone())
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

var testHeaders = map[string]string{"X-Example-Tenant": "tenant-canary-a", "x-gateway-key": "gateway-canary-b"}

var providerHeaders = map[string]string{"x-api-key": canary, "Authorization": "Bearer " + canary}

func assertStripped(t *testing.T, h http.Header) {
	t.Helper()
	for _, name := range []string{"X-Example-Tenant", "X-Gateway-Key", "x-api-key", "Authorization"} {
		if v := h.Get(name); v != "" {
			t.Errorf("%s followed the redirect: %q", name, v)
		}
	}
}

// AC-model-headers-1
func TestTransport_ConfiguredHeadersAreSent(t *testing.T) {
	srv, got := headerServer(t)
	in := maps.Clone(testHeaders)
	opt := WithHeaders(in)
	in["X-Example-Tenant"] = "changed after"
	if _, err := newTestTransport(t, srv.URL, opt).post(context.Background(), "/x", nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	for name, v := range testHeaders {
		if g := (*got)[0].Get(name); g != v {
			t.Errorf("%s = %q, want %q", name, g, v)
		}
	}
}

// AC-model-headers-1
func TestTransport_ProviderHeaderWins(t *testing.T) {
	for _, h := range []map[string]string{
		{"x-api-key": "other-canary"},
		{"anthropic-version": "other-canary"},
		{"X-Tenant": "other-canary", "x-tenant": "other-canary"},
	} {
		_, err := newTransport("http://127.0.0.1:1", canary, "m", []Option{WithHeaders(h)})
		if err == nil || strings.Contains(err.Error(), "other-canary") {
			t.Errorf("%d headers: err = %v", len(h), err)
		}
	}
	srv, got := headerServer(t)
	m, err := NewAnthropic(srv.URL, canary, "m", WithHeaders(testHeaders))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = m.Complete(context.Background(), Request{}) // "ok" is not JSON: only the request matters
	h := (*got)[0]
	if h.Get("x-api-key") != canary || h.Get("anthropic-version") != "2023-06-01" || h.Get("X-Example-Tenant") != "tenant-canary-a" {
		t.Errorf("headers = %v", h)
	}
}

// AC-model-headers-2
func TestTransport_RefusedHeaderNames(t *testing.T) {
	const value = "value-canary-zz"
	refuse := func(headers map[string]string, want string) {
		t.Helper()
		_, err := newTransport("http://127.0.0.1:1", canary, "m", []Option{WithHeaders(headers)})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "value-canary") {
			t.Errorf("want an error naming %q and no value, got %v", want, err)
		}
	}
	for _, name := range []string{
		"Authorization", "x-api-key", "anthropic-version", "Content-Type", "Host", "Content-Length",
		"Transfer-Encoding", "Connection", "Proxy-Authorization", "Cookie", "Accept-Encoding",
		"Content-Encoding", "Keep-Alive", "TE", "Trailer", "Upgrade", "Proxy-Connection",
		"Proxy-Authenticate", "Expect", "Anthropic-Beta",
	} {
		for _, n := range []string{strings.ToLower(name), strings.ToUpper(name), alternateCase(name)} {
			refuse(map[string]string{n: value}, strconv.Quote(n))
		}
	}
	refuse(map[string]string{"Authorization": value}, "api_key_env")
	refuse(map[string]string{"X-Api-Key": value}, "api_key_env")
	for _, n := range []string{"X Tenant", "X:Tenant", "X-Ténant", strings.Repeat("a", 65), ""} {
		refuse(map[string]string{n: value}, strconv.Quote(n))
	}
	many := map[string]string{}
	for i := range MaxModelHeaders + 1 {
		many["X-H"+strconv.Itoa(i)] = value
	}
	refuse(many, "at most 16")
	refuse(map[string]string{"X-Long": value + strings.Repeat("v", 1025-len(value))}, "X-Long")

	delete(many, "X-H0")
	many[strings.Repeat("a", 64)] = strings.Repeat("v", 1024)
	delete(many, "X-H1")
	for _, n := range []string{"User-Agent", "Accept"} {
		refuse(map[string]string{n: "value-canary\n"}, n) // allowed name, so the value is judged
		if r := refusedHeader(n); r != "" {
			t.Errorf("%s refused: %s", n, r)
		}
	}
	newTestTransport(t, "http://127.0.0.1:1", WithHeaders(many))
}

func alternateCase(s string) string {
	b := []byte(strings.ToLower(s))
	for i := 1; i < len(b); i += 2 {
		b[i] = strings.ToUpper(string(b[i]))[0]
	}
	return string(b)
}

// AC-model-headers-2
func TestTransport_HeaderValueControlCharacters(t *testing.T) {
	for _, bad := range []string{"\r", "\n", "\x00", "\x01", "\x7f"} {
		_, err := newTransport("http://127.0.0.1:1", canary, "m",
			[]Option{WithHeaders(map[string]string{"X-Tenant": "value-canary" + bad + "tail"})})
		if err == nil || !strings.Contains(err.Error(), "X-Tenant") || strings.Contains(err.Error(), "value-canary") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
	newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Tab": "a\tb", "X-Utf8": "à"}))
}

// AC-model-headers-3
func TestTransport_RedirectDropsConfiguredHeaders(t *testing.T) {
	other, got := headerServer(t)
	redir := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer redir.Close()
	tr := newTestTransport(t, redir.URL, WithHeaders(testHeaders))
	if _, err := tr.post(context.Background(), "/x", providerHeaders, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	assertStripped(t, (*got)[0])
}

// AC-model-headers-3
func TestTransport_RedirectBackToTheFirstHostStaysStripped(t *testing.T) {
	var back http.Header
	var first string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, first+"/back", http.StatusTemporaryRedirect)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/back" {
			back = r.Header.Clone()
			return
		}
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	first = srv.URL
	tr := newTestTransport(t, srv.URL, WithHeaders(testHeaders))
	if _, err := tr.post(context.Background(), "/x", providerHeaders, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if back == nil {
		t.Fatal("the chain never came back")
	}
	assertStripped(t, back)
}

// AC-model-headers-3
func TestTransport_RedirectPortChangeAndUpgrade(t *testing.T) {
	var kept http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			kept = r.Header.Clone()
			return
		}
		http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	tr := newTestTransport(t, srv.URL, WithHeaders(testHeaders))
	if _, err := tr.post(context.Background(), "/x", providerHeaders, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if kept.Get("X-Example-Tenant") != "tenant-canary-a" || kept.Get("x-api-key") != canary {
		t.Errorf("a redirect inside the endpoint lost headers: %v", kept)
	}

	req := func(u string) *http.Request { return httptest.NewRequest(http.MethodPost, u, nil) }
	for _, c := range []struct {
		from, to string
		left     bool
	}{
		{"http://gw/a", "https://gw/a", false},
		{"http://GW/a", "http://gw/b", false},
		{"http://gw/a", "http://gw:8443/a", true},
		{"http://gw/a", "http://other/a", true},
	} {
		if got := leftHost(req(c.to), []*http.Request{req(c.from)}); got != c.left {
			t.Errorf("leftHost(%s, %s) = %v", c.from, c.to, got)
		}
	}
}

// AC-model-headers-4
func TestTransport_ErrorsNeverHoldAHeaderValue(t *testing.T) {
	echo := func(r *http.Request) string {
		var b strings.Builder
		for name := range testHeaders {
			b.WriteString(r.Header.Get(name) + " ")
		}
		return b.String()
	}
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/whole":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(echo(r)))
		case "/cut":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(strings.Repeat("x", maxErrorBody-8) + echo(r)))
		case "/closed": // Go quotes a malformed status line in its error.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_, _ = conn.Write([]byte(echo(r) + "\r\n\r\n"))
				_ = conn.Close()
			}
		default:
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
	}))
	defer srv.Close()
	defer close(release)
	tr := newTestTransport(t, srv.URL, WithHeaders(testHeaders))
	for _, path := range []string{"/whole", "/cut", "/closed", "/slow"} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, err := tr.post(ctx, path, nil, []byte("{}"))
		cancel()
		if err == nil {
			t.Fatalf("%s: expected an error", path)
		}
		text := fmt.Sprintf("%v %+v %#v", err, err, err)
		for _, v := range testHeaders {
			if strings.Contains(text, v[:6]) {
				t.Errorf("%s: a value or its prefix is in %s", path, text)
			}
		}
	}

	// One character, and a value Go trims before sending it.
	var sink logSink
	short := newTestTransport(t, srv.URL, WithLogf(sink.logf), WithHeaders(map[string]string{"X-Example-Tenant": "7"}))
	_, err := short.post(context.Background(), "/whole", nil, nil)
	if err == nil || strings.Contains(err.Error(), "7") || strings.Contains(sink.String(), "7 ") || !strings.Contains(sink.String(), "[redacted]") {
		t.Errorf("one-character value: %v, log %q", err, sink.String())
	}
	sink = logSink{}
	padded := newTestTransport(t, srv.URL, WithLogf(sink.logf), WithHeaders(map[string]string{"X-Example-Tenant": " padded-canary "}))
	if _, err := padded.post(context.Background(), "/whole", nil, nil); err == nil || strings.Contains(err.Error(), "padded-canary") || strings.Contains(sink.String(), "padded-canary") {
		t.Errorf("trimmed value: %v, log %q", err, sink.String())
	}
}

// A server that echoes a value inside a JSON string, or a Go error that quotes
// it, holds the escaped form and not the value.
func TestTransport_EscapedEchoesAreScrubbed(t *testing.T) {
	const value = "canary\"q\\b\t<h>/é"
	quoted := func(s string) string { return s[1 : len(s)-1] }
	html, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	plain := `canary\"q\\b\t<h>/é`
	tr := newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Example-Tenant": value}))
	for name, echo := range map[string]string{
		"json":            quoted(string(html)),
		"json, no html":   plain,
		"json, slash":     strings.ReplaceAll(plain, "/", `\/`),
		"go quoted":       quoted(strconv.Quote(value)),
		"go quoted ascii": quoted(strconv.QuoteToASCII(value)),
	} {
		if got := tr.scrub("<" + echo + ">"); got != "<[redacted]>" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A gateway may echo a secret in a JSON error body with any valid escape.
func TestTransport_EscapedErrorBodiesAreScrubbed(t *testing.T) {
	const secret = "canary\"q/s<=' \té😀"
	rows := map[string]string{
		"raw":                secret,
		"short and \\u00xx":  `canary\u0022q\u002fs\u003c=' \té😀`,
		"gson":               `canary\"q/s\u003c\u003d\u0027 \té😀`,
		"uppercase hex":      `canary\u0022q\u002Fs\u003C\u003D\u0027 \u0009\u00E9\uD83D\uDE00`,
		"surrogate pair":     `canary\"q\/s<=' \t\u00e9\ud83d\ude00`,
		"every byte escaped": `\u0063\u0061\u006e\u0061\u0072\u0079\u0022\u0071\u002f\u0073\u003c\u003d\u0027\u0020\u0009\u00e9\ud83d\ude00`,
	}
	var body string
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	var sink logSink
	header := WithHeaders(map[string]string{"X-Example-Tenant": secret})
	clients := map[string]func(key string, opts ...Option) (Model, error){
		"anthropic": func(key string, opts ...Option) (Model, error) { return NewAnthropic(srv.URL, key, "m", opts...) },
		"openai":    func(key string, opts ...Option) (Model, error) { return NewOpenAI(srv.URL, key, "m", opts...) },
	}
	for provider, build := range clients {
		for where, args := range map[string]struct {
			key  string
			opts []Option
		}{"key": {secret, nil}, "header": {"", []Option{header}}} {
			model, err := build(args.key, append(args.opts, WithRetryDelay(time.Millisecond), WithLogf(sink.logf))...)
			if err != nil {
				t.Fatal(err)
			}
			for form, echo := range rows {
				for _, code := range []int{400, 500} {
					// The second echo straddles the cut.
					for _, pad := range []int{0, maxErrorBody - 30} {
						status, body = code, `{"error":"`+strings.Repeat("x", pad)+echo+`"}`
						sink = logSink{}
						_, err := model.Complete(context.Background(), Request{})
						// The error is the KB's text: the status and nothing of the body.
						if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d;", code)) || strings.Contains(err.Error(), "error") ||
							strings.Contains(err.Error(), "canary") || strings.Contains(err.Error(), "xxx") {
							t.Errorf("%s %s %s %d pad %d: %v", provider, where, form, code, pad, err)
						}
						// The log is where the scrubbed body is.
						want := fmt.Sprintf(`HTTP %d: {"error":"%s`, code, strings.Repeat("x", pad))
						if pad == 0 {
							want += `[redacted]"}`
						}
						if got := sink.String(); !strings.Contains(got, want) || strings.Contains(got, "canary") || strings.Contains(got, `\u00`) {
							t.Errorf("%s %s %s %d pad %d: log %q", provider, where, form, code, pad, got)
						}
					}
				}
			}
		}
	}
}

// A gateway may wrap an upstream error body as a string of its own JSON error,
// which escapes an echoed secret once more at every layer.
func TestTransport_NestedEscapedEchoesAreScrubbed(t *testing.T) {
	const secret = "canary\"q/s<"
	tr := newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Example-Tenant": secret}))
	for name, echo := range map[string]string{
		"quote":         `canary\"q/s<`,
		"slash":         `canary\"q\/s<`,
		"unicode":       `canary\u0022q\u002fs\u003c`,
		"uppercase hex": `canary\"q\u002Fs\u003C`,
	} {
		for depth := 2; depth <= 4; depth++ {
			// One more JSON string around the echo of the upstream.
			wrapped, err := json.Marshal(echo)
			if err != nil {
				t.Fatal(err)
			}
			echo = string(wrapped[1 : len(wrapped)-1])
			if got := tr.scrub("<" + echo + ">"); got != "<[redacted]>" {
				t.Errorf("%s depth %d: %s", name, depth, got)
			}
		}
	}
	// A quote behind n layers: each \u005c decodes to the backslash of the next.
	deep := func(n int) string { return `canary\` + strings.Repeat("u005c", n-1) + `u0022q/s<` }
	if got := tr.scrub(deep(maxUnescapeDepth)); got != "[redacted]" {
		t.Errorf("at the limit: %s", got)
	}
	if got := tr.scrub(deep(maxUnescapeDepth + 2)); strings.Contains(got, "canary") {
		t.Errorf("over the limit: %s", got)
	}
}

// Go sends a key without the blanks around it, so a server echoes it that way.
func TestTransport_BlankPaddedKeyEchoesAreScrubbed(t *testing.T) {
	const bare = `canary"key`
	var body string
	var sink logSink
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	for name, key := range map[string]string{"trailing space": bare + " ", "trailing tab": bare + "\t", "leading space": " " + bare} {
		anthropic, err := NewAnthropic(srv.URL, key, "m", WithLogf(sink.logf))
		if err != nil {
			t.Fatal(err)
		}
		openai, err := NewOpenAI(srv.URL, key, "m", WithLogf(sink.logf))
		if err != nil {
			t.Fatal(err)
		}
		for provider, model := range map[string]Model{"anthropic": anthropic, "openai": openai} {
			for form, echo := range map[string]string{"plain": "<" + bare + ">", "json": `{"error":"<canary\"key>"}`} {
				body = echo
				sink = logSink{}
				_, err := model.Complete(context.Background(), Request{})
				if err == nil || strings.Contains(err.Error(), "canary") || !strings.Contains(sink.String(), "<[redacted]>") || strings.Contains(sink.String(), "canary") {
					t.Errorf("%s %s %s: %v, log %q", name, provider, form, err, sink.String())
				}
			}
		}
	}
}

// The key echoed across the 512-byte cut must not leave a prefix of itself.
func TestTransport_KeyStraddlingTheErrorCutIsScrubbed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(strings.Repeat("x", maxErrorBody-8) + canary))
	}))
	defer srv.Close()
	var sink logSink
	_, err := newTestTransport(t, srv.URL, WithLogf(sink.logf)).post(context.Background(), "/x", nil, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), canary[:6]) || strings.Contains(sink.String(), canary[:6]) {
		t.Errorf("a prefix of the key survived the cut: %v, log %q", err, sink.String())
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

// AC-gate-steadier-4
func TestHexValueBoundsAnEightDigitEscape(t *testing.T) {
	for digits, want := range map[string]rune{
		"00000041": 'A',
		"0010FFFF": utf8.MaxRune,
		"00110000": utf8.RuneError,
		"7FFFFFFF": utf8.RuneError,
		"80000000": utf8.RuneError,
		"FFFFFFFF": utf8.RuneError,
	} {
		if got, ok := hexValue(digits, 8); !ok || got != want {
			t.Errorf("hexValue(%q) = %U, %t, want %U", digits, got, ok, want)
		}
	}
}

// AC-explicit-byte-escape-1
func TestUnescapeTwoDigitEscape(t *testing.T) {
	for in, want := range map[string]string{
		`\x41`: "\x41",
		`\xff`: "\xff",
		`\xFF`: "\xff",
		`\x00`: "\x00",
		`\x4`:  `\x4`,
		`\xzz`: `\xzz`,
		`\x+1`: `\x+1`,
	} {
		if got, _, _ := unescape(in); got != want {
			t.Errorf("unescape(%q) = %q, want %q", in, got, want)
		}
	}
}

package surveyor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Spellings of a value in an error text, each one function of the value.
var encodings = map[string]func(string) string{
	"raw":         func(s string) string { return s },
	"query":       url.QueryEscape,
	"path":        url.PathEscape,
	"every byte":  func(s string) string { return percentAll(s) },
	"html":        html.EscapeString,
	"decimal":     func(s string) string { return entitiesAll(s, "&#%d;") },
	"hexadecimal": func(s string) string { return entitiesAll(s, "&#x%X;") },
	"json":        jsonString,
	// Layers, in the order a gateway would add them.
	"json in percent": func(s string) string { return url.QueryEscape(jsonString(s)) },
	"percent in json": func(s string) string { return jsonString(url.QueryEscape(s)) },
	"html in json":    func(s string) string { return jsonString(html.EscapeString(s)) },
	"json in html":    func(s string) string { return html.EscapeString(jsonString(s)) },
	"three layers":    func(s string) string { return url.QueryEscape(jsonString(html.EscapeString(s))) },
	"percent thrice":  func(s string) string { return url.QueryEscape(url.QueryEscape(url.QueryEscape(s))) },
	"every byte, json": func(s string) string {
		return jsonString(percentAll(s))
	},
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

func percentAll(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

func entitiesAll(s string, format string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, format, r)
	}
	return b.String()
}

// Values a key or a header may hold. The ones with escapes in them are echoed
// as they are and in every spelling too.
var encodedSecrets = map[string]string{
	"plain":            "sk-fake_CANARY-0123",
	"base64 alphabet":  "fakeCANARY+ab/cd==",
	"ampersand":        "fakeCANARY&x<y",
	"spaces":           "fake CANARY x",
	"percent escape":   "fakeCANARY%41b",
	"entity":           "fakeCANARY&amp;b",
	"unicode escape":   `fakeCANARY\u0041b`,
	"all three":        `fake%41CANARY&amp;b\u0041\/`,
	"backslash escape": `fakeCANARY\/b\"c`,
}

// A secret is redacted whatever the spelling an endpoint repeats it in, and
// whatever escapes the secret itself holds.
func TestTransport_EncodedEchoesAreScrubbed(t *testing.T) {
	for secretName, secret := range encodedSecrets {
		tr := newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Example-Tenant": secret}))
		for name, enc := range encodings {
			echo := enc(secret)
			if got := tr.scrub("<" + echo + ">"); got != "<[redacted]>" {
				t.Errorf("%s, %s: %q -> %q", secretName, name, echo, got)
			}
			// Twice in a text, raw and in the spelling.
			if got := tr.scrub(secret + " | " + echo); got != "[redacted] | [redacted]" {
				t.Errorf("%s, %s, twice: %q", secretName, name, got)
			}
		}
	}
}

// The words of a "<scheme> <secret>" value: a server may repeat the second alone.
func TestTransport_SecondWordOfASchemeValueIsScrubbed(t *testing.T) {
	const word = "fakeCANARY+ab/cd="
	tr := newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Example-Tenant": "Token " + word}))
	for name, enc := range encodings {
		if got := tr.scrub("bad <" + enc(word) + ">"); got != "bad <[redacted]>" {
			t.Errorf("%s: %q", name, got)
		}
		if got := tr.scrub("bad <" + enc("Token "+word) + ">"); got != "bad <[redacted]>" {
			t.Errorf("%s, whole value: %q", name, got)
		}
	}
}

// Text that only looks like an escape is not touched.
func TestTransport_TextWithoutASecretIsUnchanged(t *testing.T) {
	tr := newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Example-Tenant": "fakeCANARY"}))
	for _, s := range []string{
		"100% of a & b", "%", "%4", "%zz", "%+1", "%-1", "a &c; &#; &#x; &amp", "&#99999999;", "&nbsp; &copy;",
		`C:\dir \q \u12`, "50%25 off", "a+b", "",
	} {
		if got := tr.scrub(s); got != s {
			t.Errorf("%q -> %q", s, got)
		}
	}
}

// A very long chain of escapes is not searched and not shown, as before.
func TestTransport_PercentLayersPastTheLimitAreNotShown(t *testing.T) {
	tr := newTestTransport(t, "http://127.0.0.1:1", WithHeaders(map[string]string{"X-Example-Tenant": "fakeCANARY"}))
	text := "fakeCANARY"
	for range maxUnescapeDepth + 2 {
		text = url.QueryEscape(text)
	}
	if got := tr.scrub(text); strings.Contains(got, "fakeCANARY") || strings.Contains(got, "%") {
		t.Errorf("over the limit: %q", got)
	}
}

// Whatever the endpoint wrote, the error is the status and nothing of the text:
// it is what the unit's page, the feed_error and the run report quote. The log
// has the text, scrubbed.
func TestTransport_ErrorCarriesTheStatusAndTheLogTheText(t *testing.T) {
	var body string
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	const key = "fakeCANARY+ab/cd=="
	for provider, build := range map[string]func(string, ...Option) (Model, error){
		"anthropic": func(k string, o ...Option) (Model, error) { return NewAnthropic(srv.URL, k, "m", o...) },
		"openai":    func(k string, o ...Option) (Model, error) { return NewOpenAI(srv.URL, k, "m", o...) },
	} {
		for where, args := range map[string]struct {
			key  string
			opts []Option
		}{
			"key":    {key, nil},
			"header": {"", []Option{WithHeaders(map[string]string{"X-Example-Tenant": key})}},
		} {
			for name, enc := range encodings {
				for _, code := range []int{400, 401, 403, 429, 500, 503} {
					var sink logSink
					m, err := build(args.key, append(args.opts, WithRetryDelay(time.Millisecond), WithLogf(sink.logf))...)
					if err != nil {
						t.Fatal(err)
					}
					status, body = code, "words of the endpoint: "+enc(key)
					_, err = m.Complete(context.Background(), Request{})
					if err == nil {
						t.Fatalf("%s %s %s %d: no error", provider, where, name, code)
					}
					text := err.Error()
					if strings.Contains(text, "endpoint") || strings.Contains(text, "CANARY") || !strings.Contains(text, fmt.Sprintf("HTTP %d", code)) ||
						!strings.Contains(text, "log has its text") {
						t.Errorf("%s %s %s %d: error %q", provider, where, name, code, text)
					}
					if (code == 401 || code == 403) != (strings.Contains(text, "rejected the credential")) {
						t.Errorf("%s %s %s %d: the key is refused only on 401 and 403: %q", provider, where, name, code, text)
					}
					if logged := sink.String(); !strings.Contains(logged, "words of the endpoint: [redacted]") || strings.Contains(logged, "CANARY") {
						t.Errorf("%s %s %s %d: log %q", provider, where, name, code, logged)
					}
				}
			}
		}
	}
}

// base64 is a spelling no list holds: it is in the log's reach only as the
// endpoint wrote it, and never in the error.
func TestTransport_ErrorHoldsNoTextWhateverTheSpelling(t *testing.T) {
	const key = "fakeCANARY+ab/cd=="
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte("bad credential: " + base64.StdEncoding.EncodeToString([]byte(key))))
	}))
	defer srv.Close()
	var sink logSink
	m, err := NewOpenAI(srv.URL, key, "m", WithLogf(sink.logf))
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Complete(context.Background(), Request{})
	if err == nil || strings.Contains(err.Error(), "bad credential") || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte(key))[:8]) {
		t.Errorf("the endpoint's text is in the error: %v", err)
	}
}

// Each attempt of a failing call is logged with the endpoint's text.
func TestTransport_EachAttemptIsLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(503)
		_, _ = w.Write([]byte("overloaded"))
	}))
	defer srv.Close()
	var sink logSink
	if _, err := newTestTransport(t, srv.URL, WithLogf(sink.logf)).post(context.Background(), "/x", nil, nil); err == nil {
		t.Fatal("no error")
	}
	if n := strings.Count(sink.String(), "HTTP 503: overloaded"); n != maxAttempts {
		t.Errorf("%d log lines for %d attempts: %q", n, maxAttempts, sink.String())
	}
}

// A redirect the endpoint chooses, with the key in base64 in its Location: Go's
// error for it quotes the Location, and the error the KB receives must not.
func TestTransport_RedirectFailuresKeepTheEndpointsTextOutOfTheError(t *testing.T) {
	const key = "fakeCANARY+ab/cd=="
	b64 := base64.StdEncoding.EncodeToString([]byte(key))
	for name, location := range map[string]string{
		"unparseable": "http://[" + b64 + "/x",
		"undialable":  "http://" + strings.ToLower(strings.NewReplacer("+", "-", "/", "_", "=", "").Replace(b64)) + ".invalid:1/x",
		"bad scheme":  "ftp://" + strings.ToLower(strings.NewReplacer("+", "-", "/", "_", "=", "").Replace(b64)) + ".invalid/x",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(302)
		}))
		var sink logSink
		m, err := NewOpenAI(srv.URL, key, "m", WithRetryDelay(time.Millisecond), WithLogf(sink.logf))
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.Complete(context.Background(), Request{})
		srv.Close()
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		text := err.Error()
		if strings.Contains(text, b64[:8]) || strings.Contains(strings.ToLower(text), strings.ToLower(b64[:8])) ||
			!strings.Contains(text, "log has its text") || !errors.Is(err, ErrModelUnavailable) && name == "undialable" {
			t.Errorf("%s: error %q", name, text)
		}
		if !strings.Contains(sink.String(), "model request") {
			t.Errorf("%s: log %q", name, sink.String())
		}
	}
}

// A refused connection and a timeout are named by their class.
func TestTransport_NoAnswerNamesTheClass(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	var sink logSink
	_, err := newTestTransport(t, url, WithLogf(sink.logf)).post(context.Background(), "/x", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "connection refused") || !errors.Is(err, ErrModelUnavailable) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("refused: %v", err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	_, err = newTestTransport(t, slow.URL, WithTimeout(30*time.Millisecond), WithLogf(sink.logf)).post(context.Background(), "/x", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") || timedOutAttempts(err) == 0 {
		t.Errorf("timeout: %v", err)
	}
}

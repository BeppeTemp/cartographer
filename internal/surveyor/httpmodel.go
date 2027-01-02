package surveyor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/client"
)

// ErrModelAuth is wrapped by the error of a 401 or 403 from the model API, so
// a caller can say "check the key variable" without parsing text.
var ErrModelAuth = errors.New("surveyor: model API rejected the credential")

// ErrModelUnavailable is matched (errors.Is) by the error of a model call that
// failed for a reason of the provider or the network and not of the request: a
// transport failure, a client-side timeout or a 5xx answer. The runner treats it
// like ErrModelAuth for the run and backs the profile off for several ticks, so
// an outage does not claim and release a unit per tick.
var ErrModelUnavailable = errors.New("surveyor: model API unavailable")

// modelError carries what the loop needs of a failed call without changing its
// text: whether the provider was unavailable, and how many attempts timed out
// on our side (the provider may still bill a request it was answering).
//
// Two texts leave a failed call, and they never mix. Error is the text for the
// KB: the unit's note, the feed_error of a Source and the run report all quote
// it, so it says the class of the failure and the status, never what the
// endpoint or the network wrote. That text, scrubbed, goes to the Surveyor's
// log (transport.failed and the status branch of once) and nowhere else.
type modelError struct {
	err         error
	unavailable bool
	timedOut    int
}

func (e *modelError) Error() string { return e.err.Error() }
func (e *modelError) Unwrap() error { return e.err }
func (e *modelError) Is(target error) bool {
	return e.unavailable && target == ErrModelUnavailable
}

// timedOutAttempts is how many attempts of the failed call hit the client timeout.
func timedOutAttempts(err error) int {
	var me *modelError
	if errors.As(err, &me) {
		return me.timedOut
	}
	return 0
}

// addTimeouts adds the estimate of the timed-out attempts of a call that
// answered in the end to its usage.
func addTimeouts(u Usage, timedOut, bodyLen int) Usage {
	if timedOut == 0 {
		return u
	}
	u.InputTokens += timedOut * estimateTokens(bodyLen)
	u.Estimated = true
	return u
}

// timeoutUsage is the estimate charged for the timed-out attempts of a failed
// call: the request they sent, at bytes/4 per attempt (the answer is unknown).
// Zero when no attempt timed out, so a refused request costs nothing.
func timeoutUsage(err error, bodyLen int) Usage {
	n := timedOutAttempts(err)
	if n == 0 {
		return Usage{}
	}
	return Usage{InputTokens: n * estimateTokens(bodyLen), Estimated: true}
}

const (
	maxAttempts      = 3
	maxRetryAfter    = 30 * time.Second
	maxResponseBytes = 16 << 20
	maxErrorBody     = 512
	defaultTimeout   = 120 * time.Second
)

// Option tunes a model client.
type Option func(*transport)

// WithHTTPClient replaces the base HTTP client (tests); redirects still obey
// the client package's policy.
func WithHTTPClient(hc *http.Client) Option { return func(t *transport) { t.base = hc } }

// WithAllowInsecureHTTP lets the endpoint be a non-loopback http:// URL (the
// container case: a model server on a private network).
func WithAllowInsecureHTTP(allow bool) Option { return func(t *transport) { t.allowInsecure = allow } }

// WithRetryDelay sets the first backoff step (default 1 s; the second is
// twice it). Tests use a few milliseconds.
func WithRetryDelay(d time.Duration) Option { return func(t *transport) { t.retryDelay = d } }

// WithTimeout sets the limit of one attempt; 0 keeps the default.
func WithTimeout(d time.Duration) Option { return func(t *transport) { t.timeout = d } }

// WithLogf sets where the text an endpoint answered with is written: the
// Surveyor's log, and nowhere else (an error carries only the status). The
// default is the standard logger.
func WithLogf(f func(format string, args ...any)) Option { return func(t *transport) { t.logf = f } }

// WithHeaders adds headers (name to value) to every request of the client. The
// values are secrets: they are scrubbed from every error text and are not sent
// once a redirect leaves the endpoint. The constructor refuses a bad name or
// value (checkHeaders); the map is copied.
func WithHeaders(headers map[string]string) Option {
	headers = maps.Clone(headers)
	return func(t *transport) { t.configured = headers }
}

// Limits of the configured headers of one model.
const (
	MaxModelHeaders     = 16
	maxHeaderNameBytes  = 64
	maxHeaderValueBytes = 1024
)

// headerNameRE is the token of RFC 9110.
var headerNameRE = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// refusedHeaders maps a canonical header name to why it cannot be configured.
var refusedHeaders = func() map[string]string {
	out := map[string]string{}
	for _, group := range []struct {
		reason string
		names  []string
	}{
		// The model key has one way in, which the client redacts and words
		// its errors for.
		{"carries the model key: use api_key_env", []string{"Authorization", "x-api-key"}},
		// The provider client sets these, or a value changes the shape of
		// the answer it parses (anthropic-beta).
		{"is set by the model client or changes what the provider answers", []string{"anthropic-version", "anthropic-beta", "Content-Type"}},
		// The request body is plain JSON, and setting Accept-Encoding turns
		// off Go's transparent gzip, so a compressed answer would be parsed.
		{"would break the encoding of the request or of the answer", []string{"Content-Encoding", "Accept-Encoding"}},
		// Framing, routing and hop-by-hop headers belong to Go's transport;
		// a gateway that needs one needs a proxy.
		{"is owned by the HTTP transport", []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "TE", "Trailer", "Upgrade", "Proxy-Connection", "Expect"}},
		// Credentials of the proxy or of a browser session, not of the model
		// endpoint.
		{"is a proxy or session credential", []string{"Proxy-Authorization", "Proxy-Authenticate", "Cookie"}},
	} {
		for _, n := range group.names {
			out[http.CanonicalHeaderKey(n)] = group.reason
		}
	}
	return out
}()

// refusedHeader says why name cannot be a configured header, "" when it can.
func refusedHeader(name string) string {
	switch {
	case len(name) > maxHeaderNameBytes:
		return fmt.Sprintf("has a name over %d bytes", maxHeaderNameBytes)
	case !headerNameRE.MatchString(name):
		return "is not a valid header name"
	}
	return refusedHeaders[http.CanonicalHeaderKey(name)]
}

// headerValueProblem says why value cannot be sent, "" when it can. The answer
// never holds the value. Go refuses a control character only at send time,
// which would be in the middle of a run.
func headerValueProblem(value string) string {
	if len(value) > maxHeaderValueBytes {
		return fmt.Sprintf("is over %d bytes", maxHeaderValueBytes)
	}
	return controlCharProblem(value)
}

// controlCharProblem is the part of headerValueProblem that the model key obeys
// too: it is sent in a header, but has no length limit.
func controlCharProblem(value string) string {
	for i := 0; i < len(value); i++ {
		if c := value[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			return "holds a control character"
		}
	}
	return ""
}

// checkHeaders refuses a set of configured headers; an error names the header
// and never holds a value.
func checkHeaders(headers map[string]string) error {
	if len(headers) > MaxModelHeaders {
		return fmt.Errorf("surveyor: %d model headers, at most %d", len(headers), MaxModelHeaders)
	}
	seen := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if reason := refusedHeader(name); reason != "" {
			return fmt.Errorf("surveyor: model header %q %s", name, reason)
		}
		canon := http.CanonicalHeaderKey(name)
		if other, ok := seen[canon]; ok {
			return fmt.Errorf("surveyor: model headers %q and %q are the same header", other, name)
		}
		seen[canon] = name
		if problem := headerValueProblem(headers[name]); problem != "" {
			return fmt.Errorf("surveyor: the value of model header %q %s", name, problem)
		}
	}
	return nil
}

type headerField struct{ name, value string }

// transport is the HTTP half shared by both providers. key and the values of
// extra are secrets: the owning types redact themselves, and every error text
// is scrubbed of them.
type transport struct {
	baseURL       string
	key           string
	model         string
	base          *http.Client
	allowInsecure bool
	retryDelay    time.Duration
	timeout       time.Duration
	hc            *http.Client
	logf          func(format string, args ...any)

	configured map[string]string // as given by WithHeaders
	extra      []headerField     // configured, checked and sorted by name
	secrets    []string          // what scrub removes
}

func newTransport(baseURL, key, model string, opts []Option) (*transport, error) {
	t := &transport{baseURL: strings.TrimRight(baseURL, "/"), key: key, model: model, retryDelay: time.Second}
	for _, o := range opts {
		o(t)
	}
	if t.baseURL == "" {
		return nil, errors.New("surveyor: model base URL is required")
	}
	if err := client.CheckServerURL(t.baseURL, t.allowInsecure); err != nil {
		// CheckServerURL words the refusal for the bearer token and the
		// connect command; a model endpoint has neither.
		if u, perr := url.Parse(t.baseURL); perr == nil && strings.EqualFold(u.Scheme, "http") && !client.IsLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("surveyor: refusing plain http:// model endpoint %s: the API key and the prompts would travel in clear; "+
				"use https://, or allow it explicitly (WithAllowInsecureHTTP, for a private-network model server)", u.Redacted())
		}
		return nil, err
	}
	if err := checkHeaders(t.configured); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(t.configured)) {
		t.extra = append(t.extra, headerField{name, t.configured[name]})
	}
	t.secrets = secretsOf(t.key, t.extra)
	if t.logf == nil {
		t.logf = log.Printf
	}
	if t.timeout == 0 {
		t.timeout = defaultTimeout
	}
	if t.base == nil {
		t.base = &http.Client{Timeout: t.timeout}
	}
	hc := client.HTTPClient(t.base, t.allowInsecure)
	if hc.Timeout == 0 {
		// A caller's client without a timeout would leave an attempt unbounded.
		hc.Timeout = t.timeout
	}
	policy := hc.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Go drops Authorization on a cross-host redirect but keeps custom
		// headers such as x-api-key: drop them and the configured ones too.
		if leftHost(req, via) {
			req.Header.Del("x-api-key")
			req.Header.Del("Authorization")
			for _, h := range t.extra {
				req.Header.Del(h.name)
			}
		}
		return policy(req, via)
	}
	t.hc = hc
	return t, nil
}

// leftHost reports whether the redirect chain, req included, has been to another
// host:port than the first request's. It judges the whole chain because at every
// hop Go copies the headers of the initial request again, whatever an earlier
// check deleted: in A to B to A they would come back to A, at a path B chose.
// The scheme is not compared: http to https of one host keeps the headers.
func leftHost(req *http.Request, via []*http.Request) bool {
	if len(via) == 0 {
		return false
	}
	elsewhere := func(r *http.Request) bool { return !strings.EqualFold(r.URL.Host, via[0].URL.Host) }
	return elsewhere(req) || slices.ContainsFunc(via, elsewhere)
}

// secretsOf lists what scrub looks for: the key and every header value. There
// is no minimum length: a one-character value makes a poor message, while a
// minimum would let a short secret out.
func secretsOf(key string, extra []headerField) []string {
	values := []string{key}
	for _, h := range extra {
		values = append(values, h.value)
	}
	var secrets []string
	for _, v := range values {
		secrets = append(secrets, v)
		// The wire form too: Go trims the blanks around a value it sends.
		v = strings.Trim(v, " \t")
		secrets = append(secrets, v)
		// "<scheme> <secret>": a server may echo the second word alone.
		if scheme, rest, ok := strings.Cut(v, " "); ok && scheme != "" && !strings.Contains(rest, " ") {
			secrets = append(secrets, rest)
		}
	}
	// scrub decodes the text it searches, and with it what a secret itself holds
	// (a key with a literal "%41" reads "A" once the text is decoded): list each
	// secret as the decoder leaves it after every layer.
	for _, s := range slices.Clone(secrets) {
		for depth := 0; depth < maxUnescapeDepth; depth++ {
			next, _, _ := unescape(s)
			if len(next) == len(s) {
				break
			}
			s = next
			secrets = append(secrets, s)
		}
	}
	// The query form writes a space as "+".
	for _, s := range slices.Clone(secrets) {
		secrets = append(secrets, strings.ReplaceAll(s, " ", "+"))
	}
	for _, s := range slices.Clone(secrets) {
		// What a JSON encoder makes of a value that is not valid UTF-8.
		secrets = append(secrets, string([]rune(s)))
	}
	secrets = slices.DeleteFunc(secrets, func(s string) bool { return s == "" })
	slices.Sort(secrets)
	return slices.Compact(secrets)
}

// maxUnescapeDepth is how many layers of escaping scrub searches: each gateway
// that wraps an upstream error body in a JSON string adds one.
const maxUnescapeDepth = 8

// scrub removes the secrets from text that may reach an error. A server may echo
// one in a JSON string, and Go may quote it, with any of many valid escapes: the
// text is searched as it is and after each layer of escapes is decoded, and each
// stretch of it that holds a secret in any of them is redacted. Text escaped
// deeper than maxUnescapeDepth cannot be searched and is not shown at all.
func (t *transport) scrub(s string) string {
	if len(t.secrets) == 0 {
		return s
	}
	hidden := make([]bool, len(s))
	// find marks in hidden the source of every occurrence in text; source maps
	// a range of text to the range of s it was read from.
	find := func(text string, source func(from, to int) (int, int)) {
		for _, secret := range t.secrets {
			marked := 0
			for at := 0; ; at++ {
				i := strings.Index(text[at:], secret)
				if i < 0 {
					break
				}
				at += i
				from, to := source(at, at+len(secret))
				for j := max(from, marked); j < to; j++ {
					hidden[j] = true
				}
				marked = to
			}
		}
	}
	find(s, func(from, to int) (int, int) { return from, to })
	// Byte i of text, decoded depth times, was read from s[starts[i]:ends[i]].
	text := s
	var starts, ends []int32
	for depth := 1; strings.ContainsAny(text, `\%&`); depth++ {
		next, from, to := unescape(text)
		if len(next) == len(text) {
			break // every escape makes the text shorter: none was left
		}
		if depth > maxUnescapeDepth {
			return "[not shown: escaped too deeply to search for secrets]"
		}
		if starts != nil {
			for i := range from {
				from[i], to[i] = starts[from[i]], ends[to[i]-1]
			}
		}
		text, starts, ends = next, from, to
		find(text, func(a, b int) (int, int) { return int(starts[a]), int(ends[b-1]) })
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case !hidden[i]:
			out.WriteByte(s[i])
		case i == 0 || !hidden[i-1]:
			out.WriteString("[redacted]")
		}
	}
	return out.String()
}

// entityRE is an HTML entity: numeric, or one of the five every encoder writes.
var entityRE = regexp.MustCompile(`^&(#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|amp|lt|gt|quot|apos);`)

// unescape decodes the backslash escapes of JSON and of Go's %q wherever they
// are in s, which need not be valid JSON. Byte i of the result was read from
// s[starts[i]:ends[i]].
func unescape(s string) (text string, starts, ends []int32) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		n := len(out)
		var size int
		out, size = unescapeOne(out, s[i:])
		for range len(out) - n {
			starts = append(starts, int32(i))
			ends = append(ends, int32(i+size))
		}
		i += size
	}
	return string(out), starts, ends
}

// unescapeOne appends to out what the start of s stands for and returns how many
// bytes of s that took: one plain byte when s does not start with an escape.
func unescapeOne(out []byte, s string) ([]byte, int) {
	switch {
	case len(s) >= 3 && s[0] == '%':
		if v, err := strconv.ParseUint(s[1:3], 16, 8); err == nil {
			return append(out, byte(v)), 3
		}
	case s[0] == '&':
		if m := entityRE.FindString(s[:min(len(s), 12)]); m != "" {
			if d := html.UnescapeString(m); len(d) < len(m) {
				return append(out, d...), len(m)
			}
		}
	}
	if len(s) < 2 || s[0] != '\\' {
		return append(out, s[0]), 1
	}
	if i := strings.IndexByte(`"\/'abfnrtv`, s[1]); i >= 0 {
		return append(out, "\"\\/'\a\b\f\n\r\t\v"[i]), 2
	}
	switch s[1] {
	case 'x':
		if len(s) >= 4 {
			if v, err := strconv.ParseUint(s[2:4], 16, 8); err == nil {
				return append(out, byte(v)), 4
			}
		}
	case 'U':
		if v, ok := hexValue(s[2:], 8); ok {
			return utf8.AppendRune(out, v), 10
		}
	case 'u':
		v, ok := hexValue(s[2:], 4)
		if !ok {
			break
		}
		if utf16.IsSurrogate(v) && strings.HasPrefix(s[6:], `\u`) {
			if low, ok := hexValue(s[8:], 4); ok {
				if r := utf16.DecodeRune(v, low); r != utf8.RuneError {
					return utf8.AppendRune(out, r), 12
				}
			}
		}
		return utf8.AppendRune(out, v), 6
	}
	return append(out, s[0]), 1
}

// hexValue reads the n hexadecimal digits, of either case, that start s. A value
// past the last code point is utf8.RuneError.
func hexValue(s string, n int) (rune, bool) {
	if len(s) < n {
		return 0, false
	}
	v, err := strconv.ParseUint(s[:n], 16, 32)
	if err != nil {
		return 0, false
	}
	if v > unicode.MaxRune {
		return utf8.RuneError, true
	}
	return rune(v), true
}

// post sends body to baseURL+path with retries and returns the 2xx body.
func (t *transport) post(ctx context.Context, path string, headers map[string]string, body []byte) ([]byte, error) {
	out, _, err := t.postCounted(ctx, path, headers, body)
	return out, err
}

// postCounted is post that also says how many attempts timed out before the
// call's end, an answer included: the provider may bill them (#2633).
func (t *transport) postCounted(ctx context.Context, path string, headers map[string]string, body []byte) ([]byte, int, error) {
	timedOut := 0
	for attempt := 0; ; attempt++ {
		out, retryAfter, retry, err := t.once(ctx, path, headers, body)
		if err == nil {
			return out, timedOut, nil
		}
		timedOut += timedOutAttempts(err)
		if !retry || attempt == maxAttempts-1 {
			return nil, timedOut, withTimeouts(err, timedOut)
		}
		if err := sleepCtx(ctx, t.retryWait(attempt, retryAfter)); err != nil {
			return nil, timedOut, withTimeouts(err, timedOut)
		}
	}
}

// withTimeouts gives err the count of timed-out attempts of the whole call.
func withTimeouts(err error, n int) error {
	if n == 0 {
		return err
	}
	var me *modelError
	if errors.As(err, &me) {
		c := *me
		c.timedOut = n
		return &c
	}
	return &modelError{err: err, timedOut: n}
}

// timedOutErr reports whether a transport error is a client-side timeout.
func timedOutErr(err error) bool {
	var te interface{ Timeout() bool }
	return errors.As(err, &te) && te.Timeout()
}

// retryWait is the wait before the attempt after failure number n (0-based):
// the Retry-After seconds when given (capped), else exponential backoff.
func (t *transport) retryWait(n int, retryAfter string) time.Duration {
	if retryAfter != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs >= 0 {
			d := time.Duration(secs) * time.Second
			if d > maxRetryAfter {
				d = maxRetryAfter
			}
			return d
		}
	}
	return t.retryDelay << n
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func retryable(status int) bool {
	switch status {
	case 429, 500, 502, 503, 504, 529:
		return true
	}
	return false
}

// once performs one attempt.
func (t *transport) once(ctx context.Context, path string, headers map[string]string, body []byte) (out []byte, retryAfter string, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, "", false, fmt.Errorf("surveyor: build model request: %s", t.scrub(err.Error()))
	}
	req.Header.Set("Content-Type", "application/json")
	// Before the provider's own headers, so those win.
	for _, h := range t.extra {
		req.Header.Set(h.name, h.value)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := t.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		return nil, "", true, t.failed("model request", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		return nil, "", true, t.failed("read of the model response", err)
	}
	if len(data) > maxResponseBytes {
		return nil, "", false, fmt.Errorf("surveyor: model response over %d bytes", maxResponseBytes)
	}
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return data, "", false, nil
	}
	// Scrub the whole body before cutting it: a secret echoed across the cut
	// would otherwise leave a prefix of itself. The text goes to the log and
	// not into the error, which the KB receives: the endpoint chooses its words,
	// and no list of spellings of a secret is complete.
	detail := t.scrub(string(data))
	if len(detail) > maxErrorBody {
		detail = detail[:maxErrorBody]
	}
	detail = oneLine(detail)
	t.logf("surveyor: model API answered HTTP %d: %s", resp.StatusCode, detail)
	msg := fmt.Sprintf("model API answered HTTP %d; the Surveyor's log has its text", resp.StatusCode)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "", false, &modelError{err: fmt.Errorf("%w: %s", ErrModelAuth, msg)}
	}
	herr := &modelError{err: errors.New("surveyor: " + msg), unavailable: resp.StatusCode >= 500}
	return nil, resp.Header.Get("Retry-After"), retryable(resp.StatusCode), herr
}

// failed is the error of a call that got no answer, or no whole one. Go's text
// for it can quote what the endpoint chose (a redirect's Location that cannot be
// parsed or dialled), so Error says the class, which is certain, and where the
// text is; the text goes to the log, scrubbed.
func (t *transport) failed(what string, err error) *modelError {
	class := what + " failed"
	switch {
	case timedOutErr(err):
		class = what + " timed out"
	// Windows answers WSAECONNREFUSED (10061), which is not its syscall.ECONNREFUSED.
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.Errno(10061)):
		class = what + " was refused: connection refused"
	}
	t.logf("surveyor: %s: %s", class, oneLine(t.scrub(err.Error())))
	return &modelError{err: errors.New("surveyor: " + class + "; the Surveyor's log has its text"), unavailable: true, timedOut: b2i(timedOutErr(err))}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

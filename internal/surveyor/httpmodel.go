package surveyor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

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

// transport is the HTTP half shared by both providers. key is a secret: the
// owning types redact themselves, and every error text is scrubbed of it.
type transport struct {
	baseURL       string
	key           string
	model         string
	base          *http.Client
	allowInsecure bool
	retryDelay    time.Duration
	timeout       time.Duration
	hc            *http.Client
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
		// headers such as x-api-key: drop both whenever the host:port changes.
		if len(via) > 0 && req.URL.Host != via[0].URL.Host {
			req.Header.Del("x-api-key")
			req.Header.Del("Authorization")
		}
		return policy(req, via)
	}
	t.hc = hc
	return t, nil
}

// scrub removes the key from text that may reach an error.
func (t *transport) scrub(s string) string {
	if t.key == "" {
		return s
	}
	return strings.ReplaceAll(s, t.key, "[redacted]")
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
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := t.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		return nil, "", true, &modelError{err: fmt.Errorf("surveyor: model request failed: %s", t.scrub(err.Error())), unavailable: true, timedOut: b2i(timedOutErr(err))}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		return nil, "", true, &modelError{err: fmt.Errorf("surveyor: read model response: %s", t.scrub(err.Error())), unavailable: true, timedOut: b2i(timedOutErr(err))}
	}
	if len(data) > maxResponseBytes {
		return nil, "", false, fmt.Errorf("surveyor: model response over %d bytes", maxResponseBytes)
	}
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return data, "", false, nil
	}
	// Scrub the whole body before cutting it: a key echoed across the cut
	// would otherwise leave a prefix of itself.
	snippet := t.scrub(string(data))
	if len(snippet) > maxErrorBody {
		snippet = snippet[:maxErrorBody]
	}
	msg := fmt.Sprintf("model API returned HTTP %d: %s", resp.StatusCode, snippet)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "", false, fmt.Errorf("%w: %s", ErrModelAuth, msg)
	}
	herr := errors.New("surveyor: " + msg)
	if resp.StatusCode >= 500 {
		herr = &modelError{err: herr, unavailable: true}
	}
	return nil, resp.Header.Get("Retry-After"), retryable(resp.StatusCode), herr
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

const emitTool = "acme_page_emit"

// streamServer serves a relay fixture on a socket (a recorder has no write
// deadline) and reports on returned each handler that ends.
func streamServer(t *testing.T, f *relayFixture) (*httptest.Server, chan struct{}) {
	t.Helper()
	returned := make(chan struct{}, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { returned <- struct{}{} }()
		f.h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, returned
}

func streamRequest(t *testing.T, ctx context.Context, url, tool string, opts ...relayOpt) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+relayPath, strings.NewReader(`{"kb":"kb-a","tool":"`+tool+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", url)
	req.Header.Set(RelayHeader, "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson, application/json;q=0.9")
	for _, o := range opts {
		o(req)
	}
	return req
}

func send(t *testing.T, srv *httptest.Server, req *http.Request) *http.Response {
	t.Helper()
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func readLine(t *testing.T, r *bufio.Reader) map[string]string {
	t.Helper()
	raw, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("read a line: %q, %v", raw, err)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) != 1 {
		t.Fatalf("bad line %.200q: %v", raw, err)
	}
	return m
}

// readStream reads the lines to the end: the joined partials, their number and
// the final line.
func readStream(t *testing.T, res *http.Response) (string, int, map[string]string) {
	t.Helper()
	r := bufio.NewReader(res.Body)
	var text strings.Builder
	for n := 0; ; n++ {
		m := readLine(t, r)
		if p, ok := m["partial"]; ok {
			text.WriteString(p)
			continue
		}
		if rest, err := io.ReadAll(r); err != nil || len(rest) != 0 {
			t.Fatalf("after the final line: %q, %v", rest, err)
		}
		return text.String(), n, m
	}
}

func waitClosed(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// emits is a tool that emits each text, then returns result and err.
func emits(result string, err error, texts ...string) func(context.Context, core.PageSink) (string, error) {
	return func(_ context.Context, sink core.PageSink) (string, error) {
		for _, s := range texts {
			if sink == nil {
				break
			}
			if e := sink.Emit(s); e != nil {
				return "", e
			}
		}
		return result, err
	}
}

// AC-plugin-page-stream-9
func TestPluginStream_PartialsArriveBeforeTheResult(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	release := make(chan struct{})
	f.emit = func(_ context.Context, sink core.PageSink) (string, error) {
		_ = sink.Emit("one ")
		<-release
		_ = sink.Emit("<two>\n")
		return "done", nil
	}
	srv, _ := streamServer(t, f)
	res := send(t, srv, streamRequest(t, context.Background(), srv.URL, "emit"))
	if h := res.Header; res.StatusCode != http.StatusOK || h.Get("Content-Type") != "application/x-ndjson" ||
		h.Get("Cache-Control") != "no-store" || h.Get("X-Accel-Buffering") != "no" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	r := bufio.NewReader(res.Body)
	if m := readLine(t, r); m["partial"] != "one " {
		t.Fatalf("first line %v", m)
	}
	close(release)
	if m := readLine(t, r); m["partial"] != "<two>\n" {
		t.Fatalf("second line %v", m)
	}
	// The result carries the footer callTool may add.
	if m := readLine(t, r); !strings.HasPrefix(m["result"], "done") {
		t.Fatalf("final line %v", m)
	}
}

// AC-plugin-page-stream-10
func TestPluginStream_PlainAnswerWithoutAStream(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	f.emit = emits("done", nil, "secret partial")
	srv, _ := streamServer(t, f)
	for name, c := range map[string]struct {
		tool string
		opt  relayOpt
	}{
		"json accept": {"emit", with("Accept", "application/json")},
		"no accept":   {"emit", without("Accept")},
		"longer type": {"emit", with("Accept", "application/x-ndjson-seq")},
		"never emits": {"list", with("Accept", "application/x-ndjson")},
	} {
		res := send(t, srv, streamRequest(t, context.Background(), srv.URL, c.tool, c.opt))
		body, err := io.ReadAll(res.Body)
		var m map[string]string
		if err != nil || res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" ||
			json.Unmarshal(body, &m) != nil || len(m) != 1 || m["result"] == "" || strings.Contains(string(body), "secret") {
			t.Errorf("%s: %d %v %s %v", name, res.StatusCode, res.Header, body, err)
		}
	}
	res := send(t, srv, streamRequest(t, context.Background(), srv.URL, "big"))
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(body), codeResultTooLarge) {
		t.Errorf("big result: %d %.200s", res.StatusCode, body)
	}
}

// AC-plugin-page-stream-9
func TestPluginStream_FinalErrorLines(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	srv, _ := streamServer(t, f)
	call := func() (string, map[string]string) {
		text, _, last := readStream(t, send(t, srv, streamRequest(t, context.Background(), srv.URL, "emit")))
		return text, last
	}
	f.emit = emits("", errors.New(strings.Repeat("e", 5000)), "a", "b")
	if text, last := call(); text != "ab" || len(last["error"]) != relayMaxError {
		t.Errorf("failed tool: %q, error length %d", text, len(last["error"]))
	}
	f.emit = emits(strings.Repeat("x", relayMaxResult+1), nil, "a")
	if text, last := call(); text != "a" || last["error"] != relayTooLarge {
		t.Errorf("big result: %q, %.200v", text, last)
	}
}

// The total over 1 MiB reaches the tool as ErrPartialsOverCap, and the page gets
// what was under it, then the error.
func TestPluginStream_TotalCap(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	chunk := strings.Repeat("y", relayStreamLine)
	read := make(chan struct{}, 1)
	f.emit = func(ctx context.Context, sink core.PageSink) (string, error) {
		for {
			if err := sink.Emit(chunk); err != nil {
				return "", err
			}
			// Paced by the reader, so that the queue never fills.
			select {
			case <-read:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	srv, _ := streamServer(t, f)
	r := bufio.NewReader(send(t, srv, streamRequest(t, context.Background(), srv.URL, "emit")).Body)
	got := 0
	for {
		m := readLine(t, r)
		if m["partial"] == "" {
			if !strings.Contains(m["error"], core.ErrPartialsOverCap.Error()) {
				t.Errorf("final line %.200v", m)
			}
			break
		}
		got += len(m["partial"])
		read <- struct{}{}
	}
	if got != relayMaxResult {
		t.Errorf("partials: %d bytes, want %d", got, relayMaxResult)
	}
}

func TestPluginStream_SmallEmitsAreMerged(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	want := strings.Repeat("abcdefghij", 10000)
	f.emit = emits("done", nil, strings.Split(want, "")...)
	srv, _ := streamServer(t, f)
	text, lines, last := readStream(t, send(t, srv, streamRequest(t, context.Background(), srv.URL, "emit")))
	if text != want || lines > len(want)/2 || last["result"] == "" {
		t.Errorf("%d bytes in %d lines, final %v", len(text), lines, last)
	}
}

func TestPartialLine_BoundsAndRunes(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"multibyte": "a" + strings.Repeat("é", relayStreamLine),
		"escaped":   strings.Repeat("<", relayStreamLine),
	} {
		var got strings.Builder
		for rest := text; rest != ""; {
			n, line := partialLine(rest)
			var m map[string]string
			if err := json.Unmarshal(line, &m); err != nil || n == 0 || n > relayStreamLine || len(line) > relayStreamLineEncoded {
				t.Fatalf("%s: took %d, line of %d, %v", name, n, len(line), err)
			}
			got.WriteString(m["partial"])
			rest = rest[n:]
		}
		if got.String() != text {
			t.Errorf("%s: the lines do not add up to the text", name)
		}
	}
}

// AC-plugin-page-stream-11: a page that reads nothing fills the queue or runs
// into the write deadline; either way the call is cancelled and the handler ends.
// Not parallel: it shortens relayStreamWrite.
func TestPluginStream_AStalledReaderCannotHoldTheCall(t *testing.T) {
	old := relayStreamWrite
	relayStreamWrite = 200 * time.Millisecond
	t.Cleanup(func() { relayStreamWrite = old })
	chunk := strings.Repeat("z", 50<<10)
	// wait ends a tool as call_timeout would, and reports how its context ended.
	wait := func(ctx context.Context, ended chan<- error) (string, error) {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
		ended <- ctx.Err()
		return "", ctx.Err()
	}
	for name, c := range map[string]struct {
		emits   int
		returns bool // the tool returns with its text still queued
	}{
		"a full queue":                    {emits: 12},
		"a write past its deadline":       {emits: 4},
		"text left when the call returns": {emits: 4, returns: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRelayFixture(t, auth.NewTokenStore(nil))
			ended := make(chan error, 1)
			f.emit = func(ctx context.Context, sink core.PageSink) (string, error) {
				for range c.emits {
					if err := sink.Emit(chunk); err != nil {
						return "", err
					}
					s := sink.(*relayStream)
					s.mu.Lock()
					held := len(s.pending)
					s.mu.Unlock()
					if held > relayStreamPending {
						return "", errors.New("over the pending cap")
					}
				}
				if c.returns {
					return "done", nil
				}
				return wait(ctx, ended)
			}
			returned := make(chan struct{}, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				f.h.ServeHTTP(w, r)
				returned <- struct{}{}
			}))
			// Small buffers on both ends, so that the server's writes block.
			srv.Config.ConnState = func(conn net.Conn, state http.ConnState) {
				if state == http.StateNew {
					_ = conn.(*net.TCPConn).SetWriteBuffer(4 << 10)
				}
			}
			srv.Start()
			defer srv.Close()
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.(*net.TCPConn).SetReadBuffer(4 << 10)
			if err := streamRequest(t, context.Background(), srv.URL, "emit").Write(conn); err != nil {
				t.Fatal(err)
			}
			waitClosed(t, returned, "the handler did not return")
			if c.returns {
				checkAuditPair(t, f, audit.OutcomeSuccess)
				return
			}
			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Errorf("the call ended with %v, want cancelled", err)
			}
			checkAuditPair(t, f, audit.OutcomeApplicationErr)
		})
	}
}

// checkAuditPair wants one attempt and one completion of the emit tool, and
// returns the completion.
func checkAuditPair(t *testing.T, f *relayFixture, outcome string) audit.Entry {
	t.Helper()
	var got []audit.Entry
	for _, e := range auditEntries(t, f.audit) {
		if e.Tool == emitTool {
			got = append(got, e)
		}
	}
	if len(got) != 2 || got[0].Phase != audit.PhaseAttempt || got[1].Phase != audit.PhaseCompletion || got[1].Outcome != outcome {
		t.Fatalf("audit: %+v, want the pair ending %s", got, outcome)
	}
	return got[1]
}

// AC-plugin-page-stream-11
func TestPluginStream_AClosedConnectionEndsTheCall(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	ended := make(chan struct{})
	f.emit = func(ctx context.Context, sink core.PageSink) (string, error) {
		_ = sink.Emit("one")
		<-ctx.Done()
		close(ended)
		return "", ctx.Err()
	}
	srv, returned := streamServer(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := send(t, srv, streamRequest(t, ctx, srv.URL, "emit"))
	readLine(t, bufio.NewReader(res.Body))
	cancel()
	waitClosed(t, ended, "the tool's context did not end")
	waitClosed(t, returned, "the handler did not return")
}

// AC-plugin-page-stream-12
func TestPluginStream_ChecksAndAuditHold(t *testing.T) {
	t.Parallel()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "tok-ro", Scopes: []auth.KBScope{{KB: "kb-a"}}},
		{Token: "tok-client", Scopes: []auth.KBScope{{KB: "kb-a"}}, Kind: auth.KindClient, ExpiresAt: time.Now().Add(time.Hour)},
	})
	f := newRelayFixture(t, ts)
	f.emit = emits("done", nil, "a partial")
	srv, _ := streamServer(t, f)
	ro := with("Authorization", "Bearer tok-ro")
	for name, c := range map[string]struct {
		tool string
		opts []relayOpt
		want int
	}{
		"foreign origin":  {"emit", []relayOpt{ro, with("Origin", "http://evil.example")}, 403},
		"no origin":       {"emit", []relayOpt{ro, without("Origin")}, 403},
		"no relay header": {"emit", []relayOpt{ro, without(RelayHeader)}, 403},
		"cross-site":      {"emit", []relayOpt{ro, with("Sec-Fetch-Site", "cross-site")}, 403},
		"form":            {"emit", []relayOpt{ro, with("Content-Type", "text/plain")}, 415},
		"client token":    {"emit", []relayOpt{with("Authorization", "Bearer tok-client")}, 403},
		"no token":        {"emit", nil, 401},
		"writes":          {"wr", []relayOpt{ro}, 403},
		"not atlas":       {"plain", []relayOpt{ro}, 403},
	} {
		if res := send(t, srv, streamRequest(t, context.Background(), srv.URL, c.tool, c.opts...)); res.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, res.StatusCode, c.want)
		}
	}
	for _, e := range auditEntries(t, f.audit) {
		if e.Tool == emitTool {
			t.Fatalf("a refused call was audited as run: %+v", e)
		}
	}
	text, _, last := readStream(t, send(t, srv, streamRequest(t, context.Background(), srv.URL, "emit", ro)))
	if text != "a partial" {
		t.Fatalf("partials %q", text)
	}
	if done := checkAuditPair(t, f, audit.OutcomeSuccess); done.ResultBytes != int64(len(last["result"])) {
		t.Errorf("result_bytes %d, the result is %d bytes", done.ResultBytes, len(last["result"]))
	}
}

// AC-plugin-page-stream-13
func TestPluginStream_AnMCPCallGetsTheResultAlone(t *testing.T) {
	t.Parallel()
	f := newRelayFixture(t, auth.NewTokenStore(nil))
	f.emit = emits("done", nil, "a partial")
	res := f.multi.set().servers["kb-a"].callTool(auth.ContextWithPrincipal(context.Background(), auth.LocalAdminPrincipal()), emitTool, json.RawMessage(`{}`))
	if res.IsError || len(res.Content) == 0 || !strings.HasPrefix(res.Content[0].Text, "done") || strings.Contains(res.Content[0].Text, "partial") {
		t.Fatalf("%+v", res)
	}
	checkAuditPair(t, f, audit.OutcomeSuccess)
}

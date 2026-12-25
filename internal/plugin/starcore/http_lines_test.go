package starcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore/internal/seam"
	"go.starlark.net/starlark"
)

const linesURL = "https://api.example.com/v1"

// linesCall runs a tool whose body is body. The script has `url`, and `got`, a
// list its on_line can fill. replay answers instead of a network when not nil.
func linesCall(t *testing.T, url string, replay *Replay, steps uint64, body string) (string, error) {
	t.Helper()
	src := fmt.Sprintf("url = %q\ndef go():\n    got = []\n    %s\ntool(\"go\", go, \"go\")\n",
		url, strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n    "))
	p, err := LoadSources(seam.Gate{}, map[string][]byte{"server.star": []byte(src)}, ToolOptions("server.star", "tool", "export"))
	if err != nil {
		t.Fatal(err)
	}
	if steps == 0 {
		steps = MaxCallStepsTool
	}
	res, err := p.Invoke(context.Background(), CallSpec{
		Kind: "tool", Name: "go", Plugin: "acme",
		Perms:  &core.Permissions{Net: []string{"api.example.com", "127.0.0.1"}},
		Replay: replay, Steps: steps, Timeout: 20 * time.Second,
		Arg:    func(*Registration) (starlark.Tuple, error) { return nil, nil },
		Result: func(ctx context.Context, v starlark.Value) (any, error) { return ToolResultText(ctx, v) },
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}

func recorded(status int, body string) *Replay {
	return &Replay{Exchanges: []Exchange{{Method: "GET", URL: linesURL, Status: status, Body: body}}}
}

func wantCallError(t *testing.T, err error, kind ErrKind, text string) {
	t.Helper()
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != kind || !strings.Contains(ce.Msg, text) {
		t.Errorf("error = %#v, want %s holding %q", err, kind, text)
	}
}

// AC-plugin-page-stream-1
func TestOnLineGetsEachLine(t *testing.T) {
	long := strings.Repeat("é", 5000) // over one read buffer
	for body, want := range map[string]string{
		"a\r\n\nb\nlast":       `["a", "", "b", "last"]`,
		"a\n":                  `["a"]`,
		"\n":                   `[""]`,
		"":                     `[]`,
		"end\r":                `["end"]`,
		long + "\n" + "tail\n": `["` + long + `", "tail"]`,
	} {
		got, err := linesCall(t, linesURL, recorded(200, body), 0, `
http.request("GET", url, on_line=got.append)
return str(got)`)
		if err != nil || got != want {
			t.Errorf("body %.20q: got %.60q, %v, want %.60q", body, got, err, want)
		}
	}
}

// AC-plugin-page-stream-1, AC-plugin-page-stream-2: the server sends the rest
// only after on_line has run, which it sees as a second request.
func TestOnLineRunsWhileTheServerIsStillWriting(t *testing.T) {
	seen := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/seen" {
			close(seen)
			return
		}
		// "é" is split across the two writes.
		_, _ = io.WriteString(w, "first\nh\xc3")
		w.(http.Flusher).Flush()
		select {
		case <-seen:
		case <-time.After(10 * time.Second):
			return
		}
		_, _ = io.WriteString(w, "\xa9\n")
	}))
	defer srv.Close()
	got, err := linesCall(t, srv.URL, nil, 0, `
def f(line):
    got.append(line)
    if line == "first":
        http.request("GET", url + "/seen")
http.request("GET", url, on_line=f)
return str(got)`)
	if err != nil || got != `["first", "hé"]` {
		t.Errorf("got %q, %v", got, err)
	}
}

// AC-plugin-page-stream-3
func TestOnLineAndTheBody(t *testing.T) {
	const body = `
r = http.request("GET", url, on_line=got.append)
return "%d %r %s" % (r["status"], r["body"], got)`
	for status, want := range map[int]string{
		200: `200 "" ["a", "b"]`,
		404: `404 "a\nb\n" []`,
	} {
		if got, err := linesCall(t, linesURL, recorded(status, "a\nb\n"), 0, body); err != nil || got != want {
			t.Errorf("status %d: got %q, %v, want %q", status, got, err, want)
		}
	}
	for _, args := range []string{``, `, on_line=None`} {
		got, err := linesCall(t, linesURL, recorded(200, "a\r\nb\n"), 0, `return http.request("GET", url`+args+`)["body"]`)
		if err != nil || got != "a\r\nb\n" {
			t.Errorf("%q: body %q, %v", args, got, err)
		}
	}
}

// AC-plugin-page-stream-4
func TestOnLineCapsAndErrors(t *testing.T) {
	const read = `
http.request("GET", url, on_line=got.append)
return str(len(got))`
	max := strings.Repeat("x", MaxHTTPLineBytes)
	if got, err := linesCall(t, linesURL, recorded(200, max+"\r\n"+max), 0, read); err != nil || got != "2" {
		t.Errorf("lines at the cap: %q, %v", got, err)
	}
	for _, body := range []string{max + "x\n", max + "x"} {
		_, err := linesCall(t, linesURL, recorded(200, body), 0, read)
		wantCallError(t, err, LimitExceeded, "a line is over the 262144 byte cap")
	}
	_, err := linesCall(t, linesURL, recorded(200, strings.Repeat(strings.Repeat("x", 1023)+"\n", MaxHTTPResponseBytes/1024)+"x"), 0, `
def f(line):
    pass
http.request("GET", url, on_line=f)`)
	wantCallError(t, err, LimitExceeded, "the response is over the 8388608 byte cap")
	_, err = linesCall(t, linesURL, recorded(200, "ok\n\xff\n"), 0, read)
	wantCallError(t, err, Failed, "the response body is not valid UTF-8")

	_, err = linesCall(t, linesURL, recorded(200, "a\n"), 0, `
def f(line):
    fail("x")
http.request("GET", url, on_line=f)`)
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != Failed || ce.Msg != "x" {
		t.Errorf("fail in on_line: %#v", err)
	}
	_, err = linesCall(t, linesURL, recorded(200, "a\n"), 1000, `
def f(line):
    for i in range(100000):
        pass
http.request("GET", url, on_line=f)`)
	wantCallError(t, err, LimitExceeded, "more than 1000 steps")
	_, err = linesCall(t, linesURL, recorded(200, "a\n"), 0, `http.request("GET", url, on_line=1)`)
	wantCallError(t, err, Failed, "on_line must be a function, not int")
}

func TestOnLineReadErrorAfterALine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Shorter than announced: the connection closes under the reader.
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "a\npartial")
	}))
	defer srv.Close()
	_, err := linesCall(t, srv.URL, nil, 0, `
def f(line):
    if line != "a":
        fail("a cut line was delivered")
http.request("GET", url, on_line=f)`)
	wantCallError(t, err, Failed, "http.request: reading the response: ")
}

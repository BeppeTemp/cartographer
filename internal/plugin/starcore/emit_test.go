package starcore

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore/internal/seam"
	"go.starlark.net/starlark"
)

type recordingSink struct {
	got []string
	err error
}

func (s *recordingSink) Emit(text string) error {
	s.got = append(s.got, text)
	return s.err
}

// emitCall runs a tool whose body is body, with sink (nil for none) on the
// context of the call.
func emitCall(t *testing.T, sink core.PageSink, body string) (string, error) {
	t.Helper()
	src := "def go():\n    " + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n    ") + "\ntool(\"go\", go, \"go\")\n"
	p, err := LoadSources(seam.Gate{}, map[string][]byte{"server.star": []byte(src)}, ToolOptions("server.star", "tool", "export"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if sink != nil {
		ctx = core.WithPageSink(ctx, sink)
	}
	res, err := p.Invoke(ctx, CallSpec{
		Kind: "tool", Name: "go", Plugin: "acme", Steps: MaxCallStepsTool,
		Arg:    func(*Registration) (starlark.Tuple, error) { return nil, nil },
		Result: func(ctx context.Context, v starlark.Value) (any, error) { return ToolResultText(ctx, v) },
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}

// AC-plugin-page-stream-5
func TestEmitReachesTheSinkInOrder(t *testing.T) {
	const body = `
r = [emit("a"), emit(""), emit("b")]
return repr(r)`
	sink := &recordingSink{}
	for name, s := range map[string]core.PageSink{"sink": sink, "none": nil} {
		got, err := emitCall(t, s, body)
		if err != nil || got != "[None, None, None]" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if !slices.Equal(sink.got, []string{"a", "b"}) {
		t.Errorf("sink got %q", sink.got)
	}
}

// AC-plugin-page-stream-6
func TestEmitRefusals(t *testing.T) {
	over := strconv.Itoa(maxEmitBytes + 1)
	for body, want := range map[string]string{
		`emit(1)`:                  "emit: text must be a string, not int",
		`emit(b"a")`:               "emit: text must be a string, not bytes",
		`emit("é"[:1])`:            "emit: text is not valid UTF-8",
		`emit("x" * ` + over + `)`: "emit: at most 65536 bytes at a time",
		`emit(text="a")`:           "unexpected keyword",
	} {
		sink := &recordingSink{}
		_, err := emitCall(t, sink, body)
		wantCallError(t, err, Failed, want)
		if len(sink.got) != 0 {
			t.Errorf("%s: the sink got %d texts", body, len(sink.got))
		}
	}
	if _, err := emitCall(t, &recordingSink{}, `emit("x" * `+strconv.Itoa(maxEmitBytes)+`)`); err != nil {
		t.Errorf("exactly the cap: %v", err)
	}
	_, err := emitCall(t, &recordingSink{err: core.ErrPartialsOverCap}, `emit("a")`)
	wantCallError(t, err, LimitExceeded, "emit: more than 1048576 bytes sent to the page in one call")
	// Any other failure of the sink is its own to report, through the context.
	if _, err := emitCall(t, &recordingSink{err: errors.New("gone")}, `emit("a")`); err != nil {
		t.Errorf("another sink error: %v", err)
	}
}

// AC-plugin-page-stream-8
func TestEmitIsNotAvailableWhileLoading(t *testing.T) {
	_, err := LoadSources(seam.Gate{}, map[string][]byte{"server.star": []byte(`emit("a")`)}, ToolOptions("server.star", "tool", "export"))
	if err == nil || !strings.Contains(err.Error(), "emit is not available while plugin.star loads") {
		t.Errorf("error %v", err)
	}
}

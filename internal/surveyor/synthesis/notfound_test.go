package synthesis_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/surveyor/synthesis"
)

func TestNotFoundAcceptsTheExactAnswersOnly(t *testing.T) {
	for _, c := range []struct {
		tool, text string
		want       bool
	}{
		{"concept_read", "not found", true},
		{"concept_read", `concept_read "gaps/x": concept not found: gaps/x.md`, true},
		{"concept_read", "tool not found: concept_read", false},
		{"concept_read", `kb "kb-a": tool not found: concept_read`, false},
		{"concept_read", "not_found: x", false},
		{"concept_read", `concept_read "x": not found at rev abc1234`, false},
		{"log_tail", "log_tail: concept not found: log.md", true},
		{"log_tail", "not found", false},
		{"asset_read", "not found", false},
	} {
		if got := synthesis.NotFound(c.tool, c.text); got != c.want {
			t.Errorf("NotFound(%q, %q) = %v", c.tool, c.text, got)
		}
	}
}

// brokenRead is a caller whose concept_read fails at the transport.
type brokenRead struct{ *fake }

func (b brokenRead) CallTool(name string, args any) (client.ToolOutput, error) {
	if name == "concept_read" {
		return client.ToolOutput{}, errors.New("connection reset")
	}
	return b.fake.CallTool(name, args)
}

// AC-synthesis-writes-with-its-token-2
func TestGuard_AFailedReadWritesNothingAndIsNamed(t *testing.T) {
	h := hyp()
	for name, c := range map[string]struct {
		out       client.ToolOutput
		transport bool
		want      string
	}{
		"refusal":   {out: client.ToolOutput{IsError: true, Text: "rate limited"}, want: "rate limited"},
		"other not": {out: client.ToolOutput{IsError: true, Text: "tool not found: concept_read"}, want: "tool not found"},
		"broken":    {out: client.ToolOutput{Text: "{"}, want: "unreadable answer"},
		"transport": {transport: true, want: "connection reset"},
	} {
		f := store(map[string]map[string]any{})
		f.handler["concept_read"] = func(map[string]any) client.ToolOutput { return c.out }
		var inner synthesis.ToolCaller = f
		if c.transport {
			inner = brokenRead{f}
		}
		g := &synthesis.Guard{Inner: inner, Target: h.ID()}
		out, err := g.CallTool("concept_write", good(h))
		if err != nil || !out.IsError || !strings.Contains(out.Text, "the read failed") || !strings.Contains(out.Text, c.want) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
		if f.count("concept_write") != 0 {
			t.Errorf("%s: written", name)
		}
	}
}

package mcpserver

import (
	"strings"
	"testing"
)

// AC-personal-sources-5: a Source at a personal locator is written, and neither
// the write, lint nor gate_check says anything of it; only kb_review does.
func TestLocatorPersonalNeverBlocksAWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	writeKBFile(t, k, "m/_map.md", "---\ntype: Map\ntitle: M\nkind: map\n---\n")
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	// A generated index lists the new page itself (D907).
	forwardLinks(t, k, "m/src")
	if res := callTool(t, s, "map_update", `{"map":"m","index":"generated"}`); res.IsError {
		t.Fatalf("map_update: %+v", res.Content)
	}

	res := callTool(t, s, "concept_write", `{"id":"m/src","frontmatter":{"type":"Source","title":"S","source_kind":"web","locator":"mailto:user@example.com"},"body":"A source.\n"}`)
	if res.IsError {
		t.Fatalf("the write was refused: %s", res.Content[0].Text)
	}
	if got := gitOut(t, k, "log", "-1", "--name-only", "--format="); !strings.Contains(got, "m/src.md") {
		t.Fatalf("the write did not commit the page: %q", got)
	}
	for tool, r := range map[string]ToolResult{
		"concept_write": res,
		"lint":          callTool(t, s, "lint", `{}`),
		"gate_check":    callTool(t, s, "gate_check", `{}`),
	} {
		if r.IsError {
			t.Fatalf("%s failed: %s", tool, r.Content[0].Text)
		}
		if out := r.Content[0].Text; strings.Contains(out, "locator_personal") {
			t.Errorf("%s reported locator_personal: %s", tool, out)
		}
	}
	out := callTool(t, s, "kb_review", `{"kind":"observation"}`).Content[0].Text
	if !strings.Contains(out, `"check":"locator_personal"`) || !strings.Contains(out, "m/src") {
		t.Fatalf("kb_review lists no locator_personal observation: %s", out)
	}
}

package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// escBody is a body that went through JSON twice: a real first line, then n
// literal \n breaks, each followed by a list marker.
func escBody(n int) string {
	return "# E\nIntro" + strings.Repeat(`\n- item`, n) + "\n"
}

func escWrite(t *testing.T, s *Server, id string, body string) ToolResult {
	t.Helper()
	args, _ := json.Marshal(map[string]any{
		"id": id, "frontmatter": map[string]string{"type": "Note", "title": "E"},
		"body": body, "index_entry": true,
	})
	return s.callTool(adminCtx, "concept_write", args)
}

func escCorrected(t *testing.T, res ToolResult, path string) string {
	t.Helper()
	for _, c := range res.Content[1:] {
		if strings.HasPrefix(c.Text, "corrected body of "+path+" (send it as the body; frontmatter unchanged):\n") {
			return strings.SplitN(c.Text, "\n", 2)[1]
		}
	}
	t.Fatalf("no corrected block for %s in %d blocks", path, len(res.Content))
	return ""
}

// AC-write-guards-5 and AC-write-guards-6: refused, the corrected body is a raw
// block (never inside the JSON), nothing is committed, and resending it passes.
func TestWriteGate_EscapedNewlinesRefusedWithRawCorrectedBody(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	s := gateSeed(t, k, nil)
	head := gitOut(t, k, "rev-parse", "HEAD")

	res := escWrite(t, s, "ops/e", escBody(3))
	if !res.IsError || len(res.Content) != 2 {
		t.Fatalf("want a refusal with 2 blocks, got %d (error=%v): %s", len(res.Content), res.IsError, resultText(res))
	}
	refusedCleanly(t, k, head, res.Content[0].Text, res.IsError, "escaped_newlines")
	if strings.Contains(res.Content[0].Text, `"to"`) && strings.Contains(res.Content[0].Text, "- item") {
		t.Fatalf("the finding carries a copy of the body: %s", res.Content[0].Text)
	}
	if !strings.Contains(res.Content[0].Text, "corrected body follows") {
		t.Fatalf("advice does not announce the block: %s", res.Content[0].Text)
	}
	fixed := escCorrected(t, res, "ops/e.md")
	if strings.Contains(fixed, `\n`) || !strings.Contains(fixed, "Intro\n- item\n- item\n- item") {
		t.Fatalf("corrected block = %q", fixed)
	}

	if text, isErr := callJSON(t, s, adminCtx, "concept_write", mustJSON(t, map[string]any{
		"id": "ops/e", "frontmatter": map[string]string{"type": "Note", "title": "E"},
		"body": fixed, "index_entry": true,
	})); isErr {
		t.Fatalf("the corrected body was refused: %s", text)
	}
}

// The same text inside a fenced block is code, not a double-encoded body.
func TestWriteGate_EscapedNewlinesInsideAFencePass(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	s := gateSeed(t, k, nil)
	res := escWrite(t, s, "ops/f", "# E\n\n```\n"+escBody(3)+"```\n")
	if res.IsError {
		t.Fatalf("refused: %s", resultText(res))
	}
}

// AC-write-guards-7: one block per escaped page, all-or-nothing.
func TestWriteGate_EscapedNewlinesBatchOneBlockPerPage(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	s := gateSeed(t, k, nil)
	head := gitOut(t, k, "rev-parse", "HEAD")
	ops := gateBatch(
		gateWrite("ops/a", "A", escBody(2), true, ""),
		gateWrite("ops/clean", "Clean", "# Clean\n\nfine\n", true, ""),
		gateWrite("ops/b", "B", escBody(3), true, ""),
	)
	res := s.callTool(adminCtx, "concept_batch", json.RawMessage(ops))
	if len(res.Content) != 3 {
		t.Fatalf("want 1 finding block + 2 corrected blocks, got %d: %s", len(res.Content), resultText(res))
	}
	refusedCleanly(t, k, head, res.Content[0].Text, res.IsError, "escaped_newlines")
	escCorrected(t, res, "ops/a.md")
	escCorrected(t, res, "ops/b.md")
	for _, id := range []string{"ops/a", "ops/b", "ops/clean"} {
		if _, err := k.ReadConcept(okf.ConceptID(id)); err == nil {
			t.Fatalf("%s was written", id)
		}
	}
}

// AC-write-guards-8: a page that had the finding at HEAD is not refused by an
// unrelated patch, nor when a write removes hits (count compared); more hits are.
func TestWriteGate_EscapedNewlinesPreExistingCountIsCompared(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	page := func(n int) string { return "---\ntype: Note\ntitle: E\n---\n" + escBody(n) }
	s := gateSeed(t, k, map[string]string{"ops/five": page(5), "ops/two": page(2)})
	write := func(id string, body string) ToolResult {
		return s.callTool(adminCtx, "concept_write", json.RawMessage(mustJSON(t, map[string]any{
			"id": id, "frontmatter": map[string]string{"type": "Note", "title": "E"}, "body": body,
		})))
	}
	cd, _ := k.ReadConcept("ops/five")
	patch := mustJSON(t, map[string]string{"id": "ops/five", "old_string": "Intro", "new_string": "Start", "if_match": cd.ContentHash})
	if text, isErr := callJSON(t, s, adminCtx, "concept_patch", patch); isErr {
		t.Fatalf("an unrelated patch was refused: %s", text)
	}
	if res := write("ops/five", escBody(2)); res.IsError {
		t.Fatalf("removing hits was refused: %s", resultText(res))
	}
	head := gitOut(t, k, "rev-parse", "HEAD")
	res := write("ops/two", escBody(5))
	refusedCleanly(t, k, head, res.Content[0].Text, res.IsError, "escaped_newlines")
}

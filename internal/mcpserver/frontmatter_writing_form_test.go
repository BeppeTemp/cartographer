package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-no-lost-data-17: concept_write over an existing page takes from it, key by
// key, how each value was written, so a page read and written back whole keeps
// its number, its boolean, its quoted value and its date byte-identical even
// when every value is sent as text.
func TestConceptWriteKeepsThePagesOwnWritingForm(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	const body = "# AC17\n\nThe page body.\n"
	seed := "---\ntype: Note\ntitle: AC17\npriority: 3\nflag: true\nversion: \"1.0\"\ntimestamp: 2024-01-15\n---\n" + body
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "notes", "ac17.md"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	text, isErr := callJSON(t, s, adminCtx, "concept_write",
		`{"id":"notes/ac17","frontmatter":{"type":"Note","title":"AC17","priority":"3","flag":"true","version":"1.0","timestamp":"2024-01-15"},"body":"# AC17\n\nThe page body.\n"}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err := k.ReadRaw("notes/ac17.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"priority: 3\n", "flag: true\n", "version: \"1.0\"\n", "timestamp: 2024-01-15\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing %q in\n%s", want, raw)
		}
	}
}

// AC-no-lost-data-19: the number the server itself sets is set as a number, so
// map_update of stale_after writes the same line as before this change.
func TestMapUpdateStaleAfterWritesTheSameLine(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	callOK(t, s, "map_update", `{"map":"ops","stale_after":30}`)
	raw, err := os.ReadFile(filepath.Join(k.DataRoot(), "ops", "_map.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "stale_after: 30\n") {
		t.Errorf("map_update wrote a different line:\n%s", raw)
	}
	if strings.Contains(string(raw), `stale_after: "30"`) {
		t.Errorf("the server's number was quoted:\n%s", raw)
	}
}

package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A concept_types list with a comment between items is still the map's type
// list (D-new-frontmatter-round-trip): the strict-ontology rule sees every item.
func TestStrictOntologyReadsACommentedConceptTypesList(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	desc := filepath.Join(k.DataRoot(), "ops", "_map.md")
	raw, err := os.ReadFile(desc)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(raw), "---\n", "---\nconcept_types:\n  - Note\n  # the second\n  - Task\n", 1)
	if err := os.WriteFile(desc, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_write", `{"id":"ops/x","frontmatter":{"type":"Other","title":"X"},"body":"# X\n"}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "(strict)") {
		t.Fatalf("a type outside the commented concept_types list was accepted: %+v", res)
	}
}

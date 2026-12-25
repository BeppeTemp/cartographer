package skillbundle

import (
	"io/fs"
	"strings"
	"testing"
)

// AC-map-descriptions-7
func TestSkillsDescribeTheMapsTheyCreate(t *testing.T) {
	t.Parallel()
	for file, needle := range map[string]string{
		"cartographer-kb-create/SKILL.md":               "passing that line as `description`",
		"cartographer-kb-create/references/ontology.md": "a `description` in `map_create`",
		"cartographer-kb-import/SKILL.md":               "each new one with a one-line `description`",
		"cartographer-kb-ingest-plan/SKILL.md":          "with a one-line `description`",
		"cartographer-kb-ingest/SKILL.md":               `description: "Primary sources`,
		"cartographer-kb-correct/SKILL.md":              `description: "Primary sources`,
	} {
		data, err := fs.ReadFile(FS, "bundled/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), needle) {
			t.Errorf("%s: missing %q", file, needle)
		}
	}
}

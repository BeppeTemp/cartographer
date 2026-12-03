package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
)

// #2512: supersede takes the retired page's line out of its map's curated
// index in the same commit (D344, D1768), so lint has no index_lists_retired.

func supersedeIndexKB(t *testing.T, index string) (*kb.KB, *Server) {
	t.Helper()
	k, _ := setupGitKB(t)
	k.AuthName = "docs"
	files := mapFiles("docs", "")
	files["docs/index.md"] = "---\ntype: Index\ntitle: docs\n---\n# docs\n\n" + index
	for _, n := range []string{"old", "new", "other"} {
		files["docs/"+n+".md"] = "---\ntype: Note\ntitle: " + n + "\n---\n# " + n + "\n"
	}
	seedIndexMaps(t, k, files)
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	return k, s
}

func TestSupersede_DropsTheCuratedIndexEntry(t *testing.T) {
	t.Parallel()
	k, s := supersedeIndexKB(t, "- [Old](old.md) - wrapped\n  description\n- [New](new.md)\n- [Other](other.md)\n")
	before := commitCount(t, k)
	res := callTool(t, s, "supersede", `{"source_id":"docs/old","target_id":"docs/new"}`)
	if res.IsError {
		t.Fatalf("%+v", res.Content)
	}
	text := res.Content[0].Text
	if !strings.Contains(text, "curated_indexes:") || !strings.Contains(text, "curated index docs/index.md: removed the entry for docs/old") {
		t.Fatalf("result = %s", text)
	}
	idx := readIdx(t, k, "docs")
	if strings.Contains(idx, "old.md") || strings.Contains(idx, "wrapped") || !strings.Contains(idx, "[New](new.md)") || !strings.Contains(idx, "[Other](other.md)") {
		t.Fatalf("index:\n%s", idx)
	}
	if commitCount(t, k) != before+1 {
		t.Fatalf("the supersede and the index edit are not one commit")
	}
	findings, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "index_lists_retired" {
			t.Errorf("lint after supersede: %s %s: %s", f.Check, f.Path, f.Message)
		}
	}
}

// A line citing the page beside another concept is prose that is not dropped:
// the supersede stands and the result says where the line is.
func TestSupersede_KeepsALineCitingOtherConcepts(t *testing.T) {
	t.Parallel()
	k, s := supersedeIndexKB(t, "- [Old](old.md) and [Other](other.md)\n- [New](new.md)\n")
	res := callTool(t, s, "supersede", `{"source_id":"docs/old","target_id":"docs/new"}`)
	if res.IsError {
		t.Fatalf("%+v", res.Content)
	}
	if !strings.Contains(res.Content[0].Text, "cites docs/old alongside other concepts, kept") {
		t.Fatalf("result = %s", res.Content[0].Text)
	}
	if !strings.Contains(readIdx(t, k, "docs"), "[Old](old.md) and [Other](other.md)") {
		t.Fatalf("index:\n%s", readIdx(t, k, "docs"))
	}
	old, err := k.ReadConcept("docs/old")
	if err != nil || !strings.Contains(old.FrontmatterRaw, "status: superseded") {
		t.Fatalf("source not superseded: %v\n%s", err, old.FrontmatterRaw)
	}
}

// A caller that may write the page but not rewrite the map's index (narrowed
// by type, as index_patch refuses) supersedes: the line stays and a note says
// so, which proves the caller's context reaches the scope check.
func TestSupersede_IndexNeedsTheMapGrant(t *testing.T) {
	t.Parallel()
	k, s := supersedeIndexKB(t, "- [Old](old.md)\n- [New](new.md)\n- [Other](other.md)\n")
	typed := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"docs"}, Types: []string{"Note"}}}}
	res, err := s.Tools()["supersede"].Handler(restrictedContext(typed), json.RawMessage(`{"source_id":"docs/old","target_id":"docs/new"}`))
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if !strings.Contains(res.Content[0].Text, "still lists docs/old, not edited") {
		t.Fatalf("result = %s", res.Content[0].Text)
	}
	if !strings.Contains(readIdx(t, k, "docs"), "[Old](old.md)") {
		t.Fatalf("index:\n%s", readIdx(t, k, "docs"))
	}
	old, err := k.ReadConcept("docs/old")
	if err != nil || !strings.Contains(old.FrontmatterRaw, "status: superseded") {
		t.Fatalf("source not superseded: %v\n%s", err, old.FrontmatterRaw)
	}
}

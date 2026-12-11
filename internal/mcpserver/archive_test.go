package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// archiveFixture lays out a live map "src" (index lines for mover and friend), a
// second live concept that links mover, and an "archive" map.
func archiveFixture(t *testing.T, srcContract, srcIndex string) (*kb.KB, *Server) {
	t.Helper()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	for rel, content := range map[string]string{
		"src/_map.md":      "---\ntype: Map\nkind: map\ntitle: Src\n" + srcContract + "---\n# Src\n",
		"src/index.md":     "---\ntype: Index\ntitle: Src\n---\n" + srcIndex,
		"src/friend.md":    "---\ntype: Note\ntitle: Friend\n---\nSee [mover](mover.md).\n",
		"src/mover.md":     "---\ntype: Note\ntitle: Mover\nstatus: active\nsuperseded_by: src/friend\n---\nBody [friend](friend.md).\n",
		"archive/_map.md":  "---\ntype: Map\nkind: map\ntitle: Archive\n---\n# Archive\n",
		"archive/index.md": "---\ntype: Index\ntitle: Archive\n---\n# Archive\n",
	} {
		abs := filepath.Join(k.DataRoot(), rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return k, s
}

func hashOf(t *testing.T, k *kb.KB, id string) string {
	t.Helper()
	d, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		t.Fatal(err)
	}
	return d.ContentHash
}

func archiveArgs(t *testing.T, k *kb.KB, extra string) string {
	return `{"id":"src/mover","if_match":"` + hashOf(t, k, "src/mover") + `"` + extra + `}`
}

// The reproduction of the plan issue: a plain map loses the entry and nothing
// is left behind; the archive map's curated index gains one (D907: every
// curated index is maintained).
func TestConceptArchive_MaintainsBothCuratedIndexes(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n- [friend](friend.md)\n")
	res := callTool(t, s, "concept_archive", archiveArgs(t, k, `,"reason":"replaced"`))
	if res.IsError {
		t.Fatalf("concept_archive: %+v", res.Content)
	}
	d, err := k.ReadConcept("archive/mover")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.FrontmatterRaw, "status: deprecated") || !strings.Contains(d.FrontmatterRaw, "title: Mover") {
		t.Errorf("status not written or frontmatter lost:\n%s", d.FrontmatterRaw)
	}
	if _, err := k.ReadConcept("src/mover"); err == nil {
		t.Error("source still readable")
	}
	idx, _ := k.ReadIndex("src")
	if strings.Contains(idx, "mover") || !strings.Contains(idx, "friend.md") {
		t.Errorf("source index wrong:\n%s", idx)
	}
	archIdx, _ := k.ReadIndex("archive")
	if !strings.Contains(archIdx, "mover.md") {
		t.Errorf("destination entry missing:\n%s", archIdx)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	if string(out["status"]) != `"deprecated"` {
		t.Errorf("status in result = %s", out["status"])
	}
	friend, _ := k.ReadConcept("src/friend")
	if !strings.Contains(friend.Body, "archive/mover.md") {
		t.Errorf("inbound link not rewritten:\n%s", friend.Body)
	}
	findings, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "broken_link" || f.Check == "index_lists_retired" {
			t.Errorf("lint after archive: %s %s: %s", f.Check, f.Path, f.Message)
		}
	}
	log, _ := os.ReadFile(filepath.Join(k.DataRoot(), "log.md"))
	if !strings.Contains(string(log), "concept_archive: src/mover -> archive/mover (deprecated, replaced)") {
		t.Errorf("log entry missing:\n%s", log)
	}
}

// concept_move maintains the curated index of the source map like
// concept_archive does: no map opts in or out.
func TestConceptMove_RemovesTheSourceEntry(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	if res := callTool(t, s, "concept_move", `{"source_id":"src/mover","target_id":"archive/mover"}`); res.IsError {
		t.Fatalf("concept_move: %+v", res.Content)
	}
	idx, _ := k.ReadIndex("src")
	if strings.Contains(idx, "mover") {
		t.Errorf("concept_move must remove the entry from a curated index:\n%s", idx)
	}
}

func TestConceptArchive_KeepsAMultiLinkLineAndReportsIt(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md) and [friend](friend.md)\n")
	res := callTool(t, s, "concept_archive", archiveArgs(t, k, ""))
	if res.IsError {
		t.Fatalf("concept_archive: %+v", res.Content)
	}
	idx, _ := k.ReadIndex("src")
	if !strings.Contains(idx, "friend.md") {
		t.Errorf("the line must be kept:\n%s", idx)
	}
	if !strings.Contains(res.Content[0].Text, "edit it by hand") {
		t.Errorf("result should report the kept line: %s", res.Content[0].Text)
	}
}

func TestConceptArchive_LeavesAGeneratedIndexAlone(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "index: generated\n", "- [mover](mover.md)\n")
	before, _ := k.ReadIndex("src")
	res := callTool(t, s, "concept_archive", archiveArgs(t, k, ""))
	if res.IsError {
		t.Fatalf("concept_archive: %+v", res.Content)
	}
	if strings.Contains(res.Content[0].Text, "removed the entry") {
		t.Errorf("a generated index is the server's, got: %s", res.Content[0].Text)
	}
	_ = before
}

func TestConceptArchive_AddsTheDestinationEntryWithItsStatus(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	args := archiveArgs(t, k, `,"status":"archived"`)
	if res := callTool(t, s, "concept_archive", args); res.IsError {
		t.Fatalf("concept_archive: %+v", res.Content)
	}
	archIdx, _ := k.ReadIndex("archive")
	if !strings.Contains(archIdx, "mover.md") {
		t.Errorf("destination entry missing:\n%s", archIdx)
	}
	d, _ := k.ReadConcept("archive/mover")
	if !strings.Contains(d.FrontmatterRaw, "status: archived") {
		t.Errorf("status:\n%s", d.FrontmatterRaw)
	}
}

func TestConceptArchive_Refusals(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	good := hashOf(t, k, "src/mover")
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "archive/mover.md"), []byte("---\ntype: Note\ntitle: Old\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, args, want string }{
		{"no id", `{"if_match":"x"}`, "'id' is required"},
		{"no if_match", `{"id":"src/mover"}`, "'if_match' is required"},
		{"unknown to", `{"id":"src/mover","if_match":"` + good + `","to":"nope"}`, "unknown map"},
		{"to with slash", `{"id":"src/mover","if_match":"` + good + `","to":"a/b"}`, "one map name"},
		{"bad status", `{"id":"src/mover","if_match":"` + good + `","status":"gone"}`, "status must be"},
		{"already in to", `{"id":"src/friend","if_match":"x","to":"src"}`, "already in src"},
		{"stale", `{"id":"src/mover","if_match":"deadbeef"}`, "stale_write:"},
		{"target exists", `{"id":"src/mover","if_match":"` + good + `"}`, "conflict: target already exists: archive/mover"},
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "src/replaced.md"), []byte("---\ntype: Note\ntitle: Replaced\nstatus: superseded\nsuperseded_by: src/mover\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, struct{ name, args, want string }{"superseded", `{"id":"src/replaced","if_match":"` + hashOf(t, k, "src/replaced") + `"}`, "is superseded"})
	for _, c := range cases {
		res := callTool(t, s, "concept_archive", c.args)
		if !res.IsError || !strings.Contains(res.Content[0].Text, c.want) {
			t.Errorf("%s: got %+v, want error containing %q", c.name, res.Content, c.want)
		}
	}
	// Nothing was written by any refusal.
	d, err := k.ReadConcept("src/mover")
	if err != nil || !strings.Contains(d.FrontmatterRaw, "status: active") {
		t.Errorf("a refusal wrote to the source: %v %v", err, d)
	}
	if d, err := k.ReadConcept("src/replaced"); err != nil || !strings.Contains(d.FrontmatterRaw, "status: superseded") {
		t.Errorf("the superseded refusal wrote to the page: %v %v", err, d)
	}
}

func TestConceptArchive_IsAdvancedAndNotReadOnly(t *testing.T) {
	t.Parallel()
	_, s := archiveFixture(t, "", "")
	tool, ok := s.Tools()["concept_archive"]
	if !ok {
		t.Fatal("not registered")
	}
	if !advancedToolNames["concept_archive"] || tool.ReadOnly {
		t.Errorf("advanced=%v readonly=%v", advancedToolNames["concept_archive"], tool.ReadOnly)
	}
	if len(tool.Description) > 600 || strings.Contains(tool.Description, "D3") {
		t.Errorf("description over the budget or citing a decision (%d chars)", len(tool.Description))
	}
}

// A late filesystem failure after the status write: explicit error, nothing
// committed (the concept_move contract).
func TestConceptArchive_LateFailureIsAnErrorNamingBothIDs(t *testing.T) {
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	orig := conceptMoveRemove
	t.Cleanup(func() { conceptMoveRemove = orig })
	conceptMoveRemove = func(string) error { return os.ErrPermission }
	res := callTool(t, s, "concept_archive", archiveArgs(t, k, ""))
	if !res.IsError || !strings.Contains(res.Content[0].Text, "src/mover") || !strings.Contains(res.Content[0].Text, "archive/mover") {
		t.Errorf("got %+v", res.Content)
	}
}

// #1280: a legacy page whose name is not a slug stays movable under that name,
// while renaming it to another non-slug name, or a new page, is refused.
func TestConceptMove_KeepsALegacyStem(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	legacy := "---\ntype: Note\ntitle: Legacy\n---\nLegacy body.\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "src", "legacy_name.md"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := callTool(t, s, "concept_move", `{"source_id":"src/legacy_name","target_id":"archive/legacy_name"}`); res.IsError {
		t.Fatalf("move of a legacy-named page: %+v", res.Content)
	}
	if _, err := k.ReadConcept("archive/legacy_name"); err != nil {
		t.Fatalf("target missing: %v", err)
	}
	if res := callTool(t, s, "concept_move", `{"source_id":"archive/legacy_name","target_id":"archive/other_name"}`); !res.IsError {
		t.Error("a move to a new non-slug name was accepted")
	}
}

// A linker whose frontmatter does not parse used to abort concept_move after
// the files had moved, leaving a half-done tree. It is refused up front.
func TestConceptMove_RefusesAnUnparsableLinkerBeforeMovingAnything(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	bad := "---\ntype: Note\ntitle: Bad\ntags: [a, b\n---\nSee [mover](mover.md).\n"
	badPath := filepath.Join(k.DataRoot(), "src/bad.md")
	if err := os.WriteFile(badPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_move", `{"source_id":"src/mover","target_id":"archive/mover"}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "src/bad") || !strings.Contains(res.Content[0].Text, "nothing moved") {
		t.Fatalf("got %+v, want a refusal naming src/bad", res.Content)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "src/mover.md")); err != nil {
		t.Errorf("the source moved anyway: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "archive/mover.md")); err == nil {
		t.Error("the target was written")
	}
	if got, _ := os.ReadFile(badPath); string(got) != bad {
		t.Errorf("the linker was touched:\n%s", got)
	}
	// A linker whose frontmatter is broken but which has no link to rewrite
	// (it only names the id in prose) never blocked a move and still does not.
	prose := "---\ntype: Note\ntitle: Prose\ntags: [a, b\n---\nMentions src/mover in prose only.\n"
	prosePath := filepath.Join(k.DataRoot(), "src/prose.md")
	if err := os.WriteFile(prosePath, []byte(prose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(badPath); err != nil {
		t.Fatal(err)
	}
	if res := callTool(t, s, "concept_move", `{"source_id":"src/mover","target_id":"archive/mover"}`); res.IsError {
		t.Errorf("a linker with nothing to rewrite blocked the move: %+v", res.Content)
	}
	if got, _ := os.ReadFile(prosePath); string(got) != prose {
		t.Errorf("the prose-only page was touched:\n%s", got)
	}
}

// rewrite_links=false never reads the linkers, so a broken one does not block.
func TestConceptMove_RewriteLinksFalseIgnoresAnUnparsableLinker(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	bad := "---\ntype: Note\ntitle: Bad\ntags: [a, b\n---\nSee [mover](mover.md).\n"
	badPath := filepath.Join(k.DataRoot(), "src/bad.md")
	if err := os.WriteFile(badPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_move", `{"source_id":"src/mover","target_id":"archive/mover","rewrite_links":false}`)
	if strings.Contains(res.Content[0].Text, "nothing moved: these pages") {
		t.Fatalf("blocked by a linker: %+v", res.Content)
	}
	if got, _ := os.ReadFile(badPath); string(got) != bad {
		t.Errorf("the linker was touched:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "archive/mover.md")); err != nil && !res.IsError {
		t.Errorf("a successful move left no target: %v", err)
	}
}

// #2710: a reserved name is never an archive target, with map_create's refusal.
func TestConceptArchive_RefusesAReservedTarget(t *testing.T) {
	t.Parallel()
	k, s := archiveFixture(t, "", "- [mover](mover.md)\n")
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "services"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_archive", archiveArgs(t, k, `,"to":"services"`))
	if !res.IsError || !strings.Contains(res.Content[0].Text, "reserved for service descriptors") {
		t.Fatalf("want the reserved-name refusal, got %+v", res)
	}
	if _, err := k.ReadConcept("src/mover"); err != nil {
		t.Errorf("source moved: %v", err)
	}
}

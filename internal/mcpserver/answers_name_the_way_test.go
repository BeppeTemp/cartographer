package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// Six answers that named the wrong way out, or none (#2926).

func TestPatchRefusesAnUnknownEditKey(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{"arch/a": "---\ntype: Note\ntitle: A\n---\n# A\n\nx x\n"})
	for tool, args := range map[string]string{
		"concept_patch": `{"id":"arch/a","if_match":"any","edits":[{"old_string":"x","new_string":"y","replace_al":true}]}`,
		"index_patch":   `{"path":"ops","if_match":"any","edits":[{"old_string":"x","new_string":"y","replace_al":true}]}`,
	} {
		res := callTool(t, s, tool, args)
		got := resultText(res)
		if !res.IsError || !strings.Contains(got, "edit 1 of 1: an edits item does not take the field(s) replace_al") || !strings.Contains(got, "replace_all?") {
			t.Errorf("%s: %q", tool, got)
		}
	}
}

func TestScriptCallOfAWritingToolReturnsItsResultAlone(t *testing.T) {
	k, _ := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	s := New("test")
	s.SetKBName("kb-a")
	RegisterKBTools(s, k, Deps{})
	args := map[string]any{"id": "notes/a", "frontmatter": map[string]any{"type": "Note", "title": "A"}, "body": "# A\n"}
	text, err := pluginKB{s: s, name: "kb-a"}.Call(authLocalContext(), "concept_write", args)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil || out["content_hash"] == nil {
		t.Fatalf("a script cannot read %q: %v", text, err)
	}
	// The same call by an agent does carry the second block.
	if res := s.callTool(authLocalContext(), "log_append", json.RawMessage(`{"entry":"e"}`)); len(res.Content) < 2 {
		t.Fatalf("the KB under test is not pending: %q", resultText(res))
	}
}

func TestFlatParentRefusalNamesTheOneBatch(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{
		"arch/p": "---\ntype: Note\ntitle: P\n---\n# P\n",
		"arch/s": "---\ntype: Note\ntitle: S\n---\n# S\n",
		"arch/l": "---\ntype: Note\ntitle: L\n---\n# L\n\n[[arch/s]] [[arch/p]] [[arch/l]]\n",
	})
	res := callTool(t, s, "concept_write", `{"id":"arch/p/c","frontmatter":{"type":"Note","title":"C"},"body":"# C\n"}`)
	if got := resultText(res); !res.IsError || !strings.Contains(got, "link it from arch/p in one concept_batch") {
		t.Errorf("concept_write: %q", got)
	}
	move := `{"source_id":"arch/s","target_id":"arch/p/s"}`
	res = callTool(t, s, "concept_move", move)
	if got := resultText(res); !res.IsError || !strings.Contains(got, "link arch/s from arch/p with concept_patch, then repeat the concept_move") || strings.Contains(got, "write ") {
		t.Fatalf("concept_move: %q", got)
	}
	// The way it names works.
	callOK(t, s, "concept_expand", `{"id":"arch/p"}`)
	var page struct {
		Hash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(callOK(t, s, "concept_read", `{"id":"arch/p"}`)), &page); err != nil {
		t.Fatal(err)
	}
	callOK(t, s, "concept_patch", `{"id":"arch/p","if_match":"`+page.Hash+`","old_string":"# P","new_string":"# P\n\n[[arch/s]]"}`)
	callOK(t, s, "concept_move", move)
}

func TestExpandedChildRefusalNamesTheParentLink(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{
		"ops/p/index": "---\ntype: Note\ntitle: P\n---\n# P\n",
		"ops/l":       "---\ntype: Note\ntitle: L\n---\n# L\n\n[[ops/p]] [[ops/l]]\n",
		"ops/index":   "# Ops\n\n- [p](p/index.md)\n- [l](l.md)\n",
	})
	// Linked from another page, so the parent's link is all that lacks.
	linker := `{"op":"write","id":"ops/m","frontmatter":{"type":"Note","title":"M"},"body":"# M\n\n[[ops/p/c]] [[ops/m]]\n","index_entry":true}`
	res := callTool(t, s, "concept_batch", gateBatch(gateWrite("ops/p/c", "C", "# C\n", true, ""), linker))
	got := resultText(res)
	if !res.IsError || !strings.Contains(got, "add a link to ops/p/c in the page ops/p") || strings.Contains(got, "index_entry: true") {
		t.Errorf("linked elsewhere: %q", got)
	}
	// Linked from nowhere: the parent's link clears both findings.
	res = callTool(t, s, "concept_batch", gateBatch(gateWrite("ops/p/c", "C", "# C\n", true, "")))
	got = resultText(res)
	if !res.IsError || !strings.Contains(got, "add a link to ops/p/c in the page ops/p") || strings.Contains(got, "index_entry: true") {
		t.Errorf("linked from nowhere: %q", got)
	}
}

func TestMapUpdateNamesThePathOfAWrongValue(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{"arch/a": "---\ntype: Note\ntitle: A\n---\n# A\n"})
	for args, want := range map[string]string{
		`{"map":"ops","value_synonyms":{"tag":{"A":["AA"]}}}`: `argument "value_synonyms.tag" must be an array of strings (got object)`,
		`{"map":"ops","value_synonyms":{"tag":["a",3]}}`:      `argument "value_synonyms.tag.1" must be a string (got number)`,
	} {
		res := callTool(t, s, "map_update", args)
		if got := resultText(res); !res.IsError || !strings.Contains(got, want) {
			t.Errorf("%s: %q", args, got)
		}
	}
}

func TestConceptReadOfAnArtifactPointsToArtifactRead(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{"arch/a": "---\ntype: Note\ntitle: A\n---\n# A\n"})
	for _, path := range []string{"skills/x/SKILL.md", "agents/x.md", "hooks/x/run.sh", "mcp/x.json", "templates/x.md", "instructions.md"} {
		putArtifact(t, k, path)
		res := callTool(t, s, "concept_read", `{"id":"`+path+`"}`)
		if got := resultText(res); !res.IsError || !strings.Contains(got, `artifact_read path "`+path+`"`) {
			t.Errorf("%s: %q", path, got)
		}
	}
	res := callTool(t, s, "concept_read", `{"id":"arch/a.md"}`)
	if got := resultText(res); !strings.Contains(got, `use "arch/a"`) {
		t.Errorf("a concept with .md: %q", got)
	}
}

// putArtifact writes a file at an artifact path of the KB.
func putArtifact(t *testing.T, k *kb.KB, path string) {
	t.Helper()
	file := filepath.Join(k.Root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pageHash is the content hash concept_read answers for id.
func pageHash(t *testing.T, s *Server, id string) string {
	t.Helper()
	var page struct {
		Hash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(callOK(t, s, "concept_read", `{"id":"`+id+`"}`)), &page); err != nil {
		t.Fatal(err)
	}
	return page.Hash
}

// moveByBatch is the batch a refusal names for a move that keeps the links.
func moveByBatch(t *testing.T, s *Server, source, target, parent string) {
	t.Helper()
	callOK(t, s, "concept_batch", gateBatch(
		gateWrite(target, "S", "# S\n", false, ""),
		`{"op":"patch","id":"`+parent+`","if_match":"`+pageHash(t, s, parent)+`","old_string":"# P","new_string":"# P\n\n[[`+target+`]]"}`,
		`{"op":"delete","id":"`+source+`"}`,
	))
}

func moveKB(t *testing.T, parent string) *Server {
	t.Helper()
	k := gateKB(t)
	files := map[string]string{
		"ops/s": "---\ntype: Note\ntitle: S\n---\n# S\n",
		"ops/l": "---\ntype: Note\ntitle: L\n---\n# L\n\n[[ops/p]] [[ops/l]]\n",
		parent:  "---\ntype: Note\ntitle: P\n---\n# P\n\n[[ops/l]]\n",
	}
	files["ops/index"] = "# Ops\n\n- [p](p.md)\n- [s](s.md)\n- [l](l.md)\n"
	if strings.HasSuffix(parent, "/index") {
		files["ops/index"] = "# Ops\n\n- [p](p/index.md)\n- [s](s.md)\n- [l](l.md)\n"
	}
	return gateSeed(t, k, files)
}

func TestMoveIntoAnExpandedPageNamesAWayThatWorks(t *testing.T) {
	move := `{"source_id":"ops/s","target_id":"ops/p/s"}`
	s := moveKB(t, "ops/p/index")
	res := callTool(t, s, "concept_move", move)
	if got := resultText(res); !res.IsError || !strings.Contains(got, "add a link to ops/s in the page ops/p with concept_patch, then repeat the concept_move") {
		t.Fatalf("%q", got)
	}
	callOK(t, s, "concept_patch", `{"id":"ops/p","if_match":"`+pageHash(t, s, "ops/p")+`","old_string":"# P","new_string":"# P\n\n[[ops/s]]"}`)
	callOK(t, s, "concept_move", move)

	s = moveKB(t, "ops/p/index")
	res = callTool(t, s, "concept_move", `{"source_id":"ops/s","target_id":"ops/p/s","rewrite_links":false}`)
	if got := resultText(res); !res.IsError || !strings.Contains(got, "one concept_batch that writes ops/p/s, links it from ops/p and deletes ops/s") {
		t.Fatalf("keeping links: %q", got)
	}
	moveByBatch(t, s, "ops/s", "ops/p/s", "ops/p")
}

func TestMoveBelowAFlatPageKeepingLinksNamesTheBatch(t *testing.T) {
	s := moveKB(t, "ops/p")
	res := callTool(t, s, "concept_move", `{"source_id":"ops/s","target_id":"ops/p/s","rewrite_links":false}`)
	if got := resultText(res); !res.IsError || !strings.Contains(got, "expand ops/p first with concept_expand, then send one concept_batch that writes ops/p/s, links it from ops/p and deletes ops/s") {
		t.Fatalf("%q", got)
	}
	callOK(t, s, "concept_expand", `{"id":"ops/p"}`)
	moveByBatch(t, s, "ops/s", "ops/p/s", "ops/p")
}

func TestMoveBelowAPageOfTheSameListSaysMoveItFirst(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{
		"arch/q": "---\ntype: Note\ntitle: Q\n---\n# P\n\n[[arch/l]]\n",
		"arch/s": "---\ntype: Note\ntitle: S\n---\n# S\n",
		"arch/l": "---\ntype: Note\ntitle: L\n---\n# L\n\n[[arch/q]] [[arch/s]] [[arch/l]]\n",
	})
	res := callTool(t, s, "concept_move", `{"moves":[{"source_id":"arch/q","target_id":"arch/p"},{"source_id":"arch/s","target_id":"arch/p/s"}]}`)
	if got := resultText(res); !res.IsError || !strings.Contains(got, "move arch/q to arch/p in a concept_move of its own first; then ") || !strings.Contains(got, "expand arch/p first") {
		t.Fatalf("%q", got)
	}
	callOK(t, s, "concept_move", `{"source_id":"arch/q","target_id":"arch/p"}`)
	callOK(t, s, "concept_expand", `{"id":"arch/p"}`)
	callOK(t, s, "concept_patch", `{"id":"arch/p","if_match":"`+pageHash(t, s, "arch/p")+`","old_string":"[[arch/l]]","new_string":"[[arch/l]] [[arch/s]]"}`)
	callOK(t, s, "concept_move", `{"source_id":"arch/s","target_id":"arch/p/s"}`)
}

func TestArtifactPathIsNamedToAWholeKBReader(t *testing.T) {
	k := gateKB(t)
	s := New("test")
	s.SetKBName("kb-a")
	RegisterKBTools(s, k, Deps{})
	putArtifact(t, k, "skills/x/SKILL.md")
	read := func(p auth.Principal) string {
		return resultText(s.callTool(ptCtx(p), "concept_read", json.RawMessage(`{"id":"skills/x/SKILL.md"}`)))
	}
	if got := read(readerOf(kbName(k))); !strings.Contains(got, `artifact_read path "skills/x/SKILL.md"`) {
		t.Errorf("a whole-KB reader: %q", got)
	}
	narrow := auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{{KB: kbName(k), Maps: []string{"ops"}}}}}
	if got := read(narrow); strings.Contains(got, "artifact_read") {
		t.Errorf("a narrower reader: %q", got)
	}
}

// The parent's page is of a type the caller's grant does not reach.
func TestFlatParentRefusalFollowsTheCallersView(t *testing.T) {
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{
		"arch/p": "---\ntype: Plan\ntitle: P\n---\n# P\n",
		"arch/s": "---\ntype: Note\ntitle: S\n---\n# S\n",
	})
	s.SetKBName("kb-a")
	ctx := ptCtx(auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{{KB: kbName(k), Write: true, Types: []string{"Note"}}}}})
	for tool, args := range map[string]string{
		"concept_write": `{"id":"arch/p/c","frontmatter":{"type":"Note","title":"C"},"body":"# C\n"}`,
		"concept_batch": gateBatch(gateWrite("arch/p/c", "C", "# C\n", false, "")),
		"concept_move":  `{"source_id":"arch/s","target_id":"arch/p/s","rewrite_links":false}`,
	} {
		res := s.callTool(ctx, tool, json.RawMessage(args))
		if got := resultText(res); !res.IsError || !strings.Contains(got, "outside_scope") || strings.Contains(got, "flat page") {
			t.Errorf("%s: %q", tool, got)
		}
	}
}

func TestTransferBelowAFlatPageIsRefused(t *testing.T) {
	f := newTransferFixture(t)
	xferWrite(t, f.a, "notes/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	xferWrite(t, f.a, "notes/h.md", "---\ntype: Note\ntitle: H\n---\n# H\n")
	xferWrite(t, f.a, "notes/i.md", "---\ntype: Note\ntitle: I\n---\n# I\n")
	xferCommit(t, f.a)
	xferWrite(t, f.b, "wiki/keep.md", "---\ntype: Note\ntitle: Keep\n---\nkeep\n")
	xferCommit(t, f.b)
	move := `{"target_kb":"kb-b","moves":[{"source_id":"notes/a","target_id":"wiki/keep/a"}]}`
	res := f.transfer(t, move)
	if got := xferText(res); !res.IsError || !strings.Contains(got, "expand wiki/keep there with concept_expand, then transfer notes/a") {
		t.Fatalf("%q", got)
	}
	srvB := New("test")
	RegisterKBTools(srvB, f.b, Deps{})
	callOK(t, srvB, "concept_expand", `{"id":"wiki/keep"}`)
	if res := f.transfer(t, move); res.IsError {
		t.Fatalf("after the expand: %s", xferText(res))
	}
	// A parent the same list brings lands first, in a call of its own.
	res = f.transfer(t, `{"target_kb":"kb-b","moves":[{"source_id":"notes/h","target_id":"wiki/h"},{"source_id":"notes/i","target_id":"wiki/h/i"}]}`)
	if got := xferText(res); !res.IsError || !strings.Contains(got, "transfer notes/h to wiki/h in a call of its own first") {
		t.Fatalf("a parent of the same list: %q", got)
	}
	for _, one := range []string{`{"source_id":"notes/h","target_id":"wiki/h"}`, ""} {
		if one == "" {
			callOK(t, srvB, "concept_expand", `{"id":"wiki/h"}`)
			one = `{"source_id":"notes/i","target_id":"wiki/h/i"}`
		}
		if res := f.transfer(t, `{"target_kb":"kb-b","moves":[`+one+`]}`); res.IsError {
			t.Fatalf("%s: %s", one, xferText(res))
		}
	}
}

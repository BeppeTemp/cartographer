package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

type expandEntry struct {
	ID          string `json:"id"`
	ContentHash string `json:"content_hash"`
	Expanded    bool   `json:"expanded"`
}

func batchExpandEntries(t *testing.T, res ToolResult) []expandEntry {
	t.Helper()
	if res.IsError {
		t.Fatalf("concept_batch failed: %s", res.Content[0].Text)
	}
	var out struct {
		Results []expandEntry `json:"results"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	return out.Results
}

func gitCommitCount(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "rev-list", "--count", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// AC-import-session-7: a write then an expand of the same new id is one commit
// and one log entry, and the page reads under the same ConceptID, expanded.
func TestConceptBatch_CreateAndExpandIsOneCommit(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	before := gitCommitCount(t, k.Root)

	res := batchFixtureCall(t, s, 2, []map[string]any{
		{"op": "write", "id": "batch/parent", "frontmatter": map[string]any{"type": "Note", "title": "Parent"}, "body": "# Parent\n\n[[batch/parent/child]]\n"},
		{"op": "expand", "id": "batch/parent"},
		{"op": "write", "id": "batch/parent/child", "frontmatter": map[string]any{"type": "Note", "title": "Child"}, "body": "# Child\n\n[[batch/parent]]\n"},
	})
	entries := batchExpandEntries(t, res)
	if len(entries) != 3 || entries[0].ID != "batch/parent" || entries[1].ID != "batch/parent" || entries[2].ID != "batch/parent/child" {
		t.Fatalf("one entry per operation, in order: %+v", entries)
	}
	if entries[0].Expanded || !entries[1].Expanded || entries[2].Expanded {
		t.Errorf("only the expand entry carries expanded: %+v", entries)
	}
	if entries[0].ContentHash == "" || entries[0].ContentHash != entries[1].ContentHash {
		t.Errorf("both entries carry the final content_hash: %+v", entries)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", "parent", "index.md")); err != nil {
		t.Errorf("index.md missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", "parent.md")); !os.IsNotExist(err) {
		t.Errorf("no flat file may exist: %v", err)
	}
	if c, err := k.ReadConcept(okf.ConceptID("batch/parent")); err != nil || c.ContentHash != entries[0].ContentHash {
		t.Errorf("ReadConcept(batch/parent) = %v, %v", c, err)
	}
	if after := gitCommitCount(t, k.Root); after == before {
		t.Error("the batch must commit")
	}
	if n := func() int { l, _ := k.ReadRaw("log.md"); return strings.Count(l, "concept_batch (") }(); n != 1 {
		t.Errorf("want one concept_batch log entry, got %d", n)
	}
	log, _ := k.ReadRaw("log.md")
	if !strings.Contains(log, "- batch/parent (expanded)") {
		t.Errorf("the log line does not say the page was expanded:\n%s", log)
	}
}

// AC-child-under-flat-page-1: a child below a flat page is refused by the batch
// (dry_run too), by concept_write and by concept_move, and nothing is committed.
func TestConceptBatchExpand_ChildBelowAFlatPageIsRefused(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	page := func(id, body string) map[string]any {
		return map[string]any{"op": "write", "id": id, "frontmatter": map[string]any{"type": "Note", "title": "P"}, "body": body}
	}
	parent := page("batch/parent", "# P\n\n[[batch/parent/child]]\n")
	child := page("batch/parent/child", "# P\n\n[[batch/parent]]\n")
	// A parent the batch creates is expanded by the batch; one that exists, by
	// concept_expand first.
	newParent := []string{`"op":"expand","id":"batch/parent"`, "after the write of batch/parent"}
	existing := []string{"concept_expand", "link it from batch/parent"}
	check := func(what, before string, res ToolResult, wants []string, not string) {
		t.Helper()
		text := strings.ReplaceAll(res.Content[0].Text, `\"`, `"`)
		for _, want := range append([]string{"expanded_ambiguous"}, wants...) {
			if !res.IsError || !strings.Contains(text, want) {
				t.Errorf("%s: want %s in the refusal, got %s", what, want, text)
			}
		}
		if strings.Contains(text, not) {
			t.Errorf("%s: the refusal names %s: %s", what, not, text)
		}
		if after := gitCommitCount(t, k.Root); after != before {
			t.Errorf("%s: committed", what)
		}
		if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", "parent")); !os.IsNotExist(err) {
			t.Errorf("%s: a folder was left behind: %v", what, err)
		}
	}
	before := gitCommitCount(t, k.Root)
	for _, ops := range [][]map[string]any{{parent, child}, {child, parent}} {
		check("batch", before, batchFixtureCall(t, s, 2, ops), newParent, "concept_expand")
		dry := artifactCallMsg(t, 3, "concept_batch", map[string]any{"operations": ops, "dry_run": true})
		check("dry run", before, decodeToolResult(t, runMCPSequence(t, s, []string{initMsg, dry})[1]), newParent, "concept_expand")
	}

	batchExpandEntries(t, batchFixtureCall(t, s, 4, []map[string]any{
		page("batch/parent", "# P\n"), page("batch/kid", "# P\n\n[[batch/parent]]\n"),
	}))
	before = gitCommitCount(t, k.Root)
	call := func(id int, tool string, args map[string]any) ToolResult {
		return decodeToolResult(t, runMCPSequence(t, s, []string{initMsg, artifactCallMsg(t, id, tool, args)})[1])
	}
	check("concept_write", before, call(5, "concept_write", map[string]any{"id": "batch/parent/child", "frontmatter": child["frontmatter"], "body": child["body"]}), existing, `"op":"expand"`)
	check("concept_move", before, call(6, "concept_move", map[string]any{"source_id": "batch/kid", "target_id": "batch/parent/kid"}), []string{"concept_expand", "link batch/kid from batch/parent"}, `"op":"expand"`)
	check("batch below an existing page", before, batchFixtureCall(t, s, 7, []map[string]any{child}), existing, `"op":"expand"`)
}

// The way out the refusal names commits in a map with a curated index, where the
// batch's expand of an existing page is refused (#2913).
func TestChildBelowAFlatPage_NamedWayOutInCuratedMap(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	seedIndexMaps(t, k, mapFiles("pages", ""))
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	call := func(tool, args string) string {
		t.Helper()
		text, isErr := callJSON(t, s, adminCtx, tool, args)
		if isErr {
			t.Fatalf("%s: %s", tool, text)
		}
		return text
	}
	call("concept_write", cwArgs("pages/flat", "Flat", "# Flat\n", map[string]any{"index_entry": true}))
	child := cwArgs("pages/flat/child", "Child", "# Child\n\n[[pages/flat]]\n", nil)
	text, isErr := callJSON(t, s, adminCtx, "concept_write", child)
	if !isErr || !strings.Contains(text, "expand pages/flat first with concept_expand") || strings.Contains(strings.ReplaceAll(text, `\"`, `"`), `"op"`) {
		t.Fatalf("refusal: err=%v %s", isErr, text)
	}
	call("concept_expand", `{"id":"pages/flat"}`)
	res := batchFixtureCall(t, s, 2, []map[string]any{
		{"op": "write", "id": "pages/flat/child", "frontmatter": map[string]any{"type": "Note", "title": "Child"}, "body": "# Child\n\n[[pages/flat]]\n"},
		{"op": "patch", "id": "pages/flat", "if_match": readHash(t, k, "pages/flat"), "old_string": "# Flat", "new_string": "# Flat\n\n[[pages/flat/child]]"},
	})
	if res.IsError {
		t.Fatal(res.Content[0].Text)
	}
}

// For a parent the batch creates, the way out the refusal names is the batch's
// own expand, curated index included.
func TestChildBelowANewFlatPage_NamedWayOutInCuratedMap(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	seedIndexMaps(t, k, mapFiles("pages", ""))
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	parent := map[string]any{"op": "write", "id": "pages/flat", "frontmatter": map[string]any{"type": "Note", "title": "Flat"}, "body": "# Flat\n\n[[pages/flat/child]]\n", "index_entry": true}
	child := map[string]any{"op": "write", "id": "pages/flat/child", "frontmatter": map[string]any{"type": "Note", "title": "Child"}, "body": "# Child\n\n[[pages/flat]]\n"}
	res := batchFixtureCall(t, s, 2, []map[string]any{parent, child})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "after the write of pages/flat") {
		t.Fatalf("refusal: %+v", res.Content)
	}
	res = batchFixtureCall(t, s, 3, []map[string]any{parent, {"op": "expand", "id": "pages/flat"}, child})
	if res.IsError {
		t.Fatal(res.Content[0].Text)
	}
}

// AC-child-under-flat-page-2: a batch that expands the parent commits, wherever the
// child is; an expand of a new parent follows the write that creates it.
func TestConceptBatchExpand_DocumentedBatchCommits(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	page := func(id, link string) map[string]any {
		return map[string]any{"op": "write", "id": id, "frontmatter": map[string]any{"type": "Note", "title": id}, "body": "[[" + link + "]]\n"}
	}
	for i, order := range []string{"cwe", "wce", "wec"} {
		id := "batch/new-" + order
		byKind := map[rune]map[string]any{
			'w': page(id, id+"/child"), 'e': {"op": "expand", "id": id}, 'c': page(id+"/child", id),
		}
		var ops []map[string]any
		for _, r := range order {
			ops = append(ops, byKind[r])
		}
		batchExpandEntries(t, batchFixtureCall(t, s, 10+i, ops))
	}
	for i, order := range []string{"ce", "ec"} {
		id := "batch/old-" + order
		batchExpandEntries(t, batchFixtureCall(t, s, 20+i, []map[string]any{page(id, "batch/new-cwe")}))
		byKind := map[rune]map[string]any{'e': {"op": "expand", "id": id}, 'c': page(id+"/child", id)}
		ops := []map[string]any{byKind[rune(order[0])], byKind[rune(order[1])], page(id+"-linker", id+"/child")}
		batchExpandEntries(t, batchFixtureCall(t, s, 30+i, ops))
	}
}

func TestConceptBatch_ExpandExisting(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	note := map[string]any{"type": "Note", "title": "Flat"}
	if r := batchFixtureCall(t, s, 2, []map[string]any{{"op": "write", "id": "batch/flat", "frontmatter": note, "body": "# Flat\n\nbody\n"}}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	hash := readHash(t, k, "batch/flat")

	// A stale if_match refuses the batch and leaves the flat file.
	res := batchFixtureCall(t, s, 3, []map[string]any{{"op": "expand", "id": "batch/flat", "if_match": "stale"}})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "stale_write") {
		t.Fatalf("stale if_match: %+v", res.Content)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", "flat.md")); err != nil {
		t.Fatalf("a refused expand must leave the flat file: %v", err)
	}

	before := gitCommitCount(t, k.Root)
	res = batchFixtureCall(t, s, 4, []map[string]any{{"op": "expand", "id": "batch/flat", "if_match": hash}})
	entries := batchExpandEntries(t, res)
	if len(entries) != 1 || !entries[0].Expanded || entries[0].ContentHash == "" {
		t.Fatalf("entries: %+v", entries)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", "flat", "index.md")); err != nil {
		t.Errorf("index.md missing: %v", err)
	}
	if after := gitCommitCount(t, k.Root); after == before {
		t.Error("the batch must commit")
	}

	// Expanding it again, and an absent id, are refused.
	res = batchFixtureCall(t, s, 5, []map[string]any{{"op": "expand", "id": "batch/flat"}})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "operation 1 of 1 (batch/flat): already_expanded") {
		t.Errorf("second expand (one label, 1-based): %+v", res.Content)
	}
	res = batchFixtureCall(t, s, 6, []map[string]any{{"op": "expand", "id": "batch/ghost"}})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "not found") {
		t.Errorf("absent id: %+v", res.Content)
	}
}

// AC-import-session-8: the refusals of an expand, each before anything is written.
func TestConceptBatch_ExpandRefusals(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	note := map[string]any{"type": "Note", "title": "Seed"}
	if r := batchFixtureCall(t, s, 2, []map[string]any{{"op": "write", "id": "batch/seed", "frontmatter": note, "body": "# Seed\n\nold\n"}}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	hash := readHash(t, k, "batch/seed")
	headBefore, _ := gitx.HeadSHA(k.Root)

	cases := []struct {
		name string
		ops  []map[string]any
		want string
	}{
		{"after a patch", []map[string]any{
			{"op": "patch", "id": "batch/seed", "if_match": hash, "old_string": "old", "new_string": "new"},
			{"op": "expand", "id": "batch/seed"},
		}, "duplicate id in batch"},
		{"after an update write", []map[string]any{
			{"op": "write", "id": "batch/seed", "if_match": hash, "frontmatter": note, "body": "# Seed\n\nnew\n"},
			{"op": "expand", "id": "batch/seed"},
		}, "duplicate id in batch"},
		{"second expand", []map[string]any{
			{"op": "write", "id": "batch/fresh", "frontmatter": note, "body": "# Fresh\n"},
			{"op": "expand", "id": "batch/fresh"},
			{"op": "expand", "id": "batch/fresh"},
		}, "duplicate id in batch"},
		{"expand twice of an existing page", []map[string]any{
			{"op": "expand", "id": "batch/seed"},
			{"op": "expand", "id": "batch/seed"},
		}, "duplicate id in batch"},
		{"after a delete", []map[string]any{
			{"op": "delete", "id": "batch/seed"},
			{"op": "expand", "id": "batch/seed"},
		}, "cannot be expanded in the batch that deletes it"},
		{"before a delete", []map[string]any{
			{"op": "expand", "id": "batch/seed"},
			{"op": "delete", "id": "batch/seed"},
		}, "duplicate id in batch"},
		{"another field", []map[string]any{
			{"op": "expand", "id": "batch/seed", "body": "x"},
		}, "an expand operation takes only 'id' and 'if_match'"},
		{"another field after a creating write", []map[string]any{
			{"op": "write", "id": "batch/fresh", "frontmatter": note, "body": "# Fresh\n"},
			{"op": "expand", "id": "batch/fresh", "frontmatter": note},
		}, "an expand operation takes only 'id' and 'if_match'"},
		{"one segment id", []map[string]any{
			{"op": "expand", "id": "seed"},
		}, "exactly 2 segments"},
		{"three segment id", []map[string]any{
			{"op": "expand", "id": "batch/seed/part"},
		}, "exactly 2 segments"},
		{"if_match on a page the batch creates", []map[string]any{
			{"op": "write", "id": "batch/fresh", "frontmatter": note, "body": "# Fresh\n"},
			{"op": "expand", "id": "batch/fresh", "if_match": hash},
		}, "stale_write"},
	}
	for i, c := range cases {
		res := batchFixtureCall(t, s, 10+i, c.ops)
		if !res.IsError || !strings.Contains(res.Content[0].Text, c.want) {
			t.Errorf("%s: want a refusal containing %q, got %+v", c.name, c.want, res.Content)
		}
	}
	if head, _ := gitx.HeadSHA(k.Root); head != headBefore {
		t.Error("a refused batch must not commit")
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", "seed.md")); err != nil {
		t.Errorf("the flat page must be untouched: %v", err)
	}
	for _, rel := range []string{"fresh.md", "fresh", "seed"} {
		if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", rel)); err == nil {
			t.Errorf("batch/%s must not exist after refused batches", rel)
		}
	}
}

// AC-import-session-9: an expand is judged like a write of its id, and the
// denial names no operation.
func TestPolicyConceptBatch_ExpandIsScopedLikeAWrite(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	oneMap := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}}}}

	inScope := `{"operations":[{"op":"expand","id":"manutenzione/test-runbook"}]}`
	if err := authorizeTool(oneMap, k, "docs", "concept_batch", json.RawMessage(inScope)); err != nil {
		t.Errorf("expand inside the map denied: %v", err)
	}
	outside := `{"operations":[{"op":"expand","id":"other/page"}]}`
	err := authorizeTool(oneMap, k, "docs", "concept_batch", json.RawMessage(outside))
	if err == nil {
		t.Fatal("expand outside the map authorized")
	}
	for _, leak := range []string{"expand", "other/page"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the denial names %q: %v", leak, err)
		}
	}

	// A type-narrowed token: an existing page is judged on its stored type, a
	// page the same list creates on the type of the creating write.
	runbookOnly := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}, Types: []string{"Runbook"}}}}
	if err := authorizeTool(runbookOnly, k, "docs", "concept_batch", json.RawMessage(inScope)); err != nil {
		t.Errorf("expand of a Runbook page denied to a Runbook token: %v", err)
	}
	entityOnly := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}, Types: []string{"Entity"}}}}
	if err := authorizeTool(entityOnly, k, "docs", "concept_batch", json.RawMessage(inScope)); err == nil {
		t.Error("expand of a Runbook page authorized to an Entity token")
	}
	creating := `{"operations":[{"op":"write","id":"manutenzione/new","frontmatter":{"type":"Runbook"},"body":"x"},{"op":"expand","id":"manutenzione/new"}]}`
	if err := authorizeTool(runbookOnly, k, "docs", "concept_batch", json.RawMessage(creating)); err != nil {
		t.Errorf("create-and-expand of the token's type denied: %v", err)
	}
	wrongType := `{"operations":[{"op":"write","id":"manutenzione/new","frontmatter":{"type":"Entity"},"body":"x"},{"op":"expand","id":"manutenzione/new"}]}`
	if err := authorizeTool(runbookOnly, k, "docs", "concept_batch", json.RawMessage(wrongType)); err == nil {
		t.Error("create-and-expand of another type authorized")
	}
}

// AC-import-session-10: under a drafts-only rule a batch with an expand is
// refused whole, as drafts_only, while the same batch without it passes.
func TestPolicyConceptBatch_ExpandClosedUnderDraftsOnly(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, DraftsOnly: true}}}
	draft := `{"op":"write","id":"manutenzione/new","frontmatter":{"type":"Runbook","status":"draft"},"body":"x"}`

	if err := authorizeTool(policy, k, "docs", "concept_batch", json.RawMessage(`{"operations":[`+draft+`]}`)); err != nil {
		t.Fatalf("a draft write alone denied: %v", err)
	}
	for name, ops := range map[string]string{
		"create-and-expand": draft + `,{"op":"expand","id":"manutenzione/new"}`,
		"expand alone":      `{"op":"expand","id":"manutenzione/new"}`,
	} {
		err := authorizeTool(policy, k, "docs", "concept_batch", json.RawMessage(`{"operations":[`+ops+`]}`))
		if err == nil || !strings.Contains(err.Error(), denyDraftsOnly) {
			t.Errorf("%s: want drafts_only, got %v", name, err)
		}
	}
}

// A kb-level refusal names the operation as the caller numbered it, not by the
// kb operation list a folded create-and-expand shortens (#2814).
func TestConceptBatch_KBRefusalKeepsTheCallersLabel(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	note := map[string]any{"type": "Note", "title": "Flat"}
	if r := batchFixtureCall(t, s, 2, []map[string]any{{"op": "write", "id": "batch/flat", "frontmatter": note, "body": "# Flat\n\nbody\n"}}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	if r := batchFixtureCall(t, s, 3, []map[string]any{{"op": "expand", "id": "batch/flat"}}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	res := batchFixtureCall(t, s, 4, []map[string]any{
		{"op": "write", "id": "batch/fresh", "frontmatter": note, "body": "# Fresh\n\nbody\n"},
		{"op": "expand", "id": "batch/fresh"},
		{"op": "expand", "id": "batch/flat"},
	})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "operation 3 of 3 (batch/flat): already_expanded") {
		t.Errorf("got %+v", res.Content)
	}
}

func TestRelabelBatchError_UsesTheStagedImportLabel(t *testing.T) {
	t.Parallel()
	labels := []string{"chunk 1, operation 1 of 2 (a/x)", "chunk 2, operation 1 of 3 (a/y)"}
	got := relabelBatchError("concept_batch: operation 2 of 2 (a/y): already_expanded: a/y is already expanded", labels)
	want := "concept_batch: chunk 2, operation 1 of 3 (a/y): already_expanded: a/y is already expanded"
	if got != want {
		t.Errorf("got %q", got)
	}
	if msg := "operation 9 of 9 (z): x"; relabelBatchError(msg, labels) != msg {
		t.Error("an index out of range must stay as it is")
	}
}

// AC-child-under-flat-page-1: a move list with one target below a flat page
// moves nothing, also in a KB without git, where nothing restores the tree.
func TestConceptMoveBelowFlatPage_RefusedBeforeAnyMove(t *testing.T) {
	t.Parallel()
	k := kbtest.New(t)
	if err := os.RemoveAll(filepath.Join(k.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	for _, id := range []string{"a", "b", "page"} {
		driftWrite(t, k, "ops/"+id+".md", "---\ntype: Note\ntitle: P\n---\n# P\n")
	}
	for name, moves := range map[string][]map[string]any{
		"parent on disk": {{"source_id": "ops/a", "target_id": "ops/x"}, {"source_id": "ops/b", "target_id": "ops/page/kid"}},
		"parent arrives": {{"source_id": "ops/a", "target_id": "ops/new"}, {"source_id": "ops/b", "target_id": "ops/new/kid"}},
	} {
		res := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg, artifactCallMsg(t, 2, "concept_move", map[string]any{"moves": moves})})[1])
		if !res.IsError || !strings.Contains(res.Content[0].Text, "expanded_ambiguous") {
			t.Errorf("%s: %s", name, res.Content[0].Text)
		}
		for rel, want := range map[string]bool{"a.md": true, "b.md": true, "x.md": false, "new.md": false, "page": false, "new": false} {
			if _, err := os.Stat(filepath.Join(k.DataRoot(), "ops", rel)); (err == nil) != want {
				t.Errorf("%s: ops/%s exists = %v, want %v", name, rel, err == nil, want)
			}
		}
	}
}

// A move that takes the flat page away is not refused, in either order of the
// list: the page ends under the generated stub and the flat file is gone.
func TestConceptMoveBelowFlatPage_ParentMovedAway(t *testing.T) {
	t.Parallel()
	self := map[string]any{"source_id": "batch/page", "target_id": "batch/page/kid"}
	kid := map[string]any{"source_id": "batch/kid", "target_id": "batch/page/kid"}
	away := map[string]any{"source_id": "batch/page", "target_id": "batch/other"}
	for name, c := range map[string]struct {
		moves []map[string]any
		links []string // what the linker links afterwards
	}{
		"below itself": {[]map[string]any{self}, []string{"page/kid.md", "kid.md"}},
		"child first":  {[]map[string]any{kid, away}, []string{"other.md", "page/kid.md"}},
		"parent first": {[]map[string]any{away, kid}, []string{"other.md", "page/kid.md"}},
	} {
		k, _ := setupGitKB(t)
		s := New("test")
		RegisterKBTools(s, k, Deps{})
		page := func(id, body string) map[string]any {
			return map[string]any{"op": "write", "id": id, "frontmatter": map[string]any{"type": "Note", "title": id}, "body": body}
		}
		batchExpandEntries(t, batchFixtureCall(t, s, 2, []map[string]any{
			page("batch/page", "[l](linker.md)\n"), page("batch/kid", "[l](linker.md)\n"),
			page("batch/linker", "[p](page.md) and [k](kid.md)\n"),
		}))
		res := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg, artifactCallMsg(t, 3, "concept_move", map[string]any{"moves": c.moves})})[1])
		if res.IsError {
			t.Errorf("%s: %s", name, res.Content[0].Text)
			continue
		}
		for rel, want := range map[string]bool{"page.md": false, "page/index.md": true, "page/kid.md": true} {
			if _, err := os.Stat(filepath.Join(k.DataRoot(), "batch", rel)); (err == nil) != want {
				t.Errorf("%s: batch/%s exists = %v, want %v", name, rel, err == nil, want)
			}
		}
		if !k.GeneratedExpandedIndex("batch/page") {
			t.Errorf("%s: page/index.md is not the stub", name)
		}
		linker, _ := k.ReadRaw("batch/linker.md")
		for _, l := range c.links {
			if !strings.Contains(linker, "("+l+")") {
				t.Errorf("%s: linker does not link %s:\n%s", name, l, linker)
			}
		}
	}
}

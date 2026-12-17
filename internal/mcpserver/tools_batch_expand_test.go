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

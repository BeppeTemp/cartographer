package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// draftsPolicy is a token whose only write rule is drafts-only.
func draftsPolicy(perm ...auth.Permission) auth.Policy {
	if len(perm) == 0 {
		perm = []auth.Permission{{KB: "docs", Write: true, DraftsOnly: true}}
	}
	return auth.Policy{Permissions: perm}
}

// draftsKB holds a draft, an active page, a page with no status, a page with
// "Draft", one whose frontmatter does not parse, and one that exists but cannot
// be read (a directory in the place of its file).
func draftsKB(t *testing.T) *kb.KB {
	t.Helper()
	k := setupTestKB(t)
	k.AuthName = "docs"
	dir := filepath.Join(k.DataRoot(), "manutenzione")
	pages := map[string]string{
		"draft":     "---\ntype: Note\ntitle: D\nstatus: draft\n---\nbody\n",
		"active":    "---\ntype: Note\ntitle: A\nstatus: active\n---\nbody\n",
		"nostatus":  "---\ntype: Note\ntitle: N\n---\nbody\n",
		"upper":     "---\ntype: Note\ntitle: U\nstatus: Draft\n---\nbody\n",
		"unparsed":  "---\ntype: [Note\nstatus: draft\n: : :\n---\nbody\n",
		"nonstring": "---\ntype: Note\ntitle: S\nstatus: 5\n---\nbody\n",
	}
	for name, content := range pages {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "unreadable.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(k.Root, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"draft":    "---\ntype: Note\nstatus: draft\n---\nbody\n",
		"active":   "---\ntype: Note\nstatus: active\n---\nbody\n",
		"nostatus": "---\ntype: Note\n---\nbody\n",
		"var":      "---\ntype: Note\nstatus: \"{{s}}\"\n---\nbody\n",
	} {
		if err := os.WriteFile(filepath.Join(k.Root, "templates", name+".md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return k
}

func wantDrafts(t *testing.T, policy auth.Policy, k *kb.KB, tool, args string, allowed bool) {
	t.Helper()
	err := authorizeTool(policy, k, "docs", tool, json.RawMessage(args))
	if allowed {
		if err != nil {
			t.Errorf("%s %s denied: %v", tool, args, err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "forbidden: drafts_only") {
		t.Errorf("%s %s = %v, want drafts_only", tool, args, err)
	}
}

// AC-draft-only-token-5
func TestDraftsOnlyCreatesOnlyDraftPages(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	wantDrafts(t, p, k, "concept_write", `{"id":"manutenzione/new","frontmatter":{"type":"Note","status":"draft"},"body":"x"}`, true)
	for _, fm := range []string{
		`{"type":"Note","status":"active"}`,
		`{"type":"Note"}`,
		`{"type":"Note","status":5}`,
		`{"type":"Note","status":"Draft"}`,
		`{"type":"Note","status":"draft","Status":"active"}`,
		`{"type":"Note","status":"draft"," status ":"active"}`,
	} {
		wantDrafts(t, p, k, "concept_write", `{"id":"manutenzione/new","frontmatter":`+fm+`,"body":"x"}`, false)
	}
	wantDrafts(t, p, k, "concept_write", `{"id":"manutenzione/new","body":"x"}`, false)
	wantDrafts(t, p, k, "concept_new", `{"id":"manutenzione/new","template":"draft"}`, true)
	for _, tpl := range []string{"active", "nostatus", "var"} {
		wantDrafts(t, p, k, "concept_new", `{"id":"manutenzione/new","template":"`+tpl+`"}`, false)
	}
}

// AC-draft-only-token-6, AC-draft-only-token-17
func TestDraftsOnlyChangesOnlyStoredDrafts(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	write := func(id string) string {
		return `{"id":"manutenzione/` + id + `","frontmatter":{"type":"Note","status":"draft"},"body":"x"}`
	}
	patch := func(id string) string {
		return `{"id":"manutenzione/` + id + `","if_match":"x","old_string":"a","new_string":"b"}`
	}
	del := func(id string) string { return `{"id":"manutenzione/` + id + `"}` }
	wantDrafts(t, p, k, "concept_write", write("draft"), true)
	wantDrafts(t, p, k, "concept_patch", patch("draft"), true)
	wantDrafts(t, p, k, "concept_delete", del("draft"), true)
	for _, id := range []string{"active", "nostatus", "upper", "unparsed", "nonstring", "unreadable"} {
		wantDrafts(t, p, k, "concept_write", write(id), false)
		wantDrafts(t, p, k, "concept_patch", patch(id), false)
		wantDrafts(t, p, k, "concept_delete", del(id), false)
	}
}

// AC-draft-only-token-7
func TestDraftsOnlyNeverChangesAStatus(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	// A draft rewritten with another status, an active page rewritten as a draft.
	wantDrafts(t, p, k, "concept_write", `{"id":"manutenzione/draft","frontmatter":{"type":"Note","status":"active"},"body":"x"}`, false)
	wantDrafts(t, p, k, "concept_write", `{"id":"manutenzione/active","frontmatter":{"type":"Note","status":"draft"},"body":"x"}`, false)
	for _, fields := range []string{
		`"frontmatter":{"status":"active"}`,
		`"frontmatter":{"status":"draft"}`,
		`"frontmatter":{"Status":null}`,
		`"frontmatter":{" status ":"x"}`,
		`"frontmatter_append":{"status":"x"}`,
		`"frontmatter_remove":{"status":"x"}`,
		`"unset":["status"]`,
		`"unset":["Status"]`,
		`"unset":[" status "]`,
	} {
		wantDrafts(t, p, k, "concept_patch", `{"id":"manutenzione/draft","if_match":"x","old_string":"a","new_string":"b",`+fields+`}`, false)
	}
	wantDrafts(t, p, k, "concept_patch", `{"id":"manutenzione/draft","if_match":"x","frontmatter":{"title":"T"},"unset":["note"]}`, true)
}

// AC-draft-only-token-8
func TestDraftsOnlyBatchIsAllOrNothingAndNamesNoOperation(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	ok := `{"op":"write","id":"manutenzione/new","frontmatter":{"type":"Note","status":"draft"},"body":"x"},` +
		`{"op":"patch","id":"manutenzione/draft","if_match":"x","old_string":"a","new_string":"b"},` +
		`{"op":"delete","id":"manutenzione/draft"}`
	wantDrafts(t, p, k, "concept_batch", `{"operations":[`+ok+`]}`, true)
	for _, bad := range []string{
		`{"op":"write","id":"manutenzione/active","frontmatter":{"type":"Note","status":"draft"},"body":"x"}`,
		`{"op":"write","id":"manutenzione/new2","frontmatter":{"type":"Note"},"body":"x"}`,
		`{"op":"patch","id":"manutenzione/active","if_match":"x","old_string":"a","new_string":"b"}`,
		`{"op":"patch","id":"manutenzione/draft","if_match":"x","unset":["status"]}`,
		`{"op":"delete","id":"manutenzione/active"}`,
		`{"op":"expand","id":"manutenzione/draft"}`,
	} {
		args := `{"operations":[` + ok + `,` + bad + `]}`
		wantDrafts(t, p, k, "concept_batch", args, false)
		err := authorizeTool(p, k, "docs", "concept_batch", json.RawMessage(args))
		for _, leak := range []string{"manutenzione/", "operation", "expand", "op:"} {
			if err != nil && strings.Contains(err.Error(), leak) {
				t.Errorf("the denial names %q: %v", leak, err)
			}
		}
	}
}

// AC-draft-only-token-16
func TestDraftsOnlyKeepsOtherWriteToolsClosed(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	for tool, args := range map[string]string{
		"concept_expand":   `{"id":"manutenzione/draft"}`,
		"concept_collapse": `{"id":"manutenzione/draft"}`,
		"asset_write":      `{"concept_id":"manutenzione/draft","name":"a.txt","content":"x"}`,
		"asset_delete":     `{"concept_id":"manutenzione/draft","name":"a.txt"}`,
		"supersede":        `{"source_id":"manutenzione/draft","target_id":"manutenzione/active"}`,
		"concept_transfer": `{"moves":[{"source_id":"manutenzione/draft","target_kb":"other","target_id":"x/y"}]}`,
	} {
		if err := authorizeTool(p, k, "docs", tool, json.RawMessage(args)); err == nil {
			t.Errorf("%s on a draft authorized for a drafts-only token", tool)
		}
	}
}

// A page outside the perimeter of a selector-scoped rule stays "not found".
func TestDraftsOnlyOutsidePerimeterIsNotFound(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"elsewhere"}})
	err := authorizeTool(p, k, "docs", "concept_write", json.RawMessage(`{"id":"manutenzione/active","frontmatter":{"type":"Note","status":"active"},"body":"x"}`))
	if err == nil || err.Error() != genericNotFound {
		t.Errorf("err = %v, want %q", err, genericNotFound)
	}
}

// Rules of one token are unioned: an unrestricted rule on another map keeps the
// full write there, and does not widen the drafts-only one.
func TestDraftsOnlyUnionWithAnUnrestrictedRule(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy(
		auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"manutenzione"}},
		auth.Permission{KB: "docs", Write: true, Maps: []string{"other"}},
	)
	wantDrafts(t, p, k, "concept_write", `{"id":"manutenzione/active","frontmatter":{"type":"Note","status":"active"},"body":"x"}`, false)
	if err := authorizeTool(p, k, "docs", "concept_write", json.RawMessage(`{"id":"other/page","frontmatter":{"type":"Note","status":"active"},"body":"x"}`)); err != nil {
		t.Errorf("unrestricted map denied: %v", err)
	}
	whole := draftsPolicy(
		auth.Permission{KB: "docs", Write: true, DraftsOnly: true},
		auth.Permission{KB: "docs", Write: true},
	)
	wantDrafts(t, whole, k, "concept_write", `{"id":"manutenzione/active","frontmatter":{"type":"Note","status":"active"},"body":"x"}`, true)
}

// AC-draft-only-token-9: the check is repeated under the git lock, reading the
// status as it is then (after the sync).
func TestDraftsOnlyIsCheckedAgainUnderTheLock(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	args := json.RawMessage(`{"id":"manutenzione/draft","if_match":"x","old_string":"a","new_string":"b"}`)
	if err := authorizeTool(p, k, "docs", "concept_patch", args); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "tok", Policy: p})
	if err := reauthorizeUnderLock(ctx, k, "concept_patch", args); err != nil {
		t.Fatalf("under the lock before the change: %v", err)
	}
	path := filepath.Join(k.DataRoot(), "manutenzione", "draft.md")
	if err := os.WriteFile(path, []byte("---\ntype: Note\ntitle: D\nstatus: active\n---\nbody changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := reauthorizeUnderLock(ctx, k, "concept_patch", args)
	if err == nil || !strings.Contains(err.Error(), "drafts_only") {
		t.Fatalf("under the lock after the change = %v, want drafts_only", err)
	}
}

// AC-draft-only-token-10
func TestDraftsOnlyDeleteDropsTheCuratedIndexEntry(t *testing.T) {
	t.Parallel()
	k, s := deleteIndexKB(t)
	page := filepath.Join(k.DataRoot(), "docs", "gone2.md")
	if err := os.WriteFile(page, []byte("---\ntype: Note\ntitle: gone2\nstatus: draft\n---\n# gone2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := draftsPolicy()
	if err := authorizeTool(p, k, "docs", "concept_delete", json.RawMessage(`{"id":"docs/gone2"}`)); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if text := deleteAs(t, s, p, "docs/gone2"); !strings.Contains(text, "removed the entry for docs/gone2") {
		t.Fatalf("result = %s", text)
	}
	if strings.Contains(readIdx(t, k, "docs"), "gone2") {
		t.Fatalf("index:\n%s", readIdx(t, k, "docs"))
	}
}

package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func importCtx(id string, admin bool) context.Context {
	return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: id, Policy: auth.Policy{Admin: admin}})
}

// importCall runs the tool's handler and decodes a JSON result.
func importCall(t *testing.T, k *kb.KB, ctx context.Context, args string) (map[string]interface{}, string) {
	t.Helper()
	res, err := toolImportSession(k, nil).Handler(ctx, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		return nil, res.Content[0].Text
	}
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("result %q: %v", res.Content[0].Text, err)
	}
	return out, ""
}

func importOpsJSON(n int, prefix string) string {
	var ops []string
	for i := 0; i < n; i++ {
		ops = append(ops, fmt.Sprintf(`{"op":"write","id":"imp/%s-%d","frontmatter":{"type":"Note","title":"T"},"body":"x"}`, prefix, i))
	}
	return "[" + strings.Join(ops, ",") + "]"
}

func beginImport(t *testing.T, k *kb.KB, ctx context.Context) string {
	t.Helper()
	out, msg := importCall(t, k, ctx, `{"action":"begin"}`)
	if msg != "" {
		t.Fatal(msg)
	}
	return out["session"].(string)
}

// AC-import-session-17 (the tools/list part: TestServer_ToolsProfile and
// TestFixedCallCostBudget): the tool is registered and in the agent profile.
func TestImportSessionIsRegisteredAndVisible(t *testing.T) {
	t.Parallel()
	s := New("test")
	RegisterKBTools(s, setupTestKB(t), Deps{})
	tool, ok := s.Tools()["import_session"]
	if !ok || !tool.OwnsCommit || len(tool.Description) > 600 {
		t.Fatalf("tool = %+v", tool)
	}
	if advancedToolNames["import_session"] {
		t.Fatal("import_session must stay in the agent profile")
	}
}

// AC-import-session-19, 24 and the chunk limits.
func TestImportSessionAddStagesChunksAndRefusesAWholeBadChunk(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	ctx := importCtx("token-a", false)
	id := beginImport(t, k, ctx)
	for c := 0; c < 3; c++ {
		out, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, importOpsJSON(40, fmt.Sprintf("c%d", c))))
		if msg != "" {
			t.Fatalf("chunk %d: %s", c, msg)
		}
		if int(out["staged_ops"].(float64)) != 40*(c+1) {
			t.Fatalf("chunk %d: %v", c, out)
		}
	}
	before, _ := importCall(t, k, ctx, fmt.Sprintf(`{"action":"status","session":%q}`, id))
	bad := `[{"op":"write","id":"imp/ok","frontmatter":{"type":"Note"},"body":"x"},{"op":"write","id":"imp/bad","body":"no frontmatter"}]`
	if _, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, bad)); !strings.Contains(msg, "operation 2 of 2 (imp/bad)") {
		t.Fatalf("refusal = %q", msg)
	}
	after, _ := importCall(t, k, ctx, fmt.Sprintf(`{"action":"status","session":%q}`, id))
	for _, f := range []string{"staged_ops", "staged_bytes", "chunks", "staged_ids"} {
		if before[f] != after[f] {
			t.Errorf("%s moved: %v -> %v", f, before[f], after[f])
		}
	}
	// Over the per-call cap: concept_batch's text, without its pointer to this tool.
	if _, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, importOpsJSON(conceptBatchMaxOps+1, "big"))); !strings.Contains(msg, "exceeding the max of") || strings.Contains(msg, "import_session") {
		t.Fatalf("over-cap refusal = %q", msg)
	}
	// concept_batch's own over-cap refusal names this tool.
	res, _ := toolConceptBatch(k, nil).Handler(ctx, json.RawMessage(`{"operations":`+importOpsJSON(conceptBatchMaxOps+1, "big")+`}`))
	if !res.IsError || !strings.HasSuffix(res.Content[0].Text, importSessionHint) {
		t.Fatalf("concept_batch over cap = %v", res.Content)
	}
}

// AC-import-session-24: a changed add of a staged id replaces it, a duplicate
// inside one call is refused.
func TestImportSessionRestagesAStaleIDAndRefusesADuplicate(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	ctx := importCtx("token-a", false)
	id := beginImport(t, k, ctx)
	one := `[{"op":"write","id":"imp/page","frontmatter":{"type":"Note","title":"T"},"body":"x"}]`
	add := func() (map[string]interface{}, string) {
		return importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, one))
	}
	if _, msg := add(); msg != "" {
		t.Fatal(msg)
	}
	// The same operations again: a no-op that says so.
	again, msg := add()
	if msg != "" || again["accepted"].(float64) != 0 || again["staged_ops"].(float64) != 1 || !strings.Contains(again["note"].(string), "already staged, unchanged") {
		t.Fatalf("identical re-add = %v, %q", again, msg)
	}
	// Other operations on the same id, page unchanged: they replace the staged ones.
	other := `[{"op":"write","id":"imp/page","frontmatter":{"type":"Note","title":"T"},"body":"y"}]`
	rep, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, other))
	if msg != "" || rep["staged_ops"].(float64) != 1 || !strings.Contains(rep["note"].(string), "imp/page") {
		t.Fatalf("replace = %v, %q", rep, msg)
	}
	if r, _ := rep["restaged"].([]interface{}); len(r) != 1 || r[0] != "imp/page" {
		t.Fatalf("restaged = %v", rep["restaged"])
	}
	// A duplicate id inside one add call stays refused.
	dup := `[{"op":"write","id":"imp/page","frontmatter":{"type":"Note","title":"T"},"body":"p"},{"op":"write","id":"imp/page","frontmatter":{"type":"Note","title":"T"},"body":"q"}]`
	if _, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, dup)); !strings.Contains(msg, "duplicate") {
		t.Fatalf("duplicate in one call = %q", msg)
	}
	// Someone creates the page: the staged operation is stale.
	if res, err := toolConceptBatch(k, nil).Handler(ctx, json.RawMessage(`{"operations":[{"op":"write","id":"imp/page","frontmatter":{"type":"Note","title":"Live"},"body":"live"}]}`)); err != nil || res.IsError {
		t.Fatalf("live write: %v %v", res, err)
	}
	st, _ := importCall(t, k, ctx, fmt.Sprintf(`{"action":"status","session":%q}`, id))
	if st["stale_count"].(float64) != 1 {
		t.Fatalf("status = %v", st)
	}
	live := readHash(t, k, "imp/page")
	replaced := fmt.Sprintf(`[{"op":"write","id":"imp/page","if_match":%q,"frontmatter":{"type":"Note","title":"T2"},"body":"a replacement body"}]`, live)
	out, msg := importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, replaced))
	if msg != "" {
		t.Fatal(msg)
	}
	if r, _ := out["restaged"].([]interface{}); len(r) != 1 || r[0] != "imp/page" || out["staged_ops"].(float64) != 1 {
		t.Fatalf("add = %v", out)
	}
}

// An expand of a page an earlier chunk creates joins its entry; a second one
// is a duplicate.
func TestImportSessionExpandJoinsTheCreatingChunk(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	ctx := importCtx("token-a", false)
	id := beginImport(t, k, ctx)
	call := func(ops string) (map[string]interface{}, string) {
		return importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, ops))
	}
	if _, msg := call(`[{"op":"write","id":"imp/parent","frontmatter":{"type":"Note","title":"P"},"body":"x"}]`); msg != "" {
		t.Fatal(msg)
	}
	out, msg := call(`[{"op":"expand","id":"imp/parent"}]`)
	if msg != "" || out["staged_ops"].(float64) != 2 {
		t.Fatalf("expand = %v, %q", out, msg)
	}
	if _, msg := call(`[{"op":"expand","id":"imp/parent"}]`); !strings.Contains(msg, "duplicate id in import session") {
		t.Fatalf("second expand = %q", msg)
	}
	if _, msg := call(`[{"op":"expand","id":"imp/unknown"}]`); !strings.Contains(msg, "not found") {
		t.Fatalf("expand of an unknown page = %q", msg)
	}
}

// AC-import-session-20: the stage actions leave the tree clean, add no commit
// and are not judged by the write veto.
func TestImportSessionStageActionsWriteNoTreeAndSkipTheVeto(t *testing.T) {
	t.Parallel()
	k, head := setupGitKB(t)
	ctx := importCtx("token-a", false)
	id := beginImport(t, k, ctx)
	importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, importOpsJSON(3, "z")))
	importCall(t, k, ctx, fmt.Sprintf(`{"action":"status","session":%q}`, id))
	if st, err := gitx.Status(k.Root); err != nil || strings.TrimSpace(st) != "" {
		t.Fatalf("git status = %q, %v", st, err)
	}
	importCall(t, k, ctx, fmt.Sprintf(`{"action":"abort","session":%q}`, id))
	if now, _ := gitx.HeadSHA(k.Root); now != head {
		t.Fatalf("HEAD moved: %s -> %s", head, now)
	}
	tool := toolImportSession(k, nil)
	for _, a := range []string{"begin", "add", "status", "abort"} {
		if callWrites(&tool, json.RawMessage(`{"action":"`+a+`"}`)) {
			t.Errorf("%s is judged by the write veto", a)
		}
	}
	if !callWrites(&tool, json.RawMessage(`{"action":"commit"}`)) {
		t.Error("a commit must be judged by the write veto")
	}
}

// AC-import-session-23: an admin aborts without an id, a non-admin cannot.
func TestImportSessionAdminAbortWithoutAnID(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	owner := importCtx("token-a", false)
	id := beginImport(t, k, owner)
	if _, msg := importCall(t, k, owner, `{"action":"abort"}`); msg == "" {
		t.Fatal("a non-admin aborted without an id")
	}
	if _, msg := importCall(t, k, importCtx("token-b", false), fmt.Sprintf(`{"action":"status","session":%q}`, id)); msg != "unknown import session" {
		t.Fatalf("a foreign principal got %q", msg)
	}
	out, msg := importCall(t, k, importCtx("root", true), `{"action":"abort"}`)
	if msg != "" || out["aborted"] != true {
		t.Fatalf("admin abort = %v, %q", out, msg)
	}
	if _, msg := importCall(t, k, owner, fmt.Sprintf(`{"action":"status","session":%q}`, id)); msg != "unknown import session" {
		t.Fatalf("session still there: %q", msg)
	}
}

// AC-import-session-18: a chunk with one operation outside the write scope is
// denied whole, naming none, before the handler stages anything.
func TestImportSessionAddDeniesAChunkWithAnOutOfScopeOperation(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	scoped := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}}}}
	good := `{"op":"write","id":"manutenzione/in","frontmatter":{"type":"Note"},"body":"x"}`
	out := `{"op":"write","id":"elsewhere/out","frontmatter":{"type":"Note"},"body":"x"}`
	if err := authorizeTool(scoped, k, "docs", "import_session", json.RawMessage(`{"action":"add","session":"s","operations":[`+good+`]}`)); err != nil {
		t.Fatalf("in scope denied: %v", err)
	}
	err := authorizeTool(scoped, k, "docs", "import_session", json.RawMessage(`{"action":"add","session":"s","operations":[`+good+`,`+out+`]}`))
	if err == nil {
		t.Fatal("an outside operation passed")
	}
	for _, leak := range []string{"elsewhere", "operation 2", "manutenzione/in"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the denial names %q: %v", leak, err)
		}
	}
	readOnly := auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}
	for _, a := range []string{"begin", "status", "abort"} {
		if err := authorizeTool(readOnly, k, "docs", "import_session", json.RawMessage(`{"action":"`+a+`","session":"s"}`)); err == nil {
			t.Errorf("a read-only token ran %s", a)
		}
		if err := authorizeTool(scoped, k, "docs", "import_session", json.RawMessage(`{"action":"`+a+`","session":"s"}`)); err != nil {
			t.Errorf("a write grant was denied %s: %v", a, err)
		}
	}
	stranger := auth.Policy{Permissions: []auth.Permission{{KB: "other", Write: true}}}
	if err := authorizeTool(stranger, k, "docs", "import_session", json.RawMessage(`{"action":"begin"}`)); err == nil {
		t.Error("a token with no grant on the KB began a session")
	}
}

// AC-import-session-22: under a drafts-only token add keeps concept_batch's rule.
func TestImportSessionAddUnderADraftsOnlyToken(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	add := func(op string) string { return `{"action":"add","session":"s","operations":[` + op + `]}` }
	wantDrafts(t, p, k, "import_session", `{"action":"begin"}`, true)
	wantDrafts(t, p, k, "import_session", add(`{"op":"write","id":"manutenzione/new","frontmatter":{"type":"Note","status":"draft"},"body":"x"}`), true)
	for _, bad := range []string{
		`{"op":"write","id":"manutenzione/active","frontmatter":{"type":"Note","status":"draft"},"body":"x"}`,
		`{"op":"write","id":"manutenzione/new2","frontmatter":{"type":"Note"},"body":"x"}`,
		`{"op":"patch","id":"manutenzione/draft","if_match":"x","unset":["status"]}`,
		`{"op":"delete","id":"manutenzione/active"}`,
		`{"op":"expand","id":"manutenzione/draft"}`,
	} {
		wantDrafts(t, p, k, "import_session", add(bad), false)
		if err := authorizeTool(p, k, "docs", "import_session", json.RawMessage(add(bad))); err != nil && strings.Contains(err.Error(), "manutenzione/") {
			t.Errorf("the denial names the operation: %v", err)
		}
	}
}

// An identical re-add is a no-op whatever the escaping of its text, and a
// mixed add stages only what is new.
func TestImportSessionIdenticalReAddForms(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	ctx := importCtx("token-a", false)
	id := beginImport(t, k, ctx)
	call := func(ops string) (map[string]interface{}, string) {
		return importCall(t, k, ctx, fmt.Sprintf(`{"action":"add","session":%q,"operations":%s}`, id, ops))
	}
	esc := `{"op":"write","id":"imp/esc","frontmatter":{"type":"Note","title":"E"},"body":"a < b & c > d \u2028"}`
	pair := `{"op":"write","id":"imp/par","frontmatter":{"type":"Note","title":"P"},"body":"x"},{"op":"expand","id":"imp/par"}`
	if _, msg := call(`[` + esc + `,` + pair + `]`); msg != "" {
		t.Fatal(msg)
	}
	out, msg := call(`[` + esc + `]`)
	if msg != "" || out["accepted"].(float64) != 0 || out["staged_ops"].(float64) != 3 {
		t.Fatalf("escaped re-add = %v, %q", out, msg)
	}
	out, msg = call(`[` + pair + `]`)
	if msg != "" || out["accepted"].(float64) != 0 || out["staged_ops"].(float64) != 3 {
		t.Fatalf("joined pair re-add = %v, %q", out, msg)
	}
	fresh := `{"op":"write","id":"imp/new","frontmatter":{"type":"Note","title":"N"},"body":"n"}`
	out, msg = call(`[` + esc + `,` + fresh + `]`)
	got, _ := out["already_staged"].([]interface{})
	if msg != "" || out["accepted"].(float64) != 1 || out["staged_ops"].(float64) != 4 || len(got) != 1 || got[0] != "imp/esc" {
		t.Fatalf("mixed add = %v, %q", out, msg)
	}
}

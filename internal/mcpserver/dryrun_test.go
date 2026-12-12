package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/hooks/hooktest"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// --- WP1: gitWrap previews a call ---

const previewPage = "---\ntype: Note\ntitle: Pv\n---\n# Pv\n\n[[anchor]]\n"

// previewTool is a gitWrapped, gated tool whose every call is a preview.
func previewTool(k *kb.KB) Tool {
	return gitWrap(k, Tool{
		Name:     "concept_write",
		Previews: func(json.RawMessage) bool { return true },
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			if err := k.WriteFileAtomic("data/pv.md", []byte(previewPage)); err != nil {
				return ToolResult{}, err
			}
			return textResult(`{"ok":true}`), nil
		},
	})
}

func dryGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// AC-dry-run-1: a preview leaves HEAD, the tree and the remote as they were.
func TestPreview_LeavesHeadTreeAndRemoteUntouched(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	seedAnchor(t, k)
	dryGit(t, k.Root, "push", "origin", "HEAD:"+gitx.DefaultBranch)
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	remote := dryGit(t, bare, "rev-parse", gitx.DefaultBranch)

	res, err := previewTool(k).Handler(authLocalContext(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("preview: %v %+v", err, res)
	}
	if res.CommitSHA != "" {
		t.Errorf("a preview carries a commit sha: %q", res.CommitSHA)
	}
	if got := dryGit(t, k.Root, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved: %s -> %s", head, got)
	}
	if st := dryGit(t, k.Root, "status", "--porcelain"); st != "" {
		t.Errorf("tree not restored:\n%s", st)
	}
	if got := dryGit(t, bare, "rev-parse", gitx.DefaultBranch); got != remote {
		t.Errorf("remote moved: %s -> %s", remote, got)
	}
}

// AC-dry-run-2: a dirty tree or a non-repository is refused with a dry_run error.
func TestPreview_RefusesADirtyTreeAndANonRepository(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	dirty := filepath.Join(k.DataRoot(), "dirty.md")
	if err := os.WriteFile(dirty, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	res, _ := previewTool(k).Handler(authLocalContext(), json.RawMessage(`{}`))
	if !res.IsError || !strings.HasPrefix(res.Content[0].Text, "dry_run:") || !strings.Contains(res.Content[0].Text, "uncommitted changes") {
		t.Fatalf("dirty tree: %+v", res)
	}
	if b, err := os.ReadFile(dirty); err != nil || string(b) != "mine\n" {
		t.Errorf("the dirty file was touched: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "pv.md")); err == nil {
		t.Error("the handler ran")
	}
	if got := dryGit(t, k.Root, "rev-parse", "HEAD"); got != head {
		t.Error("HEAD moved: the external changes were committed")
	}

	plain, _ := setupGitKB(t)
	if err := os.RemoveAll(filepath.Join(plain.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	res, _ = previewTool(plain).Handler(authLocalContext(), json.RawMessage(`{}`))
	if !res.IsError || !strings.HasPrefix(res.Content[0].Text, "dry_run:") || !strings.Contains(res.Content[0].Text, "not a git repository") {
		t.Fatalf("non-repository: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(plain.DataRoot(), "pv.md")); err == nil {
		t.Error("the handler ran on a non-repository")
	}
}

// A panic in the handler of a preview (recovered upstream) leaves the tree at HEAD.
func TestPreview_PanicRestoresTheTree(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	tool := gitWrap(k, Tool{
		Name:     "concept_write",
		Previews: func(json.RawMessage) bool { return true },
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			if err := k.WriteFileAtomic("data/pv.md", []byte(previewPage)); err != nil {
				return ToolResult{}, err
			}
			panic("boom")
		},
	})
	func() {
		defer func() { _ = recover() }()
		_, _ = tool.Handler(authLocalContext(), json.RawMessage(`{}`))
	}()
	if st := dryGit(t, k.Root, "status", "--porcelain"); st != "" {
		t.Errorf("a panicking preview left files:\n%s", st)
	}
	if got := dryGit(t, k.Root, "rev-parse", "HEAD"); got != head {
		t.Error("HEAD moved")
	}
}

// A restore that fails answers an error and marks the audit completion.
func TestPreview_FailedRestoreIsMarkedForTheAudit(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	tool := gitWrap(k, Tool{
		Name:     "concept_write",
		Previews: func(json.RawMessage) bool { return true },
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			if err := k.WriteFileAtomic("data/pv.md", []byte(previewPage)); err != nil {
				return ToolResult{}, err
			}
			// A foreign HEAD.lock makes the restore's git refuse (#2265).
			if err := os.WriteFile(filepath.Join(k.Root, ".git", "HEAD.lock"), nil, 0o644); err != nil {
				return ToolResult{}, err
			}
			return textResult(`{"ok":true}`), nil
		},
	})
	res, _ := tool.Handler(authLocalContext(), json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(resultText(res), "dry_run: could not restore") {
		t.Fatalf("got %q", resultText(res))
	}
	if res.AuditResources["dry_run_restore_failed"] != "true" {
		t.Errorf("AuditResources = %v", res.AuditResources)
	}
	_ = os.Remove(filepath.Join(k.Root, ".git", "HEAD.lock"))
}

// A dry run whose target path is git-ignored is refused: the restore keeps ignored files.
func TestConceptBatchDryRun_RefusesAnIgnoredPath(t *testing.T) {
	t.Parallel()
	k, s := dryRunFixture(t)
	if err := os.WriteFile(filepath.Join(k.Root, ".gitignore"), []byte("data/ops/ignored.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: ignore a page", "", ""); err != nil {
		t.Fatal(err)
	}
	r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"dry_run": true}, writeOp("ops/ignored", "# I\n\n[[anchor]]\n", true)))
	if !r.IsError || !strings.HasPrefix(resultText(r), "dry_run:") || !strings.Contains(resultText(r), "ignored") {
		t.Fatalf("got %q", resultText(r))
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "ops", "ignored.md")); err == nil {
		t.Error("the ignored page was written by the preview")
	}
}

// AC-dry-run-3: a preview does not pull a remote that is ahead.
func TestPreview_DoesNotSyncIn(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	seedAnchor(t, k)
	dryGit(t, k.Root, "push", "origin", "HEAD:"+gitx.DefaultBranch)
	pushRemoteFile(t, bare, gitx.DefaultBranch, "data/remote.md", "---\ntype: Note\ntitle: R\n---\n# R\n\n[[anchor]]\n", "remote page")
	head := dryGit(t, k.Root, "rev-parse", "HEAD")

	if res, err := previewTool(k).Handler(authLocalContext(), json.RawMessage(`{}`)); err != nil || res.IsError {
		t.Fatalf("preview: %v %+v", err, res)
	}
	if got := dryGit(t, k.Root, "rev-parse", "HEAD"); got != head {
		t.Error("HEAD moved: the preview pulled")
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "remote.md")); err == nil {
		t.Error("the remote page was pulled by a preview")
	}
}

// --- WP2: concept_batch dry_run ---

// dryRunFixture is a git KB with a curated map "ops" holding three indexed pages.
func dryRunFixture(t *testing.T) (*kb.KB, *Server) {
	t.Helper()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	if r := callTool(t, s, "map_create", `{"name":"ops","title":"Ops"}`); r.IsError {
		t.Fatalf("map_create: %s", resultText(r))
	}
	page := func(id, title, body string) string {
		b, _ := json.Marshal(map[string]any{"op": "write", "id": id, "frontmatter": map[string]any{"type": "Note", "title": title}, "body": body, "index_entry": true})
		return string(b)
	}
	args := `{"operations":[` + page("ops/b", "B", "# B\n\n[[anchor]]\n") + `,` + page("ops/a", "A", "# A\n\nSee [[ops/b]] and [[anchor]].\n") + `,` + page("ops/c", "C", "# C\n\n[[anchor]]\n") + `]}`
	if r := callTool(t, s, "concept_batch", args); r.IsError {
		t.Fatalf("seed batch: %s", resultText(r))
	}
	return k, s
}

func batchArgs(t *testing.T, extra map[string]any, ops ...map[string]any) string {
	t.Helper()
	m := map[string]any{"operations": ops}
	for k, v := range extra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeOp(id, body string, index bool) map[string]any {
	return map[string]any{"op": "write", "id": id, "frontmatter": map[string]any{"type": "Note", "title": "T"}, "body": body, "index_entry": index}
}

// shaRe hides the commit a stale_write names: two fixtures have two histories.
var shaRe = regexp.MustCompile(`last changed by [0-9a-f]+`)

// stripPreview drops what only a dry run adds, for the comparison with a real call.
func stripPreview(t *testing.T, r ToolResult) any {
	t.Helper()
	if r.IsError {
		return shaRe.ReplaceAllString(resultText(r), "last changed by <sha>")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Content[0].Text), &m); err != nil {
		t.Fatalf("result %q: %v", r.Content[0].Text, err)
	}
	if m["dry_run"] != true || m["plan_hash"] == "" {
		t.Fatalf("a dry run answers dry_run and plan_hash: %v", m)
	}
	delete(m, "dry_run")
	delete(m, "plan_hash")
	return m
}

func realResult(t *testing.T, r ToolResult) any {
	t.Helper()
	if r.IsError {
		return shaRe.ReplaceAllString(resultText(r), "last changed by <sha>")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Content[0].Text), &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["dry_run"]; ok {
		t.Fatalf("a real call answers no dry_run: %v", m)
	}
	if _, ok := m["plan_hash"]; ok {
		t.Fatalf("a real call answers no plan_hash: %v", m)
	}
	return m
}

func dryHash(t *testing.T, k *kb.KB, id string) string {
	t.Helper()
	return readHash(t, k, id)
}

// AC-dry-run-4 AC-dry-run-5: the dry run gives the real call's result and leaves HEAD.
func TestConceptBatchDryRun_SameOutcomeAsTheRealCall(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		wantErr bool
		ops     func(k *kb.KB) []map[string]any
	}{
		{"clean write with index entry", false, func(*kb.KB) []map[string]any {
			return []map[string]any{writeOp("ops/new", "# New\n\n[[anchor]]\n", true)}
		}},
		{"gate refuses a broken link", true, func(*kb.KB) []map[string]any {
			return []map[string]any{writeOp("ops/broken", "# Broken\n\n[[no/such-page]]\n", false)}
		}},
		{"stale if_match", true, func(*kb.KB) []map[string]any {
			return []map[string]any{{"op": "patch", "id": "ops/c", "if_match": "deadbeef", "old_string": "# C", "new_string": "# C2"}}
		}},
		{"delete blocked by inbound links", true, func(*kb.KB) []map[string]any {
			return []map[string]any{{"op": "delete", "id": "ops/b"}}
		}},
		{"delete drops an index line", false, func(*kb.KB) []map[string]any {
			return []map[string]any{{"op": "delete", "id": "ops/c"}}
		}},
		{"patch with the right if_match", false, func(k *kb.KB) []map[string]any {
			return []map[string]any{{"op": "patch", "id": "ops/c", "if_match": dryHash(t, k, "ops/c"), "old_string": "# C", "new_string": "# C patched"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			realK, realS := dryRunFixture(t)
			dryK, dryS := dryRunFixture(t)
			before := dryGit(t, dryK.Root, "rev-parse", "HEAD")
			logBefore, _ := dryK.ReadRaw("log.md")
			idxBefore, _ := os.ReadFile(filepath.Join(dryK.DataRoot(), "ops", "index.md"))

			realRes := callTool(t, realS, "concept_batch", batchArgs(t, nil, tc.ops(realK)...))
			dryRes := callTool(t, dryS, "concept_batch", batchArgs(t, map[string]any{"dry_run": true}, tc.ops(dryK)...))
			if realRes.IsError != tc.wantErr {
				t.Fatalf("real call IsError = %v, want %v: %s", realRes.IsError, tc.wantErr, resultText(realRes))
			}
			if dryRes.IsError != realRes.IsError {
				t.Fatalf("dry run IsError = %v, real = %v: %s", dryRes.IsError, realRes.IsError, resultText(dryRes))
			}
			var got any
			if dryRes.IsError {
				got = shaRe.ReplaceAllString(resultText(dryRes), "last changed by <sha>")
			} else {
				got = stripPreview(t, dryRes)
			}
			if want := realResult(t, realRes); !reflect.DeepEqual(got, want) {
				t.Fatalf("dry run != real call\ndry:  %v\nreal: %v", got, want)
			}
			if dryRes.IsError && strings.Contains(resultText(dryRes), "plan_hash") {
				t.Errorf("a refused dry run returns no plan_hash: %s", resultText(dryRes))
			}

			if after := dryGit(t, dryK.Root, "rev-parse", "HEAD"); after != before {
				t.Error("the dry run committed")
			}
			if st := dryGit(t, dryK.Root, "status", "--porcelain"); st != "" {
				t.Errorf("tree not at HEAD:\n%s", st)
			}
			if logAfter, _ := dryK.ReadRaw("log.md"); logAfter != logBefore {
				t.Error("log.md changed")
			}
			if idxAfter, _ := os.ReadFile(filepath.Join(dryK.DataRoot(), "ops", "index.md")); string(idxAfter) != string(idxBefore) {
				t.Error("the curated index changed")
			}
			if tc.wantErr {
				return
			}
			// The real call that follows gives the dry run's result.
			next := callTool(t, dryS, "concept_batch", batchArgs(t, nil, tc.ops(dryK)...))
			if next.IsError || !reflect.DeepEqual(realResult(t, next), realResult(t, realRes)) {
				t.Fatalf("real call after the dry run: %s", resultText(next))
			}
		})
	}
}

// A malformed dry_run is the existing invalid-params error.
func TestConceptBatchDryRun_NotABooleanIsInvalidParams(t *testing.T) {
	t.Parallel()
	_, s := dryRunFixture(t)
	r := callTool(t, s, "concept_batch", `{"dry_run":"yes","operations":[{"op":"delete","id":"ops/c"}]}`)
	if !r.IsError || !strings.Contains(resultText(r), "invalid params") {
		t.Fatalf("got %s", resultText(r))
	}
}

// AC-dry-run-6: the veto judges a dry run like the real call and tells the hook.
func TestConceptBatchDryRun_WriteVeto(t *testing.T) {
	t.Parallel()
	batch := func(dry bool) string {
		extra := map[string]any{}
		if dry {
			extra["dry_run"] = true
		}
		return batchArgs(t, extra, writeOp("ops/veto", "# V\n\n[[anchor]]\n", false))
	}
	ctx := auth.ContextWithPrincipal(context.Background(), botPrincipal)

	deny := vetoServer(t, answer(`{"version":1,"decision":"deny","reason":"frozen"}`), nil)
	head := deny.head(t)
	for _, dry := range []bool{false, true} {
		res := deny.s.callTool(ctx, "concept_batch", json.RawMessage(batch(dry)))
		if !res.IsError || !strings.Contains(resultText(res), "denied_by_hook") {
			t.Fatalf("dry=%v: %q", dry, resultText(res))
		}
	}
	if deny.head(t) != head {
		t.Error("a vetoed batch committed")
	}
	if _, err := os.Stat(filepath.Join(deny.k.DataRoot(), "ops", "veto.md")); err == nil {
		t.Error("a vetoed batch ran the handler")
	}
	if n := deny.hits.Load(); n != 2 {
		t.Fatalf("hook hits = %d, want 2", n)
	}
	deny.mu.Lock()
	for i, p := range deny.payloads {
		_, has := p["dry_run"]
		if has != (i == 1) {
			t.Errorf("payload %d dry_run present = %v: %v", i, has, p)
		}
		if i == 1 && p["dry_run"] != true {
			t.Errorf("dry_run = %v", p["dry_run"])
		}
		if tgt, _ := p["target"].(map[string]any); tgt != nil {
			if _, ok := tgt["dry_run"]; ok {
				t.Errorf("dry_run leaked into the target: %v", tgt)
			}
		}
	}
	dryPayload, _ := json.Marshal(deny.payloads[1])
	deny.mu.Unlock()
	if err := hooktest.Validate(filepath.Join("..", "..", "docs", "schemas", "hooks"), "write_veto", "request", dryPayload); err != nil {
		t.Fatal(err)
	}

	// An allow hook: the dry run is consulted, the real call's payload has no dry_run key.
	allow := vetoServer(t, answer(`{"version":1,"decision":"allow"}`), nil)
	if res := allow.s.callTool(ctx, "concept_batch", json.RawMessage(batch(true))); res.IsError {
		t.Fatalf("allow dry run: %s", resultText(res))
	}
	if res := allow.s.callTool(ctx, "concept_batch", json.RawMessage(batch(false))); res.IsError {
		t.Fatalf("allow real: %s", resultText(res))
	}
	allow.mu.Lock()
	defer allow.mu.Unlock()
	if len(allow.payloads) != 2 || allow.payloads[0]["dry_run"] != true {
		t.Fatalf("payloads = %v", allow.payloads)
	}
	if _, has := allow.payloads[1]["dry_run"]; has {
		t.Errorf("a real call's payload carries dry_run: %v", allow.payloads[1])
	}
	// The pin: concept_batch is judged by the hooks even as a preview.
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	tool := s.tools["concept_batch"]
	if tool.WritesNothing != nil || tool.Previews == nil || !callWrites(tool, json.RawMessage(batch(true))) {
		t.Fatal("concept_batch must preview through Tool.Previews and stay visible to the write veto")
	}
}

// AC-dry-run-7: the audit pair of a dry run is read_only, says dry_run, has no commit sha.
func TestConceptBatchDryRun_AuditPair(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s, _, path := auditServer(t, audit.Options{})
	RegisterKBTools(s, k, Deps{})
	if r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"dry_run": true}, writeOp("ops/au", "# Au\n\n[[anchor]]\n", false))); r.IsError {
		t.Fatalf("dry run: %s", resultText(r))
	}
	es := auditEntries(t, path)
	if len(es) != 2 {
		t.Fatalf("audit entries = %+v", es)
	}
	for _, e := range es {
		if !e.ReadOnly || e.Resources["dry_run"] != "true" || e.CommitSHA != "" {
			t.Errorf("entry = %+v", e)
		}
	}
	// A real call is not marked, and an explicit dry_run false does not add the key.
	if r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"dry_run": false}, writeOp("ops/au", "# Au\n\n[[anchor]]\n", false))); r.IsError {
		t.Fatalf("real: %s", resultText(r))
	}
	es = auditEntries(t, path)
	for _, e := range es[2:] {
		if _, has := e.Resources["dry_run"]; has || e.ReadOnly {
			t.Errorf("a real call is audited as a dry run: %+v", e)
		}
	}
	if es[3].CommitSHA == "" {
		t.Error("the real call carries no commit sha")
	}
}

// A read-only token's dry run is refused as the real call.
func TestConceptBatchDryRun_ReadOnlyTokenDenied(t *testing.T) {
	t.Parallel()
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "r-tok", Scopes: []auth.KBScope{{KB: "kbx", Write: false}}},
	})
	handler := newScopedTestHandler(t, ts)
	body := artifactCallMsg(t, 1, "concept_batch", map[string]any{"dry_run": true, "operations": []map[string]any{writeOp("batch/denied", "x", false)}})
	assertMCPForbidden(t, doMCP(handler, "kbx", "r-tok", body))
}

// AC-dry-run-8: without dry_run and plan_hash a call commits and answers as before.
func TestConceptBatch_WithoutDryRunIsUnchanged(t *testing.T) {
	t.Parallel()
	k, s := dryRunFixture(t)
	head := dryGit(t, k.Root, "rev-parse", "HEAD")
	r := callTool(t, s, "concept_batch", batchArgs(t, nil, writeOp("ops/plain", "# P\n\n[[anchor]]\n", true)))
	if r.IsError || r.CommitSHA == "" {
		t.Fatalf("real call: %+v", r)
	}
	if dryGit(t, k.Root, "rev-parse", "HEAD") == head {
		t.Error("no commit")
	}
	realResult(t, r)
}

// --- WP3: plan_hash ---

func dryPlanHash(t *testing.T, s *Server, ops ...map[string]any) string {
	t.Helper()
	r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"dry_run": true}, ops...))
	if r.IsError {
		t.Fatalf("dry run: %s", resultText(r))
	}
	var m struct {
		PlanHash string `json:"plan_hash"`
	}
	if err := json.Unmarshal([]byte(r.Content[0].Text), &m); err != nil || m.PlanHash == "" {
		t.Fatalf("no plan_hash in %s", r.Content[0].Text)
	}
	return m.PlanHash
}

func planOps(k *kb.KB, t *testing.T) []map[string]any {
	return []map[string]any{
		{"op": "patch", "id": "ops/c", "if_match": dryHash(t, k, "ops/c"), "old_string": "# C", "new_string": "# C2"},
		writeOp("ops/fresh", "# F\n\n[[anchor]]\n", true),
	}
}

// AC-dry-run-9 (stale, created, deleted), AC-dry-run-10 (order, untouched page),
// AC-dry-run-11 (no plan_hash).
func TestConceptBatchPlanHash(t *testing.T) {
	t.Parallel()
	staleText := "stale_plan:"

	t.Run("unchanged state succeeds", func(t *testing.T) {
		t.Parallel()
		k, s := dryRunFixture(t)
		ops := planOps(k, t)
		h := dryPlanHash(t, s, ops...)
		r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"plan_hash": h}, ops...))
		if r.IsError {
			t.Fatalf("real call with the plan_hash: %s", resultText(r))
		}
	})

	stale := func(t *testing.T, name string, change func(t *testing.T, k *kb.KB, s *Server)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, s := dryRunFixture(t)
			ops := planOps(k, t)
			h := dryPlanHash(t, s, ops...)
			change(t, k, s)
			head := dryGit(t, k.Root, "rev-parse", "HEAD")
			// The batch is re-sent with fresh if_match values so only the plan_hash can refuse it.
			if name == "a touched page was deleted" {
				ops = []map[string]any{writeOp("ops/fresh", "# F\n\n[[anchor]]\n", true), {"op": "patch", "id": "ops/c", "if_match": "x", "old_string": "# C", "new_string": "# C2"}}
			} else {
				ops = planOps(k, t)
			}
			r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"plan_hash": h}, ops...))
			if !r.IsError || !strings.HasPrefix(resultText(r), staleText) {
				t.Fatalf("got %q", resultText(r))
			}
			if dryGit(t, k.Root, "rev-parse", "HEAD") != head {
				t.Error("a stale plan wrote")
			}
		})
	}
	stale(t, "a touched page changed", func(t *testing.T, k *kb.KB, s *Server) {
		r := callTool(t, s, "concept_patch", `{"id":"ops/c","if_match":"`+dryHash(t, k, "ops/c")+`","old_string":"# C\n","new_string":"# C\n\nmore text\n"}`)
		if r.IsError {
			t.Fatal(resultText(r))
		}
	})
	stale(t, "a touched page was created meanwhile", func(t *testing.T, k *kb.KB, s *Server) {
		r := callTool(t, s, "concept_write", `{"id":"ops/fresh","frontmatter":{"type":"Note","title":"F"},"body":"# F\n\n[[anchor]]\n","index_entry":true}`)
		if r.IsError {
			t.Fatal(resultText(r))
		}
	})
	stale(t, "a touched page was deleted", func(t *testing.T, k *kb.KB, s *Server) {
		r := callTool(t, s, "concept_delete", `{"id":"ops/c"}`)
		if r.IsError {
			t.Fatal(resultText(r))
		}
	})

	t.Run("an untouched page changing does not matter, order does not matter", func(t *testing.T) {
		t.Parallel()
		k, s := dryRunFixture(t)
		ops := planOps(k, t)
		h := dryPlanHash(t, s, ops...)
		reordered := []map[string]any{ops[1], ops[0]}
		if h2 := dryPlanHash(t, s, reordered...); h2 != h {
			t.Errorf("plan_hash depends on the order: %s vs %s", h, h2)
		}
		r := callTool(t, s, "concept_patch", `{"id":"ops/a","if_match":"`+dryHash(t, k, "ops/a")+`","old_string":"# A\n","new_string":"# A\n\nmore text\n"}`)
		if r.IsError {
			t.Fatal(resultText(r))
		}
		if h3 := dryPlanHash(t, s, ops...); h3 != h {
			t.Errorf("an untouched page changed the plan_hash")
		}
		if r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"plan_hash": h}, reordered...)); r.IsError {
			t.Fatalf("an untouched page made the batch stale: %s", resultText(r))
		}
	})

	t.Run("no plan_hash is accepted whatever changed", func(t *testing.T) {
		t.Parallel()
		k, s := dryRunFixture(t)
		ops := planOps(k, t)
		dryPlanHash(t, s, ops...)
		callTool(t, s, "concept_write", `{"id":"ops/fresh","frontmatter":{"type":"Note","title":"F"},"body":"# F\n\n[[anchor]]\n","index_entry":true}`)
		ops = []map[string]any{{"op": "patch", "id": "ops/c", "if_match": dryHash(t, k, "ops/c"), "old_string": "# C", "new_string": "# C3"}}
		if r := callTool(t, s, "concept_batch", batchArgs(t, nil, ops...)); r.IsError {
			t.Fatalf("a call without plan_hash was refused: %s", resultText(r))
		}
	})

	t.Run("an invalid id is skipped by the pre-pass, a mismatch of the valid ones is reported first", func(t *testing.T) {
		t.Parallel()
		_, s := dryRunFixture(t)
		bad := map[string]any{"op": "write", "id": "Not Valid", "frontmatter": map[string]any{"type": "Note"}}
		// The valid ids are all fine and the hash is the one of no id at all: the per-operation error shows.
		h := dryPlanHashOfNothing(t)
		r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"plan_hash": h}, bad))
		if !r.IsError || !strings.Contains(resultText(r), "invalid ConceptID") {
			t.Fatalf("invalid id with a matching hash: %q", resultText(r))
		}
		// With a valid id whose state differs from the hash, stale_plan comes first.
		r = callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"plan_hash": "wrong"}, bad, writeOp("ops/fresh", "# F\n", true)))
		if !r.IsError || !strings.HasPrefix(resultText(r), staleText) {
			t.Fatalf("mismatch of the valid ids: %q", resultText(r))
		}
	})
}

// dryPlanHashOfNothing is the plan_hash of a batch with no valid id.
func dryPlanHashOfNothing(t *testing.T) string {
	t.Helper()
	k, _ := setupGitKB(t)
	h, err := batchPlanHash(k, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A dry run's restore leaves the files the server wrote byte for byte as they
// were, where core.autocrlf=true (the Git for Windows default) would write CRLF.
func TestConceptBatchDryRun_RestoreKeepsLFUnderAutocrlf(t *testing.T) {
	t.Parallel()
	k, s := dryRunFixture(t)
	dryGit(t, k.Root, "config", "core.autocrlf", "true")
	logBefore, _ := k.ReadRaw("log.md")
	idxPath := filepath.Join(k.DataRoot(), "ops", "index.md")
	idxBefore, _ := os.ReadFile(idxPath)
	r := callTool(t, s, "concept_batch", batchArgs(t, map[string]any{"dry_run": true}, writeOp("ops/new", "# New\n\n[[anchor]]\n", true)))
	if r.IsError {
		t.Fatalf("dry run: %s", resultText(r))
	}
	if logAfter, _ := k.ReadRaw("log.md"); logAfter != logBefore {
		t.Errorf("log.md changed: %q", logAfter)
	}
	if idxAfter, _ := os.ReadFile(idxPath); string(idxAfter) != string(idxBefore) {
		t.Errorf("the curated index changed: %q", idxAfter)
	}
}

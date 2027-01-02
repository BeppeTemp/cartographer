package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

func writeWrappedTool(t *testing.T, k *kb.KB, name string, beforeCommit func()) ToolResult {
	t.Helper()
	tool := gitWrap(k, Tool{Name: name, Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		if beforeCommit != nil {
			beforeCommit()
		}
		if err := k.WriteFileAtomic("data/wrapped.md", []byte("wrapped\n")); err != nil {
			return ToolResult{}, err
		}
		return textResult(`{"ok":true}`), nil
	}})
	res, err := tool.Handler(authLocalContext(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("wrapped handler: %v", err)
	}
	return res
}

func syncWarning(t *testing.T, res ToolResult) map[string]any {
	t.Helper()
	if len(res.Content) != 2 {
		t.Fatalf("content blocks = %+v, want response plus warning", res.Content)
	}
	var warning map[string]any
	if err := json.Unmarshal([]byte(res.Content[1].Text), &warning); err != nil {
		t.Fatalf("warning JSON %q: %v", res.Content[1].Text, err)
	}
	return warning
}

func syncStatus(t *testing.T, k *kb.KB) map[string]any {
	t.Helper()
	res, err := toolSyncStatus(k).Handler(authLocalContext(), nil)
	if err != nil {
		t.Fatalf("sync_status: %v", err)
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &status); err != nil {
		t.Fatalf("sync_status JSON %q: %v", res.Content[0].Text, err)
	}
	return status
}

func TestGitWrap_SyncPushFailureAppendsFailedWarning(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	res := writeWrappedTool(t, k, "test_write", func() {
		if err := os.RemoveAll(bare); err != nil {
			t.Fatal(err)
		}
	})
	warning := syncWarning(t, res)
	if warning["sync_state"] != "failed" || warning["last_error"] == "" {
		t.Fatalf("warning = %+v", warning)
	}
	if status := k.GitStatusSnapshot(); status.State != "failed" || status.Attempts != 5 {
		t.Fatalf("status = %+v", status)
	}
	status := syncStatus(t, k)
	if status["state"] != "failed" || status["attempts"] != float64(5) || status["last_error"] == "" {
		t.Fatalf("sync_status = %+v", status)
	}
}

// D903: a push the remote refuses because the branch is protected reaches the
// agent as that, with the way out, not as a generic push error; the write itself
// is committed and kept.
func TestGitWrap_ProtectedBranchPushIsReportedAsSuch(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	installForgeHook(t, bare)
	if err := os.WriteFile(filepath.Join(bare, "hooks", "protected-branch"), []byte("*\nremote: error: GH006: Protected branch update failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := writeWrappedTool(t, k, "test_write", nil)
	if res.IsError {
		t.Fatalf("the write failed: %+v", res)
	}
	warning := syncWarning(t, res)
	last, _ := warning["last_error"].(string)
	if warning["sync_state"] != "failed" || !strings.Contains(last, "protected") || !strings.Contains(last, "unprotect the branch") {
		t.Fatalf("warning = %+v, want the protected-branch explanation", warning)
	}
	if warning["committed"] != true || warning["commit_sha"] == "" {
		t.Errorf("the warning does not say the change is committed: %+v", warning)
	}
	if status := k.GitStatusSnapshot(); status.State != "failed" || status.Attempts != 1 {
		t.Errorf("status = %+v, want failed after a single attempt", status)
	}
}

func TestGitWrap_DebouncedWriteAppendsPendingWarningAndPreservesFailure(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	k.SetGitStatus("failed", fmt.Errorf("push rejected"))
	res := writeWrappedTool(t, k, "test_write", nil)
	warning := syncWarning(t, res)
	if warning["sync_state"] != "failed" || warning["last_error"] != "push rejected" {
		t.Fatalf("warning = %+v", warning)
	}
	if status := k.GitStatusSnapshot(); status.State != "failed" {
		t.Fatalf("later write cleared failure: %+v", status)
	}
	k.SetGitStatus("clean", nil)
	res = writeWrappedTool(t, k, "test_write_again", nil)
	if warning = syncWarning(t, res); warning["sync_state"] != "pending" {
		t.Fatalf("warning after successful push = %+v", warning)
	}
}

// A KB without a remote never reports a pending push: the debounce applies
// only to a push that can happen, so the state stays no_remote after a write.
func TestGitWrap_DebouncedWriteWithoutRemoteStaysNoRemote(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	k.SyncOutDebounce = time.Hour
	res := writeWrappedTool(t, k, "test_write", nil)
	if len(res.Content) != 1 {
		t.Fatalf("content blocks = %+v, want no sync warning", res.Content)
	}
	if status := k.GitStatusSnapshot(); status.State != "no_remote" {
		t.Fatalf("state = %q, want no_remote", status.State)
	}
}

func TestGitWrap_CommitFailureIsRecordedAndDoesNotSchedulePush(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	// An invalid commit.cleanup fails git commit portably; a hook would not, the
	// server's commits ignore core.hooksPath.
	if out, err := exec.Command("git", "-C", k.Root, "config", "commit.cleanup", "cartographer-invalid").CombinedOutput(); err != nil {
		t.Fatalf("git config: %v: %s", err, out)
	}
	res := writeWrappedTool(t, k, "test_write", nil)
	// #2190: the call fails and its write is rolled back, so there is nothing
	// to push and no failed state to report.
	if !res.IsError || !strings.Contains(res.Content[0].Text, "commit failed") {
		t.Fatalf("result = %+v, want a commit-failure error", res)
	}
	branch, _ := gitx.Branch(k.Root)
	if count := remoteCommitCount(t, bare, branch); count != "1" {
		t.Fatalf("remote count = %s, want seed only", count)
	}
}

func TestSyncStatus_MissingRemoteTrackingRefUsesJSONNull(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKBWithRemote(t)
	status := syncStatus(t, k)
	if status["unpushed_commits"] != nil {
		t.Fatalf("sync_status unpushed_commits = %#v, want null", status["unpushed_commits"])
	}
	for _, f := range []string{"behind_commits", "last_push_at", "last_sync_in_at"} {
		if v, ok := status[f]; !ok || v != nil {
			t.Fatalf("sync_status %s = %#v (present=%v), want explicit null", f, v, ok)
		}
	}
}

// seedAnchor commits a page for the pages a test writes to link to: the write
// gate (D907) refuses a new page that links to nothing.
func seedAnchor(t *testing.T, k *kb.KB) {
	t.Helper()
	anchor := "---\ntype: Note\ntitle: Anchor\n---\n# Anchor\n\nThe page the fixture's other pages link to.\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "anchor.md"), []byte(anchor), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: seed the anchor page", "", ""); err != nil {
		t.Fatalf("seed commit: %v", err)
	}
}

// setupGitKB initialises a temp KB and verifies the initial git commit was made.
// If git is not available or not configured, the calling test is skipped.
func setupGitKB(t *testing.T) (*kb.KB, string) {
	t.Helper()
	k := kbtest.New(t)
	dir := k.Root
	if _, err := gitx.HeadSHA(dir); err != nil {
		t.Skipf("git not available or initial commit failed: %v", err)
	}
	seedAnchor(t, k)
	sha, err := gitx.HeadSHA(dir)
	if err != nil {
		t.Fatal(err)
	}
	return k, sha
}

// TestGitWrap_ConceptWrite_CreatesCommit verifies that a successful concept_write
// via the git-wrapped tool creates a new git commit.
func TestGitWrap_ConceptWrite_CreatesCommit(t *testing.T) {
	t.Parallel()
	k, sha1 := setupGitKB(t)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"test/autocommit","frontmatter":{"type":"Note","title":"AutoCommit"},"body":"# Test\n\n[[anchor]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("concept_write: isError=true: %v", tr.Content)
	}

	sha2, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	if sha1 == sha2 {
		t.Fatal("expected a new commit after concept_write but HEAD SHA is unchanged")
	}
}

func TestGitWrap_ConceptNew_CreatesOneCommit(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	if err := os.MkdirAll(filepath.Join(k.Root, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.Root, "templates", "note.md"), []byte("---\ntype: Note\ntitle: {{title}}\n---\n# Details\n\n[[anchor]]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Seed commit: a template left uncommitted would be
	// committed as "external changes" first (D357), a second commit.
	if _, err := k.CommitOpAs("test: add template", "", ""); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		out, err := exec.Command("git", "-C", k.Root, "rev-list", "--count", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if _, err := fmt.Sscan(string(out), &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	tr := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg, artifactCallMsg(t, 2, "concept_new", map[string]any{"template": "note", "id": "notes/from-template", "vars": map[string]string{"title": "From template"}})})[1])
	if tr.IsError {
		t.Fatalf("concept_new: %+v", tr.Content)
	}
	if got := count(); got != before+1 {
		t.Fatalf("commit count = %d, want %d", got, before+1)
	}
}

func TestGitWrap_AssetWriteAndDeleteCreateOneCommitEach(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Asset owner")
	if _, err := k.WriteConcept("assets/owner", fm, "# Owner\n", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.ExpandConcept("assets/owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: set up asset owner", "", ""); err != nil {
		t.Fatal(err)
	}
	commitCount := func() int {
		out, err := exec.Command("git", "-C", k.Root, "rev-list", "--count", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := commitCount()
	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})
	write := s.Tools()["asset_write"]
	result, err := write.Handler(authLocalContext(), json.RawMessage(`{"concept_id":"assets/owner","path":"evidence/check.txt","content":"check"}`))
	if err != nil || result.IsError {
		t.Fatalf("asset_write: result=%+v err=%v", result, err)
	}
	if got := commitCount(); got != before+1 {
		t.Fatalf("asset_write commits = %d, want %d", got, before+1)
	}
	_, entry, err := k.ReadAsset("assets/owner", "evidence/check.txt")
	if err != nil {
		t.Fatal(err)
	}
	deleteTool := s.Tools()["asset_delete"]
	result, err = deleteTool.Handler(authLocalContext(), json.RawMessage(`{"concept_id":"assets/owner","path":"evidence/check.txt","if_match":"`+entry.SHA256+`"}`))
	if err != nil || result.IsError {
		t.Fatalf("asset_delete: result=%+v err=%v", result, err)
	}
	if got := commitCount(); got != before+2 {
		t.Fatalf("asset_delete commits = %d, want %d", got, before+2)
	}
}

// TestGitWrap_ConceptWrite_FailedOp_NoCommit verifies that a failed concept_write
// (missing required 'type' field) does NOT produce a git commit.
func TestGitWrap_ConceptWrite_FailedOp_NoCommit(t *testing.T) {
	t.Parallel()
	k, sha1 := setupGitKB(t)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		// frontmatter without 'type' → concept_write returns isError=true
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"test/fail","frontmatter":{},"body":"# Fail\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}

	tr := decodeToolResult(t, resps[1])
	if !tr.IsError {
		t.Fatal("concept_write without type: expected isError=true but got success")
	}

	sha2, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	if sha1 != sha2 {
		t.Fatal("expected no commit after failed concept_write but HEAD SHA changed")
	}
}

// A map_create refused because "services" is reserved (D269) commits
// nothing, and a legacy data/services/ left by the pre-D269 bug is neither
// repaired nor removed.
func TestGitWrap_MapCreate_ReservedServices_NoCommit(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	legacy := filepath.Join(k.DataRoot(), "services")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "_map.md"), []byte("not: [closed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seed, err := k.CommitOpAs("seed legacy data/services", "", "")
	if err != nil {
		t.Fatalf("seed commit: %v", err)
	}

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})
	res := callTool(t, s, "map_create", `{"name":"services","title":"Services","kind":"journal"}`)
	if !res.IsError {
		t.Fatalf("map_create services succeeded: %+v", res.Content)
	}
	head, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatal(err)
	}
	if head != seed {
		t.Fatalf("rejected map_create committed: HEAD %s, want %s", head, seed)
	}
	if out, err := exec.Command("git", "-C", k.Root, "status", "--porcelain").Output(); err != nil || len(strings.TrimSpace(string(out))) != 0 {
		t.Fatalf("rejected map_create left changes: %q err=%v", out, err)
	}
	if got, err := os.ReadFile(filepath.Join(legacy, "_map.md")); err != nil || string(got) != "not: [closed\n" {
		t.Fatalf("legacy data/services/_map.md touched: %q err=%v", got, err)
	}
}

// A concept_move whose source removal fails after the target was written is
// an application error, so gitWrap does not commit the half-applied move.
func TestGitWrap_ConceptMove_SourceRemovalFailure_NoCommit(t *testing.T) {
	k, _ := setupGitKB(t)
	writeService(t, k, "services/sample", "svc\n")
	seed, err := k.CommitOpAs("seed service", "", "")
	if err != nil {
		t.Fatalf("seed commit: %v", err)
	}
	failingFS(t, fmt.Errorf("injected remove failure"), nil)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})
	res := callTool(t, s, "concept_move", `{"source_id":"services/sample","target_id":"ops/sample"}`)
	if !res.IsError {
		t.Fatalf("concept_move with failing removal succeeded: %+v", res.Content)
	}
	head, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatal(err)
	}
	if head != seed {
		t.Fatalf("failed concept_move committed: HEAD %s, want %s", head, seed)
	}
}

// D762: map_delete force lists the removed loose files in the commit subject.
func TestGitWrap_MapDelete_Force_CommitSubjectListsFiles(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"loose-map","title":"Loose","kind":"map"}}}`,
	})
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("map_create: %v", tr.Content)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "loose-map", "schema.png"), []byte("p"), 0o644); err != nil {
		t.Fatal(err)
	}
	resps = runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"map_delete","arguments":{"map":"loose-map","force":true}}}`,
	})
	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("map_delete force: %v", tr.Content)
	}
	out, err := exec.Command("git", "-C", k.Root, "log", "-1", "--format=%s").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); !strings.Contains(got, "map_delete: loose-map (removed: schema.png)") {
		t.Errorf("commit subject = %q", got)
	}
}

// TestGitWrap_MapDelete_EmptyMap_CreatesCommit verifies that map_delete on an
// empty map (only the map_create scaffold, no concepts) removes the
// directory and creates a git commit (D88 WP2).
func TestGitWrap_MapDelete_EmptyMap_CreatesCommit(t *testing.T) {
	t.Parallel()
	k, sha1 := setupGitKB(t)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"empty-map","title":"Empty Map","kind":"map"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"map_delete","arguments":{"map":"empty-map"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}

	if tr := decodeToolResult(t, resps[1]); tr.IsError {
		t.Fatalf("map_create: isError=true: %v", tr.Content)
	}

	trDelete := decodeToolResult(t, resps[2])
	if trDelete.IsError {
		t.Fatalf("map_delete: isError=true: %v", trDelete.Content)
	}

	if _, err := os.Stat(filepath.Join(k.DataRoot(), "empty-map")); !os.IsNotExist(err) {
		t.Errorf("map_delete: directory still present on disk, err=%v", err)
	}

	sha2, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	if sha1 == sha2 {
		t.Fatal("expected a new commit after map_delete but HEAD SHA is unchanged")
	}
}

// TestGitWrap_IndexPatch_CreatesOneCommit verifies a batch index_patch
// (D122 WP2) produces exactly one git commit, same as concept_patch's batch
// 'edits' form.
func TestGitWrap_IndexPatch_CreatesOneCommit(t *testing.T) {
	t.Parallel()
	k, sha1 := setupGitKB(t)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	getResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_get", map[string]any{"with_hash": true}),
	})[1])
	if getResp.IsError {
		t.Fatalf("index_get with_hash: isError=true: %v", getResp.Content)
	}
	var getResult struct {
		Content     string `json:"content"`
		ContentHash string `json:"content_hash"`
	}
	if err := json.Unmarshal([]byte(getResp.Content[0].Text), &getResult); err != nil {
		t.Fatalf("decode index_get result: %v", err)
	}

	patchResp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match": getResult.ContentHash,
			"edits": []map[string]any{
				{"old_string": "KB initialized.", "new_string": "KB initialized (patched)."},
			},
		}),
	})[1])
	if patchResp.IsError {
		t.Fatalf("index_patch: isError=true: %v", patchResp.Content)
	}

	sha2, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	if sha1 == sha2 {
		t.Fatal("expected a new commit after index_patch but HEAD SHA is unchanged")
	}
}

// TestGitWrap_IndexPatch_FailedOp_NoCommit verifies a stale_write index_patch
// does not produce a git commit.
func TestGitWrap_IndexPatch_FailedOp_NoCommit(t *testing.T) {
	t.Parallel()
	k, sha1 := setupGitKB(t)

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	resp := decodeToolResult(t, runMCPSequence(t, s, []string{initMsg,
		artifactCallMsg(t, 2, "index_patch", map[string]any{
			"if_match":   "wrong-hash",
			"old_string": "x",
			"new_string": "y",
		}),
	})[1])
	if !resp.IsError {
		t.Fatal("index_patch with wrong if_match: expected isError=true but got success")
	}

	sha2, err := gitx.HeadSHA(k.Root)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	if sha1 != sha2 {
		t.Fatal("expected no commit after failed index_patch but HEAD SHA changed")
	}
}

// setupGitKBWithRemote initialises a temp KB with a bare remote attached as
// "origin" (D76/WP4: needed to exercise the async push worker end-to-end
// through gitWrap, not just kb.SchedulePush/FlushPush directly).
func setupGitKBWithRemote(t *testing.T) (k *kb.KB, bare string) {
	t.Helper()
	k = kbtest.New(t)
	// A background read refresh must end before TempDir is removed: this
	// cleanup is registered after it, so it runs first.
	t.Cleanup(func() { waitReadRefresh(k) })
	if _, err := gitx.HeadSHA(k.Root); err != nil {
		t.Skipf("git not available or initial commit failed: %v", err)
	}
	bare = filepath.Join(filepath.Dir(k.Root), "remote.git")
	cmd := exec.Command("git", "init", "--bare", bare)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	if err := gitx.AddRemote(k.Root, "origin", bare); err != nil {
		t.Fatalf("AddRemote: %v", err)
	}
	return k, bare
}

// remoteCommitCount returns `git rev-list --count <branch>` in dir.
func remoteCommitCount(t *testing.T, dir, branch string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "rev-list", "--count", branch)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-list --count: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// pushRemoteFile simulates a second server by committing a KB file through a
// fresh clone of the shared bare remote.
func pushRemoteFile(t *testing.T, bare, branch, relPath, content, message string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run(filepath.Dir(clone), "clone", bare, clone)
	run(clone, "checkout", branch)
	path := filepath.Join(clone, relPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	run(clone, "add", relPath)
	run(clone, "-c", "user.email=test@test", "-c", "user.name=test", "commit", "-m", message)
	run(clone, "push", "origin", branch)
}

// AC-rewritten-remote-2
// AC-rewritten-remote-3
// AC-rewritten-remote-10
func TestRewrittenRemote_SearchAndAnswersOfAStoppedKB(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.SetDefaultIdentity("Ada Example", "ada@example.test")
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	branch, _ := gitx.Branch(k.Root)
	sqlIdx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlIdx.Close()
	s := New("test")
	RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})
	defer waitReadRefresh(k)
	sync := func() {
		t.Helper()
		syncInForTest(t, k)
	}
	rewrite := func() {
		t.Helper()
		clone := filepath.Join(t.TempDir(), "person")
		for _, args := range [][]string{{"clone", "-q", "-b", branch, bare, clone}, {"-C", clone, "reset", "-q", "--hard", "HEAD~1"}, {"-C", clone, "push", "-q", "--force", "origin", "HEAD:" + branch}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	page := "---\ntype: Note\ntitle: Person\n---\ncanaryword\n"

	// Nothing waits: a read's background sync and the retry are enough.
	pushRemoteFile(t, bare, branch, "data/notes/person.md", page, "person")
	sync()
	if res := callTool(t, s, "search", `{"query":"canaryword"}`); !strings.Contains(resultText(res), "notes/person") {
		t.Fatalf("search before the rewrite: %s", resultText(res))
	}
	waitReadRefresh(k) // its refresh must not be the one that misses the rewrite
	rewrite()
	left := bareTip(t, bare, branch)
	callTool(t, s, "concept_read", `{"id":"notes/person"}`)
	waitReadRefresh(k)
	k.RetryPush(time.Now())
	if got := bareTip(t, bare, branch); got != left {
		t.Errorf("the remote moved: %s, want %s", got, left)
	}
	if res := callTool(t, s, "search", `{"query":"canaryword"}`); strings.Contains(resultText(res), "notes/person") {
		t.Errorf("search still finds the removed page: %s", resultText(res))
	}

	// A commit waits.
	pushRemoteFile(t, bare, branch, "data/notes/person.md", page, "person")
	sync()
	if err := k.WriteFileAtomic("notes/waiting.md", []byte("---\ntype: Note\ntitle: Waiting\n---\nw\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("write waiting", "", ""); err != nil {
		t.Fatal(err)
	}
	rewrite()
	k.SyncInWindow = time.Hour
	if err := k.SyncOut(); !errors.Is(err, kb.ErrHistoryRewritten) {
		t.Fatalf("SyncOut = %v", err)
	}
	write := json.RawMessage(`{"name":"later","title":"Later"}`)
	for who, ctx := range map[string]context.Context{"operator": withOperator(authLocalContext()), "other": authLocalContext()} {
		refused := s.callTool(ctx, "map_create", write)
		status := s.callTool(ctx, "sync_status", json.RawMessage(`{}`))
		for tool, res := range map[string]ToolResult{"map_create": refused, "sync_status": status} {
			text := resultText(res)
			if !strings.Contains(text, "rewritten") || strings.Contains(text, "rebase --onto") != (who == "operator") {
				t.Errorf("%s, %s: %s", who, tool, text)
			}
		}
		if !refused.IsError || !strings.Contains(resultText(status), "degraded") {
			t.Errorf("%s: write refused=%v, status %s", who, refused.IsError, resultText(status))
		}
	}
	if res := callTool(t, s, "concept_read", `{"id":"notes/waiting"}`); res.IsError {
		t.Errorf("concept_read: %s", resultText(res))
	}

	multi := NewMultiKBServer("test")
	multi.MountKB("kb-a", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	store := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: tokAdmin, Policy: auth.Policy{Admin: true}}})
	multi.refreshPushHealth(context.Background())
	_, body := healthAs(t, store.Middleware(multi.Handler()), tokAdmin)
	entry := body["kbs"].([]any)[0].(map[string]any)
	push, _ := entry["push"].(map[string]any)
	remedy, _ := push["remedy"].(string)
	if push["push_state"] != "degraded" || !strings.Contains(remedy, "rewritten") || strings.Contains(remedy, "git ") || strings.Contains(remedy, k.Root) {
		t.Errorf("push = %v", push)
	}
}

func bareTip(t *testing.T, bare, branch string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", bare, "rev-parse", branch).Output()
	if err != nil {
		t.Fatalf("git rev-parse: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// waitReadRefresh blocks until k's background read-side SyncIn, if one is
// running, has finished.
func waitReadRefresh(k *kb.KB) {
	if k != nil {
		readRefreshFor(k).wg.Wait()
	}
}

func syncInForTest(t *testing.T, k *kb.KB) {
	t.Helper()
	if err := k.WithGitLock(func() error {
		_, err := k.SyncIn()
		return err
	}); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
}

func TestReadSyncWrap_RefreshesRemoteConceptAndSearch(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	k.SyncInWindow = time.Hour
	branch, _ := gitx.Branch(k.Root)

	sqlIdx, err := sqlindex.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlIdx.Close()
	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{SQLIndex: sqlIdx})

	pushRemoteFile(t, bare, branch, "data/remote/fresh.md", "---\ntype: Note\ntitle: Fresh\n---\nremote-sync-fresh\n", "remote fresh")
	// The read that finds the window expired is served from the local clone
	// and starts the refresh (#361): the remote change is one call late.
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"remote/fresh"}}}`,
	})
	if got := decodeToolResult(t, resps[1]); !got.IsError {
		t.Fatalf("the first read waited for the fetch instead of serving the local clone: %+v", got)
	}
	waitReadRefresh(k)
	resps = runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"remote/fresh"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"remote-sync-fresh"}}}`,
	})
	if got := decodeToolResult(t, resps[0]); got.IsError || !strings.Contains(got.Content[0].Text, "remote-sync-fresh") {
		t.Fatalf("concept_read after the background refresh = %+v", got)
	}
	if got := decodeToolResult(t, resps[1]); got.IsError || !strings.Contains(got.Content[0].Text, "remote/fresh") {
		t.Fatalf("search after the background refresh = %+v", got)
	}

	// A second remote commit remains invisible during the freshness window: the
	// immediate read must not fetch again.
	pushRemoteFile(t, bare, branch, "data/remote/second.md", "---\ntype: Note\ntitle: Second\n---\nremote-sync-second\n", "remote second")
	resps = runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"remote/second"}}}`,
	})
	if got := decodeToolResult(t, resps[0]); !got.IsError {
		t.Fatalf("concept_read within SyncInWindow fetched remote change: %+v", got)
	}
	waitReadRefresh(k)
	if got := remoteReadVisible(t, s, "remote/second"); got {
		t.Fatal("a read within SyncInWindow started a refresh")
	}

	// Disabling the window makes the next read fetch the pending change.
	k.SyncInWindow = 0
	runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"remote/second"}}}`,
	})
	waitReadRefresh(k)
	k.SyncInWindow = time.Hour
	if !remoteReadVisible(t, s, "remote/second") {
		t.Fatal("the read after SyncInWindow was disabled did not refresh the clone")
	}
}

// remoteReadVisible reports whether concept_read finds id.
func remoteReadVisible(t *testing.T, s *Server, id string) bool {
	t.Helper()
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"` + id + `"}}}`,
	})
	return !decodeToolResult(t, resps[0]).IsError
}

func TestReadSyncWrap_ConflictDegradesAndServesLocalRead(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	branch, _ := gitx.Branch(k.Root)
	path := "data/remote/conflict.md"
	base := "---\ntype: Note\ntitle: Conflict\n---\nbase\n"
	pushRemoteFile(t, bare, branch, path, base, "remote base")
	syncInForTest(t, k)

	local := "---\ntype: Note\ntitle: Conflict\n---\nlocal version\n"
	if err := os.WriteFile(filepath.Join(k.Root, path), []byte(local), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := gitx.Commit(k.Root, "local conflict", "test", "test@test"); err != nil {
		t.Fatal(err)
	}
	remote := "---\ntype: Note\ntitle: Conflict\n---\nremote version\n"
	pushRemoteFile(t, bare, branch, path, remote, "remote conflict")

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"remote/conflict"}}}`,
	})
	if got := decodeToolResult(t, resps[1]); got.IsError || !strings.Contains(got.Content[0].Text, "local version") {
		t.Fatalf("read after rebase conflict = %+v", got)
	}
	// The conflict surfaces in the background refresh, off the request.
	waitReadRefresh(k)
	conflicts, err := k.ListConflicts()
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 1 || conflicts[0].ConceptID != "remote/conflict" {
		t.Fatalf("registered conflicts = %+v", conflicts)
	}
}

func TestReadSyncWrap_NoRemoteKeepsReadPathWorking(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})
	resps := runMCPSequence(t, s, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_read","arguments":{"id":"manutenzione/test-runbook"}}}`,
	})
	if got := decodeToolResult(t, resps[1]); got.IsError || !strings.Contains(got.Content[0].Text, "Test Runbook") {
		t.Fatalf("concept_read = %+v", got)
	}
}

func TestGitWrap_ReauthorizesAfterSyncInChangesConceptType(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.AuthName = "docs"
	if err := k.CreateMap("manutenzione", "Maintenance", "map", nil); err != nil {
		t.Fatal(err)
	}
	fm, err := okf.ParseFrontmatter("")
	if err != nil {
		t.Fatal(err)
	}
	fm.Set("type", "Runbook")
	fm.Set("title", "before sync")
	if _, err := k.WriteConcept("manutenzione/reauth", fm, "body", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("seed RBAC fixture", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.SyncOut(); err != nil {
		t.Fatal(err)
	}
	branch, _ := gitx.Branch(k.Root)

	s := New("test")
	RegisterKBTools(s, k, Deps{})
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"manutenzione"}, Types: []string{"Runbook"}}}})
	// The first dispatch sees Runbook. SyncIn below replaces it with Secret;
	// the lock-time decision must therefore deny before handler/log/commit.
	pushRemoteFile(t, bare, branch, "data/manutenzione/reauth.md", "---\ntype: Secret\ntitle: after sync\n---\nbody\n", "change type remotely")
	result := s.callTool(ctx, "concept_patch", json.RawMessage(`{"id":"manutenzione/reauth","if_match":"any","old_string":"body","new_string":"changed"}`))
	if !result.IsError || result.Content[0].Text != genericNotFound {
		t.Fatalf("reauthorized write = %+v, want non-disclosing denial", result)
	}
	data, err := k.ReadConcept("manutenzione/reauth")
	if err != nil || !strings.Contains(data.Content, "type: Secret") || strings.Contains(data.Content, "changed") {
		t.Fatalf("denied write mutated synced concept: data=%+v err=%v", data, err)
	}
	if count := remoteCommitCount(t, bare, branch); count != "3" {
		t.Fatalf("denied write committed or pushed: remote commits=%s, want 3", count)
	}
}

// TestGitWrap_AsyncPush_CommitIsSyncPushIsDeferred verifies the D76/WP4
// critical-path change: with SyncOutDebounce > 0, a successful write commits
// synchronously (visible on HEAD immediately) but the push to origin is
// deferred — not yet on the remote right after the tool call returns — and
// eventually lands once the debounce elapses (verified here via FlushPush,
// which forces it).
func TestGitWrap_AsyncPush_CommitIsSyncPushIsDeferred(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	seedAnchor(t, k)

	branch, _ := gitx.Branch(k.Root)

	// Seed the remote (synchronous push) so SyncIn — which gitWrap runs
	// before every write — has a matching ref to fetch/rebase against.
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	baseline := remoteCommitCount(t, bare, branch)

	k.SyncOutDebounce = 1 * time.Hour // long enough to never fire on its own in this test

	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})

	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"test/async","frontmatter":{"type":"Note","title":"Async"},"body":"# Test\n\n[[anchor]]\n"}}}`,
	}
	resps := runMCPSequence(t, s, msgs)
	tr := decodeToolResult(t, resps[1])
	if tr.IsError {
		t.Fatalf("concept_write: isError=true: %v", tr.Content)
	}

	// The commit is synchronous: HEAD must already reflect it.
	if _, err := gitx.HeadSHA(k.Root); err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}

	// The push, however, must NOT have reached the remote yet — it is
	// scheduled on the async worker, debounced for 1h.
	if count := remoteCommitCount(t, bare, branch); count != baseline {
		t.Fatalf("remote already has %s commit(s) (baseline %s) — push should have been deferred, not inline", count, baseline)
	}

	// Force it: FlushPush makes the deferred push happen now. The timeout is
	// only a hang guard (FlushPush returns when the push is done): a loaded
	// Windows host takes seconds per git command (#2212: commit 2.6s, push
	// 3s, the old 5s bound expired), so it is generous.
	if err := k.FlushPush(60 * time.Second); err != nil {
		t.Fatalf("FlushPush: %v", err)
	}
	if count := remoteCommitCount(t, bare, branch); count == baseline {
		t.Fatalf("remote did not receive the deferred push after FlushPush (still at baseline %s)", baseline)
	}
}

// TestFormatTiming verifies the greppable timing line format, including the
// case where some phases are skipped (zero duration).
func TestFormatTiming(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                              string
		op                                string
		syncIn, handler, commit, push, tt time.Duration
		pushAsync                         bool
		want                              string
	}{
		{
			name:    "all phases",
			op:      `concept_write: test/id`,
			syncIn:  12 * time.Millisecond,
			handler: 3 * time.Millisecond,
			commit:  45 * time.Millisecond,
			push:    200 * time.Millisecond,
			tt:      260 * time.Millisecond,
			want:    `cartographer: timing op="concept_write: test/id" sync_in=12ms handler=3ms commit=45ms push=200ms total=260ms`,
		},
		{
			name: "zero phases",
			op:   "concept_write",
			want: `cartographer: timing op="concept_write" sync_in=0ms handler=0ms commit=0ms push=0ms total=0ms`,
		},
		{
			name:    "handler failed: no commit/push",
			op:      "log_append",
			syncIn:  5 * time.Millisecond,
			handler: 1500 * time.Microsecond,
			tt:      7 * time.Millisecond,
			want:    `cartographer: timing op="log_append" sync_in=5ms handler=1ms commit=0ms push=0ms total=7ms`,
		},
		{
			name:      "async push (D76/WP4)",
			op:        "concept_write: test/id",
			syncIn:    2 * time.Millisecond,
			handler:   3 * time.Millisecond,
			commit:    10 * time.Millisecond,
			pushAsync: true,
			tt:        15 * time.Millisecond,
			want:      `cartographer: timing op="concept_write: test/id" sync_in=2ms handler=3ms commit=10ms push=async total=15ms`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatTiming(tc.op, tc.syncIn, tc.handler, tc.commit, tc.push, tc.pushAsync, tc.tt)
			if got != tc.want {
				t.Errorf("formatTiming(...) = %q, want %q", got, tc.want)
			}
		})
	}
}

// headSubject returns the subject line of HEAD in dir. The commit subject is
// the audit trail of a git-backed KB, so the tests below assert on what landed
// in the history rather than only on commitMessage's return value.
func headSubject(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "log", "-1", "--format=%s").Output()
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestCommitMessage_IdentifiesTheResourceForEveryWriteTool(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tool string
		args string
		want string
	}{
		// Per-tool fields: these are the ones that used to commit as the bare
		// tool name, leaving consecutive writes indistinguishable in the log.
		{"artifact_write by path", "artifact_write", `{"path":"skills/kb-import/SKILL.md","content":"x"}`, "artifact_write: skills/kb-import/SKILL.md"},
		{"artifact_delete by path", "artifact_delete", `{"path":"agents/dev.md","if_match":"abc"}`, "artifact_delete: agents/dev.md"},
		{"asset_write by concept and path", "asset_write", `{"concept_id":"assets/owner","path":"evidence/check.txt","content":"x"}`, "asset_write: assets/owner/evidence/check.txt"},
		{"asset_delete by concept and path", "asset_delete", `{"concept_id":"assets/owner","path":"evidence/check.txt"}`, "asset_delete: assets/owner/evidence/check.txt"},
		{"asset_write with only concept_id", "asset_write", `{"concept_id":"assets/owner"}`, "asset_write: assets/owner"},
		// Fallback vocabulary: unchanged behaviour.
		{"concept_patch by id", "concept_patch", `{"id":"manutenzione/runbook","if_match":"abc"}`, "concept_patch: manutenzione/runbook"},
		{"map_create by name", "map_create", `{"name":"notes","title":"Notes"}`, "map_create: notes"},
		{"map_create by hidden map alias (#836)", "map_create", `{"map":"notes","title":"Notes"}`, "map_create: notes"},
		{"supersede by source_id", "supersede", `{"source_id":"a/b","target_id":"c/d"}`, "supersede: a/b"},
		{"conflict_resolve by contradiction_id", "conflict_resolve", `{"contradiction_id":"x1"}`, "conflict_resolve: x1"},
		// No identifying argument, and unparseable arguments.
		{"no identifier", "snapshot", `{"message":"m"}`, "snapshot"},
		{"empty identifier", "concept_patch", `{"id":""}`, "concept_patch"},
		{"invalid json", "concept_patch", `not json`, "concept_patch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := commitMessage(tc.tool, json.RawMessage(tc.args)); got != tc.want {
				t.Errorf("commitMessage(%q, %s) = %q, want %q", tc.tool, tc.args, got, tc.want)
			}
		})
	}
}

func TestGitWrap_ArtifactWriteCommitSubjectNamesThePath(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	write := s.Tools()["artifact_write"]
	for _, slug := range []string{"one", "two"} {
		path := "skills/" + slug + "/SKILL.md"
		body := fmt.Sprintf("---\nname: %s\ndescription: Test skill %s.\n---\n# %s\n", slug, slug, slug)
		args, err := json.Marshal(map[string]string{"path": path, "content": body})
		if err != nil {
			t.Fatal(err)
		}
		result, err := write.Handler(authLocalContext(), json.RawMessage(args))
		if err != nil || result.IsError {
			t.Fatalf("artifact_write %s: result=%+v err=%v", path, result, err)
		}
		if got, want := headSubject(t, k.Root), "artifact_write: "+path; got != want {
			t.Fatalf("commit subject = %q, want %q", got, want)
		}
	}
	// The regression this guards: two consecutive artifact writes used to
	// produce two identical subjects.
	out, err := exec.Command("git", "-C", k.Root, "log", "-2", "--format=%s").Output()
	if err != nil {
		t.Fatal(err)
	}
	subjects := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(subjects) != 2 || subjects[0] == subjects[1] {
		t.Fatalf("last two subjects are not distinguishable: %q", subjects)
	}
}

func TestGitWrap_AssetWriteCommitSubjectNamesConceptAndPath(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Asset owner")
	if _, err := k.WriteConcept("assets/owner", fm, "# Owner\n", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.ExpandConcept("assets/owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: set up asset owner", "", ""); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	write := s.Tools()["asset_write"]
	result, err := write.Handler(authLocalContext(), json.RawMessage(`{"concept_id":"assets/owner","path":"evidence/check.txt","content":"check"}`))
	if err != nil || result.IsError {
		t.Fatalf("asset_write: result=%+v err=%v", result, err)
	}
	if got, want := headSubject(t, k.Root), "asset_write: assets/owner/evidence/check.txt"; got != want {
		t.Fatalf("commit subject = %q, want %q", got, want)
	}
}

// --- D161: every enforced limit stated in its own tool description ---

// A tool description is the only documentation an agent reads, and each figure
// is interpolated from the constant the handler checks, so the two cannot
// disagree. These tests read the constants, so bumping one cannot leave the text
// stale.
func TestToolDescriptions_StateTheirEnforcedLimits(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	tools := s.Tools()

	cases := []struct {
		tool string
		want []string
	}{
		{"concept_batch", []string{fmt.Sprintf("%d operations", conceptBatchMaxOps), byteBudget(conceptBatchMaxTotalBytes)}},
		{"asset_write", []string{byteBudget(kb.AssetMaxFileSize)}},
		// The signpost to concept_batch, now a listed tool (D318).
		{"concept_patch", []string{"concept_batch", fmt.Sprintf("%d operations", conceptBatchMaxOps)}},
		// A contract key never switches a check off (D907).
		{"map_create", []string{"No contract key switches a check off"}},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			tool, ok := tools[tc.tool]
			if !ok {
				t.Fatalf("%s is not registered", tc.tool)
			}
			desc := tool.Description + string(tool.InputSchema)
			for _, w := range tc.want {
				if !strings.Contains(desc, w) {
					t.Errorf("%s does not state %q", tc.tool, w)
				}
			}
		})
	}
}

func TestByteBudget(t *testing.T) {
	t.Parallel()
	cases := map[int]string{
		1024 * 1024:      "1 MiB",
		10 * 1024 * 1024: "10 MiB",
		512 * 1024:       "512 KiB",
		1500:             "1500 bytes",
	}
	for n, want := range cases {
		if got := byteBudget(n); got != want {
			t.Errorf("byteBudget(%d) = %q, want %q", n, got, want)
		}
	}
}

// A remote that accepts and never answers (#348): the first read pays one
// bounded fetch and is served from the local clone; the next one skips the
// fetch instead of queueing another.
func TestReadSyncWrap_SilentRemoteFetchesOnceThenServesLocal(t *testing.T) {
	k, _ := setupGitKBWithRemote(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// The remote accepts and never answers. Counting its connections tells a
	// fetch apart from a read that backs off; wall-clock time does not, since
	// the kb_status handler alone can outlast FetchTimeout on macOS (#373).
	var (
		dials atomic.Int32
		mu    sync.Mutex
		conns []net.Conn
	)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			dials.Add(1)
		}
	}()
	// Closing the held connections is what ends the fetch: its timeout is out
	// of reach, so a slow runner cannot kill it before git.exe has dialled (a
	// fixed 10s still did on Windows, #1859; same class as #1349). A dropped
	// connection fails the fetch, which starts the read backoff as a timeout
	// does.
	endFetch := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	}
	defer endFetch()
	if out, err := exec.Command("git", "-C", k.Root, "remote", "set-url", "origin", "http://"+ln.Addr().String()+"/kb.git").CombinedOutput(); err != nil {
		t.Fatalf("set-url: %v\n%s", err, out)
	}
	defer func(d time.Duration) { gitx.FetchTimeout = d }(gitx.FetchTimeout)
	gitx.FetchTimeout = 5 * time.Minute

	s := New("test")
	RegisterKBTools(s, k, Deps{})
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}`
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`

	resps := runMCPSequence(t, s, []string{init, call})
	if got := decodeToolResult(t, resps[1]); got.IsError {
		t.Fatalf("first read = %+v, want the local view", got)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for dials.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first read never reached the remote: no fetch ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	endFetch()
	waitReadRefresh(k)
	if !k.ReadFetchBackingOff() {
		t.Fatal("the failed fetch did not start the read backoff")
	}
	first := dials.Load()
	resps = runMCPSequence(t, s, []string{init, call})
	if got := decodeToolResult(t, resps[1]); got.IsError {
		t.Fatalf("second read = %+v, want the local view", got)
	}
	waitReadRefresh(k)
	if got := dials.Load(); got != first {
		t.Fatalf("second read dialled the remote (%d connections, want %d): it fetched again instead of backing off", got, first)
	}
}

// #361: a read never waits for the fetch. The remote accepts and never
// answers, so the fetch can only end at FetchTimeout; the read must have
// returned while it is still running, and concurrent reads must not start a
// second one.
func TestReadSyncWrap_ReadDoesNotWaitForTheFetch(t *testing.T) {
	k, _ := setupGitKBWithRemote(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var (
		dials atomic.Int32
		mu    sync.Mutex
		conns []net.Conn
	)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			dials.Add(1)
		}
	}()
	// Closing the held connections is what ends the fetch: its timeout is out
	// of reach, so a slow runner cannot kill it before git has dialled (#813,
	// #1349).
	endFetch := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	}
	defer endFetch()
	if out, err := exec.Command("git", "-C", k.Root, "remote", "set-url", "origin", "http://"+ln.Addr().String()+"/kb.git").CombinedOutput(); err != nil {
		t.Fatalf("set-url: %v\n%s", err, out)
	}
	defer func(d time.Duration) { gitx.FetchTimeout = d }(gitx.FetchTimeout)
	gitx.FetchTimeout = 5 * time.Minute

	s := New("test")
	RegisterKBTools(s, k, Deps{})
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}`
	read := func(i int) {
		t.Helper()
		resps := runMCPSequence(t, s, []string{init, call})
		if got := decodeToolResult(t, resps[1]); got.IsError {
			t.Fatalf("read %d = %+v, want the local view", i, got)
		}
		if !readRefreshFor(k).running.Load() {
			t.Fatalf("read %d returned after the fetch ended: it waited for it", i)
		}
	}
	read(0)
	// Reads after git has dialled are the ones a stacked fetch would show on.
	deadline := time.Now().Add(2 * time.Minute)
	for dials.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the fetch never reached the remote")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 1; i < 3; i++ {
		read(i)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("remote dialled %d times, want 1: concurrent reads stacked fetches", got)
	}
	endFetch()
	waitReadRefresh(k)
	if got := dials.Load(); got != 1 {
		t.Fatalf("remote dialled %d times after the fetch ended, want 1: concurrent reads stacked fetches", got)
	}
}

// A local-profile KB checked out on a branch other than the remote default is
// refused writes, and sync_status names both branches (D264).
func TestGitWrap_DivergedBranchRefusesWriteAndSyncStatusNamesBranches(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	if out, err := exec.Command("git", "-C", bare, "symbolic-ref", "HEAD", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("set remote HEAD: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", k.Root, "checkout", "-q", "-b", "feature").CombinedOutput(); err != nil {
		t.Fatalf("checkout: %v\n%s", err, out)
	}
	headBefore, _ := gitx.HeadSHA(k.Root)
	res := writeWrappedTool(t, k, "test_write", nil)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "remote's default branch") {
		t.Fatalf("write on a diverged branch = %+v, want refused", res)
	}
	if headAfter, _ := gitx.HeadSHA(k.Root); headAfter != headBefore {
		t.Fatal("a refused write committed")
	}
	if out, _ := exec.Command("git", "-C", bare, "for-each-ref", "--format=%(refname)", "refs/heads/").CombinedOutput(); strings.TrimSpace(string(out)) != "refs/heads/main" {
		t.Fatalf("remote heads = %q, want main only", out)
	}
	status := syncStatus(t, k)
	if status["state"] != "degraded" || status["branch"] != "feature" || status["remote_default_branch"] != "main" || status["branch_source"] != "remote" {
		t.Fatalf("sync_status = %+v", status)
	}
}

// headReason returns the Reason trailer values of HEAD and its full body.
func headReason(t *testing.T, dir string) (reason, body string) {
	t.Helper()
	r, err := exec.Command("git", "-C", dir, "log", "-1", "--format=%(trailers:key=Reason,valueonly)").Output()
	if err != nil {
		t.Fatalf("git log trailers: %v", err)
	}
	b, err := exec.Command("git", "-C", dir, "log", "-1", "--format=%b").Output()
	if err != nil {
		t.Fatalf("git log body: %v", err)
	}
	return strings.TrimSpace(string(r)), strings.TrimSpace(string(b))
}

func writeWithArgs(t *testing.T, k *kb.KB, id string, extra map[string]any) {
	t.Helper()
	args := map[string]any{"id": id, "frontmatter": map[string]any{"type": "Note", "title": id}, "body": "# T\n\n[[anchor]]\n"}
	for key, v := range extra {
		args[key] = v
	}
	raw, _ := json.Marshal(args)
	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{})
	res := s.callTool(authLocalContext(), "concept_write", raw)
	if res.IsError {
		t.Fatalf("concept_write: %+v", res)
	}
}

// tokenTrailer is the trailers the local admin's writes end with: the host
// that recorded them (D950), then the token (D904).
var tokenTrailer = commitHostKey + ": " + kb.ServerHost() + "\nCartographer-Token: local-admin"

func TestGitWrap_ReasonBecomesTrailer(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)

	writeWithArgs(t, k, "test/with-reason", map[string]any{"reason": "  incident 42:\n  DNS   cutover\t\n"})
	reason, body := headReason(t, k.Root)
	if reason != "incident 42: DNS cutover" {
		t.Errorf("reason trailer = %q, want normalised text", reason)
	}
	if body != "Reason: incident 42: DNS cutover\n"+tokenTrailer {
		t.Errorf("body = %q, want a single Reason trailer, then the token", body)
	}
	if got := headSubject(t, k.Root); got != "concept_write: test/with-reason" {
		t.Errorf("subject = %q, must be unchanged by the reason", got)
	}

	writeWithArgs(t, k, "test/no-reason", nil)
	if reason, body := headReason(t, k.Root); reason != "" || body != tokenTrailer {
		t.Errorf("no reason: trailer %q body %q, want no reason and only the token", reason, body)
	}

	writeWithArgs(t, k, "test/blank-reason", map[string]any{"reason": " \n\t "})
	if _, body := headReason(t, k.Root); body != tokenTrailer {
		t.Errorf("blank reason: body %q, want only the token", body)
	}

	long := strings.Repeat("é", 400) // 800 bytes
	writeWithArgs(t, k, "test/long-reason", map[string]any{"reason": long})
	reason, _ = headReason(t, k.Root)
	if !strings.HasSuffix(reason, "…") || len(reason) > maxCommitReasonBytes+len("…") || !utf8Valid(reason) {
		t.Errorf("long reason = %d bytes %q, want truncated at a rune boundary with ellipsis", len(reason), reason)
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "�") == s }

func TestCommitReason(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`{}`:                        "",
		`{"reason":""}`:             "",
		`{"reason":123}`:            "",
		`not json`:                  "",
		`{"reason":"a\r\n\r\nb"}`:   "a b",
		`{"reason":"  x  y  "}`:     "x y",
		`{"reason":"Reason: keep"}`: "Reason: keep",
	}
	for in, want := range cases {
		if got := commitReason(json.RawMessage(in)); got != want {
			t.Errorf("commitReason(%s) = %q, want %q", in, got, want)
		}
	}
}

// TestGitWrap_EveryWrappedToolExposesReason walks a real registry: a tool added
// later through gitWrap cannot miss the argument.
func TestGitWrap_EveryWrappedToolExposesReason(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	wrapped := 0
	for name, tool := range s.Tools() {
		if !tool.GitWrapped {
			continue
		}
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Errorf("%s: schema: %v", name, err)
			continue
		}
		if schema.Properties["reason"].Type != "string" {
			t.Errorf("git-wrapped tool %q does not expose a string `reason` property", name)
		}
		wrapped++
	}
	if wrapped == 0 {
		t.Fatal("no git-wrapped tools found in the registry")
	}
}

// D713: after a push, kb_status reports behind 0 and a non-null last_push_at.
// #1170: all timestamps in kb_status use UTC convention (...Z).
func TestKBStatus_BehindAndLastPushAfterPush(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("SyncOut: %v", err)
	}
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	s := New("0.7.0")
	RegisterKBTools(s, k, Deps{})
	result := kbStatusResult(t, s)
	if string(result["behind_commits"]) != "0" {
		t.Errorf("behind_commits = %s, want 0", result["behind_commits"])
	}
	var pushAt string
	if err := json.Unmarshal(result["last_push_at"], &pushAt); err != nil {
		t.Fatalf("last_push_at = %s: %v", result["last_push_at"], err)
	}
	if _, err := time.Parse(time.RFC3339Nano, pushAt); err != nil {
		t.Errorf("last_push_at %q is not RFC 3339: %v", pushAt, err)
	}
	if !strings.HasSuffix(pushAt, "Z") {
		t.Errorf("last_push_at %q is not UTC (missing Z suffix)", pushAt)
	}

	var syncInAt string
	if err := json.Unmarshal(result["last_sync_in_at"], &syncInAt); err != nil {
		t.Fatalf("last_sync_in_at = %s: %v", result["last_sync_in_at"], err)
	}
	if _, err := time.Parse(time.RFC3339Nano, syncInAt); err != nil {
		t.Errorf("last_sync_in_at %q is not RFC 3339: %v", syncInAt, err)
	}
	if !strings.HasSuffix(syncInAt, "Z") {
		t.Errorf("last_sync_in_at %q is not UTC (missing Z suffix)", syncInAt)
	}
}

// The timing line goes through the standard logger like every other line of the
// server, so it carries the time (not parallel: the logger is global).
func TestGitWrap_TimingLineCarriesATimestamp(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(testLogSink{}) })
	k, _ := setupGitKB(t)
	writeWrappedTool(t, k, "concept_write", nil)
	line := ""
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, "cartographer: timing op=") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no timing line in %q", buf.String())
	}
	if ok, _ := regexp.MatchString(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} cartographer: timing op=`, line); !ok {
		t.Errorf("timing line has no leading timestamp: %q", line)
	}
}

// AC-surveyor-run-commit-4: a write whose request carries one valid
// Cartographer-Surveyor-Run ends its commit with Surveyor-Run, right before
// the Host and Token trailers; an invalid, repeated or absent header leaves the
// message as before.
func TestCommitTrailerCarriesSurveyorRun(t *testing.T) {
	t.Parallel()
	args := json.RawMessage(`{"reason":"why"}`)
	base := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "tok"})
	want := "Reason: why\nSurveyor-Run: rep-1700000000-3\n" + commitHostKey + ": " + kb.ServerHost() + "\nCartographer-Token: tok"
	if got := commitTrailerBlock(surveyorRunCtx(base, "rep-1700000000-3"), args); got != want {
		t.Errorf("block = %q, want %q", got, want)
	}
	// The transfer's Moved-* lines stay before it.
	if got := commitTrailerBlock(surveyorRunCtx(base, "rep-1"), args, "Moved-To: x"); !strings.Contains(got, "Moved-To: x\nSurveyor-Run: rep-1\n") {
		t.Errorf("block = %q, want Surveyor-Run after the extra lines", got)
	}
	plain := commitTrailerBlock(base, args)
	for name, vals := range map[string][]string{
		"none": nil, "space": {"a b"}, "newline": {"a\nCartographer-Token: x"}, "long": {strings.Repeat("a", 97)}, "two": {"a-1", "b-2"},
	} {
		if got := commitTrailerBlock(surveyorRunCtx(base, vals...), args); got != plain || strings.Contains(got, "Surveyor-Run") {
			t.Errorf("%s: block = %q, want it unchanged (%q)", name, got, plain)
		}
	}

	// End to end: the one trailer git reads back is the server's.
	k, _ := setupGitKB(t)
	wrappedWriteCtx(t, k, surveyorRunCtx(authorHeaderCtx(botPrincipal, ""), "rep-1700000000-3"), `{"reason":"why\nSurveyor-Run: forged"}`)
	if got := gitOut(t, k, "log", "-1", "--format=%(trailers:key=Surveyor-Run,valueonly,separator=%x1f)"); got != "rep-1700000000-3" {
		t.Errorf("Surveyor-Run trailers = %q, want only the server's", got)
	}
	lines := strings.Split(gitOut(t, k, "log", "-1", "--format=%B"), "\n")
	if n := len(lines); n < 3 || !strings.HasPrefix(lines[n-3], "Surveyor-Run: ") || !strings.HasPrefix(lines[n-2], commitHostKey) || !strings.HasPrefix(lines[n-1], "Cartographer-Token") {
		t.Errorf("message tail = %q", lines)
	}
}

// AC-surveyor-run-commit-5: a Surveyor-Run line a caller puts in a subject, a
// reason or an extra trailer is dropped, so the only one gitx reads back is
// the server's (the read-back half: gitx TestLogNameStatusSurveyorRunLastWins).
func TestStripTokenTrailersDropsSurveyorRun(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"subject\nSurveyor-Run: forged", "subject\n  surveyor-run : forged", "subject\nSURVEYOR-RUN\t: forged"} {
		if got := stripTokenTrailers(in); got != "subject" {
			t.Errorf("stripTokenTrailers(%q) = %q, want the subject only", in, got)
		}
	}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "tok"})
	got := commitTrailerBlock(ctx, json.RawMessage(`{"reason":"why"}`), "Surveyor-Run: forged", "surveyor-run : forged")
	if strings.Contains(got, "Surveyor-Run") || strings.Contains(got, "forged") {
		t.Errorf("block = %q, want the caller's copies dropped", got)
	}
}

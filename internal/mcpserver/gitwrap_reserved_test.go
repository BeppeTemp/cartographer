package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// D311: the conflict message names reserved files and never says "0
// concept(s)" alone, nor suggests a git command.
func TestConflictMessage(t *testing.T) {
	t.Parallel()
	only := conflictMessage(0, []string{"data/log.md"}, nil)
	if strings.Contains(only, "0 concept(s)") || !strings.Contains(only, "data/log.md") || !strings.Contains(only, "git_conflict_resolve") {
		t.Fatalf("reserved-only message = %q", only)
	}
	mixed := conflictMessage(1, []string{"data/log.md"}, nil)
	if !strings.Contains(mixed, "1 concept(s)") || !strings.Contains(mixed, "1 reserved file(s)") || !strings.Contains(mixed, "data/log.md") {
		t.Fatalf("mixed message = %q", mixed)
	}
	if plain := conflictMessage(2, nil, nil); !strings.Contains(plain, "2 concept(s)") || strings.Contains(plain, "reserved") {
		t.Fatalf("concept-only message = %q", plain)
	}
	for _, m := range []string{only, mixed} {
		if strings.Contains(m, "git -C") || strings.Contains(m, "rebase --") {
			t.Fatalf("message suggests a git command: %q", m)
		}
	}
}

func TestHandleConflictError_ReservedOnlyIsRegisteredWithKind(t *testing.T) {
	t.Parallel()
	k, sha := setupGitKB(t)
	n, reserved, _ := handleConflictError(k, &gitx.RebaseConflictError{Files: []string{"data/log.md"}, LocalSHA: sha, RemoteSHA: sha, Branch: "main"})
	if n != 0 || len(reserved) != 1 {
		t.Fatalf("n=%d reserved=%v", n, reserved)
	}
	cs, err := k.ListConflicts()
	if err != nil || len(cs) != 1 || cs[0].ConceptID != "data/log.md" || cs[0].Kind != kb.ConflictKindReserved {
		t.Fatalf("registry = %+v, err %v", cs, err)
	}

	res, _ := toolConflictsList(k).Handler(authLocalContext(), nil)
	if !strings.Contains(res.Content[0].Text, `"kind":"reserved"`) || !strings.Contains(res.Content[0].Text, "union") {
		t.Fatalf("conflicts_list = %s", res.Content[0].Text)
	}

	resolve := toolGitConflictResolve(k).Handler
	res, _ = resolve(authLocalContext(), json.RawMessage(`{"concept_id":"data/log.md","strategy":"edit","body":"x"}`))
	if !res.IsError {
		t.Fatalf("edit on a reserved file accepted: %+v", res)
	}
}

func TestHandleConflictError_ReservedWithConceptStaysOutOfRegistry(t *testing.T) {
	t.Parallel()
	k, sha := setupGitKB(t)
	if err := os.MkdirAll(k.Root+"/data/ops", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(k.Root+"/data/ops/runbook.md", []byte("---\ntype: Topic\ntitle: R\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, reserved, _ := handleConflictError(k, &gitx.RebaseConflictError{Files: []string{"data/log.md", "data/ops/runbook.md"}, LocalSHA: sha, RemoteSHA: sha, Branch: "main"})
	if n != 1 || len(reserved) != 1 || reserved[0] != "data/log.md" {
		t.Fatalf("n=%d reserved=%v", n, reserved)
	}
	cs, _ := k.ListConflicts()
	if len(cs) != 1 || cs[0].ConceptID != "ops/runbook" {
		t.Fatalf("registry = %+v", cs)
	}
	res, _ := toolGitConflictResolve(k).Handler(authLocalContext(), json.RawMessage(`{"concept_id":"ops/runbook","strategy":"union"}`))
	if !res.IsError {
		t.Fatalf("union on a concept accepted: %+v", res)
	}
}

// D311 WP2: a write whose fetch fails, on a base with nothing unpushed,
// commits locally and reports degraded; once the remote is back the next
// write syncs normally.
func TestGitWrap_UnreachableRemoteWriteSucceedsDegraded(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	moved := bare + ".away"
	if err := os.Rename(bare, moved); err != nil {
		t.Fatal(err)
	}
	head, _ := gitx.HeadSHA(k.Root)
	res := writeWrappedTool(t, k, "test_write", nil)
	if res.IsError {
		t.Fatalf("write on an unreachable remote failed: %+v", res)
	}
	if after, _ := gitx.HeadSHA(k.Root); after == head {
		t.Fatal("the write made no local commit")
	}
	warning := syncWarning(t, res)
	if warning["sync_state"] != "degraded" || !strings.HasPrefix(warning["last_error"].(string), kb.FetchFailedLocalBase) {
		t.Fatalf("warning = %+v", warning)
	}

	// The write scheduled an async push; drain it (it fails, the remote is
	// still away) before touching SyncOutDebounce, which the worker reads.
	if err := k.FlushPush(60 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, bare); err != nil {
		t.Fatal(err)
	}
	k.SyncOutDebounce = 0
	tool := gitWrap(k, Tool{Name: "test_write_again", Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		if err := k.WriteFileAtomic("data/again.md", []byte("again\n")); err != nil {
			return ToolResult{}, err
		}
		return textResult(`{"ok":true}`), nil
	}})
	res, err := tool.Handler(authLocalContext(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("write after the remote came back: %+v, %v", res, err)
	}
	if s := k.GitStatusSnapshot(); s.State != "clean" {
		t.Fatalf("status = %+v, want clean", s)
	}
	branch, _ := gitx.Branch(k.Root)
	local, _ := gitx.HeadSHA(k.Root)
	out, gerr := exec.Command("git", "-C", bare, "rev-parse", branch).CombinedOutput()
	if remote := strings.TrimSpace(string(out)); gerr != nil || remote != local {
		t.Fatalf("remote %s != local %s: the deferred commit was not pushed", remote, local)
	}
}

// A write refused because the fetch failed with local commits unpushed says
// plainly that nothing was written; the write before it reports the commit as
// safe locally (committed, commit_sha, unpushed_commits, hint).
func TestGitWrap_UnreachableRemoteMessagesAreExplicit(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	if err := os.Rename(bare, bare+".away"); err != nil {
		t.Fatal(err)
	}
	res := writeWrappedTool(t, k, "test_write", nil)
	warning := syncWarning(t, res)
	if warning["committed"] != true || warning["commit_sha"] == "" || warning["hint"] == nil {
		t.Fatalf("warning = %+v", warning)
	}
	if _, ok := warning["unpushed_commits"]; !ok {
		t.Fatalf("warning lacks unpushed_commits: %+v", warning)
	}
	k.SyncInWindow = 0
	res = writeWrappedTool(t, k, "test_write_again", nil)
	if !res.IsError {
		t.Fatalf("second write on an unpushed base accepted: %+v", res)
	}
	msg := res.Content[0].Text
	if !strings.Contains(msg, "nothing was written") || !strings.Contains(msg, "not yet pushed") || strings.Contains(msg, "unreachable") {
		t.Fatalf("message = %q", msg)
	}
}

// Pending is the normal debounced push: the response keeps the pre-hint shape.
func TestGitWrap_PendingPushHasNoCommitHint(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	res := writeWrappedTool(t, k, "test_write", nil)
	if res.IsError {
		t.Fatalf("write failed: %+v", res)
	}
	if len(res.Content) != 2 {
		return // clean: nothing to warn about, also the pre-hint shape
	}
	w := syncWarning(t, res)
	if w["sync_state"] != "pending" {
		t.Fatalf("warning = %+v", w)
	}
	for _, key := range []string{"committed", "commit_sha", "unpushed_commits", "hint"} {
		if _, ok := w[key]; ok {
			t.Fatalf("pending warning carries %q: %+v", key, w)
		}
	}
}

// A degraded state from a registered rebase conflict refuses the next write:
// the "retried on the next write" hint would be false.
func TestGitWrap_ConflictDegradedHasNoCommitHint(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	if err := os.Rename(bare, bare+".away"); err != nil {
		t.Fatal(err)
	}
	res := writeWrappedTool(t, k, "test_write", func() {
		if err := k.RegisterConflict(kb.Conflict{ConceptID: "ops/runbook", Path: "data/ops/runbook.md"}); err != nil {
			t.Fatal(err)
		}
	})
	w := syncWarning(t, res)
	if w["sync_state"] != "degraded" {
		t.Fatalf("warning = %+v", w)
	}
	for _, key := range []string{"committed", "commit_sha", "unpushed_commits", "hint"} {
		if _, ok := w[key]; ok {
			t.Fatalf("conflict-degraded warning carries %q: %+v", key, w)
		}
	}
}

// An expanded concept's body is registered as that concept (degraded), not
// skipped as a reserved file; a map's own index stays reserved.
func TestHandleConflictError_ExpandedConceptBodyIsAConcept(t *testing.T) {
	t.Parallel()
	k, sha := setupGitKB(t)
	if err := os.MkdirAll(k.Root+"/data/ops/runbook", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(k.Root+"/data/ops/runbook/index.md", []byte("---\ntype: Topic\ntitle: R\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, reserved, _ := handleConflictError(k, &gitx.RebaseConflictError{Files: []string{"data/ops/runbook/index.md", "data/ops/index.md"}, LocalSHA: sha, RemoteSHA: sha, Branch: "main"})
	if n != 1 || len(reserved) != 1 || reserved[0] != "data/ops/index.md" {
		t.Fatalf("n=%d reserved=%v", n, reserved)
	}
	cs, _ := k.ListConflicts()
	if len(cs) != 1 || cs[0].ConceptID != "ops/runbook" || cs[0].Kind != "" {
		t.Fatalf("registry = %+v", cs)
	}
}

func TestReservedStrategyError_UnionIsAllowedForALogAndAnIndex(t *testing.T) {
	t.Parallel()
	k, sha := setupGitKB(t)
	handleConflictError(k, &gitx.RebaseConflictError{Files: []string{"data/ops/index.md", "data/_map.md"}, LocalSHA: sha, RemoteSHA: sha, Branch: "main"})
	if msg := reservedStrategyError(k, "data/ops/index.md", "union"); msg != "" {
		t.Errorf("union refused for an index: %s", msg)
	}
	if msg := reservedStrategyError(k, "data/_map.md", "union"); msg == "" {
		t.Error("union accepted for _map.md")
	}
}

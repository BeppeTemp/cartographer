package mcpserver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// outage renames the remote away and returns the function that brings it back.
func outage(t *testing.T, bare string) func() {
	t.Helper()
	if err := os.Rename(bare, bare+".away"); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Rename(bare+".away", bare); err != nil {
			t.Fatal(err)
		}
	}
}

// waitingCommit is a KB whose one write did not leave: the remote was away.
func waitingCommit(t *testing.T) (k *kb.KB, bare string, back func()) {
	t.Helper()
	k, bare = setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	back = outage(t, bare)
	writeWrappedTool(t, k, "test_write", nil)
	if s := k.GitStatusSnapshot(); s.State != "failed" {
		t.Fatalf("after the outage: %+v", s)
	}
	return k, bare, back
}

// flushRetry waits for the push RetryPush scheduled.
func flushRetry(t *testing.T, k *kb.KB) {
	t.Helper()
	if err := k.FlushPush(30 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func assertPushed(t *testing.T, k *kb.KB) {
	t.Helper()
	if s := k.GitStatusSnapshot(); s.State != "clean" || s.UnpushedCommits == nil || *s.UnpushedCommits != 0 {
		t.Fatalf("status = %+v, want clean with nothing unpushed", s)
	}
}

// AC-pending-commits-leave-1
func TestRetryPush_AfterAnOutage(t *testing.T) {
	t.Parallel()
	k, _, back := waitingCommit(t)
	back()
	if k.RetryPush(time.Now()) {
		t.Fatal("retried at once after a failure")
	}
	if !k.RetryPush(time.Now().Add(3 * time.Minute)) {
		t.Fatal("no push scheduled with a commit waiting")
	}
	flushRetry(t, k)
	assertPushed(t, k)
	if k.RetryPush(time.Now().Add(time.Hour)) {
		t.Fatal("push scheduled with nothing ahead")
	}
}

// AC-pending-commits-leave-2
func TestRetryPush_AfterARestart(t *testing.T) {
	t.Parallel()
	old, _, back := waitingCommit(t)
	back()
	k, err := kb.Open(old.Root)
	if err != nil {
		t.Fatal(err)
	}
	multi := &MultiKBServer{}
	multi.mounted.Store(&mountSet{servers: map[string]*Server{"kb-a": {kbRef: k}}})
	multi.refreshPushHealth(context.Background())
	flushRetry(t, k)
	assertPushed(t, k)
}

// Over stdio there is no refresher: StartPushRetry does its first pass at once,
// also when the session ends right away.
func TestRetryPush_OverStdio(t *testing.T) {
	t.Parallel()
	old, _, back := waitingCommit(t)
	back()
	k, err := kb.Open(old.Root)
	if err != nil {
		t.Fatal(err)
	}
	StartPushRetry(k)()
	flushRetry(t, k)
	assertPushed(t, k)
}

// AC-pending-commits-leave-3
func TestRetryPush_WaitsForWhatARetryCannotChange(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	installForgeHook(t, bare, "nobody@example.test")
	writeWrappedTool(t, k, "test_write", nil)
	if s := k.GitStatusSnapshot(); s.State != "failed" {
		t.Fatalf("after the refusal: %+v", s)
	}
	if k.RetryPush(time.Now().Add(10 * time.Minute)) {
		t.Fatal("a refused push was retried after ten minutes")
	}
	if !k.RetryPush(time.Now().Add(2 * time.Hour)) {
		t.Fatal("a refused push is never asked again")
	}
	flushRetry(t, k)

	k.SetGitStatus("degraded", &kb.BranchDivergedError{Root: k.Root, Branch: "side", Default: "main"})
	if k.RetryPush(time.Now().Add(10 * time.Minute)) {
		t.Fatal("a push on a diverged branch was retried after ten minutes")
	}

	if err := k.RegisterConflict(kb.Conflict{ConceptID: "ops/runbook", Path: "data/ops/runbook.md"}); err != nil {
		t.Fatal(err)
	}
	if k.RetryPush(time.Now().Add(2 * time.Hour)) {
		t.Fatal("push scheduled with a conflict open")
	}
}

func pushByHand(t *testing.T, k *kb.KB) {
	t.Helper()
	branch, err := gitx.Branch(k.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := gitx.Push(k.Root, "origin", branch); err != nil {
		t.Fatalf("push by hand: %v", err)
	}
}

// AC-pending-commits-leave-4
func TestGitStatus_APushByHandEndsTheFailure(t *testing.T) {
	t.Parallel()
	k, _, back := waitingCommit(t)
	back()
	pushByHand(t, k)
	if s := k.GitStatusSnapshot(); s.State != "clean" || s.LastError != "" || s.LastRemedy != "" {
		t.Fatalf("after a push by hand: %+v", s)
	}
	if k.RetryPush(time.Now()) {
		t.Fatal("push scheduled with nothing ahead")
	}
	k.SyncOutDebounce = time.Hour
	w := syncWarning(t, writeWrappedTool(t, k, "test_write", func() {
		if err := k.WriteFileAtomic("data/second.md", []byte("second\n")); err != nil {
			t.Fatal(err)
		}
	}))
	if w["sync_state"] != "pending" {
		t.Fatalf("warning = %+v", w)
	}
	flushRetry(t, k)
}

// AC-pending-commits-leave-5
func TestGitWrap_AQueuedPushIsNotTheFailedOne(t *testing.T) {
	t.Parallel()
	k, _, back := waitingCommit(t)
	back() // a write is refused while the fetch fails with a commit waiting
	k.SyncOutDebounce = time.Hour
	at := k.GitStatusSnapshot().LastAttemptAt
	w := syncWarning(t, writeWrappedTool(t, k, "test_write", func() {
		if err := k.WriteFileAtomic("data/second.md", []byte("second\n")); err != nil {
			t.Fatal(err)
		}
	}))
	if w["sync_state"] != "failed" || w["last_attempt_at"] != at.Format(time.RFC3339) {
		t.Fatalf("warning = %+v, want the earlier attempt at %s", w, at.Format(time.RFC3339))
	}
	if hint, _ := w["hint"].(string); !strings.Contains(hint, "its push is queued") {
		t.Fatalf("hint = %q", hint)
	}
	flushRetry(t, k)
}

// A failed first push has no tracking ref to compare with, and is still retried.
func TestRetryPush_ABranchTheRemoteDoesNotHave(t *testing.T) {
	t.Parallel()
	k, bare := setupGitKBWithRemote(t)
	back := outage(t, bare)
	if err := k.SyncOut(); err == nil {
		t.Fatal("SyncOut succeeded with the remote away")
	}
	back()
	if !k.RetryPush(time.Now().Add(3 * time.Minute)) {
		t.Fatal("no push scheduled for a branch never pushed")
	}
	flushRetry(t, k)
	assertPushed(t, k)
}

// A failed commit is no failed push: a push must not end it, and a queued
// write does not call it the previous push's.
func TestRetryPush_AFailedCommitIsNoPushFailure(t *testing.T) {
	t.Parallel()
	k, _, back := waitingCommit(t)
	back()
	k.SetGitStatus("failed", fmt.Errorf("%s: boom", kb.CommitFailed))
	if k.RetryPush(time.Now().Add(2 * time.Hour)) {
		t.Fatal("push scheduled over a failed commit")
	}
	k.SyncOutDebounce = time.Hour
	w := syncWarning(t, writeWrappedTool(t, k, "test_write", func() {
		if err := k.WriteFileAtomic("data/second.md", []byte("second\n")); err != nil {
			t.Fatal(err)
		}
	}))
	if hint, _ := w["hint"].(string); w["last_attempt_at"] != nil || strings.Contains(hint, "previous push") {
		t.Fatalf("warning = %+v", w)
	}
	flushRetry(t, k)
}

// A push that failed on a rebase conflict is not retried by itself, so the
// answer promises no retry.
func TestGitWrap_AFailedPushWithAConflictPromisesNoRetry(t *testing.T) {
	t.Parallel()
	k, _, _ := waitingCommit(t)
	if err := k.RegisterConflict(kb.Conflict{ConceptID: "ops/runbook", Path: "data/ops/runbook.md"}); err != nil {
		t.Fatal(err)
	}
	res := ToolResult{CommitSHA: "abc123", Content: []ContentBlock{{Type: "text", Text: "ok"}}}
	appendSyncWarning(context.Background(), &res, k, false)
	w := syncWarning(t, res)
	if w["sync_state"] != "failed" || w["hint"] != nil {
		t.Fatalf("warning = %+v, want failed with no retry promised", w)
	}
}

// Unmerged paths stop the retry too, so the answer promises none.
func TestGitWrap_AFailedPushWithUnmergedPathsPromisesNoRetry(t *testing.T) {
	t.Parallel()
	k, _, _ := waitingCommit(t)
	run := func(allowFail bool, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
		cmd.Dir = k.Root
		if out, err := cmd.CombinedOutput(); err != nil && !allowFail {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(k.Root, "data", "page.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		run(false, "add", "-A")
		run(false, "commit", "-qm", content)
	}
	commit("base\n")
	main, _ := gitx.Branch(k.Root)
	run(false, "checkout", "-q", "-b", "other")
	commit("other\n")
	run(false, "checkout", "-q", main)
	commit("main\n")
	run(true, "merge", "other") // conflicts: the path is unmerged
	if files, _ := gitx.UnmergedFiles(k.Root); len(files) != 1 {
		t.Fatalf("setup: unmerged = %v", files)
	}
	res := ToolResult{CommitSHA: "abc123", Content: []ContentBlock{{Type: "text", Text: "ok"}}}
	appendSyncWarning(context.Background(), &res, k, false)
	w := syncWarning(t, res)
	if w["sync_state"] != "failed" || w["hint"] != nil {
		t.Fatalf("warning = %+v, want failed with no retry promised", w)
	}
}

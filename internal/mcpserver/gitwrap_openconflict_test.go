package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// A push-time conflict marks a page degraded in the tree, uncommitted. A write
// inside the SyncIn freshness window used to skip the sync that would refuse
// it, and its commit swept the marker in: the page's original status was lost.
// The registry refuses the write whatever the window says.
func TestGitWrap_OpenConflictRefusesAWriteInsideTheFreshnessWindow(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKBWithRemote(t)
	k.SyncInWindow = time.Hour
	const rel = "data/page.md"
	original := "---\ntype: Note\ntitle: Page\nstatus: active\n---\nlocal\n"
	if err := os.WriteFile(filepath.Join(k.Root, rel), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("page", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	if _, err := k.SyncIn(); err != nil { // opens the freshness window
		t.Fatalf("SyncIn: %v", err)
	}
	sha, _ := gitx.HeadSHA(k.Root)

	// What the push worker does on a conflict (OnPushConflict).
	handleConflictError(k, &gitx.RebaseConflictError{Files: []string{rel}, LocalSHA: sha, RemoteSHA: sha, Branch: "main"})
	degraded, _ := os.ReadFile(filepath.Join(k.Root, rel))
	if !strings.Contains(string(degraded), "degraded") {
		t.Fatalf("setup: the page was not marked degraded: %q", degraded)
	}

	res := writeWrappedTool(t, k, "test_write", nil)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "conflicts_list") {
		t.Fatalf("write = %+v, want a refusal naming the conflict tools", res)
	}
	if after, _ := gitx.HeadSHA(k.Root); after != sha {
		t.Errorf("HEAD moved from %s to %s: the write committed", sha, after)
	}
	if _, err := os.Stat(filepath.Join(k.Root, "data/wrapped.md")); err == nil {
		t.Error("the handler ran")
	}
	if got, _ := gitx.ShowFile(k.Root, "HEAD", rel); got != original {
		t.Errorf("HEAD:%s = %q, want the original", rel, got)
	}
	if got, _ := os.ReadFile(filepath.Join(k.Root, rel)); string(got) != string(degraded) {
		t.Errorf("the degraded marker was touched: %q", got)
	}

	// ours restores the original status, and a write then goes through.
	r, _ := toolGitConflictResolve(k).Handler(authLocalContext(), []byte(`{"concept_id":"page","strategy":"ours"}`))
	if r.IsError {
		t.Fatalf("resolve ours: %+v", r)
	}
	if got, _ := os.ReadFile(filepath.Join(k.Root, rel)); !strings.Contains(string(got), "status: active") {
		t.Errorf("ours did not restore the original status: %q", got)
	}
	if res := writeWrappedTool(t, k, "test_write_again", nil); res.IsError {
		t.Fatalf("write after resolve: %+v", res)
	}
}

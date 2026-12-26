package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-rebase-left-open-2: a KB with no remote has no push worker, and still gets
// its maintenance after a write.
func TestGitWrapMaintenanceWithoutARemote(t *testing.T) {
	root := t.TempDir()
	if _, err := kb.Init(root); err != nil {
		t.Fatal(err)
	}
	if err := gitx.Init(root); err != nil {
		t.Skip("git not available:", err)
	}
	k, err := kb.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	trace := t.TempDir()
	t.Setenv("GIT_TRACE2_EVENT", trace)
	if err := k.WithGitLock(func() error {
		pushAfterCommit(context.Background(), k, "test", &ToolResult{})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(trace, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"maintenance","run","--auto"`) {
			return
		}
	}
	t.Error("no maintenance ran after the push step")
}

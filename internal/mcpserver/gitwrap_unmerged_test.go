package mcpserver

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// A clone with unmerged paths (what gitx.ErrUnmergedLeft leaves behind) is no
// registered conflict, and a sync that failed to fetch never looks at it: the
// write must still be refused, or its "git add -A" commits the markers.
func TestGitWrap_UnmergedPathsRefuseAWrite(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	run := func(allowFail bool, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
		cmd.Dir = k.Root
		if out, err := cmd.CombinedOutput(); err != nil && !allowFail {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	const rel = "data/page.md"
	put := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(k.Root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("base\n")
	run(false, "add", "-A")
	run(false, "commit", "-m", "base")
	main, _ := gitx.Branch(k.Root)
	run(false, "checkout", "-q", "-b", "other")
	put("other\n")
	run(false, "commit", "-qam", "other")
	run(false, "checkout", "-q", main)
	put("main\n")
	run(false, "commit", "-qam", "main")
	run(true, "merge", "other") // conflicts: the path is unmerged
	if files, _ := gitx.UnmergedFiles(k.Root); len(files) != 1 {
		t.Fatalf("setup: unmerged = %v", files)
	}
	sha, _ := gitx.HeadSHA(k.Root)

	res := writeWrappedTool(t, k, "test_write", nil)
	if !res.IsError || !strings.Contains(res.Content[0].Text, rel) || !strings.Contains(res.Content[0].Text, "unmerged") {
		t.Fatalf("write = %+v, want a refusal naming %s", res, rel)
	}
	if after, _ := gitx.HeadSHA(k.Root); after != sha {
		t.Errorf("HEAD moved: the write committed")
	}
	if got, _ := gitx.ShowFile(k.Root, "HEAD", rel); strings.Contains(got, "<<<<<<<") {
		t.Errorf("markers reached HEAD: %q", got)
	}
}

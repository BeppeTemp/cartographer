package kb

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// SyncOut's retry loop ends at once on a conflict and on a clone left with
// unmerged paths; any other rebase failure is retried.
func TestSyncOutRebaseFatal(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]bool{
		&gitx.RebaseConflictError{Branch: "main"}:       true,
		fmt.Errorf("wrapped: %w", gitx.ErrUnmergedLeft): true,
		fmt.Errorf("git rebase: exit status 1"):         false,
	} {
		if got := syncOutRebaseFatal(err); got != want {
			t.Errorf("syncOutRebaseFatal(%v) = %v, want %v", err, got, want)
		}
	}
}

// SyncOut refuses at once, whatever the remote, on a clone with unmerged paths:
// the push worker must not retry it, and a push would only fail again.
func TestSyncOut_UnmergedPathsAreErrUnmergedLeft(t *testing.T) {
	t.Parallel()
	k, _, _, _, _ := setupDivergedKB(t)
	if _, err := runGitHere(k.Root, "merge", "remoteline"); err == nil {
		t.Fatal("setup: the merge did not conflict")
	}
	err := k.SyncOut()
	if !errors.Is(err, gitx.ErrUnmergedLeft) {
		t.Fatalf("SyncOut = %v, want ErrUnmergedLeft", err)
	}
	if strings.Contains(err.Error(), "foo.md") || strings.Contains(k.GitStatusSnapshot().LastError, "foo.md") {
		t.Fatalf("a path reached the error or the status text: %v / %q", err, k.GitStatusSnapshot().LastError)
	}
}

func runGitHere(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

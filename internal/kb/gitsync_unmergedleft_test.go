package kb

import (
	"fmt"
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

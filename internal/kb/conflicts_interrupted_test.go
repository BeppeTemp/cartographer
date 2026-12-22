package kb

import (
	"os"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// A kill between recording a staged file and writing it: the abort still works.
func TestAbortInterruptedResolution_AStagedFileNotWritten(t *testing.T) {
	t.Parallel()
	k, _, remoteSHA, _, fooPath := setupDivergedKB(t)
	m := &openMerge{Remote: remoteSHA}
	if _, err := gitx.MergeNoCommitNoFFEnv(k.Root, remoteSHA, ServerGitEnv()...); err != nil {
		t.Fatal(err)
	}
	if err := gitx.StageContent(k.Root, "data/foo.md", "staged, not written\n"); err != nil {
		t.Fatal(err)
	}
	k.saveMergeState(m)

	if err := k.AbortInterruptedResolution(); err != nil {
		t.Fatal(err)
	}
	// The abort restores the file, with CRLF on a Windows clone (autocrlf).
	if got, err := os.ReadFile(fooPath); err != nil || strings.ReplaceAll(string(got), "\r\n", "\n") != "local version\n" {
		t.Fatalf("foo = %q, %v", got, err)
	}
}

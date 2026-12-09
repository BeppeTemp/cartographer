package kb

import (
	"errors"
	"strings"
	"testing"
)

// A server with no git on its PATH says so on a write, instead of blaming the
// repository (#2680). Not parallel: it changes the process PATH.
func TestCommitOp_GitNotOnPathNamesGitAndPath(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := mustInitKB(t)
	if err := k.WriteFileAtomic("data/x.md", []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	_, err := k.CommitOpAs("write x", "", "")
	if err == nil {
		t.Fatal("CommitOpAs returned nil with no git on the PATH")
	}
	if got := err.Error(); !strings.Contains(got, "git was not found on the server's PATH") || strings.Contains(got, "refused to open") {
		t.Fatalf("message = %q", got)
	}
	if got := gitFailure(errors.New("exit status 128")); got != "git did not answer (details in the server log)" {
		t.Fatalf("other failures changed: %q", got)
	}
}

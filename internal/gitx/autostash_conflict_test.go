package gitx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// conflictingClone returns a clone holding an uncommitted edit of foo.md whose
// upstream changed the same line, fetched, and the git helper bound to it.
func conflictingClone(t *testing.T) (clone, remoteSHA string, ident []string, git func(dir string, args ...string) string) {
	t.Helper()
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	base := t.TempDir()
	bare := filepath.Join(base, "remote.git")
	seed := filepath.Join(base, "seed")
	clone = filepath.Join(base, "clone")
	ident = []string{"GIT_AUTHOR_NAME=User", "GIT_AUTHOR_EMAIL=user@example.com", "GIT_COMMITTER_NAME=User", "GIT_COMMITTER_EMAIL=user@example.com"}
	git = func(dir string, args ...string) string {
		t.Helper()
		out, err := runGitEnv(dir, ident, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	write := func(dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "foo.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(base, "init", "-q", "--bare", "-b", "main", bare)
	git(base, "clone", "-q", bare, seed)
	git(seed, "checkout", "-q", "-B", "main")
	write(seed, "line\n")
	git(seed, "add", "foo.md")
	git(seed, "commit", "-q", "-m", "seed")
	git(seed, "push", "-q", "origin", "main")
	git(base, "clone", "-q", bare, clone)

	write(clone, "local edit\n") // uncommitted
	write(seed, "remote edit\n")
	git(seed, "commit", "-q", "-am", "remote")
	git(seed, "push", "-q", "origin", "main")
	git(clone, "fetch", "-q", "origin")
	remoteSHA, _ = HeadSHAAt(clone, "origin/main")
	return clone, remoteSHA, ident, git
}

// A rebase that succeeds but whose autostash re-apply conflicts exits 0 with the
// paths unmerged and markers in the file. Both rebase wrappers must report the
// conflict, leave no marker and no unmerged path, and keep the uncommitted edit.
func TestAutostashReapplyConflictIsAConflict(t *testing.T) {
	run := map[string]func(dir string, env []string) error{
		"RebaseOntoAutostash": func(dir string, env []string) error {
			return RebaseOntoAutostash(dir, "origin", "main", env...)
		},
		"PullRebaseAutostash": func(dir string, env []string) error {
			return PullRebaseAutostash(dir, "origin", "main", env...)
		},
	}
	for name, fn := range run {
		t.Run(name, func(t *testing.T) {
			clone, remoteSHA, ident, git := conflictingClone(t)
			before, _ := HeadSHA(clone)
			err := fn(clone, ident)
			var rce *RebaseConflictError
			if !errors.As(err, &rce) {
				t.Fatalf("want a RebaseConflictError, got %v", err)
			}
			if len(rce.Files) != 1 || rce.Files[0] != "foo.md" {
				t.Errorf("conflict files = %v", rce.Files)
			}
			if rce.LocalSHA != before || rce.RemoteSHA != remoteSHA {
				t.Errorf("LocalSHA=%s RemoteSHA=%s, want %s and %s", rce.LocalSHA, rce.RemoteSHA, before, remoteSHA)
			}
			if after, _ := HeadSHA(clone); after != before {
				t.Errorf("HEAD moved from %s to %s", before, after)
			}
			if files, _ := UnmergedFiles(clone); len(files) != 0 {
				t.Errorf("unmerged paths left: %v", files)
			}
			got, _ := os.ReadFile(filepath.Join(clone, "foo.md"))
			// autocrlf on a Windows runner rewrites the line ending.
			if strings.ReplaceAll(string(got), "\r\n", "\n") != "local edit\n" || strings.Contains(string(got), "<<<<<<<") {
				t.Errorf("the uncommitted edit did not survive intact: %q", got)
			}
			if out := git(clone, "stash", "list"); strings.TrimSpace(out) != "" {
				t.Errorf("an orphan stash entry remains after the edit was restored: %q", out)
			}
		})
	}
}

// When the autostash cannot be applied back, the edit lives only in the stash:
// the error says so, names the entry, and the entry is never dropped.
func TestAutostashReapplyConflict_ApplyFailureKeepsAndNamesTheStash(t *testing.T) {
	clone, _, ident, git := conflictingClone(t)
	orig := applyAutostash
	applyAutostash = func(dir, stash string, env []string) (string, error) { return "forced", fmt.Errorf("forced failure") }
	t.Cleanup(func() { applyAutostash = orig })

	err := RebaseOntoAutostash(clone, "origin", "main", ident...)
	var rce *RebaseConflictError
	if err == nil || errors.As(err, &rce) || !errors.Is(err, ErrUnmergedLeft) {
		t.Fatalf("want a distinct ErrUnmergedLeft error, got %v", err)
	}
	stash := strings.TrimSpace(git(clone, "rev-parse", "refs/stash"))
	if !strings.Contains(err.Error(), stash) || !strings.Contains(err.Error(), "stash apply") {
		t.Errorf("the error does not name the stash and the recovery: %v", err)
	}
	if files, _ := UnmergedFiles(clone); len(files) != 0 {
		t.Errorf("unmerged paths left: %v", files)
	}
	if got, _ := os.ReadFile(filepath.Join(clone, "foo.md")); strings.Contains(string(got), "<<<<<<<") {
		t.Errorf("markers left in the tree: %q", got)
	}
	if out := git(clone, "show", stash+":foo.md"); strings.ReplaceAll(out, "\r\n", "\n") != "local edit\n" {
		t.Errorf("the stash lost the edit: %q", out)
	}
}

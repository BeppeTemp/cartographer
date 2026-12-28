package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func repoWithCommit(t *testing.T) string {
	t.Helper()
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Commit(dir, "first", "User", "user@example.com"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRemoveStaleIndexLock_RemovesTheLeftoverAndReportsItsAge(t *testing.T) {
	dir := repoWithCommit(t)
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	path, age, err := RemoveStaleIndexLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(path) != filepath.Clean(lock) || age < 0 {
		t.Fatalf("removed %q (age %s), want %q", path, age, lock)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("the lock is still there: %v", err)
	}
	if path, _, err := RemoveStaleIndexLock(dir); path != "" || err != nil {
		t.Fatalf("with no lock: %q, %v", path, err)
	}
}

// A linked worktree has a `.git` file: the lock to clear is in the git dir it names.
func TestRemoveStaleIndexLock_ResolvesALinkedWorktreesGitDir(t *testing.T) {
	main := repoWithCommit(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := runGit(main, "worktree", "add", "-q", "-b", "side", wt); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	if fi, err := os.Lstat(filepath.Join(wt, ".git")); err != nil || fi.IsDir() {
		t.Fatalf("the worktree's .git should be a file: %v", err)
	}
	out, err := runGit(wt, "rev-parse", "--git-path", "index.lock")
	if err != nil {
		t.Fatal(err)
	}
	lock := strings.TrimSpace(out)
	if !filepath.IsAbs(lock) {
		lock = filepath.Join(wt, lock)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	mainLock := filepath.Join(main, ".git", "index.lock")
	if err := os.WriteFile(mainLock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	path, _, err := RemoveStaleIndexLock(wt)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(path) != filepath.Clean(lock) {
		t.Fatalf("removed %q, want the worktree's %q", path, lock)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("the worktree's lock is still there: %v", err)
	}
	if _, err := os.Lstat(mainLock); err != nil {
		t.Fatalf("the main clone's lock was touched: %v", err)
	}
}

// A folder inside a larger repository is not a repository of its own: the lock of the
// enclosing one is not ours to clear.
func TestRemoveStaleIndexLock_LeavesTheLockOfAnEnclosingRepository(t *testing.T) {
	outer := repoWithCommit(t)
	inner := filepath.Join(outer, "kb")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(outer, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if path, _, err := RemoveStaleIndexLock(inner); path != "" || err != nil {
		t.Fatalf("cleared %q (%v) from inside a larger repository", path, err)
	}
	if _, err := os.Lstat(lock); err != nil {
		t.Fatalf("the enclosing repository's lock was removed: %v", err)
	}
}

// Each staging command that git refuses on the lock says which file and when to remove it.
func TestIndexLockHint_NamedOnTheStagingCommands(t *testing.T) {
	dir := repoWithCommit(t)
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.md"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errs := map[string]error{
		"Commit":     Commit(dir, "second", "User", "user@example.com"),
		"AddPath":    AddPath(dir, "b.md"),
		"Untrack":    Untrack(dir, "a.md"),
		"ResetPaths": ResetPaths(dir, "a.md"),
	}
	for name, err := range errs {
		if err == nil {
			t.Errorf("%s succeeded with an index.lock", name)
			continue
		}
		msg := filepath.ToSlash(err.Error())
		if !namesLock(msg, lock) || !strings.Contains(msg, "if no git process runs in") {
			t.Errorf("%s: the error does not name the lock and the remedy:\n%v", name, err)
		}
	}
}

func TestIndexLockHint_IgnoresOtherFailures(t *testing.T) {
	if h := indexLockHint("d", "fatal: pathspec 'x' did not match any files\n"); h != "" {
		t.Fatalf("hint for an unrelated failure: %q", h)
	}
}

// The other index-touching wrappers say the same: which file, and when to remove it.
func TestIndexLockHint_NamedOnTheOtherIndexWrappers(t *testing.T) {
	dir := repoWithCommit(t)
	ident := []string{"GIT_AUTHOR_NAME=User", "GIT_AUTHOR_EMAIL=user@example.com", "GIT_COMMITTER_NAME=User", "GIT_COMMITTER_EMAIL=user@example.com"}
	git := func(args ...string) {
		t.Helper()
		if out, err := runGitEnv(dir, ident, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// A side branch one commit ahead (to merge), a commit to revert, a stash to pop.
	git("checkout", "-q", "-b", "side")
	if err := os.WriteFile(filepath.Join(dir, "side.md"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "side.md")
	git("commit", "-q", "-m", "side")
	sideSHA, err := HeadSHA(dir)
	if err != nil {
		t.Fatal(err)
	}
	git("checkout", "-q", "-")
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("a changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("stash", "push", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("a again\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.md"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, mergeErr := MergeNoCommitNoFFEnv(dir, "side", ident...)
	errs := map[string]error{
		"StageExecutable":      StageExecutable(dir, "b.md"),
		"RevertNoCommit":       RevertNoCommit(dir, sideSHA, ident...),
		"ResetHardTo":          ResetHardTo(dir, "HEAD", ident...),
		"DiscardChanges":       DiscardChanges(dir),
		"MergeNoCommitNoFFEnv": mergeErr,
		"StashPushEnv":         StashPushEnv(dir, ident...),
		"StashPushAllEnv":      StashPushAllEnv(dir, ident...),
		"StashPop":             StashPop(dir),
	}
	for name, err := range errs {
		if err == nil {
			t.Errorf("%s succeeded with an index.lock", name)
			continue
		}
		msg := filepath.ToSlash(err.Error())
		if !namesLock(msg, lock) || !strings.Contains(msg, "if no git process runs in") {
			t.Errorf("%s: the error does not name the lock and the remedy:\n%v", name, err)
		}
	}
}

// remoteAhead returns a clone of a bare remote one local commit ahead of a fetched
// upstream that moved on by one commit: the rebase has real work to do.
func remoteAhead(t *testing.T) (clone string) {
	t.Helper()
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	base := t.TempDir()
	bare := filepath.Join(base, "remote.git")
	ident := []string{"GIT_AUTHOR_NAME=User", "GIT_AUTHOR_EMAIL=user@example.com", "GIT_COMMITTER_NAME=User", "GIT_COMMITTER_EMAIL=user@example.com"}
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := runGitEnv(dir, ident, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git(base, "init", "-q", "--bare", "-b", "main", bare)
	seed := filepath.Join(base, "seed")
	clone = filepath.Join(base, "clone")
	git(base, "clone", "-q", bare, seed)
	git(seed, "checkout", "-q", "-B", "main")
	put := func(dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", name)
		git(dir, "commit", "-q", "-m", name)
	}
	put(seed, "seed.md")
	git(seed, "push", "-q", "origin", "main")
	git(base, "clone", "-q", bare, clone)
	put(clone, "local.md")
	put(seed, "upstream.md")
	git(seed, "push", "-q", "origin", "main")
	git(clone, "fetch", "-q", "origin")
	return clone
}

// git words a refused lock "error: could not detach HEAD" and the rebase wrappers
// took that for a conflict with no files: they name the lock instead, and leave the
// local commit where it was.
func TestIndexLockHint_NamedOnTheRebaseWrappers(t *testing.T) {
	for name, run := range map[string]func(dir string) error{
		"RebaseOntoAutostash": func(dir string) error { return RebaseOntoAutostash(dir, "origin", "main") },
		"PullRebaseAutostash": func(dir string) error { return PullRebaseAutostash(dir, "origin", "main") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := remoteAhead(t)
			before, _ := HeadSHA(dir)
			lock := filepath.Join(dir, ".git", "index.lock")
			if err := os.WriteFile(lock, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			err := run(dir)
			if err == nil {
				t.Fatal("the rebase succeeded with an index.lock")
			}
			var rce *RebaseConflictError
			if errors.As(err, &rce) || errors.Is(err, ErrRebaseConflict) {
				t.Fatalf("a leftover lock was reported as a conflict: %v", err)
			}
			msg := filepath.ToSlash(err.Error())
			if !namesLock(msg, lock) || !strings.Contains(msg, "if no git process runs in") {
				t.Errorf("the error does not name the lock and the remedy:\n%v", err)
			}
			if _, err := os.Lstat(lock); err != nil {
				t.Errorf("the lock was removed: %v", err)
			}
			if after, _ := HeadSHA(dir); after != before {
				t.Errorf("HEAD moved from %s to %s", before, after)
			}
			if _, ok := RebaseInProgress(dir); ok {
				t.Error("a rebase state was left behind")
			}
		})
	}
}

// A `.git` that is not a repository (empty) lets git walk up to the enclosing one:
// that repository's lock is not ours to clear.
func TestRemoveStaleIndexLock_LeavesTheLockWhenDotGitIsBogus(t *testing.T) {
	outer := repoWithCommit(t)
	inner := filepath.Join(outer, "kb")
	if err := os.MkdirAll(filepath.Join(inner, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(outer, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if path, _, err := RemoveStaleIndexLock(inner); path != "" || err != nil {
		t.Fatalf("cleared %q (%v) through an empty .git", path, err)
	}
	if _, err := os.Lstat(lock); err != nil {
		t.Fatalf("the enclosing repository's lock was removed: %v", err)
	}
}

// stopOnConflict leaves a rebase stopped on a conflict in dir (a clone from
// remoteAhead, or a linked worktree of one), the state a rebase that replayed
// commits and then failed leaves behind.
func stopOnConflict(t *testing.T, dir, tag string) {
	t.Helper()
	ident := []string{"GIT_AUTHOR_NAME=User", "GIT_AUTHOR_EMAIL=user@example.com", "GIT_COMMITTER_NAME=User", "GIT_COMMITTER_EMAIL=user@example.com"}
	git := func(args ...string) string {
		t.Helper()
		out, err := runGitEnv(dir, ident, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "seed.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		git("commit", "-q", "-am", content)
	}
	orig := strings.TrimSpace(git("rev-parse", "--abbrev-ref", "HEAD"))
	write("left\n")
	git("checkout", "-q", "-b", "other-"+tag, "origin/main")
	write("right\n")
	git("checkout", "-q", orig)
	if out, err := runGitEnv(dir, ident, "rebase", "other-"+tag); err == nil {
		t.Fatalf("the rebase did not stop on a conflict:\n%s", out)
	}
	if _, ok := RebaseInProgress(dir); !ok {
		t.Fatal("no rebase state after a conflicting rebase")
	}
}

// When git replayed commits and then met the lock, `rebase --abort` fails on the
// lock too: the error must say a rebase is left and how to end it.
func TestAbortRebaseIfStarted_NamesARebaseThatCannotBeAborted(t *testing.T) {
	dir := remoteAhead(t)
	stopOnConflict(t, dir, "a")
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	hint := abortRebaseIfStarted(dir)
	if !strings.Contains(hint, "rebase --abort") || !strings.Contains(hint, dir) {
		t.Fatalf("the hint does not say how to end the rebase: %q", hint)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if hint := abortRebaseIfStarted(dir); hint != "" {
		t.Errorf("the abort succeeded but the hint is %q", hint)
	}
	if _, ok := RebaseInProgress(dir); ok {
		t.Error("the rebase is still in progress after the abort")
	}
}

// In a linked worktree `.git` is a file: the rebase state lives in the worktree's
// own git dir, and RebaseInProgress / RebaseStateDir must find it there.
func TestRebaseInProgress_LinkedWorktree(t *testing.T) {
	main := remoteAhead(t)
	wt := filepath.Join(t.TempDir(), "wt")
	ident := []string{"GIT_AUTHOR_NAME=User", "GIT_AUTHOR_EMAIL=user@example.com", "GIT_COMMITTER_NAME=User", "GIT_COMMITTER_EMAIL=user@example.com"}
	if out, err := runGitEnv(main, ident, "worktree", "add", "-q", "-b", "wt-branch", wt, "main"); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	if _, ok := RebaseInProgress(wt); ok {
		t.Fatal("a fresh worktree reports a rebase")
	}
	stopOnConflict(t, wt, "wt")
	if _, ok := RebaseInProgress(main); ok {
		t.Error("the main clone reports the worktree's rebase")
	}
	dir := RebaseStateDir(wt)
	if dir == "" || !strings.HasPrefix(filepath.Base(dir), "rebase-") {
		t.Errorf("RebaseStateDir = %q", dir)
	}
}

// A folder with no `.git` of its own, or a bogus empty one, inside a repository
// that is mid-rebase is not itself in a rebase: git's upward discovery must not
// leak the enclosing repository's state into it.
func TestRebaseInProgress_IgnoresEnclosingRepo(t *testing.T) {
	outer := remoteAhead(t)
	stopOnConflict(t, outer, "outer")
	bogus := filepath.Join(outer, "kb")
	if err := os.MkdirAll(filepath.Join(bogus, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(outer, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{bogus, plain} {
		if kind, ok := RebaseInProgress(d); ok {
			t.Errorf("%s reports the enclosing repository's rebase (%q)", d, kind)
		}
		if got := RebaseStateDir(d); got != "" {
			t.Errorf("%s: RebaseStateDir = %q", d, got)
		}
	}
	if _, ok := RebaseInProgress(outer); !ok {
		t.Error("the repository itself lost its rebase")
	}
}

// Looking for a rebase in an ordinary clone starts no git process: it runs on
// every SyncIn and SyncOut.
func TestRebaseInProgress_SpawnsNoGit(t *testing.T) {
	dir := repoWithCommit(t)
	before := RunCount()
	if _, ok := RebaseInProgress(dir); ok {
		t.Fatal("a fresh clone reports a rebase")
	}
	_ = RebaseStateDir(dir)
	if n := RunCount() - before; n != 0 {
		t.Errorf("RebaseInProgress/RebaseStateDir started %d git processes", n)
	}
}

func TestShellQuote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX quoting")
	}
	for in, want := range map[string]string{
		"/tmp/kb":    "/tmp/kb",
		"/tmp/my kb": "'/tmp/my kb'",
		"/tmp/it's":  `'/tmp/it'\''s'`,
		"":           "''",
	} {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPasteableOn(t *testing.T) {
	for _, s := range []string{`a"b`, "a$b", "a`b", "a%b", "a\u201cb", "a\u201db", "a\u201eb"} {
		if pasteableOn("windows", s) {
			t.Errorf("pasteableOn(windows, %q) = true", s)
		}
		if !pasteableOn("linux", s) {
			t.Errorf("pasteableOn(linux, %q) = false", s)
		}
	}
	if !pasteableOn("windows", "feature/a;b") {
		t.Error("pasteableOn(windows, feature/a;b) = false")
	}
}

// The command the hint prints must paste as one command when the path has a space.
func TestAbortRebaseIfStarted_QuotesThePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX quoting")
	}
	main := remoteAhead(t)
	wt := filepath.Join(t.TempDir(), "my wt")
	ident := []string{"GIT_AUTHOR_NAME=User", "GIT_AUTHOR_EMAIL=user@example.com", "GIT_COMMITTER_NAME=User", "GIT_COMMITTER_EMAIL=user@example.com"}
	if out, err := runGitEnv(main, ident, "worktree", "add", "-q", "-b", "wt-branch", wt, "main"); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	stopOnConflict(t, wt, "wt")
	lock := indexLockPath(wt, nil)
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	hint := abortRebaseIfStarted(wt)
	if want := "git -C '" + wt + "' rebase --abort"; !strings.Contains(hint, want) {
		t.Errorf("hint %q lacks %q", hint, want)
	}
}

// namesLock reports whether msg names the lock file. git prints the path with
// forward slashes and, on Windows, spells it in the long form (runneradmin) where
// t.TempDir() gives the 8.3 short one (RUNNER~1): the lock is also tried resolved,
// which expands the short names.
func namesLock(msg, lock string) bool {
	msg = filepath.ToSlash(msg)
	if strings.Contains(msg, filepath.ToSlash(lock)) {
		return true
	}
	real, err := filepath.EvalSymlinks(lock)
	return err == nil && strings.Contains(msg, filepath.ToSlash(real))
}

// RestoreWithoutIndex puts the tree back to HEAD while a foreign index.lock
// refuses the reset (#2190): a modified and a deleted tracked file come back,
// an untracked one and its emptied folder go.
func TestRestoreWithoutIndex_RestoresTheTreeUnderALock(t *testing.T) {
	dir := repoWithCommit(t)
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "new", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new", "sub", "x.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "index.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RestoreWithoutIndex(dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.md")); string(b) != "a\n" {
		t.Fatalf("a.md = %q, want HEAD's content", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); !os.IsNotExist(err) {
		t.Fatalf("the untracked folder is still there (%v)", err)
	}
	if err := os.Remove(filepath.Join(dir, "a.md")); err != nil {
		t.Fatal(err)
	}
	if err := RestoreWithoutIndex(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.md")); err != nil {
		t.Fatalf("the deleted file did not come back: %v", err)
	}
}

// RestorePaths takes exactly the given paths back to HEAD, staged ones
// included, and leaves another dirty path alone; a held lock makes it refuse
// without touching anything (#2241).
func TestRestorePaths_RestoresOnlyTheGivenPathsAndNeedsTheLockFree(t *testing.T) {
	dir := repoWithCommit(t)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.md", "changed\n")
	write("new.md", "n\n")
	write("other.md", "keep\n")
	if _, err := runGit(dir, "add", "a.md", "new.md"); err != nil {
		t.Fatal(err)
	}
	paths, err := DirtyPaths(dir)
	if err != nil || len(paths) != 3 {
		t.Fatalf("DirtyPaths = %v, %v", paths, err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	write(filepath.Join(".git", "index.lock"), "")
	if err := RestorePaths(dir, []string{"a.md", "new.md"}); err == nil {
		t.Fatal("RestorePaths ran under a held lock")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.md")); string(b) != "changed\n" {
		t.Fatalf("a refused restore touched a.md: %q", b)
	}
	os.Remove(lock)
	if err := RestorePaths(dir, []string{"a.md", "new.md"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.md")); string(b) != "a\n" {
		t.Fatalf("a.md = %q, want HEAD's content", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.md")); !os.IsNotExist(err) {
		t.Fatalf("new.md is still there (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other.md")); err != nil {
		t.Fatalf("other.md was touched: %v", err)
	}
	if out, _ := runGit(dir, "status", "--porcelain"); strings.TrimSpace(out) != "?? other.md" {
		t.Fatalf("status = %q", out)
	}
}

// A restore gives back HEAD's bytes under core.autocrlf=true, the Git for
// Windows default, as the stash round trip does (noEOL): the KB's files are LF.
func TestRestorePaths_KeepsLFUnderAutocrlf(t *testing.T) {
	dir := repoWithCommit(t)
	mustGit(t, dir, "config", "core.autocrlf", "true")
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RestorePaths(dir, []string{"a.md"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.md")); string(b) != "a\n" {
		t.Fatalf("a.md = %q, want HEAD's bytes", b)
	}
}

// A discard gives back HEAD's bytes under core.autocrlf=true: a dry run's
// restore must leave the server's LF files byte for byte as they were.
func TestDiscardChanges_KeepsLFUnderAutocrlf(t *testing.T) {
	dir := repoWithCommit(t)
	mustGit(t, dir, "config", "core.autocrlf", "true")
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := DiscardChanges(dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.md")); string(b) != "a\n" {
		t.Fatalf("a.md = %q, want HEAD's bytes", b)
	}
}

// A foreign index.lock that clears while the add waits does not fail the commit;
// one that stays gives the usual error naming the lock (#2776).
func TestCommit_WaitsForAForeignIndexLockToClear(t *testing.T) {
	dir := repoWithCommit(t)
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.md"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWait, oldPoll := IndexLockWait, IndexLockPoll
	t.Cleanup(func() {
		WhileWaitingForIndexLock = nil
		IndexLockWait, IndexLockPoll = oldWait, oldPoll
	})
	IndexLockPoll = time.Millisecond
	IndexLockWait = time.Minute
	pauses := 0
	WhileWaitingForIndexLock = func() {
		if pauses++; pauses == 3 {
			if err := os.Remove(lock); err != nil {
				t.Error(err)
			}
		}
	}
	if err := Commit(dir, "second", "User", "user@example.com"); err != nil {
		t.Fatalf("the commit failed on a lock that cleared: %v", err)
	}
	if pauses < 3 {
		t.Fatalf("the add never waited (%d pauses)", pauses)
	}

	// A lock that stays: the wait ends and the error is the usual one.
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.md"), []byte("c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	WhileWaitingForIndexLock = nil
	IndexLockWait = 20 * time.Millisecond
	err := Commit(dir, "third", "User", "user@example.com")
	if err == nil || !namesLock(filepath.ToSlash(err.Error()), lock) {
		t.Fatalf("want the lock error, got %v", err)
	}
}

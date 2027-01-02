package gitx

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Tests that count git processes are not parallel: RunCount is one per process.

func memoCommit(t *testing.T, dir, msg string) {
	t.Helper()
	mustGit(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", msg)
}

// memoRepo is a repository with one commit, remembered. With a remote it has
// fetched it; knownDefault says whether the remote's default branch is known.
func memoRepo(t *testing.T, remote, knownDefault bool) string {
	t.Helper()
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q", "-b", "main")
	memoCommit(t, dir, "one")
	if remote {
		bare := t.TempDir()
		mustGit(t, bare, "clone", "-q", "--bare", dir, ".")
		mustGit(t, dir, "remote", "add", "origin", bare)
		mustGit(t, dir, "fetch", "-q", "origin")
		if knownDefault {
			mustGit(t, dir, "remote", "set-head", "origin", "main")
		}
	}
	Remember(dir)
	t.Cleanup(func() { Forget(dir) })
	return dir
}

func gitRuns(f func()) int64 {
	before := RunCount()
	f()
	return RunCount() - before
}

// AC-git-answers-remembered-1
func TestMemoAsksOnce(t *testing.T) {
	for name, c := range map[string]struct{ remote, known bool }{
		"with a remote": {true, true}, "without": {false, false}, "default unknown": {true, false},
	} {
		dir := memoRepo(t, c.remote, c.known)
		ask := func() {
			IsRepo(dir)
			_, _ = RemoteURL(dir, "origin")
			_, _, _ = RemoteURLIfConfigured(dir, "origin")
			_, _ = HeadSHA(dir)
			_, _ = HeadSHAAt(dir, "HEAD")
			if c.remote {
				_, _ = HeadSHAAt(dir, "refs/remotes/origin/main")
			}
			RemoteBranchExists(dir, "origin", "main")
			HeadUnborn(dir)
			_, _, _ = RemoteHeadBranchErr(dir, "origin")
			_, _, _, _ = AheadBehind(dir, "origin", "main")
			_, _, _ = AheadCount(dir, "origin", "main")
			_, _ = Branch(dir)
		}
		ask()
		if n := gitRuns(ask); n != 0 {
			t.Errorf("%s: %d git runs the second time, want 0", name, n)
		}
	}
}

// AC-git-answers-remembered-2
func TestMemoSeesChangesMadeByHand(t *testing.T) {
	dir := memoRepo(t, true, true)
	bare := mustGit(t, dir, "remote", "get-url", "origin")
	sha := func() string { s, _ := HeadSHA(dir); return s }
	want := func(step string) {
		t.Helper()
		if got := mustGit(t, dir, "rev-parse", "HEAD"); sha() != got {
			t.Errorf("%s: HeadSHA = %s, want %s", step, sha(), got)
		}
	}
	want("start")
	memoCommit(t, dir, "two")
	want("commit")
	if a, _, _, _ := AheadBehind(dir, "origin", "main"); a != 1 {
		t.Errorf("ahead = %d, want 1", a)
	}
	other := t.TempDir()
	mustGit(t, other, "clone", "-q", bare, ".")
	memoCommit(t, other, "three")
	mustGit(t, other, "push", "-q", "origin", "main")
	mustGit(t, dir, "fetch", "-q", "origin")
	if _, b, _, _ := AheadBehind(dir, "origin", "main"); b != 1 {
		t.Errorf("behind after a fetch = %d, want 1", b)
	}
	mustGit(t, dir, "pack-refs", "--all")
	want("pack-refs")
	mustGit(t, dir, "switch", "-q", "-c", "side")
	if b, _ := Branch(dir); b != "side" {
		t.Errorf("Branch = %q, want side", b)
	}
	mustGit(t, dir, "reset", "-q", "--hard", "HEAD~1")
	want("reset")
	if !RemoteBranchExists(dir, "origin", "main") {
		t.Error("origin/main is missing")
	}
	mustGit(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
	if RemoteBranchExists(dir, "origin", "main") {
		t.Error("a deleted ref still exists")
	}
	_, _ = RemoteURL(dir, "origin")
	mustGit(t, dir, "remote", "set-url", "origin", "https://example.com/b.git")
	if u, _ := RemoteURL(dir, "origin"); u != "https://example.com/b.git" {
		t.Errorf("RemoteURL = %q", u)
	}
	mustGit(t, dir, "remote", "remove", "origin")
	if _, err := RemoteURL(dir, "origin"); err == nil {
		t.Error("RemoteURL after remove: want an error")
	}
}

// AC-git-answers-remembered-3
func TestMemoComparesContentsNotDates(t *testing.T) {
	dir := memoRepo(t, false, false)
	mustGit(t, dir, "remote", "add", "origin", "https://example.com/a.git")
	memoCommit(t, dir, "two")
	rewrite := func(name, old, new string) {
		t.Helper()
		path := filepath.Join(dir, ".git", name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, time.Time{}, info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	first := mustGit(t, dir, "rev-parse", "HEAD~1")
	head, _ := HeadSHA(dir)
	_, _ = RemoteURL(dir, "origin")
	rewrite("config", "a.git", "b.git")
	rewrite(filepath.Join("refs", "heads", "main"), head, first)
	if u, _ := RemoteURL(dir, "origin"); u != "https://example.com/b.git" {
		t.Errorf("RemoteURL = %q", u)
	}
	if got, _ := HeadSHA(dir); got != first {
		t.Errorf("HeadSHA = %s, want %s", got, first)
	}
}

// AC-git-answers-remembered-4
func TestMemoDropsAnAnswerTakenWhileFilesMoved(t *testing.T) {
	for name, ask := range map[string]func(string){
		"HeadSHA": func(d string) { _, _ = HeadSHA(d) },
		"Branch":  func(d string) { _, _ = Branch(d) },
	} {
		dir := memoRepo(t, false, false)
		memoAfterRun = func() {
			mustGit(t, dir, "symbolic-ref", "HEAD", "refs/heads/other")
			mustGit(t, dir, "symbolic-ref", "HEAD", "refs/heads/main")
		}
		ask(dir)
		memoAfterRun = func() {}
		if n := gitRuns(func() { ask(dir) }); n != 1 {
			t.Errorf("%s: %d git runs after the files moved, want 1", name, n)
		}
	}
}

// AC-git-answers-remembered-5
func TestMemoAlwaysAsks(t *testing.T) {
	gitDir := func(d string, name ...string) string {
		return filepath.Join(append([]string{d, ".git"}, name...)...)
	}
	appendTo := func(t *testing.T, path, text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]func(t *testing.T, dir string) string{
		"worktree": func(t *testing.T, dir string) string {
			wt := filepath.Join(t.TempDir(), "wt")
			mustGit(t, dir, "worktree", "add", "-q", wt)
			Remember(wt)
			t.Cleanup(func() { Forget(wt) })
			return wt
		},
		"include": func(t *testing.T, dir string) string {
			appendTo(t, gitDir(dir, "config"), "[include]\n\tpath = extra\n")
			return dir
		},
		"includeIf": func(t *testing.T, dir string) string {
			appendTo(t, gitDir(dir, "config"), "[includeIf \"onbranch:x\"]\n\tpath = extra\n")
			return dir
		},
		"worktreeConfig": func(t *testing.T, dir string) string {
			mustGit(t, dir, "config", "extensions.worktreeConfig", "true")
			return dir
		},
		"symbolic branch": func(t *testing.T, dir string) string {
			mustGit(t, dir, "branch", "other")
			mustGit(t, dir, "symbolic-ref", "refs/heads/main", "refs/heads/other")
			return dir
		},
		"large packed-refs": func(t *testing.T, dir string) string {
			mustGit(t, dir, "pack-refs", "--all")
			appendTo(t, gitDir(dir, "packed-refs"), "# "+strings.Repeat("x", memoFileMax)+"\n")
			return dir
		},
		"unreadable file": func(t *testing.T, dir string) string {
			path := gitDir(dir, "packed-refs")
			appendTo(t, path, "")
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := os.ReadFile(path); err == nil {
				t.Skip("cannot make a file unreadable here")
			}
			return dir
		},
		"not remembered": func(t *testing.T, dir string) string {
			Forget(dir)
			return dir
		},
		"reftable": func(t *testing.T, _ string) string {
			d := t.TempDir()
			if _, err := runGit(d, "init", "-q", "--ref-format=reftable"); err != nil {
				t.Skip("this git has no reftable")
			}
			memoCommit(t, d, "one")
			Remember(d)
			t.Cleanup(func() { Forget(d) })
			return d
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := setup(t, memoRepo(t, false, false))
			_, _ = HeadSHA(dir)
			if n := gitRuns(func() { _, _ = HeadSHA(dir) }); n != 1 {
				t.Errorf("%d git runs, want 1", n)
			}
		})
	}
}

// AC-git-answers-remembered-6
func TestMemoNeverKeepsAFailure(t *testing.T) {
	dir := memoRepo(t, true, true)
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if _, err := RemoteURL(dir, "origin"); err == nil {
		t.Fatal("git ran with an empty PATH")
	}
	RemoteBranchExists(dir, "origin", "main")
	_, _ = Branch(dir)
	t.Setenv("PATH", path)
	if _, err := RemoteURL(dir, "origin"); err != nil {
		t.Errorf("RemoteURL: %v", err)
	}
	if !RemoteBranchExists(dir, "origin", "main") {
		t.Error("a failure was kept as a missing ref")
	}
	if b, _ := Branch(dir); b != "main" {
		t.Errorf("Branch = %q: a failure was kept as a detached HEAD", b)
	}
}

// AC-git-answers-remembered-7
func TestMemoAnotherRepositoryOnTheSamePath(t *testing.T) {
	for _, forget := range []bool{true, false} {
		root := t.TempDir()
		dir := filepath.Join(root, "kb")
		initAt := func(branch string) {
			t.Helper()
			mustGit(t, root, "init", "-q", "-b", branch, dir)
			memoCommit(t, dir, branch)
		}
		initAt("main")
		Remember(dir)
		_, _ = Branch(dir)
		first, _ := HeadSHA(dir)
		if forget {
			Forget(dir)
		}
		if err := os.Rename(dir, dir+"-old"); err != nil {
			t.Fatal(err)
		}
		initAt("trunk")
		Remember(dir)
		if b, _ := Branch(dir); b != "trunk" {
			t.Errorf("forget %v: Branch = %q", forget, b)
		}
		if got, _ := HeadSHA(dir); got == first {
			t.Errorf("forget %v: the old repository's commit", forget)
		}
		Forget(dir)
	}
}

// AC-git-answers-remembered-9
func TestMemoLeavesOutChecksAndRedaction(t *testing.T) {
	dir := memoRepo(t, true, true)
	for name, f := range map[string]func(){
		"RemotePushURL": func() { _, _ = RemotePushURL(dir, "origin") },
		"CheckRepo":     func() { _, _ = CheckRepo(dir) },
		"redaction":     func() { scrubRepoOutput(dir, "failed: https://user@example.com/x") },
	} {
		f()
		if n := gitRuns(f); n != 1 {
			t.Errorf("%s: %d git runs, want 1", name, n)
		}
	}
}

// AC-git-answers-remembered-10
func TestEveryGitCommandIsCounted(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	build := regexp.MustCompile(`exec\.Command(Context)?\((\w+, )?"git"`)
	var built []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for range build.FindAll(src, -1) {
			built = append(built, f)
		}
	}
	if len(built) != 2 {
		t.Errorf("git commands built in %v: use gitCommand or gitCommandContext, which count them", built)
	}
	dir := memoRepo(t, true, true)
	Forget(dir)
	t.Setenv("GIT_SSH_COMMAND", "ssh") // no probe of core.sshCommand before the fetch
	for name, f := range map[string]func(){
		"IsRepo":        func() { IsRepo(dir) },
		"UnmergedFiles": func() { _, _ = UnmergedFiles(dir) },
		"Fetch":         func() { _ = Fetch(dir, "origin") },
	} {
		if n := gitRuns(f); n != 1 {
			t.Errorf("%s: RunCount moved by %d, want 1", name, n)
		}
	}
}

// The memoised branch follows HEAD, and the remote URL follows the config: a
// branch switch and a changed remote URL are seen on the next call.
func TestMemoFollowsHEADAndConfig(t *testing.T) {
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q", "-b", "main")
	mustGit(t, dir, "remote", "add", "origin", "https://example.com/a.git")

	if b, _ := Branch(dir); b != "main" {
		t.Fatalf("Branch = %q, want main", b)
	}
	if u, _ := RemoteURL(dir, "origin"); u != "https://example.com/a.git" {
		t.Fatalf("RemoteURL = %q", u)
	}
	mustGit(t, dir, "symbolic-ref", "HEAD", "refs/heads/feature-x")
	mustGit(t, dir, "remote", "set-url", "origin", "https://example.com/b.git")
	if b, _ := Branch(dir); b != "feature-x" {
		t.Fatalf("Branch after switch = %q, want feature-x", b)
	}
	if u, _ := RemoteURL(dir, "origin"); u != "https://example.com/b.git" {
		t.Fatalf("RemoteURL after set-url = %q", u)
	}
	mustGit(t, dir, "remote", "remove", "origin")
	if _, err := RemoteURL(dir, "origin"); err == nil {
		t.Fatal("RemoteURL after remove: want an error")
	}
}

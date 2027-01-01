package gitx

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// divergedClone is a clone with two commits of its own, one commit behind its
// fetched remote.
func divergedClone(t *testing.T) (dir, branch string) {
	t.Helper()
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	a, b, branch := setupClones(t)
	commit := func(dir, name string) {
		writeFileT(t, dir, name, name+"\n")
		for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", name}} {
			if out, err := runGit(dir, args...); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
	}
	commit(a, "upstream.txt")
	if out, err := runGit(a, "push", "origin", branch); err != nil {
		t.Fatalf("push: %v: %s", err, out)
	}
	commit(b, "one.txt")
	commit(b, "two.txt")
	if out, err := runGit(b, "fetch", "origin"); err != nil {
		t.Fatalf("fetch: %v: %s", err, out)
	}
	return b, branch
}

// stopRebase leaves the server's rebase open at its first pick, started with
// the flag git records, as a git the server never saw end would.
func stopRebase(t *testing.T, dir, branch string) {
	t.Helper()
	stopRebaseWith(t, dir, branch, rebaseFlag)
}

// stopRebaseOperator leaves the same rebase open at its first pick, started by
// an operator by hand: the same two commits, and no flag, so the state folder
// records none (D-new-own-rebase-flag).
func stopRebaseOperator(t *testing.T, dir, branch string) {
	t.Helper()
	stopRebaseWith(t, dir, branch)
}

func stopRebaseWith(t *testing.T, dir, branch string, extra ...string) {
	t.Helper()
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "prepare-commit-msg"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"-c", "core.hooksPath=" + hooks, "rebase"}, extra...)
	args = append(args, "origin/"+branch)
	_, _ = runGit(dir, args...)
	if kind, _ := RebaseInProgress(dir); kind != RebaseStateNormal {
		t.Fatalf("no rebase left open (kind %q)", kind)
	}
}

func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(RebaseStateDir(dir), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		files[path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// AC-rebase-left-open-4
func TestRebaseOntoAutostash_LeavesNoRebaseOpen(t *testing.T) {
	for _, tc := range []struct{ name, hook, after string }{
		{name: "the second pick fails", hook: `if [ -e .git/picked ]; then exit 1; fi; : > .git/picked`},
		{name: "HEAD.lock", hook: `: > .git/HEAD.lock`, after: `rm -f "$2/.git/HEAD.lock"`},
		{name: "git killed by TERM", hook: `kill -TERM $PPID; sleep 1`},
		{name: "git killed by KILL", hook: `kill -KILL $PPID; sleep 1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, branch := divergedClone(t)
			writeFileT(t, dir, "f.txt", "edited\n")
			head, _ := HeadSHA(dir)
			gitxtest.HookRebase(t, tc.hook, false, tc.after)

			err := RebaseOntoAutostash(dir, "origin", branch)

			if err == nil || errors.Is(err, ErrRebaseConflict) {
				t.Fatalf("err = %v, want a failure that is no conflict", err)
			}
			if kind, open := RebaseInProgress(dir); open {
				t.Fatalf("a rebase is left open (%s): %v", kind, err)
			}
			if _, serr := os.Stat(gitStatePath(dir, rebaseMarker)); !errors.Is(serr, fs.ErrNotExist) {
				t.Errorf("the marker is left: %v", serr)
			}
			if got, _ := Branch(dir); got != branch {
				t.Errorf("branch = %q, want %q", got, branch)
			}
			if got, _ := HeadSHA(dir); got != head {
				t.Errorf("HEAD = %s, want %s", got, head)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "f.txt")); string(b) != "edited\n" {
				t.Errorf("f.txt = %q: the uncommitted edit is gone (%v)", b, err)
			}
			if out, _ := runGit(dir, "stash", "list"); out != "" {
				t.Errorf("a stash entry is left: %s", out)
			}
		})
	}
}

// AC-rebase-left-open-5
func TestRebaseOntoAutostash_NeverTouchesARebaseAlreadyOpen(t *testing.T) {
	dir, branch := divergedClone(t)
	stopRebase(t, dir, branch)
	before := stateFiles(t, dir)

	if err := RebaseOntoAutostash(dir, "origin", branch); err == nil {
		t.Fatal("want a refusal")
	}
	if err := PullRebaseAutostash(dir, "origin", branch); err == nil {
		t.Fatal("pull: want a refusal")
	}
	if !maps.Equal(before, stateFiles(t, dir)) {
		t.Error("the state directory changed")
	}
}

// TestRebaseOntoAutostash_KBInsideALargerRepository is a KB that is a folder of
// a larger repository: the folder has no `.git` of its own, so the rebase state
// lives in the repository's git dir, and the server's rebase, its marker and its
// abort belong there too (D-new-own-rebase-flag).
func TestRebaseOntoAutostash_KBInsideALargerRepository(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	// largerRepo is a repository with a KB folder in it, on a branch the remote
	// and the folder have moved apart: they hold different commits of the same
	// file, so a rebase of the folder conflicts. It returns the folder, the
	// repository, the branch and the folder's local commit.
	largerRepo := func(t *testing.T) (kb, work, branch, head string) {
		t.Helper()
		base := t.TempDir()
		bare := filepath.Join(base, "remote.git")
		if _, err := runGit(base, "init", "--bare", bare); err != nil {
			t.Fatalf("init bare: %v", err)
		}
		work = filepath.Join(base, "work")
		if _, err := runGit(base, "clone", bare, work); err != nil {
			t.Fatalf("clone: %v", err)
		}
		cfgIdentity(t, work)
		kb = filepath.Join(work, "kb")
		if err := os.Mkdir(kb, 0o755); err != nil {
			t.Fatal(err)
		}
		commit := func(content string) {
			writeFileT(t, work, filepath.Join("kb", "page.md"), content)
			for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", "page"}} {
				if out, err := runGit(work, args...); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
		}
		commit("base\n")
		branch, _ = Branch(work)
		if branch == "" {
			t.Fatal("Branch: empty")
		}
		if _, err := runGit(work, "push", "-u", "origin", branch); err != nil {
			t.Fatalf("push: %v", err)
		}
		other := filepath.Join(base, "other")
		if _, err := runGit(base, "clone", bare, other); err != nil {
			t.Fatalf("clone other: %v", err)
		}
		cfgIdentity(t, other)
		writeFileT(t, other, filepath.Join("kb", "page.md"), "remote\n")
		if _, err := runGit(other, "add", "-A"); err != nil {
			t.Fatalf("add: %v", err)
		}
		if _, err := runGit(other, "commit", "-m", "remote"); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if _, err := runGit(other, "push", "origin", branch); err != nil {
			t.Fatalf("push other: %v", err)
		}
		if _, err := runGit(work, "fetch", "origin"); err != nil {
			t.Fatalf("fetch: %v", err)
		}
		commit("local\n")
		head, _ = HeadSHA(kb)
		if head == "" {
			t.Fatal("HeadSHA: empty")
		}
		return kb, work, branch, head
	}
	t.Run("a conflicting sync", func(t *testing.T) {
		// AC-no-lost-data-22
		kb, work, branch, head := largerRepo(t)

		err := RebaseOntoAutostash(kb, "origin", branch)

		var rce *RebaseConflictError
		if !errors.As(err, &rce) {
			t.Fatalf("err = %v, want a conflict error", err)
		}
		if kind, open := RebaseInProgress(work); open {
			t.Fatalf("a rebase is left open in the repository (%s)", kind)
		}
		if got, _ := Branch(kb); got != branch {
			t.Errorf("branch = %q, want %q", got, branch)
		}
		if got, _ := HeadSHA(kb); got != head {
			t.Errorf("HEAD = %s, want the local commit %s", got, head)
		}
		if _, serr := os.Stat(gitStatePath(work, rebaseMarker)); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("the marker is left: %v", serr)
		}
	})
	t.Run("an operator's rebase open in the larger repository", func(t *testing.T) {
		kb, work, branch, _ := largerRepo(t)
		stopRebaseOperator(t, work, branch)
		before := stateFiles(t, work)

		if err := RebaseOntoAutostash(kb, "origin", branch); err == nil {
			t.Fatal("want a refusal")
		}
		if !maps.Equal(before, stateFiles(t, work)) {
			t.Error("the state directory changed")
		}
	})
}

// AC-rebase-left-open-5
func TestAbortOwnRebase(t *testing.T) {
	// marker is the marker of the rebase stopRebase is about to leave open.
	marker := func(t *testing.T, dir, branch string) {
		from, _ := HeadSHA(dir)
		onto, _ := HeadSHAAt(dir, "origin/"+branch)
		writeRebaseMarker(dir, from, onto)
	}
	check := func(t *testing.T, dir string, wantAborted bool) {
		t.Helper()
		var before map[string]string
		if !wantAborted {
			before = stateFiles(t, dir)
		}
		aborted, err := AbortOwnRebase(dir)
		if err != nil || aborted != wantAborted {
			t.Fatalf("AbortOwnRebase = (%v, %v), want %v", aborted, err, wantAborted)
		}
		if _, open := RebaseInProgress(dir); open == wantAborted {
			t.Fatalf("rebase open = %v", open)
		}
		if !wantAborted && !maps.Equal(before, stateFiles(t, dir)) {
			t.Error("the state directory changed")
		}
	}
	t.Run("ours", func(t *testing.T) {
		// AC-no-lost-data-21
		dir, branch := divergedClone(t)
		marker(t, dir, branch)
		stopRebase(t, dir, branch)
		check(t, dir, true)
		if got, _ := Branch(dir); got != branch {
			t.Errorf("branch = %q, want %q", got, branch)
		}
	})
	t.Run("an operator's rebase between the same two commits", func(t *testing.T) {
		// AC-no-lost-data-20
		dir, branch := divergedClone(t)
		marker(t, dir, branch)
		stopRebaseOperator(t, dir, branch)
		check(t, dir, false)
		if _, err := os.Stat(gitStatePath(dir, rebaseMarker)); err != nil {
			t.Errorf("the marker is gone: %v", err)
		}
	})
	t.Run("other commits", func(t *testing.T) {
		dir, branch := divergedClone(t)
		from, _ := HeadSHA(dir)
		writeRebaseMarker(dir, from, from)
		stopRebase(t, dir, branch)
		check(t, dir, false)
	})
	t.Run("no marker", func(t *testing.T) {
		dir, branch := divergedClone(t)
		stopRebase(t, dir, branch)
		check(t, dir, false)
	})
	t.Run("autostash only", func(t *testing.T) {
		dir, branch := divergedClone(t)
		marker(t, dir, branch)
		state := filepath.Join(dir, ".git", "rebase-merge")
		if err := os.Mkdir(state, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFileT(t, state, "autostash", "0000\n")
		check(t, dir, false)
	})
}

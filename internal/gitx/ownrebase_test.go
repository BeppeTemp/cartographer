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

// stopRebase leaves a rebase open at its first pick, as a git the server never
// saw end would.
func stopRebase(t *testing.T, dir, branch string) {
	t.Helper()
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "prepare-commit-msg"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _ = runGit(dir, "-c", "core.hooksPath="+hooks, "rebase", "origin/"+branch)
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
		dir, branch := divergedClone(t)
		marker(t, dir, branch)
		stopRebase(t, dir, branch)
		check(t, dir, true)
		if got, _ := Branch(dir); got != branch {
			t.Errorf("branch = %q, want %q", got, branch)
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

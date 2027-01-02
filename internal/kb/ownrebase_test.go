package kb

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// behindKB is a KB with one unpushed commit whose remote has moved on.
func behindKB(t *testing.T) *KB {
	t.Helper()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := cleanRemoteKB(t)
	parent := t.TempDir()
	other := filepath.Join(parent, "clone")
	gitIn(t, parent, "clone", "-q", bare, other)
	if err := os.WriteFile(filepath.Join(other, "from-remote.md"), []byte("r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, other, "add", "from-remote.md")
	gitIn(t, other, "-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "-m", "remote")
	gitIn(t, other, "push", "-q", "origin", "main")
	writeAndCommit(t, k, "data/local.md")
	return k
}

// stopKBRebase leaves a rebase onto the remote open in k's clone, started the
// way the server's is: with the flag git records as the proof of ownership
// (gitx.RebaseOntoAutostash, D-new-own-rebase-flag).
func stopKBRebase(t *testing.T, k *KB) {
	t.Helper()
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "prepare-commit-msg"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitHere(t, k.Root, "fetch", "-q", "origin")
	cmd := exec.Command("git", "-C", k.Root, "-c", "core.hooksPath="+hooks,
		"-c", "user.name=user", "-c", "user.email=user@example.com", "rebase", "--autostash", "--no-rerere-autoupdate", "origin/main")
	_ = cmd.Run()
	if _, open := gitx.RebaseInProgress(k.Root); !open {
		t.Fatal("no rebase left open")
	}
}

// AC-rebase-left-open-7 (and 4: the sync goes on once the rebase is undone).
func TestSyncOutRecoversFromAFailedRebase(t *testing.T) {
	k := behindKB(t)
	sleep := syncOutSleep
	syncOutSleep = func(time.Duration) {}
	t.Cleanup(func() { syncOutSleep = sleep })
	gitxtest.HookRebase(t, `echo boom-from-the-hook >&2; exit 1`, true, "")

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	logged := make(chan string)
	go func() { b, _ := io.ReadAll(r); logged <- string(b) }()
	saved := os.Stderr
	os.Stderr = w
	err = k.SyncOut()
	os.Stderr = saved
	w.Close()
	out := <-logged

	if err != nil {
		t.Fatalf("SyncOut: %v\n%s", err, out)
	}
	if !strings.Contains(out, "boom-from-the-hook") || strings.Contains(out, "Rebasing (") {
		t.Errorf("the log lacks git's own error, or holds its progress:\n%s", out)
	}
	if got := gitHere(t, k.Root, "rev-list", "--count", "origin/main..HEAD"); got != "0" {
		t.Errorf("unpushed = %s", got)
	}
}

// The stored refusal ends with the rebase, also with commits still to push.
func TestSyncOutRefusalOverAnOpenRebaseEndsWithIt(t *testing.T) {
	k := behindKB(t)
	// The index lock the hook leaves makes the server's abort fail too.
	gitxtest.HookRebase(t, `: > "$(git rev-parse --git-path index.lock)"; echo boom-from-the-hook >&2; exit 1`, true, "")

	err := k.SyncOut()
	var open *ErrRebaseStatePresent
	if !errors.As(err, &open) || !strings.Contains(err.Error(), "boom-from-the-hook") {
		t.Fatalf("SyncOut = %v, want the open rebase and git's error", err)
	}
	if s := k.GitStatusSnapshot(); s.State != "failed" || strings.Contains(s.LastError, "boom-from-the-hook") {
		t.Fatalf("status = %q %q", s.State, s.LastError)
	}
	if err := os.Remove(filepath.Join(k.Root, ".git", "index.lock")); err != nil {
		t.Fatal(err)
	}
	gitHere(t, k.Root, "rebase", "--abort")
	k.MarkPushPending()
	if s := k.GitStatusSnapshot(); s.State != "pending" || s.LastError != "" || s.LastRemedy != "" {
		t.Errorf("after the abort: %q %q %q", s.State, s.LastError, s.LastRemedy)
	}
}

// Git's text of a failed rebase names commits and files: not for the status.
func TestSyncOutKeepsTheRebaseOutputOutOfTheStatus(t *testing.T) {
	k := behindKB(t)
	sleep := syncOutSleep
	syncOutSleep = func(time.Duration) {}
	t.Cleanup(func() { syncOutSleep = sleep })
	gitxtest.HookRebase(t, `echo boom-from-the-hook >&2; exit 1`, false, "")

	if err := k.SyncOut(); err == nil || !strings.Contains(err.Error(), "boom-from-the-hook") {
		t.Fatalf("SyncOut = %v, want git's error", err)
	}
	s := k.GitStatusSnapshot()
	if s.State != "failed" || !strings.Contains(s.LastError, rebaseFailedInLog) || strings.Contains(s.LastError, "boom-from-the-hook") {
		t.Errorf("status = %q %q", s.State, s.LastError)
	}
}

// AC-rebase-left-open-6
func TestMountUndoesTheRebaseOfAKilledServer(t *testing.T) {
	t.Parallel()
	k := behindKB(t)
	from := gitHere(t, k.Root, "rev-parse", "HEAD")
	gitHere(t, k.Root, "fetch", "-q", "origin")
	onto := gitHere(t, k.Root, "rev-parse", "origin/main")
	// What RebaseOntoAutostash writes before it starts.
	if err := os.WriteFile(filepath.Join(k.Root, ".git", "cartographer-rebase"), []byte(from+"\n"+onto+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stopKBRebase(t, k)
	leaveIndexLock(t, k)

	k.RecoverInterruptedGit()

	if _, open := gitx.RebaseInProgress(k.Root); open {
		t.Fatal("the rebase is still open")
	}
	if got := gitHere(t, k.Root, "rev-parse", "HEAD"); got != from || currentBranch(t, k) != "main" {
		t.Fatalf("HEAD = %s on %q, want %s on main", got, currentBranch(t, k), from)
	}
	if err := k.SyncOut(); err != nil {
		t.Fatalf("SyncOut: %v", err)
	}
	if got := gitHere(t, k.Root, "rev-list", "--count", "origin/main..HEAD"); got != "0" {
		t.Errorf("unpushed = %s", got)
	}
}

// AC-rebase-left-open-8, and 5: neither a start nor a sync changes it.
func TestGitStatusSnapshot_ARebaseLeftOpenIsNeverClean(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, k *KB) {
		t.Helper()
		s := k.GitStatusSnapshot()
		if s.State != "failed" || !strings.Contains(s.LastError, "rebase") {
			t.Fatalf("status = %q %q, want failed", s.State, s.LastError)
		}
		if want := "a git rebase was left open in the clone"; !strings.HasPrefix(s.LastRemedy, want) || !strings.HasPrefix(Remedy(s.LastError), want) {
			t.Errorf("remedy = %q", s.LastRemedy)
		}
	}
	t.Run("a rebase", func(t *testing.T) {
		k := behindKB(t)
		stopKBRebase(t, k)
		k.RecoverInterruptedGit()
		if err := k.SyncOut(); err == nil {
			t.Error("SyncOut: want a refusal")
		}
		check(t, k)
		gitHere(t, k.Root, "rebase", "--abort")
		if s := k.GitStatusSnapshot(); s.State != "clean" && s.State != "pending" {
			t.Errorf("after the abort: %q %q", s.State, s.LastError)
		}
	})
	t.Run("only an autostash", func(t *testing.T) {
		k := behindKB(t)
		state := filepath.Join(k.Root, ".git", "rebase-merge")
		if err := os.Mkdir(state, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, "autostash"), []byte("0000\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		check(t, k)
		if err := os.RemoveAll(state); err != nil {
			t.Fatal(err)
		}
		if s := k.GitStatusSnapshot(); s.State != "clean" && s.State != "pending" {
			t.Errorf("after the removal: %q %q", s.State, s.LastError)
		}
	})
}

// AC-rebase-left-open-9
func TestGitStatusSnapshot_TheServersOwnRebaseIsNotAFailure(t *testing.T) {
	t.Parallel()
	k := behindKB(t)
	stopKBRebase(t, k)
	k.ownRebase.Store(true)
	if s := k.GitStatusSnapshot(); s.State == "failed" {
		t.Errorf("status = %q %q", s.State, s.LastError)
	}
}

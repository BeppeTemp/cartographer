package kb

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// addPage commits one page in k without pushing it.
func addPage(t *testing.T, k *KB, path, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(k.Root, path), []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := k.CommitPaths([]string{path}, "write "+path, "Ada", "ada@example.test"); err != nil {
		t.Fatalf("CommitPaths: %v", err)
	}
}

func inClone(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gitHere(t, dir, append([]string{"-c", "user.name=Bo", "-c", "user.email=bo@example.test", "-c", "core.autocrlf=false"}, args...)...)
}

// setupPublished is a synced KB whose remote holds "kept.md" and, in the last
// two commits, a page written and deleted again.
func setupPublished(t *testing.T) (k *KB, bare, branch string) {
	t.Helper()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare = setupKBWithRemote(t)
	k.SetDefaultIdentity("Ada", "ada@example.test")
	branch, _ = gitx.Branch(k.Root)
	gitHere(t, bare, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	addPage(t, k, "kept.md", "kept")
	addPage(t, k, "person.md", "CANARY")
	gitHere(t, k.Root, "rm", "-q", "person.md")
	inClone(t, k.Root, "commit", "-q", "-m", "remove the page")
	if err := k.SyncOut(); err != nil {
		t.Fatalf("SyncOut: %v", err)
	}
	return k, bare, branch
}

// rewrite drops the two commits of the page from a second clone and
// force-pushes; it returns the remote's new tip.
func rewrite(t *testing.T, bare, branch string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "person")
	inClone(t, filepath.Dir(other), "clone", "-q", bare, other)
	inClone(t, other, "reset", "-q", "--hard", "HEAD~2")
	inClone(t, other, "push", "-q", "--force", "origin", branch)
	return gitHere(t, bare, "rev-parse", branch)
}

func assertNoCanary(t *testing.T, dir, rev string) {
	t.Helper()
	if got := gitHere(t, dir, "log", "--oneline", "-SCANARY", rev); got != "" {
		t.Errorf("removed commits are in %s of %s:\n%s", rev, dir, got)
	}
}

func syncIn(t *testing.T, k *KB) error {
	t.Helper()
	return k.WithGitLock(func() error { _, err := k.SyncIn(); return err })
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	old := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(old) })
	return &b
}

// AC-rewritten-remote-1
// AC-rewritten-remote-2
func TestRewrittenRemoteIsFollowedWhenNothingWaits(t *testing.T) {
	// Not parallel: it reads the process log.
	k, bare, branch := setupPublished(t)
	tip := rewrite(t, bare, branch)
	logged := captureLog(t)

	if err := syncIn(t, k); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	if k.RetryPush(time.Now()) {
		t.Error("RetryPush found something to push")
	}
	if got := gitHere(t, bare, "rev-parse", branch); got != tip {
		t.Errorf("the remote moved: %s, want %s", got, tip)
	}
	if n := strings.Count(logged.String(), "2 published commit(s) are gone"); n != 1 {
		t.Errorf("%d lines about the rewrite:\n%s", n, logged)
	}
	addPage(t, k, "after.md", "after")
	if err := k.SyncOut(); err != nil {
		t.Fatalf("SyncOut: %v", err)
	}
	assertNoCanary(t, bare, branch)
	assertNoCanary(t, k.Root, "HEAD")
}

// AC-rewritten-remote-3
// AC-rewritten-remote-4
func TestRewrittenRemoteStopsWithACommitWaiting(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"keep", "drop"} {
		t.Run(way, func(t *testing.T) {
			k, bare, branch := setupPublished(t)
			k.SyncInWindow = time.Hour
			if err := syncIn(t, k); err != nil {
				t.Fatalf("SyncIn: %v", err)
			}
			addPage(t, k, "waiting.md", "waiting")
			tip := rewrite(t, bare, branch)

			err := k.SyncOut()
			var stop *RewrittenHistoryError
			if !errors.As(err, &stop) || stop.Removed != 2 || stop.Waiting != 1 {
				t.Fatalf("SyncOut = %v", err)
			}
			if got := gitHere(t, bare, "rev-parse", branch); got != tip {
				t.Errorf("the remote moved: %s, want %s", got, tip)
			}
			if err := syncIn(t, k); !errors.Is(err, ErrHistoryRewritten) {
				t.Errorf("SyncIn inside the window = %v", err)
			}
			s := k.GitStatusSnapshot()
			if s.State != "degraded" || !strings.Contains(s.LastError, "rebase --onto") || strings.Contains(s.LastErrorNeutral, "git ") || strings.Contains(s.LastErrorNeutral, k.Root) {
				t.Errorf("status = %s %q / %q", s.State, s.LastError, s.LastErrorNeutral)
			}
			if lag, ok := PushLagFrom(s, time.Time{}, false, time.Now(), PushLagThreshold); !ok || strings.Contains(lag.Remedy, k.Root) || strings.Contains(lag.Remedy, "git ") {
				t.Errorf("PushLagFrom = %+v, %v", lag, ok)
			}

			if way == "keep" {
				inClone(t, k.Root, "rebase", "-q", "--onto", "origin/"+branch, stop.Record)
			} else {
				inClone(t, k.Root, "reset", "-q", "--hard", "origin/"+branch)
			}
			if !k.RetryPush(time.Now().Add(2 * time.Hour)) {
				t.Error("RetryPush does not look again")
			}
			if err := syncIn(t, k); err != nil {
				t.Fatalf("SyncIn after the way out: %v", err)
			}
			if err := k.SyncOut(); err != nil {
				t.Fatalf("SyncOut after the way out: %v", err)
			}
			if got := k.GitStatusSnapshot().State; got != "clean" {
				t.Errorf("state = %s", got)
			}
			files := gitHere(t, bare, "ls-tree", "--name-only", branch)
			if strings.Contains(files, "waiting.md") != (way == "keep") {
				t.Errorf("remote files:\n%s", files)
			}
			assertNoCanary(t, bare, branch)
		})
	}
}

// AC-rewritten-remote-5
func TestRewrittenRemoteIsRecognised(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, k *KB, bare, branch string) *KB{
		// SyncOut alone published: no sync in between.
		"after a push": func(_ *testing.T, k *KB, bare, branch string) *KB {
			rewrite(t, bare, branch)
			return k
		},
		"after a reopen": func(t *testing.T, k *KB, bare, branch string) *KB {
			rewrite(t, bare, branch)
			again, err := Open(k.Root)
			if err != nil {
				t.Fatal(err)
			}
			return again
		},
		"on a clone never synced": func(t *testing.T, k *KB, bare, branch string) *KB {
			gitHere(t, k.Root, "update-ref", "-d", k.publication(branch).ref)
			rewrite(t, bare, branch)
			return k
		},
		"after a fetch by hand": func(t *testing.T, k *KB, bare, branch string) *KB {
			rewrite(t, bare, branch)
			gitHere(t, k.Root, "fetch", "-q", "origin")
			return k
		},
	} {
		t.Run(name, func(t *testing.T) {
			k, bare, branch := setupPublished(t)
			k = prepare(t, k, bare, branch)
			if err := syncIn(t, k); err != nil {
				t.Fatalf("SyncIn: %v", err)
			}
			assertNoCanary(t, k.Root, "HEAD")
			assertNoCanary(t, bare, branch)
		})
	}
}

// AC-rewritten-remote-6
func TestRewrittenRemoteKeepsUncommittedEdits(t *testing.T) {
	t.Parallel()
	k, bare, branch := setupPublished(t)
	rewrite(t, bare, branch)
	edit := filepath.Join(k.Root, "kept.md")
	if err := os.WriteFile(edit, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syncIn(t, k); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	if got, _ := os.ReadFile(edit); string(got) != "edited\n" {
		t.Errorf("edit lost: %q", got)
	}
	assertNoCanary(t, k.Root, "HEAD")

	// An edit on a file the rewrite changed: here the one it removes.
	k, bare, branch = setupPublished(t)
	addPage(t, k, "kept.md", "second version")
	if err := k.SyncOut(); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "person")
	inClone(t, filepath.Dir(other), "clone", "-q", bare, other)
	inClone(t, other, "reset", "-q", "--hard", "HEAD~1")
	inClone(t, other, "push", "-q", "--force", "origin", branch)
	edit = filepath.Join(k.Root, "kept.md")
	if err := os.WriteFile(edit, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := gitHere(t, k.Root, "rev-parse", "HEAD")
	var stop *RewrittenHistoryError
	if err := syncIn(t, k); !errors.As(err, &stop) || stop.Reason == "" {
		t.Fatalf("SyncIn = %v", err)
	}
	if got, _ := os.ReadFile(edit); string(got) != "edited\n" || gitHere(t, k.Root, "rev-parse", "HEAD") != head {
		t.Errorf("something moved: %q", got)
	}
}

// AC-rewritten-remote-7
// AC-rewritten-remote-15
func TestOrdinaryDivergenceIsNoRewrite(t *testing.T) {
	// Not parallel: it reads the process log.
	logged := captureLog(t)
	for name, sync := range map[string]func(t *testing.T, k *KB){
		"sync then push": func(t *testing.T, k *KB) {
			if err := syncIn(t, k); err != nil {
				t.Fatal(err)
			}
		},
		"pushed between the sync and the push": func(*testing.T, *KB) {},
		"nothing waiting": func(t *testing.T, k *KB) {
			gitHere(t, k.Root, "reset", "-q", "--hard", "HEAD~1")
			if err := syncIn(t, k); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			k, bare, branch := setupPublished(t)
			addPage(t, k, "mine.md", "mine")
			other := filepath.Join(t.TempDir(), "colleague")
			inClone(t, filepath.Dir(other), "clone", "-q", bare, other)
			inClone(t, other, "commit", "-q", "--allow-empty", "-m", "theirs")
			inClone(t, other, "push", "-q", "origin", branch)
			theirs := gitHere(t, other, "rev-parse", "HEAD")
			sync(t, k)
			if err := k.SyncOut(); err != nil {
				t.Fatalf("SyncOut: %v", err)
			}
			gitHere(t, bare, "merge-base", "--is-ancestor", theirs, branch)
			if got := k.GitStatusSnapshot().State; got != "clean" {
				t.Errorf("state = %s", got)
			}
			if strings.Contains(logged.String(), "rewritten") {
				t.Errorf("a line about a rewrite:\n%s", logged)
			}
		})
	}
}

// AC-rewritten-remote-8
func TestAnotherRemoteIsNoRewrite(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{true, false} {
		k, bare, branch := setupPublished(t)
		next := filepath.Join(t.TempDir(), "next.git")
		if empty {
			inClone(t, filepath.Dir(next), "init", "-q", "--bare", next)
		} else {
			inClone(t, filepath.Dir(next), "clone", "-q", "--bare", bare, next)
		}
		gitHere(t, k.Root, "remote", "set-url", "origin", next)
		if err := syncIn(t, k); err != nil {
			t.Fatalf("empty=%v SyncIn: %v", empty, err)
		}
		addPage(t, k, "after.md", "after")
		if err := k.SyncOut(); err != nil {
			t.Fatalf("empty=%v SyncOut: %v", empty, err)
		}
		if err := syncIn(t, k); err != nil {
			t.Fatalf("empty=%v second SyncIn: %v", empty, err)
		}
		if gitHere(t, next, "rev-parse", branch) != gitHere(t, k.Root, "rev-parse", "HEAD") {
			t.Errorf("empty=%v: not published", empty)
		}
		refs := gitHere(t, k.Root, "for-each-ref", "--format=%(refname)", publishedRefs)
		if refs != k.publication(branch).ref {
			t.Errorf("empty=%v records:\n%s", empty, refs)
		}
	}
}

// AC-rewritten-remote-9
func TestRewrittenRemoteTwoClones(t *testing.T) {
	t.Parallel()
	first, bare, branch := setupPublished(t)
	root := filepath.Join(t.TempDir(), "second")
	inClone(t, filepath.Dir(root), "clone", "-q", bare, root)
	second, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	endPushWorker(t, second)
	second.SetDefaultIdentity("Ada", "ada@example.test")
	if err := syncIn(t, second); err != nil {
		t.Fatal(err)
	}
	addPage(t, second, "waiting.md", "waiting")
	rewrite(t, bare, branch)
	if err := syncIn(t, first); err != nil {
		t.Fatalf("first: %v", err)
	}
	addPage(t, first, "after.md", "after")
	if err := first.SyncOut(); err != nil {
		t.Fatalf("first push: %v", err)
	}
	if err := syncIn(t, second); !errors.Is(err, ErrHistoryRewritten) {
		t.Errorf("second = %v", err)
	}
	if err := second.SyncOut(); !errors.Is(err, ErrHistoryRewritten) {
		t.Errorf("second push = %v", err)
	}
	assertNoCanary(t, bare, branch)
}

// AC-rewritten-remote-11
// AC-rewritten-remote-12
// AC-rewritten-remote-14
func TestDeletedBranchIsNotCreatedAgain(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"sync first, cleaned branch", "within the window, push by hand"} {
		t.Run(way, func(t *testing.T) {
			k, bare, branch := setupPublished(t)
			k.SyncInWindow = time.Hour
			if err := syncIn(t, k); err != nil {
				t.Fatal(err)
			}
			cleaned := gitHere(t, bare, "rev-parse", branch+"~2")
			gitHere(t, bare, "update-ref", "-d", "refs/heads/"+branch)
			byHand := strings.HasPrefix(way, "within")
			if !byHand {
				k.SyncInWindow = 0
				if err := syncIn(t, k); !errors.Is(err, ErrHistoryRewritten) {
					t.Fatalf("SyncIn = %v", err)
				}
			}
			addPage(t, k, "waiting.md", "waiting")
			var stop *RewrittenHistoryError
			if err := k.SyncOut(); !errors.As(err, &stop) || !stop.Gone {
				t.Fatalf("SyncOut = %v", err)
			}
			if got := gitHere(t, bare, "for-each-ref", "refs/heads/"); got != "" {
				t.Fatalf("the branch was created again: %s", got)
			}
			if err := syncIn(t, k); !errors.Is(err, ErrHistoryRewritten) || !strings.Contains(err.Error(), "push origin") {
				t.Errorf("next SyncIn = %v", err)
			}
			if byHand {
				gitHere(t, k.Root, "push", "-q", "origin", branch)
				if err := syncIn(t, k); err != nil {
					t.Fatalf("after the push by hand: %v", err)
				}
				return
			}
			// Created again with a cleaned history: the waiting commit sits on
			// removed ones, so the KB stops until they are sorted out.
			gitHere(t, bare, "update-ref", "refs/heads/"+branch, cleaned)
			if err := syncIn(t, k); !errors.As(err, &stop) || stop.Gone {
				t.Fatalf("after the branch came back: %v", err)
			}
			inClone(t, k.Root, "reset", "-q", "--hard", "origin/"+branch)
			if err := syncIn(t, k); err != nil {
				t.Fatal(err)
			}
			assertNoCanary(t, bare, branch)
		})
	}
}

// A fetch does not prune a deleted branch: the tracking ref still equals HEAD,
// and a failed fetch must not turn the stop into a write on the local base.
func TestGoneBranchStaysStoppedWhenTheFetchFails(t *testing.T) {
	t.Parallel()
	k, bare, branch := setupPublished(t)
	gitHere(t, bare, "update-ref", "-d", "refs/heads/"+branch)
	if err := syncIn(t, k); !errors.Is(err, ErrHistoryRewritten) {
		t.Fatalf("SyncIn = %v", err)
	}
	if err := os.Rename(bare, bare+".away"); err != nil {
		t.Fatal(err)
	}
	if err := syncIn(t, k); !errors.Is(err, ErrHistoryRewritten) {
		t.Errorf("SyncIn with the remote unreachable = %v", err)
	}
	if s := k.GitStatusSnapshot(); !strings.HasPrefix(s.LastError, ErrHistoryRewritten.Error()) {
		t.Errorf("status = %s %q", s.State, s.LastError)
	}
}

// The branch can be named by the remote: a pasted command must not run it.
func TestRewrittenCommandsQuoteTheRecord(t *testing.T) {
	t.Parallel()
	e := &RewrittenHistoryError{Root: "kb", Branch: "a;b", Record: publishedRefs + "0/a;b", Removed: 1, Waiting: 1}
	got := e.Error()
	for _, want := range []string{"log -p " + gitx.ShellQuote(e.Record+"..HEAD"), " " + gitx.ShellQuote(e.Record) + "`"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

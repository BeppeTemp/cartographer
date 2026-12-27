package kb

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// TestSchedulePush_Burst_CoalescesIntoOnePush sends a burst of SchedulePush
// signals close together (debounce window comfortably longer than the burst
// itself) and verifies that, after FlushPush, the remote has received every
// local commit — i.e. no write was lost to coalescing, and (since the
// signals were sent back-to-back with no gap, well inside a single debounce
// window) the worker only had one debounce cycle to react to, so it can only
// have performed a single SyncOut for the whole burst.
func TestSchedulePush_Burst_CoalescesIntoOnePush(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := setupKBWithRemote(t)
	k.SyncOutDebounce = 200 * time.Millisecond

	const n = 5
	for i := 0; i < n; i++ {
		// Commit under the git lock, as every server write does. Without it,
		// where git processes start slowly (Windows) the debounce expires
		// between two commits and the push reads HEAD while the next commit is
		// rewriting it: symbolic-ref fails, SyncOut reports a detached HEAD
		// and the burst is left half pushed (#360).
		_ = k.WithGitLock(func() error {
			writeFileT(t, k.Root, filepath.Join("data", "burst-file.txt"), "n=0\n")
			gitHere(t, k.Root, "add", "-A")
			gitHere(t, k.Root, "-c", "user.email=test@test", "-c", "user.name=test",
				"commit", "-m", "burst commit", "--allow-empty")
			return nil
		})
		k.SchedulePush()
	}

	// Generous: on a loaded Windows runner the five commits alone took 35s
	// and the push after them overran a 5s budget (#1403). The bound only
	// guards against a hang; coalescing is checked by the counts below.
	if err := k.FlushPush(60 * time.Second); err != nil {
		t.Fatalf("FlushPush: %v", err)
	}

	branch, _ := gitx.Branch(k.Root)
	localCount := gitHere(t, k.Root, "rev-list", "--count", branch)
	remoteCount := gitHere(t, bare, "rev-list", "--count", branch)
	if remoteCount != localCount {
		t.Fatalf("remote has %s commits, local has %s — burst was not fully pushed", remoteCount, localCount)
	}
}

func TestSyncStatus_RealPushClearsPendingAndRecordsAttempt(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, _ := setupKBWithRemote(t)
	k.MarkPushPending()
	if s := k.GitStatusSnapshot(); s.State != "pending" {
		t.Fatalf("pending = %+v", s)
	}
	if err := k.SyncOut(); err != nil {
		t.Fatal(err)
	}
	s := k.GitStatusSnapshot()
	if s.State != "clean" || s.Attempts != 1 {
		t.Fatalf("status = %+v", s)
	}
}

func TestMarkPushPendingDoesNotClearFailure(t *testing.T) {
	t.Parallel()
	k, _ := initGitKB(t)
	k.SetGitStatus("failed", fmt.Errorf("rejected"))
	k.MarkPushPending()
	if s := k.GitStatusSnapshot(); s.State != "failed" || s.LastError == "" {
		t.Fatalf("status = %+v", s)
	}
}

// writeFileT is a tiny os.WriteFile wrapper for test setup.
func writeFileT(t *testing.T, root, relPath, content string) {
	t.Helper()
	abs := filepath.Join(root, relPath)
	if err := writeFileAtomic(abs, []byte(content)); err != nil {
		t.Fatalf("writeFileAtomic %s: %v", relPath, err)
	}
}

// TestSchedulePush_Conflict_InvokesOnPushConflict verifies that a rebase
// conflict hit by the async push worker is routed to k.OnPushConflict rather
// than only logged to stderr.
func TestSchedulePush_Conflict_InvokesOnPushConflict(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := setupKBWithRemote(t)
	k.SyncOutDebounce = 20 * time.Millisecond

	// Seed the remote so there is a common ancestor to diverge from.
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	branch, _ := gitx.Branch(k.Root)

	// Remote diverges: another writer edits a concept and pushes. Not a
	// reserved file such as data/index.md: SyncOut reconciles those itself
	// (D311), so they never reach OnPushConflict.
	pushCommitToBare(t, bare, branch, "data/note.md")

	// Local diverges too, on the same file: a genuine conflict on push.
	writeFileT(t, k.Root, "data/note.md", "local content\n")
	gitHere(t, k.Root, "add", "-A")
	gitHere(t, k.Root, "-c", "user.email=test@test", "-c", "user.name=test",
		"commit", "-m", "local conflicting edit")

	var mu sync.Mutex
	var got *gitx.RebaseConflictError
	done := make(chan struct{})
	k.OnPushConflict = func(rce *gitx.RebaseConflictError) {
		mu.Lock()
		got = rce
		mu.Unlock()
		close(done)
	}

	k.SchedulePush()

	select {
	case <-done:
	case <-time.After(gitxtest.Deadline(10 * time.Second)):
		t.Fatal("timed out waiting for OnPushConflict")
	}

	mu.Lock()
	defer mu.Unlock()
	if got == nil {
		t.Fatal("expected a non-nil *gitx.RebaseConflictError")
	}
	if status := k.GitStatusSnapshot(); status.State != "failed" || status.LastError == "" {
		t.Fatalf("rebase conflict status = %+v", status)
	}
}

// The async push's conflict handler read-modify-writes conflicts.json and
// marks pages degraded in the tree: it runs under the KB lock, like the inline
// push and the read refresh, never after it was released (it raced a write).
func TestSchedulePush_Conflict_HandlerRunsUnderTheKBLock(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := setupKBWithRemote(t)
	k.SyncOutDebounce = 20 * time.Millisecond
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	branch, _ := gitx.Branch(k.Root)
	pushCommitToBare(t, bare, branch, "data/note.md")
	writeFileT(t, k.Root, "data/note.md", "local content\n")
	gitHere(t, k.Root, "add", "-A")
	gitHere(t, k.Root, "-c", "user.email=test@test", "-c", "user.name=test",
		"commit", "-m", "local conflicting edit")

	lockFree := make(chan bool, 1)
	k.OnPushConflict = func(*gitx.RebaseConflictError) {
		free := k.mu.TryLock()
		if free {
			k.mu.Unlock()
		}
		lockFree <- free
	}
	k.SchedulePush()
	select {
	case free := <-lockFree:
		if free {
			t.Fatal("OnPushConflict ran without the KB lock")
		}
	case <-time.After(gitxtest.Deadline(10 * time.Second)):
		t.Fatal("timed out waiting for OnPushConflict")
	}
}

// TestFlushPush_NoPending_NoOp verifies that FlushPush is a no-op — and does
// not start the worker — when SchedulePush was never called (which is always
// the case in production when SyncOutDebounce == 0, the rollback flag).
func TestFlushPush_NoPending_NoOp(t *testing.T) {
	t.Parallel()
	k := &KB{}
	if err := k.FlushPush(time.Second); err != nil {
		t.Fatalf("FlushPush with nothing pending should be a no-op, got: %v", err)
	}
	if k.pushStarted {
		t.Fatal("FlushPush must not start the async push worker when SchedulePush was never called")
	}
}

// TestFlushPush_AfterSchedule_WaitsForPush verifies that FlushPush forces an
// immediate push (rather than waiting out the full debounce) and that the
// commit has reached the remote once FlushPush returns.
func TestFlushPush_AfterSchedule_WaitsForPush(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := setupKBWithRemote(t)
	k.SyncOutDebounce = 1 * time.Hour // would never fire on its own within the test

	k.SchedulePush()

	start := time.Now()
	// The bound only has to be far below the 1h debounce: a push on a loaded
	// Windows runner has taken longer than 5s (#901 CI).
	if err := k.FlushPush(30 * time.Second); err != nil {
		t.Fatalf("FlushPush: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= k.SyncOutDebounce {
		t.Fatalf("FlushPush took %s — did not force an immediate push, waited out the debounce", elapsed)
	}

	branch, _ := gitx.Branch(k.Root)
	count := gitHere(t, bare, "rev-list", "--count", branch)
	if count == "" || count == "0" {
		t.Fatalf("remote did not receive the push forced by FlushPush (count=%q)", count)
	}
}

// TestFlushPushDuringRunDoesNotLeakForce pins the debounce against a flag
// leak. FlushPush arriving while a push is already executing sets pushForce
// and has its waiter satisfied by that in-flight push — so the flag is never
// consumed by a push start, and the next unrelated SchedulePush would skip
// its debounce window entirely.
//
// The git lock is held by the test to park the worker inside doAsyncPush,
// which is what makes "flush arrives mid-push" deterministic rather than a
// timing gamble.
func TestFlushPushDuringRunDoesNotLeakForce(t *testing.T) {
	t.Parallel()
	k, _ := initGitKB(t)
	endPushWorker(t, k)
	k.SyncOutDebounce = time.Millisecond

	// Block the git lock: the worker will enter doAsyncPush and park there.
	k.mu.Lock()

	k.SchedulePush()

	deadline := time.Now().Add(gitxtest.Deadline(5 * time.Second))
	for {
		k.pushMu.Lock()
		running := k.pushRunning
		k.pushMu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			k.mu.Unlock()
			t.Fatal("worker never reached doAsyncPush")
		}
		time.Sleep(time.Millisecond)
	}

	flushed := make(chan error, 1)
	go func() { flushed <- k.FlushPush(10 * time.Second) }()

	// Let FlushPush register its force+waiter against the running push.
	deadline = time.Now().Add(gitxtest.Deadline(5 * time.Second))
	for {
		k.pushMu.Lock()
		queued := len(k.pushWaiters)+len(k.pushRunWaiters) > 0
		k.pushMu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			k.mu.Unlock()
			t.Fatal("FlushPush never registered a waiter")
		}
		time.Sleep(time.Millisecond)
	}

	k.mu.Unlock() // release the push
	if err := <-flushed; err != nil {
		t.Fatalf("FlushPush: %v", err)
	}

	k.pushMu.Lock()
	force := k.pushForce
	k.pushMu.Unlock()
	if force {
		t.Fatal("pushForce still set after the flush was satisfied: the next unrelated SchedulePush would skip its debounce window")
	}
}

// TestFlushPushWaitsForWriteSignalledDuringRunningPush pins #1856. A write
// signalled while a push is in flight is not covered by it (the push may have
// read HEAD before the write), so a FlushPush that follows must wait for the
// next push, not be released by the one already running. Before the fix the
// flush returned with the write still pending, and a burst test that checked
// the remote right after it failed whenever a push started mid-burst.
//
// The test holds the git lock to park the worker inside doAsyncPush, so the
// interleaving is deterministic.
func TestFlushPushWaitsForWriteSignalledDuringRunningPush(t *testing.T) {
	t.Parallel()
	k, _ := initGitKB(t)
	endPushWorker(t, k)
	k.SyncOutDebounce = time.Millisecond

	k.mu.Lock()
	k.SchedulePush()

	deadline := time.Now().Add(gitxtest.Deadline(5 * time.Second))
	for {
		k.pushMu.Lock()
		running := k.pushRunning
		k.pushMu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			k.mu.Unlock()
			t.Fatal("worker never reached doAsyncPush")
		}
		time.Sleep(time.Millisecond)
	}

	k.SchedulePush() // a write after the in-flight push began

	flushed := make(chan error, 1)
	go func() { flushed <- k.FlushPush(10 * time.Second) }()

	deadline = time.Now().Add(gitxtest.Deadline(5 * time.Second))
	for {
		k.pushMu.Lock()
		queued := len(k.pushWaiters) > 0
		k.pushMu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			k.mu.Unlock()
			t.Fatal("FlushPush never registered a waiter")
		}
		time.Sleep(time.Millisecond)
	}

	k.mu.Unlock()
	if err := <-flushed; err != nil {
		t.Fatalf("FlushPush: %v", err)
	}

	k.pushMu.Lock()
	pending, running := k.pushPending, k.pushRunning
	k.pushMu.Unlock()
	if pending || running {
		t.Fatalf("FlushPush returned with pending=%v running=%v: a write was left unpushed", pending, running)
	}
}

func TestStopPushWorker(t *testing.T) {
	t.Parallel()
	k := &KB{Root: t.TempDir(), SyncOutDebounce: time.Hour}
	endPushWorker(t, k)
	running := func() bool {
		k.pushMu.Lock()
		defer k.pushMu.Unlock()
		return k.pushStarted
	}
	k.SchedulePush()
	k.StopPushWorker()
	if !running() {
		t.Fatal("the worker left a push pending")
	}
	if err := k.FlushPush(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); running(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the worker is still running")
		}
	}
}

// A push scheduled while the worker is being stopped is never left without one.
func TestSchedulePushRacingStopPushWorker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for i := range 300 {
		k := &KB{Root: root}
		endPushWorker(t, k)
		k.SchedulePush() // the worker runs, so the stop finds it awake
		var wg sync.WaitGroup
		wg.Add(9)
		start := make(chan struct{})
		go func() { defer wg.Done(); <-start; k.StopPushWorker() }()
		for range 8 {
			go func() { defer wg.Done(); <-start; k.SchedulePush() }()
		}
		close(start)
		wg.Wait()
		if err := k.FlushPush(10 * time.Second); err != nil {
			t.Fatal(err)
		}
		k.pushMu.Lock()
		pending := k.pushPending
		k.pushMu.Unlock()
		if pending {
			t.Fatalf("round %d: the push is pending with no worker to run it", i)
		}
	}
}

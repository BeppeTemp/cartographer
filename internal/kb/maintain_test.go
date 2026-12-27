package kb

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// AC-rebase-left-open-3
func TestFlushPushDoesNotWaitForMaintenance(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, _ := setupKBWithRemote(t)
	k.SyncOutDebounce = time.Hour
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	// The run below ignores its context: a test that fails early must still
	// release it, or the StopMaintenance of endPushWorker waits for ever.
	// Registered after that one, so it runs first.
	releaseRun := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseRun)
	k.maintainRepo = func(context.Context, string) error {
		close(started)
		<-release
		close(done)
		return nil
	}

	k.SchedulePush()
	if err := k.FlushPush(gitxtest.Deadline(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(gitxtest.Deadline(30 * time.Second)):
		t.Fatal("maintenance did not run after the push")
	}
	if k.mu.TryLock() {
		k.mu.Unlock()
		t.Error("maintenance runs without the git lock")
	}
	// The maintenance is still held: a flush returns all the same.
	if err := k.FlushPush(gitxtest.Deadline(5 * time.Second)); err != nil {
		t.Error(err)
	}
	releaseRun()
	<-done
	k.StopPushWorker()
}

// AC-push-worker-tests-end-1
func TestPushWorkerEndsWithItsTest(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	var k *KB
	var ended atomic.Bool
	ok := t.Run("schedules a push", func(t *testing.T) {
		k, _ = setupKBWithRemote(t)
		started := make(chan struct{})
		k.maintainRepo = func(ctx context.Context, _ string) error {
			close(started)
			<-ctx.Done()
			ended.Store(true)
			return ctx.Err()
		}
		k.SchedulePush()
		// Return with the run in progress, the case the cleanup is for.
		select {
		case <-started:
		case <-time.After(gitxtest.Deadline(30 * time.Second)):
			t.Fatal("maintenance did not run after the push")
		}
	})
	if !ok {
		return // k may be nil, and the subtest has already said why
	}
	if k.PushWorkerRunning() {
		t.Error("the push worker outlived its test")
	}
	if !ended.Load() {
		t.Error("the maintenance outlived its test")
	}
}

func TestStopMaintenanceEndsTheRunInProgress(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, _ := setupKBWithRemote(t)
	started := make(chan struct{})
	var runs, ended atomic.Int32
	k.maintainRepo = func(ctx context.Context, _ string) error {
		runs.Add(1)
		close(started)
		<-ctx.Done()
		ended.Add(1)
		return ctx.Err()
	}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_ = k.WithGitLock(func() error { k.Maintain(); return nil })
	}()
	<-started

	k.StopMaintenance()
	if ended.Load() != 1 {
		t.Error("StopMaintenance returned before the run ended")
	}
	<-returned
	if !k.maintenanceFailed.IsZero() {
		t.Error("a stopped run was recorded as a failure")
	}
	k.Maintain()
	if n := runs.Load(); n != 1 {
		t.Errorf("runs = %d, want none after StopMaintenance", n)
	}
}

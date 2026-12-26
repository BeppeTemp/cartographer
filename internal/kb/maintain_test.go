package kb

import (
	"context"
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
	close(release)
	<-done
	k.StopPushWorker()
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

package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// This file implements the debounced async push worker (D76/WP4): gitWrap
// schedules a push via SchedulePush instead of calling SyncOut inline on the
// critical path of a write. A single goroutine per KB debounces bursts of
// SchedulePush signals into one SyncOut call, executed under the same
// WithGitLock used by writes (no separate git lock).
//
// All worker bookkeeping (pending/running/force/waiters) lives in plain
// fields guarded by pushMu; pushWake is only ever used to nudge the worker
// goroutine to re-read that state promptly (it carries no information of its
// own). This matters: an earlier revision tried to make pushWake/pushFlush
// channel sends themselves the source of truth, which raced with a Go
// `select` picking either of two simultaneously-ready channels — e.g. a
// SchedulePush() immediately followed by a FlushPush() could have the
// worker observe the flush request before the push signal and no-op. Making
// pushMu-guarded state authoritative and pushWake a pure "recheck now" poke
// avoids that class of race entirely.
//
// The worker is started lazily on first use (ensurePushWorkerLocked) and, unless
// StopPushWorker ends it, runs for the lifetime of the process — parked on a channel
// receive between signals. This is a deliberate, bounded "leak": one
// goroutine per KB that scheduled a push, acceptable because the number of
// KBs a server mounts is small and fixed. With SyncOutDebounce == 0 a write
// does not start it (gitWrap calls SyncOut synchronously — see gitwrap.go),
// but a retry does (RetryPush, pushretry.go). FlushPush is a no-op without
// starting it.

// ensurePushWorkerLocked lazily starts the async push worker goroutine on
// first use. The caller holds pushMu, so the goroutine is started at most once
// per KB (pushStarted rather than sync.Once, so that FlushPush can cheaply
// check "was the worker ever started" without starting it as a side effect).
func (k *KB) ensurePushWorkerLocked() {
	if k.pushStarted {
		return
	}
	if k.pushWake == nil { // kept across a restart: wakePushWorker reads it unlocked
		k.pushWake = make(chan struct{}, 1)
	}
	k.pushStarted = true
	go k.pushWorkerLoop()
}

// wakePushWorker nudges the worker goroutine to re-read its state promptly
// (e.g. because pending/lastSignal/force just changed) instead of waiting
// out a timer or blocking on the next signal. Non-blocking: if a wake is
// already buffered, this is a no-op (the worker hasn't consumed it yet, so
// it will re-check state anyway).
func (k *KB) wakePushWorker() {
	select {
	case k.pushWake <- struct{}{}:
	default:
	}
}

// SchedulePush signals that a push is pending for this KB. It starts the
// worker on first use. Multiple signals received before the worker actually
// pushes are coalesced into a single SyncOut call: every call extends the
// debounce window (pushLastSignal), so a burst of writes close together
// results in exactly one push, issued SyncOutDebounce after the last one.
func (k *KB) SchedulePush() {
	// One hold of pushMu: between the two, a stopped worker would find nothing
	// pending and end, leaving the push with nobody to run it.
	k.pushMu.Lock()
	k.pushPending = true
	k.pushLastSignal = time.Now()
	k.ensurePushWorkerLocked()
	k.pushMu.Unlock()
	k.wakePushWorker()
}

// FlushPush forces immediate execution of any pending or in-flight push and
// waits for it to finish (or for timeout to elapse). It is a no-op — and
// does not start the worker — if the worker was never started (i.e.
// SchedulePush was never called on this KB) or if there is currently nothing
// pending/running.
func (k *KB) FlushPush(timeout time.Duration) error {
	k.pushMu.Lock()
	if !k.pushStarted || (!k.pushPending && !k.pushRunning) {
		k.pushMu.Unlock()
		return nil
	}
	done := make(chan struct{})
	k.pushForce = true
	if k.pushPending {
		// A write is waiting, possibly behind a push already in flight that
		// read HEAD before it: only the next push covers it, so the waiter
		// must not be released by the one running now.
		k.pushWaiters = append(k.pushWaiters, done)
	} else {
		// Only the in-flight push is left, and it already covers every write.
		k.pushRunWaiters = append(k.pushRunWaiters, done)
	}
	k.pushMu.Unlock()
	k.wakePushWorker()

	select {
	case <-done:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("FlushPush: timed out after %s waiting for a pending push", timeout)
	}
}

// StopPushWorker ends the worker once nothing is pending, so it no longer keeps
// an unmounted KB in memory. A later SchedulePush still pushes.
func (k *KB) StopPushWorker() {
	k.pushMu.Lock()
	defer k.pushMu.Unlock()
	k.pushStop = true
	if k.pushStarted {
		k.wakePushWorker()
	}
}

// PushWorkerRunning reports whether the push worker goroutine exists.
func (k *KB) PushWorkerRunning() bool {
	k.pushMu.Lock()
	defer k.pushMu.Unlock()
	return k.pushStarted
}

// pushWorkerLoop is the body of the per-KB async push worker goroutine
// started by ensurePushWorkerLocked. It returns only after StopPushWorker.
func (k *KB) pushWorkerLoop() {
	for {
		k.pushMu.Lock()
		if !k.pushPending {
			if k.pushStop {
				k.pushStarted = false
				k.pushMu.Unlock()
				return
			}
			k.pushMu.Unlock()
			<-k.pushWake
			continue
		}
		force := k.pushForce
		wait := k.SyncOutDebounce - time.Since(k.pushLastSignal)
		k.pushMu.Unlock()

		if !force && wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-k.pushWake:
				if !timer.Stop() {
					<-timer.C
				}
			}
			continue // re-read state from the top: lastSignal/force may have changed
		}

		k.pushMu.Lock()
		k.pushPending = false
		k.pushForce = false
		k.pushRunning = true
		k.pushRunWaiters = append(k.pushRunWaiters, k.pushWaiters...)
		k.pushWaiters = nil
		k.pushMu.Unlock()

		k.doAsyncPush()

		k.pushMu.Lock()
		k.pushRunning = false
		// Clear pushForce here as well as at the start of a push. A FlushPush
		// that arrives *while* the push above is running sets the flag and then
		// has its waiter satisfied by that same push, so the flag is never
		// consumed by a push start — and a stale one makes the next, unrelated
		// SchedulePush skip its debounce window. Any pending write left behind
		// by that window is a later signal than the flush, so debouncing it is
		// the correct behavior, not a lost force.
		// A flush that found a write pending behind this push is still
		// waiting for the next one and keeps its force.
		k.pushForce = len(k.pushWaiters) > 0
		waiters := k.pushRunWaiters
		k.pushRunWaiters = nil
		k.pushMu.Unlock()

		for _, w := range waiters {
			close(w)
		}
		k.maintainAfterPush()
	}
}

// maintainAfterPush runs Maintain under its own hold of the git lock, after the
// waiters of the push were released: a FlushPush (sync_check, unmount,
// shutdown) must not wait for a repack. With another push pending, or the
// worker stopping, it is left to a later push.
func (k *KB) maintainAfterPush() {
	_ = k.WithGitLock(func() error { //nolint:errcheck // inner func always returns nil
		k.pushMu.Lock()
		skip := k.pushPending || k.pushStop
		k.pushMu.Unlock()
		if !skip {
			k.Maintain()
		}
		return nil
	})
}

// maintenanceRetry is how long Maintain stays away after a failure.
const maintenanceRetry = time.Hour

// Maintain runs git's maintenance of the clone, which no git command of the
// server starts by itself (gitx.Maintain). The caller holds the git lock. It
// does nothing while a rebase state is present, and after a failure it logs one
// line and tries again an hour later.
func (k *KB) Maintain() {
	if !gitx.IsRepo(k.Root) || time.Since(k.maintenanceFailed) < maintenanceRetry {
		return
	}
	if _, open := gitx.RebaseInProgress(k.Root); open {
		return
	}
	run := k.maintainRepo
	if run == nil {
		run = gitx.Maintain
	}
	k.maintMu.Lock()
	if k.maintStopped {
		k.maintMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	k.maintCancel, k.maintDone = cancel, done
	k.maintMu.Unlock()
	defer func() {
		cancel()
		close(done)
	}()
	// A run StopMaintenance ended is not a failure.
	if err := run(ctx, k.Root); err != nil && ctx.Err() == nil {
		k.maintenanceFailed = time.Now()
		fmt.Fprintf(os.Stderr, "cartographer: KB %q: git maintenance failed: %v\n", k.logName(), err)
	}
}

// StopMaintenance ends the maintenance in progress, returns once its processes
// are gone and lets no later one start. The shutdown and the unmount call it
// before they flush: nothing may keep writing the object store after the KB's
// git lock is no longer this server's, and the flush must not wait for a repack.
// It takes no git lock, which the run it ends is holding.
func (k *KB) StopMaintenance() {
	k.maintMu.Lock()
	k.maintStopped = true
	cancel, done := k.maintCancel, k.maintDone
	k.maintMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// logName is the name the push worker's log lines carry: the mounted name,
// unset outside a server.
func (k *KB) logName() string {
	if k.AuthName != "" {
		return k.AuthName
	}
	return filepath.Base(k.Root)
}

// doAsyncPush performs the actual SyncOut call under k.WithGitLock (the same
// lock gitWrap holds for SyncIn/handler/CommitOp, guaranteeing serialization
// with writes without any new lock on the git path). Errors are non-fatal:
// a *gitx.RebaseConflictError is routed to k.OnPushConflict if set, still under
// the lock (the handler writes conflicts.json and the degraded markers) (mcpserver
// wires this to the same conflict-registry/degraded handling used for
// synchronous pushes — see tools.go); any other error, and a conflict with no
// OnPushConflict set, is just logged to stderr.
func (k *KB) doAsyncPush() {
	var syncErr error
	var handled bool
	_ = k.WithGitLock(func() error { //nolint:errcheck // inner func always returns nil
		syncErr = k.SyncOut()
		// The conflict handler read-modify-writes conflicts.json and marks the
		// pages degraded in the tree: the same work the inline push and the
		// read refresh do under the lock. Run after the lock was released, it
		// raced a write's patch, was swept into that write's commit or erased
		// by its discard.
		var rce *gitx.RebaseConflictError
		if errors.As(syncErr, &rce) && k.OnPushConflict != nil {
			k.OnPushConflict(rce)
			handled = true
		}
		return nil
	})
	if syncErr == nil || handled {
		return
	}
	name := k.logName()

	var rce *gitx.RebaseConflictError
	if errors.As(syncErr, &rce) {
		fmt.Fprintf(os.Stderr, "cartographer: KB %q: git conflict during async push: %v\n", name, syncErr)
		return
	}
	fmt.Fprintf(os.Stderr, "cartographer: KB %q: async git push failed: %v\n", name, syncErr)
}

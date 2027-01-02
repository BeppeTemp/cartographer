package kb

import (
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// This file pushes the commits left behind by an outage or a stop, without
// waiting for the next write, and says when an earlier failure is over.

// How long RetryPush waits after a push that did not succeed. A refusal (a
// protected branch, a rule, an identity, a credential) is still asked again:
// whoever lifts it does so on the forge, and the server is not told.
const (
	pushRetryAfter        = 2 * time.Minute
	pushRefusedRetryAfter = time.Hour
)

// CommitFailed leads the status error of a write whose commit failed. It is
// no push failure: the changes are uncommitted, so having nothing to push
// does not end it.
const CommitFailed = "commit"

// RetryPush schedules a push of the commits the remote lacks, when one can
// succeed, and reports whether it did. It reads local refs only, never the
// network, and takes no git lock: SyncOut checks again under it.
func (k *KB) RetryPush(now time.Time) bool {
	if _, ok := k.hasRemote(); !ok {
		return false
	}
	k.pushMu.Lock()
	busy := k.pushPending || k.pushRunning
	k.pushMu.Unlock()
	if busy {
		return false
	}
	k.gitStatusMu.RLock()
	s := k.gitStatus
	k.gitStatusMu.RUnlock()
	// Before the wait: the stored failure would come back with the next write
	// (MarkPushPending keeps it).
	if s.State == "failed" {
		branch, _ := gitx.Branch(k.Root)
		if ahead, _, known, err := gitx.AheadBehind(k.Root, "origin", branch); err == nil && known && k.failureIsOver(s, ahead) {
			k.gitStatusMu.Lock()
			if k.gitStatus.LastAttemptAt == s.LastAttemptAt { // not replaced meanwhile
				k.gitStatus = k.gitStatus.withoutFailure()
			}
			k.gitStatusMu.Unlock()
			return false
		}
	}
	if (s.State == "failed" || s.State == "degraded") && s.LastAttemptAt != nil {
		wait := pushRetryAfter
		if s.refused {
			wait = pushRefusedRetryAfter
		}
		if now.Sub(*s.LastAttemptAt) < wait {
			return false
		}
	}
	// A commit failure leaves the changes uncommitted: a push that succeeds
	// would report them clean. The next write commits them and pushes.
	if s.FailedCommit() {
		return false
	}
	// SyncOut judges a stop again, also with nothing left to push.
	if !s.rewritten && !k.NotPushed() && !k.neverPushed() {
		return false
	}
	if conflicts, err := k.ListConflicts(); err != nil || len(conflicts) > 0 {
		return false
	}
	if k.checkRebaseState() != nil {
		return false
	}
	if files, err := gitx.UnmergedFiles(k.Root); err != nil || len(files) > 0 {
		return false
	}
	k.SchedulePush()
	return true
}

// neverPushed reports a born branch with no tracking ref, which NotPushed
// cannot compare: an empty remote, or a configured branch it does not have yet.
// A push that succeeded ends it, also under a refspec that keeps no such ref.
func (k *KB) neverPushed() bool {
	k.gitStatusMu.RLock()
	pushed := !k.lastPushAt.IsZero()
	k.gitStatusMu.RUnlock()
	branch, _ := gitx.Branch(k.Root)
	if pushed || branch == "" || gitx.HeadUnborn(k.Root) {
		return false
	}
	_, known, err := gitx.AheadCount(k.Root, "origin", branch)
	return err == nil && !known
}

// Rewritten reports the stop of a rewritten remote: no retry sends anything.
func (s GitStatus) Rewritten() bool { return s.rewritten }

// FailedCommit reports that the status error is a commit failure, not a push's.
func (s GitStatus) FailedCommit() bool {
	return strings.HasPrefix(s.LastError, CommitFailed+": ")
}

// failureIsOver reports a failed push with nothing left to push, as when
// somebody pushed by hand. Unmerged paths are left out: they fail a push also
// when nothing is ahead.
func (k *KB) failureIsOver(s GitStatus, ahead int) bool {
	if s.State != "failed" || ahead != 0 || s.FailedCommit() {
		return false
	}
	files, err := gitx.UnmergedFiles(k.Root)
	return err == nil && len(files) == 0
}

// withoutFailure is s as clean, with nothing of the failure left.
func (s GitStatus) withoutFailure() GitStatus {
	s.State, s.LastError, s.LastErrorNeutral, s.LastRemedy, s.refused = "clean", "", "", "", false
	s.openRebase, s.rewritten = false, false
	return s
}

package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// processLockTimeout bounds how long a server write waits for the advisory KB
// lock before proceeding without it (D155).
var processLockTimeout = 30 * time.Second

var (
	syncOutMaxAttempts    = 5
	syncOutInitialBackoff = 50 * time.Millisecond
	syncOutSleep          = time.Sleep
)

// ErrRebaseStatePresent reports a rebase state directory in the KB clone. Sync
// refuses rather than letting git fail with a message that names no way out: an
// aborted rebase left a .git/rebase-merge containing only an autostash, and from
// then on every MCP write failed with "there is already a rebase-merge
// directory" until it was removed by hand (D155).
type ErrRebaseStatePresent struct {
	Root string
	Kind string
	Dir  string
}

func (e *ErrRebaseStatePresent) Error() string {
	if e.Kind == gitx.RebaseStateOrphanAutostash {
		return fmt.Sprintf("%s exists but holds no rebase (only an autostash): the KB cannot sync until it is cleared. "+
			"Inspect it with `git -C %s stash list` and `git -C %s log -1 --stat refs/stash`, then remove the directory once you are sure nothing in it is needed",
			e.Dir, gitx.ShellQuote(e.Root), gitx.ShellQuote(e.Root))
	}
	return fmt.Sprintf("a git rebase is in progress in %s: finish it with `git -C %s rebase --continue` or abort it with `git -C %s rebase --abort`, then retry",
		e.Root, gitx.ShellQuote(e.Root), gitx.ShellQuote(e.Root))
}

// ErrMergeInProgress refuses a rebase while a merge is open in the clone, an
// operator's: it would drop MERGE_HEAD, and the merge's commit with it.
var ErrMergeInProgress = errors.New("a merge is in progress in the KB clone")

// ErrBranchDiverged is the sentinel for a KB whose checked-out branch is not its
// canonical branch: the server's `kbs[].branch` override (D1093), else the
// `branch` of the settings.yaml committed on the remote's default branch (D335,
// D903), else the remote's default branch (D264). errors.Is matches every
// *BranchDivergedError.
var ErrBranchDiverged = errors.New("KB branch diverges from the remote default branch")

// Where the canonical branch comes from (GitStatus.BranchSource).
const (
	BranchSourceRemote   = "remote"   // the remote's default branch (D264)
	BranchSourceSettings = "settings" // `branch` of settings.yaml on the default branch (D335, D903)
	BranchSourceServer   = "server"   // `kbs[].branch` of the server file (D1093)
)

// BranchDivergedError refuses a write that would commit or push on a branch
// other than the KB's canonical one: the remote's default branch.
// Pushing it would create or advance a second branch on the remote and fork
// the KB's history there. Merging two histories is an operator decision, so
// the error names both branches and the way out rather than repairing
// anything (D264).
type BranchDivergedError struct {
	Root string
	// Branch is the checked-out branch.
	Branch string
	// Default is the canonical branch; "" when the remote has none
	// Cartographer can determine (see RemoteEmpty).
	Default string
	// RemoteEmpty is true when the remote has no refs at all: the only push
	// allowed then is the first one, which creates gitx.DefaultBranch.
	RemoteEmpty bool
	// Source is where Default comes from (BranchSource*): the server's
	// override, the `branch` setting of the settings.yaml on the remote's
	// default branch (D335, D903) or the remote's HEAD. "" reads as the remote.
	Source string
	// Reason is why the clone was not switched to Default by itself (D1093):
	// what stands in the way. "" when no switch was tried.
	Reason string
}

func (e *BranchDivergedError) Error() string {
	var msg string
	switch {
	case e.Source == BranchSourceServer:
		msg = fmt.Sprintf("%s: %s is checked out on branch %q but `kbs[].branch` of the server file is %q, so writes are refused to keep the KB from forking on the remote. "+
			"Check out %q in %s%s, or change or remove `kbs[].branch` in the server file, then restart the server",
			ErrBranchDiverged, e.Root, e.Branch, e.Default, e.Default, e.Root, e.checkoutHint())
	case e.Source == BranchSourceSettings:
		msg = fmt.Sprintf("%s: %s is checked out on branch %q but the KB's configured branch (`branch` in settings.yaml on the remote's default branch) is %q, so writes are refused to keep the KB from forking on the remote. "+
			"Check out %q in %s%s, or change `branch` on the default branch, then restart the server",
			ErrBranchDiverged, e.Root, e.Branch, e.Default, e.Default, e.Root, e.checkoutHint())
	case e.Default != "":
		msg = fmt.Sprintf("%s: %s is checked out on branch %q but the remote's default branch is %q, so writes are refused to keep the KB from forking on the remote. "+
			"Merge %q into %q on the remote, or check out %q in %s, then restart the server",
			ErrBranchDiverged, e.Root, e.Branch, e.Default, e.Branch, e.Default, e.Default, e.Root)
	case e.RemoteEmpty:
		msg = fmt.Sprintf("%s: the remote is empty and %s is checked out on branch %q; the first push of a KB only creates %q, or `kbs[].branch` of the server file when it is set. "+
			"Rename the branch with `git -C %s branch -m %s`, then restart the server",
			ErrBranchDiverged, e.Root, e.Branch, gitx.DefaultBranch, gitx.ShellQuote(e.Root), gitx.ShellQuote(gitx.DefaultBranch))
	default:
		msg = fmt.Sprintf("%s: %s is checked out on branch %q, which the remote does not have, and the remote names no default branch; Cartographer never creates a branch on the remote. "+
			"Set the remote's default branch (HEAD) to the KB's branch, or check out that branch in %s, then restart the server",
			ErrBranchDiverged, e.Root, e.Branch, e.Root)
	}
	if e.Reason != "" {
		msg += ". The clone was not switched by itself: " + e.Reason
	}
	return msg
}

// checkoutHint is the commands that check out Default, "" when its name cannot
// be part of one.
func (e *BranchDivergedError) checkoutHint() string {
	if !gitx.Pasteable(e.Default) {
		return ""
	}
	branch := gitx.ShellQuote(e.Default)
	return fmt.Sprintf(" (`git -C %s checkout %s`, or `checkout -b %s` if it does not exist locally)",
		gitx.ShellQuote(e.Root), branch, branch)
}

// Is makes errors.Is(err, ErrBranchDiverged) hold.
func (e *BranchDivergedError) Is(target error) bool { return target == ErrBranchDiverged }

// canonicalBranch is the remote's default branch, given what it advertises: its
// HEAD; when the remote's HEAD names no
// existing branch (a self-hosted bare repository initialised with "master"
// and pushed "main"), gitx.DefaultBranch if the remote has it; otherwise ""
// (unknown: the check is skipped, and SyncOut still refuses to create a
// branch on the remote).
func canonicalBranch(refs gitx.RemoteRefs) string {
	if refs.Default != "" {
		return refs.Default
	}
	if refs.HasBranch(gitx.DefaultBranch) {
		return gitx.DefaultBranch
	}
	return ""
}

// setCanonical records what a sync resolved: the branch writes go to, and where
// it comes from (BranchSource*).
func (k *KB) setCanonical(branch, source string) {
	k.lastSyncInMu.Lock()
	k.remoteDefault = branch
	k.branchSource = source
	k.lastSyncInMu.Unlock()
}

// SetBranchOverride sets `kbs[].branch` of the server file for this KB (D1093):
// the branch this server alone commits and pushes to. It wins over the KB's own
// `branch`, which is then not read; "" removes it. The server calls it when it
// mounts the KB, before any sync, so the branch is known before the first one
// resolves anything; a KB already in use changes it with ChangeBranchOverride.
func (k *KB) SetBranchOverride(branch string) {
	k.lastSyncInMu.Lock()
	k.branchOverride = branch
	k.lastSyncInMu.Unlock()
}

// BranchOverride is what SetBranchOverride last set.
func (k *KB) BranchOverride() string {
	k.lastSyncInMu.RLock()
	defer k.lastSyncInMu.RUnlock()
	return k.branchOverride
}

// ChangeBranchOverride moves a KB in use to another override: what the old
// branch holds is pushed first, then the clone follows. When either cannot be
// done the old override stays, so the KB does not end up refusing writes.
// Callers must hold the git lock.
func (k *KB) ChangeBranchOverride(branch string) error {
	old := k.BranchOverride()
	if branch == old {
		return nil
	}
	// The push still pending would find the clone on another branch.
	// NotPushed knows nothing of a branch the remote does not have. A clone
	// already on the requested branch does not move, and the old override may
	// refuse to push it: its commits go out under the new one.
	if head, _ := gitx.Branch(k.Root); head != branch && (k.NotPushed() || k.hasLocalOnlyCommits()) {
		if err := k.SyncOut(); err != nil {
			return fmt.Errorf("push before the branch change: %w", err)
		}
	}
	sync := func() error {
		last := k.lastSyncInAt()
		k.setLastSyncIn(time.Time{})
		_, err := k.SyncIn()
		// Only a complete sync sets the time: one that served the local base
		// (the remote did not answer) has switched nothing.
		if k.lastSyncInAt().IsZero() {
			k.setLastSyncIn(last)
			if err == nil {
				err = errors.New("the remote did not answer")
			}
		}
		return err
	}
	from, _ := gitx.Branch(k.Root)
	k.leavingBranch = from
	defer func() { k.leavingBranch = "" }()
	k.SetBranchOverride(branch)
	fetchFailed := k.lastFetchFailAt()
	err := sync()
	if err == nil {
		// A sync of an empty remote succeeds without switching anything.
		target := branch
		if target == "" {
			target = k.RemoteDefaultBranch()
		}
		if head, _ := gitx.Branch(k.Root); target != "" && head != target {
			err = fmt.Errorf("the clone is still on %q: the remote has no branch to start %q from", head, target)
		}
	}
	if err != nil {
		k.SetBranchOverride(old)
		// The sync may have switched and then failed to rebase: the branch
		// it left is clean, and the sync below would refuse to leave the new
		// one when that holds commits of its own.
		if head, _ := gitx.Branch(k.Root); from != "" && head != from {
			if cerr := gitx.Checkout(k.Root, from); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}
		// A remote that did not answer switched nothing, and asking it again
		// would only hold the git lock longer.
		var silent *gitx.RemoteTimeoutError
		if k.lastFetchFailAt().Equal(fetchFailed) && !errors.As(err, &silent) {
			_ = sync() // clears the status the refused switch left
		}
		return fmt.Errorf("switch branch: %w", err)
	}
	return nil
}

// hasLocalOnlyCommits reports that HEAD holds commits no branch of the remote
// has, as of the last fetch or push; false without a remote or a commit. A
// count git cannot make is true: the caller must not take it for nothing.
func (k *KB) hasLocalOnlyCommits() bool {
	remote, ok := k.hasRemote()
	if !ok {
		return false
	}
	n, err := gitx.LocalOnlyCount(k.Root, remote)
	if err != nil {
		return !gitx.HeadUnborn(k.Root)
	}
	return n > 0
}

// LocalOnlyCommits counts the commits hasLocalOnlyCommits speaks of. Unlike
// GitStatusSnapshot it needs no tracking ref of the current branch, so it also
// counts for a branch never pushed; 0 also when git cannot count.
func (k *KB) LocalOnlyCommits() int {
	remote, ok := k.hasRemote()
	if !ok {
		return 0
	}
	n, err := gitx.LocalOnlyCount(k.Root, remote)
	if err != nil {
		return 0
	}
	return n
}

// ConfiguredBranch is the branch the operator chose for this KB, ok or not on
// the remote yet: the server's override from the moment it is set, else the
// `branch` of the settings.yaml committed on the remote's default branch as the
// last sync resolved it (D903). "" when neither is set, or when no sync has
// run yet and there is no override.
func (k *KB) ConfiguredBranch() string {
	k.lastSyncInMu.RLock()
	defer k.lastSyncInMu.RUnlock()
	if k.branchOverride != "" {
		return k.branchOverride
	}
	if k.branchSource == BranchSourceSettings {
		return k.remoteDefault
	}
	return ""
}

// BranchSource says where the canonical branch comes from (BranchSource*).
func (k *KB) BranchSource() string {
	k.lastSyncInMu.RLock()
	defer k.lastSyncInMu.RUnlock()
	if k.branchOverride != "" {
		return BranchSourceServer
	}
	if k.branchSource == BranchSourceSettings {
		return BranchSourceSettings
	}
	return BranchSourceRemote
}

// topLevelBranchKey finds a `branch:` key at column 0 in a settings.yaml that
// did not parse.
var topLevelBranchKey = regexp.MustCompile(`(?m)^["']?branch["']?[ \t]*:`)

// branchSettingAt reads the `branch` key of settings.yaml as committed on ref,
// the remote's default branch. The working copy's file is ignored on purpose:
// `branch` is a decision of the team, the same for every server that mounts the
// KB, so a change made on another branch has no effect until it reaches the
// default one. "" only when the file or the key is absent on ref. A failure to
// read it is an error, never "absent" (a git that does not answer would send
// writes to the default branch the team meant to keep clear of them), and so is
// a `branch` that is present but not a valid branch name. A file that does not
// parse is an error when its raw text carries a top-level `branch:` key (the
// team set one, we cannot read it); otherwise it cannot name a branch, and a
// typo in an unrelated key must not block every write.
func (k *KB) branchSettingAt(ref string) (string, error) {
	text, exists, err := gitx.ShowFileIfExists(k.Root, ref, SettingsFile)
	if err != nil {
		// The raw git output can carry absolute server paths and reaches the
		// caller through the sync status: it goes to the log only.
		fmt.Fprintf(os.Stderr, "cartographer: read %s on %s: %v\n", SettingsFile, ref, err)
		return "", fmt.Errorf("could not read %s on %s: %s; writes are refused until it does", SettingsFile, ref, gitFailure(err))
	}
	if !exists {
		return "", nil
	}
	s, bad, perr := ParseSettings([]byte(text))
	if perr != nil {
		if topLevelBranchKey.MatchString(text) {
			return "", fmt.Errorf("%s on %s is not valid YAML (%v): writes are refused until it is fixed on the default branch", SettingsFile, ref, perr)
		}
		return "", nil
	}
	for _, m := range bad {
		if m.Key == "branch" {
			return "", fmt.Errorf("%s on %s: `branch` is not usable (%s): writes are refused until it is fixed on the default branch", SettingsFile, ref, m.Reason)
		}
	}
	v, _ := s.String("branch")
	return v, nil
}

// resolveCanonical is the branch writes go to, given what the remote advertises
// (after a fetch): the server's override when it sets one (D1093, resolved
// before anything is read, so it also holds on an empty remote and a malformed
// KB `branch` cannot refuse it), else the `branch` setting committed on the
// default branch, else the default branch itself. source is BranchSource*.
func (k *KB) resolveCanonical(remote string, refs gitx.RemoteRefs) (branch, source string, err error) {
	k.lastSyncInMu.RLock()
	override := k.branchOverride
	k.lastSyncInMu.RUnlock()
	if override != "" {
		return override, BranchSourceServer, nil
	}
	def := canonicalBranch(refs)
	if def == "" || !gitx.RemoteBranchExists(k.Root, remote, def) {
		return def, BranchSourceRemote, nil
	}
	b, err := k.branchSettingAt(remote + "/" + def)
	if err != nil {
		return def, BranchSourceRemote, err
	}
	if b != "" {
		return b, BranchSourceSettings, nil
	}
	return def, BranchSourceRemote, nil
}

// switchToCanonical puts a clone that sits on another branch onto target, the
// branch writes go to, when that loses nothing (D1093): HEAD is on a named
// branch, the tree is clean, nothing is unpushed on it, and target can be built
// without merging, resetting or deleting anything. It returns the reason when
// it cannot, for BranchDivergedError.Reason. remoteDefault is the remote's
// default branch ("" when unknown): a target the remote does not have yet is
// created from it, never from the branch the clone happens to be on.
func (k *KB) switchToCanonical(remote, current, target, remoteDefault string) (switched bool, reason string) {
	if current == "" {
		return false, "HEAD is detached"
	}
	status, err := gitx.Status(k.Root)
	if err != nil {
		return false, err.Error()
	}
	if strings.TrimSpace(status) != "" {
		return false, fmt.Sprintf("uncommitted changes in %s", k.Root)
	}
	ahead, _, known, err := gitx.AheadBehind(k.Root, remote, current)
	switch {
	case err != nil:
		return false, err.Error()
	// The branch being left may never have reached the remote (a mistyped
	// `branch`): holding nothing of its own, leaving it loses nothing.
	case !known && (current != k.leavingBranch || k.hasLocalOnlyCommits()):
		return false, fmt.Sprintf("branch %q was never pushed, so its commits exist only in %s", current, k.Root)
	case ahead > 0:
		return false, fmt.Sprintf("%d commits unpushed on %q", ahead, current)
	}
	switch {
	case gitx.BranchExists(k.Root, target):
		err = gitx.Checkout(k.Root, target)
	case gitx.RemoteBranchExists(k.Root, remote, target):
		err = gitx.CheckoutNewBranch(k.Root, target, remote+"/"+target, k.gitEnv()...)
	case remoteDefault != "" && gitx.RemoteBranchExists(k.Root, remote, remoteDefault):
		err = gitx.CheckoutNewBranch(k.Root, target, remote+"/"+remoteDefault, k.gitEnv()...)
	default:
		return false, fmt.Sprintf("%q exists neither here nor on the remote, and the remote has no default branch to create it from", target)
	}
	if err != nil {
		return false, err.Error()
	}
	log.Printf("KB %s: switched branch %s -> %s", filepath.Base(k.Root), current, target)
	return true, ""
}

// RemoteDefaultBranch returns the canonical branch last resolved from the
// remote by SyncIn or SyncOut, or "" when not (yet) known.
func (k *KB) RemoteDefaultBranch() string {
	k.lastSyncInMu.RLock()
	defer k.lastSyncInMu.RUnlock()
	return k.remoteDefault
}

// divergedError records a divergence as the KB's sync status and returns it.
func (k *KB) divergedError(err *BranchDivergedError, attempts int) error {
	k.setGitStatus("degraded", err, attempts)
	return err
}

// clearDivergedStatus drops a "degraded" status set by a branch divergence, a
// rewritten remote or by a write on the local base after a failed fetch (D311), once a sync
// finds the KB back on its canonical branch with the remote reachable, so
// sync_status does not keep reporting a condition that has passed.
func (k *KB) clearDivergedStatus() {
	k.stopped.Store(nil)
	k.gitStatusMu.RLock()
	diverged := k.gitStatus.State == "degraded" &&
		(strings.HasPrefix(k.gitStatus.LastError, ErrBranchDiverged.Error()) || strings.HasPrefix(k.gitStatus.LastError, FetchFailedLocalBase) ||
			strings.HasPrefix(k.gitStatus.LastError, ErrMergeInProgress.Error()) ||
			strings.HasPrefix(k.gitStatus.LastError, ErrHistoryRewritten.Error()))
	k.gitStatusMu.RUnlock()
	if diverged {
		k.setGitStatus("clean", nil, 0)
	}
}

// clearConflictStatus drops the sync error of a rebase conflict once no
// conflict is left (#2930): what remains is commits to push, which the status
// snapshot reports by itself. Any other error stays.
func (k *KB) clearConflictStatus() {
	k.gitStatusMu.RLock()
	stale := strings.Contains(k.gitStatus.LastError, gitx.ErrRebaseConflict.Error())
	k.gitStatusMu.RUnlock()
	if stale {
		k.setGitStatus("clean", nil, 0)
	}
}

// checkRebaseState refuses to touch git while a rebase state directory exists.
// Deliberately detection plus instruction, never automatic deletion: the
// directory may hold a real operator rebase, or an autostash holding the only
// copy of uncommitted work, and deleting another writer's state is the class of
// action that caused the incident in the first place.
func (k *KB) checkRebaseState() error {
	kind, present := gitx.RebaseInProgress(k.Root)
	if !present {
		return nil
	}
	return &ErrRebaseStatePresent{Root: k.Root, Kind: kind, Dir: gitx.RebaseStateDir(k.Root)}
}

// WithGitLock acquires the per-KB mutex, executes fn, then releases it.
// This serialises git operations so that concurrent tool calls do not interleave
// their working-tree changes and commits.
func (k *KB) WithGitLock(fn func() error) error {
	k.mu.Lock()
	return k.runLocked(fn)
}

// SetHooks runs set, which assigns the hooks afterPull reads (SettingsReload,
// OnSyncIn), under the git mutex: at mount the push worker may already be
// running. It must not be called with the git lock held.
func (k *KB) SetHooks(set func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	set()
}

// WithGitLockContext is WithGitLock, except that the wait for the mutex ends
// with ctx: it then returns ctx's error and fn does not run.
func (k *KB) WithGitLockContext(ctx context.Context, fn func() error) error {
	got := make(chan struct{})
	go func() {
		k.mu.Lock()
		select {
		case got <- struct{}{}:
		case <-ctx.Done():
			k.mu.Unlock() // nobody waits for it any more
		}
	}()
	select {
	case <-got:
		return k.runLocked(fn)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runLocked is the body of WithGitLock; it unlocks k.mu, which the caller took.
func (k *KB) runLocked(fn func() error) error {
	defer k.mu.Unlock()
	// Whatever fn wrote, a poller must not keep trusting a validation older
	// than it (GraphGenerationWithin).
	defer k.forgetGraphValidation()
	defer k.relationsChanged()
	// The mutex serialises this process; the advisory lock file serialises
	// against another one — `cartographer import` writes into the same directory
	// the sync loop manages, and the two interleaving corrupted the git index
	// (D155). Best-effort by design: a KB on a filesystem without flock, or a
	// lock held past the window, must not make the server stop writing, so the
	// condition is reported and the write proceeds under the mutex alone.
	// A lock this KB already holds is not waited for: that wait is on ourselves.
	if k.procLockHeld.Load() {
		return fn()
	}
	release, err := k.AcquireProcessLock(processLockTimeout, "cartographer serve")
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: proceeding without the KB lock: %v\n", err)
	} else {
		defer release()
	}
	return fn()
}

// The remote of a KB lives only in the git config of its clone, never in the
// server configuration: `kb create --remote` and `kb attach` write it there,
// and this reads it at every call, so a running server sees a new origin at
// its next sync decision without a restart.
//
// hasRemote returns the remote name ("origin") and true if the KB root is a git
// repository and has a non-empty URL configured for "origin"; otherwise "", false.
func (k *KB) hasRemote() (string, bool) {
	url, err := gitx.RemoteURL(k.Root, "origin")
	if err != nil || strings.TrimSpace(url) == "" {
		return "", false
	}
	return "origin", true
}

// SyncInDue reports whether a SyncIn call could run a fetch: only a KB with a
// remote syncs, one without never contacts anything (D903). It is deliberately
// safe to call before acquiring the git lock so read-side callers can avoid the
// lock on the common disabled, no-remote, and fresh-window paths. A concurrent
// SyncIn may make the answer stale before the caller acquires that lock; SyncIn
// repeats the check and safely becomes a no-op in that case.
func (k *KB) SyncInDue() bool {
	if !gitx.IsRepo(k.Root) {
		return false
	}
	if k.syncInWithinWindow() {
		return false
	}
	if _, ok := k.hasRemote(); !ok {
		return false
	}
	branch, _ := gitx.Branch(k.Root)
	return branch != ""
}

// ReadFetchBackoff is how long a read skips SyncIn after a failed fetch. A
// write still fetches every time; when the fetch fails it commits only on a
// base with nothing unpushed (localBaseIsCurrent, D311), never on one that
// may have diverged.
const ReadFetchBackoff = 60 * time.Second

// FetchFailedLocalBase prefixes the sync status a write sets when its fetch
// failed and it proceeded on the local base (D311).
const FetchFailedLocalBase = "fetch failed, writing on local base"

// localBaseIsCurrent reports whether HEAD has no commit missing from the
// remote-tracking ref origin/<branch>: HEAD is at or behind what the last
// successful fetch saw, so committing on it forks from the remote only if
// someone pushed since — the fork the next successful pull rebases. Without a
// tracking ref nothing can be verified and the answer is false.
func (k *KB) localBaseIsCurrent(remote, branch string) bool {
	n, known, err := gitx.AheadCount(k.Root, remote, branch)
	return err == nil && known && n == 0
}

// ReadFetchBackingOff reports whether a fetch failed less than
// ReadFetchBackoff ago, in which case a read serves the local clone as is.
func (k *KB) ReadFetchBackingOff() bool {
	k.lastSyncInMu.RLock()
	last := k.lastFetchFail
	k.lastSyncInMu.RUnlock()
	return !last.IsZero() && time.Since(last) < ReadFetchBackoff
}

func (k *KB) syncInWithinWindow() bool {
	if k.SyncInWindow <= 0 || k.stopped.Load() != nil {
		return false
	}
	k.lastSyncInMu.RLock()
	last := k.lastSyncIn
	k.lastSyncInMu.RUnlock()
	return !last.IsZero() && time.Since(last) < k.SyncInWindow
}

func (k *KB) lastFetchFailAt() time.Time {
	k.lastSyncInMu.RLock()
	defer k.lastSyncInMu.RUnlock()
	return k.lastFetchFail
}

func (k *KB) setLastSyncIn(now time.Time) {
	k.lastSyncInMu.Lock()
	k.lastSyncIn = now.UTC()
	k.lastSyncInMu.Unlock()
}

func (k *KB) lastSyncInAt() time.Time {
	k.lastSyncInMu.RLock()
	defer k.lastSyncInMu.RUnlock()
	return k.lastSyncIn.UTC()
}

// SyncIn performs a fetch + pull --rebase --autostash from the "origin" remote
// before a git-synchronised operation. It is a no-op when:
//   - the KB root is not a git repository, or
//   - no "origin" remote is configured, or
//   - the freshness window has not elapsed: k.SyncInWindow > 0 and the last
//     successful SyncIn happened less than k.SyncInWindow ago (D76/WP3) —
//     avoids a redundant fetch+pull on every write during a burst.
//
// The returned bool reports whether a fetch was attempted, including a fetch
// that failed. A failed fetch is not an error when HEAD has nothing unpushed
// (D311): the status turns "degraded" and the caller proceeds on the local
// base. A conflict on reserved files only is reconciled in place
// (pullRebase). Returns gitx.ErrRebaseConflict if the pull hits a conflict (the
// rebase is aborted automatically). Other network/git errors are propagated as
// is. lastSyncIn is only updated after a fetch+pull that actually succeeds.
// Callers must hold the git lock.
func (k *KB) SyncIn() (bool, error) {
	if err := k.checkRebaseState(); err != nil {
		return false, err
	}
	if !k.SyncInDue() {
		return false, nil
	}
	remote := "origin"
	branch, _ := gitx.Branch(k.Root)
	headBefore, _ := gitx.HeadSHA(k.Root)
	pub := k.publication(branch)
	pub.beforeFetch()
	// Fetch first to update remote refs.
	if err := gitx.Fetch(k.Root, remote, k.gitEnv()...); err != nil {
		k.lastSyncInMu.Lock()
		k.lastFetchFail = time.Now().UTC()
		k.lastSyncInMu.Unlock()
		// D311 revises D237: with nothing unpushed, the local base is as
		// current as the last successful fetch left it, so the write commits
		// locally and its push is deferred. With unpushed commits, or no
		// tracking ref to compare against, it still fails.
		if stop := pub.offline(); stop != nil {
			k.stopRewritten(stop, 0)
			return true, stop
		}
		if k.localBaseIsCurrent(remote, branch) {
			k.setGitStatus("degraded", fmt.Errorf("%s: %w", FetchFailedLocalBase, err), 0)
			return true, nil
		}
		return true, fmt.Errorf("SyncIn fetch: %w", err)
	}
	// The KB's branch is the remote's default branch (D264), or the `branch`
	// the settings.yaml committed on it names (D335, D903).
	refs, err := gitx.LsRemote(k.Root, remote, k.gitEnv()...)
	if err != nil {
		return true, fmt.Errorf("SyncIn remote default branch: %w", err)
	}
	canonical, source, rerr := k.resolveCanonical(remote, refs)
	if rerr != nil {
		return true, rerr
	}
	k.setCanonical(canonical, source)
	if err := pub.gone(refs, canonical); err != nil {
		k.stopRewritten(err, 0)
		return true, err
	}
	if !refs.HasRefs {
		// An empty remote has nothing to pull (pulling it fails on the missing
		// ref); SyncOut makes the first push of main.
		k.clearDivergedStatus()
		k.setLastSyncIn(time.Now().UTC())
		return true, nil
	}
	if canonical != "" && branch != canonical {
		// A clone that can be moved without losing anything follows the
		// effective branch (D1093); otherwise it stays refused, with the reason.
		switched, reason := k.switchToCanonical(remote, branch, canonical, canonicalBranch(refs))
		if !switched {
			return true, k.divergedError(&BranchDivergedError{Root: k.Root, Branch: branch, Default: canonical, Source: source, Reason: reason}, 0)
		}
		branch = canonical
	}
	if source != BranchSourceRemote && !gitx.RemoteBranchExists(k.Root, remote, branch) {
		// Not on the remote yet (the fetch above refreshed the tracking refs):
		// nothing to pull; SyncOut's first push creates it.
		k.clearDivergedStatus()
		k.setLastSyncIn(time.Now().UTC())
		return true, nil
	}
	if err := k.AbortInterruptedResolution(); err != nil {
		return true, err
	}
	if branch != pub.branch {
		pub = k.publication(branch)
	}
	if err := pub.judge(refs.HasBranch(branch)); err != nil {
		k.stopRewritten(err, 0)
		return true, err
	}
	if err := k.pullRebase(remote, branch); err != nil {
		return true, err
	}
	k.clearDivergedStatus()
	k.setLastSyncIn(time.Now().UTC())
	if _, err := k.DropSettledConflicts(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: SyncIn: %v\n", err)
	}
	k.ensureGitAttributes()
	k.afterPull(headBefore)
	return true, nil
}

// afterPull is what every path that brings remote commits into the clone runs
// once it has: when HEAD differs from headBefore it re-reads settings.yaml and
// calls OnSyncIn. A path that skips it leaves the old settings in place, since
// the next SyncIn finds HEAD already moved. Callers must hold the git lock.
func (k *KB) afterPull(headBefore string) {
	if headAfter, err := gitx.HeadSHA(k.Root); err == nil && headAfter != headBefore {
		k.RefreshSettings() // D746: a pull may have changed settings.yaml
		if k.OnSyncIn != nil {
			k.OnSyncIn()
		}
	}
}

// SyncInNow is SyncIn whatever the freshness window says. A sync that did not
// succeed leaves the last sync time, which kb_status shows, as it was.
// Callers must hold the git lock.
func (k *KB) SyncInNow() (bool, error) {
	last := k.lastSyncInAt()
	k.setLastSyncIn(time.Time{})
	ran, err := k.SyncIn()
	if k.lastSyncInAt().IsZero() {
		k.setLastSyncIn(last)
	}
	return ran, err
}

// NotPushed reports that HEAD is known to hold commits the remote lacks, as of
// the last fetch or push; false without a remote.
func (k *KB) NotPushed() bool {
	remote, ok := k.hasRemote()
	if !ok {
		return false
	}
	branch, _ := gitx.Branch(k.Root)
	ahead, known, err := gitx.AheadCount(k.Root, remote, branch)
	return err == nil && known && ahead > 0
}

// SyncOut pushes the current branch to "origin" AFTER a successful commit.
// It is a no-op when:
//   - the KB root is not a git repository, or
//   - no "origin" remote is configured.
//
// A push the remote refuses because the branch is protected is not retried: it
// comes back as an *ErrProtectedBranch (D903). On a non-fast-forward rejection the loop performs fetch + PullRebaseAutostash
// and retries the push with exponential backoff, capped at 5 attempts total.
// If PullRebaseAutostash returns ErrRebaseConflict, SyncOut returns immediately.
// After 5 failed attempts it returns an error.
func (k *KB) SyncOut() error {
	if err := k.checkRebaseState(); err != nil {
		return err
	}
	if !gitx.IsRepo(k.Root) {
		k.setGitStatus("disabled", nil, 0)
		return nil
	}
	// A clone left with unmerged paths (an autostash re-apply that could not be
	// undone) is settled by a person: a push would only fail again, and the
	// async worker would meet the same refusal at every write.
	if files, err := gitx.UnmergedFiles(k.Root); err == nil && len(files) > 0 {
		// The paths go to the server log, not into the status text (LastError
		// reaches kb_status and the sync surfaces).
		fmt.Fprintf(os.Stderr, "cartographer: SyncOut refused: unmerged paths in the clone: %s\n", strings.Join(files, ", "))
		err := fmt.Errorf("SyncOut: %w (%d path(s))", gitx.ErrUnmergedLeft, len(files))
		k.setGitStatus("failed", err, 0)
		return err
	}
	remote, ok := k.hasRemote()
	if !ok {
		k.setGitStatus("no_remote", nil, 0)
		return nil
	}

	maxAttempts := syncOutMaxAttempts
	backoff := syncOutInitialBackoff

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		branch, _ := gitx.Branch(k.Root)
		if branch == "" {
			err := fmt.Errorf("SyncOut: detached HEAD, cannot push")
			k.setGitStatus("failed", err, attempt)
			return err
		}
		// A commit made before its writer was known (a 0.25.0 commit by the
		// server, D950) is re-committed by its writer before it leaves.
		pub := k.publication(branch)
		if attempt == 1 {
			// Before realignCommitters, which gives commits new ids.
			if err := k.judgeOut(pub, false, attempt); err != nil {
				return err
			}
			if gitx.RemoteBranchExists(k.Root, remote, branch) {
				k.realignCommitters(remote, branch)
			}
		}

		pushErr, diverged := k.pushLocal(remote, branch, pub)
		if diverged != nil {
			return k.divergedError(diverged, attempt)
		}
		if k.stopRewritten(pushErr, attempt) {
			return pushErr
		}
		if pushErr == nil {
			pub.pushed()
			k.stopped.Store(nil)
			k.recordPushSuccess()
			k.setGitStatus("clean", nil, attempt)
			return nil
		}

		// A protected branch is the remote's decision, not a transient failure:
		// retrying only repeats the refusal. The commit stays safe locally.
		//
		// TRAP: the identity test runs first. A membership rule and a branch
		// protection both end with "pre-receive hook declined", so testing the
		// protected wording first sent the operator to unprotect a branch that
		// was never the problem (D1063).
		// Classified on the whole redacted output: the error's own text is bounded.
		raw := gitx.RemoteText(pushErr)
		if gitx.IsIdentityRejection(raw) {
			err := k.identityRejection(remote, branch, raw)
			k.setGitStatus("failed", err, attempt)
			return err
		}
		if gitx.IsProtectedBranchRejection(raw) {
			// A bare decline (no reason of the remote's own, only the generic
			// "pre-receive hook declined") is an identity refusal when the local
			// evidence is conclusive: fallback identities ahead, none configured
			// (D1063). It is worded as inferred. Any decline that carries a
			// reason of its own (#2151: "rejected by policy: protected") stays
			// a protected branch, quoting it.
			if idents, fallback := k.localIdentities(remote, branch); fallback && !k.hasConfiguredIdentity() && gitx.IsBareHookDecline(raw) {
				err := &ErrIdentityRejected{Branch: branch, Git: raw, Identities: idents, Inferred: true}
				k.setGitStatus("failed", err, attempt)
				return err
			}
			err := &ErrProtectedBranch{Branch: branch, Git: raw}
			k.setGitStatus("failed", err, attempt)
			return err
		}

		// A push no retry changes (a credential without write access, one the
		// remote rejected or that git has none of, a repository rule, a required
		// signature, a file over the size limit) is failed at once, with the
		// remote's own line when it gave one.
		// After the two above on purpose: their hook wording is also a
		// "[remote rejected]".
		if remedy, permanent := gitx.PermanentPushRejection(raw); permanent {
			err := &ErrPushRefused{Branch: branch, Remedy: remedy, Git: raw}
			k.setGitStatus("failed", err, attempt)
			return err
		}

		// A push that hit PushTimeout is not retried: five attempts would hold
		// the KB's git lock for minutes against a remote that is not answering.
		// The commit stays safe locally; RetryPush or the next write pushes it.
		var rte *gitx.RemoteTimeoutError
		if errors.As(pushErr, &rte) {
			k.setGitStatus("failed", pushErr, attempt)
			return pushErr
		}

		// Determine whether the failure is a non-fast-forward rejection.
		// git push prints "[rejected]" and/or "non-fast-forward" in such cases.
		errMsg := raw
		isRejected := strings.Contains(errMsg, "non-fast-forward") ||
			strings.Contains(errMsg, "[rejected]") ||
			strings.Contains(errMsg, "Updates were rejected")

		if !isRejected {
			// Network error or a transient remote fault (a bad credential is
			// permanent, above): still count as an attempt, back off and retry
			// rather than returning immediately.
			if attempt == maxAttempts {
				err := fmt.Errorf("SyncOut: push failed after %d attempts: %w", maxAttempts, pushErr)
				k.setGitStatus("failed", err, attempt)
				return err
			}
			syncOutSleep(backoff)
			backoff *= 2
			continue
		}

		// A stale tip (PushExpecting) may be a deleted branch.
		if strings.Contains(errMsg, "stale info") {
			refs, err := gitx.LsRemote(k.Root, remote, k.gitEnv()...)
			if gone := pub.gone(refs, ""); err == nil && k.stopRewritten(gone, attempt) {
				return gone
			}
		}

		// Non-fast-forward: fetch + pull --rebase, then retry push.
		pub.beforeFetch()
		if fetchErr := gitx.Fetch(k.Root, remote, k.gitEnv()...); fetchErr != nil {
			if attempt == maxAttempts {
				err := fmt.Errorf("SyncOut: push failed after %d attempts: %w", maxAttempts, pushErr)
				k.setGitStatus("failed", err, attempt)
				return err
			}
			syncOutSleep(backoff)
			backoff *= 2
			continue
		}

		if err := k.judgeOut(pub, true, attempt); err != nil {
			return err
		}

		headBefore, _ := gitx.HeadSHA(k.Root)
		rebaseErr := k.pullRebase(remote, branch)
		if rebaseErr != nil {
			if syncOutRebaseFatal(rebaseErr) {
				k.setGitStatus("failed", rebaseErr, attempt)
				return rebaseErr
			}
			// Logged here: a retry that succeeds leaves no other trace of it.
			fmt.Fprintf(os.Stderr, "cartographer: SyncOut: the rebase onto %s/%s failed (attempt %d): %v\n", remote, branch, attempt, rebaseErr)
			// A rebase that is still open would only detach every later attempt.
			if stateErr := k.checkRebaseState(); stateErr != nil {
				// %v: a wrapped git error would stand for the whole text where
				// the status is classified (gitx.RemoteText).
				k.setGitStatus("failed", fmt.Errorf("%w; %s", stateErr, rebaseFailedInLog), attempt)
				return fmt.Errorf("%w; the rebase failed: %v", stateErr, rebaseErr)
			}
			if attempt == maxAttempts {
				k.setGitStatus("failed", fmt.Errorf("SyncOut: push failed after %d attempts: %w; %s", maxAttempts, pushErr, rebaseFailedInLog), attempt)
				return fmt.Errorf("SyncOut: push failed after %d attempts: %w; the rebase failed: %w", maxAttempts, pushErr, rebaseErr)
			}
			syncOutSleep(backoff)
			backoff *= 2
			continue
		}
		// The pulled commits are in the clone whether or not the next push works.
		k.afterPull(headBefore)

		syncOutSleep(backoff)
		backoff *= 2
	}

	err := fmt.Errorf("SyncOut: push failed after %d attempts", maxAttempts)
	k.setGitStatus("failed", err, maxAttempts)
	return err
}

// rebaseFailedInLog stands in the git status for a failed rebase's own text.
// Git's output quotes commit subjects and file names, which name pages, and the
// status reaches writers who may not read them: the full text is only returned
// and logged.
const rebaseFailedInLog = "the rebase failed: git's error is in the server's log"

// syncOutRebaseFatal reports whether a failed rebase ends SyncOut's retry loop
// at once: a conflict, or a clone left with unmerged paths
// (gitx.ErrUnmergedLeft), which no retry settles and a retry could worsen.
func syncOutRebaseFatal(err error) bool {
	return errors.Is(err, gitx.ErrRebaseConflict) || errors.Is(err, gitx.ErrUnmergedLeft) || errors.Is(err, ErrMergeInProgress)
}

// pushLocal is one push attempt that never creates a branch on the remote
// except the configured one (D264), the defence behind SyncIn's check for
// anything that bypassed it: a freshness window that skipped SyncIn, a checkout
// changed between SyncIn and SyncOut. It pushes branch when it is the canonical
// branch last resolved and the remote has it; the one exception is the first
// push of a KB, gitx.DefaultBranch to an empty remote, which also sets the
// upstream. A refusal comes back as diverged, with nothing pushed; the local
// commit stays. A failure to ask the remote is returned as pushErr, retried like
// a failed push.
//
// With a `branch` setting on the remote's default branch (D335, D903) the
// configured branch is the only one pushed, and the first push creates it on the
// remote when it is missing.
func (k *KB) pushLocal(remote, branch string, pub publication) (pushErr error, diverged *BranchDivergedError) {
	if configured := k.ConfiguredBranch(); configured != "" {
		return k.pushConfigured(remote, branch, configured, pub)
	}
	canonical := k.RemoteDefaultBranch()
	if canonical != "" && branch != canonical {
		return nil, &BranchDivergedError{Root: k.Root, Branch: branch, Default: canonical}
	}
	// A tracking ref alone is no proof the branch is the right one: while the
	// canonical branch is unresolved (right after a start, before the first
	// sync) the remote is asked below.
	if canonical != "" && gitx.RemoteBranchExists(k.Root, remote, branch) {
		return pub.push(), nil
	}
	// No remote-tracking ref, or nothing resolved yet: ask the remote itself,
	// since the ref may just be stale (SyncIn skipped by the freshness window,
	// or never run).
	refs, err := gitx.LsRemote(k.Root, remote, k.gitEnv()...)
	if err != nil {
		return err, nil
	}
	canonical, source, rerr := k.resolveCanonical(remote, refs)
	if rerr != nil {
		return rerr, nil
	}
	k.setCanonical(canonical, source)
	if source != BranchSourceRemote {
		return k.pushConfigured(remote, branch, canonical, pub)
	}
	if err := pub.gone(refs, canonical); err != nil {
		return err, nil
	}
	switch {
	case !refs.HasRefs && branch == gitx.DefaultBranch:
		return k.pushFirst(remote, branch), nil
	case !refs.HasRefs:
		return nil, &BranchDivergedError{Root: k.Root, Branch: branch, RemoteEmpty: true}
	case canonical != "" && branch != canonical:
		return nil, &BranchDivergedError{Root: k.Root, Branch: branch, Default: canonical}
	case refs.HasBranch(branch):
		return pub.push(), nil
	default:
		return nil, &BranchDivergedError{Root: k.Root, Branch: branch}
	}
}

// pushConfigured is pushLocal for a KB whose branch the operator chose: the
// server's override or the settings.yaml's `branch`.
func (k *KB) pushConfigured(remote, branch, configured string, pub publication) (pushErr error, diverged *BranchDivergedError) {
	if branch != configured {
		return nil, &BranchDivergedError{Root: k.Root, Branch: branch, Default: configured, Source: k.BranchSource()}
	}
	if gitx.RemoteBranchExists(k.Root, remote, branch) {
		return pub.push(), nil
	}
	// No remote-tracking ref: it may just be stale, so ask the remote.
	refs, err := gitx.LsRemote(k.Root, remote, k.gitEnv()...)
	if err != nil {
		return err, nil
	}
	if refs.HasBranch(branch) {
		return pub.push(), nil
	}
	if err := pub.gone(refs, ""); err != nil {
		return err, nil
	}
	if !refs.HasRefs {
		return k.pushFirst(remote, branch), nil
	}
	return gitx.PushSetUpstream(k.Root, remote, branch, k.gitEnv()...), nil
}

// pushFirst is the first push to an empty remote: the branch it creates is the
// remote's default, so origin/HEAD is set to it at once (D2735).
// Without it a sibling KB's relations read answers no_origin_head until a later
// sync's ls-remote.
func (k *KB) pushFirst(remote, branch string) error {
	if err := gitx.PushSetUpstream(k.Root, remote, branch, k.gitEnv()...); err != nil {
		return err
	}
	if err := gitx.SetRemoteHead(k.Root, remote, branch, k.gitEnv()...); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: warn: origin/HEAD of %s not set: %v\n", filepath.Base(k.Root), err)
	}
	return nil
}

// ErrProtectedBranch is the error of a push the remote refused because the
// branch is protected, or a server-side hook declined it (D903). Cartographer
// pushes to the branch itself and never opens a pull request, so the way out is
// on the remote or in `branch`, not in a retry.
type ErrProtectedBranch struct {
	Branch string
	// Git is what git printed, kept for the operator.
	Git string
}

// RemoteText: see ErrPushRefused.RemoteText.
func (e *ErrProtectedBranch) RemoteText() string { return e.Error() + "\n" + e.Git }

func (e *ErrProtectedBranch) Error() string { return e.text(true) }

// NeutralText is Error() for a reader that is not the server's operator
// (D1101): the rules variant names no `cartographer` command.
func (e *ErrProtectedBranch) NeutralText() string { return e.text(false) }

// text words the refusal. Only an output that names a protected branch
// (gitx.NamesProtectedBranch) is worded as one; any other decline (a hook with
// a reason of its own, or none) is a refusal by the remote's rules, whose
// cause may be the author or the branch protection, and both ways out are
// named (#2875, D1063).
func (e *ErrProtectedBranch) text(operator bool) string {
	if gitx.NamesProtectedBranch(e.Git) {
		return fmt.Sprintf("the remote refused the push to branch %q: it is protected, or a server-side hook declined it. "+
			"Cartographer pushes to the branch directly and never opens a pull request: unprotect the branch, or set `branch` in settings.yaml "+
			"(committed on the remote's default branch) to write to another one. The change is committed and safe in the local clone. Git said: %s",
			e.Branch, firstLines(e.Git, 3))
	}
	author := "if the rule is about the commits' author, have them re-authored with an identity the remote accepts (the server's operator, on the server host)"
	if operator {
		author = "if the rule is about the commits' author, run `cartographer kb reauthor <kb>` on the server host"
	}
	return fmt.Sprintf("the remote refused the push to branch %q by one of its own rules, which it did not say is a branch protection. "+
		"%s; otherwise lift or adjust the rule or the branch protection on the forge, or set `branch` in settings.yaml "+
		"(committed on the remote's default branch) to write to another one. The change is committed and safe in the local clone. Git said: %s",
		e.Branch, author, firstLines(e.Git, 3))
}

// ErrPushRefused is the error of a push that fails for a reason a retry does not
// change and that is neither a protected branch nor an author rule: a credential
// without write access, rejected or absent, a repository rule, a required
// signature, a file over the size limit. Remedy is the one line gitx.PermanentPushRejection
// words, quoting the remote.
type ErrPushRefused struct {
	Branch string
	Remedy string
	// Git is what git printed, kept for the operator.
	Git string
}

// RemoteText is the text a refusal is classified on: its message and the whole
// output it quotes (gitx.RemoteText).
func (e *ErrPushRefused) RemoteText() string { return e.Error() + "\n" + e.Git }

func (e *ErrPushRefused) Error() string {
	return fmt.Sprintf("the push to branch %q fails until its cause is lifted, and the server asks again once an hour: %s. The change is committed and safe in the local clone. Git said: %s",
		e.Branch, e.Remedy, firstLines(e.Git, 3))
}

// ErrIdentityRejected is the error of a push the remote refused because of who
// authored or committed a commit (a membership push rule, a private-email
// rule), not because the branch is protected (D1063). The way out is the
// identity of the local commits, not the branch.
type ErrIdentityRejected struct {
	Branch string
	// Git is what git printed, kept for the operator.
	Git string
	// Identities are the distinct "Name <email>" of author and committer over
	// the commits ahead of the upstream, at most three, those that differ from
	// the configured identity first; empty when the range cannot be read.
	Identities []string
	// Configured says whether git.identities applies to the KB.
	Configured bool
	// Inferred is set when the remote named no reason: the diagnosis comes from
	// the local commits (fallback identities ahead, none configured), and a
	// protected branch or another hook would print the same.
	Inferred bool
}

// inferredLead is the opening sentence of an ErrIdentityRejected whose cause
// was inferred. Remedy (the doctor) recognises "the remote gave no reason".
func inferredLead(branch string) string {
	return fmt.Sprintf("the remote gave no reason for declining the push to branch %q (only the generic \"hook declined\"); the unpushed commits carry the server's fallback identity and none is configured, so an author or committer rule is the likely cause, but a protected branch or another hook would give the same output.", branch)
}

// RemoteText: see ErrPushRefused.RemoteText.
func (e *ErrIdentityRejected) RemoteText() string { return e.Error() + "\n" + e.Git }

func (e *ErrIdentityRejected) Error() string {
	var b strings.Builder
	if e.Inferred {
		b.WriteString(inferredLead(e.Branch))
	} else {
		fmt.Fprintf(&b, "the remote refused the push to branch %q because of who authored or committed its commits, not because the branch is protected.", e.Branch)
	}
	if len(e.Identities) > 0 {
		fmt.Fprintf(&b, " The unpushed commits are by: %s.", strings.Join(e.Identities, ", "))
	}
	if !e.Configured {
		b.WriteString(" No git identity is configured: set `git.identities.default` (or a `git.identities` entry per KB) in the server file to a user the remote accepts, and restart.")
	}
	b.WriteString(" Commits made by the server identity are re-authored by the next sync; commits authored by a token need `cartographer kb reauthor <kb>` run on the server host (a preview first, then `--apply`).")
	fmt.Fprintf(&b, " The changes are committed and safe in the local clone. Git said: %s", firstLines(e.Git, 3))
	return b.String()
}

// NeutralText is Error() for a reader that is not the server's operator (a
// generic MCP connection, D1101): the same facts, with the two sentences that
// address the host's operator reworded so that no `cartographer` command or
// server-file key is named. Error() stays the full text for logs, the Atlas and
// the CLI (identityreject_test.go pins it).
func (e *ErrIdentityRejected) NeutralText() string {
	var b strings.Builder
	if e.Inferred {
		b.WriteString(inferredLead(e.Branch))
	} else {
		fmt.Fprintf(&b, "the remote refused the push to branch %q because of who authored or committed its commits, not because the branch is protected.", e.Branch)
	}
	if len(e.Identities) > 0 {
		fmt.Fprintf(&b, " The unpushed commits are by: %s.", strings.Join(e.Identities, ", "))
	}
	if !e.Configured {
		b.WriteString(" No git identity is configured on the server: its operator must set one the remote accepts.")
	}
	b.WriteString(" Commits made by the server identity are re-authored by the next sync; commits authored by a token are re-authored by the server's operator, on the server host.")
	fmt.Fprintf(&b, " Tell the server's operator; the changes are committed and safe in the local clone. Git said: %s", firstLines(e.Git, 3))
	return b.String()
}

func (k *KB) hasConfiguredIdentity() bool {
	_, _, ok := k.ConfiguredIdentity()
	return ok
}

// identityRejection builds the *ErrIdentityRejected for a push the remote
// refused on identity grounds.
func (k *KB) identityRejection(remote, branch, git string) *ErrIdentityRejected {
	idents, _ := k.localIdentities(remote, branch)
	return &ErrIdentityRejected{Branch: branch, Git: git, Identities: idents, Configured: k.hasConfiguredIdentity()}
}

// localIdentities lists the distinct "Name <email>" of author and committer
// over the commits ahead of the upstream (at most three, the ones that differ
// from the configured identity first), and whether any of them is a fallback
// identity: the server's or a token's, both at cartographer@<host>. Empty and
// false when the range cannot be read.
func (k *KB) localIdentities(remote, branch string) (idents []string, fallback bool) {
	if remote == "" {
		remote = "origin"
	}
	if !gitx.RemoteBranchExists(k.Root, remote, branch) {
		return nil, false
	}
	commits, err := gitx.LocalCommits(k.Root, remote+"/"+branch)
	if err != nil {
		return nil, false
	}
	_, serverEmail := ServerIdentity()
	local, _, _ := strings.Cut(serverEmail, "@")
	cfgName, cfgEmail, _ := k.ConfiguredIdentity()
	seen := map[string]bool{}
	var differing, same []string
	add := func(name, email string) {
		id := name + " <" + email + ">"
		if seen[id] {
			return
		}
		seen[id] = true
		if strings.HasPrefix(email, local+"@") {
			fallback = true
		}
		if name == cfgName && email == cfgEmail {
			same = append(same, id)
		} else {
			differing = append(differing, id)
		}
	}
	for _, c := range commits {
		add(c.Author, c.AuthorEmail)
		add(c.Committer, c.CommitterEmail)
	}
	idents = append(differing, same...)
	if len(idents) > 3 {
		idents = idents[:3]
	}
	return idents, fallback
}

// firstLines keeps the first n non-empty lines of git's output, on one line,
// stripped of control characters and bounded (gitx.BoundRemoteLines).
func firstLines(out string, n int) string { return gitx.BoundRemoteLines(out, n) }

// HasRemote reports whether the KB has a configured origin remote.
func (k *KB) HasRemote() (string, bool) { return k.hasRemote() }

// RemoteInfo returns the origin remote URL with any embedded credentials
// redacted, plus whether a remote is configured at all. It is the read-side
// answer to "does this KB replicate anywhere", exposed by kb_status (D145):
// the URL reaches an LLM context and the audit output, so it must never carry
// token material.
func (k *KB) RemoteInfo() (url string, ok bool) {
	raw, err := gitx.RemoteURL(k.Root, "origin")
	if err != nil || strings.TrimSpace(raw) == "" {
		return "", false
	}
	return gitx.RedactRemoteURL(strings.TrimSpace(raw)), true
}

// ErrLeftoversPending is the refusal of a commit while files of an earlier
// failed write are still held by a foreign index.lock (#2254).
var ErrLeftoversPending = errors.New("files of an earlier failed write are still held by a foreign index.lock; nothing was committed")

// CommitOpAs creates a git commit if the KB root is a git repository and the
// working tree is dirty (every write is a commit, whatever the configuration,
// D903). It is a no-op in every other case.
// If git commit itself fails, the error is returned to the caller; the wrapper in
// mcpserver treats commit errors as non-fatal (logs to stderr, does not surface to
// the MCP client).
//
// On a successful commit, sha is the new commit's SHA, resolved via
// gitx.HeadSHA immediately after the commit — while the caller still holds
// the per-KB git lock (WithGitLock in mcpserver.gitWrap), so this is never a
// race with a concurrent commit/push on the same KB (D119: the audit log
// records this SHA on the write's completion event instead of a later,
// racier HEAD query). sha is empty when no commit was made (not a repo, clean
// tree, or "nothing to commit").
//
// A non-empty authorName and authorEmail are the author and the committer of this
// one commit (D950). Empty values mean the KB's default identity
// (DefaultIdentity): the commit is not a write, or the writer did not declare
// who it is.
func (k *KB) CommitOpAs(message, authorName, authorEmail string) (sha string, err error) {
	// A repository git refuses to open (changed owner) is an error here, not
	// "not a repo": the write would otherwise report success without a commit.
	isRepo, repoErr := gitx.CheckRepo(k.Root)
	if repoErr != nil {
		fmt.Fprintf(os.Stderr, "cartographer: git refused to open the KB repository: %v\n", repoErr)
		if errors.Is(repoErr, exec.ErrNotFound) {
			return "", errors.New(gitNotFoundText + "; nothing was committed")
		}
		return "", errors.New("git refused to open the KB repository (details in the server log); nothing was committed")
	}
	if !isRepo {
		return "", nil
	}
	// Files of an earlier failed write that a foreign index.lock still holds
	// must never be swept into a commit (#2254): discard them first, refuse
	// while any remain. The other sites that commit the whole tree (conflict
	// finalization, reserved-file auto-resolve) call the same guard.
	if err := k.guardLeftovers(); err != nil {
		return "", err
	}
	status, err := gitx.Status(k.Root)
	if err != nil {
		// Never "nothing to commit": a git that does not answer leaves the
		// write uncommitted, and gitWrap must say so (status failed + warning).
		// The raw output stays in the log: it can carry server paths.
		fmt.Fprintf(os.Stderr, "cartographer: git status failed in the KB: %v\n", err)
		return "", errors.New("git status failed (details in the server log); nothing was committed")
	}
	if strings.TrimSpace(status) == "" {
		return "", nil
	}
	if authorName == "" || authorEmail == "" {
		authorName, authorEmail = "", ""
	}
	if err := gitx.Commit(k.Root, message, authorName, authorEmail, k.gitCommandEnvAs(authorName, authorEmail)...); err != nil {
		if errors.Is(err, gitx.ErrNothingToCommit) {
			return "", nil
		}
		return "", err
	}
	sha, shaErr := gitx.HeadSHA(k.Root)
	if shaErr != nil {
		// The commit itself succeeded; a failure to resolve its SHA afterwards
		// is not a commit failure and must not be reported as one.
		return "", nil
	}
	return sha, nil
}

// TreeClean reports whether the working tree and index equal HEAD, untracked
// files included (ignored ones do not count). It is false when git does not
// answer or the KB is not a repository: a caller deciding whether it may
// discard changes must never read an error as "clean".
func (k *KB) TreeClean() bool {
	if !gitx.IsRepo(k.Root) {
		return false
	}
	status, err := gitx.Status(k.Root)
	return err == nil && strings.TrimSpace(status) == ""
}

// DiscardUncommitted returns the working tree and index to HEAD, untracked
// files included and ignored ones kept. The caller holds the git lock and has
// checked TreeClean before the write it undoes (gitWrap, D1549): on a tree that
// held someone's unsaved work this would destroy it. Known window: an outside
// edit written while the handler runs is discarded with the handler's residue.
//
// A foreign index.lock refuses the reset: the restore is retried for up to
// gitx.IndexLockWait while the lock may clear, rewriting the files from HEAD's
// blobs when the index holds nothing staged (#2190). When the lock outlasts the
// wait, the paths are remembered and the next write discards them first
// (DiscardLeftovers, #2241), so they are never swept in as external changes.
func (k *KB) DiscardUncommitted() error {
	err := gitx.DiscardChanges(k.Root)
	if err == nil {
		return nil
	}
	afterDiscardAttempt()
	// Taken before any further attempt: a restore may remove the files that tell
	// what the call left.
	dirty, _ := gitx.DirtyPaths(k.Root)
	prints := make(map[string]string, len(dirty))
	for _, p := range dirty {
		prints[p] = k.fingerprint(p)
	}
	if gitx.HasIndexLock(k.Root) == "" {
		// The lock may have cleared between the refused attempt and this look
		// (a slow git, as on Windows): that is a lock that cleared within the
		// wait, so the discard is tried again before the error stands.
		beforeDiscardRetry()
		if gitx.DiscardChanges(k.Root) == nil {
			return nil
		}
		// Still refused: the files stay, so they are recorded (#2254).
		k.recordLeftovers(prints)
		return err
	}
	deadline := time.Now().Add(gitx.IndexLockWait)
	for {
		if gitx.RestoreWithoutIndex(k.Root) == nil {
			return nil
		}
		if gitx.HasIndexLock(k.Root) == "" {
			if derr := gitx.DiscardChanges(k.Root); derr == nil {
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		if gitx.WhileWaitingForIndexLock != nil {
			gitx.WhileWaitingForIndexLock()
		}
		time.Sleep(gitx.IndexLockPoll)
	}
	k.recordLeftovers(prints)
	return err
}

// beforeDiscardRetry runs before the retried discard, a variable only so a test
// can plant a lock in that window.
var beforeDiscardRetry = func() {}

// recordLeftovers remembers the files a failed write could not take back.
func (k *KB) recordLeftovers(prints map[string]string) {
	if len(prints) == 0 {
		return
	}
	if k.leftovers == nil {
		k.leftovers = map[string]string{}
	}
	for p, f := range prints {
		k.leftovers[p] = f
	}
	fmt.Fprintf(os.Stderr, "cartographer: %d file(s) of a failed write could not be restored (index.lock held); the next write discards them\n", len(prints))
}

// guardLeftovers discards the leftovers of earlier failed writes and refuses
// with ErrLeftoversPending while any remain: the guard of every site that
// commits with git add -A (#2254). The caller holds the git lock.
func (k *KB) guardLeftovers() error {
	k.DiscardLeftovers()
	if k.LeftoversPending() {
		return ErrLeftoversPending
	}
	return nil
}

// LeftoversPending reports whether files of an earlier failed write are still
// recorded and could not be discarded yet (#2254). The caller holds the git lock.
func (k *KB) LeftoversPending() bool { return len(k.leftovers) > 0 }

// afterDiscardAttempt runs between a refused discard and the look at the lock,
// a variable only so a test can clear the lock in that window.
var afterDiscardAttempt = func() {}

// DiscardLeftovers discards, before a write begins, the files an earlier failed
// write left behind under a foreign index.lock (#2241): each path whose content
// is still what that call left goes back to HEAD, so the "external changes"
// commit never records a write that was answered "not saved". A path edited
// since is a genuine external edit and stays. The caller holds the git lock. A
// lock still held keeps the paths for the next write.
func (k *KB) DiscardLeftovers() {
	if len(k.leftovers) == 0 {
		return
	}
	var paths []string
	for p, f := range k.leftovers {
		if k.fingerprint(p) == f {
			paths = append(paths, p)
		} else {
			delete(k.leftovers, p)
		}
	}
	if len(paths) == 0 {
		return
	}
	sort.Strings(paths)
	err := gitx.RestorePaths(k.Root, paths)
	if err != nil && gitx.HasIndexLock(k.Root) == "" && !restoreMayHeal(err) {
		// The lock may have cleared just after the refusal: one more try.
		err = gitx.RestorePaths(k.Root, paths)
		if err != nil && gitx.HasIndexLock(k.Root) == "" && !restoreMayHeal(err) {
			// Not the lock (a symlink, say): no later attempt would differ, and a
			// record that never clears would refuse every write. The files are
			// plain dirty files from now on (#2254).
			fmt.Fprintf(os.Stderr, "cartographer: dropped the record of %d file(s) of an earlier failed write, they cannot be restored: %v\n", len(paths), err)
			k.leftovers = nil
			return
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: could not discard %d file(s) of an earlier failed write: %v\n", len(paths), err)
		return
	}
	fmt.Fprintf(os.Stderr, "cartographer: discarded %d file(s) left by an earlier failed write\n", len(paths))
	k.leftovers = nil
}

// fingerprint is a digest of the file at the KB-relative slash path p, "-" when
// it is absent or unreadable.
func (k *KB) fingerprint(p string) string {
	b, err := os.ReadFile(filepath.Join(k.Root, filepath.FromSlash(p)))
	if err != nil {
		return "-"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CommitPaths creates one commit containing changes to paths only, by
// authorName/authorEmail as author and committer, or by the KB's default
// identity when either is empty (D950). The per-KB lock serialises its
// staging and commit with other git operations; gitx uses a temporary index so
// unrelated dirty work remains untouched.
func (k *KB) CommitPaths(paths []string, message, authorName, authorEmail string) error {
	return k.WithGitLock(func() error { return k.commitPathsLocked(paths, message, authorName, authorEmail) })
}

// commitPathsLocked is CommitPaths for a caller that already holds the git lock.
func (k *KB) commitPathsLocked(paths []string, message, authorName, authorEmail string) error {
	if !gitx.IsRepo(k.Root) {
		return fmt.Errorf("CommitPaths: KB root is not a git repository")
	}
	if err := gitx.CommitPaths(k.Root, paths, message, authorName, authorEmail, k.gitCommandEnvAs(authorName, authorEmail)...); err != nil {
		if errors.Is(err, gitx.ErrNothingToCommit) {
			return nil
		}
		return err
	}
	// The commit went through a temporary index: the real one still holds the
	// old content of these paths and would show them as staged changes against
	// the new HEAD. Best-effort, the commit itself is made.
	_ = gitx.ResetPaths(k.Root, paths...)
	return nil
}

// gitNotFoundText is what a caller reads when the git binary is not on the
// server's PATH: the cause is the server's environment, not the repository.
const gitNotFoundText = "git was not found on the server's PATH: install git or start the server with it on the PATH"

// gitFailure is the caller-facing reason for a failed git read: the missing
// binary is named, every other failure stays "git did not answer".
func gitFailure(err error) string {
	if errors.Is(err, exec.ErrNotFound) {
		return gitNotFoundText
	}
	return "git did not answer (details in the server log)"
}

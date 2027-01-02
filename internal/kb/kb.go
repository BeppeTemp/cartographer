// Package kb implements the data plane of the OKF knowledge base.
// Handles reading, atomic writing, and initialization of a KB on the filesystem.
package kb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	gopath "path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

// Policy is the per-KB settings the server resolves from the config and the
// KB's settings.yaml. It is a value: KB.Policy returns a snapshot, so a reader
// that takes one never sees a settings refresh half applied (D775). The zero
// value is every capability off.
type Policy struct {
	// UsageStaleDays is the per-KB threshold (D326, config.KBSpec) past which
	// an artifact no client has used counts as stale in kb_status.usage and the
	// Artifacts panel. Set by serve; read it through UsageStale, which never
	// answers less than MinUsageStaleDays: there is no value that turns the
	// signal off (D906).
	UsageStaleDays int
	// ArtifactPrefix is the KB's artifact_prefix: the scope word its skills and
	// agents must start with. "" requires nothing.
	ArtifactPrefix string
	// Language is the KB's language code, "" meaning DefaultLanguage; read it
	// through KB.Language.
	Language string
}

// UsageStale is the stale-artifact threshold in days: the default when the
// policy carries none (a KB opened without serve), and never under
// MinUsageStaleDays.
func (p Policy) UsageStale() int {
	if p.UsageStaleDays <= 0 {
		return DefaultUsageStaleDays
	}
	return max(p.UsageStaleDays, MinUsageStaleDays)
}

// Policy returns the current snapshot; the zero Policy when none was set.
// Policy holds no slice or map, so the returned value is the caller's own.
func (k *KB) Policy() Policy {
	if p := k.policy.Load(); p != nil {
		return *p
	}
	return Policy{}
}

// SetPolicy replaces the snapshot whole. It stores a copy of the value.
func (k *KB) SetPolicy(p Policy) {
	k.policy.Store(&p)
}

// KB represents an open knowledge base identified by its root on the filesystem.
// Always used as *KB; never copy a KB value (sync.Mutex field).
type KB struct {
	Root string
	// AuthName is the mounted logical name used by authorization policy. It is
	// set by the transport at mount time and never contains a bearer secret.
	AuthName string

	// archiveMetaReads counts ReadArchiveMeta calls, for tests that assert a
	// read path does not parse a map descriptor more often than it must.
	archiveMetaReads atomic.Int64
	// rawReads counts ReadRaw calls, for tests that assert a listing reads
	// only the files it needs.
	rawReads atomic.Int64

	// SyncInWindow is the freshness window for SyncIn (D76/WP3): if the last
	// successful SyncIn happened less than SyncInWindow ago, SyncIn is a
	// no-op — avoids a redundant fetch+pull on every write during a burst.
	// Zero disables the window (SyncIn runs on every call). The server sets it
	// to DefaultSyncInWindow; it is not a setting (D903).
	SyncInWindow time.Duration

	// GitEnv is the per-KB environment (GIT_SSH_COMMAND, the credential
	// helper) layered onto git subprocesses — see gitx.runGitEnv. Nil means
	// "run with the process environment". It carries no identity: GitCommandEnv
	// adds the KB's default one (D950).
	GitEnv []string
	// netCancel is what CancelNetworkBy set.
	netCancel atomic.Pointer[context.Context]

	// identityRequired: a write to this KB needs a real git identity when it has
	// a remote (a local server; SetIdentityRequired).
	identityRequired bool
	// identitiesOnly: no request decides who a commit is by
	// (SetIdentitiesOnly).
	identitiesOnly bool
	// identityMissing is why the mount found no identity (NoteIdentityMissing).
	identityMissing string
	// defaultName and defaultEmail are the identity the operator configured for
	// this KB (SetDefaultIdentity, D950); empty means the server identity.
	defaultName, defaultEmail string

	// sopsAgeKey resolves the path of the SOPS age key file used to decrypt
	// this KB's secrets (SopsAgeKey). It is called on every read, so a key file
	// added to or removed from credentials_dir is seen by the next call with no
	// restart. Empty means no per-KB key: secret resolution fails clearly
	// instead of falling back to an ambient key.
	sopsAgeKey atomic.Pointer[func() string]

	// CredentialsDir is the server's credentials directory (D905), kept so
	// kb_status can say whether a key file for this KB appeared after the start
	// (D1191). Empty when the KB is not served from one.
	CredentialsDir string

	// RoleTypes are the types the access rules of this KB select by, as they
	// are now (tokens reload). Set once at serve start; nil means no rules.
	RoleTypes func() []string

	// policy is the KB's per-KB settings, one immutable snapshot replaced
	// whole (D775): read it through Policy(), write it through SetPolicy().
	policy atomic.Pointer[Policy]

	// mounts is the set of KBs mounted with this one (mounts.go), set once at
	// serve start; read it through Mounts().
	mounts mountsHolder

	// attached is what the server keeps with this KB (Attach).
	attached atomic.Value

	// detached says the server unmounted this KB (SetDetached).
	detached atomic.Bool
	// users counts the calls of other KBs that are using this one (Use);
	// -1 once sealed (Seal).
	users atomic.Int64

	// ownRebase is set while the server's own rebase runs (pullRebase).
	ownRebase atomic.Bool

	// crossDigest memoizes CrossInboundDigest (crosslink_resolve.go).
	crossDigest crossDigestMemo

	// SiblingRoots maps every other KB the same server mounts to its absolute
	// root (D316). Set by the HTTP server at mount time when it mounts more
	// than one KB; nil otherwise. Lint reads it for cross_kb_path: an
	// artifact hard-coding a sibling's local path breaks on every other
	// machine. Injected rather than discovered, so lint stays a function of
	// its inputs.
	SiblingRoots map[string]string

	// Discovered is true when the KB was
	// found by scanning the data directory rather than declared in a kbs[]
	// entry, in which case every per-KB setting sits at its zero value and no
	// configuration can change that without adding the entry.
	//
	// It exists so kb_status can answer "what am I allowed to do in this KB,
	// and what is switched off" — a question an agent could not previously ask
	// from any client surface (D151).
	Discovered bool

	// foreignTree is the verdict of kb.CheckForeignTree for a mounted code
	// repository (SetForeignTree); nil for an ordinary KB.
	foreignTree atomic.Pointer[ForeignMount]

	// SyncOutDebounce is the debounce window for the async push worker
	// (D76/WP4): when > 0, gitWrap calls SchedulePush instead of SyncOut
	// inline, taking the push off the critical path of a write response.
	// The worker waits SyncOutDebounce after the last SchedulePush signal
	// before actually pushing, coalescing a burst of writes into one push.
	// With zero gitWrap calls SyncOut inline, and only a retry (RetryPush)
	// starts the worker — see pushworker.go. The server sets it to DefaultSyncOutDebounce, or to zero on
	// a platform that freezes an idle instance (SyncOutDebounceFor); it is not a
	// setting (D903).
	SyncOutDebounce time.Duration

	// OnPushConflict, if set, is invoked by the async push worker (see
	// pushworker.go, doAsyncPush) when SyncOut hits a rebase conflict, so
	// the caller (mcpserver.RegisterKBTools wires this at registration
	// time) can route it through the same conflict-registry/degraded
	// handling used for synchronous pushes. It is called with the KB git lock
	// held (it must not take it, nor call a hook). If nil, the worker only logs
	// the conflict to stderr.
	OnPushConflict func(*gitx.RebaseConflictError)

	// SettingsReload re-resolves this KB's effective settings from its
	// settings.yaml (D746). Set by serve; RefreshSettings calls it when the
	// file changed. It stores a new Policy snapshot (D775), so it may run
	// at any time.
	SettingsReload func(*KB)
	// SettingsRealign and SettingsRealignReason are the realignment serve ran
	// at start (RealignSettings). A pull that finds an unpushed realign
	// commit in conflict with a remote edit of settings.yaml takes the remote
	// file and runs it again on top (#2728). Nil: no realign, the conflict is
	// registered as for any artifact.
	SettingsRealign       func([]byte) ([]byte, settingschema.Report, error)
	SettingsRealignReason string
	settingsMu            sync.RWMutex
	settingsInfo          SettingsInfo
	settingsStamp         string

	// relMemo is the memory of Relations and NormalizedOrigin.
	relMemo relationsMemo
	// relSnap is the last answer of git, readable without waiting (PeekRelations).
	relSnap relationsSnap

	// OnSyncIn, if set, runs under the git lock after a sync, a push retry or
	// a conflict merge that brought commits (afterPull). One conflict
	// resolution may run it twice. mcpserver uses it to reconcile derived
	// indexes with pulled KB files.
	OnSyncIn func()

	mu sync.Mutex // serialises git operations (see gitsync.go)

	// leftovers are the files a failed write could not take back (#2241), by
	// path, with a fingerprint of what the failed call left there; guarded by
	// the git lock.
	leftovers map[string]string

	// maintenanceFailed is when git's maintenance last failed, and
	// maintainRepo replaces gitx.Maintain in a test (Maintain, pushworker.go);
	// the first is guarded by the git lock.
	maintenanceFailed time.Time
	maintainRepo      func(ctx context.Context, dir string) error
	// maintMu guards what StopMaintenance needs to end a run: the run in
	// progress (nil when none) and the door it closes for later ones.
	maintMu      sync.Mutex
	maintStopped bool
	maintCancel  context.CancelFunc
	maintDone    chan struct{}

	// procLockHeld is set while this KB holds the advisory lock file
	// (lockfile.go), so WithGitLock does not wait on a lock its own process
	// already holds: `cartographer import` takes it for the whole run and
	// commits through WithGitLock, which otherwise waited out the full timeout.
	procLockHeld atomic.Bool

	// settled is what DropSettledConflicts removed and has not conflicted
	// again, so an answer can still name it. Memory only; settledMu because
	// conflicts_list reads it without the git lock.
	settledMu sync.Mutex
	settled   []SettledConflict

	// lastSyncIn is the timestamp of the last successful SyncIn (fetch+pull).
	// Read-side sync checks it before taking mu, so lastSyncInMu protects this
	// small freshness cache independently of the git-operation lock. Zero value
	// means "never synced".
	lastSyncInMu sync.RWMutex
	lastSyncIn   time.Time
	// lastFetchFail is when SyncIn's fetch last failed (same lock). Reads skip
	// the fetch for ReadFetchBackoff after it, so a remote that is down costs
	// one bounded fetch, not one per queued call (#348).
	lastFetchFail time.Time
	// remoteDefault is the canonical branch last resolved by a sync (same
	// lock): the server's override when it sets one (branchOverride, D1093),
	// else the `branch` setting of the default branch when it sets one
	// (branchSource, D335, D903), otherwise the remote's default branch, "" when
	// unknown (D264).
	remoteDefault string
	// branchSource is where remoteDefault came from at the last sync
	// (BranchSource*); "" before the first one.
	branchSource string
	// branchOverride is `kbs[].branch` of the server file (SetBranchOverride,
	// D1093); "" when the server does not override. Same lock.
	branchOverride string
	// leavingBranch is the override ChangeBranchOverride is moving off; under
	// the git lock.
	leavingBranch string
	// gitattrsChecked records that ensureGitAttributes ran in this process
	// (D311). Guarded by mu, the git-operation lock.
	gitattrsChecked bool

	gitStatusMu sync.RWMutex
	gitStatus   GitStatus
	// lastPushAt is when a push last succeeded in this process (zero: none
	// yet). It is deliberately NOT inside gitStatus: setGitStatus replaces
	// that whole struct on every transition, so a failure would erase it.
	// Guarded by gitStatusMu.
	lastPushAt time.Time

	// pushMu guards all async-push-worker bookkeeping below (see
	// pushworker.go). It is a distinct lock from mu/WithGitLock, which the
	// worker acquires separately (and only around the actual SyncOut call,
	// never while holding pushMu) — see doAsyncPush.
	pushMu sync.Mutex

	// graphMu guards graph, the stat-validated link-graph cache (D241). The
	// views it publishes are immutable, so readers hold it only to validate.
	graphMu sync.Mutex
	graph   *graphCache
	// prMu guards prCache, the whole-KB PageRank percentiles of one graph
	// view generation (D251).
	prMu    sync.Mutex
	prCache *pageRankPercentiles
	// rankMu guards rankMemo, the snapshot's PageRank and communities of one
	// graph view generation, per visible set (snapshotrank.go).
	rankMu   sync.Mutex
	rankMemo *rankMemo
	rankRuns int
	// retireMu guards retireCache, the parsed root log (Retirements, D820).
	retireMu    sync.Mutex
	retireCache *retirementCache
	// movesMu guards movesCache, the recorded moves of the git history (RecordedMoves).
	movesMu    sync.Mutex
	movesCache *movesCache
	// pushStarted is true once the worker goroutine has been launched
	// (lazily, on the first SchedulePush). FlushPush checks this without
	// starting the worker, so it stays a no-op — and starts no goroutine —
	// when SchedulePush was never called.
	pushStarted bool
	// pushStop makes the worker return when idle (StopPushWorker).
	pushStop bool
	// pushWake nudges the worker to promptly re-read the state below
	// instead of waiting out a timer or blocking; it carries no
	// information of its own (see the package comment in pushworker.go for
	// why authoritative state lives here rather than in channel sends).
	pushWake chan struct{}
	// pushPending is true when a write has been signalled (SchedulePush)
	// but not yet pushed.
	pushPending bool
	// pushLastSignal is the time of the most recent SchedulePush call;
	// the worker debounces SyncOutDebounce after this timestamp, and every
	// new signal extends it (trailing-edge debounce/coalescing).
	pushLastSignal time.Time
	// pushRunning is true while doAsyncPush is actually executing SyncOut.
	pushRunning bool
	// pushForce, set by FlushPush, tells the worker to push immediately
	// rather than waiting out the remaining debounce window.
	pushForce bool
	// pushWaiters are FlushPush callers that found a write pending: they wait
	// for the next push to start and finish, because a push already in flight
	// may have read HEAD before that write.
	pushWaiters []chan struct{}
	// pushRunWaiters are the waiters of the push executing now: the ones
	// taken from pushWaiters when it started, plus FlushPush callers that
	// found nothing pending while it ran. Closed when that push completes.
	pushRunWaiters []chan struct{}
}

// RoleSelectsType reports whether an access rule of this KB selects by the
// type, in any case.
func (k *KB) RoleSelectsType(typ string) bool {
	return k.RoleTypes != nil && slices.ContainsFunc(k.RoleTypes(), func(t string) bool { return strings.EqualFold(t, typ) })
}

// GitStatus is the durable-in-process snapshot exposed by sync_status.
// UnpushedCommits is nil when no trustworthy remote-tracking comparison exists.
type GitStatus struct {
	State     string `json:"state"`
	LastError string `json:"last_error,omitempty"`
	// LastErrorNeutral is LastError reworded for a reader that is not the
	// server's operator, when the error offers one (ErrIdentityRejected, D1101);
	// "" otherwise. Never serialised. TRAP: LastError itself is compared by
	// prefix (clearDivergedStatus, gitsync.go), so it always stays the full text.
	LastErrorNeutral string `json:"-"`
	// LastRemedy is Remedy decided from the whole output of the failed push, not
	// from the bounded LastError. Never serialised.
	LastRemedy      string     `json:"-"`
	refused         bool       // only a person can settle the push: RetryPush waits longer
	openRebase      bool       // LastError refuses an open rebase: it ends with it
	LastAttemptAt   *time.Time `json:"last_attempt_at,omitempty"`
	HeadSHA         string     `json:"head_sha,omitempty"`
	UnpushedCommits *int       `json:"unpushed_commits"`
	// BehindCommits is how far HEAD is behind the remote-tracking ref as of
	// the last fetch (no network on read); nil when unknown.
	BehindCommits *int `json:"behind_commits"`
	// LastPushAt is the last successful push since this process started (nil
	// after a restart until the next push); LastSyncInAt is the last
	// successful fetch+pull, i.e. how fresh BehindCommits is.
	LastPushAt   *time.Time `json:"last_push_at"`
	LastSyncInAt *time.Time `json:"last_sync_in_at"`
	Attempts     int        `json:"attempts"`
	// Branch is the checked-out branch ("" when HEAD is detached).
	Branch string `json:"branch,omitempty"`
	// RemoteDefaultBranch is the KB's canonical branch as last resolved from
	// the remote ("" when unknown); a Branch that differs blocks writes (D264).
	RemoteDefaultBranch string `json:"remote_default_branch,omitempty"`
	// BranchSource says where the canonical branch comes from: "server"
	// (`kbs[].branch` of the server file, D1093), "settings" (the `branch` of
	// settings.yaml on the default branch, D335, D903) or "remote" (the remote's
	// default, D264).
	BranchSource string `json:"branch_source,omitempty"`
}

// SetGitStatus records a status transition without taking the git-operation lock.
func (k *KB) SetGitStatus(state string, err error) {
	k.setGitStatus(state, err, 0)
}

func (k *KB) setGitStatus(state string, err error, attempts int) {
	now := time.Now().UTC()
	s := GitStatus{State: state, LastAttemptAt: &now, Attempts: attempts}
	if err != nil {
		s.LastError = err.Error()
		s.LastRemedy = Remedy(gitx.RemoteText(err))
		var neutral interface{ NeutralText() string }
		if errors.As(err, &neutral) {
			s.LastErrorNeutral = neutral.NeutralText()
		}
		var protected *ErrProtectedBranch
		var identity *ErrIdentityRejected
		var refused *ErrPushRefused
		var diverged *BranchDivergedError
		s.refused = errors.As(err, &protected) || errors.As(err, &identity) || errors.As(err, &refused) || errors.As(err, &diverged)
		var rebase *ErrRebaseStatePresent
		s.openRebase = errors.As(err, &rebase)
	}
	if sha, shaErr := gitx.HeadSHA(k.Root); shaErr == nil {
		s.HeadSHA = sha
	}
	if branch, _ := gitx.Branch(k.Root); branch != "" {
		if a, b, known, countErr := gitx.AheadBehind(k.Root, "origin", branch); countErr == nil && known {
			s.UnpushedCommits, s.BehindCommits = &a, &b
		}
	}
	k.gitStatusMu.Lock()
	k.gitStatus = s
	k.gitStatusMu.Unlock()
}

// recordPushSuccess stamps the time a push succeeded (see lastPushAt).
func (k *KB) recordPushSuccess() {
	k.gitStatusMu.Lock()
	k.lastPushAt = time.Now().UTC()
	k.gitStatusMu.Unlock()
}

// GitStatusSnapshot recomputes divergence for an accurate post-restart view.
func (k *KB) GitStatusSnapshot() GitStatus {
	k.gitStatusMu.RLock()
	s := k.gitStatus
	k.gitStatusMu.RUnlock()
	if s.State == "no_remote" {
		// A cached no_remote is stale once the clone has an origin (kb attach
		// added one while the server ran): recompute it as the empty state is.
		if _, ok := k.hasRemote(); ok {
			s.State = ""
		}
	}
	if s.State == "" {
		if !gitx.IsRepo(k.Root) {
			s.State = "disabled"
		} else if _, ok := k.hasRemote(); !ok {
			s.State = "no_remote"
		} else {
			s.State = "clean"
		}
	}
	if sha, err := gitx.HeadSHA(k.Root); err == nil {
		s.HeadSHA = sha
	}
	// A stored refusal over an open rebase ends with the rebase. The state is
	// read before the flag, as in withOpenRebase.
	if s.openRebase {
		if _, open := gitx.RebaseInProgress(k.Root); !open || k.ownRebase.Load() {
			s = s.withoutFailure()
		}
	}
	s.UnpushedCommits, s.BehindCommits = nil, nil
	if branch, _ := gitx.Branch(k.Root); branch != "" {
		if n, b, known, err := gitx.AheadBehind(k.Root, "origin", branch); err == nil && known {
			s.UnpushedCommits, s.BehindCommits = &n, &b
			if k.failureIsOver(s, n) {
				s = s.withoutFailure()
			}
			if s.State == "clean" && n > 0 {
				s.State = "pending"
			}
		}
	}
	k.gitStatusMu.RLock()
	if p := k.lastPushAt; !p.IsZero() {
		utc := p.UTC()
		s.LastPushAt = &utc
	}
	k.gitStatusMu.RUnlock()
	s.LastSyncInAt = nil
	if t := k.lastSyncInAt(); !t.IsZero() {
		utc := t.UTC()
		s.LastSyncInAt = &utc
	}
	s.Branch, _ = gitx.Branch(k.Root)
	s.RemoteDefaultBranch = k.RemoteDefaultBranch()
	s.BranchSource = k.BranchSource()
	return k.withOpenRebase(s)
}

// withOpenRebase is s as failed while a rebase state is in the clone, whatever
// the state kept in memory says (nothing after a restart). It is looked up at
// each call and never stored, so it ends when the operator ends the rebase.
func (k *KB) withOpenRebase(s GitStatus) GitStatus {
	// The flag is read after the state; the state is read again because the
	// server's rebase may have ended, clearing the flag, between the two.
	if _, open := gitx.RebaseInProgress(k.Root); !open || k.ownRebase.Load() {
		return s
	}
	err := k.checkRebaseState()
	if err == nil {
		return s
	}
	s.State, s.LastError, s.LastErrorNeutral, s.refused = "failed", err.Error(), "", false
	s.LastRemedy = Remedy(s.LastError)
	return s
}

// MarkPushPending keeps an existing failure visible until a push succeeds,
// and so a "degraded" write on the local base after a failed fetch (D311).
func (k *KB) MarkPushPending() {
	k.gitStatusMu.Lock()
	if k.gitStatus.State != "failed" && k.gitStatus.State != "degraded" {
		k.gitStatus = GitStatus{State: "pending"}
	}
	k.gitStatusMu.Unlock()
}

// DataRoot returns the conceptual root of the KB (index.md, log.md, archives).
// Concept paths resolved via ResolvePath are anchored here, not at Root.
// Siblings of data/ (skills/, services/) live directly under Root.
func (kb *KB) DataRoot() string {
	return filepath.Join(kb.Root, "data")
}

// ConceptData holds the result of reading a concept.
type ConceptData struct {
	Content        string
	FrontmatterRaw string
	Body           string
	ContentHash    string
}

// Open opens an existing KB by verifying that index.md exists at the root.
// As a side effect it self-migrates the local git-exclude entry for
// .cartographer/ (D62, ensureInfoExclude) — best-effort, so existing KBs
// created before D62 pick it up on first Open with no operator action.
func Open(root string) (*KB, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("Open: %w", err)
	}
	indexPath := filepath.Join(abs, "data", "index.md")
	if _, err := os.Stat(indexPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("%w: %s is not a valid KB (missing data/index.md)", okf.ErrNotFound, abs)
	}
	_ = ensureInfoExclude(abs, ".cartographer/")
	// The advisory process lock is local state too (D155): never versioned, and
	// excluded the same way rather than through a tracked .gitignore.
	_ = ensureInfoExclude(abs, LockFileName)
	excludeAgentStateDirs(abs)
	excludeJunk(abs)
	return &KB{Root: abs}, nil
}

// InitWithIdentity is Init with an explicit author for the KB's initial commit.
// `cartographer kb create` uses it: the initial commit is the one a forge with
// an author-membership push rule rejects, and by then the scaffold already
// exists, so the identity has to be right the first time (D156).
// An empty name or email falls back to the server identity. The author is the
// committer of that commit too (D950).
func InitWithIdentity(root, authorName, authorEmail string) (*KB, error) {
	return initKB(root, authorName, authorEmail, nil)
}

// InitWithSettings is InitWithIdentity for a new KB that also gets settings as
// its settings.yaml (D746), in the initial commit. kb cannot render the file
// itself: the key table is the config schema, and config imports this package.
func InitWithSettings(root, authorName, authorEmail string, settings []byte) (*KB, error) {
	return initKB(root, authorName, authorEmail, settings)
}

// Init initializes a new KB by creating the minimal skeleton:
// data/{index.md,log.md}, skills/, services/, agents/, hooks/.
// If the KB already exists (data/index.md present) it is a no-op.
//
// agents/ and hooks/ are provisioning kinds (internal/provisioning, D48):
// agents/<name>.md is a single-file Claude subagent (source format — translated
// to OpenCode's native frontmatter at materialization time, D55), hooks/<name>/
// is a directory (script + hook.json). Both are optional — a KB predating D48
// with no agents/ or hooks/ directory simply yields zero artifacts of that
// kind (see provisioning.BuildManifest), so this is not a breaking change
// for existing KBs.
//
// Init generates only content directories — no AGENTS.md, no .gitignore
// (D62): the KB is always mediated by the server, never edited directly by
// an agent, so the soft agent-contract file was pure noise. Local-only state
// (.cartographer/) is excluded via .git/info/exclude instead (see
// ensureInfoExclude), never via a versioned .gitignore.
// The initial commit is the server identity's (ServerIdentity).
func Init(root string) (*KB, error) {
	return initKB(root, "", "", nil)
}

// initKB is the one body of Init, InitWithIdentity and InitWithSettings. What
// differs between them travels as arguments, never as package state: several
// KBs are scaffolded at the same time.
func initKB(root, authorName, authorEmail string, settings []byte) (*KB, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("Init: %w", err)
	}

	// Create the top-level layout: data/ (concept root) plus its siblings.
	dataDir := filepath.Join(abs, "data")
	for _, d := range []string{dataDir,
		filepath.Join(abs, "skills"),
		filepath.Join(abs, "services"),
		filepath.Join(abs, "agents"),
		filepath.Join(abs, "hooks"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("Init: mkdir %s: %w", filepath.Base(d), err)
		}
	}

	// The root index carries the KB's name (D144): on a client that flattens
	// the MCP tool namespace, atlas_overview's first line is what lets an
	// agent notice it is reading the wrong KB. Only on creation — an existing
	// index.md is never rewritten.
	indexPath := filepath.Join(dataDir, "index.md")
	created := false
	if _, err := os.Stat(indexPath); os.IsNotExist(err) {
		created = true
		name := filepath.Base(abs)
		indexContent := "---\ntype: Index\ntitle: " + name + "\n---\n# " + name + "\n\nKB initialized.\n"
		if err := writeFileAtomic(indexPath, []byte(indexContent)); err != nil {
			return nil, fmt.Errorf("Init: write data/index.md: %w", err)
		}
	}

	logPath := filepath.Join(dataDir, "log.md")
	if _, err := os.Stat(logPath); os.IsNotExist(err) {
		if err := writeFileAtomic(logPath, []byte("# Log\n\n")); err != nil {
			return nil, fmt.Errorf("Init: write data/log.md: %w", err)
		}
	}

	// data/.gitignore (D316): junk an editor or an interpreter leaves behind
	// stays out of the KB from the first commit. Only for a KB this call
	// creates (no root index yet): Init on an existing KB must not leave an
	// untracked file for an unrelated write to commit.
	ignorePath := filepath.Join(dataDir, ".gitignore")
	if _, err := os.Lstat(ignorePath); created && os.IsNotExist(err) {
		if err := writeFileAtomic(ignorePath, []byte(dataGitignore())); err != nil {
			return nil, fmt.Errorf("Init: write data/.gitignore: %w", err)
		}
	}

	// instructions.md (D325): a KB born healthy has the curated half of its
	// generated agent instructions from the first session, and the
	// missing_instructions lint never fires on it. Only for a KB this call
	// creates, and before the initial commit so it is versioned with it. It
	// carries no `preamble: none` directive: that would drop the operational bullets.
	// settings.yaml (D746), when the caller supplied one: the commented list of
	// what a KB may carry, versioned with the initial commit. Same condition.
	if settingsPath := filepath.Join(abs, SettingsFile); settings != nil {
		if _, err := os.Lstat(settingsPath); created && os.IsNotExist(err) {
			if err := writeFileAtomic(settingsPath, settings); err != nil {
				return nil, fmt.Errorf("Init: write %s: %w", SettingsFile, err)
			}
		}
	}
	instrPath := filepath.Join(abs, "instructions.md")
	if _, err := os.Lstat(instrPath); created && os.IsNotExist(err) {
		if err := writeFileAtomic(instrPath, []byte(defaultInstructionsContent)); err != nil {
			return nil, fmt.Errorf("Init: write instructions.md: %w", err)
		}
	}

	// Initialize the KB as a git repository (best-effort).
	// The KB remains valid even if git is unavailable or init fails.
	// WriteConcept does NOT auto-commit: commits remain an explicit operation (commit_gate).
	// An existing repository with an unborn HEAD — the clone of an empty
	// remote that server bootstrap produces — gets the same treatment as a new
	// one: HEAD pinned to main and an initial commit. Skipping it left the KB
	// on whatever branch the host's git named, with nothing to push, and the
	// first sync failing on a missing remote ref (D264).
	if !gitx.IsRepo(abs) || gitx.HeadUnborn(abs) {
		if initErr := gitx.Init(abs); initErr == nil {
			// Initial commit. Its error is returned (only ErrNothingToCommit is
			// benign): swallowing it left `kb create` pushing a branch that does
			// not exist, and the push error blamed authentication (D265).
			// The author is the caller's (InitWithIdentity) when it supplied one:
			// a forge with an author push rule rejects the product default, and
			// the rejection lands on the very first push (D156).
			// .gitattributes is part of the initial commit (D311): it gives
			// log.md the union merge on every clone, which a file in
			// .git/info/attributes would not. Only on a new repository —
			// on an existing one it would be left uncommitted.
			if _, err := writeGitAttributes(abs); err != nil {
				return nil, fmt.Errorf("Init: write %s: %w", gitAttributesFile, err)
			}
			name, email := authorName, authorEmail
			if name == "" || email == "" {
				name, email = ServerIdentity()
			}
			// The init author is its committer too (D950): a forge with a
			// membership rule checks both.
			if err := gitx.Commit(abs, "init: KB initialized", name, email, IdentityGitEnv(name, email)...); err != nil && !errors.Is(err, gitx.ErrNothingToCommit) {
				return nil, fmt.Errorf("Init: initial commit: %w", err)
			}
		}
	}

	// Exclude .cartographer/ (local index/conflict state) via .git/info/exclude —
	// requires .git/ to exist, hence after the git-init step above. Never versioned
	// (D62): unlike a tracked .gitignore, this needs no commit and leaves no trace
	// for a remote clone.
	_ = ensureInfoExclude(abs, ".cartographer/")
	// The advisory process lock is local state too (D155): never versioned, and
	// excluded here as well as in Open so it can never show up as a dirty working
	// tree — which would be committed by the next write.
	_ = ensureInfoExclude(abs, LockFileName)
	excludeAgentStateDirs(abs)
	excludeJunk(abs)

	return &KB{Root: abs}, nil
}

// agentStateDirs are the directories agent clients and their plugins write
// into their working directory (session state, replay logs, project config).
// An agent whose shell cwd is inside a KB clone leaves them there, at any
// depth, and the external-changes commit (D357) would version and push them
// (#757). A pattern without a leading slash matches at every level. Excluding
// never untracks a path already committed.
var agentStateDirs = []string{
	".omc/", ".claude/", ".codex/", ".kiro/", ".opencode/", ".crush/", ".gemini/", ".cursor/", ".pi/",
}

// excludeAgentStateDirs adds agentStateDirs to .git/info/exclude, best-effort
// like the other entries.
func excludeAgentStateDirs(kbDir string) {
	for _, d := range agentStateDirs {
		_ = ensureInfoExclude(kbDir, d)
	}
}

// excludeJunk adds JunkPatterns to .git/info/exclude, best-effort. data/.gitignore
// covers the concept root only (D62 removed the root one), so a Finder
// .DS_Store at the KB root was committed by the external-changes commit (D357)
// and then reported as junk_file (#1377). Local and never versioned, it covers
// the whole tree and every KB self-migrates on Init and Open. A path already
// tracked stays tracked: junk_file's repair untracks it.
func excludeJunk(kbDir string) {
	for _, p := range JunkPatterns {
		_ = ensureInfoExclude(kbDir, p)
	}
}

// ensureInfoExclude adds entry to <kbDir>/.git/info/exclude if not already
// present (idempotent, exact line match; creates .git/info/ if missing).
// This is git's local-only ignore mechanism (D62): unlike .gitignore it is
// never versioned, so KB-local state (e.g. .cartographer/) never enters
// history and needs no commit. No-op, silently, if kbDir is not a git
// repository, or if .git is not a plain directory — e.g. a "gitdir: ..."
// pointer file, as used by git worktrees — a case intentionally left
// unhandled here.
func ensureInfoExclude(kbDir, entry string) error {
	gitDirInfo, statErr := os.Stat(filepath.Join(kbDir, ".git"))
	if statErr != nil || !gitDirInfo.IsDir() {
		return nil
	}

	infoDir := filepath.Join(kbDir, ".git", "info")
	if err := os.MkdirAll(infoDir, 0o755); err != nil {
		return fmt.Errorf("ensureInfoExclude: mkdir .git/info: %w", err)
	}

	excludePath := filepath.Join(infoDir, "exclude")
	data, readErr := os.ReadFile(excludePath)
	existing := ""
	if readErr == nil {
		existing = string(data)
	} else if !os.IsNotExist(readErr) {
		return fmt.Errorf("ensureInfoExclude: read exclude: %w", readErr)
	}

	for _, line := range strings.Split(existing, "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}

	newContent := existing
	if len(newContent) > 0 && !strings.HasSuffix(newContent, "\n") {
		newContent += "\n"
	}
	newContent += entry + "\n"
	return os.WriteFile(excludePath, []byte(newContent), 0o644)
}

// ServicesNamespace is the first ID segment of the service-descriptor
// namespace; the value lives in okf (see okf.ServicesNamespace) so that client
// packages can read it without linking the data plane. The reserved map names
// are okf.ReservedMapNames.
const ServicesNamespace = okf.ServicesNamespace

// reservedMapError is the refusal for a reserved map name: it names the set,
// says where documented services live and offers a name that passes the
// kebab-case check, so the agent can act on it in one call.
func reservedMapError(name string) error {
	return fmt.Errorf("%w: map name %q is reserved for service descriptors (the KB-root %s/ namespace); reserved names: %s. Documented services are written as pages under %s/<id> (type Service), not in a map; for other notes choose another name, e.g. service-notes",
		okf.ErrInvalidPath, name, ServicesNamespace, strings.Join(okf.ReservedMapNames, ", "), ServicesNamespace)
}

// ReservedMapError is reservedMapError for callers outside the package
// (concept_archive refuses a reserved target with map_create's message).
func ReservedMapError(name string) error { return reservedMapError(name) }

func isReservedMapName(name string) bool {
	for _, r := range okf.ReservedMapNames {
		if name == r {
			return true
		}
	}
	return false
}

// ResolvePath resolves a concept path relative to the KB data root, verifying:
//   - no escape from the base (../)
//   - no absolute path
//
// Paths are anchored at DataRoot() (the conceptual root) by default. The
// services/ tree is a first-class concept root included in WalkConcepts but
// lives as a sibling of data/ under Root, so it is anchored at Root.
func (kb *KB) ResolvePath(relPath string) (string, error) {
	// Defence in depth: a path that is not canonical is refused here too, so a
	// caller that skipped okf.ValidateID cannot reach a different file than the
	// one the authorizer judged. "." (the data root itself) is the one exception.
	// Internal callers build relPath with filepath.Join, so on Windows it carries
	// backslashes: the check runs on its slash form. A tool's id never reaches
	// here with a backslash, since okf.ValidateID refuses it on the id first.
	if relPath != "." {
		if err := okf.ValidateID(filepath.ToSlash(relPath)); err != nil {
			return "", fmt.Errorf("%w: %s", err, relPath)
		}
	}
	return safeJoin(kb.baseFor(relPath), relPath)
}

// baseFor is the directory a concept-relative path is anchored at: Root for
// the services/ namespace, DataRoot() otherwise. ResolvePath and the symlink
// guard of resolveConceptRelPath both use it so they cannot drift.
func (kb *KB) baseFor(relPath string) string {
	clean := filepath.Clean(relPath)
	if clean == ServicesNamespace || strings.HasPrefix(clean, ServicesNamespace+string(os.PathSeparator)) {
		return kb.Root
	}
	return kb.DataRoot()
}

// ResolveRootPath resolves a path relative to the KB root (kb.Root itself,
// not DataRoot()), verifying the same invariants as ResolvePath (no absolute
// path, no escape from the base). Used by the provisioning-artifact tools
// (skills/, agents/, hooks/, mcp/, instructions.md — D71), which live at the
// KB root as siblings of data/, not inside it.
func (kb *KB) ResolveRootPath(relPath string) (string, error) {
	return safeJoin(kb.Root, relPath)
}

// safeJoin joins relPath onto base after cleaning it, rejecting absolute
// paths and any path that would resolve outside base (e.g. via "../").
// Factored out of ResolvePath so ResolveRootPath (D71) shares the exact same
// guard instead of duplicating it.
func safeJoin(base, relPath string) (string, error) {
	if isAbsAnyPlatform(relPath) {
		return "", fmt.Errorf("%w: absolute path not allowed: %s", okf.ErrInvalidPath, relPath)
	}
	abs := filepath.Join(base, relPath)
	rel, err := filepath.Rel(base, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%w: path escapes root: %s", okf.ErrInvalidPath, relPath)
	}
	return abs, nil
}

// isAbsAnyPlatform reports whether relPath is absolute in *either* platform's
// spelling. filepath.IsAbs alone answers only for the host, and a KB path is
// not a host path: "/etc/passwd" is a leading-slash escape that a Windows host
// would call relative and happily join onto the KB root, and `C:\Windows\...`
// the same on unix. A KB path is always relative and slash-separated, so
// anything that looks absolute anywhere is rejected everywhere.
func isAbsAnyPlatform(relPath string) bool {
	if relPath == "" {
		return false
	}
	if relPath[0] == '/' || relPath[0] == '\\' {
		return true
	}
	if len(relPath) >= 3 && relPath[1] == ':' && (relPath[2] == '/' || relPath[2] == '\\') {
		c := relPath[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	return filepath.IsAbs(relPath)
}

// readRawHook, when non-nil, is called with every path ReadRaw is asked for.
// It is nil in production and set only from export_test.go, so a test can
// prove which files an operation reads (D248).
var readRawHook func(relPath string)

// ReadRaw reads the text of a file by its path relative to the KB root.
func (kb *KB) ReadRaw(relPath string) (string, error) {
	kb.rawReads.Add(1)
	if readRawHook != nil {
		readRawHook(relPath)
	}
	abs, err := kb.ResolvePath(relPath)
	if err != nil {
		return "", err
	}
	data, err := readFileRetrying(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%w: %s", okf.ErrNotFound, relPath)
		}
		return "", fmt.Errorf("ReadRaw %s: %w", relPath, err)
	}
	return string(data), nil
}

// ReadIndex reads the contents of index.md in a folder (path relative to root).
// If folderRelPath is empty, reads the root index.md.
func (kb *KB) ReadIndex(folderRelPath string) (string, error) {
	var indexRel string
	if folderRelPath == "" || folderRelPath == "." {
		indexRel = "index.md"
	} else {
		indexRel = gopath.Join(folderRelPath, "index.md")
	}
	return kb.ReadRaw(indexRel)
}

// IndexHash reads the root or a Map/Journal's curated index.md — the same
// "path" convention as ReadIndex (empty/"." = root) — and returns its
// content alongside its content-hash. It is the bounded read half of the
// index-patch data plane (D122 WP1): unlike ReadIndex, which serves any
// folder including an expanded concept's own index.md, IndexHash accepts
// only the root and an existing Map/Journal descriptor (see
// curatedIndexRelPath) and is what index_patch reads before applying an
// edit.
func (kb *KB) IndexHash(path string) (content, hash string, err error) {
	relPath, err := kb.curatedIndexRelPath(path)
	if err != nil {
		return "", "", err
	}
	content, err = kb.ReadRaw(relPath)
	if err != nil {
		return "", "", err
	}
	return content, okf.ContentHash(content), nil
}

// PatchIndex atomically replaces the content of a root or Map/Journal curated
// index.md — the bounded write half of IndexHash (D122 WP1). ifMatch must
// equal the index's current content-hash (as returned by IndexHash); a
// mismatch fails with ErrStaleWrite and leaves the file untouched. newContent
// is the full, already-materialized replacement text — the MCP layer applies
// old_string/new_string edits before calling this, the same division of
// labor WriteConcept/concept_patch use. Returns the new content-hash.
func (kb *KB) PatchIndex(path, ifMatch, newContent string) (string, error) {
	relPath, err := kb.curatedIndexRelPath(path)
	if err != nil {
		return "", err
	}
	absPath, err := kb.ResolvePath(relPath)
	if err != nil {
		return "", err
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%w: %s", okf.ErrNotFound, relPath)
		}
		return "", fmt.Errorf("PatchIndex: read %s: %w", relPath, err)
	}
	if okf.ContentHash(string(data)) != ifMatch {
		return "", fmt.Errorf("%w", okf.ErrStaleWrite)
	}

	if newContent != "" && !strings.HasSuffix(newContent, "\n") {
		newContent += "\n"
	}
	if err := writeFileAtomic(absPath, []byte(newContent)); err != nil {
		return "", fmt.Errorf("PatchIndex: %w", err)
	}
	return okf.ContentHash(newContent), nil
}

// curatedIndexRelPath resolves an index-patch "path" argument (root when
// empty, or a Map/Journal name) to its index.md, relative to the data root —
// the bounded resolution shared by IndexHash and PatchIndex (D122 WP1). It
// accepts only:
//   - the root index (""/"."): "index.md";
//   - an existing Map/Journal's index ("<name>", one segment): "<name>/index.md",
//     provided "<name>" carries a _map.md/_archive.md descriptor
//     (mapDescriptorRelPath).
//
// Everything else is rejected: a nested/multi-segment path, a Map/Journal
// name with no descriptor, or a symlink anywhere along the resolved path
// (rejectSymlinkPath) — ResolvePath's existing traversal/absolute-path
// guard applies transitively since every returned path is reconstructed from
// a validated single segment, never echoed from the caller directly. A path
// that names an existing expanded concept's own index ("<map>/<concept>",
// two segments) is redirected with an actionable error instead of silently
// falling through to "not a Map/Journal": that index belongs to
// concept_patch, not this primitive.
func (kb *KB) curatedIndexRelPath(path string) (string, error) {
	clean := strings.Trim(filepath.ToSlash(filepath.Clean(strings.ReplaceAll(path, "\\", "/"))), "/")
	if clean == "." {
		clean = ""
	}

	if clean == "" {
		if err := rejectSymlinkPath(kb.DataRoot(), "index.md"); err != nil {
			return "", err
		}
		return "index.md", nil
	}

	segments := strings.Split(clean, "/")
	if len(segments) == 2 {
		if _, expanded, err := kb.resolveConceptRelPath(okf.ConceptID(clean), false); err == nil && expanded {
			return "", fmt.Errorf("expanded_index: %s/index.md belongs to expanded concept %q; use concept_patch(id=%q) instead", clean, clean, clean)
		}
	}
	if len(segments) != 1 {
		return "", fmt.Errorf("%w: %q is not the root or a Map/Journal index", okf.ErrInvalidPath, path)
	}

	archive := segments[0]
	if _, err := okf.PathToID(archive + ".md"); err != nil {
		return "", fmt.Errorf("%w: invalid map/journal name %q", okf.ErrInvalidPath, archive)
	}
	descRel, err := kb.mapDescriptorRelPath(archive)
	if err != nil {
		return "", err
	}
	descAbs, err := kb.ResolvePath(descRel)
	if err != nil {
		return "", err
	}
	if _, statErr := os.Stat(descAbs); statErr != nil {
		return "", fmt.Errorf("%w: map/journal %q", okf.ErrNotFound, archive)
	}

	indexRel := gopath.Join(archive, "index.md")
	if err := rejectSymlinkPath(kb.DataRoot(), indexRel); err != nil {
		return "", err
	}
	return indexRel, nil
}

// RejectSymlinkedConceptPath refuses (okf.ErrInvalidPath) a concept-relative
// path with a symlink on it, for a caller that builds the path itself instead
// of going through resolveConceptRelPath (D1025).
func (kb *KB) RejectSymlinkedConceptPath(relPath string) error {
	return rejectSymlinkPath(kb.baseFor(relPath), relPath)
}

// rejectSymlinkPath walks each path component from base and fails if any
// component is a symlink (a dangling one included) — the same defence used for
// expanded-concept assets (resolveAsset, asset.go) and provisioning artifacts
// (mcpserver.rejectArtifactSymlinks), applied here to the root/Map
// index-patch path and to every concept path (resolveConceptRelPath, D1025).
// base itself is not inspected: an operator may mount it through a link.
func rejectSymlinkPath(base, relPath string) error {
	current := base
	for _, part := range strings.Split(filepath.ToSlash(relPath), "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink in path %q", okf.ErrInvalidPath, relPath)
		}
	}
	return nil
}

// ReadConcept reads a concept by ID and returns it with raw frontmatter, body, and hash.
func (kb *KB) ReadConcept(id okf.ConceptID) (*ConceptData, error) {
	relPath, _, err := kb.resolveConceptRelPath(id, false)
	if err != nil {
		return nil, err
	}
	content, err := kb.ReadRaw(relPath)
	if err != nil {
		return nil, err
	}
	fm, body, _ := okf.SplitFrontmatter(content)
	hash := okf.ContentHash(content)
	return &ConceptData{
		Content:        content,
		FrontmatterRaw: fm,
		Body:           body,
		ContentHash:    hash,
	}, nil
}

// ConceptRelPath returns the data-root-relative path of the file that actually
// holds id, honouring the expanded-concept fallback, plus whether that concept
// is expanded. A concept whose path cannot be resolved yields the direct form
// okf.IDToPath(id) and false, so a caller never has to branch on an error.
//
// It exists for lint (D149), which must resolve a body's relative links against
// the file that contains them: for an expanded concept the ID is "map/concept"
// but the body lives in "map/concept/index.md", and those two bases differ by
// one level.
func (kb *KB) ConceptRelPath(id okf.ConceptID) (relPath string, expanded bool) {
	rel, exp, err := kb.resolveConceptRelPath(id, false)
	if err != nil {
		return okf.IDToPath(id), false
	}
	return rel, exp
}

// ConceptLocation is where a concept ID lives on disk, resolved in its own
// namespace (DataRoot() for maps, kb.Root for services/ — see ResolvePath).
type ConceptLocation struct {
	// File is the absolute path of the file that holds the concept:
	// "<id>.md", or "<id>/index.md" when Expanded. For a concept that does
	// not exist it is the direct form, so a Lstat on it answers "occupied?".
	File string
	// Dir is the absolute path of the expanded-concept directory "<id>/",
	// whether or not it exists (an asset-only directory can exist without an
	// owner concept).
	Dir string
	// Expanded reports that the concept is held by "<id>/index.md".
	Expanded bool
}

// LocateConcept resolves id to its physical location for a caller that
// moves or removes files itself (concept_move). It goes through the same
// resolver as ReadConcept/WriteConcept, so the path it returns is the file a
// read would have returned, in whichever namespace root holds it (D269): a
// caller joining DataRoot() by hand removes data/services/<x>.md while the
// real services/<x>.md survives. Both forms existing at once is refused as
// expanded_ambiguous, as on the write path. It rejects the same absolute and
// escaping IDs as ResolvePath (okf.ErrInvalidPath).
func (kb *KB) LocateConcept(id okf.ConceptID) (ConceptLocation, error) {
	rel, expanded, err := kb.resolveConceptRelPath(id, true)
	if err != nil {
		return ConceptLocation{}, err
	}
	file, err := kb.ResolvePath(rel)
	if err != nil {
		return ConceptLocation{}, err
	}
	dir, err := kb.ResolvePath(string(id))
	if err != nil {
		return ConceptLocation{}, err
	}
	return ConceptLocation{File: file, Dir: dir, Expanded: expanded}, nil
}

// resolveConceptRelPath resolves id to the relative path (from the data root)
// of the file that actually holds it, honouring the expanded-concept
// fallback (D77 WP2): a concept born as "<id>.md" can be expanded (see
// ExpandConcept) into a directory "<id>/" whose "index.md" then holds the
// same content under the same ID — expansion never changes an ID, so every
// read/write caller must resolve through here instead of assuming
// okf.IDToPath.
//
// If "<id>.md" does not exist but "<id>/index.md" does, the latter is the
// concept (expanded=true). If neither or only the direct form exists, the
// direct form "<id>.md" is returned (expanded=false) — for a nonexistent
// concept this lets the caller's own I/O surface ErrNotFound as before.
//
// On the write path (writeMode=true), both forms existing at once is
// rejected as ambiguous (expanded_ambiguous) rather than silently preferring
// one; on the read path the direct form wins silently (lint's
// expanded_ambiguous check is the place that surfaces this instead).
//
// Every ID→path caller must go through here (D1025): it refuses a symlink on
// the concept's path, which ResolvePath and ReadRaw do not check. A caller
// building okf.IDToPath(id) by hand bypasses the guard.
func (kb *KB) resolveConceptRelPath(id okf.ConceptID, writeMode bool) (relPath string, expanded bool, err error) {
	if err := okf.ValidateID(string(id)); err != nil {
		return "", false, err
	}
	direct := okf.IDToPath(id)
	directAbs, err := kb.ResolvePath(direct)
	if err != nil {
		return "", false, err
	}
	if err := rejectSymlinkPath(kb.baseFor(direct), direct); err != nil {
		return "", false, err
	}
	_, statErr := os.Stat(directAbs)
	directExists := statErr == nil

	expandedRel := gopath.Join(string(id), "index.md")
	expandedAbs, err := kb.ResolvePath(expandedRel)
	if err != nil {
		return "", false, err
	}
	if err := rejectSymlinkPath(kb.baseFor(expandedRel), expandedRel); err != nil {
		return "", false, err
	}
	_, statErr = os.Stat(expandedAbs)
	expandedExists := statErr == nil

	if directExists && expandedExists && writeMode {
		return "", false, fmt.Errorf("expanded_ambiguous: both %s and %s exist for concept %s", direct, expandedRel, id)
	}
	if !directExists && expandedExists {
		return expandedRel, true, nil
	}
	return direct, false, nil
}

// ListArchives returns the names of first-level subdirectories of the data root,
// excluding reserved files (index.md, log.md, _map.md, _archive.md) and hidden dirs.
func (kb *KB) ListArchives() ([]string, error) {
	entries, err := os.ReadDir(kb.DataRoot())
	if err != nil {
		return nil, fmt.Errorf("ListArchives: %w", err)
	}
	var archives []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		archives = append(archives, name)
	}
	return archives, nil
}

// ListExpanded returns the subdirectories of a map (its expanded concepts;
// path relative to root).
func (kb *KB) ListExpanded(archive string) ([]string, error) {
	archiveAbs, err := kb.ResolvePath(archive)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(archiveAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: archive %s", okf.ErrNotFound, archive)
		}
		return nil, fmt.Errorf("ListExpanded: %w", err)
	}
	var dossiers []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			dossiers = append(dossiers, e.Name())
		}
	}
	return dossiers, nil
}

// WriteFileAtomic writes data to relPath atomically (write to temp + rename).
func (kb *KB) WriteFileAtomic(relPath string, data []byte) error {
	abs, err := kb.ResolvePath(relPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return fmt.Errorf("WriteFileAtomic: mkdir: %w", err)
	}
	return writeFileAtomic(abs, data)
}

// AppendLog prepends an entry to log.md (newest-on-top).
// The timestamp is provided by the caller to ensure testability.
func (kb *KB) AppendLog(entry string, ts time.Time) error {
	logPath := filepath.Join(kb.DataRoot(), "log.md")

	existing := ""
	data, err := os.ReadFile(logPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("AppendLog: read log.md: %w", err)
	}
	if err == nil {
		existing = string(data)
	}

	return writeFileAtomic(logPath, []byte(prependLogEntry(existing, entry, ts)))
}

// prependLogEntry is existing, a log.md, with the entry on top.
func prependLogEntry(existing, entry string, ts time.Time) string {
	tsStr := ts.UTC().Format(time.RFC3339)
	entryBlock := fmt.Sprintf("## %s\n\n%s\n\n", tsStr, neutralizeHeadings(entry))

	// Insert after the first line (# Log header) if present. A CRLF log (a
	// Windows clone with core.autocrlf) keeps its line endings: the entry is
	// written in them and the header is recognised with them.
	var newContent string
	switch {
	case strings.HasPrefix(existing, "# Log\r\n"):
		block := strings.ReplaceAll(entryBlock, "\n", "\r\n")
		rest := strings.TrimLeft(existing[len("# Log\r\n"):], "\r\n")
		newContent = "# Log\r\n\r\n" + block + rest
	case strings.HasPrefix(existing, "# Log\n"):
		rest := strings.TrimLeft(existing[6:], "\n") // skip "# Log\n"
		newContent = "# Log\n\n" + entryBlock + rest
	default:
		newContent = entryBlock + existing
	}

	return newContent
}

// neutralizeHeadings keeps an entry text inside its own entry: a line that
// starts with "## " would open a new entry in the log, so it is escaped with a
// leading backslash.
func neutralizeHeadings(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), "## ") {
			lines[i] = "\\" + strings.TrimLeft(l, " \t")
		}
	}
	return strings.Join(lines, "\n")
}

// LogTail reads the last n entries relevant to relPath. An "entry" starts with "## ".
// If relPath is empty, uses the root log. n=0 uses the default (20).
//
// Entries are never written per-directory (AppendLog always writes to root,
// prefixing "[<path>] " when a path is given — see toolLogAppend): to keep
// them discoverable, a non-empty relPath returns (a) the entries of
// "<relPath>/log.md" if that file exists and has any, followed by (b) the
// root-log entries whose text starts with "[<relPath>] ", up to n total.
func (kb *KB) LogTail(relPath string, n int) (string, error) {
	if n <= 0 {
		n = 20
	}
	relPath = strings.Trim(strings.ReplaceAll(relPath, "\\", "/"), "/")

	if relPath == "" || relPath == "." {
		content, err := kb.ReadRaw("log.md")
		if err != nil {
			return "", err
		}
		return extractLogEntries(content, n), nil
	}

	var entries [][]string

	dirLogRel := gopath.Join(relPath, "log.md")
	if dirContent, err := kb.ReadRaw(dirLogRel); err == nil {
		entries = append(entries, parseLogEntries(dirContent)...)
	} else if !errors.Is(err, okf.ErrNotFound) {
		return "", err
	}

	rootContent, err := kb.ReadRaw("log.md")
	if err != nil {
		return "", err
	}
	prefix := "[" + relPath + "] "
	for _, e := range parseLogEntries(rootContent) {
		if strings.HasPrefix(entryText(e), prefix) {
			entries = append(entries, e)
		}
	}

	if len(entries) > n {
		entries = entries[:n]
	}
	return formatLogEntries(entries), nil
}

// parseLogEntries splits a log.md content into entries; each entry is the
// slice of lines starting with its "## <timestamp>" heading.
func parseLogEntries(content string) [][]string {
	lines := strings.Split(content, "\n")
	var entries [][]string
	var current []string
	inEntry := false

	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if inEntry && len(current) > 0 {
				entries = append(entries, current)
			}
			current = []string{line}
			inEntry = true
		} else if inEntry {
			current = append(current, line)
		}
	}
	if inEntry && len(current) > 0 {
		entries = append(entries, current)
	}
	return entries
}

// entryText returns the first non-empty line of an entry's body, i.e. the
// line right after the "## <timestamp>" heading — where AppendLog puts the
// (possibly "[<path>] "-prefixed) entry text.
func entryText(entry []string) string {
	for _, line := range entry[1:] {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// formatLogEntries renders entries back to the "## ..." block format used by log.md.
func formatLogEntries(entries [][]string) string {
	var sb strings.Builder
	for i, e := range entries {
		sb.WriteString(strings.Join(e, "\n"))
		if i < len(entries)-1 {
			sb.WriteString("\n\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// extractLogEntries extracts the first n entries (## ...) from a log.md.
func extractLogEntries(content string, n int) string {
	entries := parseLogEntries(content)
	if len(entries) > n {
		entries = entries[:n]
	}
	return formatLogEntries(entries)
}

// ExpandedCount counts the subdirectories of an archive (for atlas_overview).
func (kb *KB) ExpandedCount(archive string) (int, error) {
	dossiers, err := kb.ListExpanded(archive)
	if err != nil {
		return 0, err
	}
	return len(dossiers), nil
}

// ValidationError describes a single OKF validation error.
type ValidationError struct {
	Path    string // path relative to the KB
	Message string
}

// maxConceptDepth is the maximum number of ConceptID segments allowed for
// concepts written under data/ (archivio/dossier/concept — see
// docs/data-plane.md §Hierarchy). Enforced by WriteConcept (D72 WP4);
// concept_move inherits it because it writes via WriteConcept. Reads are
// unaffected, so legacy KBs with deeper paths remain readable. The
// services/ tree (a sibling of data/, resolved at kb.Root — see
// ResolvePath) is exempt: it has its own, shallower shape.
const maxConceptDepth = 3

// MaxConceptDepth is maxConceptDepth for the lint check concept_too_deep (D356),
// which reports a page the write path would refuse.
const MaxConceptDepth = maxConceptDepth

// IsServicesID reports whether id belongs to the services/ tree, which is
// exempt from the depth guard (see maxConceptDepth).
func IsServicesID(id okf.ConceptID) bool { return isServicesID(id) }

// isServicesID reports whether id belongs to the services/ tree, which is
// exempt from the data/ depth guard (see maxConceptDepth) and from implicit
// dossier stubbing (it has no archivio/dossier structure).
func isServicesID(id okf.ConceptID) bool {
	idStr := string(id)
	return idStr == ServicesNamespace || strings.HasPrefix(idStr, ServicesNamespace+"/")
}

// titleFromKebab derives a title from a kebab-case name by splitting on "-"
// and capitalizing each word (e.g. "smart-home" -> "Smart Home"). Used for
// the index.md stub generated on implicit dossier creation (D72 WP4).
func titleFromKebab(name string) string {
	parts := strings.Split(name, "-")
	for i, p := range parts {
		if p == "" {
			continue
		}
		r, size := utf8.DecodeRuneInString(p)
		parts[i] = string(unicode.ToUpper(r)) + p[size:]
	}
	return strings.Join(parts, " ")
}

// stubExpandedIndex writes an index.md for an implicitly created
// expanded-concept directory (D72 WP4): type Index, title derived from the
// kebab-case directory name, listing the page whose write created the
// directory (child, a file name). The entry is what keeps both pages out of
// the orphan check — a stub that links nothing is a node connected to nothing,
// and its first page has no incoming link — so the write that creates a
// dossier never introduces a finding it could not avoid (D907). Called from WriteConcept only when the
// directory itself did not exist before the triggering write, so it can
// never overwrite an existing index.md. Writes via writeFileAtomic directly
// (not WriteConcept) to avoid recursing into the depth guard / stub logic
// above.
func stubExpandedIndex(dirAbs string, children ...string) error {
	return writeFileAtomic(filepath.Join(dirAbs, "index.md"), []byte(expandedIndexStub(filepath.Base(dirAbs), children)))
}

// expandedIndexStub builds the stub's text. The title goes through the
// frontmatter serializer, so a legacy folder name that needs YAML quoting
// (a colon, a hash) is quoted; a link target is path-escaped for the same
// reason.
func expandedIndexStub(dirName string, children []string) string {
	title := titleFromKebab(dirName)
	fm, _ := okf.ParseFrontmatter("")
	fm.Set("type", "Index")
	var head string
	if yamlNonString(title) {
		// The serializer leaves a plain scalar bare, and "2024" or "true"
		// would read back as a number or a boolean: quote it here only.
		head = fm.Serialize() + "\ntitle: " + strconv.Quote(title)
	} else {
		fm.Set("title", title)
		head = fm.Serialize()
	}
	content := "---\n" + head + "\n---\n# " + title + "\n"
	if entries := stubEntries(children); entries != "" {
		content += "\n" + entries
	}
	return content
}

// stubEntries is one list item per page of an expanded concept's folder.
func stubEntries(children []string) string {
	var entries string
	for _, child := range children {
		if child != "" && child != "index.md" {
			entries += "- [" + strings.TrimSuffix(child, ".md") + "](" + url.PathEscape(child) + ")\n"
		}
	}
	return entries
}

// yamlNonString reports a plain scalar a YAML reader would not take for a string.
func yamlNonString(s string) bool {
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return true
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "~", "yes", "no", "on", "off", "y", "n":
		return true
	}
	return false
}

// ScaffoldExpandedIndex writes the missing index.md of an existing folder
// directly under a Map ("map/dir", expanded_missing_index): type Index, a
// title from the folder's own name, one entry per direct non-reserved *.md
// child, sorted. A folder with assets only gets the bare stub. The folder
// keeps its name, a legacy non-slug one included. It never overwrites: a
// folder with an index.md, or with a sibling "<dir>.md" (writing the index
// would create expanded_ambiguous), is refused, and so is a symlink on the
// path or a directory entry whose name differs in case from the one asked
// for on a case-insensitive filesystem. The caller holds the KB lock.
func (kb *KB) ScaffoldExpandedIndex(folder string) error {
	segs := strings.Split(folder, "/")
	if len(segs) != 2 {
		return fmt.Errorf("%w: %q is not a folder directly under a Map", okf.ErrInvalidPath, folder)
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.Contains(seg, `\`) {
			return fmt.Errorf("%w: invalid folder %q", okf.ErrInvalidPath, folder)
		}
	}
	if okf.IsReserved(segs[1]) || okf.IsReserved(segs[1]+".md") {
		return fmt.Errorf("%w: reserved folder name %q", okf.ErrInvalidPath, folder)
	}
	if err := rejectSymlinkPath(kb.DataRoot(), folder); err != nil {
		return err
	}
	mapAbs := filepath.Join(kb.DataRoot(), segs[0])
	dirAbs := filepath.Join(mapAbs, segs[1])
	fi, err := os.Lstat(dirAbs)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("ScaffoldExpandedIndex: folder %q does not exist: %w", folder, okf.ErrNotFound)
	}
	entries, err := os.ReadDir(mapAbs)
	if err != nil {
		return fmt.Errorf("ScaffoldExpandedIndex: %w", err)
	}
	found := false
	for _, e := range entries {
		if e.Name() == segs[1] && e.IsDir() {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("ScaffoldExpandedIndex: folder %q does not exist under that exact name: %w", folder, okf.ErrNotFound)
	}
	if _, err := os.Lstat(filepath.Join(dirAbs, "index.md")); err == nil {
		return fmt.Errorf("ScaffoldExpandedIndex: folder %q already has an index.md", folder)
	}
	if _, err := os.Lstat(dirAbs + ".md"); err == nil {
		return fmt.Errorf("ScaffoldExpandedIndex: %q.md exists beside the folder; an index.md would make it ambiguous", folder)
	}
	children, err := folderPages(dirAbs)
	if err != nil {
		return fmt.Errorf("ScaffoldExpandedIndex: %w", err)
	}
	return stubExpandedIndex(dirAbs, children...)
}

// MaxConceptBytes caps the whole file of a concept write, serialized
// frontmatter and body together (#1276, #1301). It is far above a real page and
// bounds the work every write-time check does on one concept. RepairConcept is
// exempt: it rewrites a page that already exists, and a repair must not wait on
// its size.
const MaxConceptBytes = 1 << 20

// WriteConcept writes a concept to the KB with OKF semantic validation and optimistic concurrency.
// If ifMatch is non-empty and the file exists, the current ContentHash must match ifMatch.
// If ifMatch is non-empty and the file does not exist, returns ErrStaleWrite.
// If ifMatch is empty, overwrites without concurrency check.
// Returns the hash of the content actually written.
//
// D72 WP4: two additional invariants on the write path (not on reads, so
// legacy KBs remain readable as-is):
//   - depth guard: concepts under data/ (excluding services/) are capped at
//     maxConceptDepth segments (map/concept/child);
//   - implicit expansion stubbing: if this write creates a new map/concept
//     directory that did not exist before, an index.md stub is generated for
//     it (see stubExpandedIndex), so index_get never fails on a real
//     expanded concept.
func (kb *KB) WriteConcept(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string) (string, error) {
	return kb.writeConcept(id, fm, body, ifMatch, false)
}

// WriteExpandedConcept writes the index of a new or existing expanded concept
// directly to "<id>/index.md". Unlike WriteConcept, it never falls back to
// the direct "<id>.md" form; callers that intentionally create an expanded
// concept can therefore write its index before any satellite exists.
func (kb *KB) WriteExpandedConcept(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string) (string, error) {
	return kb.writeConcept(id, fm, body, ifMatch, true)
}

// RepairConcept rewrites an existing concept on behalf of a repair (D356). It
// has WriteConcept's path resolution, lock discipline and stale guard, but the
// validity rule is "the errors after are a subset of the errors before": a page
// that already lacks a type may be written without one (a fix for an unrelated
// finding must not wait on a type nobody can resolve), and a page deeper than
// maxConceptDepth keeps its path. It never creates a path: the concept must
// exist. It exists for the repair paths alone (kb_repair, the heartbeat,
// repair-on-write) and must never back an agent-facing write tool, which keeps
// WriteConcept's full validation.
func (kb *KB) RepairConcept(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string) (string, error) {
	plan, err := kb.prepareWriteConceptMode(id, fm, body, ifMatch, false, true, false)
	if err != nil {
		return "", err
	}
	return kb.commitWriteConceptPlan(plan)
}

// WriteConceptKeepingName is WriteConcept for a move or transfer that creates
// the target under the stem the source already had: a legacy name that is not
// a slug stays movable (#1280). The case-only twin check still applies.
func (kb *KB) WriteConceptKeepingName(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string) (string, error) {
	plan, err := kb.prepareWriteConceptMode(id, fm, body, ifMatch, false, false, true)
	if err != nil {
		return "", err
	}
	if kb.parentIsFlat(plan) {
		return "", FlatParentError(id)
	}
	return kb.commitWriteConceptPlan(plan)
}

func (kb *KB) writeConcept(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string, forceExpanded bool) (string, error) {
	plan, err := kb.prepareWriteConcept(id, fm, body, ifMatch, forceExpanded)
	if err != nil {
		return "", err
	}
	if kb.parentIsFlat(plan) {
		return "", FlatParentError(id)
	}
	return kb.commitWriteConceptPlan(plan)
}

// writeConceptPlan is the fully-validated, disk-untouched result of
// preparing a single concept write — everything commitWriteConceptPlan
// needs to actually replace file(s). Kept private: besides writeConcept
// itself, WriteConceptBatch (batch.go, D125 WP1/WP2) is the only other
// caller, so it can validate and materialize every operation in a batch
// before any of them touches disk.
type writeConceptPlan struct {
	absPath        string
	content        []byte
	newExpandedDir string // absolute path of a new expanded-concept dir to stub, or ""
	// removeAbs and perm are set only by a batch expand of an existing flat
	// concept: the flat file to remove once index.md is written, and the mode
	// index.md takes from it.
	removeAbs string
	perm      os.FileMode
}

// prepareWriteConcept performs every WriteConcept validation and content
// materialization without touching disk beyond os.Stat/os.ReadFile: same
// invariants (reserved names, required type, depth guard, ifMatch/
// ErrStaleWrite, expanded-concept resolution) and the same error wrapping,
// split out of writeConcept so a batch of operations (WriteConceptBatch) can
// be fully validated in memory before the first byte is written to disk.
func (kb *KB) prepareWriteConcept(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string, forceExpanded bool) (*writeConceptPlan, error) {
	return kb.prepareWriteConceptMode(id, fm, body, ifMatch, forceExpanded, false, false)
}

// CheckNewConceptID runs, without writing, the id check a creation of id
// would run: a valid id, a canonical slug for each new segment, no case twin
// and no Windows device name (checkConceptName), with the file's existence
// read from disk. index_entry calls it first so an invalid id answers with the
// id's own error whatever segment is wrong (#2545).
func (kb *KB) CheckNewConceptID(id okf.ConceptID) error {
	if id == "" {
		return fmt.Errorf("%w: empty ConceptID", okf.ErrInvalidConcept)
	}
	if err := okf.ValidateID(string(id)); err != nil {
		return err
	}
	relPath, expanded, err := kb.resolveConceptRelPath(id, true)
	if err != nil {
		return err
	}
	absPath, err := kb.ResolvePath(relPath)
	if err != nil {
		return err
	}
	_, statErr := os.Stat(absPath)
	return checkConceptName(id, absPath, expanded, statErr == nil, false)
}

// prepareWriteConceptMode is prepareWriteConcept with the repair mode of
// RepairConcept (D356): the concept must exist, and the type and depth rules
// reject only what the write would add to the errors the page already has.
func (kb *KB) prepareWriteConceptMode(id okf.ConceptID, fm *okf.Frontmatter, body string, ifMatch string, forceExpanded, repair, keepName bool) (*writeConceptPlan, error) {
	if id == "" {
		return nil, fmt.Errorf("%w: empty ConceptID", okf.ErrInvalidConcept)
	}
	if err := okf.ValidateID(string(id)); err != nil {
		return nil, err
	}

	inServices := isServicesID(id)
	segments := strings.Split(string(id), "/")
	var (
		relPath  string
		expanded bool
		err      error
	)
	if forceExpanded {
		if inServices || len(segments) != 2 {
			return nil, fmt.Errorf("%w: expanded concept requires a map/concept id, got %s", okf.ErrInvalidPath, id)
		}
		directAbs, resolveErr := kb.ResolvePath(okf.IDToPath(id))
		if resolveErr != nil {
			return nil, resolveErr
		}
		if err := rejectSymlinkPath(kb.DataRoot(), okf.IDToPath(id)); err != nil {
			return nil, err
		}
		if err := rejectSymlinkPath(kb.DataRoot(), gopath.Join(string(id), "index.md")); err != nil {
			return nil, err
		}
		if _, statErr := os.Stat(directAbs); statErr == nil {
			return nil, fmt.Errorf("expanded_ambiguous: direct concept %s already exists", id)
		}
		relPath, expanded = gopath.Join(string(id), "index.md"), true
	} else {
		relPath, expanded, err = kb.resolveConceptRelPath(id, true)
		if err != nil {
			return nil, err
		}
	}

	// The reserved-name check applies to the direct form only: an expanded
	// concept legitimately resolves to "<id>/index.md", whose base name
	// (index.md) is otherwise reserved (D77 WP2).
	if !expanded && okf.IsReserved(filepath.Base(relPath)) {
		return nil, fmt.Errorf("%w: %s is a reserved file", okf.ErrInvalidConcept, filepath.Base(relPath))
	}

	if fm.Type() == "" && !(repair && kb.storedTypeMissing(relPath)) {
		return nil, fmt.Errorf("%w: type field is required", okf.ErrInvalidConcept)
	}

	// The path of an existing concept is not changed by a repair, so a depth
	// error it already has cannot grow.
	if !inServices && len(segments) > maxConceptDepth && !repair {
		return nil, fmt.Errorf("%w: concept depth (%d segments) exceeds the max of %d (map/concept/child): %s",
			okf.ErrInvalidPath, len(segments), maxConceptDepth, id)
	}

	absPath, err := kb.ResolvePath(relPath)
	if err != nil {
		return nil, err
	}

	_, statErr := os.Stat(absPath)
	fileExists := statErr == nil
	if repair && !fileExists {
		return nil, fmt.Errorf("%w: %s", okf.ErrNotFound, id)
	}

	if strings.ContainsRune(body, 0) {
		return nil, fmt.Errorf("%w: the body contains a NUL byte", okf.ErrInvalidConcept)
	}
	if !repair {
		if err := checkConceptName(id, absPath, expanded, fileExists, keepName); err != nil {
			return nil, err
		}
	}

	if fileExists && ifMatch != "" {
		data, err := os.ReadFile(absPath)
		if err != nil {
			return nil, fmt.Errorf("WriteConcept: read existing file: %w", err)
		}
		currentHash := okf.ContentHash(string(data))
		if currentHash != ifMatch {
			return nil, fmt.Errorf("%w", okf.ErrStaleWrite)
		}
	} else if !fileExists && ifMatch != "" {
		return nil, fmt.Errorf("%w: file not found", okf.ErrStaleWrite)
	}

	// Ensure body ends with \n.
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	if err := fm.Validate(); err != nil {
		return nil, err
	}
	serialized := fm.Serialize()
	content := "---\n" + serialized + "\n---\n" + body
	// The cap binds every write but a kb_repair rewrite (D1276), the keep-name
	// path of a move or transfer included, and counts the whole file: a huge
	// frontmatter value is as much a concept as a huge body (#1301).
	if !repair && len(content) > MaxConceptBytes {
		return nil, fmt.Errorf("%w: concept_too_large: %s is %d bytes (frontmatter %d + body %d), over the %d-byte (1 MiB) limit of a concept file; split the page into linked concepts", okf.ErrInvalidConcept, id, len(content), len(serialized), len(body), MaxConceptBytes)
	}
	if err := okf.VerifyRoundTrip(serialized); err != nil {
		return nil, fmt.Errorf("%w: %v", okf.ErrInvalidConcept, err)
	}

	// Detect implicit expansion (map/concept, level 2) *before* MkdirAll:
	// only stub index.md when the expanded directory itself is new.
	var newExpandedDir string
	if !inServices && len(segments) == maxConceptDepth {
		dirAbs := filepath.Dir(absPath)
		if _, err := os.Stat(dirAbs); os.IsNotExist(err) {
			newExpandedDir = dirAbs
		}
	}

	return &writeConceptPlan{absPath: absPath, content: []byte(content), newExpandedDir: newExpandedDir}, nil
}

// parentIsFlat reports whether the plan would create the folder of a concept
// that is still a flat file: the stub index.md beside "<parent>.md" is the
// expanded_ambiguous state, which no write tool can leave (#2897).
func (kb *KB) parentIsFlat(plan *writeConceptPlan) bool {
	if plan.newExpandedDir == "" {
		return false
	}
	_, err := os.Lstat(plan.newExpandedDir + ".md")
	return err == nil
}

// BelowFlatPage reports whether writing id would create the folder of a
// concept that is a flat page on disk, so the write is refused
// (FlatParentError). For a caller that validates before it writes anything.
func (kb *KB) BelowFlatPage(id okf.ConceptID) bool {
	if isServicesID(id) || len(strings.Split(string(id), "/")) != maxConceptDepth {
		return false
	}
	dir := filepath.Join(kb.DataRoot(), filepath.FromSlash(gopath.Dir(string(id))))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		return false
	}
	return kb.parentIsFlat(&writeConceptPlan{newExpandedDir: dir})
}

// WriteBelowLeavingParent creates id below a flat page that the same operation
// takes away (a move of the parent): the one write parentIsFlat does not refuse.
// The caller has checked that the flat page is gone when it ends, else the KB is
// left expanded_ambiguous. keepName is WriteConceptKeepingName's.
func (kb *KB) WriteBelowLeavingParent(id okf.ConceptID, fm *okf.Frontmatter, body string, keepName bool) (string, error) {
	plan, err := kb.prepareWriteConceptMode(id, fm, body, "", false, false, keepName)
	if err != nil {
		return "", err
	}
	return kb.commitWriteConceptPlan(plan)
}

// newFlatParentError is FlatParentError for a parent that does not exist yet
// and that the batch writing id creates: concept_expand cannot run first, the
// batch expands it.
func newFlatParentError(id okf.ConceptID) error {
	parent := gopath.Dir(string(id))
	return fmt.Errorf("%w: this batch writes %s as a flat page, so %s cannot be written below it (expanded_ambiguous): add {\"op\":\"expand\",\"id\":%q} to the same concept_batch, after the write of %s",
		okf.ErrInvalidConcept, parent, id, parent, parent)
}

// FlatParent is the refusal of a page below the flat concept Parent. A caller
// that words refusals for a scoped principal finds it with errors.As.
type FlatParent struct {
	Parent string
	err    error
}

func (e *FlatParent) Error() string { return e.err.Error() }
func (e *FlatParent) Unwrap() error { return e.err }

// FlatParentError refuses the write of id, a page below a flat concept that
// exists, and names the way out.
func FlatParentError(id okf.ConceptID) error {
	parent := gopath.Dir(string(id))
	return &FlatParent{parent, fmt.Errorf("%w: %s is a flat page, so %s cannot be written below it (expanded_ambiguous): expand %s first with concept_expand, then write %s and link it from %s in one concept_batch (written alone it is refused again, as an orphan)",
		okf.ErrInvalidConcept, parent, id, parent, id, parent)}
}

// FlatParentMoveError is FlatParentError for a move of source to id.
// concept_batch does not move: with rewriteLinks the link goes in first and the
// move rewrites it, without it the move is replaced by a batch.
func FlatParentMoveError(source, id okf.ConceptID, rewriteLinks bool) error {
	parent := gopath.Dir(string(id))
	then := fmt.Sprintf("link %s from %s with concept_patch, then repeat the concept_move, which rewrites the link to %s", source, parent, id)
	if !rewriteLinks {
		then = fmt.Sprintf("send one concept_batch that writes %s, links it from %s and deletes %s, instead of the move (this works when no other page links %s)", id, parent, source, source)
	}
	return &FlatParent{parent, fmt.Errorf("%w: %s is a flat page, so %s cannot be moved below it (expanded_ambiguous): expand %s first with concept_expand, then %s",
		okf.ErrInvalidConcept, parent, source, parent, then)}
}

// storedTypeMissing reports whether the file at relPath has no usable type
// today: no frontmatter, an unparseable one, or none that sets type. It is the
// "before" half of RepairConcept's validity rule; an unreadable file counts as
// missing, since a repair never makes it worse.
func (kb *KB) storedTypeMissing(relPath string) bool {
	content, err := kb.ReadRaw(relPath)
	if err != nil {
		return true
	}
	raw, _, ok := okf.SplitFrontmatter(content)
	if !ok {
		return true
	}
	parsed, err := okf.ParseFrontmatter(raw)
	return err != nil || parsed.Type() == ""
}

// newFiles lists the files committing plan creates or overwrites: the page and,
// for the first child of a new folder, the index.md stub.
func (plan *writeConceptPlan) newFiles() []string {
	files := []string{plan.absPath}
	if plan.newExpandedDir != "" {
		stub := filepath.Join(plan.newExpandedDir, "index.md")
		if _, err := os.Lstat(stub); os.IsNotExist(err) {
			files = append(files, stub)
		}
	}
	return files
}

// commitWriteConceptPlan performs the actual disk I/O for an already
// validated plan: mkdir, atomic write, and expanded-index stub. Mirrors
// WriteConcept's former commit tail exactly.
func (kb *KB) commitWriteConceptPlan(plan *writeConceptPlan) (string, error) {
	// Checked here, not in the Deferred form: a batch checks all its pages at once.
	if err := kb.CheckCommittable(plan.newFiles()...); err != nil {
		return "", err
	}
	return kb.commitWriteConceptPlanDeferred(plan, nil)
}

func (kb *KB) commitWriteConceptPlanDeferred(plan *writeConceptPlan, pend *pendingSync) (string, error) {
	if err := os.MkdirAll(filepath.Dir(plan.absPath), 0o755); err != nil {
		return "", fmt.Errorf("WriteConcept: mkdir: %w", err)
	}

	if err := writeFileAtomicDeferred(plan.absPath, plan.content, pend); err != nil {
		return "", fmt.Errorf("WriteConcept: %w", err)
	}

	if plan.newExpandedDir != "" {
		if err := stubExpandedIndex(plan.newExpandedDir, filepath.Base(plan.absPath)); err != nil {
			return "", fmt.Errorf("WriteConcept: stub expanded index.md: %w", err)
		}
	}

	return okf.ContentHash(string(plan.content)), nil
}

// DeleteConcept permanently removes a concept's file from the KB (its
// "<id>.md" form or, for an expanded concept, its "<id>/index.md" form — see
// resolveConceptRelPath, D77 WP2). Rejects an empty ConceptID and reserved
// files (index.md, log.md, _map.md, _archive.md, AGENTS.md). Returns
// ErrNotFound if the file does not exist. Does not update inbound links or
// any index — callers are responsible for that (see concept_delete in
// mcpserver). Deleting an expanded concept removes its index.md and, only if
// that leaves "<id>/" empty, the directory itself (an empty one would make
// lint report expanded_missing_index); satellite concepts and assets under
// "<id>/" are never removed and keep the directory in place.
func (kb *KB) DeleteConcept(id okf.ConceptID) error {
	if id == "" {
		return fmt.Errorf("%w: empty ConceptID", okf.ErrInvalidConcept)
	}

	relPath, expanded, err := kb.resolveConceptRelPath(id, true)
	if err != nil {
		return err
	}

	if !expanded && okf.IsReserved(filepath.Base(relPath)) {
		return fmt.Errorf("%w: %s is a reserved file", okf.ErrInvalidConcept, filepath.Base(relPath))
	}

	absPath, err := kb.ResolvePath(relPath)
	if err != nil {
		return err
	}

	if _, err := os.Stat(absPath); os.IsNotExist(err) {
		return fmt.Errorf("%w: %s", okf.ErrNotFound, id)
	}

	if err := os.Remove(absPath); err != nil {
		return fmt.Errorf("DeleteConcept: %w", err)
	}

	if expanded {
		// os.Remove refuses a non-empty directory: that failure is the
		// "satellites or assets remain" case, not an error.
		if err := os.Remove(filepath.Dir(absPath)); err != nil && !os.IsNotExist(err) {
			if entries, readErr := os.ReadDir(filepath.Dir(absPath)); readErr != nil || len(entries) == 0 {
				return fmt.Errorf("DeleteConcept: remove empty directory: %w", err)
			}
		}
	}

	return nil
}

// ExpandConcept promotes a concept born as "<id>.md" into a directory
// "<id>/" whose "index.md" holds the same content (D77 WP2): the ID never
// changes — resolveConceptRelPath resolves reads and writes to the new
// location transparently — so no backlink rewrite is needed, unlike
// concept_move. Preconditions:
//   - id has exactly two segments (map/concept): expanding a child would let
//     its own children exceed maxConceptDepth once it grows satellites;
//   - the concept exists in its direct "<id>.md" form;
//   - "<id>/" does not already exist (the concept is not already expanded).
//
// The inverse (concept_collapse) is intentionally not implemented (YAGNI —
// see D77).
func (kb *KB) ExpandConcept(id okf.ConceptID) error {
	if err := okf.ValidateID(string(id)); err != nil {
		return err
	}
	segments := strings.Split(string(id), "/")
	if len(segments) != 2 {
		return fmt.Errorf("%w: concept_expand requires an id with exactly 2 segments (map/concept), got %d: %s",
			okf.ErrInvalidPath, len(segments), id)
	}

	direct := okf.IDToPath(id)
	for _, rel := range []string{direct, string(id)} {
		if err := kb.RejectSymlinkedConceptPath(rel); err != nil {
			return err
		}
	}
	directAbs, err := kb.ResolvePath(direct)
	if err != nil {
		return err
	}
	dirAbs, err := kb.ResolvePath(string(id))
	if err != nil {
		return err
	}

	// "already expanded" takes precedence over "not found": once expanded,
	// "<id>.md" no longer exists (it was moved), so checking direct-existence
	// first would misreport a second expand attempt as not_found.
	if _, statErr := os.Stat(dirAbs); statErr == nil {
		return fmt.Errorf("already_expanded: %s is already expanded", id)
	}
	if _, statErr := os.Stat(directAbs); os.IsNotExist(statErr) {
		return fmt.Errorf("%w: concept %s", okf.ErrNotFound, id)
	}

	// Read and rebase first, so nothing is created until the content is known.
	//
	// Relative markdown links are rebased before the file moves one directory
	// deeper: a link written as "other.md" or "../m2/z.md" relative to
	// "<map>/<c>.md" must be rewritten for "<map>/<c>/index.md", otherwise
	// every outbound link silently breaks. Wiki-links are root-relative and
	// untouched. A test pins this (D295 WP1).
	info, statErr := os.Stat(directAbs)
	if statErr != nil {
		return fmt.Errorf("ExpandConcept: stat %s: %w", id, statErr)
	}
	raw, readErr := os.ReadFile(directAbs)
	if readErr != nil {
		return fmt.Errorf("ExpandConcept: read %s: %w", id, readErr)
	}
	out := kb.expandedContent(id, string(raw))

	// Write the final file first, then remove the source: an error at any
	// step leaves "<id>.md" as it was and no "<id>/" behind, so the retry
	// does not answer already_expanded for a concept that is still flat.
	indexAbs := filepath.Join(dirAbs, "index.md")
	if err := kb.CheckCommittable(indexAbs); err != nil {
		return err
	}
	if err := os.MkdirAll(dirAbs, 0o755); err != nil {
		return fmt.Errorf("ExpandConcept: mkdir: %w", err)
	}
	undo := func() {
		_ = os.Remove(indexAbs)
		_ = os.Remove(dirAbs)
	}
	if err := expandWriteFile(indexAbs, []byte(out)); err != nil {
		undo()
		return fmt.Errorf("ExpandConcept: write %s: %w", id, err)
	}
	// writeFileAtomic leaves the temp file's 0600: restore the source's mode,
	// as the rename this replaces did.
	if err := os.Chmod(indexAbs, info.Mode().Perm()); err != nil {
		undo()
		return fmt.Errorf("ExpandConcept: chmod %s: %w", id, err)
	}
	if err := expandRemoveFile(directAbs); err != nil {
		undo()
		return fmt.Errorf("ExpandConcept: move %s: %w", id, err)
	}
	return nil
}

// expandedContent turns the content of the flat concept "<id>.md" into the
// content of "<id>/index.md" (D77 WP2, D295, #759): ExpandConcept and the
// batch write (WriteConceptBatch) share it, so both rebase the same way.
//
// Relative markdown links are rebased before the file moves one directory
// deeper: a link written as "other.md" or "../m2/z.md" relative to
// "<map>/<c>.md" must be rewritten for "<map>/<c>/index.md", otherwise every
// outbound link silently breaks. Wiki-links are root-relative and untouched.
func (kb *KB) expandedContent(id okf.ConceptID, content string) string {
	oldBase := string(id) + ".md"
	newBase := string(id) + "/index.md"
	// SplitFrontmatter normalises CRLF, so its body is not a suffix of CRLF
	// content (a Windows clone with core.autocrlf): the rebase is computed on
	// the LF form and the line endings are restored afterwards.
	crlf := strings.Contains(content, "\r\n")
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	_, body, _ := okf.SplitFrontmatter(norm)
	out := content
	if rebased, n := rewriteOutboundLinks(body, oldBase, newBase, nil, kb.danglingAssetLink); n > 0 && strings.HasSuffix(norm, body) {
		// Splice the body back so the frontmatter keeps its exact bytes.
		out = norm[:len(norm)-len(body)] + rebased
		if crlf {
			out = strings.ReplaceAll(out, "\n", "\r\n")
		}
	}
	return out
}

// generatedEntry reports whether line is exactly what stubEntries writes for the
// page it links: any other label or target is text somebody wrote.
func generatedEntry(line string) bool {
	_, target, ok := strings.Cut(line, "](")
	name, err := url.PathUnescape(strings.TrimSuffix(target, ")"))
	return ok && err == nil && strings.HasSuffix(name, ".md") && !strings.Contains(name, "/") &&
		stubEntries([]string{name}) == line+"\n"
}

// GeneratedExpandedIndex reports whether "<id>/index.md" is still the stub the
// server writes for a new folder (stubExpandedIndex): no field but its type and
// title, no line but its heading and the entries.
func (kb *KB) GeneratedExpandedIndex(id okf.ConceptID) bool {
	content, err := kb.ReadIndex(string(id))
	if err != nil {
		return false
	}
	fmRaw, body, ok := okf.SplitFrontmatter(content)
	if !ok {
		return false
	}
	bare, _, _ := okf.SplitFrontmatter(expandedIndexStub(gopath.Base(string(id)), nil))
	if fmRaw != bare {
		return false
	}
	heading := "# " + titleFromKebab(gopath.Base(string(id)))
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimRight(line, " \t\r"); line != "" && line != heading && !generatedEntry(line) {
			return false
		}
	}
	return true
}

// FinishExpansion resolves expanded_ambiguous (#2897) when "<id>/index.md" is
// still the server's stub: the content of "<id>.md" becomes index.md, rebased as
// ExpandConcept does, with an entry for each page of the folder it does not link,
// and the flat file goes. Any other index.md holds text somebody wrote, and is
// refused. A failure leaves both files as they were. The caller holds the KB lock.
func (kb *KB) FinishExpansion(id okf.ConceptID) error {
	if err := okf.ValidateID(string(id)); err != nil {
		return err
	}
	direct, indexRel := okf.IDToPath(id), gopath.Join(string(id), "index.md")
	for _, rel := range []string{direct, indexRel} {
		if err := kb.RejectSymlinkedConceptPath(rel); err != nil {
			return err
		}
	}
	if !kb.GeneratedExpandedIndex(id) {
		return fmt.Errorf("%w: %s is not the index the server generates: merge it with %s by hand", okf.ErrInvalidConcept, indexRel, direct)
	}
	root := kb.DataRoot()
	directAbs, indexAbs := filepath.Join(root, filepath.FromSlash(direct)), filepath.Join(root, filepath.FromSlash(indexRel))
	flat, err := snapshotFile(directAbs, root)
	if err != nil || !flat.existed {
		return fmt.Errorf("%w: concept %s", okf.ErrNotFound, direct)
	}
	stub, err := snapshotFile(indexAbs, root)
	if err != nil {
		return err
	}
	out := kb.expandedContent(id, string(flat.data))
	linked := map[okf.ConceptID]bool{}
	_, body, _ := okf.SplitFrontmatter(out)
	for _, t := range ExtractLinks(body, indexRel, kb.AssetExists) {
		linked[t] = true
	}
	children, err := folderPages(filepath.Dir(indexAbs))
	if err != nil {
		return err
	}
	var missing []string
	for _, c := range children {
		if !linked[okf.ConceptID(gopath.Join(string(id), strings.TrimSuffix(c, ".md")))] {
			missing = append(missing, c)
		}
	}
	if entries := stubEntries(missing); entries != "" {
		out = strings.TrimRight(out, "\n") + "\n\n" + entries
	}
	if err := kb.CheckCommittable(indexAbs); err != nil {
		return err
	}
	err = expandWriteFile(indexAbs, []byte(out))
	if err == nil {
		err = os.Chmod(indexAbs, flat.mode.Perm())
	}
	if err == nil {
		err = expandRemoveFile(directAbs)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("FinishExpansion %s: %w", id, err), stub.restore())
	}
	return nil
}

// folderPages lists the pages directly in dir, sorted: regular, visible,
// not reserved.
func folderPages(dir string) ([]string, error) {
	kids, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range kids {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasSuffix(n, ".md") && !okf.IsReserved(n) && !strings.HasPrefix(n, ".") {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// expandWriteFile and expandRemoveFile are the two disk steps of
// ExpandConcept that can fail after the content is known; variables only so a
// test can fail each one.
var (
	expandWriteFile  = writeFileAtomic
	expandRemoveFile = os.Remove
)

// danglingAssetLink reports whether a link of a concept being expanded names a
// non-Markdown file that does not exist yet. Expand leaves such a link as
// written, so it resolves inside the concept's own directory: a non-Markdown
// file can only live there (in a map directory it is a stray_file), and the
// natural order is write the body, expand, then asset_write the files it
// links (#759). A link to an existing file, or to a concept (.md or no
// extension), is rebased as before.
func (kb *KB) danglingAssetLink(resolved, pathPart string) bool {
	ext := gopath.Ext(pathPart)
	if ext == "" || strings.EqualFold(ext, ".md") {
		return false
	}
	abs, err := kb.ResolvePath(resolved)
	if err != nil {
		return false
	}
	_, statErr := os.Lstat(abs)
	return os.IsNotExist(statErr)
}

// mapDescriptorCandidates are the filenames a Map/Journal descriptor can
// have, in precedence order (D77 WP1): "_map.md" is the current shape;
// "_archive.md" is read-compat for KBs predating the Atlas/Map/Journal
// rename (never migrated automatically — D77 WP6).
var mapDescriptorCandidates = []string{"_map.md", "_archive.md"}

// mapDescriptorRelPath returns the relative path (from the data root) of the
// existing descriptor for the given archive/map directory, preferring
// "_map.md" over the legacy "_archive.md". If neither exists, it returns the
// current form's path so the caller's own read surfaces ErrNotFound.
func (kb *KB) mapDescriptorRelPath(archive string) (string, error) {
	for _, name := range mapDescriptorCandidates {
		rel := gopath.Join(archive, name)
		abs, err := kb.ResolvePath(rel)
		if err != nil {
			return "", err
		}
		if _, statErr := os.Stat(abs); statErr == nil {
			return rel, nil
		}
	}
	return gopath.Join(archive, mapDescriptorCandidates[0]), nil
}

// MapContract declares the optional deterministic lint contract of a map.
// RequiredFields apply to every concept (the `*` entry of the on-disk
// required_fields.<type|*> shape, D907); RequiredFieldsByType are additive.
// FieldValues are the `*` entry of field_values.<type|*>.<field>,
// FieldValuesByType the per-type ones. No key of the contract switches a check
// off or loosens it (D907): the only rules a map states are the ones it adds.
type MapContract struct {
	// OntologyMode is derived, never read from the descriptor (D907): "strict"
	// when ConceptTypes is non-empty, "flexible" otherwise.
	OntologyMode         string   // "strict" or "flexible"
	ConceptTypes         []string // the allowed types; non-empty makes the map strict
	RequiredFields       []string
	RequiredFieldsByType map[string][]string
	FieldValues          map[string][]string
	FieldValuesByType    map[string]map[string][]string
	ForbiddenFields      []string
	// ValueSynonyms extends the built-in value families for this map
	// (value_synonyms.<canonical>: [synonym, ...], D296).
	ValueSynonyms map[string][]string
	// Lifecycle keys (D297): the map's kind ("map" or "journal"), the
	// statuses that mean "not finished", the age after which such a concept
	// is stale, and the words that mark an open question.
	Kind         string
	OpenStatuses []string
	// OpenField names the frontmatter key that carries a concept's open or
	// closed state in this map (D347); open_statuses then lists that field's
	// open values. A concept without the field falls back to status.
	OpenField string
	// StaleAfterDays is an explicit stale_after, always positive: 0 means the
	// default for the map's kind. Staleness cannot be switched off (D907).
	StaleAfterDays int
	// HarvestAfterDays is the age after which a closed journal entry is a
	// harvest candidate (D322); 0 means the default, DefaultHarvestAfterDays.
	HarvestAfterDays int
	OpenMarkers      []string
	// Template keys (D352): the shapes (template slugs) this map accepts and
	// the one a page of the matching type follows when it names none. A map
	// that declares templates requires every page to bind to one (D371, D907):
	// there is no key to say otherwise.
	Templates       []string
	DefaultTemplate string
	// Review keys (D298): the map a journal's reusable procedures belong in,
	// the H2 prefixes that mark a procedure, and whether this map is where
	// the KB defines its terms.
	PromoteTo         string
	ProcedureHeadings []string
	Glossary          bool
	// WorkMap (D302) is the map where this map's work belongs: an open item
	// or open-phase concept here with no link into it is scattered_work.
	WorkMap string
	// Index is "generated" when the server maintains the map's concept list in
	// a marked block of its index.md ("" = curated, D301).
	Index string
	// ForbiddenTitleTerms are substrings no title in this map may carry (D315).
	ForbiddenTitleTerms []string
	// ReadWhole lists the concept types whose pages are read whole, never by
	// section (D1207): a search hit on one carries read: "whole". A hint for
	// agents, not a lint rule: it checks nothing, so dropping an entry is no
	// loosening (ContractLoosening ignores it). A journal's pages are read whole
	// whatever this lists.
	ReadWhole []string
	// Description says in one line what the map is for. A signpost, not a
	// rule: it checks nothing (ContractLoosening ignores it).
	Description string
	// LegacyKeys are the removed keys the descriptor still carries (D907),
	// sorted: contract_legacy_key reports them and the repair rewrites the
	// descriptor. They have no effect on the contract, except that a flat
	// required_fields and field_values.<field> are still read as the `*` entry
	// until the repair moves them.
	LegacyKeys []string
	Malformed  []ContractMalformed
}

// AllowedValues returns the allowed values declared for field on conceptType:
// the per-type list when present (it replaces the map-wide one, D275), else the
// map-wide list. The bool is false when the contract does not constrain it.
func (c MapContract) AllowedValues(conceptType, field string) ([]string, bool) {
	vals, _, ok := c.AllowedValuesSource(conceptType, field)
	return vals, ok
}

// AllowedValuesSource is AllowedValues that also says where the list came
// from, so messages can name the list that applies.
func (c MapContract) AllowedValuesSource(conceptType, field string) (vals []string, src ValuesSource, ok bool) {
	if v, found := c.FieldValuesByType[conceptType][field]; found {
		_, shadows := c.FieldValues[field]
		return v, ValuesSource{PerType: true, ReplacesMapWide: shadows}, true
	}
	v, found := c.FieldValues[field]
	return v, ValuesSource{}, found
}

// ValuesSource says which contract entry an allowed-values list came from.
type ValuesSource struct {
	PerType         bool // the list is the concept type's own entry
	ReplacesMapWide bool // ...and a map-wide list for the field exists too
}

// ContractMalformed identifies a tolerated malformed contract entry.
type ContractMalformed struct {
	Descriptor string
	Key        string
}

// RequiredFor returns the map-wide fields plus fields for conceptType.
func (c MapContract) RequiredFor(conceptType string) []string {
	seen := map[string]bool{}
	var fields []string
	for _, group := range [][]string{c.RequiredFields, c.RequiredFieldsByType[conceptType]} {
		for _, field := range group {
			if !seen[field] {
				seen[field] = true
				fields = append(fields, field)
			}
		}
	}
	sort.Strings(fields)
	return fields
}

// DefaultJournalOpenStatuses is the open_statuses a new journal is created
// with (D321). proposed and decision-needed are left out on purpose: a proposal
// is a suggestion, not a commitment, and a KB that wants them adds them.
var DefaultJournalOpenStatuses = []string{"open", "in-progress", "blocked"}

// CreateMap creates a map or journal with minimal structure: _map.md,
// index.md, log.md (D77 WP1 — replaces the former CreateArchive/
// "_archive.md" pair, which is now read-compat only, never written).
// name must be a kebab-case segment; the map must not already exist.
// kind must be "map" or "journal"; empty defaults to "map". A non-empty
// conceptTypes makes the map strict (D907: the mode is derived, never stored).
// It creates no optional lint contract.
func (kb *KB) CreateMap(name, title, kind string, conceptTypes []string) error {
	return kb.CreateMapWithContract(name, title, kind, conceptTypes, MapContract{})
}

// CreateMapWithContract creates a map or journal with its optional lint
// contract serialized deterministically in _map.md.
func (kb *KB) CreateMapWithContract(name, title, kind string, conceptTypes []string, contract MapContract) error {
	if _, err := okf.PathToID(name + ".md"); err != nil {
		return fmt.Errorf("%w: invalid map name %q", okf.ErrInvalidPath, name)
	}
	// A map named "services" would be scaffolded under data/services/, but
	// ResolvePath routes every services/ read to the KB-root descriptor
	// namespace: the map would report success and then be unreadable (D269).
	// Checked before any filesystem mutation, for every kind.
	if isReservedMapName(name) {
		return reservedMapError(name)
	}

	mapAbs := filepath.Join(kb.DataRoot(), name)
	if _, err := os.Stat(mapAbs); err == nil {
		return fmt.Errorf("CreateMap: map %q already exists", name)
	}

	if kind == "" {
		kind = "map"
	}
	if kind != "map" && kind != "journal" {
		return fmt.Errorf("CreateMap: invalid kind %q (must be \"map\" or \"journal\")", kind)
	}

	return kb.writeMapFiles(mapAbs, title, kind, conceptTypes, contract, false)
}

// ScaffoldMap writes the descriptor of a data/ folder that holds concepts and
// has none (unmapped_folder, D357): exactly what map_create writes for a map of
// kind "map", with no contract. index.md and log.md are written only when the
// folder lacks them. A folder that already has a descriptor, or does not
// exist, is refused: nothing is overwritten.
func (kb *KB) ScaffoldMap(name, title string) error {
	if _, err := okf.PathToID(name + ".md"); err != nil {
		return fmt.Errorf("%w: invalid map name %q", okf.ErrInvalidPath, name)
	}
	if isReservedMapName(name) {
		return reservedMapError(name)
	}
	mapAbs := filepath.Join(kb.DataRoot(), name)
	if fi, err := os.Stat(mapAbs); err != nil || !fi.IsDir() {
		return fmt.Errorf("ScaffoldMap: folder %q does not exist: %w", name, okf.ErrNotFound)
	}
	for _, d := range []string{"_map.md", "_archive.md"} {
		if _, err := os.Stat(filepath.Join(mapAbs, d)); err == nil {
			return fmt.Errorf("ScaffoldMap: folder %q already has %s", name, d)
		}
	}
	return kb.writeMapFiles(mapAbs, title, "map", nil, MapContract{}, true)
}

// writeMapFiles writes a map's _map.md, index.md and log.md into mapAbs
// (CreateMapWithContract and ScaffoldMap share it, so a scaffolded map is the
// map map_create would have made). onlyMissing keeps an index.md or log.md
// that is already there.
func (kb *KB) writeMapFiles(mapAbs, title, kind string, conceptTypes []string, contract MapContract, onlyMissing bool) error {
	// Everything the descriptor is built from is judged before the first
	// write: a refusal leaves no directory behind (#1510).
	if err := checkMapDescriptorInputs(title, conceptTypes); err != nil {
		return err
	}
	if err := CheckMapDescription(contract.Description); err != nil {
		return err
	}
	// A journal declares what "open" means (D321): the server default is the
	// minimum every work journal uses; map_update changes it.
	if kind == "journal" && len(contract.OpenStatuses) == 0 {
		contract.OpenStatuses = DefaultJournalOpenStatuses
	}

	// The descriptor is built with Frontmatter.Set and Serialize, never by
	// string concatenation, so a value that needs quoting is quoted.
	mapFM, _ := okf.ParseFrontmatter("")
	mapFM.Set("type", "Map")
	mapFM.Set("title", title)
	mapFM.Set("kind", kind)
	if d := strings.TrimSpace(contract.Description); d != "" {
		mapFM.Set("description", d)
	}
	setList := func(key string, values []string, dedupe bool) {
		if dedupe {
			values = sortedUnique(values)
		}
		if len(values) > 0 {
			mapFM.Set(key, values)
		}
	}
	setList("concept_types", conceptTypes, false)
	setList("required_fields.*", contract.RequiredFields, true)
	types := make([]string, 0, len(contract.RequiredFieldsByType))
	for typ := range contract.RequiredFieldsByType {
		types = append(types, typ)
	}
	sort.Strings(types)
	for _, typ := range types {
		setList("required_fields."+typ, contract.RequiredFieldsByType[typ], true)
	}
	for _, key := range fieldValueKeys(contract.FieldValues, contract.FieldValuesByType) {
		mapFM.Set(key.name, key.values)
	}
	setList("forbidden_fields", contract.ForbiddenFields, true)
	if len(contract.Templates) > 0 {
		setList("templates", contract.Templates, true)
		if contract.DefaultTemplate != "" {
			mapFM.Set("default_template", contract.DefaultTemplate)
		}
	}
	setList("read_whole", contract.ReadWhole, true)
	setList("open_statuses", contract.OpenStatuses, false)
	if err := mapFM.Validate(); err != nil {
		return fmt.Errorf("CreateMap: %w", err)
	}
	mapMD := "---\n" + mapFM.Serialize() + "\n---\n# " + title + "\n"

	indexFM, _ := okf.ParseFrontmatter("")
	indexFM.Set("type", "Index")
	indexFM.Set("title", title)
	indexMD := "---\n" + indexFM.Serialize() + "\n---\n# " + title + "\n"

	present := func(name string) bool {
		_, err := os.Stat(filepath.Join(mapAbs, name))
		return onlyMissing && err == nil
	}
	files := []string{filepath.Join(mapAbs, "_map.md")}
	for _, name := range []string{"index.md", "log.md"} {
		if !present(name) {
			files = append(files, filepath.Join(mapAbs, name))
		}
	}
	if err := kb.CheckCommittable(files...); err != nil {
		return err
	}

	if err := os.MkdirAll(mapAbs, 0o755); err != nil {
		return fmt.Errorf("CreateMap: mkdir: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(mapAbs, "_map.md"), []byte(mapMD)); err != nil {
		return fmt.Errorf("CreateMap: write _map.md: %w", err)
	}

	if !present("index.md") {
		if err := writeFileAtomic(filepath.Join(mapAbs, "index.md"), []byte(indexMD)); err != nil {
			return fmt.Errorf("CreateMap: write index.md: %w", err)
		}
	}

	if !present("log.md") {
		if err := writeFileAtomic(filepath.Join(mapAbs, "log.md"), []byte("# Log\n\n")); err != nil {
			return fmt.Errorf("CreateMap: write log.md: %w", err)
		}
	}

	return nil
}

type fieldValueKey struct {
	name   string
	values []string
}

// fieldValueKeys flattens the field_values contract into descriptor keys in
// sorted order: the `*` (every type) keys first, then per-type ones, all in the
// one field_values.<type|*>.<field> shape (D907). Empty lists are skipped;
// values are de-duplicated and sorted.
func fieldValueKeys(wide map[string][]string, byType map[string]map[string][]string) []fieldValueKey {
	var out []fieldValueKey
	fields := make([]string, 0, len(wide))
	for f := range wide {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	for _, f := range fields {
		if v := sortedUnique(wide[f]); len(v) > 0 {
			out = append(out, fieldValueKey{"field_values.*." + f, v})
		}
	}
	types := make([]string, 0, len(byType))
	for t := range byType {
		types = append(types, t)
	}
	sort.Strings(types)
	for _, t := range types {
		fs := make([]string, 0, len(byType[t]))
		for f := range byType[t] {
			fs = append(fs, f)
		}
		sort.Strings(fs)
		for _, f := range fs {
			if v := sortedUnique(byType[t][f]); len(v) > 0 {
				out = append(out, fieldValueKey{"field_values." + t + "." + f, v})
			}
		}
	}
	return out
}

// isMapName reports whether name is one segment naming an existing map or
// journal (one with a descriptor).
func (kb *KB) isMapName(name string) bool {
	if name == "" || strings.Contains(name, "/") {
		return false
	}
	if _, err := okf.PathToID(name + ".md"); err != nil {
		return false
	}
	rel, err := kb.mapDescriptorRelPath(name)
	if err != nil {
		return false
	}
	abs, err := kb.ResolvePath(rel)
	if err != nil {
		return false
	}
	_, err = os.Stat(abs)
	return err == nil
}

// IndexGenerated is the value of the `index` contract key that hands a map's
// concept list to the server (D301); "curated" (the default) leaves it to
// the agent.
const IndexGenerated = "generated"

// NewPagesHeading is where index_entry puts a created concept in a curated map
// index (D714): like "## Moved here", an obvious placement at the end beats a
// guessed section. Shared with lint's index_unclassified review kind (D1078),
// which lists what still sits under it, so the two cannot drift.
const NewPagesHeading = "## New pages"

// validOpenField reports whether s can name an open_field (D347): a flat
// frontmatter key, so non-empty, one line, no whitespace and no '.'.
func validOpenField(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\r\n.")
}

// DefaultHarvestAfterDays is how long a closed journal entry rests before
// kb_review offers it for harvesting (D322).
const DefaultHarvestAfterDays = 45

// MapContractUpdate is a partial change to an existing map's lint contract:
// a nil field is left as it is. An empty list (or false) removes the key, so
// the descriptor ends up exactly as CreateMapWithContract would have written
// it for the resulting contract. RequiredFields and FieldValues are the one
// shape keyed by concept type, with "*" for every type (D907): a non-nil value
// replaces every required_fields.* / field_values.* key, an empty non-nil map
// removes them all.
type MapContractUpdate struct {
	RequiredFields  map[string][]string
	FieldValues     map[string]map[string][]string
	ForbiddenFields *[]string
	// ValueSynonyms replaces every value_synonyms.* key (D296); an empty
	// non-nil map removes them.
	ValueSynonyms map[string][]string
	// D297 lifecycle keys: nil leaves the key, an empty list removes it.
	OpenStatuses *[]string
	OpenField    *string // D347: nil leaves, "" removes
	// StaleAfterDays and HarvestAfterDays: nil leaves; N>0 sets; -1 removes
	// (back to the default). 0 is refused: staleness cannot be switched off
	// (D907).
	StaleAfterDays   *int
	HarvestAfterDays *int
	OpenMarkers      *[]string
	// D352 template keys: nil leaves the key, an empty list / "" removes it.
	Templates       *[]string
	DefaultTemplate *string
	// D298 review keys: nil leaves the key, "" / an empty list / false
	// removes it.
	PromoteTo         *string
	ProcedureHeadings *[]string
	Glossary          *bool
	// D302: nil leaves work_map, "" removes it.
	WorkMap *string
	// D301: nil leaves the key; "" or "curated" removes it.
	Index *string
	// D315: ForbiddenTitleTerms nil leaves it, an empty list removes it.
	ForbiddenTitleTerms *[]string
	// D1207: ReadWhole nil leaves the list, an empty one removes it.
	ReadWhole *[]string
	// Description: nil leaves the key, "" removes it.
	Description *string
	// ConceptTypes nil leaves the list, an empty one removes it (the map is
	// then flexible); a non-empty list makes the map strict (D907: the mode is
	// derived from it).
	ConceptTypes *[]string
	// Title renames the map: the title key and the H1 that repeats it, in
	// _map.md and in index.md. nil leaves it; "" is refused, a map has one.
	Title *string
	// Guard, when set, sees the contract before and after the change and may
	// refuse it: nothing has been written yet (D907 uses it to demand a reason
	// for a loosening).
	Guard func(before, after MapContract) error
}

// UpdateMapContract rewrites the contract keys of an existing map's _map.md,
// leaving every other key, its comments and the descriptor body untouched,
// and returns the contract as read back from disk (#320: before it existed
// the contract could only be set at creation). upd.Guard sees the contract
// before and after the change and can refuse it before anything is written
// (map_update's loosening reason, D907). A legacy _archive.md descriptor is refused rather than rewritten: that form
// is read-compat only and is never written (D77).
func (kb *KB) UpdateMapContract(name string, upd MapContractUpdate) (MapContract, error) {
	if _, err := okf.PathToID(name + ".md"); err != nil {
		return MapContract{}, fmt.Errorf("%w: invalid map name %q", okf.ErrInvalidPath, name)
	}
	relPath, err := kb.mapDescriptorRelPath(name)
	if err != nil {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: %w", name, err)
	}
	if gopath.Base(relPath) != "_map.md" {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: legacy _archive.md descriptor — rewrite it as _map.md with a kind first (D77)", name)
	}
	content, err := kb.ReadRaw(relPath)
	if err != nil {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: %w", name, err)
	}
	fmRaw, body, ok := okf.SplitFrontmatter(content)
	if !ok {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: missing frontmatter in _map.md", name)
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: %w", name, err)
	}

	before, err := kb.ReadMapContract(name)
	if err != nil {
		return MapContract{}, err
	}
	setList := func(key string, values []string) {
		if v := sortedUnique(values); len(v) > 0 {
			fm.Set(key, v)
		} else {
			fm.Delete(key)
		}
	}
	if upd.RequiredFields != nil {
		for _, key := range fm.Keys() {
			if key == "required_fields" || strings.HasPrefix(key, "required_fields.") {
				fm.Delete(key)
			}
		}
		types := make([]string, 0, len(upd.RequiredFields))
		for typ := range upd.RequiredFields {
			if strings.TrimSpace(typ) == "" || strings.Contains(typ, ".") {
				return MapContract{}, fmt.Errorf("UpdateMapContract %s: required_fields type %q must be a concept type or \"*\" and contain no '.'", name, typ)
			}
			types = append(types, typ)
		}
		sort.Strings(types)
		for _, typ := range types {
			setList("required_fields."+typ, upd.RequiredFields[typ])
		}
	}
	if upd.FieldValues != nil {
		for _, key := range fm.Keys() {
			if strings.HasPrefix(key, "field_values.") {
				fm.Delete(key)
			}
		}
		wide := upd.FieldValues[AllTypes]
		byType := map[string]map[string][]string{}
		for typ, fields := range upd.FieldValues {
			if strings.TrimSpace(typ) == "" || strings.Contains(typ, ".") {
				return MapContract{}, fmt.Errorf("UpdateMapContract %s: field_values type %q must be a concept type or \"*\" and contain no '.'", name, typ)
			}
			if typ != AllTypes {
				byType[typ] = fields
			}
		}
		for _, k := range fieldValueKeys(wide, byType) {
			fm.Set(k.name, k.values)
		}
	}
	if upd.ForbiddenFields != nil {
		setList("forbidden_fields", *upd.ForbiddenFields)
	}
	if upd.OpenStatuses != nil {
		setList("open_statuses", *upd.OpenStatuses)
	}
	if upd.OpenField != nil {
		f := strings.TrimSpace(*upd.OpenField)
		switch {
		case f == "":
			fm.Delete("open_field")
		case !validOpenField(f):
			return MapContract{}, fmt.Errorf("open_field must be a flat frontmatter key: one word, no whitespace or '.'")
		default:
			fm.Set("open_field", f)
		}
	}
	if upd.OpenMarkers != nil {
		setList("open_markers", *upd.OpenMarkers)
	}
	if upd.StaleAfterDays != nil {
		// N>0 sets, -1 deletes (back to the default). An integer schema cannot
		// carry null, so -1 is the reset. 0 would switch staleness off (D346),
		// which D907 removed.
		switch n := *upd.StaleAfterDays; {
		case n > 0:
			fm.Set("stale_after", strconv.Itoa(n))
		case n == -1:
			fm.Delete("stale_after")
		default:
			return MapContract{}, fmt.Errorf("stale_after must be a positive number of days or -1 (the default): staleness cannot be switched off")
		}
	}
	if upd.HarvestAfterDays != nil {
		switch n := *upd.HarvestAfterDays; {
		case n > 0:
			fm.Set("harvest_after", strconv.Itoa(n))
		case n == -1:
			fm.Delete("harvest_after")
		default:
			return MapContract{}, fmt.Errorf("harvest_after must be a positive number of days or -1 (the default): harvesting cannot be switched off")
		}
	}
	if err := kb.applyOntologyUpdate(name, fm, upd); err != nil {
		return MapContract{}, err
	}
	if upd.Templates != nil {
		for _, slug := range *upd.Templates {
			if !ValidTemplateSlug(slug) {
				return MapContract{}, fmt.Errorf("templates: %q is not a template slug (lowercase, hyphenated)", slug)
			}
		}
		setList("templates", *upd.Templates)
	}
	if upd.DefaultTemplate != nil {
		if v := strings.TrimSpace(*upd.DefaultTemplate); v != "" {
			if !ValidTemplateSlug(v) {
				return MapContract{}, fmt.Errorf("default_template: %q is not a template slug (lowercase, hyphenated)", v)
			}
			fm.Set("default_template", v)
		} else {
			fm.Delete("default_template")
		}
	}
	if upd.PromoteTo != nil {
		if v := strings.TrimSpace(*upd.PromoteTo); v != "" {
			if _, err := okf.PathToID(v + ".md"); err != nil || strings.Contains(v, "/") {
				return MapContract{}, fmt.Errorf("UpdateMapContract %s: promote_to %q must be a map name", name, v)
			}
			fm.Set("promote_to", v)
		} else {
			fm.Delete("promote_to")
		}
	}
	if upd.ProcedureHeadings != nil {
		setList("procedure_headings", *upd.ProcedureHeadings)
	}
	if upd.ForbiddenTitleTerms != nil {
		setList("forbidden_title_terms", *upd.ForbiddenTitleTerms)
	}
	if upd.ReadWhole != nil {
		setList("read_whole", *upd.ReadWhole)
	}
	if upd.WorkMap != nil {
		if v := strings.TrimSpace(*upd.WorkMap); v != "" {
			if !kb.isMapName(v) {
				return MapContract{}, fmt.Errorf("UpdateMapContract %s: work_map %q must name an existing map", name, v)
			}
			fm.Set("work_map", v)
		} else {
			fm.Delete("work_map")
		}
	}
	if upd.Index != nil {
		switch v := strings.TrimSpace(*upd.Index); v {
		case IndexGenerated:
			fm.Set("index", v)
		case "", "curated":
			fm.Delete("index")
		default:
			return MapContract{}, fmt.Errorf("UpdateMapContract %s: index %q must be generated or curated", name, v)
		}
	}
	if upd.Glossary != nil {
		if *upd.Glossary {
			fm.Set("glossary", "true")
		} else {
			fm.Delete("glossary")
		}
	}
	if upd.ValueSynonyms != nil {
		for _, key := range fm.Keys() {
			if strings.HasPrefix(key, "value_synonyms.") {
				fm.Delete(key)
			}
		}
		canon := make([]string, 0, len(upd.ValueSynonyms))
		for c := range upd.ValueSynonyms {
			canon = append(canon, c)
		}
		sort.Strings(canon)
		for _, c := range canon {
			if strings.TrimSpace(c) == "" || strings.Contains(c, ".") {
				return MapContract{}, fmt.Errorf("UpdateMapContract %s: value_synonyms canonical %q must be non-empty and contain no '.'", name, c)
			}
			setList("value_synonyms."+c, upd.ValueSynonyms[c])
		}
	}
	if upd.Description != nil {
		// Unwrapped: the message is the one map_create gives.
		if err := CheckMapDescription(*upd.Description); err != nil {
			return MapContract{}, err
		}
		if d := strings.TrimSpace(*upd.Description); d != "" {
			fm.Set("description", d)
		} else {
			fm.Delete("description")
		}
	}
	var oldTitle, newTitle string
	if upd.Title != nil {
		newTitle = strings.TrimSpace(*upd.Title)
		if newTitle == "" || strings.ContainsAny(newTitle, "\n\r") {
			return MapContract{}, fmt.Errorf("UpdateMapContract %s: title must be one non-empty line", name)
		}
		if v, ok := fm.Get("title"); ok {
			oldTitle, _ = v.(string)
		}
		fm.Set("title", newTitle)
		body = retitleH1(body, oldTitle, newTitle)
	}

	if upd.Templates != nil || upd.DefaultTemplate != nil {
		if v, ok := fm.Get("default_template"); ok {
			def, _ := v.(string)
			listed := false
			if tv, ok := fm.Get("templates"); ok {
				ts, _ := tv.([]string)
				for _, t := range ts {
					listed = listed || t == def
				}
			}
			if def != "" && !listed {
				return MapContract{}, fmt.Errorf("UpdateMapContract %s: default_template %q must be one of the map's templates: add it to templates in the same call", name, def)
			}
		}
	}

	if upd.Guard != nil {
		if err := upd.Guard(before, kb.contractFromMeta(relPath, fm)); err != nil {
			return MapContract{}, err
		}
	}
	abs, err := kb.ResolvePath(relPath)
	if err != nil {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: %w", name, err)
	}
	out := "---\n" + fm.Serialize() + "\n---\n" + body
	// The index.md is computed before _map.md is written: whatever can be
	// refused from the inputs is refused while nothing has changed.
	var indexAbs string
	var indexOut []byte
	if upd.Title != nil {
		indexAbs, indexOut, err = kb.planRetitleIndex(name, oldTitle, newTitle)
		if err != nil {
			return MapContract{}, fmt.Errorf("UpdateMapContract %s: %w", name, err)
		}
	}
	prev, prevErr := os.ReadFile(abs)
	if err := writeFileAtomic(abs, []byte(out)); err != nil {
		return MapContract{}, fmt.Errorf("UpdateMapContract %s: write _map.md: %w", name, err)
	}
	if indexAbs != "" {
		if err := writeFileAtomic(indexAbs, indexOut); err != nil {
			if prevErr == nil {
				_ = writeFileAtomic(abs, prev) // do not leave a map renamed without its index
			}
			return MapContract{}, fmt.Errorf("UpdateMapContract %s: write index.md: %w", name, err)
		}
	}
	return kb.ReadMapContract(name)
}

// applyOntologyUpdate writes concept_types (D322). The map's mode is derived
// from it (D907): a non-empty list is strict, no list is flexible, so there is
// no ontology_mode key to keep in step.
func (kb *KB) applyOntologyUpdate(name string, fm *okf.Frontmatter, upd MapContractUpdate) error {
	if upd.ConceptTypes == nil {
		return nil
	}
	var types []string
	for _, t := range *upd.ConceptTypes {
		if strings.TrimSpace(t) == "" {
			return fmt.Errorf("UpdateMapContract %s: concept_types must not contain an empty type", name)
		}
		types = append(types, strings.TrimSpace(t))
	}
	if types = uniqueKeepOrder(types); len(types) > 0 {
		fm.Set("concept_types", types)
	} else {
		fm.Delete("concept_types")
	}
	return nil
}

// uniqueKeepOrder drops repeated values, keeping the first occurrence.
func uniqueKeepOrder(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// planRetitleIndex computes a map's new index.md, which repeats the title in
// its own frontmatter and H1: a map renamed in _map.md alone would show two
// names. It writes nothing, so UpdateMapContract can refuse before touching
// _map.md. A map without an index.md has nothing to carry: the path is "".
func (kb *KB) planRetitleIndex(name, oldTitle, newTitle string) (string, []byte, error) {
	relPath := name + "/index.md"
	content, err := kb.ReadRaw(relPath)
	if err != nil {
		// ReadRaw reports a missing file as okf.ErrNotFound, not fs.ErrNotExist.
		if errors.Is(err, okf.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return "", nil, nil
		}
		return "", nil, fmt.Errorf("read index.md: %w", err)
	}
	fmRaw, body, ok := okf.SplitFrontmatter(content)
	if !ok {
		return "", nil, nil
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return "", nil, fmt.Errorf("index.md: %w", err)
	}
	if v, ok := fm.Get("title"); ok {
		if s, _ := v.(string); s == oldTitle || oldTitle == "" {
			fm.Set("title", newTitle)
		}
	}
	abs, err := kb.ResolvePath(relPath)
	if err != nil {
		return "", nil, err
	}
	return abs, []byte("---\n" + fm.Serialize() + "\n---\n" + retitleH1(body, oldTitle, newTitle)), nil
}

// retitleH1 replaces the body's first H1 when it repeats the old title; an H1
// someone wrote differently is theirs and stays.
func retitleH1(body, oldTitle, newTitle string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "# ") {
			continue
		}
		if strings.TrimSpace(strings.TrimPrefix(line, "# ")) == oldTitle {
			lines[i] = "# " + newTitle
		}
		break
	}
	return strings.Join(lines, "\n")
}

func sortedUnique(values []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}

// DeleteMap removes a map or journal directory, but only if it is empty —
// i.e. it contains nothing but the scaffold files written by CreateMap
// (_map.md, index.md, log.md). If any concept remains under it, the map is
// left untouched and the error lists the concepts so the caller can move
// them out first (concept_move) before retrying.
//
// With force, regular non-Markdown files directly under the map dir (loose
// files no other tool can reach, D762) are deleted with it and returned as
// paths relative to data/. Concepts and directories still refuse (D88).
func (kb *KB) DeleteMap(name string, force bool) ([]string, error) {
	if _, err := okf.PathToID(name + ".md"); err != nil {
		return nil, fmt.Errorf("%w: invalid map name %q", okf.ErrInvalidPath, name)
	}
	// No reserved-name check here, unlike CreateMapWithContract: DeleteMap
	// acts on data/<name>/, so an empty data/services/ scaffold left by the
	// pre-D269 map_create can still be removed by the operator.
	mapAbs := filepath.Join(kb.DataRoot(), name)
	if _, err := os.Stat(mapAbs); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("DeleteMap: map %q does not exist", name)
		}
		return nil, fmt.Errorf("DeleteMap: %w", err)
	}

	// Walk the physical tree rather than WalkConcepts: non-Markdown assets
	// and asset-only directories are deliberately invisible to the concept
	// graph, but map_delete must never RemoveAll either kind silently.
	var remaining, loose []string
	err := filepath.WalkDir(mapAbs, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == mapAbs {
			return nil
		}
		rel, err := filepath.Rel(mapAbs, path)
		if err != nil {
			return err
		}
		if filepath.Dir(rel) == "." && !d.IsDir() && (rel == "_map.md" || rel == "_archive.md" || rel == "index.md" || rel == "log.md") {
			return nil
		}
		entry := filepath.ToSlash(rel)
		// Loose = a regular, non-.md file directly under the map. Never a
		// subdirectory (expanded concept, asset-only dir, sub-map: D88), a
		// .md file (a concept) or a symlink (never followed, so its target
		// is unknowable): those stay in remaining even with force (D762).
		if filepath.Dir(rel) == "." && d.Type().IsRegular() && !strings.HasSuffix(entry, ".md") {
			loose = append(loose, name+"/"+entry)
			if force {
				return nil
			}
		}
		if !d.IsDir() && strings.HasSuffix(entry, ".md") {
			entry = strings.TrimSuffix(entry, ".md")
		}
		remaining = append(remaining, name+"/"+entry)
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("DeleteMap: %w", err)
	}
	if len(remaining) > 0 {
		sort.Strings(remaining)
		hint := ""
		if len(remaining) == len(loose) {
			hint = "; pass force: true to delete these loose files with the map"
		}
		return nil, fmt.Errorf("DeleteMap: map %q is not empty; remove or move these entries first: %s%s", name, strings.Join(CapList(remaining, 10), ", "), hint)
	}

	if err := os.RemoveAll(mapAbs); err != nil {
		return nil, fmt.Errorf("DeleteMap: remove %q: %w", name, err)
	}
	if !force {
		return nil, nil
	}
	sort.Strings(loose)
	return loose, nil
}

// CapList returns at most n items, with "..." marking a truncated tail.
func CapList(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return append(append([]string{}, items[:n]...), "...")
}

// ReadArchiveMeta reads and parses the frontmatter of an archive/map's
// descriptor, preferring "_map.md" over the legacy "_archive.md"
// (mapDescriptorRelPath, D77 WP1). A legacy "_archive.md" with no explicit
// "kind" field is treated as kind: map, so callers never see a Map without a
// kind.
func (kb *KB) ReadArchiveMeta(archive string) (*okf.Frontmatter, error) {
	kb.archiveMetaReads.Add(1)
	relPath, err := kb.mapDescriptorRelPath(archive)
	if err != nil {
		return nil, fmt.Errorf("ReadArchiveMeta %s: %w", archive, err)
	}
	content, err := kb.ReadRaw(relPath)
	if err != nil {
		return nil, fmt.Errorf("ReadArchiveMeta %s: %w", archive, err)
	}
	fmRaw, _, ok := okf.SplitFrontmatter(content)
	if !ok {
		return nil, fmt.Errorf("ReadArchiveMeta %s: missing frontmatter in %s", archive, filepath.Base(relPath))
	}
	parsed, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return nil, fmt.Errorf("ReadArchiveMeta %s: %w", archive, err)
	}
	if _, hasKind := parsed.Get("kind"); !hasKind {
		parsed.Set("kind", "map")
	}
	return parsed, nil
}

// ReadArchiveMetaStrict is ReadArchiveMeta for a write that a map's contract
// judges: a map with no descriptor is no constraint (nil, nil), but a
// descriptor that exists and cannot be read refuses the write instead of
// switching the contract off silently (#1510). The error names the
// descriptor.
func (kb *KB) ReadArchiveMetaStrict(archive string) (*okf.Frontmatter, error) {
	meta, err := kb.ReadArchiveMeta(archive)
	if err == nil {
		return meta, nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, okf.ErrNotFound) {
		return nil, nil
	}
	return nil, fmt.Errorf("the descriptor of map %s is unreadable, so its contract cannot be checked: %v. Fix the frontmatter of %s/_map.md first", archive, err, archive)
}

// RawReads reports how many files ReadRaw has been asked for, over this KB's
// lifetime (test seam).
func (kb *KB) RawReads() int { return int(kb.rawReads.Load()) }

// ArchiveMetaReads reports how many map descriptors this KB has read and
// parsed, over its lifetime (test seam, like GraphValidations).
func (kb *KB) ArchiveMetaReads() int { return int(kb.archiveMetaReads.Load()) }

// AllTypes is the type key of required_fields.<type|*> and
// field_values.<type|*>.<field> that stands for every concept type (D907).
const AllTypes = "*"

// legacyContractKeys are the contract keys D907 removed: each one switched a
// check off or loosened it (or, for ontology_mode and the two flat shapes,
// duplicated what another key already said). They take no part in the
// contract; contract_legacy_key reports them and the repair drops them.
var legacyContractKeys = map[string]bool{
	"lint_ignore": true, "require_template": true, "template_sections": true,
	"require_index_entry": true, "machine_path_allow_prefixes": true,
	"repeated_fact_min": true, "hotspot_in_degree": true, "hotspot_bytes": true,
	"oversize_bytes": true, "oversize_concepts": true, "title_max_length": true,
	"ontology_mode": true,
}

// LegacyContractKeys lists, sorted, the removed keys of a map descriptor's
// frontmatter (D907): the keys of legacyContractKeys; the flat required_fields
// and field_values.<field> shapes, replaced by the `*` entry of the one shape;
// and stale_after / harvest_after set to 0, which switched the ageing off.
func LegacyContractKeys(meta *okf.Frontmatter) []string {
	if meta == nil {
		return nil
	}
	var out []string
	for _, key := range meta.Keys() {
		switch {
		case legacyContractKeys[key], key == "required_fields":
			out = append(out, key)
		case strings.HasPrefix(key, "field_values.") && strings.Count(key, ".") == 1:
			out = append(out, key)
		case key == "stale_after" || key == "harvest_after":
			if v, _ := meta.Get(key); strings.TrimSpace(fmt.Sprint(v)) == "0" {
				out = append(out, key)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ReadMapContract reads a map's optional lint contract. Unknown descriptor
// keys remain ignored for permissive consumption; malformed recognized keys
// are returned as findings for lint to surface without blocking reads.
func (kb *KB) ReadMapContract(archive string) (MapContract, error) {
	relPath, err := kb.mapDescriptorRelPath(archive)
	if err != nil {
		return MapContract{}, fmt.Errorf("ReadMapContract %s: %w", archive, err)
	}
	meta, err := kb.ReadArchiveMeta(archive)
	if err != nil {
		return MapContract{}, err
	}
	return kb.contractFromMeta(relPath, meta), nil
}

// contractFromMeta is the parser of a descriptor's frontmatter, shared by
// ReadMapContract and the guard of UpdateMapContract (which judges the
// contract before it is written).
func (kb *KB) contractFromMeta(relPath string, meta *okf.Frontmatter) MapContract {
	contract := MapContract{RequiredFieldsByType: map[string][]string{}}
	if kind, ok := meta.Get("kind"); ok {
		contract.Kind, _ = kind.(string)
	}
	if d, ok := meta.Get("description"); ok {
		contract.Description, _ = d.(string)
	}
	// The ontology mode is derived from the list (D907), never read.
	if ctVal, ok := meta.Get("concept_types"); ok {
		if ctList, ok := ctVal.([]string); ok {
			contract.ConceptTypes = ctList
		}
	}
	contract.OntologyMode = "flexible"
	if len(contract.ConceptTypes) > 0 {
		contract.OntologyMode = "strict"
	}
	contract.LegacyKeys = LegacyContractKeys(meta)
	malformedKeys := map[string]bool{}
	bad := func(key string) {
		if malformedKeys[key] {
			return
		}
		malformedKeys[key] = true
		contract.Malformed = append(contract.Malformed, ContractMalformed{Descriptor: relPath, Key: key})
	}
	for _, key := range meta.Keys() {
		if key != "required_fields" && !strings.HasPrefix(key, "required_fields.") &&
			key != "forbidden_fields" && !strings.HasPrefix(key, "field_values.") &&
			!strings.HasPrefix(key, "value_synonyms.") &&
			key != "open_statuses" && key != "open_field" && key != "stale_after" && key != "harvest_after" && key != "open_markers" &&
			key != "templates" && key != "default_template" &&
			key != "promote_to" && key != "procedure_headings" && key != "glossary" &&
			key != "index" && key != "work_map" &&
			key != "forbidden_title_terms" && key != "read_whole" {
			continue
		}
		value, _ := meta.Get(key)
		switch {
		case strings.HasPrefix(key, "field_values."):
			vals, ok := value.([]string)
			parts := strings.Split(strings.TrimPrefix(key, "field_values."), ".")
			if !ok || len(parts) > 2 {
				bad(key)
				continue
			}
			seen := map[string]bool{}
			valid := make([]string, 0, len(vals))
			for _, v := range vals {
				if v = strings.TrimSpace(v); v != "" && !seen[v] {
					seen[v] = true
					valid = append(valid, v)
				}
			}
			empty := false
			for _, p := range parts {
				empty = empty || strings.TrimSpace(p) == ""
			}
			if empty || len(valid) == 0 || len(valid) != len(vals) {
				bad(key)
				if empty || len(valid) == 0 {
					continue
				}
			}
			sort.Strings(valid)
			// field_values.<field> is the removed flat shape; it reads as the
			// `*` entry until the repair moves it (D907).
			typ, field := AllTypes, parts[0]
			if len(parts) == 2 {
				typ, field = parts[0], parts[1]
			}
			if typ == AllTypes {
				if contract.FieldValues == nil {
					contract.FieldValues = map[string][]string{}
				}
				contract.FieldValues[field] = valid
				continue
			}
			if contract.FieldValuesByType == nil {
				contract.FieldValuesByType = map[string]map[string][]string{}
			}
			if contract.FieldValuesByType[typ] == nil {
				contract.FieldValuesByType[typ] = map[string][]string{}
			}
			contract.FieldValuesByType[typ][field] = valid
		case key == "open_statuses" || key == "open_markers":
			vals, ok := value.([]string)
			if !ok || len(vals) == 0 {
				bad(key)
				continue
			}
			if key == "open_statuses" {
				contract.OpenStatuses = vals
			} else {
				contract.OpenMarkers = vals
			}
		case key == "open_field":
			v, _ := value.(string)
			v = strings.TrimSpace(v)
			if !validOpenField(v) {
				bad(key)
				continue
			}
			contract.OpenField = v
		case key == "index":
			v, _ := value.(string)
			switch strings.TrimSpace(v) {
			case IndexGenerated:
				contract.Index = IndexGenerated
			case "curated":
			default:
				bad(key)
				continue
			}
		case key == "stale_after" || key == "harvest_after":
			s, _ := value.(string)
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || n < 0 {
				bad(key)
				continue
			}
			// 0 switched the ageing off (D346, D347); it is a removed key now
			// and means the default, like an absent one.
			if key == "stale_after" {
				contract.StaleAfterDays = n
			} else {
				contract.HarvestAfterDays = n
			}
		case key == "glossary":
			v, ok := value.(string)
			if !ok || (v != "true" && v != "false") {
				bad(key)
				continue
			}
			contract.Glossary = v == "true"
		case key == "templates":
			vals, ok := value.([]string)
			if !ok {
				bad(key)
				continue
			}
			seen := map[string]bool{}
			for _, v := range vals {
				v = strings.TrimSpace(v)
				if !ValidTemplateSlug(v) || seen[v] {
					bad(key)
					continue
				}
				seen[v] = true
				contract.Templates = append(contract.Templates, v)
			}
			sort.Strings(contract.Templates)
		case key == "default_template":
			v, ok := value.(string)
			v = strings.TrimSpace(v)
			if !ok || !ValidTemplateSlug(v) {
				bad(key)
				continue
			}
			contract.DefaultTemplate = v
		case key == "promote_to":
			v, ok := value.(string)
			v = strings.TrimSpace(v)
			if _, err := okf.PathToID(v + ".md"); !ok || v == "" || err != nil || strings.Contains(v, "/") {
				bad(key)
				continue
			}
			contract.PromoteTo = v
		case key == "work_map":
			v, ok := value.(string)
			v = strings.TrimSpace(v)
			if !ok || !kb.isMapName(v) {
				bad(key)
				continue
			}
			contract.WorkMap = v
		case key == "forbidden_title_terms":
			vals, ok := value.([]string)
			if !ok || len(vals) == 0 {
				bad(key)
				continue
			}
			contract.ForbiddenTitleTerms = vals
		case key == "procedure_headings":
			vals, ok := value.([]string)
			if !ok || len(vals) == 0 {
				bad(key)
				continue
			}
			contract.ProcedureHeadings = vals
		case key == "read_whole":
			vals, ok := value.([]string)
			if !ok || len(vals) == 0 {
				bad(key)
				continue
			}
			contract.ReadWhole = vals
		case strings.HasPrefix(key, "value_synonyms."):
			canonical := strings.TrimSpace(strings.TrimPrefix(key, "value_synonyms."))
			syns, ok := value.([]string)
			if !ok || canonical == "" || strings.Contains(canonical, ".") || len(syns) == 0 {
				bad(key)
				continue
			}
			if contract.ValueSynonyms == nil {
				contract.ValueSynonyms = map[string][]string{}
			}
			for _, s := range syns {
				if s = strings.TrimSpace(s); s != "" {
					contract.ValueSynonyms[canonical] = append(contract.ValueSynonyms[canonical], s)
				}
			}
		case key == "forbidden_fields":
			fields, ok := value.([]string)
			if !ok {
				bad(key)
				continue
			}
			seen := map[string]bool{}
			valid := make([]string, 0, len(fields))
			for _, field := range fields {
				field = strings.TrimSpace(field)
				if field == "" || seen[field] {
					bad(key)
					continue
				}
				seen[field] = true
				valid = append(valid, field)
			}
			sort.Strings(valid)
			contract.ForbiddenFields = valid
		case key == "required_fields" || strings.HasPrefix(key, "required_fields."):
			fields, ok := value.([]string)
			if !ok {
				bad(key)
				continue
			}
			seen := map[string]bool{}
			valid := make([]string, 0, len(fields))
			malformed := false
			for _, field := range fields {
				field = strings.TrimSpace(field)
				if field == "" || seen[field] {
					malformed = true
					continue
				}
				seen[field] = true
				valid = append(valid, field)
			}
			if malformed {
				bad(key)
			}
			sort.Strings(valid)
			typ := strings.TrimPrefix(key, "required_fields.")
			if key == "required_fields" || typ == AllTypes {
				// The flat key is the removed shape of required_fields.*; both
				// read as the same entry until the repair moves it (D907).
				contract.RequiredFields = sortedUnique(append(contract.RequiredFields, valid...))
				continue
			}
			if strings.TrimSpace(typ) == "" {
				bad(key)
				continue
			}
			contract.RequiredFieldsByType[typ] = valid
		}
	}
	// default_template names one of the shapes the map accepts (D352).
	if contract.DefaultTemplate != "" {
		listed := false
		for _, t := range contract.Templates {
			listed = listed || t == contract.DefaultTemplate
		}
		if !listed {
			bad("default_template")
			contract.DefaultTemplate = ""
		}
	}
	return contract
}

// Validate validates .md files in the scope (path relative to the KB; if empty, the entire KB).
// Returns the list of validation errors without stopping at the first one.
// Returns a Go error only for serious I/O errors.
func (kb *KB) Validate(scope string) ([]ValidationError, error) {
	if scope == "" {
		scope = "."
	}

	// The same scope forms lint takes: a trailing slash or backslashes are
	// normalized, a concept id names its own file (#2255).
	scope = strings.TrimSuffix(strings.ReplaceAll(scope, "\\", "/"), "/")
	if scope == "" {
		scope = "."
	}
	if err := kb.CheckScope(scope); err != nil {
		return nil, err
	}
	files, err := kb.listMDFiles(scope)
	if err != nil {
		return nil, fmt.Errorf("Validate: list files of scope %q: %w", scope, stripPath(err))
	}

	// Archive metadata cache: name → frontmatter (nil if not found or unreadable).
	archiveMeta := map[string]*okf.Frontmatter{}

	var errs []ValidationError

	for _, rel := range files {
		base := filepath.Base(rel)

		// index.md and log.md: only verify they are non-empty.
		if base == "index.md" || base == "log.md" {
			content, err := kb.ReadRaw(rel)
			if err != nil {
				return nil, fmt.Errorf("Validate: read %s: %w", rel, stripPath(err))
			}
			if strings.TrimSpace(content) == "" {
				errs = append(errs, ValidationError{Path: rel, Message: "empty file"})
			}
			continue
		}

		// _map.md (current) / _archive.md (legacy, D77 WP1): verify it has
		// frontmatter with the type matching its descriptor shape.
		if base == "_map.md" || base == "_archive.md" {
			content, err := kb.ReadRaw(rel)
			if err != nil {
				return nil, fmt.Errorf("Validate: read %s: %w", rel, stripPath(err))
			}
			fmRaw, _, ok := okf.SplitFrontmatter(content)
			if !ok {
				errs = append(errs, ValidationError{Path: rel, Message: "missing frontmatter"})
				continue
			}
			parsed, err := okf.ParseFrontmatter(fmRaw)
			if err != nil {
				errs = append(errs, ValidationError{Path: rel, Message: "unparseable frontmatter: " + err.Error()})
				continue
			}
			wantType := "Map"
			if base == "_archive.md" {
				wantType = "Archive" // legacy descriptor shape, pre-D77
			}
			if parsed.Type() != wantType {
				errs = append(errs, ValidationError{Path: rel, Message: "type: expected " + wantType + ", got: " + parsed.Type()})
			}
			continue
		}

		// Normal concept: verify frontmatter and required type field.
		content, err := kb.ReadRaw(rel)
		if err != nil {
			return nil, fmt.Errorf("Validate: read %s: %w", rel, stripPath(err))
		}

		fmRaw, _, ok := okf.SplitFrontmatter(content)
		if !ok {
			errs = append(errs, ValidationError{Path: rel, Message: "missing or unparseable frontmatter"})
			continue
		}

		parsed, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			errs = append(errs, ValidationError{Path: rel, Message: "unparseable frontmatter: " + err.Error()})
			continue
		}

		if parsed.Type() == "" {
			errs = append(errs, ValidationError{Path: rel, Message: "type field is required"})
			continue
		}

		// Check strict ontology for concepts inside an archive. rel is a KB
		// path, so its separator is a slash on every host — never
		// filepath.Separator, which would make this check silently do nothing
		// on Windows.
		parts := strings.SplitN(rel, "/", 2)
		if len(parts) < 2 {
			continue // top-level file: no archive to check
		}
		archiveName := parts[0]

		// Load (or use cached) archive metadata.
		if _, cached := archiveMeta[archiveName]; !cached {
			meta, readErr := kb.ReadArchiveMeta(archiveName)
			if readErr != nil {
				archiveMeta[archiveName] = nil // archive without a descriptor: skip ontology
			} else {
				archiveMeta[archiveName] = meta
			}
		}

		meta := archiveMeta[archiveName]
		if meta == nil {
			continue
		}

		// The mode is derived (D907): a non-empty concept_types makes the map
		// strict, whatever a leftover ontology_mode key says.
		ctVal, _ := meta.Get("concept_types")
		if ctList, ok := ctVal.([]string); ok && len(ctList) > 0 {
			allowed := make(map[string]bool, len(ctList))
			for _, ct := range ctList {
				allowed[ct] = true
			}
			if !allowed[parsed.Type()] {
				noun := "map"
				if kv, _ := meta.Get("kind"); kv == "archive" {
					noun = "archive"
				}
				errs = append(errs, ValidationError{
					Path:    rel,
					Message: fmt.Sprintf("type %q not allowed in %s %s (strict)", parsed.Type(), noun, archiveName),
				})
			}
		}
	}

	return errs, nil
}

// ErrUnknownScope is the error of a scope that names no map, folder or concept.
var ErrUnknownScope = errors.New("unknown scope")

// CheckScope refuses a scope (a map name or a path prefix, as lint, validate
// and gate_check take it) that names nothing in the KB, so a mistyped one never
// reads as a clean KB. The message carries no server path (#2239). An empty
// scope is the whole KB.
func (kb *KB) CheckScope(scope string) error {
	norm := strings.TrimSuffix(strings.ReplaceAll(scope, "\\", "/"), "/")
	if norm == "" || norm == "." {
		return nil
	}
	unknown := fmt.Errorf("%w %q; use a map name (map_list) or an id prefix", ErrUnknownScope, scope)
	abs, err := kb.ResolvePath(norm)
	if err != nil {
		return unknown
	}
	// The path must also be written as listed: a file system that ignores case
	// opens "Ops" and then matches no page (#2936).
	listed := func() error {
		if exact, _ := kb.Names().Listed(norm); exact {
			return nil
		}
		return unknown
	}
	if _, err := os.Stat(abs); err == nil {
		return listed() // a folder, or the concept's own file
	}
	if fi, err := os.Stat(abs + ".md"); err == nil && !fi.IsDir() {
		return listed()
	}
	return unknown
}

// listMDFiles recursively lists .md files in a directory relative to the data root.
// Returned paths are relative to DataRoot() so they can be passed back to ReadRaw.
func (kb *KB) listMDFiles(relDir string) ([]string, error) {
	absDir, err := kb.ResolvePath(relDir)
	if err != nil {
		return nil, err
	}
	// A concept id names a file, not a folder: the scope is that one file.
	if _, err := os.Stat(absDir); err != nil {
		if fi, err := os.Stat(absDir + ".md"); err == nil && !fi.IsDir() {
			return []string{filepath.ToSlash(relDir) + ".md"}, nil
		}
	}
	// services/ lives at the KB root, so its paths are relative to Root: a path
	// relative to DataRoot would climb out with "../" and not resolve back.
	base := kb.baseFor(relDir)
	var files []string
	err = walkVisibleDirs(absDir, func(p string, d fs.DirEntry) {
		if !d.IsDir() && strings.HasSuffix(p, ".md") {
			rel, _ := filepath.Rel(base, p)
			files = append(files, filepath.ToSlash(rel))
		}
	})
	return files, err
}

// stripPath drops the filesystem path an *fs.PathError carries, so an error
// that reaches a tool caller names no server path (#2255).
func stripPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	return err
}

// TemplateTexts returns the bodies of the KB's templates/*.md, in name
// order: what lint compares against to tell template boilerplate from a
// repeated fact (D301). Unreadable entries and symlinks are skipped.
func (kb *KB) TemplateTexts() []string {
	dir := filepath.Join(kb.Root, "templates")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		_, body, _ := okf.SplitFrontmatter(string(data))
		out = append(out, body)
	}
	return out
}

// TemplateTypes returns, sorted and without duplicates, the concept types the
// KB's templates/*.md declare in their frontmatter (D357): with the
// concept_types of its strict maps, the palette unknown_type compares a
// concept's type with. A template without a literal type (empty, or a
// placeholder) declares none; unreadable entries and symlinks are skipped.
func (kb *KB) TemplateTypes() []string {
	dir := filepath.Join(kb.Root, "templates")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		raw, _, ok := okf.SplitFrontmatter(string(data))
		if !ok {
			continue
		}
		fm, err := okf.ParseFrontmatter(raw)
		if err != nil {
			continue
		}
		t := strings.TrimSpace(fm.Type())
		if t == "" || strings.Contains(t, "{{") || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// templateH2 is the section list a template promises: its H2 headings outside
// fenced code, or — for a template written as a fenced markdown sample, a
// common shape — the H2 headings of its first fenced block.
func templateH2(body string) []string {
	sections, _ := scanTemplate(body)
	return sections
}

// TemplatePageBody is the body a page created from a template starts with: the
// content of the template's fenced sample when its sections come from one (the
// text around the fence is guidance for the writer, not page content), else the
// template body as written. It shares scanTemplate with templateH2, so the page
// always carries the sections the template promises.
func TemplatePageBody(body string) string {
	if _, sample := scanTemplate(body); sample != nil {
		return strings.TrimRight(strings.Join(sample, "\n"), "\n") + "\n"
	}
	return body
}

// scanTemplate reads a template body once. sections is what templateH2
// returns; sample holds the lines of the first fenced block when the sections
// come from it (no H2 outside fenced code, at least one inside), nil otherwise.
func scanTemplate(body string) (sections, sample []string) {
	var outside, firstBlock, firstLines []string
	inFence, blocks := false, 0
	for _, line := range strings.Split(body, "\n") {
		// A bare fence closes; an opener with an info string ("```markdown")
		// inside an open block is read as the author meant it — the previous
		// sample ended unclosed and a new one starts — not as CommonMark
		// would, which would merge two samples into one section list.
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") {
			switch {
			case !inFence:
				blocks++
				inFence = true
			case strings.Trim(trimmed, "`") == "":
				inFence = false
			default:
				blocks++
			}
			continue
		}
		if inFence && blocks == 1 {
			firstLines = append(firstLines, line)
		}
		if !strings.HasPrefix(line, "## ") {
			continue
		}
		h := strings.TrimSpace(strings.TrimRight(strings.TrimPrefix(line, "## "), "#"))
		switch {
		case h == "":
		case !inFence:
			outside = append(outside, h)
		case blocks == 1:
			firstBlock = append(firstBlock, h)
		}
	}
	if len(outside) > 0 {
		return outside, nil
	}
	if len(firstBlock) > 0 {
		return firstBlock, firstLines
	}
	return nil, nil
}

// H2Line is one level-2 heading outside fenced code.
type H2Line struct {
	Line int    // index into strings.Split(body, "\n")
	Text string // as written, trimmed, inline code kept
}

// H2Lines lists a body's level-2 headings with their line index, ignoring
// fenced code. The code-masked body only decides whether a line is a heading;
// the text comes from the original line (same index, the mask keeps the line
// structure), so "## Run `make gate` first" keeps its backticked words, as
// scanTemplate keeps them for a template.
func H2Lines(body string) []H2Line {
	orig := strings.Split(body, "\n")
	var out []H2Line
	for i, line := range strings.Split(MaskCodeSpans(body), "\n") {
		if !strings.HasPrefix(line, "## ") {
			continue
		}
		if h := strings.TrimSpace(strings.TrimRight(strings.TrimPrefix(orig[i], "## "), "#")); h != "" {
			out = append(out, H2Line{Line: i, Text: h})
		}
	}
	return out
}

// H2Headings lists a body's level-2 headings in order, ignoring fenced code.
func H2Headings(body string) []string {
	var out []string
	for _, h := range H2Lines(body) {
		out = append(out, h.Text)
	}
	return out
}

// defaultInstructionsContent is the instructions.md a new KB starts with
// (D325): generic, English, no KB-specific names. The operator replaces it as
// the KB matures. It must never carry the `preamble: none` directive.
const defaultInstructionsContent = "# How to use this KB\n\n" +
	"Reply in **English** unless the operator writes in another language.\n\n" +
	"## Status convention\n\n" +
	"- `active` means the page is valid and current, not that work is open.\n" +
	"- `open`: work accepted or queued, not started.\n" +
	"- `in-progress`: execution has started; set it in the same write that records the first progress.\n" +
	"- `blocked`: progress cannot continue; declare `waiting_on` and `review_after`.\n" +
	"- A finished task is `done`; a reference that stays valid is `reference`.\n\n" +
	"## Write discipline\n\n" +
	"- Act on every finding a write returns: fix or acknowledge it before moving on.\n" +
	"- Run `gate_check` at the end of a session and resolve what it reports.\n" +
	"- Every write is a git commit, revertible. Close sessions with `log_append`.\n"

// MapDescriptionMax is the longest Map description a tool writes, in runes.
const MapDescriptionMax = 140

// CheckMapDescription refuses a Map description that is not one line of at most
// MapDescriptionMax runes, surrounding whitespace aside. Empty is valid: the
// key is optional.
func CheckMapDescription(s string) error {
	s = strings.TrimSpace(s)
	// U+2028 and U+2029 are line breaks that unicode.IsControl does not report.
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) {
		return fmt.Errorf("description: must be one line, with no line break or control character")
	}
	if n := utf8.RuneCountInString(s); n > MapDescriptionMax {
		return fmt.Errorf("description: at most %d characters (got %d)", MapDescriptionMax, n)
	}
	return nil
}

// checkMapDescriptorInputs refuses a title or a concept type that cannot be
// written into a descriptor and read back as itself: a title with a line break
// would add keys, an empty type or one holding ',' or ']' would read back as
// several types or corrupt the list (#1510).
func checkMapDescriptorInputs(title string, conceptTypes []string) error {
	if strings.TrimSpace(title) == "" || strings.ContainsAny(title, "\n\r") {
		return fmt.Errorf("CreateMap: title must be one non-empty line")
	}
	for _, t := range conceptTypes {
		if strings.TrimSpace(t) == "" || strings.ContainsAny(t, ",[]\n\r") {
			return fmt.Errorf("CreateMap: concept type %q must be non-empty and contain no ',', '[' or ']'", t)
		}
	}
	return nil
}

// SetSopsAgeKeyResolver sets the function that finds the age key file of this
// KB; it runs on each SopsAgeKey call, so it must be cheap and safe to call
// concurrently.
func (k *KB) SetSopsAgeKeyResolver(f func() string) { k.sopsAgeKey.Store(&f) }

// SetSopsAgeKeyFile sets a constant age key path ("" for none).
func (k *KB) SetSopsAgeKeyFile(path string) {
	k.SetSopsAgeKeyResolver(func() string { return path })
}

// SopsAgeKey is the age key file path now, "" when there is none.
func (k *KB) SopsAgeKey() string {
	if f := k.sopsAgeKey.Load(); f != nil && *f != nil {
		return (*f)()
	}
	return ""
}

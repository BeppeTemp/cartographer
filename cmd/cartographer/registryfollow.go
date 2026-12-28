package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// The follower runs the plan of planRegistry against the live mount: the
// registry KB drives the mounted set. It decides nothing about an entry itself.

// What the last judgement of an entry leaves in its clone's local git config: a
// restart reads it in discovery, before (or without) a pass.
const (
	registryBranchKey    = "cartographer.registrybranch"
	registryWithdrawnKey = "cartographer.registrywithdrawn"
)

// registryPassWait is how long a pass, and so the start, waits for its clones.
// One that takes longer goes on and is taken up by a later pass.
var registryPassWait = 10 * time.Second

// maxRegistryClones is high on purpose: a silent remote holds its slot.
const maxRegistryClones = 16

// registryJob is the git work of one entry, running beside the follower: its
// clone, or the branch change of a mounted KB. Only the follower mounts, so an entry that changed meanwhile is judged again.
type registryJob struct {
	entry  kbregistry.Entry
	key    string
	done   chan struct{} // closed once the fields below are set
	dest   string
	reason string
	err    error
	moving *kb.KB // set for a branch change
}

// restoreRegistryMounts applies to discovered mounts what the registry last
// said of them: a withdrawn clone is not mounted, and a clone keeps its entry's
// branch, though the entry is now invalid or the registry cannot be read.
func restoreRegistryMounts(cfg *config.Config, mounts []kbMount, skipped *mcpserver.SkippedKBs) []kbMount {
	if cfg.Registry.KB == "" {
		return mounts
	}
	return slices.DeleteFunc(mounts, func(m kbMount) bool {
		if !m.Discovered || registryMark(m.Path) != cfg.Registry.KB {
			return false
		}
		if lifecycle := registryCloneConfig(m.Path, registryWithdrawnKey); lifecycle != "" {
			skipped.Set(mcpserver.SkippedKB{Name: m.Name, Reason: registryReason(lifecycle)})
			return true
		}
		return false
	})
}

// registryBranch is the entry's branch kept in a registry clone, "" otherwise.
func registryBranch(cfg *config.Config, dir string) string {
	if cfg.Registry.KB == "" || registryMark(dir) != cfg.Registry.KB {
		return ""
	}
	return registryCloneConfig(dir, registryBranchKey)
}

func registryReason(lifecycle string) string {
	if lifecycle == "revoked" {
		return registryRevokedReason
	}
	return registryArchivedReason
}

func registryCloneConfig(dir, key string) string {
	v, err := gitx.LocalConfig(dir, key)
	if err != nil {
		log.Printf("warning: registry: cannot read %s of a folder: %v", key, err)
	}
	return v
}

// remember keeps the judgement of e in its clone, if there is one.
func (f *registryFollower) remember(e kbregistry.Entry) {
	dir := filepath.Join(f.cfg.Data, e.Name)
	k, mounted := f.lm.kbByName(e.Name)
	if mounted {
		dir = k.Root
	}
	if !isGitRepoDir(dir) {
		return
	}
	withdrawn, branch := "", e.Branch
	if e.Lifecycle != "active" {
		// The branch stays: it is what a clone brought back by hand was on.
		withdrawn, branch = e.Lifecycle, registryCloneConfig(dir, registryBranchKey)
	} else if mounted && (f.jobs[e.Name] != nil || k.BranchOverride() != e.Branch) {
		// Not on it (yet; a running change may still be undone): a restart must not ask for more than was done.
		branch = registryCloneConfig(dir, registryBranchKey)
	}
	for _, kv := range [][2]string{{registryWithdrawnKey, withdrawn}, {registryBranchKey, branch}} {
		if registryCloneConfig(dir, kv[0]) == kv[1] {
			continue
		}
		if err := gitx.SetLocalConfig(dir, kv[0], kv[1]); err != nil {
			log.Printf("ERROR: registry: KB %q: a restart will not know %s: %v", e.Name, kv[0], err)
		}
	}
}

// registryRetry is the back-off of an entry whose execution failed.
type registryRetry struct {
	entry string // what the entry asked for: an edit is tried at once
	delay time.Duration
	due   time.Time
	// stalled is set while the entry is invalid: nothing changes, nothing is due.
	stalled bool
}

// registryFollower runs one pass at a time: its fields have one user.
type registryFollower struct {
	ctx     context.Context // cancelled by the shutdown
	cfg     *config.Config
	lm      *liveMounter
	skipped *mcpserver.SkippedKBs
	source  *kb.KB // the registry KB
	remotes kbregistry.Remotes
	now     func() time.Time

	configured map[string]bool
	head       string // of the registry KB at the last complete pass
	names      []string
	retries    map[string]registryRetry
	// findings are those of the last pass, by entry name.
	findings map[string][]kbregistry.Finding
	syncErr  string

	// The grants of the entries (registrygrants.go). overlay and reloader are
	// nil when the server applies none: authentication is off.
	overlay    *grantOverlay
	reloader   *authReloader
	granted    map[string][]kbregistry.Grant // by KB name
	rolesSeen  []string                      // auth.roles the entries were last read with
	unapplied  bool                          // the overlay is ahead of the store
	logged     []string                      // the grants in force, as logged
	grantsMoot bool

	clone func(config.KBSpec, string, *config.Config) (string, bool, []string, error)
	jobs  map[string]*registryJob // the clones in flight, by name
	slots chan struct{}
	wg    sync.WaitGroup

	// What kb_status reads, beside the passes (registryview.go).
	view     atomic.Pointer[registryView]
	lastPass atomic.Pointer[time.Time]
}

// newRegistryFollower returns the follower of cfg.Registry.KB once the KBs of
// the start are mounted. It returns nil with no error when the registry KB is a
// clone still being retried: the restart that mounts it starts the follower.
func newRegistryFollower(ctx context.Context, cfg *config.Config, lm *liveMounter, skipped *mcpserver.SkippedKBs) (*registryFollower, error) {
	name := cfg.Registry.KB
	source, ok := lm.kbByName(name)
	if !ok {
		if row, found := skipped.Lookup(name); found && row.Retrying {
			log.Printf("warning: registry: KB %q is not mounted yet; the registry starts when it is", name)
			return nil, nil
		}
		return nil, fmt.Errorf("registry: KB %q is not one of the KBs this server serves", name)
	}
	remotes, err := kbregistry.ParseRemotes(cfg.Registry.Remotes)
	if err != nil {
		return nil, err
	}
	configured := map[string]bool{}
	for _, spec := range cfg.KBs {
		configured[resolveKBName(spec, spec.Path)] = true
	}
	aliases, err := cfg.KBAliases()
	if err != nil {
		log.Printf("warning: registry: kb_aliases are not read: %v", err)
	}
	for _, a := range aliases {
		configured[a.From] = true
	}
	f := &registryFollower{
		ctx: ctx, cfg: cfg, lm: lm, skipped: skipped, source: source, remotes: remotes, now: time.Now,
		configured: configured, retries: map[string]registryRetry{}, findings: map[string][]kbregistry.Finding{}, granted: map[string][]kbregistry.Grant{},
		clone: cloneRegistryKB, jobs: map[string]*registryJob{}, slots: make(chan struct{}, maxRegistryClones),
	}
	lm.registry.Store(f)
	return f, nil
}

// run passes every registry.interval until the server shuts down.
func (f *registryFollower) run() {
	tick := time.NewTicker(f.cfg.Registry.Interval)
	defer tick.Stop()
	for {
		select {
		case <-f.ctx.Done():
			return
		case <-tick.C:
			f.pass()
		}
	}
}

// wait returns once no clone is running; the shutdown cancels their git.
func (f *registryFollower) wait() { f.wg.Wait() }

// harvest takes up the clones that outlived their pass: the entries are then
// read again, and the next job finds the folder ready.
func (f *registryFollower) harvest() {
	for name, j := range f.jobs {
		select {
		case <-j.done:
		default:
			continue
		}
		delete(f.jobs, name)
		f.head = ""
		if j.err != nil {
			f.fail(j.entry, j.key, j.reason, j.err)
		}
	}
}

// pass brings the mounted set and the grants in line with the registry.
func (f *registryFollower) pass() {
	// A role added or removed by a reload changes what the entries grant.
	if f.overlay != nil {
		if roles := f.overlay.roleSet(); !slices.Equal(roles, f.rolesSeen) {
			f.rolesSeen, f.head = roles, ""
		}
	}
	f.reconcile()
	if f.ctx.Err() == nil {
		f.applyGrants()
	}
}

// reconcile syncs the registry KB and, when its HEAD moved or a retry is due,
// reconciles the mounted set with its entries.
func (f *registryFollower) reconcile() {
	var head string
	var entries []kbregistry.Entry
	var findings []kbregistry.Finding
	reconcile := false
	f.harvest()
	// One lock for the three: a write of the server is read whole or not at all.
	err := f.source.WithGitLockContext(f.ctx, func() error {
		// SyncInNow: SyncIn would skip an interval shorter than SyncInWindow.
		syncErr := ""
		defer f.source.CancelNetworkBy(f.ctx)()
		if _, err := f.source.SyncInNow(); err != nil {
			syncErr = err.Error()
		}
		if syncErr != "" && syncErr != f.syncErr {
			log.Printf("warning: registry: sync failed, reading what is checked out: %s", syncErr)
		}
		f.syncErr = syncErr
		// Without git there is no HEAD to compare: every pass reconciles.
		head, _ = gitx.HeadSHA(f.source.Root)
		if head != "" && head == f.head && !f.retryDue() {
			return nil
		}
		reconcile = true
		var err error
		entries, findings, err = kbregistry.Read(f.source, f.cfg.Registry.KB, f.remotes, f.roleExists)
		return err
	})
	if err != nil {
		if f.ctx.Err() == nil {
			log.Printf("warning: registry: cannot read the entries: %v", err)
		}
		return
	}
	if !reconcile {
		f.passed()
		return
	}
	plan := planRegistry(f.state(entries, findings))
	f.report(plan.Findings)
	for _, name := range plan.Removed {
		log.Printf("registry: entry %q: entry_removed", name)
		f.forget(name)
	}
	f.names = plan.Names
	// An entry with no action any more has nothing to retry: an invalid one
	// keeps its state until it is fixed (fail static).
	for name, r := range f.retries {
		switch {
		case slices.ContainsFunc(plan.Actions, func(a registryAction) bool { return a.Entry.Name == name }):
		case slices.ContainsFunc(findings, func(fd kbregistry.Finding) bool {
			return fd.Entry == name && fd.Severity == kbregistry.SeverityError
		}):
			r.stalled = true
			f.retries[name] = r
		default:
			f.forget(name)
		}
	}
	// Nothing here waits for a remote: an unmount is not held by a clone.
	var started []*registryJob
	for _, a := range plan.Actions {
		if f.ctx.Err() != nil {
			return
		}
		if j := f.apply(a); j != nil {
			started = append(started, j)
		}
	}
	f.head = head
	f.publishView(head, entries, plan)
	f.passed()
	// Deferred: what a KB is granted depends on whether it got mounted.
	defer f.setGrants(plan)
	deadline := time.NewTimer(registryPassWait)
	defer deadline.Stop()
	expired := false
	for _, j := range started {
		if !expired {
			select {
			case <-j.done:
			case <-f.ctx.Done():
				return
			case <-deadline.C:
				expired = true
			}
		}
		// Past the bound, those that ended are still taken up: one slow clone
		// listed first must not hold the others until the next pass.
		select {
		case <-j.done:
			f.finish(j)
		default:
		}
	}
}

func (f *registryFollower) roleExists(role string) bool {
	if f.overlay != nil {
		return slices.Contains(f.overlay.roleSet(), role)
	}
	return slices.ContainsFunc(f.cfg.Auth.Roles, func(r config.RoleSpec) bool { return r.Name == role })
}

func (f *registryFollower) retryDue() bool {
	now := f.now()
	for _, r := range f.retries {
		if !r.stalled && !now.Before(r.due) {
			return true
		}
	}
	return false
}

// forget drops the back-off of an entry, and the row that announced a retry.
func (f *registryFollower) forget(name string) {
	if _, ok := f.retries[name]; !ok {
		return
	}
	delete(f.retries, name)
	f.skipped.Clear(name)
}

// state reads from disk what the plan is decided on, for the entries' names.
func (f *registryFollower) state(entries []kbregistry.Entry, findings []kbregistry.Finding) registryState {
	in := registryState{
		Entries: entries, Findings: findings, Remotes: f.remotes, Registry: f.cfg.Registry.KB,
		Configured: f.configured, Previous: f.names,
		Mounted: map[string]registryFolder{}, Folders: map[string]registryFolder{},
	}
	dirs, err := os.ReadDir(f.cfg.Data)
	if err != nil && !os.IsNotExist(err) {
		log.Print("warning: registry: cannot list the folders under data")
	}
	for _, d := range dirs {
		in.Existing = append(in.Existing, d.Name())
	}
	for _, e := range entries {
		if k, ok := f.lm.kbByName(e.Name); ok {
			origin, _ := k.RemoteInfo()
			in.Mounted[e.Name] = registryFolder{Origin: origin, Mark: registryMark(k.Root)}
			continue
		}
		dir := filepath.Join(f.cfg.Data, e.Name)
		if checkRegistryVacant(dir) == nil {
			continue
		}
		folder := registryFolder{}
		// Without .git, git would answer for a repository around data.
		if isGitRepoDir(dir) {
			folder.Origin, _, _ = gitx.RemoteURLIfConfigured(dir, "origin")
			folder.Origin = strings.TrimSpace(folder.Origin)
			folder.Mark = registryMark(dir)
		}
		in.Folders[e.Name] = folder
	}
	return in
}

func registryMark(dir string) string {
	if !isGitRepoDir(dir) {
		return ""
	}
	mark, err := gitx.LocalConfig(dir, registryMarkKey)
	if err != nil {
		log.Printf("warning: registry: cannot read the mark of a folder: %v", err)
	}
	return mark
}

// report keeps the findings of the pass and logs those of an entry whose
// findings changed.
func (f *registryFollower) report(findings []kbregistry.Finding) {
	next := map[string][]kbregistry.Finding{}
	for _, fd := range findings {
		next[fd.Entry] = append(next[fd.Entry], fd)
	}
	for name, list := range next {
		if slices.Equal(list, f.findings[name]) {
			continue
		}
		for _, fd := range list {
			verdict := ""
			if fd.Severity == kbregistry.SeverityError {
				verdict = " ignored"
			}
			log.Printf("registry: entry %q%s: %s: %s", name, verdict, fd.Code, fd.Detail)
		}
	}
	f.findings = next
}

// apply runs one action and returns the clone it started, if the action is a
// mount. A failure never stops the other entries.
func (f *registryFollower) apply(a registryAction) *registryJob {
	name := a.Entry.Name
	key := a.Entry.Remote + "\x00" + a.Entry.Branch
	// An entry that is not active any more asks for no clone: the back-off of
	// an earlier one must neither hold the unmount nor announce a retry.
	if a.Entry.Lifecycle != "active" {
		f.forget(name)
	}
	if r, ok := f.retries[name]; ok {
		r.stalled = false
		f.retries[name] = r
	}
	if r, ok := f.retries[name]; ok && r.entry == key && f.now().Before(r.due) {
		return nil
	}
	if a.Adopt {
		dir := filepath.Join(f.cfg.Data, name)
		if k, ok := f.lm.kbByName(name); ok {
			dir = k.Root
		}
		if err := markRegistryKB(dir, f.cfg); err != nil {
			f.fail(a.Entry, key, "the folder under data could not be adopted (the server log has the cause)", err)
			return nil
		}
		log.Printf("registry: adopted KB %q", name)
	}
	// Before the unmount: a server stopped in between must not serve it again.
	f.remember(a.Entry)
	if a.Verb != registryMount && a.Verb != registryUnmount && a.Entry.Lifecycle == "active" {
		if k, ok := f.lm.kbByName(name); ok && k.BranchOverride() != a.Entry.Branch {
			return f.startSwitch(a.Entry, key, k)
		}
	}
	switch a.Verb {
	case registryMount:
		return f.startClone(a.Entry, key)
	case registryUnmount:
		f.lm.Unmount(name)
		f.skipped.Set(mcpserver.SkippedKB{Name: name, Reason: a.Reason})
		log.Printf("registry: unmounted KB %q (%s)", name, a.Entry.Lifecycle)
	default:
		// Withdrawn and not mounted: a clone on disk is still listed, with
		// the entry's reason.
		if a.Entry.Lifecycle != "active" && registryMark(filepath.Join(f.cfg.Data, name)) == f.cfg.Registry.KB {
			f.skipped.Set(mcpserver.SkippedKB{Name: name, Reason: registryReason(a.Entry.Lifecycle)})
		}
	}
	delete(f.retries, name)
	return nil
}

// startClone clones (or scaffolds) the entry's KB, one job for a name at a time.
func (f *registryFollower) startClone(e kbregistry.Entry, key string) *registryJob {
	if _, running := f.jobs[e.Name]; running {
		return nil
	}
	j := &registryJob{entry: e, key: key, done: make(chan struct{})}
	f.jobs[e.Name] = j
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		defer close(j.done)
		f.slots <- struct{}{}
		defer func() { <-f.slots }()
		j.dest, j.reason, j.err = f.cloneEntry(j.entry)
	}()
	return j
}

// startSwitch moves a mounted KB to its entry's branch beside the follower: the
// remote of one KB must hold up no other.
func (f *registryFollower) startSwitch(e kbregistry.Entry, key string, k *kb.KB) *registryJob {
	if _, running := f.jobs[e.Name]; running {
		return nil
	}
	j := &registryJob{entry: e, key: key, moving: k, done: make(chan struct{})}
	f.jobs[e.Name] = j
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		defer close(j.done)
		j.err = k.WithGitLockContext(f.ctx, func() error {
			defer k.CancelNetworkBy(f.ctx)()
			return k.ChangeBranchOverride(e.Branch)
		})
	}()
	return j
}

// cloneEntry runs beside the follower: it reads only what never changes. reason
// is what a client is told of a failure.
func (f *registryFollower) cloneEntry(e kbregistry.Entry) (dest, reason string, err error) {
	// The remote is content of the registry: asked before git sees it.
	const refused = "the entry's remote is refused (the server log has the cause)"
	if err := f.ctx.Err(); err != nil {
		return "", refused, err
	}
	if err := gitx.ValidateRemote(e.Remote); err != nil {
		return "", refused, err
	}
	if why := remoteCredentialRefusal(e.Remote); why != "" {
		return "", refused, errors.New(why)
	}
	spec := config.KBSpec{Name: e.Name, Remote: e.Remote, BranchOverride: e.Branch}
	dest, _, _, err = f.clone(spec, e.Name, f.cfg)
	if err != nil {
		if hint := loginHint(err, e.Remote, e.Name, f.cfg.CredentialsPath()); hint != "" {
			err = hintedCloneError{err, hint}
		}
		return "", skipReason(err, e.Remote, e.Name, f.cfg.CredentialsPath()), err
	}
	return dest, "", nil
}

// finish takes up a job that ended within its pass: a clone is mounted.
func (f *registryFollower) finish(j *registryJob) {
	name := j.entry.Name
	delete(f.jobs, name)
	if j.err != nil {
		f.fail(j.entry, j.key, j.reason, j.err)
		return
	}
	// A new clone has nothing remembered yet, a moved one its old branch.
	f.remember(j.entry)
	if j.moving != nil {
		delete(f.retries, name)
		return
	}
	spec := config.KBSpec{Name: name, Remote: j.entry.Remote, BranchOverride: j.entry.Branch}
	if err := f.lm.Mount(kbMount{Path: j.dest, Name: name, Spec: spec, Judged: true}); err != nil {
		f.fail(j.entry, j.key, "the mount failed (the server log has the cause)", err)
		return
	}
	delete(f.retries, name)
	f.skipped.Clear(name)
	log.Printf("registry: mounted KB %q", name)
}

// fail lists the KB as skipped and schedules the next attempt.
func (f *registryFollower) fail(e kbregistry.Entry, key, reason string, err error) {
	if f.ctx.Err() != nil {
		return // the shutdown cancelled it
	}
	delay := cloneRetryFirst
	if r, ok := f.retries[e.Name]; ok && r.entry == key {
		delay = min(r.delay*2, cloneRetryMax)
	}
	f.retries[e.Name] = registryRetry{entry: key, delay: delay, due: f.now().Add(delay)}
	if _, mounted := f.lm.kbByName(e.Name); !mounted {
		f.skipped.Set(mcpserver.SkippedKB{Name: e.Name, Reason: reason, Retrying: true, LiveRetry: true})
	}
	// Neither a credential of the remote nor the data directory is logged.
	text := gitx.RedactRemoteText(err.Error(), e.Remote)
	if f.cfg.Data != "" {
		text = strings.ReplaceAll(text, f.cfg.Data+string(os.PathSeparator), "")
	}
	var hinted hintedCloneError
	errors.As(err, &hinted)
	text = cloneFailureLine(text, hinted.hint)
	state := "is not mounted"
	if _, mounted := f.lm.kbByName(e.Name); mounted {
		state = "stays as it was"
	}
	log.Printf("ERROR: registry: KB %q %s (next try in %s): %s", e.Name, state, delay, text)
}

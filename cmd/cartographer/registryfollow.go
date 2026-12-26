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
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// The follower runs the plan of planRegistry against the live mount: the
// registry KB drives the mounted set. It decides nothing about an entry itself.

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
	return &registryFollower{
		ctx: ctx, cfg: cfg, lm: lm, skipped: skipped, source: source, remotes: remotes, now: time.Now,
		configured: configured, retries: map[string]registryRetry{}, findings: map[string][]kbregistry.Finding{},
	}, nil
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

// pass syncs the registry KB and, when its HEAD moved or a retry is due,
// reconciles the mounted set with its entries.
func (f *registryFollower) pass() {
	var head string
	var entries []kbregistry.Entry
	var findings []kbregistry.Finding
	reconcile := false
	// One lock for the three: a write of the server is read whole or not at all.
	err := f.source.WithGitLockContext(f.ctx, func() error {
		// SyncInNow: SyncIn would skip an interval shorter than SyncInWindow.
		syncErr := ""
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
	for _, a := range plan.Actions {
		if f.ctx.Err() != nil {
			return
		}
		f.apply(a)
	}
	f.head = head
}

func (f *registryFollower) roleExists(role string) bool {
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

// apply runs one action. A failure never stops the other entries.
func (f *registryFollower) apply(a registryAction) {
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
		return
	}
	if a.Adopt {
		dir := filepath.Join(f.cfg.Data, name)
		if k, ok := f.lm.kbByName(name); ok {
			dir = k.Root
		}
		if err := markRegistryKB(dir, f.cfg); err != nil {
			f.fail(a.Entry, key, "the folder under data could not be adopted (the server log has the cause)", err)
			return
		}
		log.Printf("registry: adopted KB %q", name)
	}
	switch a.Verb {
	case registryMount:
		if reason, err := f.mount(a.Entry); err != nil {
			f.fail(a.Entry, key, reason, err)
			return
		}
		f.skipped.Clear(name)
		log.Printf("registry: mounted KB %q", name)
	case registryUnmount:
		f.lm.Unmount(name)
		f.skipped.Set(mcpserver.SkippedKB{Name: name, Reason: a.Reason})
		log.Printf("registry: unmounted KB %q (%s)", name, a.Entry.Lifecycle)
	default:
		// From archived to revoked, or back, nothing is mounted: only the
		// reason changes.
		row, ok := f.skipped.Lookup(name)
		if ok && a.Entry.Lifecycle != "active" && (row.Reason == registryArchivedReason || row.Reason == registryRevokedReason) {
			row.Reason = registryArchivedReason
			if a.Entry.Lifecycle == "revoked" {
				row.Reason = registryRevokedReason
			}
			f.skipped.Set(row)
		}
	}
	delete(f.retries, name)
}

// mount clones (or scaffolds) the entry's KB and mounts it. reason is what a
// client is told of a failure.
func (f *registryFollower) mount(e kbregistry.Entry) (reason string, err error) {
	// The remote is content of the registry: asked before git sees it.
	const refused = "the entry's remote is refused (the server log has the cause)"
	if err := gitx.ValidateRemote(e.Remote); err != nil {
		return refused, err
	}
	if why := remoteCredentialRefusal(e.Remote); why != "" {
		return refused, errors.New(why)
	}
	spec := config.KBSpec{Name: e.Name, Remote: e.Remote, BranchOverride: e.Branch}
	dest, _, _, err := cloneRegistryKB(spec, e.Name, f.cfg)
	if err != nil {
		if hint := credentialHint(e.Remote, e.Name, f.cfg.CredentialsPath()); hint != "" {
			err = fmt.Errorf("%w\n%s", err, hint)
		}
		return skipReason(err), err
	}
	if err := f.lm.Mount(kbMount{Path: dest, Name: e.Name, Spec: spec, Judged: true}); err != nil {
		return "the mount failed (the server log has the cause)", err
	}
	return "", nil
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
	log.Printf("ERROR: registry: KB %q is not mounted (next try in %s): %s", e.Name, delay, text)
}

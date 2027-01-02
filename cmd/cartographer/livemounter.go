package main

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// unmountCallTimeout bounds how long Unmount waits for the KB's calls in flight
// before it closes the SQL index anyway.
var unmountCallTimeout = 10 * time.Second // a var for the tests

// liveDeps is what every mounted KB is wired to, whenever it is mounted.
type liveDeps struct {
	cfg           *config.Config // may be nil for start; Mount needs it
	multi         *mcpserver.MultiKBServer
	store         *auth.TokenStore
	auditLog      *audit.Log
	latestVersion func() string
	autoRepair    bool
}

// liveKB is one mounted KB and what was opened for it.
type liveKB struct {
	kb     *kb.KB
	signer ed25519.PrivateKey
	index  *sqlindex.Index
	server *mcpserver.Server
	stop   context.CancelFunc // ends the KB's repair context
}

// liveMounter mounts KBs into, and unmounts them from, the running server.
type liveMounter struct {
	liveDeps
	repairCtx context.Context
	published *atomic.Pointer[[]*kb.KB] // read by the shutdown flush

	// op serializes start, Mount and Unmount. mu only guards order and byName,
	// which requests read: it is never held across a call out.
	op     sync.Mutex
	mu     sync.RWMutex
	order  []string
	byName map[string]*liveKB
	// leaving is the KB being unmounted until the others are rewired: their
	// Mounts still resolve it, so signerFor answers for it. Guarded by mu.
	leavingName   string
	leavingSigner ed25519.PrivateKey
	// retired are the KBs unmounted and not mounted again; guarded by op.
	retired map[string]*kb.KB
	// registry is set once a registry follower exists (registryview.go).
	registry atomic.Pointer[registryFollower]
}

func newLiveMounter(repairCtx context.Context, published *atomic.Pointer[[]*kb.KB], deps liveDeps) *liveMounter {
	return &liveMounter{liveDeps: deps, repairCtx: repairCtx, published: published, byName: map[string]*liveKB{}, retired: map[string]*kb.KB{}}
}

// start mounts the KBs of the start (index-aligned slices; indexes is keyed by
// cleaned root). named says whether they report cartographer:<name> (D102).
// It does not publish: serveHTTP does, once its handler is complete.
func (lm *liveMounter) start(kbs []*kb.KB, names []string, signers []ed25519.PrivateKey, indexes map[string]*sqlindex.Index, named bool) {
	lm.op.Lock()
	defer lm.op.Unlock()
	for i, k := range kbs {
		lm.add(names[i], &liveKB{kb: k, signer: signers[i], index: indexes[filepath.Clean(k.Root)]})
	}
	lm.wire() // cross-KB lookups (D772 aliases), before any KB serves
	for _, name := range names {
		e := lm.byName[name]
		lm.multi.MountKB(name, lm.setup(name, e, named, nil))
		log.Printf("mounted KB %q at %s", name, e.kb.Root)
	}
}

// Mount opens m as the start does and serves it at once. The other KBs see it
// in their Mounts; their SiblingRoots (D316) learn it at the next restart,
// since that plain map is read by lint and cannot be changed under it.
func (lm *liveMounter) Mount(m kbMount) error {
	lm.op.Lock()
	defer lm.op.Unlock()
	if err := lm.repairCtx.Err(); err != nil {
		return fmt.Errorf("KB %q is not mounted, the server is shutting down: %w", m.Name, err)
	}
	// Both checks come before mountOne, which writes to the KB it opens.
	if m.Name == strings.TrimPrefix(mcpserver.RoutedMountPath, "/mcp/") {
		return fmt.Errorf("KB %q is not mounted: %s", m.Name, reservedNameReason)
	}
	root := mountRootKey(m.Path)
	for _, name := range lm.order {
		if name == m.Name {
			return fmt.Errorf("KB %q is already mounted", m.Name)
		}
		if mountRootKey(lm.byName[name].kb.Root) == root {
			return fmt.Errorf("KB %q is the same directory as KB %q", m.Name, name)
		}
	}
	got, skip, fatal := mountOne(lm.cfg, m, lm.cfg.CredentialsPath(), localServer(lm.cfg), mountOptions{})
	switch {
	case fatal != nil:
		return fatal
	case skip != nil && skip.openErr != nil:
		return fmt.Errorf("KB %q is not mounted: %s: %w", m.Name, skip.reason, skip.openErr)
	case skip != nil:
		return fmt.Errorf("KB %q is not mounted: %s", m.Name, skip.reason)
	}
	// Before the KB serves: nothing reads the map yet.
	if len(lm.order) > 0 {
		siblings := make(map[string]string, len(lm.order))
		for _, name := range lm.order {
			siblings[name] = lm.byName[name].kb.Root
		}
		got.kb.SiblingRoots = siblings
	}
	e := &liveKB{kb: got.kb, signer: got.signer, index: got.index}
	// The other KBs learn it only once it is set up: its authorization name
	// and the plain fields their calls read are written by then.
	publish := func() {
		lm.add(m.Name, e)
		delete(lm.retired, m.Name)
		lm.wire()
	}
	if err := lm.multi.MountKBLive(m.Name, lm.setup(m.Name, e, true, publish)); err != nil {
		e.stop()
		closeIndex(m.Name, e.index)
		return err
	}
	lm.publish()
	log.Printf("mounted KB %q at %s", m.Name, e.kb.Root)
	return nil
}

// Unmount stops serving name, waits for its calls in flight, flushes its
// pending push and closes its index. A name that is not mounted does nothing.
func (lm *liveMounter) Unmount(name string) {
	lm.op.Lock()
	defer lm.op.Unlock()
	e, ok := lm.byName[name]
	if !ok {
		return
	}
	// Before returning: another clone may be put on this path.
	defer gitx.Forget(e.kb.Root)
	e.stop()
	lm.multi.UnmountKB(name)
	lm.remove(name)
	// A request past dispatch finishes on the Server it resolved: it may still
	// read the index, and commit what the flush must push.
	drained := e.server.WaitCalls(unmountCallTimeout)
	if !drained {
		log.Printf("warning: KB %q: calls or a background sync are still running after %s, unmounting anyway", name, unmountCallTimeout)
	}
	flushPushes([]namedFlusher{{name: e.kb.Root, f: e.kb}}, shutdownPushFlushTimeout)
	// A push that failed released its waiter too: say what stays behind.
	if n := e.kb.LocalOnlyCommits(); n > 0 {
		log.Printf("warning: KB %q: unmounted with %d commits not on its remote: they stay in %s, and go out when it is mounted again", name, n, e.kb.Root)
	}
	closeIndex(name, e.index)
	// Rewired only now: a call in flight reads Mounts late, and a transfer that
	// no longer finds its target unlinks the source instead of retargeting it.
	// New requests already leave the KB out (mcpserver.mountsSeenBy).
	lm.retired[name] = e.kb // calls still running filter by its rights
	if drained {
		e.kb.StopPushWorker()
		lm.release(name, e)
	} else {
		go func() {
			e.server.WaitIdle()
			e.kb.StopPushWorker() // mounted again or not: the old KB is done
			lm.op.Lock()
			defer lm.op.Unlock()
			if lm.retired[name] == e.kb { // not mounted again meanwhile
				lm.release(name, e)
				lm.wire()
			}
		}()
	}
	lm.wire()
	lm.mu.Lock()
	lm.leavingName, lm.leavingSigner = "", nil
	lm.mu.Unlock()
	// Last: until the flush is done, the shutdown flush still covers the KB.
	lm.publish()
	log.Printf("unmounted KB %q", name)
}

// release drops the unmounted KB for its stand-in: later requests only need to
// know the name is gone, so the KB and what it holds in memory can be
// collected. The caller holds op and rewires.
func (lm *liveMounter) release(name string, e *liveKB) {
	lm.retired[name] = mcpserver.RetiredStandIn(e.kb)
}

// setup wires the dedicated server of one KB: the start and Mount share it.
// ready, when set, runs once the KB is set up and before its auto-repair.
func (lm *liveMounter) setup(name string, e *liveKB, named bool, ready func()) func(*mcpserver.Server) {
	ctx, cancel := context.WithCancel(lm.repairCtx)
	e.stop = cancel
	// The unattended repair leaves alone a type a role rule selects by.
	e.kb.RoleTypes = func() []string { return lm.store.SelectedTypes(name) }
	return func(s *mcpserver.Server) {
		e.server = s
		if named {
			s.SetDisplayName("cartographer:" + name)
		}
		mcpserver.RegisterKBTools(s, e.kb, mcpserver.Deps{SQLIndex: e.index, BundleFS: skillbundle.FS, ArtifactSigner: e.signer, SignerFor: lm.signerFor, RoutedMount: true, KBByName: lm.kbByName, CallKB: lm.multi.CallKB, Presets: serverPresets, PluginTools: pluginToolsFor(serverPluginTools, name)})
		s.SetToolsProfile(toolsProfile)
		s.SetAuditLog(lm.auditLog)
		s.SetHooks(serverHooks)
		s.SetBlockingAuditSinks(serverBlockingSinks)
		s.SetKBName(name)
		if lm.cfg != nil && lm.cfg.Registry.KB != "" {
			s.SetRegistryInfo(lm.registryInfo)
		}
		s.SetTransport("http")
		s.SetLatestVersionSource(lm.latestVersion)
		s.SetAutoRepairEnabled(lm.autoRepair)
		if ready != nil {
			ready()
		}
		if lm.autoRepair {
			// A live Surveyor that repairs this KB owns it: the timer
			// skips its runs meanwhile (D1892).
			s.SetRepairDelegation(lm.multi.RepairDelegation(name, s))
			s.SetRepairLimiter(lm.multi.RepairLimiter())
			s.StartAutoRepair(ctx)
		}
	}
}

func (lm *liveMounter) add(name string, e *liveKB) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	lm.order = append(lm.order, name)
	lm.byName[name] = e
}

func (lm *liveMounter) remove(name string) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if e, ok := lm.byName[name]; ok {
		lm.leavingName, lm.leavingSigner = name, e.signer
	}
	lm.order = slices.DeleteFunc(lm.order, func(n string) bool { return n == name })
	delete(lm.byName, name)
}

// kbByName is concept_transfer's lookup (D760).
func (lm *liveMounter) kbByName(name string) (*kb.KB, bool) {
	lm.mu.RLock()
	defer lm.mu.RUnlock()
	if e, ok := lm.byName[name]; ok {
		return e.kb, true
	}
	return nil, false
}

func (lm *liveMounter) signerFor(name string) ed25519.PrivateKey {
	lm.mu.RLock()
	defer lm.mu.RUnlock()
	if e, ok := lm.byName[name]; ok {
		return e.signer
	}
	if name == lm.leavingName {
		return lm.leavingSigner
	}
	return nil
}

// kbs is the mounted KBs in mount order. The caller holds op.
func (lm *liveMounter) kbs() []*kb.KB {
	out := make([]*kb.KB, len(lm.order))
	for i, name := range lm.order {
		out[i] = lm.byName[name].kb
	}
	return out
}

// wire gives every KB the current set of its siblings. The caller holds op.
func (lm *liveMounter) wire() {
	byName := make(map[string]*kb.KB, len(lm.order))
	for _, name := range lm.order {
		byName[name] = lm.byName[name].kb
	}
	wireMounts(lm.kbs(), byName, lm.order, lm.cfg, lm.retired)
}

// publish hands the current set to the shutdown flush.
func (lm *liveMounter) publish() {
	kbs := lm.kbs()
	lm.published.Store(&kbs)
}

func closeIndex(name string, ix *sqlindex.Index) {
	if ix == nil {
		return
	}
	if err := ix.Close(); err != nil {
		log.Printf("warning: KB %q: close the search index: %v", name, err)
	}
}

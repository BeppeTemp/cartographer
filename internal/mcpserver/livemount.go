package mcpserver

import (
	"fmt"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// livemount.go mounts and unmounts a KB in a server that is answering requests.
// A change builds a new mountSet and swaps it (mountset.go): a request past
// dispatch finishes on the Server it resolved, the next one sees the new set.
// Plugin state (D2893) is keyed by plugin and KB name and is left alone.

// EnableLiveMounts says this server can mount a KB without a restart, so the
// answer for an unavailable KB must not promise one. Call it before serving.
func (m *MultiKBServer) EnableLiveMounts() { m.liveMounts = true }

// MountKBLive is MountKB on a serving server. It refuses a mounted name. The
// routed view exists only if EnableRoutedMount built it at start.
func (m *MultiKBServer) MountKBLive(name string, setupFn func(*Server)) error {
	m.mountMu.Lock()
	defer m.mountMu.Unlock()
	if _, ok := m.set().servers[name]; ok {
		return fmt.Errorf("KB %q is already mounted", name)
	}
	srv := m.newKBServer(name, setupFn)
	if k := srv.kbRef; k != nil {
		k.SetDetached(false)
	}
	m.swapMounted(m.set().with(name, srv))
	m.skipped.Clear(name)
	return nil
}

// UnmountKB removes the KB name and returns it, for the caller to flush its
// push and close what it opened; false when name is not mounted. It waits for
// the KB's auto-repair loop to end, never for a request: a repair run queued
// for the KB lock gives up (WithGitLockContext).
func (m *MultiKBServer) UnmountKB(name string) (*kb.KB, bool) {
	srv, ok := m.detachKB(name)
	if !ok {
		return nil, false
	}
	// Outside mountMu: a repair run in progress must not hold up other changes.
	if srv.autoRepairCancel != nil {
		srv.autoRepairCancel()
		<-srv.autoRepairDone
	}
	srv.FlushReadAccess()
	return srv.kbRef, true
}

// detachKB swaps name out of the set and drops what the process caches for it.
func (m *MultiKBServer) detachKB(name string) (*Server, bool) {
	m.mountMu.Lock()
	defer m.mountMu.Unlock()
	srv, ok := m.set().servers[name]
	if !ok {
		return nil, false
	}
	next := m.set().without(name)
	// Before the swap: no request of next may find the KB (searchStateSeenBy).
	if k := srv.kbRef; k != nil {
		if st := searchStateFor(k); st != nil {
			st.retiredAt.Store(next.gen)
		}
	}
	m.swapMounted(next)
	// After the swap: a reader that stores again from the old set is refused
	// (pushHealth) or its entry is not served for another KB (capsCache).
	m.capsCache.drop(name)
	m.pushHealth.drop(name)
	if k := srv.kbRef; k != nil {
		readRefreshes.Delete(k)
		uiBodyCaches.Delete(k)
		k.SetDetached(true)
		dropImportStore(k)
	}
	return srv, true
}

// swapMounted builds the routed view of next over its own names, when the
// routed mount is on, and publishes next. The caller holds mountMu.
func (m *MultiKBServer) swapMounted(next *mountSet) {
	if next.routed != nil {
		next.routedNames = next.mountedNames()
		next.routed = m.buildRouted(next, next.routedNames, routedNormal)
		next.views.byKey[routedViewKey(next.routedNames, routedNormal)] = next.routed
	}
	m.mounted.Store(next)
}

package mcpserver

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// kbSearchState is what the search of one KB needs: the KB, its reconciled
// indexes and the logs a search of that KB writes. RegisterKBTools fills it,
// so that the handler of another KB can run a pass over this one (searchKB)
// without a second server component; the pattern of readRefreshes
// (gitwrap.go).
type kbSearchState struct {
	k      *kb.KB
	rec    *searchReconciler
	deps   Deps
	misses *searchMissLog
	reads  *readAccessLog
	// retiredAt is the generation of the first mountSet without this KB, 0
	// while it is mounted.
	retiredAt atomic.Uint64
}

// The state is kept with its *kb.KB (kb.Attach), not in a process map: an
// unmount must leave it to the requests already past dispatch, which look the
// KB up through it, and it goes away with the KB.

func setSearchState(st *kbSearchState) { st.k.Attach(st) }

// RetiredStandIn is what kb.Mounts keeps of an unmounted KB once its calls have
// ended: its root, its authorization name and when it went, without the caches,
// indexes and server the KB itself holds.
func RetiredStandIn(k *kb.KB) *kb.KB {
	t := &kb.KB{Root: k.Root, AuthName: k.AuthName}
	t.SetDetached(true)
	t.Seal(true)
	if st := searchStateFor(k); st != nil {
		gone := &kbSearchState{k: t}
		gone.retiredAt.Store(st.retiredAt.Load())
		setSearchState(gone)
	}
	return t
}

// searchStateFor returns the search state of k, nil for a KB the server did
// not register: a KB with no state is never searched by another.
func searchStateFor(k *kb.KB) *kbSearchState {
	st, _ := k.Attached().(*kbSearchState)
	return st
}

// searchStateSeenBy is searchStateFor for the request of ctx looking up another
// KB: nil too when that KB was unmounted before the request's snapshot.
func searchStateSeenBy(ctx context.Context, k *kb.KB) *kbSearchState {
	if unmountedSeenBy(ctx, k) {
		return nil
	}
	return searchStateFor(k)
}

// unmountedSeenBy says k was unmounted before the snapshot of the request of
// ctx. TRAP: the other KBs' kb.Mounts and Deps.KBByName are built once at start
// and still resolve k: a cross-KB lookup of a request goes through
// mountsSeenBy, and one through KBByName asks this.
func unmountedSeenBy(ctx context.Context, k *kb.KB) bool {
	st := searchStateFor(k)
	if st == nil {
		return false
	}
	at := st.retiredAt.Load()
	if at == 0 {
		return false
	}
	s, ok := ctx.Value(mountSetKey{}).(*mountSet)
	return !ok || s.gen >= at
}

// mountsSeenBy is k.Mounts() for the request of ctx: a KB unmounted before it is
// not in the set. nil when k has no mounts.
func mountsSeenBy(ctx context.Context, k *kb.KB) kb.Mounts {
	m := k.Mounts()
	if m == nil {
		return nil
	}
	return seenMounts{Mounts: m, ctx: ctx}
}

type seenMounts struct {
	kb.Mounts
	ctx context.Context
}

func (m seenMounts) Lookup(name string) (*kb.KB, bool) {
	t, ok := m.Mounts.Lookup(name)
	if !ok || unmountedSeenBy(m.ctx, t) {
		return nil, false
	}
	return t, true
}

func (m seenMounts) Names() []string {
	return slices.DeleteFunc(m.Mounts.Names(), func(n string) bool {
		_, ok := m.Lookup(n)
		return !ok
	})
}

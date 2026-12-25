package mcpserver

import (
	"context"
	"maps"
	"slices"
	"sync"
)

// mountSet is one snapshot of the mounted KBs. TRAP: once stored it is never
// changed (only the view cache grows, under its own lock), so a reader takes
// it once and reads only that value (with a request's context: setFor); a
// change of the set stores a new one. A routed view belongs to the snapshot that built it:
// its closures keep reading that one, and a swap drops the cache with it.
type mountSet struct {
	gen     uint64             // grows by one at each change of the set
	servers map[string]*Server // one MCP server per KB
	kbs     []KBInfo           // in mount order
	// routed is the optional single endpoint advertising the union of the
	// mounted KBs' tools once, with the KB as a tool argument (D187). Nil —
	// the default — means only the per-KB endpoints are served. See
	// routedmount.go.
	routed *Server
	// routedNames are the KB names the routed mount serves, in deterministic
	// order, used to decide whether `kb` may be omitted and to name them in
	// the error when it may not.
	routedNames []string
	views       *routedViewCache
}

// routedViewCache holds one routed server per distinct KB set and mode (D288),
// keyed by routedViewKey.
type routedViewCache struct {
	mu    sync.Mutex
	byKey map[string]*Server
}

// set returns the current snapshot.
func (m *MultiKBServer) set() *mountSet {
	if s := m.mounted.Load(); s != nil {
		return s
	}
	return &mountSet{}
}

// mountSetKey carries the snapshot of one HTTP request (Handler).
type mountSetKey struct{}

// setFor returns the snapshot pinned on the request of ctx, or the current one.
// A reader that has the request's context uses it, so the request sees one set.
func (m *MultiKBServer) setFor(ctx context.Context) *mountSet {
	if s, ok := ctx.Value(mountSetKey{}).(*mountSet); ok {
		return s
	}
	return m.set()
}

// with returns a copy of s that also mounts srv as name, with no cached view.
// s is not touched. routed is still the view of s: the caller builds it again.
func (s *mountSet) with(name string, srv *Server) *mountSet {
	next := &mountSet{
		gen:         s.gen + 1,
		servers:     maps.Clone(s.servers),
		kbs:         append(slices.Clone(s.kbs), KBInfo{Name: name, Status: "normal"}),
		routed:      s.routed,
		routedNames: s.routedNames,
		views:       &routedViewCache{byKey: map[string]*Server{}},
	}
	if next.servers == nil {
		next.servers = map[string]*Server{}
	}
	next.servers[name] = srv
	return next
}

// without returns a copy of s that no longer mounts name, with no cached view.
// Like with, it leaves s alone and the caller builds routed again.
func (s *mountSet) without(name string) *mountSet {
	next := &mountSet{
		gen:         s.gen + 1,
		servers:     maps.Clone(s.servers),
		kbs:         slices.DeleteFunc(slices.Clone(s.kbs), func(i KBInfo) bool { return i.Name == name }),
		routed:      s.routed,
		routedNames: s.routedNames,
		views:       &routedViewCache{byKey: map[string]*Server{}},
	}
	delete(next.servers, name)
	return next
}

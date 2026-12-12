package kb

import (
	"slices"
	"sort"
)

// Mode is how an ancestor reaches the caller of AncestorChain.
type Mode string

const (
	// ModeFull: the caller reads the ancestor, so it is in the caller's
	// relations.closure and arrives whole, as a KB bound by hand would.
	ModeFull Mode = "full"
	// ModeProjected: the caller does not receive the ancestor as a KB, only its
	// rules and marked skills (never a page). The ancestor consented with
	// `descent: projected`, or the caller reads it but it is reached only
	// through a projected KB: the lineage binding stops at an unreadable KB, so
	// a node above one is not bound, and what a projected KB hands down must
	// reach the caller with everything above it, or a chain would break in the
	// middle.
	ModeProjected Mode = "projected"
)

// ChainEntry is one ancestor of a KB as one caller sees it.
type ChainEntry struct {
	// Name is the current mount name.
	Name string `json:"name"`
	// Mode is how the ancestor reaches the caller.
	Mode Mode `json:"mode"`
	// Depth is the shortest chain of entries from the KB, at least 1.
	Depth int `json:"depth"`
	// Parents lists, sorted, the entries this one is a direct dependency of
	// (the KB itself is never listed); only entries are named.
	Parents []string `json:"parents"`
}

// Chain is the ancestors of a KB for one caller, nearest first: by Depth, then
// Name. A KB the caller must not know of, and does not receive by projection,
// is not in it, and nothing above it is reached through it.
type Chain struct {
	Self      string       `json:"self"`
	Ancestors []ChainEntry `json:"ancestors"`
}

// ChainEnv is what AncestorChain runs against. Mounts and Readable are those of
// RelationEnv (Readable nil: the admin eye, every KB). DescentOf says what a
// KB the caller cannot read lets its descendants' readers receive; nil reads
// KB.Descent, the settings.yaml of the default branch. A KB-kind layer may wrap
// it. An error is never read as `full`.
//
// Whole says whether the caller reads that KB whole (nil: Readable): a KB it
// reads only in part is a leaf of the walk of the full entries, its
// settings.yaml is not read, and it is never received as `projected` by being
// readable: like an unreadable one, only its descent can project it.
type ChainEnv struct {
	Mounts    Mounts
	Readable  func(name string) bool
	Whole     func(name string) bool
	DescentOf func(k *KB) (Descent, error)
}

// AncestorChain classifies the lineage of self for the caller of env. It calls
// Lineage twice: with the caller's Readable (the entries that are full) and
// with Readable nil (the candidates for projection, entered only to decide it:
// an unreadable KB is never named unless it projects). A git failure of a KB
// the caller reads is an error, never an empty chain; one of a KB the caller
// cannot read only leaves that KB out, like a KB that is not mounted: an error
// there would tell the caller, who may name any KB in a depends_on, that the KB
// is mounted and what state it is in, and one broken KB would block every
// descendant.
func AncestorChain(env ChainEnv, self *KB) (Chain, error) {
	whole := env.Whole
	if whole == nil {
		whole = env.Readable
	}
	seen, err := Lineage(RelationEnv{Mounts: env.Mounts, Readable: env.Readable, Expand: whole}, self)
	if err != nil {
		return Chain{}, err
	}
	descentOf := env.DescentOf
	if descentOf == nil {
		descentOf = func(k *KB) (Descent, error) { return k.Descent() }
	}
	consents, peeked := env.consents(whole, descentOf)
	cenv := RelationEnv{Mounts: env.Mounts, Readable: env.candidate(whole), Expand: env.expand(whole, consents)}
	if peeked != nil {
		// A KB the caller does not read whole is walked from the memory the
		// decision was taken on, never from a git read.
		cenv.Relations = func(k *KB) ([]Relation, error) {
			if p, ok := peeked(k.MountName()); ok {
				return p.Relations, nil
			}
			return k.Relations()
		}
		cenv.Origin = func(k *KB) (string, bool, error) {
			if p, ok := peeked(k.MountName()); ok {
				return p.Origin, p.OriginOK, nil
			}
			return k.NormalizedOriginErr()
		}
	}
	all, err := Lineage(cenv, self)
	if err != nil {
		return Chain{}, err
	}
	full := make(map[string]bool, len(seen))
	for _, a := range seen {
		// A KB read only in part is in the walk as a leaf but is not full: like
		// an unreadable one, only its own descent projects it.
		if whole == nil || whole(a.Name) {
			full[a.Name] = true
		}
	}
	byName := make(map[string]Ancestor, len(all))
	for _, a := range all {
		byName[a.Name] = a
	}
	mode := map[string]Mode{}
	rejected := map[string]bool{} // candidates whose descent says not to project
	// A node is in when it is full, or is reached through an entry and is
	// projected; a pass adds the nodes whose way in opened in the last one.
	for changed := true; changed; {
		changed = false
		for _, a := range all {
			if _, in := mode[a.Name]; in || rejected[a.Name] {
				continue
			}
			if !full[a.Name] && !reachable(a, mode) {
				continue
			}
			switch {
			case full[a.Name]:
				mode[a.Name] = ModeFull
			case whole != nil && whole(a.Name):
				mode[a.Name] = ModeProjected
			default:
				// This KB is not readable (a readable one never gets here):
				// its failure is left out, not told.
				if !consents(a.Name) {
					rejected[a.Name] = true
					continue
				}
				mode[a.Name] = ModeProjected
			}
			changed = true
		}
	}
	entries := make([]ChainEntry, 0, len(mode))
	for _, a := range all {
		m, in := mode[a.Name]
		if !in {
			continue
		}
		var parents []string
		for _, p := range a.Parents {
			if _, ok := mode[p]; ok {
				parents = append(parents, p)
			}
		}
		if parents == nil {
			parents = []string{}
		}
		entries = append(entries, ChainEntry{Name: a.Name, Mode: m, Parents: parents})
	}
	// Depth over the entries alone: a KB left out must not shorten a way.
	for i := range entries {
		entries[i].Depth = len(entries) + 1
		if byName[entries[i].Name].Depth == 1 {
			entries[i].Depth = 1
		}
	}
	idx := map[string]int{}
	for i, e := range entries {
		idx[e.Name] = i
	}
	for changed := true; changed; {
		changed = false
		for i, e := range entries {
			for _, p := range e.Parents {
				if d := entries[idx[p]].Depth + 1; d < entries[i].Depth {
					entries[i].Depth, changed = d, true
				}
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Depth != entries[j].Depth {
			return entries[i].Depth < entries[j].Depth
		}
		return entries[i].Name < entries[j].Name
	})
	return Chain{Self: self.MountName(), Ancestors: entries}, nil
}

// candidate is the Readable of the walk that finds the candidates for
// projection. It answers from the name alone and reads nothing of any KB: a KB
// the caller cannot read costs the same whether it is mounted or not, and
// whether a mounted one is entered is decided by expand, after its descent.
func (env ChainEnv) candidate(whole func(string) bool) func(string) bool {
	if env.Readable == nil {
		return nil
	}
	return func(string) bool { return true }
}

// expand is the Expand of that walk: a KB the caller reads whole is expanded,
// any other one only when consents says so, otherwise it is a leaf of the walk
// (its relations and origin are not read).
func (env ChainEnv) expand(whole func(string) bool, consents func(string) bool) func(string) bool {
	if env.Readable == nil {
		return nil
	}
	return func(name string) bool { return whole(name) || consents(name) }
}

// consents reports whether a KB the caller does not read whole may be a
// projected entry: it is mounted and its own settings.yaml, as last read,
// says projected. On the request path it decides from memory alone
// (KB.PeekRelations): no git read, and none awaited, whether the name is
// mounted or not. A KB with no answer in memory, or one too old, does not
// consent for this request and is refreshed in the background. Any failure is
// a no, never an error: it would tell the caller, who may name any KB in a
// depends_on, that the KB is mounted and what state it is in. Memoized.
//
// With a DescentOf in env (tests, a KB-kind layer) the descent comes from it
// and the relations and origin from the KB's own reads, as for a KB read whole.
// peeked, nil in that case, returns what the decision was taken on.
func (env ChainEnv) consents(whole func(string) bool, descentOf func(*KB) (Descent, error)) (consents func(string) bool, peeked func(string) (RelationsPeek, bool)) {
	memo := map[string]bool{}
	peeks := map[string]RelationsPeek{}
	if env.DescentOf == nil {
		peeked = func(name string) (RelationsPeek, bool) {
			if whole != nil && whole(name) {
				return RelationsPeek{}, false
			}
			p, ok := peeks[name]
			return p, ok
		}
	}
	return func(name string) bool {
		if ok, done := memo[name]; done {
			return ok
		}
		ok := false
		if k, found := env.Mounts.Lookup(name); found {
			if peeked != nil {
				if p, have := k.PeekRelations(); have && p.Descent == DescentProjected {
					peeks[name], ok = p, true
				}
			} else if d, err := descentOf(k); err == nil && d == DescentProjected {
				_, relErr := k.Relations()
				_, _, originErr := k.NormalizedOriginErr()
				ok = relErr == nil && originErr == nil
			}
		}
		memo[name] = ok
		return ok
	}, peeked
}

// reachable reports whether a is a direct dependency of the KB itself or of an
// entry already in.
func reachable(a Ancestor, in map[string]Mode) bool {
	if a.Depth == 1 {
		return true
	}
	for _, p := range a.Parents {
		if _, ok := in[p]; ok {
			return true
		}
	}
	return false
}

// Visited lists the names of the entries, in chain order: what a stamp of the
// chain covers.
func (c Chain) Visited() []string {
	out := make([]string, 0, len(c.Ancestors))
	for _, e := range c.Ancestors {
		out = append(out, e.Name)
	}
	return out
}

// Entry returns the entry named name.
func (c Chain) Entry(name string) (ChainEntry, bool) {
	for _, e := range c.Ancestors {
		if e.Name == name {
			return e, true
		}
	}
	return ChainEntry{}, false
}

// Dominates reports whether x wins over y: only if y is an ancestor of x, that
// is, x depends on y through the chain (x may be the KB itself, which wins over
// every entry). Two KBs neither of which is the other's ancestor never
// dominate each other, whatever their depth: that is what keeps unrelated KBs
// colliding.
func (c Chain) Dominates(x, y string) bool {
	if x == y {
		return false
	}
	if _, ok := c.Entry(y); !ok {
		return false
	}
	if x == c.Self {
		return true
	}
	// y's Parents are the entries that depend on y: climb until x.
	seen := map[string]bool{y: true}
	stack := []string{y}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		e, _ := c.Entry(cur)
		for _, p := range e.Parents {
			if p == x {
				return true
			}
			if !seen[p] && !slices.Contains(stack, p) {
				seen[p] = true
				stack = append(stack, p)
			}
		}
	}
	return false
}

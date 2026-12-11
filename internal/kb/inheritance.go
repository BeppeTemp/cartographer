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
	all, err := Lineage(RelationEnv{Mounts: env.Mounts, Readable: env.candidate(whole)}, self)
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
	descentOf := env.DescentOf
	if descentOf == nil {
		descentOf = func(k *KB) (Descent, error) { return k.Descent() }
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
				k, ok := env.Mounts.Lookup(a.Name)
				if !ok {
					rejected[a.Name] = true
					continue
				}
				d, err := descentOf(k)
				// This KB is not readable (a readable one never gets here):
				// its failure is left out, not told.
				if err != nil || d != DescentProjected {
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
// projection: every KB the caller reads, and every other KB whose own git reads
// answer. A KB the caller cannot read and whose git does not answer is walked
// as not mounted, so its error never reaches the caller (see AncestorChain).
func (env ChainEnv) candidate(whole func(string) bool) func(string) bool {
	if env.Readable == nil {
		return nil
	}
	healthy := map[string]bool{}
	return func(name string) bool {
		if whole(name) {
			return true
		}
		if ok, done := healthy[name]; done {
			return ok
		}
		ok := false
		if k, found := env.Mounts.Lookup(name); found {
			_, relErr := k.Relations()
			_, _, originErr := k.NormalizedOriginErr()
			ok = relErr == nil && originErr == nil
		}
		healthy[name] = ok
		return ok
	}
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

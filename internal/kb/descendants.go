package kb

import "sort"

// Descendant is one KB of a subtree: a KB self groups through `contains`,
// directly or not.
type Descendant struct {
	// Name is the current mount name.
	Name string
	// Depth is the shortest chain of resolved `contains` edges from self, at
	// least 1.
	Depth int
}

// DescendantEnv is what a walk down `contains` runs against: the RelationEnv of
// the edge resolution plus the gate on reading a node's declaration.
type DescendantEnv struct {
	RelationEnv
	// Expand says whether the declaration of the KB with this current mount
	// name may be read for this caller (nil: always). A node it refuses is
	// still returned, but groups nothing.
	Expand func(name string) bool
}

// DescendantsCap is the most KBs Descendants returns (relationNodeCap): a
// caller that gets this many knows the farthest ones may be left out.
const DescendantsCap = relationNodeCap

// Descendants lists the KBs self groups, directly or not, in order of distance
// then name, at most relationNodeCap of them, for the caller env describes. The edges are exactly
// ResolveContains(env.RelationEnv, node).Resolved of each entered node, called
// once per node and never reimplemented, so an alias is followed and an
// unreadable KB is indistinguishable from an unmounted one (with
// env.Readable set it is never entered and never returned, nor its subtree
// unless a readable node reaches it). The walk is breadth-first by levels: the
// children of a level are de-duplicated (a KB sits at its first, shortest,
// level), sorted by name and appended; self and a KB already entered are never
// entered again, so a cycle or a diamond ends. The declaration of a node is
// read only if env.Expand allows it: a node the caller reads in part groups
// nothing for that caller, because the grouped names are exactly what a
// one-map reader must not learn. An error of the resolver is an error, never a
// partial list. No git read beyond what ResolveContains does (memoized within
// relationsMaxAge).
func Descendants(env DescendantEnv, self *KB) ([]Descendant, error) {
	out := []Descendant{}
	if env.Mounts == nil {
		return out, nil
	}
	selfName := self.MountName()
	visited := map[string]bool{selfName: true}
	// The same cap as the lint walk (ContainsReach): at most relationNodeCap
	// KBs are returned, the farthest left out; the lint says so (kb_contains_unresolved).
	level := []*KB{self}
	for depth := 1; len(level) > 0; depth++ {
		next := map[string]*KB{}
		for _, node := range level {
			if env.Expand != nil && !env.Expand(node.MountName()) {
				continue
			}
			view, err := ResolveContains(env.RelationEnv, node)
			if err != nil {
				return nil, err
			}
			for _, name := range view.Resolved {
				if visited[name] || next[name] != nil {
					continue
				}
				child, ok := env.Mounts.Lookup(name)
				if !ok {
					continue
				}
				next[name] = child
			}
		}
		names := make([]string, 0, len(next))
		for n := range next {
			names = append(names, n)
		}
		sort.Strings(names)
		level = level[:0:0]
		for _, n := range names {
			if len(out) >= relationNodeCap {
				return out, nil
			}
			visited[n] = true
			out = append(out, Descendant{Name: n, Depth: depth})
			level = append(level, next[n])
		}
	}
	return out, nil
}

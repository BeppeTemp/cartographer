package kb

import (
	"fmt"
	"slices"
	"sort"
)

// Ancestor is one KB of a lineage: a KB self depends on, directly or not.
type Ancestor struct {
	// Name is the current mount name.
	Name string
	// Depth is the shortest chain of resolved edges from self, at least 1.
	Depth int
	// Parents lists, sorted, the lineage entries this one is a direct
	// dependency of; self is never listed.
	Parents []string
}

// Lineage lists the ancestors of self in order of distance, then name. The
// names are exactly ResolveRelations(env, self).Closure: membership is never
// decided here, so the cycle and too_deep rules of that walk apply as they
// are. With env.Readable set an unreadable KB is never entered and never
// returned; with it nil every mounted KB is. An error of ResolveRelations or
// of the Relations() of an entered node is an error, never a partial list; so
// is a closure entry the second walk does not reach (the relations changed
// between the two reads).
// No git read beyond what ResolveRelations does: Relations() and the origin
// are memoized within relationsMaxAge.
func Lineage(env RelationEnv, self *KB) ([]Ancestor, error) {
	view, err := ResolveRelations(env, self)
	if err != nil {
		return nil, err
	}
	if len(view.Closure) == 0 {
		return []Ancestor{}, nil
	}
	inClosure := make(map[string]bool, len(view.Closure))
	for _, n := range view.Closure {
		inClosure[n] = true
	}
	// edgesOf lists the resolved targets of node that stay in the closure.
	edgesOf := func(node *KB) ([]relationEdge, error) {
		if node != self && env.Expand != nil && !env.Expand(node.MountName()) {
			return nil, nil // a leaf: its settings.yaml is not the caller's to read
		}
		rels, err := env.relationsOf(node)
		if err != nil {
			return nil, err
		}
		var out []relationEdge
		for _, r := range rels {
			e, reason, err := env.edge(node, r)
			if err != nil {
				return nil, err
			}
			if reason != "" || e.target == self || !inClosure[e.name] {
				continue
			}
			out = append(out, e)
		}
		return out, nil
	}
	depth := map[string]int{}
	nodes := map[string]*KB{}
	parents := map[string][]string{}
	var queue []string
	// self's direct edges are the resolved ones: an edge marked cycle or
	// too_deep is not followed, whatever the closure holds.
	selfEdges, err := edgesOf(self)
	if err != nil {
		return nil, err
	}
	for _, e := range selfEdges {
		if !slices.Contains(view.Resolved, e.name) || depth[e.name] != 0 {
			continue
		}
		depth[e.name] = 1
		nodes[e.name] = e.target
		queue = append(queue, e.name)
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		edges, err := edgesOf(nodes[name])
		if err != nil {
			return nil, err
		}
		for _, e := range edges {
			if !slices.Contains(parents[e.name], name) {
				parents[e.name] = append(parents[e.name], name)
			}
			if depth[e.name] == 0 {
				depth[e.name] = depth[name] + 1
				nodes[e.name] = e.target
				queue = append(queue, e.name)
			}
		}
	}
	out := make([]Ancestor, 0, len(view.Closure))
	for _, n := range view.Closure {
		d := depth[n]
		if d == 0 {
			// The relations changed between ResolveRelations and this walk: a
			// guessed distance would make "nearest wins" wrong.
			return nil, fmt.Errorf("lineage of %s: %s is in the closure but not reached by the walk; retry", self.MountName(), n)
		}
		p := append([]string{}, parents[n]...)
		sort.Strings(p)
		out = append(out, Ancestor{Name: n, Depth: d, Parents: p})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Depth != out[j].Depth {
			return out[i].Depth < out[j].Depth
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

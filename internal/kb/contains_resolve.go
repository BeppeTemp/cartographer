package kb

import "sort"

// ContainsView is what a caller learns of the KBs one KB declares in `contains`:
// the direct children only. There is no closure and no walk (a grouping binds
// nothing), so the reasons are not_mounted, remote_mismatch, no_remote, self and read_failed.
// Arrays are never nil. Resolved carries the current mount name of each target
// (an alias is followed); Declared and Unresolved carry the name as written.
type ContainsView struct {
	Declared   []Relation           `json:"declared"`
	Resolved   []string             `json:"resolved"`
	Unresolved []RelationUnresolved `json:"unresolved"`
}

// ResolveContains resolves self's declared `contains` against env, one edge at
// a time with the rules of a dependency (RelationEnv.edge): an unreadable KB
// answers exactly like an unmounted one and its own settings are never read.
// A git failure reading self's settings or a target's origin is an error and no
// view, never "contains nothing". Nothing here follows a contained KB's own
// depends_on or contains.
func ResolveContains(env RelationEnv, self *KB) (ContainsView, error) {
	v := ContainsView{Declared: []Relation{}, Resolved: []string{}, Unresolved: []RelationUnresolved{}}
	declared, err := self.Contains()
	if err != nil {
		return ContainsView{}, err
	}
	v.Declared = append(v.Declared, declared...)
	seen := map[string]bool{}
	for _, r := range declared {
		e, reason, err := env.edge(self, r)
		if isTargetReadError(err) {
			reason, err = RelationReadFailed, nil
		}
		if err != nil {
			return ContainsView{}, err
		}
		if reason != "" {
			v.Unresolved = append(v.Unresolved, RelationUnresolved{Name: r.Name, Remote: r.Remote, Reason: reason})
			continue
		}
		if !seen[e.name] { // two declared names reaching one target count once
			seen[e.name] = true
			v.Resolved = append(v.Resolved, e.name)
		}
	}
	sort.Strings(v.Resolved)
	return v, nil
}

// ContainsCycles reports the declared `contains` items of self that lead back to
// self, for the lint: a RelationSelf entry for an item naming self, a
// RelationCycle entry (Via: the path from the target, target first) for an item
// whose chain of contained KBs reaches self. It follows resolved `contains`
// edges only, depth-first, looking at no more than relationNodeCap KBs: an item
// whose walk meets the cap is reported with RelationTooDeep (Via: every KB the
// walk entered). remote_mismatch and no_remote are reported as they are, like
// a dependency; not_mounted is no finding (a parent may name KBs this server
// does not mount). A KB contained by two
// parents is no cycle.
func ContainsCycles(env RelationEnv, self *KB) ([]RelationUnresolved, error) {
	out, _, err := ContainsReach(env, self)
	return out, err
}

// ContainsReach is ContainsCycles that also returns, sorted, every current name
// the walk looked at: the KBs it entered and the target of each declared item
// (mounted or not). A cached body that carries the cycle finding depends on all
// of them, because an edit of any one's `contains` moves the finding.
func ContainsReach(env RelationEnv, self *KB) ([]RelationUnresolved, []string, error) {
	declared, err := self.Contains()
	if err != nil {
		return nil, nil, err
	}
	var out []RelationUnresolved
	entered := map[string]bool{}
	looked := map[string]bool{}
	for _, r := range declared {
		if env.Mounts != nil {
			looked[env.Mounts.Canonical(r.Name)] = true
		} else {
			looked[r.Name] = true
		}
		e, reason, err := env.edge(self, r)
		if isTargetReadError(err) {
			reason, err = RelationReadFailed, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if reason == RelationSelf {
			out = append(out, RelationUnresolved{Name: r.Name, Remote: r.Remote, Reason: RelationSelf})
			continue
		}
		if reason != "" {
			if reason != RelationNotMounted {
				out = append(out, RelationUnresolved{Name: r.Name, Remote: r.Remote, Reason: reason})
			}
			continue
		}
		path, capped, err := env.containsPathBack(self, e, entered)
		if err != nil {
			return nil, nil, err
		}
		if path != nil {
			out = append(out, RelationUnresolved{Name: r.Name, Remote: r.Remote, Reason: RelationCycle, Via: path})
		} else if capped {
			via := make([]string, 0, len(entered))
			for n := range entered {
				via = append(via, n)
			}
			sort.Strings(via)
			out = append(out, RelationUnresolved{Name: r.Name, Remote: r.Remote, Reason: RelationTooDeep, Via: via})
		}
	}
	for n := range entered {
		looked[n] = true
	}
	visited := make([]string, 0, len(looked))
	for n := range looked {
		visited = append(visited, n)
	}
	sort.Strings(visited)
	return out, visited, nil
}

// containsPathBack walks the contained KBs from start and returns the first
// path (start first) that reaches self, nil when none does, and whether the
// node cap stopped the walk from entering a KB. entered is the budget shared by
// the walks of one call.
func (env RelationEnv) containsPathBack(self *KB, start relationEdge, entered map[string]bool) ([]string, bool, error) {
	capped := false
	seen := map[string]bool{}
	var stack []string
	var found []string
	var visit func(e relationEdge) error
	visit = func(e relationEdge) error {
		if !entered[e.name] && len(entered) >= relationNodeCap {
			capped = true
			return nil
		}
		seen[e.name] = true
		entered[e.name] = true
		stack = append(stack, e.name)
		defer func() { stack = stack[:len(stack)-1] }()
		items, err := e.target.Contains()
		if err != nil && !e.target.detached.Load() {
			return err
		}
		for _, r := range items {
			next, reason, err := env.edge(e.target, r)
			if isTargetReadError(err) {
				continue // one unreadable item ends only its own branch (#2754)
			}
			if err != nil {
				return err
			}
			if reason != "" || seen[next.name] {
				continue
			}
			if next.target == self {
				found = append([]string(nil), stack...)
				return nil
			}
			if err := visit(next); err != nil || found != nil {
				return err
			}
		}
		return nil
	}
	err := visit(start)
	return found, capped, err
}

package kb

import (
	"errors"
	"slices"
	"sort"
)

// The reasons a declared relation is not resolved. The strings are stable:
// clients print them.
const (
	RelationNotMounted     = "not_mounted"
	RelationRemoteMismatch = "remote_mismatch"
	RelationNoRemote       = "no_remote"
	RelationSelf           = "self"
	RelationCycle          = "cycle"
	RelationTooDeep        = "too_deep"
	// RelationReadFailed is a contained KB whose origin could not be read (a
	// damaged clone): only `contains` says it, so one such child leaves its
	// parent and its siblings resolved (#2754).
	RelationReadFailed = "read_failed"
)

// targetReadError marks an error reading a target's origin, as opposed to the
// node's own: the `contains` resolvers isolate it per item.
type targetReadError struct{ err error }

func (e *targetReadError) Error() string { return e.err.Error() }
func (e *targetReadError) Unwrap() error { return e.err }

func isTargetReadError(err error) bool {
	var t *targetReadError
	return errors.As(err, &t)
}

// relationNodeCap bounds the KBs one resolution looks at (a defence, not a
// feature): the rest is unresolved with reason too_deep.
const relationNodeCap = 64

// RelationUnresolved is a declared relation that does not resolve, as written.
type RelationUnresolved struct {
	Name   string `json:"name"`
	Remote string `json:"remote"`
	Reason string `json:"reason"`
	// Via are the current names of the KBs a cycle or too_deep reason rests on:
	// the path from the target back to this KB (cycle), or every KB the walk
	// entered (too_deep), the target first. Never serialized: the lint uses it
	// to show the finding only to a caller who reads all of them.
	Via []string `json:"-"`
}

// RelationView is what a caller learns of one KB's dependencies. Arrays are
// never nil. Resolved and Closure carry the current mount name of each target
// (an alias is followed); Declared and Unresolved carry the name as written.
type RelationView struct {
	Declared   []Relation           `json:"declared"`
	Resolved   []string             `json:"resolved"`
	Closure    []string             `json:"closure"`
	Unresolved []RelationUnresolved `json:"unresolved"`
	visited    []string
}

// Visited lists, sorted, every current name the resolution looked at.
func (v RelationView) Visited() []string { return append([]string(nil), v.visited...) }

// RelationEnv is what a resolution runs against. Mounts is the KB's own set
// (nil: nothing is mounted); Readable takes a current mount name and says
// whether the caller may know of that KB (nil: every KB). Expand says whether
// the relations of the KB with that current mount name may be read: a KB the
// caller knows of but reads only in part is a leaf of the walk, its
// settings.yaml is never read and nothing it declares is learned (nil: every
// entered KB is expanded). The KB the resolution starts from is not asked.
type RelationEnv struct {
	Mounts   Mounts
	Readable func(name string) bool
	Expand   func(name string) bool
	// Relations and Origin replace the reads of KB.Relations and
	// KB.NormalizedOriginErr on every KB the resolution enters (nil: the KB's
	// own memoized read). AncestorChain uses them to walk a KB the caller
	// cannot read from memory alone.
	Relations func(k *KB) ([]Relation, error)
	Origin    func(k *KB) (string, bool, error)
}

func (env RelationEnv) relationsOf(k *KB) ([]Relation, error) {
	if env.Relations != nil {
		return env.Relations(k)
	}
	return k.Relations()
}

func (env RelationEnv) originOf(k *KB) (string, bool, error) {
	if env.Origin != nil {
		return env.Origin(k)
	}
	return k.NormalizedOriginErr()
}

type relationEdge struct {
	target *KB
	name   string // current mount name
}

// edge resolves one declared relation of node. reason is empty for a
// candidate. An unreadable target is indistinguishable from an unmounted one:
// no field of the result differs, and the target is not inspected. A git
// failure reading an origin is an error, never a reason.
func (env RelationEnv) edge(node *KB, rel Relation) (relationEdge, string, error) {
	selfName := node.MountName()
	if env.Mounts == nil {
		return relationEdge{}, RelationNotMounted, nil
	}
	cur := env.Mounts.Canonical(rel.Name)
	own, ownOK, err := env.originOf(node)
	if err != nil {
		return relationEdge{}, "", err
	}
	if (selfName != "" && cur == selfName) || (ownOK && own == rel.Remote) {
		return relationEdge{}, RelationSelf, nil
	}
	t, ok := env.Mounts.Lookup(rel.Name)
	if !ok || (env.Readable != nil && !env.Readable(cur)) {
		return relationEdge{}, RelationNotMounted, nil
	}
	if env.Expand != nil && !env.Expand(cur) {
		// A KB the caller reads only in part is a leaf: its origin is not
		// compared, so no remote_mismatch or no_remote says anything about it.
		return relationEdge{target: t, name: cur}, "", nil
	}
	origin, ok, err := env.originOf(t)
	if err != nil {
		if t.detached.Load() { // unmounted, its folder may be gone (SetDetached)
			return relationEdge{}, RelationNotMounted, nil
		}
		return relationEdge{}, "", &targetReadError{err}
	}
	if !ok {
		return relationEdge{}, RelationNoRemote, nil
	}
	if origin != rel.Remote {
		return relationEdge{}, RelationRemoteMismatch, nil
	}
	return relationEdge{target: t, name: cur}, "", nil
}

// walkResult is what one depth-first walk from a direct edge found.
type walkResult struct {
	order   []string // current names, discovery order, start included
	cycle   bool     // self is reachable
	path    []string // the first path found from start back to self, start first
	tooDeep bool     // relationNodeCap would be passed
}

// walk follows the candidate edges from start in depth-first discovery order.
// entered is the resolution's budget: every KB any walk entered.
func (env RelationEnv) walk(self *KB, start relationEdge, entered map[string]bool) (walkResult, error) {
	var res walkResult
	seen := map[string]bool{}
	var visit func(e relationEdge) error
	var stack []string
	visit = func(e relationEdge) error {
		if !entered[e.name] && len(entered) >= relationNodeCap {
			res.tooDeep = true
			return nil
		}
		seen[e.name] = true
		entered[e.name] = true
		res.order = append(res.order, e.name)
		stack = append(stack, e.name)
		defer func() { stack = stack[:len(stack)-1] }()
		if env.Expand != nil && !env.Expand(e.name) {
			return nil
		}
		rels, err := env.relationsOf(e.target)
		if err != nil && !e.target.detached.Load() {
			return err
		}
		for _, r := range rels {
			next, reason, err := env.edge(e.target, r)
			if err != nil {
				return err
			}
			if reason != "" || seen[next.name] {
				continue
			}
			if next.target == self {
				if !res.cycle {
					res.path = append([]string(nil), stack...)
				}
				res.cycle = true
				continue
			}
			if err := visit(next); err != nil {
				return err
			}
			if res.tooDeep {
				return nil
			}
		}
		return nil
	}
	err := visit(start)
	return res, err
}

// ResolveRelations resolves self's declared dependencies against env. The error
// is the first one of Relations() on any KB entered: the view is then not
// partial. An unreadable KB is never entered, so the closure is a subset of
// what the caller reads, and its own relations never show.
//
// A direct edge self to T is "cycle" when self is reachable from T through
// candidate edges; it is not followed. Cycles that do not pass through self
// mark no edge of self.
func ResolveRelations(env RelationEnv, self *KB) (RelationView, error) {
	v := RelationView{Declared: []Relation{}, Resolved: []string{}, Closure: []string{}, Unresolved: []RelationUnresolved{}}
	declared, err := self.Relations()
	if err != nil {
		return RelationView{}, err
	}
	v.Declared = append(v.Declared, declared...)
	entered := map[string]bool{}
	looked := map[string]bool{}
	followed := map[string]bool{}
	for _, r := range declared {
		if env.Mounts != nil {
			looked[env.Mounts.Canonical(r.Name)] = true
		} else {
			looked[r.Name] = true
		}
		e, reason, err := env.edge(self, r)
		if err != nil {
			return RelationView{}, err
		}
		if reason == "" && followed[e.name] {
			continue // two declared names reaching one target count once
		}
		var via []string
		if reason == "" {
			res, werr := env.walk(self, e, entered)
			if werr != nil {
				return RelationView{}, werr
			}
			switch {
			case res.tooDeep:
				reason = RelationTooDeep
				via = res.order
			case res.cycle:
				reason = RelationCycle
				via = res.path
			default:
				followed[e.name] = true
				v.Resolved = append(v.Resolved, e.name)
				for _, n := range res.order {
					if !slices.Contains(v.Closure, n) {
						v.Closure = append(v.Closure, n)
					}
				}
			}
		}
		if reason != "" {
			v.Unresolved = append(v.Unresolved, RelationUnresolved{Name: r.Name, Remote: r.Remote, Reason: reason, Via: via})
		}
	}
	for n := range entered {
		looked[n] = true
	}
	for n := range looked {
		v.visited = append(v.visited, n)
	}
	sort.Strings(v.visited)
	return v, nil
}

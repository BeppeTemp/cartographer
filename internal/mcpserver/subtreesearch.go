package mcpserver

import (
	"fmt"
	"os"
	"sort"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// reachKB is one KB a search may read besides the named one, at its distance.
type reachKB struct {
	Name  string
	Depth int
	// Up is true for an ancestor (a lineage), false for a descendant.
	Up bool
	// Down is true when the KB is also a descendant: a KB on both sides is
	// kept once, at the smaller distance, and still counts as a descendant.
	Down bool
}

// reachCandidates are the KBs one direction reaches for one caller, before any
// cap: the readable, mounted, in-scope ones in order of distance then name,
// the readable ones outside the routed set, and whether the walk failed.
type reachCandidates struct {
	KBs         []reachKB
	OutOfScope  []string
	Unavailable bool
}

// reachSelf is the name a plan gives the named KB.
func reachSelf(k *kb.KB) string {
	if self := k.MountName(); self != "" {
		return self
	}
	return k.AuthName
}

// reachScope splits the KBs of a walk into the ones to search and the ones
// only to name: out of the routed set, or not mounted here (dropped).
func reachScope(ctx requestContext, k *kb.KB, names []string, depth func(i int) int, up bool) reachCandidates {
	c := reachCandidates{OutOfScope: []string{}}
	set := routedSetFrom(ctx)
	m := k.Mounts()
	for i, n := range names {
		if isolatedOutside(ctx, n) {
			continue // an isolated session names no KB outside its set, not even as out of scope
		}
		if set != nil && !containsString(set, n) {
			c.OutOfScope = append(c.OutOfScope, n)
			continue
		}
		t, ok := m.Lookup(n)
		if !ok || searchStateSeenBy(ctx, t) == nil {
			continue // not mounted here, or never registered: absent
		}
		c.KBs = append(c.KBs, reachKB{Name: n, Depth: depth(i), Up: up, Down: !up})
	}
	return c
}

// ancestorsReach is the ancestors of k for the caller of ctx (see lineageFor).
func ancestorsReach(ctx requestContext, k *kb.KB) reachCandidates {
	c := reachCandidates{OutOfScope: []string{}}
	if !WholeVisible(ctx, k, false) {
		return c
	}
	ancestors, err := kb.Lineage(kb.RelationEnv{
		Mounts:   mountsSeenBy(ctx, k),
		Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
		Expand:   wholeIn(ctx, k),
	}, k)
	if err != nil {
		// The cause stays in the log, as for the other readers of relations.
		fmt.Fprintf(os.Stderr, "cartographer: lineage of %q: %v\n", reachSelf(k), err)
		return reachCandidates{OutOfScope: []string{}, Unavailable: true}
	}
	names := make([]string, len(ancestors))
	for i, a := range ancestors {
		names[i] = a.Name
	}
	return reachScope(ctx, k, names, func(i int) int { return ancestors[i].Depth }, true)
}

// descendantsReach is the KBs k groups, directly or not, for the caller of
// ctx. The declaration of a node is read only if the caller reads that node
// whole (kb.Descendants' Expand): a `contains` is a whole-KB file, and the
// names it groups are what a reader of one map must not learn. A caller who
// reads k itself in part therefore gets nothing, whatever k declares.
func descendantsReach(ctx requestContext, k *kb.KB) reachCandidates {
	desc, err := descendantsWalk(ctx, k)
	if err != nil {
		return reachCandidates{OutOfScope: []string{}, Unavailable: true}
	}
	names := make([]string, len(desc))
	for i, d := range desc {
		names[i] = d.Name
	}
	return reachScope(ctx, k, names, func(i int) int { return desc[i].Depth }, false)
}

// descendantsWalk is the walk behind descendantsReach and sync_pull's
// `descendants` answer, one function so search and sync cannot disagree: the
// KBs k groups, nearest first then by name, for the caller of ctx (empty when
// the caller reads k only in part). A failed walk is an error, never "none";
// its cause goes to the log.
func descendantsWalk(ctx requestContext, k *kb.KB) ([]kb.Descendant, error) {
	m := mountsSeenBy(ctx, k)
	if m == nil || !WholeVisible(ctx, k, false) {
		return nil, nil
	}
	self := reachSelf(k)
	desc, err := kb.Descendants(kb.DescendantEnv{
		RelationEnv: kb.RelationEnv{
			Mounts:   m,
			Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
		},
		Expand: func(n string) bool {
			if n == self {
				return true // checked above
			}
			node, ok := m.Lookup(n)
			return ok && WholeVisible(ctx, node, false)
		},
	}, k)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: subtree of %q: %v\n", self, err)
		return nil, err
	}
	return desc, nil
}

// planFrom caps the ordered candidates at lineageSearchMaxKBs, the named KB
// included, the same constant as lineageFor. The cut is made on the KBs the
// caller may search only, so Truncated never tells that an unreadable or
// out-of-scope KB exists.
func planFrom(self string, kbs []reachKB, outOfScope []string, unavailable bool) lineagePlan {
	plan := lineagePlan{Searched: []string{self}, OutOfScope: outOfScope, Unavailable: unavailable}
	for _, r := range kbs {
		if len(plan.Searched) >= lineageSearchMaxKBs {
			plan.Truncated = true
			break
		}
		plan.Searched = append(plan.Searched, r.Name)
		if r.Down {
			plan.Descendants = append(plan.Descendants, r.Name)
		}
	}
	return plan
}

// subtreeFor decides the KBs a subtree search of k reads for the caller of
// ctx: k first, then its descendants nearest first (distance, then name), the
// ones outside the routed set named in OutOfScope and never searched, capped
// as lineageFor is. Every KB it returns or names is one the caller has a read
// grant on, so an unreadable KB is the same as an unmounted or undeclared
// one.
func subtreeFor(ctx requestContext, k *kb.KB) (lineagePlan, error) {
	c := descendantsReach(ctx, k)
	return planFrom(reachSelf(k), c.KBs, c.OutOfScope, c.Unavailable), nil
}

// reachFor is the plan of a search that reads up (the ancestors), down (the
// descendants) or both. One side alone is lineageFor or subtreeFor as they are.
// Both: k, then every other KB by distance, an ancestor before a descendant at
// the same distance, then name; a KB on both sides appears once, at the
// smaller distance (the ancestor on a tie); then the shared cap cuts the
// farthest. If one side cannot be read the other's KBs are still searched and
// Unavailable says that the answer is partial.
func reachFor(ctx requestContext, k *kb.KB, up, down bool) (lineagePlan, error) {
	switch {
	case up && !down:
		return lineageFor(ctx, k)
	case down && !up:
		return subtreeFor(ctx, k)
	case !up && !down:
		return lineagePlan{Searched: []string{reachSelf(k)}, OutOfScope: []string{}}, nil
	}
	merged, out, unavailable := bothSidesReach(ctx, k)
	return planFrom(reachSelf(k), merged, out, unavailable), nil
}

// bothSidesReach is the ordered, uncapped list of the KBs a search reads
// around k on both sides, the sorted names of the readable ones outside the
// routed set, and whether either walk failed. reachFor caps it; wideFor
// appends the rest of the routed set to it before capping.
func bothSidesReach(ctx requestContext, k *kb.KB) (merged []reachKB, outOfScope []string, unavailable bool) {
	a, d := ancestorsReach(ctx, k), descendantsReach(ctx, k)
	all := append(append([]reachKB{}, a.KBs...), d.KBs...)
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Depth != all[j].Depth {
			return all[i].Depth < all[j].Depth
		}
		if all[i].Up != all[j].Up {
			return all[i].Up
		}
		return all[i].Name < all[j].Name
	})
	seen := map[string]bool{reachSelf(k): true}
	merged = all[:0:0]
	at := map[string]int{}
	for _, r := range all {
		if !seen[r.Name] {
			seen[r.Name] = true
			at[r.Name] = len(merged)
			merged = append(merged, r)
		} else if i, ok := at[r.Name]; ok && r.Down {
			merged[i].Down = true // also a descendant: listed in `subtree`
		}
	}
	oos := map[string]bool{}
	for _, n := range append(append([]string{}, a.OutOfScope...), d.OutOfScope...) {
		oos[n] = true
	}
	out := make([]string, 0, len(oos))
	for n := range oos {
		out = append(out, n)
	}
	sort.Strings(out)
	return merged, out, a.Unavailable || d.Unavailable
}

// wideFor is the plan of a search with `wide`: k, then the KBs related to it by
// distance as reachFor orders both sides, then every other KB of the
// connection's routed set the caller reads, by name; one list, capped at
// lineageSearchMaxKBs with the KBs past the cap named in LeftOut.
//
// TRAP (D214): Searched is never "the whole set": the cap, not the routed set,
// bounds a call, and a routed connection with no ?kbs= has every KB its token
// reads as its set. LeftOut and LeftOutMore name only KBs of the set that the
// caller reads (kbRosterVisible) and that are mounted here, so naming them
// leaks nothing; a set KB the caller cannot read is in neither list.
//
// A connection with no routed set (a per-KB endpoint) gets the combined
// lineage+subtree plan: related KBs only, never an unrelated mounted KB.
func wideFor(ctx requestContext, k *kb.KB) (lineagePlan, error) {
	set := routedSetFrom(ctx)
	if set == nil {
		return reachFor(ctx, k, true, true)
	}
	// A failed relation walk only degrades the order of the related KBs here:
	// the rest of the set is read all the same, so Unavailable stays false.
	related, outOfScope, _ := bothSidesReach(ctx, k)
	self := reachSelf(k)
	seen := map[string]bool{self: true}
	for _, r := range related {
		seen[r.Name] = true
	}
	names := append([]string{}, set...)
	sort.Strings(names)
	all := related
	m := k.Mounts()
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if m == nil || !kbRosterVisible(ctx, n) {
			continue
		}
		if t, ok := m.Lookup(n); !ok || searchStateSeenBy(ctx, t) == nil {
			continue
		}
		all = append(all, reachKB{Name: n})
	}
	plan := lineagePlan{Searched: []string{self}, OutOfScope: outOfScope}
	for _, r := range all {
		if len(plan.Searched) >= lineageSearchMaxKBs {
			plan.Truncated = true
			if len(plan.LeftOut) < wideLeftOutMax {
				plan.LeftOut = append(plan.LeftOut, r.Name)
			} else {
				plan.LeftOutMore++
			}
			continue
		}
		plan.Searched = append(plan.Searched, r.Name)
		if r.Down {
			plan.Descendants = append(plan.Descendants, r.Name)
		}
	}
	return plan, nil
}

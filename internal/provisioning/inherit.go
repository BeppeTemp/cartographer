package provisioning

import (
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// Chain is the ancestry of one pulled KB as the server reported it
// (`inheritance` of sync_pull): the KB itself and, for each ancestor it names,
// the entries that depend on it directly (the KB itself excluded). The client
// never walks depends_on: a chain is only what the server said.
type Chain struct {
	Self    string
	Parents map[string][]string
}

// Dominates reports whether x wins over y in this chain: only if y is an
// ancestor of x, that is, x depends on y through the chain (x may be the KB
// itself, which wins over every entry). Two KBs neither of which is the
// other's ancestor never dominate each other, whatever their depth, so
// unrelated KBs keep colliding (D171).
func (c Chain) Dominates(x, y string) bool {
	if x == y {
		return false
	}
	if _, ok := c.Parents[y]; !ok {
		return false
	}
	if x == c.Self {
		return true
	}
	seen := map[string]bool{y: true}
	stack := []string{y}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range c.Parents[cur] {
			if p == x {
				return true
			}
			if !seen[p] {
				seen[p] = true
				stack = append(stack, p)
			}
		}
	}
	return false
}

// Precedence is the union of the chains of the KBs a run pulled. A KB that
// dominates another does so in the lineage graph whichever pulled KB reported
// it, so one answer from any chain is enough. The zero value dominates nothing:
// an older server sends no chain, and D171 holds as it did.
type Precedence []Chain

// Dominates reports whether KB x wins over KB y (names, not sources).
func (p Precedence) Dominates(x, y string) bool {
	for _, c := range p {
		if c.Dominates(x, y) {
			return true
		}
	}
	return false
}

// Shadowed is an artifact a nearer KB's same-named artifact replaced.
type Shadowed struct {
	Kind, Name string
	// KB is the KB whose artifact was dropped, By the KB that won.
	KB, By string
}

// ResolveInheritance drops, for each kind+name that several KBs claim, every
// claimant a nearer KB dominates (prec), and returns what is left in its order
// with the list of what it dropped. Only KB sources take part: a bundled or
// plugin artifact is never dropped here (DropPluginCollisions owns those), and
// two claimants neither of which dominates the other stay, so the strict merge
// still refuses them. Only skills are shadowed: an agent, a hook or an MCP
// descriptor claimed by two KBs of a lineage stays a collision, because nothing
// that runs code is replaced silently. It runs after dropKBArtifacts (an opted-out KB shadows
// nothing) and before the merge.
func ResolveInheritance(arts []contract.Artifact, prec Precedence) (kept []contract.Artifact, shadowed []Shadowed) {
	if len(prec) == 0 {
		return arts, nil
	}
	type key struct{ kind, name string }
	claimants := map[key][]string{}
	for _, a := range arts {
		if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok {
			k := key{a.Kind, a.Name}
			if !containsString(claimants[k], kb) {
				claimants[k] = append(claimants[k], kb)
			}
		}
	}
	dominator := func(k key, kb string) string {
		var by []string
		for _, other := range claimants[k] {
			if other != kb && prec.Dominates(other, kb) {
				by = append(by, other)
			}
		}
		sort.Strings(by)
		if len(by) == 0 {
			return ""
		}
		return by[0]
	}
	reported := map[Shadowed]bool{}
	for _, a := range arts {
		kb, ok := strings.CutPrefix(a.Source, "kb:")
		if !ok || a.Kind != "skill" || len(claimants[key{a.Kind, a.Name}]) < 2 {
			kept = append(kept, a)
			continue
		}
		by := dominator(key{a.Kind, a.Name}, kb)
		if by == "" {
			kept = append(kept, a)
			continue
		}
		s := Shadowed{Kind: a.Kind, Name: a.Name, KB: kb, By: by}
		if !reported[s] {
			reported[s] = true
			shadowed = append(shadowed, s)
		}
	}
	return kept, shadowed
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

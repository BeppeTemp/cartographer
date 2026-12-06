package mcpserver

import (
	"fmt"
	"os"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// lineageSearchMaxKBs caps the KBs one lineage search reads, the named one
// included: the farthest are left out and the answer says so (Truncated).
const lineageSearchMaxKBs = 16

// lineagePlan is which KBs a lineage search reads for one caller, and what the
// answer may say about the rest.
type lineagePlan struct {
	// Searched are the KB names to search, the named KB first, then its
	// ancestors nearest first (distance, then name).
	Searched []string
	// OutOfScope are ancestors the caller reads but the connection is not
	// bound to: never searched, named so the agent learns why.
	OutOfScope []string
	// Truncated is true when the cap left an ancestor out.
	Truncated bool
	// Unavailable is true when the lineage could not be read: Searched is
	// then the named KB alone, which is not "the KB has no ancestors".
	Unavailable bool
}

// lineageFor decides the KBs a lineage search of k reads for the caller of
// ctx. Every ancestor is one the caller has a read grant on (the Readable of
// relationViewFor, so an unreadable KB is the same as an unmounted one), so
// nothing it returns names a KB the caller cannot read.
//
// A caller who does not read k whole gets k alone, as for a KB that declares
// no relation: the relations are a whole-KB file and relationViewFor does not
// check it (only the findings do).
func lineageFor(ctx requestContext, k *kb.KB) (lineagePlan, error) {
	self := k.MountName()
	if self == "" {
		self = k.AuthName
	}
	plan := lineagePlan{Searched: []string{self}, OutOfScope: []string{}}
	if !WholeVisible(ctx, k, false) {
		return plan, nil
	}
	ancestors, err := kb.Lineage(kb.RelationEnv{
		Mounts:   k.Mounts(),
		Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
	}, k)
	if err != nil {
		// The cause stays in the log, as for the other readers of relations.
		fmt.Fprintf(os.Stderr, "cartographer: lineage of %q: %v\n", self, err)
		plan.Unavailable = true
		return plan, nil
	}
	set := routedSetFrom(ctx)
	m := k.Mounts()
	for _, a := range ancestors {
		if set != nil && !containsString(set, a.Name) {
			plan.OutOfScope = append(plan.OutOfScope, a.Name)
			continue
		}
		t, ok := m.Lookup(a.Name)
		if !ok || searchStateFor(t) == nil {
			continue // not mounted here, or never registered: absent
		}
		if len(plan.Searched) >= lineageSearchMaxKBs {
			// Past the cap: left out and flagged, but the walk goes on so that
			// out_of_scope does not depend on where the cap falls.
			plan.Truncated = true
			continue
		}
		plan.Searched = append(plan.Searched, a.Name)
	}
	return plan, nil
}

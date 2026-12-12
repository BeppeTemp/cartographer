package mcpserver

import (
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// lineageSearchMaxKBs caps the KBs one lineage search reads, the named one
// included: the farthest are left out and the answer says so (Truncated).
const lineageSearchMaxKBs = contract.SearchMaxKBs

// wideLeftOutMax is how many KBs past the cap a wide search names.
const wideLeftOutMax = 20

// lineagePlan is which KBs a lineage search reads for one caller, and what the
// answer may say about the rest.
type lineagePlan struct {
	// Searched are the KB names to search, the named KB first, then its
	// ancestors nearest first (distance, then name).
	Searched []string
	// OutOfScope are ancestors the caller reads but the connection is not
	// bound to: never searched, named so the agent learns why.
	OutOfScope []string
	// Descendants are the names of Searched that are reached down the
	// `contains` tree (a subtree search).
	Descendants []string
	// Truncated is true when the cap left an ancestor out.
	Truncated bool
	// LeftOut names the first wideLeftOutMax KBs a wide search did not read
	// for the cap, in search order, and LeftOutMore counts the rest.
	LeftOut     []string
	LeftOutMore int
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
	c := ancestorsReach(ctx, k)
	// The walk goes on past the cap so that out_of_scope does not depend on
	// where the cap falls: the cap only trims Searched.
	return planFrom(reachSelf(k), c.KBs, c.OutOfScope, c.Unavailable), nil
}

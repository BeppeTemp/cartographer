package mcpserver

import (
	"context"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// guideReach are the KBs of set that the guide stands for with one line
// (contract.ReachSentence) instead of a routing paragraph each: the request's
// reach names (?reach=) that the caller reads. It is empty unless the set also
// holds a readable KB that is not a reach one: the line needs an anchor, and a
// session of reach KBs alone is guided as before. initialize and kb_guide both
// decide it here, so they agree on which KBs the first one sent in full.
func guideReach(ctx context.Context, set []string) []string {
	reach := routedReach(ctx)
	if len(reach) == 0 {
		return nil
	}
	pol := auth.PrincipalFromContext(ctx).Policy
	var out []string
	anchored := false
	for _, n := range set {
		if !pol.HasKBAccess(n, false) {
			continue
		}
		if containsString(reach, n) {
			out = append(out, n)
		} else {
			anchored = true
		}
	}
	if !anchored {
		return nil
	}
	return out
}

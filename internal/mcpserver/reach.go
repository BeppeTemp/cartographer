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
//
// mounted says whether a name of set resolves to a mounted KB (nil: all do):
// connectionGuide drops an unmounted entry, so it cannot be the anchor, and
// without a mounted anchor the guide is the legacy one.
func guideReach(ctx context.Context, set []string, mounted func(string) bool) []string {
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
		} else if mounted == nil || mounted(n) {
			anchored = true
		}
	}
	if !anchored {
		return nil
	}
	return out
}

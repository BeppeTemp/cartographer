package mcpbridge

import (
	"fmt"
	"sort"
	"strings"
)

// FixedScope is the scope of a run that has no client config: the KBs named on
// the command line (--kb), or every KB the token reads when none is named. It
// is read-write, because the token's own rights decide at the server, and it
// sets none of the binding, reach or isolation fields: with no binding there
// is nothing to reach or exclude. Names are sorted and deduplicated; the
// caller refuses an empty (after trim) name before it gets here.
//
// Only a run with no client config uses it. With a config, --kb goes through
// Scope.Narrow on the scope Resolve built, so it can never make a KB writable.
func FixedScope(kbs []string) Scope {
	names := append([]string(nil), kbs...)
	sort.Strings(names)
	names = dedupeNames(names)
	if len(names) == 0 {
		return Scope{All: true, Source: "flags"}
	}
	return Scope{KBs: names, Source: "flags"}
}

// Narrow restricts a resolved scope to the KBs named by --kb. It works on a
// copy of s, so every field a binding sets (Binding, Unbound, ReadOnly, Reach,
// Isolated, ...) is kept: KBs becomes the intersection, ReadOnlyKBs the
// intersection with it, Dirs is filtered to the kept names, and Source is
// suffixed. It never widens and never grants write. For an All scope the names
// are checked against known (the KBs the server mounts) when that list is not
// empty, else accepted and the server narrows. A name outside the scope is an
// error naming the KBs the scope serves; an empty result is never produced,
// because an empty kbs= means every KB at the server.
func (s Scope) Narrow(names []string, known []string) (Scope, error) {
	if len(names) == 0 || s.Err != nil {
		return s, nil
	}
	want := append([]string(nil), names...)
	sort.Strings(want)
	want = dedupeNames(want)

	allowed := s.KBs
	if s.All {
		allowed = known
	}
	if !s.All || len(known) > 0 {
		for _, n := range want {
			if !containsName(allowed, n) {
				return s, fmt.Errorf("--kb %s is not served here; this folder's KBs: %s", n, listNames(allowed))
			}
		}
	}

	out := s
	out.All = false
	out.KBs = want
	out.ReadOnlyKBs = intersect(s.ReadOnlyKBs, want)
	out.Source = s.Source + " + --kb"
	if s.Dirs != nil {
		out.Dirs = map[string][]string{}
		for _, n := range want {
			if d, ok := s.Dirs[n]; ok {
				out.Dirs[n] = d
			}
		}
	}
	return out, nil
}

// listNames is a name list for an error, "none" when empty.
func listNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

package contract

import (
	"crypto/sha256"
	"fmt"
	"sort"
)

// UnresolvedPlaceholder is the value a binding records for a placeholder that
// resolves to nothing on this machine: it is left verbatim in the installed
// files, and a later resolution is a change the approval must cover.
const UnresolvedPlaceholder = "\x00unresolved"

// PlaceholderBinding hashes what an approval binds besides the source bytes: the
// sorted "kind:key -> resolved value" entries of every {{repo:…}} and
// {{path:…}} placeholder the approved files cite, where the value is the local
// path the placeholder is written as (UnresolvedPlaceholder when it resolves to
// none). A hook, an executable file or a gated skill runs what those paths
// name, so the approval of its bytes covers its resolutions too. "" when
// nothing is cited. The helper takes the resolved map, so any caller that
// expands placeholders (an MCP descriptor, a plugin hook) binds the same way.
func PlaceholderBinding(resolved map[string]string) string {
	if len(resolved) == 0 {
		return ""
	}
	keys := make([]string, 0, len(resolved))
	for k := range resolved {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte("cartographer:placeholder-binding:v1\x00"))
	for _, k := range keys {
		writeHashField(h, []byte(k))
		writeHashField(h, []byte(resolved[k]))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// PlaceholderChanges lists, sorted, each placeholder whose resolution differs
// between two bound maps, as "kind:key: old -> new", for the reason a sync
// gives when it holds an artifact back. A map that is nil (an approval that
// recorded no entries) yields the entries of the other side as additions.
func PlaceholderChanges(old, cur map[string]string) []string {
	ids := map[string]bool{}
	for k := range old {
		ids[k] = true
	}
	for k := range cur {
		ids[k] = true
	}
	keys := make([]string, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	show := func(m map[string]string, k string) string {
		v, ok := m[k]
		switch {
		case !ok:
			return "(not recorded)"
		case v == UnresolvedPlaceholder:
			return "(unresolved)"
		}
		return v
	}
	var out []string
	for _, k := range keys {
		if o, c := show(old, k), show(cur, k); o != c {
			out = append(out, fmt.Sprintf("%s: %s -> %s", k, o, c))
		}
	}
	return out
}

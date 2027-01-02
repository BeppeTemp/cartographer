package clientconfig

import (
	"maps"
	"slices"
	"sort"
)

// An approval belongs to a KB, whatever its name in a run: <kb> and
// <server>/<kb> when both mean the same one (KBIdentity). Another server's
// <server>/<kb> is another KB.

// approvalSpellings is source followed by every other name of the same KB.
func (c *Config) approvalSpellings(source string) []string {
	bare := source
	if _, kb, ok := SplitQualified(source); ok {
		bare = kb
	}
	same, names := c.KBIdentity(source), []string{bare}
	for _, s := range c.ServerNames() {
		names = append(names, QualifiedName(s, bare))
	}
	out := []string{source}
	for _, n := range names {
		if n != source && c.KBIdentity(n) == same {
			out = append(out, n)
		}
	}
	return out
}

// ApprovalFor is the approval of name for the KB source and the name it is
// stored under, the newest one when several names hold one.
func (c *Config) ApprovalFor(source, name string) (stored string, a MCPApproval, ok bool) {
	for _, s := range c.approvalSpellings(source) {
		if got, has := c.MCPApprovals[s][name]; has && (!ok || got.ApprovedAt.After(a.ApprovedAt)) {
			stored, a, ok = s, got, true
		}
	}
	return stored, a, ok
}

// approvalKey is the name an approval of source is stored under: with several
// servers <server>/<kb> when the server of a bare name is known, so it does not
// pass to another server that has the name later.
func (c *Config) approvalKey(source string) string {
	if _, _, ok := SplitQualified(source); ok || len(c.ServerNames()) < 2 {
		return source
	}
	if id := c.KBIdentity(source); id != source {
		return id
	}
	if at := c.serversOf(source); len(at) == 1 {
		return QualifiedName(at[0], source)
	}
	return source
}

// QualifyApprovals rewrites each bare approval to <server>/<kb>, for the one
// server that had the KB, a departed one included. sync calls it before it
// pulls, and RemoveServer before it drops a cache, so the caches still say who
// had the KB when the approval counted. An approval stays bare when a listed
// server has no cache, or when none or several had the name. With one server
// listed, only a departed one gets it.
func (c *Config) QualifyApprovals() {
	servers := c.ServerNames()
	if slices.ContainsFunc(servers, func(s string) bool { return c.KnownOf(s) == nil }) {
		return
	}
	for _, source := range slices.Sorted(maps.Keys(c.MCPApprovals)) {
		if _, _, ok := SplitQualified(source); ok {
			continue
		}
		at := c.serversOf(source)
		for _, d := range c.Departed {
			// A renamed server is the same one, under a name listed now; a replaced sole server is not.
			if d.RenamedTo == "" && !d.Sole && !slices.Contains(servers, d.Name) && slices.Contains(d.KBs, source) {
				at = append(at, d.Name)
			}
		}
		if len(at) != 1 || len(servers) < 2 && slices.Contains(servers, at[0]) {
			continue
		}
		to := QualifiedName(at[0], source)
		for name, a := range c.MCPApprovals[source] {
			if had, ok := c.MCPApprovals[to][name]; ok && had.ApprovedAt.After(a.ApprovedAt) {
				continue
			}
			if c.MCPApprovals[to] == nil {
				c.MCPApprovals[to] = map[string]MCPApproval{}
			}
			c.MCPApprovals[to][name] = a
		}
		delete(c.MCPApprovals, source)
	}
}

// RevocableApprovals are the stored names holding name that revoking kb
// removes: every one that can mean that KB, since nothing revoked may come back
// when a name changes. <server>/<kb> takes the bare <kb> with it unless every
// server is known and another one alone has the name. A bare name takes every
// server's.
func (c *Config) RevocableApprovals(kb, name string) []string {
	server, bare, qualified := SplitQualified(kb)
	if qualified && c.onlyAnother(server, bare) {
		bare = "" // another server's alone: the bare approval is not this KB's
	}
	var out []string
	for source, entries := range c.MCPApprovals {
		if _, has := entries[name]; !has {
			continue
		}
		_, of, isQualified := SplitQualified(source)
		if source == kb || qualified && source == bare || !qualified && isQualified && of == kb {
			out = append(out, source)
		}
	}
	sort.Strings(out)
	return out
}

// onlyAnother says that every server has a cache and one alone, not server, has
// kb. A server never heard from may have it too.
func (c *Config) onlyAnother(server, kb string) bool {
	if slices.ContainsFunc(c.ServerNames(), func(s string) bool { return c.KnownOf(s) == nil }) {
		return false
	}
	at := c.serversOf(kb)
	return len(at) == 1 && at[0] != server
}

// RevokeMCP removes the approval of name under every one of RevocableApprovals.
// Missing records are intentionally a no-op.
func (c *Config) RevokeMCP(sourceKB, name string) {
	for _, source := range c.RevocableApprovals(sourceKB, name) {
		c.dropApproval(source, name)
	}
}

func (c *Config) dropApproval(source, name string) {
	delete(c.MCPApprovals[source], name)
	if len(c.MCPApprovals[source]) == 0 {
		delete(c.MCPApprovals, source)
	}
}

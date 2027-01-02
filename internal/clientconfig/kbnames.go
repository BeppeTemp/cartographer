package clientconfig

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

// A KB is named bare, and <server>/<kb> only when two servers serve the same
// bare name. A server never serves a "/" in a KB name, so the two forms cannot
// be confused.

// QualifiedName is the name of kb as served by server.
func QualifiedName(server, kb string) string { return server + "/" + kb }

// SplitQualified splits <server>/<kb>. ok is false for a bare or malformed
// name. Both halves have the alphabet of a server name, which is also the
// server's rule for a KB name.
func SplitQualified(name string) (server, kb string, ok bool) {
	server, kb, ok = strings.Cut(name, "/")
	if !ok || !configurator.ValidServerName(server) || !configurator.ValidServerName(kb) {
		return "", "", false
	}
	return server, kb, true
}

// KBNames merges the KB names of several servers (server name to the bare names
// it serves). names holds a bare name served by one server as it is, and one
// served by several once per server, qualified; qualified maps each of the
// latter to its server. Servers are taken in name order, the names of each in
// the order it lists them. ancestors (server name to the KBs it hands down,
// listed or not) count for who serves a name and are never among names.
func KBNames(perServer, ancestors map[string][]string) (names []string, qualified map[string]string) {
	servedBy := map[string]map[string]bool{}
	for _, of := range []map[string][]string{perServer, ancestors} {
		for server, kbs := range of {
			for _, kb := range kbs {
				if servedBy[kb] == nil {
					servedBy[kb] = map[string]bool{}
				}
				servedBy[kb][server] = true
			}
		}
	}
	qualified = map[string]string{}
	for _, server := range slices.Sorted(maps.Keys(perServer)) {
		for _, kb := range perServer[server] {
			name := kb
			if len(servedBy[kb]) > 1 {
				name = QualifiedName(server, kb)
				qualified[name] = server
			}
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names, qualified
}

// MovedError refuses a bare bound name that its server no longer serves and
// another does: it is never re-pointed on its own.
type MovedError struct{ KB, Was, Now string }

func (e *MovedError) Error() string {
	return fmt.Sprintf("KB %q was served by %s and is now served by %s", e.KB, e.Was, e.Now)
}

// Resolve says which server of c the KB called name belongs to, and its bare
// name there. A qualified name belongs to the server it says, whether or not
// that server lists the KB now. A bare name served by several servers is an
// error naming each spelling. A name no server of c answers for is not an
// error: server is "" and kb is name, for the caller's stale-binding handling.
func (c *Config) Resolve(name string, perServer map[string][]string) (server, kb string, err error) {
	if s, k, ok := SplitQualified(name); ok {
		if slices.Contains(c.ServerNames(), s) {
			return s, k, nil
		}
		return "", name, nil
	}
	var servers, spellings []string
	for _, s := range c.ServerNames() {
		if slices.Contains(perServer[s], name) {
			servers = append(servers, s)
			spellings = append(spellings, QualifiedName(s, name))
		}
	}
	switch len(servers) {
	case 0:
		return "", name, nil
	case 1:
		return servers[0], name, nil
	}
	return "", "", fmt.Errorf("KB %q is served by %s: use %s", name, joinLast(servers, "and"), joinLast(spellings, "or"))
}

// Moved refuses a bare bound name that another server has now than the one it
// was bound to: it is never re-pointed on its own. The old server is listed
// still, or left the list and is still remembered; a sole server renamed or
// replaced is neither.
func (c *Config) Moved(name string, perServer map[string][]string) error {
	was := c.BoundAt[name]
	now, _, err := c.Resolve(name, perServer)
	if was == "" || err != nil || now == "" || now == was {
		return nil
	}
	if !slices.Contains(c.ServerNames(), was) {
		i := slices.IndexFunc(c.Departed, func(d DepartedServer) bool { return d.Name == was })
		// Renamed by hand and not synced yet: the same server under its new
		// name. Replaced and kept for its entries: the binding is the new server's.
		if i < 0 || c.Departed[i].RenamedTo == now || c.Departed[i].Sole {
			return nil
		}
	}
	return &MovedError{name, was, now}
}

// AcceptMoves forgets the owner of the bare names a person typed in a bind, so
// that the server that has each one now is taken. It returns the ones that had
// moved.
func (c *Config) AcceptMoves(perServer map[string][]string, typed []string) []*MovedError {
	var out []*MovedError
	for _, kb := range typed {
		var moved *MovedError
		if errors.As(c.Moved(kb, perServer), &moved) {
			out = append(out, moved)
		}
		delete(c.BoundAt, kb)
	}
	return out
}

// twin is the two spellings of the KB kb names when one server is listed: then
// <server>/<kb> and <kb> are one KB for every lookup. It holds on the file as it
// is, before any sync, so nothing has to be rewritten.
func (c *Config) twin(kb string) (bare, qualified string, ok bool) {
	at := c.ServerNames()
	if len(at) != 1 {
		return "", "", false
	}
	if s, k, q := SplitQualified(kb); q {
		if s != at[0] {
			return "", "", false
		}
		kb = k
	}
	return kb, QualifiedName(at[0], kb), true
}

// ResolveTyped is Resolve for a name a person typed, refused when it moved.
func (c *Config) ResolveTyped(name string, perServer map[string][]string) (server, kb string, err error) {
	if err := c.Moved(name, perServer); err != nil {
		return "", "", err
	}
	return c.Resolve(name, perServer)
}

// RunName is the name a bound KB has in this run, the file keeping it as typed:
// with the servers merged, <server>/<kb> is <kb> when no other server serves or
// hands it down, and <kb> is <server>/<kb> when one server serves it and another
// only hands it down (KBNames names it so: one KB, one name in a run). With
// one server listed, <server>/<kb> is <kb>.
func (c *Config) RunName(name string) string {
	if c == nil || !c.merged && len(c.ServerNames()) != 1 {
		return name
	}
	return c.KBIdentity(name)
}

// KBIdentity is the one name of the KB that name means, whether or not the
// servers are merged (from the caches then): two names of one KB have the same.
// With one server left, its <server>/<kb> is <kb>.
func (c *Config) KBIdentity(name string) string {
	if at := c.ServerNames(); len(at) == 1 {
		if s, kb, ok := SplitQualified(name); ok && s == at[0] {
			return kb
		}
		return name
	}
	if s, kb, ok := SplitQualified(name); ok {
		if at := c.serversOf(kb); len(at) == 1 && at[0] == s {
			return kb
		}
		return name
	}
	var serving []string
	for _, s := range c.ServerNames() {
		if containsString(c.KnownOf(s), name) {
			serving = append(serving, s)
		}
	}
	// Several that serve it stay bare: Resolve asks which one is meant.
	if len(serving) == 1 && len(c.serversOf(name)) > 1 {
		return QualifiedName(serving[0], name)
	}
	return name
}

// RunNames is RunName over a list, without repeats. nil stays nil.
func (c *Config) RunNames(names []string) []string {
	if c == nil || !c.merged && len(c.ServerNames()) != 1 {
		return names
	}
	out := names[:0:0]
	for _, n := range names {
		if n = c.RunName(n); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// joinLast is "a, b <conj> c"; items holds at least two.
func joinLast(items []string, conj string) string {
	n := len(items) - 1
	return strings.Join(items[:n], ", ") + " " + conj + " " + items[n]
}

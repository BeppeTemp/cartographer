package clientconfig

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// IdentityDefault is the identities key for every KB without an entry of its
// own. A KB named "default" shares it.
const IdentityDefault = "default"

// Identity is the configured author of a write to kb, as "Name <email>"
// (D904): the KB's own identities entry, else the default one. found is false
// when neither is present, and only then may the caller ask git. A present
// entry always decides: an empty or blank one means no author at all, and so
// does an invalid one, with problem saying why, so a typo never lets another
// identity reach a KB the entry was meant to keep apart.
func (c *Config) Identity(kb string) (value string, found bool, problem string) {
	v, ok := "", false
	for _, name := range c.spellingsOf(kb) {
		if v, ok = c.Identities[name]; ok {
			break
		}
	}
	if !ok {
		v, ok = c.Identities[IdentityDefault]
	}
	if !ok {
		return "", false, ""
	}
	if strings.TrimSpace(v) == "" {
		return "", true, ""
	}
	name, email, problem := gitx.ParseIdent(v)
	if problem != "" {
		return "", true, problem
	}
	return name + " <" + email + ">", true, ""
}

// identityWarnings names each identities entry that is not a valid identity:
// it sends no author.
func (c *Config) identityWarnings() []string {
	keys := make([]string, 0, len(c.Identities))
	for k := range c.Identities {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		v := c.Identities[k]
		if strings.TrimSpace(v) == "" {
			continue
		}
		if _, _, problem := gitx.ParseIdent(v); problem != "" {
			out = append(out, fmt.Sprintf("knowledge_bases.%s.identity: %s, so writes to it send no author", k, problem))
		}
	}
	return out
}

// spellingsOf are the names a per-KB entry of kb may be under, the name itself
// first: <server>/<kb> falls back to the bare name, and a bare name one server
// serves to that server's <server>/<kb>. None for "".
func (c *Config) spellingsOf(kb string) []string {
	if kb == "" {
		return nil
	}
	if bare, qualified, ok := c.twin(kb); ok {
		return []string{bare, qualified}
	}
	if _, bare, ok := SplitQualified(kb); ok {
		return []string{kb, bare}
	}
	if q, ok := c.winner(kb); ok {
		return []string{kb, q}
	}
	return []string{kb}
}

// PinsFor is SigningKeys as this run names the KBs: each name gets the pins of
// the first of its spellings that has some, so a collision never drops a pin.
func (c *Config) PinsFor() map[string][]string {
	names := slices.Collect(maps.Keys(c.SigningKeys))
	if len(c.Servers) > 1 {
		for _, kb := range c.KnownKBs {
			names = append(names, kb)
		}
		for name := range c.SigningKeys {
			for _, s := range c.ServerNames() {
				if _, _, ok := SplitQualified(name); !ok {
					names = append(names, QualifiedName(s, name))
				}
			}
		}
	}
	for name := range c.SigningKeys {
		if bare, qualified, ok := c.twin(name); ok && name == qualified {
			names = append(names, bare)
		}
	}
	out := map[string][]string{}
	for _, name := range names {
		for _, n := range c.spellingsOf(name) {
			if keys := c.SigningKeys[n]; len(keys) > 0 {
				out[name] = keys
				break
			}
		}
	}
	return out
}

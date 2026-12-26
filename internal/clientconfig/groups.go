package clientconfig

import (
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"
)

// The providers:, knowledge_bases: and defaults: groups of the file
// (D1731). Config keeps its per-subject maps (Clients,
// Scopes, UnboundModes, Workspaces, KBOptions, Identities, SigningKeys): the
// groups are how they are written, and the two functions below are the only
// place that knows both shapes.

// defaultsGroup holds what applies to every provider.
type defaultsGroup struct {
	UnboundAccess string `yaml:"unbound_access,omitempty"`
}

// providerEntry is one provider's settings: what was spread over clients,
// scopes, unbound_access and workspaces. Access and Tools are the two halves of
// the old clients.<p>.access: read-min.
type providerEntry struct {
	KBs           *kbsSetting        `yaml:"kbs,omitempty"`
	Scope         string             `yaml:"scope,omitempty"`
	UnboundAccess string             `yaml:"unbound_access,omitempty"`
	ConfigDirs    []string           `yaml:"config_dirs,omitempty"`
	Access        string             `yaml:"access,omitempty"`
	Tools         string             `yaml:"tools,omitempty"`
	AllowSymlinks []string           `yaml:"allow_symlinks,omitempty"`
	NoLineage     bool               `yaml:"no_lineage,omitempty"`
	Exclude       []string           `yaml:"exclude,omitempty"`
	Workspaces    []WorkspaceBinding `yaml:"workspaces,omitempty"`
}

// UnmarshalYAML tells an absent kbs key from an empty or a null one: the first
// leaves the provider on the default KB set, the others bind it to none. The
// scalar all is the marker that follows the server (kbsSetting).
func (e *providerEntry) UnmarshalYAML(node *yaml.Node) error {
	type plain providerEntry
	var p plain
	if err := node.Decode(&p); err != nil {
		return err
	}
	*e = providerEntry(p)
	if node.Kind == yaml.MappingNode && e.KBs == nil && pairIndex(node, "kbs") >= 0 {
		e.KBs = &kbsSetting{List: []string{}}
	}
	return nil
}

// kbEntry is one KB's settings: what was spread over kb_options, identities and
// signing_keys. The KB named default holds the identity of every other KB.
type kbEntry struct {
	Access      string   `yaml:"access,omitempty"`
	Artifacts   *bool    `yaml:"artifacts,omitempty"`
	Transversal *bool    `yaml:"transversal,omitempty"`
	Trade       *bool    `yaml:"trade,omitempty"`
	Identity    *string  `yaml:"identity,omitempty"`
	SigningKeys []string `yaml:"signing_keys,omitempty"`
}

// groups is cfg as the three groups of the file.
func (c *Config) groups() (defaultsGroup, map[string]providerEntry, map[string]kbEntry) {
	d := defaultsGroup{UnboundAccess: c.UnboundModes[unboundDefault]}
	prov := map[string]providerEntry{}
	for p, b := range c.Clients {
		e := providerEntry{ConfigDirs: b.ConfigDirs, AllowSymlinks: b.AllowSymlinks}
		if b.FollowsServer {
			e.KBs = &kbsSetting{All: true}
		} else if b.Explicit() {
			kbs := b.KBs
			if kbs == nil {
				kbs = []string{}
			}
			e.KBs = &kbsSetting{List: kbs}
			e.NoLineage, e.Exclude = b.NoLineage, b.Exclude
		}
		if b.Access == AccessReadMin {
			e.Access, e.Tools = accessRead, toolsMinimal
		} else {
			e.Access = b.Access
		}
		prov[p] = e
	}
	for p, v := range c.Scopes {
		e := prov[p]
		e.Scope = v
		prov[p] = e
	}
	for p, v := range c.UnboundModes {
		if p != unboundDefault {
			e := prov[p]
			e.UnboundAccess = v
			prov[p] = e
		}
	}
	for p, w := range c.Workspaces {
		if len(w) > 0 {
			e := prov[p]
			e.Workspaces = w
			prov[p] = e
		}
	}
	kbs := map[string]kbEntry{}
	for kb, o := range c.KBOptions {
		kbs[kb] = kbEntry{Access: o.Access, Artifacts: o.Artifacts, Transversal: flagValue(o.Transversal, o.TransversalOff), Trade: flagValue(o.Trade, o.TradeOff)}
	}
	for kb, v := range c.Identities {
		e := kbs[kb]
		e.Identity = &v
		kbs[kb] = e
	}
	for kb, keys := range c.SigningKeys {
		if len(keys) > 0 {
			e := kbs[kb]
			e.SigningKeys = keys
			kbs[kb] = e
		}
	}
	return d, prov, kbs
}

// flagValue is a flag as the file holds it: true, an explicit false, or no key.
func flagValue(on, off bool) *bool {
	if on || off {
		return &on
	}
	return nil
}

const (
	unboundDefault = UnboundDefault
	accessRead     = "read"
	toolsMinimal   = "minimal"
)

// applyGroups sets in c what the groups of a file hold, over what c already has
// from the flat layout (the grouped key wins; a different value at both is
// refused before this runs). path names the file in an error.
func (c *Config) applyGroups(y *yamlConfig, path string) error {
	if v := y.Defaults.UnboundAccess; v != "" {
		c.setMode(unboundDefault, v)
	}
	for _, p := range sortedNames(y.Providers) {
		e := y.Providers[p]
		if len(e.ConfigDirs) > 0 && p != "claude" {
			return fmt.Errorf("clientconfig: %s: providers.%s.config_dirs is only valid under providers.claude", path, p)
		}
		if (e.Access != "" || e.Tools != "") && (e.Access != accessRead || e.Tools != toolsMinimal) {
			return fmt.Errorf("clientconfig: %s: providers.%s: access %q with tools %q is not valid: the only combination is access: %s with tools: %s (remove both for the normal access)", path, p, e.Access, e.Tools, accessRead, toolsMinimal)
		}
		b, had := c.Clients[p]
		set := e.KBs != nil || len(e.ConfigDirs) > 0 || e.Access != "" || len(e.AllowSymlinks) > 0
		if e.KBs != nil {
			// The marker counts as set, but is not a named list (Explicit stays false).
			b.KBs, b.KBsSet, b.FollowsServer = e.KBs.List, !e.KBs.All, e.KBs.All
		}
		if len(e.ConfigDirs) > 0 {
			b.ConfigDirs = e.ConfigDirs
		}
		if e.Access != "" {
			b.Access = AccessReadMin
		}
		if len(e.AllowSymlinks) > 0 {
			b.AllowSymlinks = e.AllowSymlinks
		}
		if e.KBs != nil {
			// The lineage keys belong to a named list: a marker carries none.
			b.NoLineage, b.Exclude = e.NoLineage && !e.KBs.All, e.Exclude
			if e.KBs.All {
				b.Exclude = nil
			}
		}
		// An entry that sets nothing at all is an empty binding, as clients: {p: {}} was.
		if set || had || (e.Scope == "" && e.UnboundAccess == "" && len(e.Workspaces) == 0) {
			if c.Clients == nil {
				c.Clients = map[string]ClientBinding{}
			}
			c.Clients[p] = b
		}
		if e.Scope != "" {
			if c.Scopes == nil {
				c.Scopes = map[string]string{}
			}
			c.Scopes[p] = e.Scope
		}
		if e.UnboundAccess != "" {
			c.setMode(p, e.UnboundAccess)
		}
		if len(e.Workspaces) > 0 {
			if c.Workspaces == nil {
				c.Workspaces = map[string][]WorkspaceBinding{}
			}
			c.Workspaces[p] = e.Workspaces
		}
	}
	for _, kb := range sortedNames(y.KnowledgeBases) {
		e := y.KnowledgeBases[kb]
		// An explicit false means something with several servers only.
		on := func(v *bool) bool { return v != nil && *v }
		// With one server, so does one beside the KB's other spelling.
		bare, qualified, both := c.twin(kb)
		if both {
			other := bare
			if kb == bare {
				other = qualified
			}
			_, both = y.KnowledgeBases[other]
		}
		off := func(v *bool) bool { return (len(c.Servers) > 1 || both) && v != nil && !*v }
		if e.Access != "" || e.Artifacts != nil || on(e.Transversal) || on(e.Trade) || off(e.Transversal) || off(e.Trade) {
			o := c.KBOptions[kb]
			if e.Access != "" {
				o.Access = e.Access
			}
			if e.Artifacts != nil {
				o.Artifacts = e.Artifacts
			}
			if on(e.Transversal) {
				o.Transversal = true
			}
			if on(e.Trade) {
				o.Trade = true
			}
			o.TransversalOff, o.TradeOff = off(e.Transversal), off(e.Trade)
			if c.KBOptions == nil {
				c.KBOptions = map[string]KBOption{}
			}
			c.KBOptions[kb] = o
		}
		if e.Identity != nil {
			if c.Identities == nil {
				c.Identities = map[string]string{}
			}
			c.Identities[kb] = *e.Identity
		}
		if len(e.SigningKeys) > 0 {
			if c.SigningKeys == nil {
				c.SigningKeys = map[string][]string{}
			}
			c.SigningKeys[kb] = e.SigningKeys
		}
	}
	return nil
}

func (c *Config) setMode(provider, mode string) {
	if c.UnboundModes == nil {
		c.UnboundModes = map[string]string{}
	}
	c.UnboundModes[provider] = mode
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

package config

import (
	"cmp"
	"fmt"
	neturl "net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
	"gopkg.in/yaml.v3"
)

// Origin says which layer set a setting's effective value (D743). The loaders
// record it as they apply a layer: reconstructing it by diffing against the
// defaults would report a value written in the file as "default" whenever it
// equals the default.
type Origin string

const (
	OriginDefault Origin = "default"
	OriginFile    Origin = "file"
	OriginEnv     Origin = "env"
	OriginFlag    Origin = "flag"
)

// KBOriginKey is the origin-map key of a per-KB setting: keyed by the KB's
// mounted name, not its list index, so it survives reordering.
func KBOriginKey(kbName, key string) string { return "kbs[" + kbName + "]." + key }

// MountName is the name this entry mounts under when it does not set one:
// the derived name of its remote or path (the same rule as `serve`).
func (s KBSpec) MountName() string {
	if s.Name != "" {
		return s.Name
	}
	if s.Remote != "" {
		return RemoteKBName(s.Remote)
	}
	return filepath.Base(strings.TrimRight(s.Path, `/\`)) // a --kb mount
}

// RemoteKBName derives a KB name from a git remote URL or path. The name is
// logged and shown, so it never holds a credential of the URL: when the last
// segment is part of one, the name is that of the redacted URL, "" when the URL
// cannot be shown.
func RemoteKBName(remote string) string {
	name := lastSegment(remote)
	shown := gitx.RedactRemoteURL(remote)
	if shown == remote {
		return name
	}
	if strings.HasPrefix(shown, "[") {
		return ""
	}
	clean := lastSegment(shown)
	// Only the spelling differs (url.URL escapes a space): the name stays.
	if a, err := neturl.PathUnescape(clean); err == nil {
		if b, err := neturl.PathUnescape(name); err == nil && a == b {
			return name
		}
	}
	return clean
}

func lastSegment(remote string) string {
	r := strings.TrimSuffix(strings.TrimRight(remote, "/\\"), ".git")
	// Backslash is a separator too: a local Windows path used as a remote
	// (file:///C:/... or C:\repos\kb.git) would otherwise yield a name that
	// still contains separators, and the caller joins it onto the data
	// directory — a name with a separator in it escapes that directory.
	if idx := strings.LastIndexAny(r, "/:\\"); idx >= 0 {
		r = r[idx+1:]
	}
	return r
}

// OriginOf returns the layer that set the setting at a schema path
// ("git.sync", or KBOriginKey for a per-KB key). A path no layer touched is
// the default.
func (c *Config) OriginOf(path string) Origin {
	if c.originFromKB(path) {
		return OriginKB
	}
	if o, ok := c.Origins[path]; ok {
		return o
	}
	return OriginDefault
}

func (c *Config) mark(o Origin, paths ...string) {
	if c.Origins == nil {
		c.Origins = map[string]Origin{}
	}
	for _, p := range paths {
		c.Origins[p] = o
	}
}

// markKB records a KB added (by env or flag) whose only key is path or remote.
func (c *Config) markKB(o Origin, spec KBSpec) {
	key := "path"
	if spec.Remote != "" {
		key = "remote"
	}
	c.mark(o, "kbs", KBOriginKey(spec.MountName(), key))
}

// markFile records every schema key present in the YAML document, whatever its
// value: a key written equal to its default is still set by the file.
// specs are the entries of kbs, in order, to name the per-KB keys.
func (c *Config) markFile(data []byte, specs []KBSpec) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
		return
	}
	var walk func(n *yaml.Node, prefix string)
	walk = func(n *yaml.Node, prefix string) {
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			path := prefix + n.Content[i].Value
			val := n.Content[i+1]
			if _, ok := Schema.Lookup(path); ok {
				c.mark(OriginFile, path)
				if path == "kbs" && val.Kind == yaml.SequenceNode {
					for j, item := range val.Content {
						if j >= len(specs) || item.Kind != yaml.MappingNode {
							continue
						}
						name := specs[j].MountName()
						for k := 0; k+1 < len(item.Content); k += 2 {
							c.mark(OriginFile, KBOriginKey(name, item.Content[k].Value))
						}
					}
				}
				continue
			}
			walk(val, path+".")
		}
	}
	walk(doc.Content[0], "")
}

// Entry is one setting as the config view shows it.
type Entry struct {
	Key         string `json:"key"`
	Value       any    `json:"value"`
	Origin      Origin `json:"origin"`
	Description string `json:"description"`
	Default     string `json:"default"`
	// Type and Values are the schema's: the kind of value, and the accepted
	// ones in free text ("" when any value of the type goes).
	Type    string `json:"type,omitempty"`
	Values  string `json:"values,omitempty"`
	Env     string `json:"env,omitempty"`
	Flag    string `json:"flag,omitempty"`
	Restart bool   `json:"restart,omitempty"`
	Secret  bool   `json:"secret,omitempty"`
}

// KBEntries is the settings of one mounted KB.
type KBEntries struct {
	Name    string  `json:"name"`
	Entries []Entry `json:"entries"`
}

// View is every setting with its effective value and origin: the server keys
// and one section per KB. A secret is never in it, only "(set)" or "(unset)".
type View struct {
	Server []Entry     `json:"server"`
	KBs    []KBEntries `json:"kbs"`
}

const (
	SecretSet   = "(set)"
	SecretUnset = "(unset)"
)

// Settings builds the view. kbNames are the mounted KBs to give a section to;
// a KB with no entry in kbs[] (discovered under data) shows only defaults.
func (c *Config) Settings(kbNames []string) View {
	v := View{Server: []Entry{}, KBs: []KBEntries{}}
	for _, k := range Schema.Keys {
		// A name-keyed entry (plugins.{name}.digest) is one row per instance, not a
		// setting with one value: the view shows the map key itself.
		if strings.HasPrefix(k.Path, "kbs[].") || strings.Contains(k.Path, ".{name}.") {
			continue
		}
		val, set := c.serverValue(k.Path)
		v.Server = append(v.Server, c.entry(k, k.Path, val, set))
	}
	names := append([]string(nil), kbNames...)
	sort.Strings(names)
	for _, name := range names {
		var spec KBSpec
		for _, s := range c.KBs {
			if s.MountName() == name {
				spec = s
				break
			}
		}
		// The effective spec, with the KB's own settings.yaml laid over it
		// (D746), when the server has resolved it; a discovered KB has no
		// kbs[] entry and is only here.
		if eff, ok := c.kbSpecFor(name); ok {
			spec = eff
		}
		fields := kbFields(spec)
		// kbs[].branch is the server file's override (D1093), a field the YAML
		// encoding of KBSpec leaves out (yaml:"-"), so it is added here.
		if spec.BranchOverride != "" {
			fields["branch"] = spec.BranchOverride
		}
		if spec.AllowForeign {
			fields["allow_foreign"] = true
		}
		section := KBEntries{Name: name, Entries: []Entry{}}
		add := func(k settingschema.Key, key string) {
			val, set := fields[key]
			if !set {
				val = k.Default
			}
			e := c.entry(k, KBOriginKey(name, key), val, set)
			if key == "branch" {
				// The KB's own `branch` shares this origin key and would read as
				// "kb"; this entry is the server file's, so only the file counts.
				e.Origin = OriginDefault
				if o, ok := c.Origins[KBOriginKey(name, key)]; ok {
					e.Origin = o
				}
			}
			section.Entries = append(section.Entries, e)
		}
		// The machine's side of the KB (remote, name), then the KB's own keys,
		// which the view keeps in the "kbs[]." form (D746).
		for _, k := range Schema.Keys {
			if key, ok := strings.CutPrefix(k.Path, "kbs[]."); ok {
				add(k, key)
			}
		}
		for _, k := range KBKeys {
			key := k.Path
			if key == "branch" {
				continue // not in the view before D906 either: it is the remote's to say
			}
			if key == "depends_on" || key == "contains" || key == "remote_path_prefixes" {
				continue // read from the default branch on demand, never a resolved KBSpec value
			}
			k.Path = "kbs[]." + key
			add(k, key)
		}
		v.KBs = append(v.KBs, section)
	}
	return v
}

func (c *Config) entry(k settingschema.Key, originKey string, val any, set bool) Entry {
	e := Entry{Key: k.Path, Value: val, Origin: c.OriginOf(originKey), Description: k.Description,
		Default: k.Default, Type: k.Type, Values: k.Values, Env: k.Env, Flag: k.Flag, Restart: k.Restart, Secret: k.Secret}
	if k.Secret {
		e.Value = SecretUnset
		if set {
			e.Value = SecretSet
		}
	}
	return e
}

// kbFields is the KB entry as its YAML keys: only the keys it sets.
func kbFields(s KBSpec) map[string]any {
	out := map[string]any{}
	b, err := yaml.Marshal(s)
	if err != nil {
		return out
	}
	_ = yaml.Unmarshal(b, &out)
	return out
}

// serverValue is the effective value of a server-level key and whether it is
// non-empty (what "(set)" means for a secret). TestServerValueCoversSchema
// keeps it in step with Schema.
func (c *Config) serverValue(path string) (any, bool) {
	str := func(s string) (any, bool) { return s, s != "" }
	switch path {
	case "http":
		return str(c.HTTP)
	case "data":
		return str(c.Data)
	case "credentials_dir":
		return str(c.CredentialsDir)
	case "update_check":
		return c.UpdateCheck, true
	case "maintenance.auto_repair":
		return c.Maintenance.AutoRepair, true
	case "auth.mode":
		return str(c.Auth.Mode)
	case "auth.reload_interval":
		return c.Auth.ReloadInterval.String(), true
	case "auth.rate_limit":
		return !c.Auth.RateLimit.Off, true
	case "auth.rate_limit.failures":
		return c.Auth.RateLimit.Failures, !c.Auth.RateLimit.Off
	case "auth.rate_limit.window":
		return c.Auth.RateLimit.Window.String(), !c.Auth.RateLimit.Off
	case "auth.rate_limit.shared_addresses":
		return c.Auth.RateLimit.SharedAddresses, len(c.Auth.RateLimit.SharedAddresses) > 0
	case "auth.tokens":
		return len(c.Auth.Tokens), len(c.Auth.Tokens) > 0
	case "auth.resource_metadata":
		return c.Auth.ResourceMetadata != nil, c.Auth.ResourceMetadata != nil
	case "auth.resource_metadata.public_url", "auth.resource_metadata.authorization_servers", "auth.resource_metadata.scopes_supported":
		rm := c.Auth.ResourceMetadata
		if rm == nil {
			return nil, false
		}
		switch path {
		case "auth.resource_metadata.public_url":
			return str(rm.PublicURL)
		case "auth.resource_metadata.authorization_servers":
			return rm.AuthorizationServers, len(rm.AuthorizationServers) > 0
		}
		return rm.ScopesSupported, len(rm.ScopesSupported) > 0
	case "auth.proxy_identity":
		return c.Auth.ProxyIdentity != nil, c.Auth.ProxyIdentity != nil
	case "auth.proxy_identity.trusted_addresses", "auth.proxy_identity.user_header", "auth.proxy_identity.groups_header",
		"auth.proxy_identity.groups_separator", "auth.proxy_identity.group_roles", "auth.proxy_identity.require_user",
		"auth.proxy_identity.group_grants", "auth.proxy_identity.group_grants.prefix":
		pi := c.Auth.ProxyIdentity
		if pi == nil {
			return nil, false
		}
		switch path {
		case "auth.proxy_identity.trusted_addresses":
			return pi.TrustedAddresses, len(pi.TrustedAddresses) > 0
		case "auth.proxy_identity.user_header":
			return str(pi.UserHeader)
		case "auth.proxy_identity.groups_header":
			return str(pi.GroupsHeader)
		case "auth.proxy_identity.groups_separator":
			return str(pi.GroupsSeparator)
		case "auth.proxy_identity.require_user":
			return pi.RequiresUser(), pi.RequireUser != nil
		case "auth.proxy_identity.group_grants":
			return pi.GroupGrants != nil, pi.GroupGrants != nil
		case "auth.proxy_identity.group_grants.prefix":
			if pi.GroupGrants == nil {
				return nil, false
			}
			return str(pi.GroupGrants.Prefix)
		}
		return pi.GroupRoles, len(pi.GroupRoles) > 0
	case "auth.roles":
		names := []string{}
		for _, r := range c.Auth.Roles {
			names = append(names, r.Name)
		}
		return names, len(names) > 0
	case "kbs":
		names := []string{}
		for _, s := range c.KBs {
			names = append(names, s.MountName())
		}
		return names, len(names) > 0
	case "components":
		names := []string{}
		for _, s := range c.Components {
			names = append(names, s.Name)
		}
		return names, len(names) > 0
	case "registry.kb":
		return str(c.Registry.KB)
	case "registry.interval":
		return cmp.Or(c.Registry.Interval, DefaultRegistryInterval).String(), true
	case "registry.remotes":
		shown := []string{} // a prefix may carry a token as its user name
		for _, r := range c.Registry.Remotes {
			shown = append(shown, gitx.RedactRemoteURL(r))
		}
		return shown, len(shown) > 0
	case "hooks":
		names := []string{}
		for _, h := range c.Hooks {
			names = append(names, h.Name)
		}
		return names, len(names) > 0
	case "plugins_dir":
		return str(c.PluginsDir)
	case "plugins":
		names := []string{}
		for n := range c.Plugins {
			names = append(names, n)
		}
		sort.Strings(names)
		return names, len(names) > 0
	case "git.identities":
		return c.GitIdentities, len(c.GitIdentities) > 0
	case "git.identities_only":
		return c.GitIdentitiesOnly, true
	case "audit.log":
		return str(c.Audit.Log)
	case "audit.mode":
		return str(c.Audit.Mode)
	case "audit.max_segment_bytes":
		return c.Audit.MaxSegmentBytes, true
	case "audit.archive_dir":
		return str(c.Audit.ArchiveDir)
	case "audit.retention_days":
		return c.Audit.RetentionDays, true
	case "web.enabled":
		return c.Web.Enabled, true
	case "feedback.destination":
		if c.Feedback.Destination == "" {
			return "github", true
		}
		return c.Feedback.Destination, true
	case "tls.enabled":
		return c.TLS.Enabled, true
	case "tls.health_addr":
		return str(c.TLS.HealthAddr)
	case "tls.hsts_max_age":
		return c.TLS.HSTSMaxAge.String(), true
	case "tls.reload_interval":
		return c.TLS.ReloadInterval.String(), true
	case "api.enabled":
		return c.API.Enabled, true
	case "api.cors_origins":
		return c.API.CORSOrigins, len(c.API.CORSOrigins) > 0
	case "api.max_streams_per_token":
		return c.API.MaxStreamsPerToken, true
	case "api.max_streams":
		return c.API.MaxStreams, true
	}
	return fmt.Sprintf("unknown key %s", path), false
}

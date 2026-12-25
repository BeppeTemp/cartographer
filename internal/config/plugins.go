package config

import (
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"gopkg.in/yaml.v3"
)

// PluginPin is one `plugins:` entry: the tree digest the operator approved, the
// server's only consent to run a plugin's server side (no client approval
// exists here). Settings are scalars; the use site types them by the manifest.
type PluginPin struct {
	Digest   string
	Enabled  bool
	Settings map[string]any
	// The keys below exist only for a plugin whose server side has server.star,
	// and only while the build offers the server scripts family (they are an
	// unknown key before). KBs are the mounted KBs the plugin's tools are served
	// on; AllowHosts and AllowPrivateHosts widen what the manifest declared
	// (operator_hosts, net_private) and never beyond it; AllowInsecureHTTP lets
	// a script call http hosts its effective net list already allows;
	// CallTimeout is zero for the default.
	KBs               []string
	AllowHosts        []string
	AllowPrivateHosts []string
	AllowInsecureHTTP bool
	CallTimeout       time.Duration
	// AtlasPage is the operator's consent to serve the page/ of the plugin's
	// atlas side in the Atlas: without it the page is never served, whatever
	// the approved digest holds (a page is code that runs in the browser).
	AtlasPage bool
	// Line is the line of the entry in the file, for a refusal at start.
	Line int
}

// rawPluginPin mirrors one `plugins.<name>` entry. Enabled is a pointer: absent
// means true.
type rawPluginPin struct {
	Digest   string         `yaml:"digest"`
	Enabled  *bool          `yaml:"enabled"`
	Settings map[string]any `yaml:"settings"`

	KBs               []string `yaml:"kbs"`
	AllowHosts        []string `yaml:"allow_hosts"`
	AllowPrivateHosts []string `yaml:"allow_private_hosts"`
	AllowInsecureHTTP bool     `yaml:"allow_insecure_http"`
	CallTimeout       string   `yaml:"call_timeout"`

	AtlasPage bool `yaml:"atlas_page"`
}

// pluginPinKeys are the keys of an entry; any other is refused, because a
// misspelled `digest` would otherwise pin nothing.
var pluginPinKeys = map[string]bool{"digest": true, "enabled": true, "settings": true, "atlas_page": true}

// serverPinKeys are the keys that exist only with the server scripts family:
// without it they are as unknown as a misspelling.
var serverPinKeys = map[string]bool{"kbs": true, "allow_hosts": true, "allow_private_hosts": true, "allow_insecure_http": true, "call_timeout": true}

// The bounds of call_timeout and of allow_private_hosts.
const (
	minCallTimeout  = time.Second
	maxCallTimeout  = 5 * time.Minute
	maxPrivateHosts = 16
)

// PluginPins is Plugins as the pins core.LoadPinned takes.
func (c *Config) PluginPins() map[string]core.Pin {
	out := make(map[string]core.Pin, len(c.Plugins))
	for n, p := range c.Plugins {
		out[n] = core.Pin{Enabled: p.Enabled, Digest: p.Digest}
	}
	return out
}

// checkPluginKeys refuses an unknown key under a plugins: entry (the map keys
// are plugin names, so the generic struct check does not apply).
func checkPluginKeys(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	keys, vals := mappingPairs(root)
	for i, k := range keys {
		if k.Value != "plugins" || vals[i].Kind != yaml.MappingNode {
			continue
		}
		nameKeys, entries := mappingPairs(vals[i])
		for j, nk := range nameKeys {
			if entries[j].Kind != yaml.MappingNode {
				return fmt.Errorf("plugins.%s (line %d): must be a mapping with digest", nk.Value, nk.Line)
			}
			ks, _ := mappingPairs(entries[j])
			for _, ek := range ks {
				if !pluginPinKeys[ek.Value] && !serverPinKeys[ek.Value] {
					return fmt.Errorf("unknown key %q under plugins.%s (line %d, column %d)", ek.Value, nk.Value, ek.Line, ek.Column)
				}
			}
		}
	}
	return nil
}

// pluginPins validates plugins_dir and plugins as far as the file alone allows
// (the tree is checked at start by core.LoadPinned, which refuses a digest
// that does not match). Fail closed: a malformed pin stops the load.
func pluginPins(dir string, raw map[string]rawPluginPin) (map[string]PluginPin, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if dir == "" {
		return nil, fmt.Errorf("plugins_dir: required when plugins is set: the read-only store the pinned trees are read from")
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("plugins_dir %q: must be an absolute path (a server has no config-relative root)", dir)
	}
	names := make([]string, 0, len(raw))
	for n := range raw {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make(map[string]PluginPin, len(raw))
	for _, n := range names {
		r := raw[n]
		pin := PluginPin{Digest: r.Digest, Enabled: r.Enabled == nil || *r.Enabled, Settings: r.Settings, AtlasPage: r.AtlasPage}
		if err := core.CheckPin(n, core.Pin{Digest: pin.Digest}); err != nil {
			return nil, fmt.Errorf("plugins.%s: %w", n, err)
		}
		for k, v := range pin.Settings {
			switch v.(type) {
			case string, bool, int, int64, uint64, float64:
			default:
				return nil, fmt.Errorf("plugins.%s.settings.%s: must be a scalar (string, number or boolean)", n, k)
			}
		}
		if err := serverPinFields(n, r, &pin); err != nil {
			return nil, err
		}
		out[n] = pin
	}
	return out, nil
}

// serverPinFields shape-checks the five server keys of an entry and copies them
// into the pin; what depends on the manifest is judged at start.
func serverPinFields(n string, r rawPluginPin, pin *PluginPin) error {
	if r.KBs != nil {
		if len(r.KBs) == 0 {
			return fmt.Errorf("plugins.%s.kbs: lists no KB", n)
		}
		seen := map[string]bool{}
		for _, k := range r.KBs {
			switch {
			case k == "":
				return fmt.Errorf("plugins.%s.kbs: an empty KB name", n)
			case seen[k]:
				return fmt.Errorf("plugins.%s.kbs: %q is listed twice", n, k)
			}
			seen[k] = true
		}
		pin.KBs = r.KBs
	}
	seen := map[string]bool{}
	for _, h := range r.AllowHosts {
		if why := core.HostProblem(h); why != "" {
			return fmt.Errorf("plugins.%s.allow_hosts: %q %s", n, h, why)
		}
		if seen[h] {
			return fmt.Errorf("plugins.%s.allow_hosts: %q is listed twice", n, h)
		}
		seen[h] = true
	}
	pin.AllowHosts = r.AllowHosts
	if len(r.AllowPrivateHosts) > maxPrivateHosts {
		return fmt.Errorf("plugins.%s.allow_private_hosts: %d hosts, at most %d", n, len(r.AllowPrivateHosts), maxPrivateHosts)
	}
	seen = map[string]bool{}
	for _, h := range r.AllowPrivateHosts {
		if why := core.PrivateHostProblem(h); why != "" {
			return fmt.Errorf("plugins.%s.allow_private_hosts: %q %s", n, h, why)
		}
		if seen[h] {
			return fmt.Errorf("plugins.%s.allow_private_hosts: %q is listed twice", n, h)
		}
		seen[h] = true
	}
	pin.AllowPrivateHosts = r.AllowPrivateHosts
	pin.AllowInsecureHTTP = r.AllowInsecureHTTP
	if r.CallTimeout != "" {
		d, err := time.ParseDuration(r.CallTimeout)
		if err != nil {
			return fmt.Errorf("plugins.%s.call_timeout: %q is not a duration such as 30s", n, r.CallTimeout)
		}
		if d < minCallTimeout || d > maxCallTimeout {
			return fmt.Errorf("plugins.%s.call_timeout: %s is outside %s to %s", n, d, minCallTimeout, maxCallTimeout)
		}
		pin.CallTimeout = d
	}
	return nil
}

// UnmountedPluginKBs lists the pins whose kbs name a KB that is not mounted,
// one line each, sorted by plugin, in two lists. The mount names are known only
// after the bootstrap (as for UnmountedComponentKBs), so the server calls it
// before it serves. A name that is no KB of the server (neither mounted nor
// skipped) is unknown and stops the start: a mistyped KB would be served
// nothing in silence. A name that is a configured KB the bootstrap skipped (a
// clone that failed and is retried) is pending: a restart must not loop on it,
// so the server warns, and the tools are served once the KB mounts. With live
// true (a server with a registry, which mounts KBs after the start) a name the
// server does not know may still appear: it is pending too, never unknown.
func UnmountedPluginKBs(pins map[string]PluginPin, mounted, skipped []string, live bool) (unknown, pending []string) {
	have := make(map[string]bool, len(mounted))
	for _, m := range mounted {
		have[m] = true
	}
	skip := make(map[string]bool, len(skipped))
	for _, m := range skipped {
		skip[m] = true
	}
	names := make([]string, 0, len(pins))
	for n := range pins {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := pins[n]
		if !p.Enabled {
			continue
		}
		for _, k := range p.KBs {
			switch {
			case have[k]:
			case skip[k]:
				pending = append(pending, fmt.Sprintf("plugins.%s.kbs (line %d): names %q, a KB that is skipped at start; its tools are served once it mounts", n, p.Line, k))
			default:
				line := fmt.Sprintf("plugins.%s.kbs (line %d): names %q, which is not a mounted KB", n, p.Line, k)
				if live {
					pending = append(pending, line)
				} else {
					unknown = append(unknown, line)
				}
			}
		}
	}
	return unknown, pending
}

// pluginLines is the line of every plugins.<name> key in the file.
func pluginLines(data []byte) map[string]int {
	out := map[string]int{}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return out
	}
	keys, vals := mappingPairs(doc.Content[0])
	for i, k := range keys {
		if k.Value == "plugins" && vals[i].Kind == yaml.MappingNode {
			names, _ := mappingPairs(vals[i])
			for _, n := range names {
				out[n.Value] = n.Line
			}
		}
	}
	return out
}

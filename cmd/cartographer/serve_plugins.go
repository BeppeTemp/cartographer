package main

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"

	_ "github.com/BeppeTemp/cartographer/internal/atlasext" // registers the views/, apps/ and page/ points of the atlas side
	"github.com/BeppeTemp/cartographer/internal/branding"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/pluginserver" // also registers the roles/, presets/ and personal_data/ families
)

// serverPresets are the presets of the pinned plugins, set once at start before
// any KB is mounted and handed to preset_list (a server's data, not a KB's).
var serverPresets []mcpserver.PresetEntry

// serverBranding is the branding of the pinned plugins, nil without one, set
// once at start. The Atlas mount reads it.
var serverBranding *branding.Active

// logServerBranding says the branding in one line, and that a disabled Atlas
// ignores it.
func logServerBranding(b *branding.Active, webEnabled bool) {
	if b == nil {
		return
	}
	var has []string
	if b.Meta.LogoLight != "" {
		has = append(has, "logo")
	}
	log.Printf("branding from plugin %s: %s", b.Plugin, strings.Join(has, ", "))
	if !webEnabled {
		log.Printf("branding: web.enabled is false, the branding is checked and not served")
	}
}

// presetEntries lists the presets of the plugins as preset_list returns them.
func presetEntries(plugins []*core.Plugin) []mcpserver.PresetEntry {
	var out []mcpserver.PresetEntry
	for _, p := range plugins {
		for _, c := range p.Contributions["presets"] {
			e := mcpserver.PresetEntry{ID: p.Manifest.Name + "/" + c.Name, PluginVersion: p.Manifest.Version, Description: c.Preset.Description, Kind: c.Preset.Kind, Create: c.Preset.Create, Templates: []mcpserver.PresetTemplate{}, Dashboards: []mcpserver.PresetDashboard{}}
			for _, t := range c.Preset.Templates {
				e.Templates = append(e.Templates, mcpserver.PresetTemplate{Slug: t.Slug, Path: "templates/" + t.Slug + ".md", Content: string(t.Content)})
			}
			for _, d := range c.Preset.Dashboards {
				// The loader validated the file (ValidateDashboard), so a failure here is a
				// build defect; the entry then lists no ops rather than a half recipe.
				title, desc, ops, err := kb.DashboardFileOps(d.Content)
				pd := mcpserver.PresetDashboard{Name: d.Name, Path: "dashboards/" + d.Name + ".yaml", Title: title, Description: desc}
				if err == nil {
					pd.Ops, _ = json.Marshal(ops)
				}
				e.Dashboards = append(e.Dashboards, pd)
			}
			out = append(out, e)
		}
	}
	return out
}

// installPersonalData hands the personal_data patterns of the pinned plugins to
// the lint, once at start before any KB is mounted. A pin is the server's, so
// they apply to every KB of this server and not to `cartographer lint` run
// without the server config.
func installPersonalData(plugins []*core.Plugin) error {
	extras, err := pluginserver.Extras(plugins)
	if err != nil {
		return err
	}
	lint.SetExtraPersonalData(extras)
	return nil
}

// atlasPlugins are the pinned plugins that have an atlas side, set once at
// start and handed to the Atlas (MultiKBServer.SetAtlasPlugins).
var atlasPlugins []*core.Plugin

// atlasPages are the pages of the atlas plugins whose pin says atlas_page:
// true, set once at start (MultiKBServer.SetPluginPages).
var atlasPages []*mcpserver.PluginPage

// pinnedPages are the pages the Atlas serves. A page is code, so the approved
// digest is not enough: the pin must also say atlas_page: true, and a pin that
// says it of a plugin without a page stops the start (a typo, or the wrong
// plugin). A page without the key is reported and not served.
func pinnedPages(cfg *config.Config, plugins []*core.Plugin) ([]*mcpserver.PluginPage, error) {
	has := map[string]*mcpserver.PluginPage{}
	for _, p := range plugins {
		if pg := mcpserver.NewPluginPage(p); pg != nil {
			has[p.Manifest.Name] = pg
		}
	}
	var out []*mcpserver.PluginPage
	for _, name := range slices.Sorted(maps.Keys(cfg.Plugins)) {
		pin, pg := cfg.Plugins[name], has[name]
		switch {
		case !pin.Enabled:
			// A disabled pin is not loaded: its atlas_page is moot, and disabling stays a safe off switch.
		case pin.AtlasPage && pg == nil:
			return nil, fmt.Errorf("plugins.%s.atlas_page: the plugin has no page/ on its atlas side", name)
		case pg != nil && !pin.AtlasPage:
			log.Printf("plugin %s: its Atlas page is not served (plugins.%s.atlas_page is not true)", name, name)
		case pg != nil:
			out = append(out, pg)
		}
	}
	return out, nil
}

// loadPinnedPlugins opens the plugins pinned in the server config through the
// read-only store at plugins_dir, once per side the Meridian serves: server
// (roles, presets) and atlas (views, apps). The digest in the config is the
// only consent: a tree that differs, a missing plugin, one with neither side or
// one this build cannot load makes the start fail, naming the plugin (never
// "loaded with a warning"). A pin needs one of the two sides, not both. It runs
// once at start and not on the auth reload: changing a pin takes a restart.
func loadPinnedPlugins(cfg *config.Config) (server, atlas []*core.Plugin, err error) {
	if len(cfg.Plugins) == 0 {
		return nil, nil, nil
	}
	pins := cfg.PluginPins()
	server, sp := core.LoadPinned(cfg.PluginsDir, pins, core.SideServer, core.Options{RunningVersion: version, Side: core.SideServer, CheckScripts: checkScripts})
	atlas, ap := core.LoadPinned(cfg.PluginsDir, pins, core.SideAtlas, core.Options{RunningVersion: version, Side: core.SideAtlas})
	// "no <side> side" is LoadPinned's reason for a plugin that simply has no
	// such side; it is a problem only when the plugin has neither.
	noSide := func(side core.Side) string { return fmt.Sprintf("no %s side", side) }
	atlasReason := map[string]string{}
	for _, p := range ap {
		atlasReason[p.Name] = p.Reason
	}
	var probs []core.PinProblem
	seen := map[string]bool{}
	for _, p := range sp {
		if p.Reason == noSide(core.SideServer) {
			r, failed := atlasReason[p.Name]
			if !failed {
				continue // atlas only, and it loaded
			}
			if r == noSide(core.SideAtlas) {
				p.Reason = "neither a server nor an atlas side"
			} else {
				p.Reason = r
			}
		}
		seen[p.Name] = true
		probs = append(probs, p)
	}
	for _, p := range ap {
		if p.Reason != noSide(core.SideAtlas) && !seen[p.Name] {
			probs = append(probs, p)
		}
	}
	if len(probs) > 0 {
		sort.SliceStable(probs, func(i, j int) bool { return probs[i].Name < probs[j].Name })
		p := probs[0]
		err := fmt.Errorf("config: plugins.%s (line %d, plugins_dir %s): %s", p.Name, cfg.Plugins[p.Name].Line, cfg.PluginsDir, p.Reason)
		if len(probs) > 1 {
			err = fmt.Errorf("%w (and %d more)", err, len(probs)-1)
		}
		return nil, nil, err
	}
	if err := checkServerPins(cfg, server); err != nil {
		return nil, nil, err
	}
	return server, atlas, nil
}

// hasServerScript reports whether a loaded plugin's server side runs a script:
// the side loads here and the tree holds server.star.
func hasServerScript(p *core.Plugin) bool {
	if p.Unsupported[core.SideServer] != "" {
		return false
	}
	for _, f := range p.Files {
		if f.Path == core.ServerScript {
			return true
		}
	}
	return false
}

// checkServerPins judges each pin of the server scripts keys against the tree
// the digest approved: the operator can only narrow what the manifest declared,
// and a misconfigured pin stops the start naming the key path, in the shape of
// the other pin refusals. The first problem by plugin name is returned.
func checkServerPins(cfg *config.Config, plugins []*core.Plugin) error {
	sorted := append([]*core.Plugin(nil), plugins...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Manifest.Name < sorted[j].Manifest.Name })
	for _, p := range sorted {
		name := p.Manifest.Name
		pin := cfg.Plugins[name]
		if why := serverPinProblem(cfg, p, pin); why != "" {
			return fmt.Errorf("config: plugins.%s (line %d, plugins_dir %s): %s", name, pin.Line, cfg.PluginsDir, why)
		}
	}
	return nil
}

func serverPinProblem(cfg *config.Config, p *core.Plugin, pin config.PluginPin) string {
	script := hasServerScript(p)
	perms := p.Manifest.Components[core.SideServer].Permissions
	switch {
	case script && pin.KBs == nil:
		return "kbs: required, the mounted KBs the server script's tools are served on"
	case !script && pin.KBs != nil:
		return "kbs: this plugin has no server.star, so it serves no tool"
	case !script && pin.AllowInsecureHTTP:
		return "allow_insecure_http: this plugin has no server.star"
	case !script && pin.CallTimeout != 0:
		return "call_timeout: this plugin has no server.star"
	case len(pin.AllowHosts) > 0 && !perms.OperatorHostsOn():
		return "allow_hosts: the plugin's server side does not declare operator_hosts: true"
	}
	for _, h := range pin.AllowPrivateHosts {
		if perms == nil || !slices.Contains(perms.NetPrivate, h) {
			return fmt.Sprintf("allow_private_hosts: %q is not listed under net_private in the plugin's server side", h)
		}
	}
	if !script || perms == nil {
		return ""
	}
	for _, e := range perms.Env {
		switch {
		case strings.HasPrefix(e, "CARTOGRAPHER_"):
			return fmt.Sprintf("permissions.env: %q is a Cartographer variable and holds a token", e)
		case slices.Contains(cfg.ReferencedEnv, e):
			return fmt.Sprintf("permissions.env: %q is referenced by the server config as ${%s} and holds a token", e, e)
		}
	}
	return ""
}

// logServerPlugins says one line per active plugin; one with server script
// tools also says how many and on which KBs they are served.
func logServerPlugins(plugins []*core.Plugin, tools []servedPluginTool) {
	for _, p := range plugins {
		roles, presets := len(p.Contributions["roles"]), len(p.Contributions["presets"])
		d := p.Digest
		if len(d) > 12 {
			d = d[:12]
		}
		line := fmt.Sprintf("plugin %s %s %s: roles %d, presets %d", p.Manifest.Name, p.Manifest.Version, d, roles, presets)
		if n := len(p.Contributions["personal_data"]); n > 0 {
			line += fmt.Sprintf(", personal data %d", n)
		}
		n, kbs := 0, []string(nil)
		for _, t := range tools {
			if t.tool.Plugin == p.Manifest.Name {
				n, kbs = n+1, t.kbs
			}
		}
		if n > 0 {
			line += fmt.Sprintf(", tools %d on %s", n, strings.Join(kbs, ", "))
		}
		if x := serverExportCount(p); x > 0 {
			line += fmt.Sprintf(", exports %d", x)
		}
		if points := p.Manifest.Components[core.SideServer].Hooks; points != nil {
			line += ", hooks " + strings.Join(points, ", ")
		}
		log.Print(line)
	}
}

// serverExportCount is how many exports a plugin's server script registers.
func serverExportCount(p *core.Plugin) int {
	if !hasServerScript(p) {
		return 0
	}
	prog, err := pluginserver.LoadScript(p.Files)
	if err != nil || prog == nil {
		return 0
	}
	return len(prog.Exports())
}

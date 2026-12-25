package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

const pinScriptHeader = "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n    sdk: {scripts: 1}\n    permissions:\n"

// pinPlugin vendors a server script plugin whose server permissions are the
// given YAML lines (indented under permissions:) and returns a config whose
// pin the caller shapes.
func pinPlugin(t *testing.T, perms string, withScript bool, pin config.PluginPin) *config.Config {
	t.Helper()
	old := version
	version = "0.29.0"
	t.Cleanup(func() { version = old })
	manifest := pinScriptHeader + perms
	files := []core.TreeFile{{Path: core.ManifestFile, Content: []byte(manifest)}}
	if withScript {
		files = append(files, core.TreeFile{Path: core.ServerScript, Content: []byte(serverScriptTools)})
	} else {
		files[0].Content = []byte(strings.Replace(strings.Split(manifest, "    permissions:")[0], "sdk: {scripts: 1}", "sdk: {roles: 1}", 1))
		files = append(files, core.TreeFile{Path: "roles/r.yaml", Content: []byte("description: R.\nrules:\n  - access: r\n")})
	}
	root, digest := vendorTree(t, files)
	pin.Digest, pin.Enabled, pin.Line = digest, true, 9
	return &config.Config{PluginsDir: root, Plugins: map[string]config.PluginPin{"acme-svc": pin}}
}

func wantStartRefusal(t *testing.T, cfg *config.Config, want ...string) {
	t.Helper()
	_, _, err := loadPinnedPlugins(cfg)
	if err == nil {
		t.Fatalf("the start was not refused, want %q", want)
	}
	for _, w := range append(want, "plugins.acme-svc") {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("err = %v, want %q", err, w)
		}
	}
}

// AC-PSS-7: a pin without kbs on a plugin that has server.star stops the start
// naming plugins.<name>.kbs; kbs on a data-only plugin is refused.
func TestPinKBsAreRequiredForAServerScript(t *testing.T) {
	wantStartRefusal(t, pinPlugin(t, "      kb: read\n", true, config.PluginPin{}), "plugins.acme-svc (line 9", "kbs: required")
	cfg := pinPlugin(t, "      kb: read\n", true, config.PluginPin{KBs: []string{"docs"}})
	if got, _, err := loadPinnedPlugins(cfg); err != nil || len(got) != 1 {
		t.Fatalf("a pin with kbs loads: %v %v", got, err)
	}
	wantStartRefusal(t, pinPlugin(t, "", false, config.PluginPin{KBs: []string{"docs"}}), "kbs: this plugin has no server.star")
	wantStartRefusal(t, pinPlugin(t, "", false, config.PluginPin{AllowInsecureHTTP: true}), "allow_insecure_http")
	wantStartRefusal(t, pinPlugin(t, "", false, config.PluginPin{CallTimeout: time.Second}), "call_timeout")
}

// AC-PSS-8: allow_hosts without operator_hosts in the manifest, and an
// allow_private_hosts host the manifest does not list under net_private, stop the start.
func TestPinWideningNeverExceedsTheManifest(t *testing.T) {
	kbs := []string{"docs"}
	wantStartRefusal(t, pinPlugin(t, "      net: [api.example.org]\n", true, config.PluginPin{KBs: kbs, AllowHosts: []string{"x.example.org"}}), "allow_hosts", "operator_hosts")
	wantStartRefusal(t, pinPlugin(t, "      net: [api.example.org]\n", true, config.PluginPin{KBs: kbs, AllowPrivateHosts: []string{"db.example.org"}}), "allow_private_hosts", "net_private")
	ok := pinPlugin(t, "      net: [api.example.org, db.example.org]\n      net_private: [db.example.org]\n      operator_hosts: true\n", true,
		config.PluginPin{KBs: kbs, AllowHosts: []string{"x.example.org"}, AllowPrivateHosts: []string{"db.example.org"}})
	if _, _, err := loadPinnedPlugins(ok); err != nil {
		t.Fatalf("a widening the manifest allows loads: %v", err)
	}
}

// AC-PSS-9: an env name with the CARTOGRAPHER_ prefix, and one the config
// references as ${NAME}, each stop the start. The manifest check refuses the
// prefix first in a real tree, so that case judges a loaded plugin directly.
func TestPinRefusesEnvNamesThatHoldTokens(t *testing.T) {
	t.Setenv("ACME_TOKEN", "secret")
	cfg, err := config.Load(writeTree(t, map[string]string{"c.yaml": "auth:\n  tokens:\n    - token: ${ACME_TOKEN}\n      id: ci\n"}) + "/c.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.PluginsDir = "/store"
	cfg.Plugins = map[string]config.PluginPin{"acme-svc": {KBs: []string{"docs"}, Line: 3}}
	plugin := func(env ...string) *core.Plugin {
		return &core.Plugin{
			Manifest: core.Manifest{Name: "acme-svc", Components: map[core.Side]core.Component{core.SideServer: {Permissions: &core.Permissions{Env: env}}}},
			Files:    []core.TreeFile{{Path: core.ServerScript}},
		}
	}
	for _, name := range []string{"CARTOGRAPHER_TOKEN", "ACME_TOKEN"} {
		err := checkServerPins(cfg, []*core.Plugin{plugin(name)})
		if err == nil || !strings.Contains(err.Error(), "plugins.acme-svc (line 3") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := checkServerPins(cfg, []*core.Plugin{plugin("ACME_REGION")}); err != nil {
		t.Errorf("an ordinary name is fine: %v", err)
	}
}

// AC-PSS-10: a kbs name that is no mounted KB is found before the KBs are
// served; serve.go stops the start on the lines.
func TestPinKBsMustBeMounted(t *testing.T) {
	cfg := pinPlugin(t, "      kb: read\n", true, config.PluginPin{KBs: []string{"docs", "nope"}})
	lines, _ := config.UnmountedPluginKBs(cfg.Plugins, []string{"docs"}, nil, false)
	if len(lines) != 1 || !strings.Contains(lines[0], `plugins.acme-svc.kbs (line 9): names "nope"`) {
		t.Fatalf("%q", lines)
	}
}

// AC-PSS-11: `plugin vendor` of a server script plugin prints the kbs line and
// only the widening keys its manifest allows.
func TestVendorPrintsTheServerPinKeys(t *testing.T) {
	pluginFixture(t)
	vendor := func(perms string) string {
		src := writeTree(t, map[string]string{"cartographer-plugin.yaml": pinScriptHeader + perms, "server.star": serverScriptTools})
		code, out := runPlugin(t, "vendor", src, "--to", filepath.Join(t.TempDir(), "store"))
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		return out
	}
	plain := vendor("      kb: read\n")
	if !strings.Contains(plain, "    kbs: [<kb names>]") || strings.Contains(plain, "allow_hosts") || strings.Contains(plain, "allow_private_hosts") {
		t.Errorf("plain:\n%s", plain)
	}
	wide := vendor("      net: [db.example.org]\n      net_private: [db.example.org]\n      operator_hosts: true\n")
	for _, w := range []string{"    kbs: [<kb names>]", "# allow_hosts:", `# allow_private_hosts: ["db.example.org"]`} {
		if !strings.Contains(wide, w) {
			t.Errorf("wide lacks %q:\n%s", w, wide)
		}
	}
}

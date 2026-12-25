package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

var exampleHooksPlugin = filepath.Join("..", "..", "examples", "plugin-hooks", "plugin")

// AC-manifest-hooks-9
// The example hook plugin (examples/plugin-hooks) is the minimal plugin a hook
// needs: pinned, it loads as a server plugin and its two hooks build. The same
// plugin with an atlas side only loads, but serves no hook: the start stops
// naming the hook, because buildServerHooks approves server plugins only.
func TestExampleHooksPluginServesItsHooks(t *testing.T) {
	old := version
	version = "0.34.0"
	t.Cleanup(func() { version = old })
	files, err := core.ReadFolder(exampleHooksPlugin)
	if err != nil {
		t.Fatal(err)
	}
	tree := files
	if p, probs := core.ReadTree(tree, core.Options{RunningVersion: version}); len(probs) != 0 || len(p.Unknown) != 0 || len(tree) != 1 {
		t.Fatalf("the plugin folder holds its manifest only, with no problem: %v %v %d files", probs, p.Unknown, len(tree))
	}
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "example-governance.token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgFor := func(root, digest string) *config.Config {
		return &config.Config{PluginsDir: root, CredentialsDir: creds,
			Plugins: map[string]config.PluginPin{"example-governance": {Digest: digest, Enabled: true}},
			Hooks: []hooks.Hook{
				{Name: "example-governance/siem", Point: hooks.PointAuditSink, Plugin: "example-governance", URL: "http://127.0.0.1:8090/audit", Credential: "example-governance.token", FailurePolicy: hooks.FailOpen},
				{Name: "example-governance/vault", Point: hooks.PointSecretResolver, Plugin: "example-governance", URL: "http://127.0.0.1:8090/secret", Credential: "example-governance.token", FailurePolicy: hooks.FailClosed},
			}}
	}

	root, digest := vendorTreeAt(t, tree, version)
	cfg := cfgFor(root, digest)
	server, _, err := loadPinnedPlugins(cfg)
	if err != nil || len(server) != 1 {
		t.Fatalf("the example must load as a server plugin: %v %v", server, err)
	}
	reg, err := buildServerHooks(cfg, server)
	if err != nil || reg.Len() != 2 {
		t.Fatalf("its two hooks must build: %v", err)
	}

	atlasOnly := strings.Replace(string(tree[0].Content), "  server:\n    hooks: [audit_sink, secret_resolver]", "  atlas: {}", 1)
	if !strings.Contains(atlasOnly, "  atlas: {}") {
		t.Fatal("the manifest's server lines were not replaced")
	}
	root, digest = vendorTreeAt(t, []core.TreeFile{{Path: core.ManifestFile, Content: []byte(atlasOnly)}}, version)
	cfg = cfgFor(root, digest)
	server, atlas, err := loadPinnedPlugins(cfg)
	if err != nil || len(server) != 0 || len(atlas) != 1 {
		t.Fatalf("an atlas-only pin loads on the atlas side only: server %v atlas %v err %v", server, atlas, err)
	}
	if _, err := buildServerHooks(cfg, server); err == nil || !strings.Contains(err.Error(), `plugin "example-governance" is not an approved plugin that serves audit_sink`) {
		t.Errorf("an atlas-only plugin must not serve a hook: %v", err)
	}
}

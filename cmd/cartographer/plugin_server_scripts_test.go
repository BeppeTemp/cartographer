package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// The server scripts family is built but not offered yet
// (core.ServerScriptsFamily): these tests switch it on for this package.
func init() { core.RegisterFamily(core.ServerScriptsFamily) }

const serverScriptManifest = "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n    sdk: {scripts: 1}\n    permissions: {kb: read}\n"

const serverScriptTools = "def lookup(args):\n    return {}\n\ndef note(args):\n    return {}\n\ntool(\"lookup\", lookup, \"Look a term up.\")\ntool(\"note\", note, \"Write a note.\", writes=True)\n"

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// AC-plugin-services-1: a server side that declares scripts and carries a
// loading server.star validates, and `plugin validate` lists its tools under
// the served names, in text and in JSON.
func TestPluginValidateListsServerTools(t *testing.T) {
	pluginFixture(t)
	dir := writeTree(t, map[string]string{"cartographer-plugin.yaml": serverScriptManifest, "server.star": serverScriptTools})

	code, out := runPlugin(t, "validate", dir)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, want := range []string{"server script (Meridian runs it", "server.star  8 lines", "server registers:", "tool acme_svc_lookup  (server.star:7)", "tool acme_svc_note (writes)  (server.star:8)"} {
		if !strings.Contains(out, want) {
			t.Errorf("validate lacks %q:\n%s", want, out)
		}
	}

	code, out = runPlugin(t, "validate", dir, "--output", "json")
	if code != 0 {
		t.Fatalf("json: exit %d\n%s", code, out)
	}
	var doc struct {
		Valid           bool     `json:"valid"`
		ServerRegisters []string `json:"server_registers"`
		Registers       []string `json:"registers"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !doc.Valid || len(doc.ServerRegisters) != 2 || doc.ServerRegisters[0] != "tool acme_svc_lookup  (server.star:7)" || doc.Registers != nil {
		t.Errorf("json: %+v", doc)
	}
}

// AC-plugin-services-2: a load() in server.star, or a server.star whose side
// does not declare the family, is a problem of the tree naming the file.
func TestPluginValidateRefusesABadServerScript(t *testing.T) {
	pluginFixture(t)
	for name, files := range map[string]map[string]string{
		"load":       {"cartographer-plugin.yaml": serverScriptManifest, "server.star": "load(\"lib/x.star\", \"x\")\n"},
		"undeclared": {"cartographer-plugin.yaml": strings.Replace(serverScriptManifest, "sdk: {scripts: 1}\n    permissions: {kb: read}\n", "sdk: {roles: 1}\n", 1), "server.star": serverScriptTools},
	} {
		code, out := runPlugin(t, "validate", writeTree(t, files))
		if code != 1 || !strings.Contains(out, "server.star") {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
}

// The operator's only consent is the pinned digest: `plugin vendor` shows the
// server script, its registrations and its content in full.
func TestPluginVendorShowsTheServerScript(t *testing.T) {
	pluginFixture(t)
	src := writeTree(t, map[string]string{"cartographer-plugin.yaml": serverScriptManifest, "server.star": serverScriptTools})
	code, out := runPlugin(t, "vendor", src, "--to", filepath.Join(t.TempDir(), "store"))
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, want := range []string{"server.star (", "registers tools Meridian serves", "tool acme_svc_note (writes)", "--- server.star ---", "def note(args):", "may read KB content"} {
		if !strings.Contains(out, want) {
			t.Errorf("vendor lacks %q:\n%s", want, out)
		}
	}
}

// A build without the server scripts family emits neither server_scripts nor
// server_registers in `plugin validate --json`, on a plugin with a server side
// and a server.star (#2670).
func TestPluginValidateJSONHasNoServerFieldsWithoutTheFamily(t *testing.T) {
	core.WithoutFamily(t, core.SideServer, "scripts")
	pluginFixture(t)
	dir := writeTree(t, map[string]string{"cartographer-plugin.yaml": strings.Replace(serverScriptManifest, "    permissions: {kb: read}\n", "", 1), "server.star": serverScriptTools})

	code, out := runPlugin(t, "validate", dir, "--output", "json")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, k := range []string{"server_scripts", "server_registers"} {
		if _, ok := doc[k]; ok {
			t.Errorf("json carries %q in a build without the family:\n%s", k, out)
		}
	}
}

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

const atlasToolScript = "def lookup(args):\n    return {}\n\ntool(\"lookup\", lookup, \"Look a term up.\", atlas=True)\n"

const atlasPageManifest = "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  atlas:\n    sdk: {page: 1}\n"

const serverAtlasManifest = "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n    sdk: {scripts: 1}\n    permissions: {kb: read}\n  atlas:\n    sdk: {page: 1}\n"

const pageHint = "# atlas_page: true"

// AC-plugin-page-calls-1: validate (text and JSON) and the vendor preview show (atlas).
func TestPluginValidateAndVendorShowAnAtlasTool(t *testing.T) {
	pluginFixture(t)
	dir := writeTree(t, map[string]string{"cartographer-plugin.yaml": serverScriptManifest, "server.star": atlasToolScript})
	code, out := runPlugin(t, "validate", dir, "--output", "json")
	if code != 0 || !strings.Contains(out, "tool acme_svc_lookup (atlas)  (server.star:4)") {
		t.Errorf("validate json: exit %d\n%s", code, out)
	}
	code, out = runPlugin(t, "vendor", dir, "--to", filepath.Join(t.TempDir(), "store"))
	if code != 0 || !strings.Contains(out, "tool acme_svc_lookup (atlas)") {
		t.Errorf("vendor: exit %d\n%s", code, out)
	}
}

// AC-plugin-page-calls-13: the commented atlas_page hint, once, for an atlas-only
// plugin with page/ and under the server pin of a server+atlas one; none without page/.
func TestPluginVendorHintsTheAtlasPageOnce(t *testing.T) {
	pluginFixture(t)
	page := "<!doctype html>"
	for name, c := range map[string]struct {
		files map[string]string
		want  int
		extra string
	}{
		"atlas only":   {map[string]string{"cartographer-plugin.yaml": atlasPageManifest, "page/index.html": page}, 1, "loaded by the server from its plugins pin"},
		"server+atlas": {map[string]string{"cartographer-plugin.yaml": serverAtlasManifest, "server.star": atlasToolScript, "page/index.html": page}, 1, "pinned with the server side above"},
		"no page":      {map[string]string{"cartographer-plugin.yaml": serverScriptManifest, "server.star": serverScriptTools}, 0, ""},
	} {
		code, out := runPlugin(t, "vendor", writeTree(t, c.files), "--to", filepath.Join(t.TempDir(), "store"))
		if code != 0 {
			t.Fatalf("%s: exit %d\n%s", name, code, out)
		}
		if n := strings.Count(out, pageHint); n != c.want {
			t.Errorf("%s: hint %d times, want %d\n%s", name, n, c.want, out)
		}
		if c.extra != "" && !strings.Contains(out, c.extra) {
			t.Errorf("%s lacks %q\n%s", name, c.extra, out)
		}
		if name == "server+atlas" && !strings.Contains(out, "tool acme_svc_lookup (atlas)") {
			t.Errorf("%s: the preview lacks the atlas tool\n%s", name, out)
		}
	}
}

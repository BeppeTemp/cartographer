package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

const e2eManifest = "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n    sdk: {scripts: 1}\n    permissions:\n      kb: write\n      net: [api.example.org]\n"

const e2eScript = `def lookup(a):
    return {"ok": True}

def note(a):
    return kb.call("concept_write", id="note/from-plugin", frontmatter={"type": "Note", "title": "From plugin"}, body="# From plugin\n")

def fetch(a):
    return http.request("GET", "https://other.example.org/")

tool("lookup", lookup, "Look up.")
tool("note", note, "Write a note.", writes=True)
tool("fetch", fetch, "Fetch an undeclared host.")
`

// AC-PSS-31: a server started from a config that pins one plugin on one of two
// KBs lists and runs its tools there, refuses them on the other KB, and gates and
// audits the inner write as the caller's: the same assembly serve does
// (loadPinnedPlugins, pluginTools, RegisterKBTools with the tools of the KB).
func TestEndToEndAPinnedPluginOnOneOfTwoKBs(t *testing.T) {
	old := version
	version = "0.29.0"
	t.Cleanup(func() { version = old })
	root, digest := vendorTree(t, []core.TreeFile{
		{Path: core.ManifestFile, Content: []byte(e2eManifest)},
		{Path: core.ServerScript, Content: []byte(e2eScript)},
	})
	cfg := &config.Config{PluginsDir: root, Plugins: map[string]config.PluginPin{"acme-svc": {Digest: digest, Enabled: true, KBs: []string{"docs"}, Line: 3}}}
	plugins, _, err := loadPinnedPlugins(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := pluginTools(cfg, plugins)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := config.UnmountedPluginKBs(cfg.Plugins, []string{"docs", "wiki"}, nil, false); len(got) != 0 {
		t.Fatalf("the pin names an unmounted KB: %v", got)
	}

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	al, err := audit.OpenWithOptions(auditPath, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { al.Close() })
	multi := mcpserver.NewMultiKBServer("test")
	for _, name := range []string{"docs", "wiki"} {
		k := kbtest.New(t)
		name := name
		multi.MountKB(name, func(s *mcpserver.Server) {
			mcpserver.RegisterKBTools(s, k, mcpserver.Deps{PluginTools: pluginToolsFor(tools, name)})
			s.SetAuditLog(al)
			s.SetKBName(name)
		})
	}
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "rw", Principal: "writer", Scopes: []auth.KBScope{{KB: "docs", Write: true}, {KB: "wiki", Write: true}}},
		{Token: "ro", Principal: "reader", Scopes: []auth.KBScope{{KB: "docs"}}},
		{Token: "wiki", Principal: "wikier", Scopes: []auth.KBScope{{KB: "wiki", Write: true}}},
	})
	h := ts.Middleware(multi.Handler())
	post := func(token, kbName, body string) string {
		req := httptest.NewRequest(http.MethodPost, "/mcp?kb="+kbName, bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Body.String()
	}
	call := func(token, kbName, tool string) string {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": map[string]any{}}})
		return post(token, kbName, string(b))
	}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

	// Listed and run where it is pinned.
	if out := post("rw", "docs", list); !strings.Contains(out, "acme_svc_lookup") || !strings.Contains(out, "acme_svc_note") {
		t.Fatalf("docs lists %.300s", out)
	}
	if out := call("rw", "docs", "acme_svc_lookup"); !strings.Contains(out, `\"ok\": true`) || strings.Contains(out, `"isError":true`) {
		t.Fatalf("lookup on docs: %.300s", out)
	}
	// Refused where it is not, and for a caller with no scope on the KB.
	if out := post("rw", "wiki", list); strings.Contains(out, "acme_svc") {
		t.Errorf("wiki lists a plugin tool: %.300s", out)
	}
	if out := call("rw", "wiki", "acme_svc_lookup"); !strings.Contains(out, "unknown tool") {
		t.Errorf("lookup on wiki: %.300s", out)
	}
	if out := call("wiki", "docs", "acme_svc_lookup"); !strings.Contains(out, "unknown kb") && !strings.Contains(out, "forbidden") {
		t.Errorf("a caller without the KB: %.300s", out)
	}
	// The write is the caller's: refused for a read-only token, done and audited for a writer.
	if out := call("ro", "docs", "acme_svc_note"); !strings.Contains(out, "read_only_token") {
		t.Errorf("note by a read-only token: %.300s", out)
	}
	if out := call("rw", "docs", "acme_svc_note"); strings.Contains(out, `"isError":true`) || !strings.Contains(out, "content_hash") {
		t.Fatalf("note by a writer: %.300s", out)
	}
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e audit.Entry
		if json.Unmarshal([]byte(line), &e) == nil && e.PrincipalID == "writer" && (e.Tool == "acme_svc_note" || e.Tool == "concept_write") {
			seen = append(seen, e.Tool)
		}
	}
	if len(seen) < 4 || seen[0] != "acme_svc_note" || seen[1] != "concept_write" || seen[len(seen)-1] != "acme_svc_note" {
		t.Errorf("audit of the writer's calls = %v, want the plugin call bracketing the inner write", seen)
	}
	// A host the manifest does not list is refused by the script's own http.
	if out := call("rw", "docs", "acme_svc_fetch"); !strings.Contains(out, "permissions.net") {
		t.Errorf("fetch of an undeclared host: %.400s", out)
	}
}

package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// svc is a server plugin of a test: its manifest extras and server.star, and the
// KBs its pin lists.
type svc struct {
	name, version, perms, depends, script string
	kbs                                   []string
}

func svcManifest(s svc) string {
	m := "schema: 2\nname: " + s.name + "\nversion: " + s.version + "\ndisplay_name: S\ndescription: A service.\ncartographer: \">=0.29.0\"\n"
	if s.depends != "" {
		m += "depends:\n" + s.depends
	}
	return m + "components:\n  server:\n    sdk: {scripts: 1}\n    permissions:\n" + s.perms
}

// serveSvcs stores the plugins in one store, pins each on its KBs and returns
// the tools the server would serve on a KB.
func serveSvcs(t *testing.T, svcs ...svc) []servedPluginTool {
	t.Helper()
	old := version
	version = "0.29.0"
	t.Cleanup(func() { version = old })
	root := t.TempDir()
	cfg := &config.Config{PluginsDir: root, Plugins: map[string]config.PluginPin{}}
	opts := core.Options{RunningVersion: "0.29.0"}
	for i, s := range svcs {
		tree := []core.TreeFile{{Path: core.ManifestFile, Content: []byte(svcManifest(s))}, {Path: core.ServerScript, Content: []byte(s.script)}}
		p, probs := core.ReadTree(tree, opts)
		if len(probs) != 0 {
			t.Fatalf("%s: %v", s.name, probs)
		}
		if err := (core.Store{Root: root}).Put(s.name, tree, p.Digest, opts); err != nil {
			t.Fatal(err)
		}
		cfg.Plugins[s.name] = config.PluginPin{Digest: p.Digest, Enabled: true, KBs: s.kbs, Line: i + 1}
	}
	plugins, _, err := loadPinnedPlugins(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := pluginTools(cfg, plugins)
	if err != nil {
		t.Fatal(err)
	}
	return tools
}

// probeKB records what a script's kb.call reached. It blocks on gate when set.
type probeKB struct {
	mu    sync.Mutex
	calls []string
	gate  chan struct{}
}

func (k *probeKB) Call(ctx context.Context, tool string, _ map[string]any) (string, error) {
	k.mu.Lock()
	k.calls = append(k.calls, tool)
	k.mu.Unlock()
	if k.gate != nil {
		select {
		case <-k.gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "{}", nil
}
func (k *probeKB) ReadOnly(_ context.Context, tool string) (bool, error) {
	return tool == "concept_read", nil
}

func runTool(t *testing.T, tools []servedPluginTool, kbName, served string, kb mcpserver.PluginKB) (string, error) {
	t.Helper()
	for _, tool := range pluginToolsFor(tools, kbName) {
		if tool.ServedName() == served {
			return tool.Run(context.Background(), []byte(`{}`), kb)
		}
	}
	t.Fatalf("%s is not served on %s", served, kbName)
	return "", nil
}

const baseScript = `def own(a):
    return {"who": "base"}

def reach(a):
    return http.request("GET", "https://a.example.org/")

def write(a):
    return kb.call("concept_write", kb="docs", id="x")

def read(a):
    return kb.call("concept_read", kb="docs", id="x")

export("own", own, "Own.")
export("reach", reach, "Reach the caller's host.")
export("write", write, "Write.", writes=True)
export("read", read, "Read.")
`

const appScript = `def call(a):
    return plugins.call("base-svc", "own")

def reach(a):
    return plugins.call("base-svc", "reach")

def undeclared(a):
    return plugins.call("other-svc", "own")

def wiki_only(a):
    return plugins.call("wiki-svc", "own")

def write_from_reader(a):
    return plugins.call("base-svc", "write")

def write_from_writer(a):
    return plugins.call("base-svc", "write")

def many(a):
    for i in range(10):
        for j in range(6):
            plugins.call("base-svc", "own")

def read_it(a):
    return plugins.call("base-svc", "read")

tool("call", call, "c")
tool("reach", reach, "r")
tool("undeclared", undeclared, "u")
tool("wiki_only", wiki_only, "w")
tool("write_from_reader", write_from_reader, "reading tool calling a writing export")
tool("write_from_writer", write_from_writer, "writing tool calling a writing export", writes=True)
tool("many", many, "m", writes=True)
tool("read_it", read_it, "ri")
`

func exportSvcs() []svc {
	return []svc{
		{name: "base-svc", version: "1.2.0", perms: "      kb: write\n      net: [b.example.org]\n", script: baseScript, kbs: []string{"docs", "wiki"}},
		{name: "app-svc", version: "1.0.0", perms: "      kb: write\n      net: [a.example.org]\n", depends: "  base-svc: \">=1.0.0\"\n  wiki-svc: \">=1.0.0\"\n", script: appScript, kbs: []string{"docs", "wiki"}},
		{name: "wiki-svc", version: "1.0.0", perms: "      kb: read\n", script: "def own(a):\n    return 1\n\nexport(\"own\", own, \"Own.\")\n", kbs: []string{"wiki"}},
	}
}

// AC-PSS-44 and AC-PSS-45: a server callee runs under its own manifest and pin,
// and a dependency that is not declared, not pinned on the KB of the call or out
// of range is refused at the call.
func TestServerExportRunsUnderTheCalleesOwnPin(t *testing.T) {
	tools := serveSvcs(t, exportSvcs()...)
	kb := &probeKB{}
	out, err := runTool(t, tools, "docs", "app_svc_call", kb)
	if err != nil || !strings.Contains(out, `"who": "base"`) {
		t.Fatalf("call: %q %v", out, err)
	}
	// The caller lists a.example.org; the callee does not: refused, naming net.
	_, err = runTool(t, tools, "docs", "app_svc_reach", kb)
	if err == nil || !strings.Contains(err.Error(), "permissions.net") {
		t.Errorf("the callee reached the caller's host: %v", err)
	}
	for tool, want := range map[string]string{
		"app_svc_undeclared": "depends",
		"app_svc_wiki_only":  "not pinned on the KB of this call (docs)",
	} {
		if _, err := runTool(t, tools, "docs", tool, kb); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tool, err, want)
		}
	}
	// On wiki the dependency is pinned and answers.
	if out, err := runTool(t, tools, "wiki", "app_svc_wiki_only", kb); err != nil || out != "1" {
		t.Errorf("wiki: %q %v", out, err)
	}
	// A range the callee does not meet.
	old := exportSvcs()
	old[1].depends = "  base-svc: \">=3.0.0\"\n  wiki-svc: \">=1.0.0\"\n"
	if _, err := runTool(t, serveSvcs(t, old...), "docs", "app_svc_call", kb); err == nil || !strings.Contains(err.Error(), "does not meet >=3.0.0") {
		t.Errorf("range: %v", err)
	}
}

// AC-PSS-46: cycles, depth, the count and the narrowing hold on the server as
// on the client.
func TestServerExportChainRulesAndNarrowing(t *testing.T) {
	kb := &probeKB{}
	tools := serveSvcs(t, exportSvcs()...)
	// A tool registered writes=False cannot write through a callee that may.
	_, err := runTool(t, tools, "docs", "app_svc_write_from_reader", kb)
	if err == nil || !strings.Contains(err.Error(), "not a read-only tool") {
		t.Errorf("reader: %v", err)
	}
	if len(kb.calls) != 0 {
		t.Errorf("the reader reached the KB: %v", kb.calls)
	}
	if _, err := runTool(t, tools, "docs", "app_svc_write_from_writer", kb); err != nil || len(kb.calls) != 1 || kb.calls[0] != "concept_write" {
		t.Errorf("writer: %v %v", err, kb.calls)
	}
	// The 51st call of one call is refused.
	_, err = runTool(t, tools, "docs", "app_svc_many", kb)
	var ce *starcore.CallError
	if !errors.As(err, &ce) || ce.Kind != starcore.LimitExceeded {
		t.Errorf("many: %v", err)
	}

	// A cycle: base calls back the plugin that called it.
	cyc := []svc{
		{name: "x-svc", version: "1.0.0", perms: "      kb: read\n", depends: "  y-svc: \">=1.0.0\"\n", kbs: []string{"docs"},
			script: "def go(a):\n    return plugins.call(\"y-svc\", \"back\")\n\ndef ex(a):\n    return 1\n\ntool(\"go\", go, \"g\")\nexport(\"ex\", ex, \"e\")\n"},
		{name: "y-svc", version: "1.0.0", perms: "      kb: read\n", depends: "  x-svc: \">=1.0.0\"\n", kbs: []string{"docs"},
			script: "def back(a):\n    return plugins.call(\"x-svc\", \"ex\")\n\nexport(\"back\", back, \"b\")\n"},
	}
	if _, err := runTool(t, serveSvcs(t, cyc...), "docs", "x_svc_go", kb); err == nil || !strings.Contains(err.Error(), "already running") || strings.Contains(err.Error(), "plugins.call: plugins.call:") {
		t.Errorf("cycle: %v", err)
	}
	// Depth: p0 reaches p1..p4 (four hops) and not p5.
	var chain []svc
	for i := 0; i < 6; i++ {
		n := string(rune('a' + i))
		s := svc{name: n + "-svc", version: "1.0.0", perms: "      kb: read\n", kbs: []string{"docs"}}
		next := string(rune('a'+i+1)) + "-svc"
		if i < 5 {
			s.depends = "  " + next + ": \">=1.0.0\"\n"
			s.script = "def f(a):\n    return plugins.call(\"" + next + "\", \"f\")\n\nexport(\"f\", f, \"f\")\ntool(\"go\", f, \"go\")\n"
		} else {
			s.script = "def f(a):\n    return 5\n\nexport(\"f\", f, \"f\")\n"
		}
		chain = append(chain, s)
	}
	ct := serveSvcs(t, chain...)
	if _, err := runTool(t, ct, "docs", "a_svc_go", kb); err == nil || !strings.Contains(err.Error(), "deep") {
		t.Errorf("six plugins deep: %v", err)
	}
	if out, err := runTool(t, ct, "docs", "b_svc_go", kb); err != nil || out != "5" {
		t.Errorf("four hops: %q %v", out, err)
	}
}

// AC-PSS-47: a nested call runs inside the caller's slot and does not deadlock,
// while a second top-level call waits for the slot.
func TestServerExportRunsInTheCallersSlot(t *testing.T) {
	tools := serveSvcs(t, exportSvcs()...)
	kb := &probeKB{gate: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := runTool(t, tools, "docs", "app_svc_read_it", kb)
		done <- err
	}()
	for i := 0; i < 200; i++ {
		kb.mu.Lock()
		n := len(kb.calls)
		kb.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The callee holds the KB call open inside the slot: a second call waits and fails busy.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	var second error
	for _, tool := range pluginToolsFor(tools, "docs") {
		if tool.ServedName() == "app_svc_call" {
			_, second = tool.Run(ctx, []byte(`{}`), &probeKB{})
		}
	}
	var ce *starcore.CallError
	if !errors.As(second, &ce) || !strings.Contains(ce.Msg, "busy") {
		t.Errorf("the second call: %v", second)
	}
	close(kb.gate)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the nested call: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the nested call deadlocked on the slot it holds")
	}
}

// AC-plugin-page-cancel-9
func TestACancelledCallStopsAnExportOfAnotherPlugin(t *testing.T) {
	tools := serveSvcs(t, exportSvcs()...)
	byName := map[string]mcpserver.PluginTool{}
	for _, tool := range pluginToolsFor(tools, "docs") {
		byName[tool.ServedName()] = tool
	}
	kb := &probeKB{gate: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := byName["app_svc_read_it"].Run(ctx, []byte(`{}`), kb)
		done <- err
	}()
	reached := func() bool {
		kb.mu.Lock()
		defer kb.mu.Unlock()
		return len(kb.calls) > 0
	}
	for i := 0; i < 500 && !reached(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !reached() {
		t.Fatal("the export never reached kb.call")
	}
	cancel()
	select {
	case err := <-done:
		var ce *starcore.CallError
		if !errors.As(err, &ce) || ce.Kind != starcore.Cancelled {
			t.Errorf("the cancelled call: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled call did not return")
	}
	next, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if _, err := byName["app_svc_call"].Run(next, []byte(`{}`), &probeKB{}); err != nil {
		t.Errorf("the next call: %v", err)
	}
}

// AC-PSS-48: `plugin vendor` of a server side lists the exports and the
// permissions of each dependency present in the store, with its digest, and
// says they run with the dependency's own pin.
func TestPluginVendorListsTheServerDependencysExports(t *testing.T) {
	pluginFixture(t)
	store := filepath.Join(t.TempDir(), "store")
	base := writeTree(t, map[string]string{"cartographer-plugin.yaml": svcManifest(exportSvcs()[0]), "server.star": baseScript})
	if code, out := runPlugin(t, "vendor", base, "--to", store); code != 0 {
		t.Fatalf("vendor base: %d\n%s", code, out)
	}
	app := exportSvcs()[1]
	app.depends = "  base-svc: \">=1.0.0\"\n"
	src := writeTree(t, map[string]string{"cartographer-plugin.yaml": svcManifest(app), "server.star": appScript})
	code, out := runPlugin(t, "vendor", src, "--to", store)
	if code != 0 {
		t.Fatalf("vendor app: %d\n%s", code, out)
	}
	for _, want := range []string{
		"dependency base-svc 1.2.0 (digest ", "run with base-svc's own pin and permissions, never this plugin's",
		"export own", "export write (writes)", "\n  server permissions of base-svc:", "\n    may read and write KB content", "\n    may reach hosts: b.example.org",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("vendor lacks %q:\n%s", want, out)
		}
	}
	// A plugin without a stored dependency prints no dependency block.
	_, out = runPlugin(t, "vendor", base, "--to", filepath.Join(t.TempDir(), "other"))
	if strings.Contains(out, "dependency ") {
		t.Errorf("a dependency block without a dependency:\n%s", out)
	}
}

// The count of plugins.call is the chain's: a fan-out of 10 at each of two
// levels is 110 calls, refused, though each script stays under 50 by itself.
func TestServerExportCountRunsThroughTheChain(t *testing.T) {
	loop := func(dep, export string, n int) string {
		return "def f(a):\n    for i in range(" + string(rune('0'+n/10)) + string(rune('0'+n%10)) + "):\n        plugins.call(\"" + dep + "\", \"" + export + "\")\n    return 1\n\n"
	}
	svcs := []svc{
		{name: "top-svc", version: "1.0.0", perms: "      kb: read\n", depends: "  mid-svc: \">=1.0.0\"\n", kbs: []string{"docs"},
			script: loop("mid-svc", "f", 10) + "tool(\"go\", f, \"g\")\n"},
		{name: "mid-svc", version: "1.0.0", perms: "      kb: read\n", depends: "  leaf-svc: \">=1.0.0\"\n", kbs: []string{"docs"},
			script: loop("leaf-svc", "f", 10) + "export(\"f\", f, \"f\")\n"},
		{name: "leaf-svc", version: "1.0.0", perms: "      kb: read\n", kbs: []string{"docs"},
			script: "def f(a):\n    return 1\n\nexport(\"f\", f, \"f\")\n"},
	}
	_, err := runTool(t, serveSvcs(t, svcs...), "docs", "top_svc_go", &probeKB{})
	if err == nil || !strings.Contains(err.Error(), "more than 50 plugin calls") {
		t.Errorf("110 calls through a chain: %v", err)
	}
}

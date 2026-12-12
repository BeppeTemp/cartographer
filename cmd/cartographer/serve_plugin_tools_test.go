package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// scriptPlugin is a loaded plugin whose server.star registers the tools given as
// tool(...) lines.
func scriptPlugin(name string, tools ...string) *core.Plugin {
	src := "def f(a):\n    return {}\n" + strings.Join(tools, "\n") + "\n"
	return &core.Plugin{
		Manifest: core.Manifest{Name: name, Version: "1.0.0", Components: map[core.Side]core.Component{core.SideServer: {}}},
		Files:    []core.TreeFile{{Path: core.ServerScript, Content: []byte(src)}},
	}
}

func pinsFor(kbs map[string][]string) *config.Config {
	cfg := &config.Config{Plugins: map[string]config.PluginPin{}}
	for n, k := range kbs {
		cfg.Plugins[n] = config.PluginPin{Enabled: true, KBs: k, Line: 4}
	}
	return cfg
}

// AC-PSS-26: the start refuses a served name over 64 characters, one equal to a
// core tool, one two plugins produce, and a params schema with a kb property.
func TestStartRefusesAToolItCannotServe(t *testing.T) {
	long := strings.Repeat("p", 40)
	for name, tc := range map[string]struct {
		plugins []*core.Plugin
		want    string
	}{
		"too long":    {[]*core.Plugin{scriptPlugin(long, `tool("`+strings.Repeat("t", 30)+`", f, "d")`)}, "is over 64 characters"},
		"core name":   {[]*core.Plugin{scriptPlugin("concept", `tool("read", f, "d")`)}, "is a core tool"},
		"two plugins": {[]*core.Plugin{scriptPlugin("a-b", `tool("c", f, "d")`), scriptPlugin("a", `tool("b-c", f, "d")`)}, "is also the name of a tool of plugin"},
		"kb property": {[]*core.Plugin{scriptPlugin("acme", `tool("t", f, "d", params={"type": "object", "properties": {"kb": {"type": "string"}}})`)}, "params property named kb"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := pinsFor(map[string][]string{long: {"docs"}, "acme": {"docs"}, "concept": {"docs"}, "a-b": {"docs"}, "a": {"docs"}})
			_, err := pluginTools(cfg, tc.plugins)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "(line 4)") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	tools, err := pluginTools(pinsFor(map[string][]string{"acme": {"docs"}}), []*core.Plugin{scriptPlugin("acme", `tool("t", f, "d")`, `tool("w", f, "d", writes=True)`)})
	if err != nil || len(tools) != 2 || tools[0].tool.ServedName() != "acme_t" || !tools[1].tool.Writes {
		t.Fatalf("%v %v", tools, err)
	}
}

// AC-PSS-27: the start log names each plugin's tools and the KBs they are served on.
func TestStartLogNamesTheToolsAndTheirKBs(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) }) // never nil: the next log.Printf of any test would panic
	p := scriptPlugin("acme", `tool("t", f, "d")`, `tool("u", f, "d")`)
	p.Digest = strings.Repeat("a", 64)
	tools, err := pluginTools(pinsFor(map[string][]string{"acme": {"docs", "wiki"}}), []*core.Plugin{p})
	if err != nil {
		t.Fatal(err)
	}
	logServerPlugins([]*core.Plugin{p}, tools)
	if !strings.Contains(buf.String(), "roles 0, presets 0, tools 2 on docs, wiki") {
		t.Errorf("log = %q", buf.String())
	}
}

// The tools of a plugin are served on the KBs of its pin, by mount name.
func TestPluginToolsAreFilteredByMountName(t *testing.T) {
	tools, err := pluginTools(pinsFor(map[string][]string{"acme": {"docs"}}), []*core.Plugin{scriptPlugin("acme", `tool("t", f, "d")`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := pluginToolsFor(tools, "docs"); len(got) != 1 {
		t.Errorf("docs: %v", got)
	}
	if got := pluginToolsFor(tools, "wiki"); len(got) != 0 {
		t.Errorf("wiki: %v", got)
	}
}

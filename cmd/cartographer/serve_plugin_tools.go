package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
	"github.com/BeppeTemp/cartographer/internal/pluginserver"
)

// maxServedToolName is the longest name a tool is served by (the bridge's cap).
const maxServedToolName = 64

// servedPluginTool is a plugin tool and the KBs of its pin it is served on.
type servedPluginTool struct {
	tool mcpserver.PluginTool
	kbs  []string
}

// serverPluginTools are the tools of the pinned plugins, set once at start.
var serverPluginTools []servedPluginTool

// pluginToolsFor are the tools served on the KB of a mount name.
func pluginToolsFor(all []servedPluginTool, kbName string) []mcpserver.PluginTool {
	var out []mcpserver.PluginTool
	for _, t := range all {
		if slices.Contains(t.kbs, kbName) {
			out = append(out, t.tool)
		}
	}
	return out
}

// pluginTools builds the tools of the plugins' server scripts, sorted by served
// name. Start refuses, never drops, what cannot be served: a name over 64
// characters, one equal to a core tool, one two plugins produce, and a params
// schema that declares `kb` (the routed mount adds that argument).
func pluginTools(cfg *config.Config, plugins []*core.Plugin) ([]servedPluginTool, error) {
	var out []servedPluginTool
	owner := map[string]string{}
	for _, p := range plugins {
		if !hasServerScript(p) {
			continue
		}
		pin := cfg.Plugins[p.Manifest.Name]
		prog, err := pluginserver.LoadScript(p.Files)
		if err != nil {
			return nil, fmt.Errorf("config: plugins.%s (line %d): %v", p.Manifest.Name, pin.Line, err)
		}
		if prog == nil {
			continue
		}
		for _, r := range prog.Tools() {
			name := core.ToolName(p.Manifest.Name, r.Name)
			refuse := func(why string) error {
				return fmt.Errorf("config: plugins.%s (line %d): the tool %q is served as %q, which %s", p.Manifest.Name, pin.Line, r.Name, name, why)
			}
			switch {
			case len(name) > maxServedToolName:
				return nil, refuse(fmt.Sprintf("is over %d characters", maxServedToolName))
			case mcpserver.IsToolName(name):
				return nil, refuse("is a core tool")
			case owner[name] != "":
				return nil, refuse(fmt.Sprintf("is also the name of a tool of plugin %s", owner[name]))
			case declaresKB(r.Params):
				return nil, refuse("has a params property named kb, which is the argument that names the KB")
			}
			owner[name] = p.Manifest.Name
			out = append(out, servedPluginTool{
				tool: mcpserver.PluginTool{Plugin: p.Manifest.Name, Name: r.Name, Description: r.Help, Params: r.Params, Writes: r.Writes, Run: pluginRun(p, prog, pin, r.Name)},
				kbs:  pin.KBs,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].tool.ServedName() < out[j].tool.ServedName() })
	return out, nil
}

// declaresKB reports whether an object schema has a top-level property kb.
func declaresKB(params []byte) bool {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(params, &s) != nil {
		return false
	}
	_, ok := s.Properties["kb"]
	return ok
}

// pluginRun is the Run of a tool: the script under the pin's permissions, with
// the KB of the call. A failure that is the host's is an internal error.
func pluginRun(p *core.Plugin, prog *pluginserver.ScriptProgram, pin config.PluginPin, tool string) func(context.Context, json.RawMessage, mcpserver.PluginKB) (string, error) {
	return func(ctx context.Context, args json.RawMessage, kb mcpserver.PluginKB) (string, error) {
		text, err := prog.RunTool(ctx, pluginserver.Request{
			Plugin: p.Manifest.Name, Version: p.Manifest.Version, Tool: tool, Params: args,
			Permissions: p.Manifest.Components[core.SideServer].Permissions,
			Declared:    p.Manifest.Settings, Values: pin.Settings,
			AllowHosts: pin.AllowHosts, AllowPrivateHosts: pin.AllowPrivateHosts, AllowInsecureHTTP: pin.AllowInsecureHTTP, CallTimeout: pin.CallTimeout,
			KB:  kb,
			Log: pluginLog{plugin: p.Manifest.Name},
		})
		var ce *starcore.CallError
		if errors.As(err, &ce) && ce.Kind == starcore.Internal {
			return "", &mcpserver.PluginInternalError{Msg: ce.Msg}
		}
		return text, err
	}
}

// pluginLog sends what a script logs to the server log, one prefixed line each.
type pluginLog struct{ plugin string }

func (l pluginLog) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		log.Printf("plugin %s: %s", l.plugin, line)
	}
	return len(b), nil
}

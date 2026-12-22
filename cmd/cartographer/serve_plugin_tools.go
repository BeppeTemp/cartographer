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

	"github.com/BeppeTemp/cartographer/internal/auth"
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

// callKBKey carries the name of the KB a plugin tool is served on, from the
// mount that registers it to the tool's run: the exports the script calls are
// resolved on that KB.
type callKBKey struct{}

// pluginToolsFor are the tools served on the KB of a mount name.
func pluginToolsFor(all []servedPluginTool, kbName string) []mcpserver.PluginTool {
	var out []mcpserver.PluginTool
	for _, t := range all {
		if slices.Contains(t.kbs, kbName) {
			tool, run := t.tool, t.tool.Run
			tool.Run = func(ctx context.Context, args json.RawMessage, kb mcpserver.PluginKB) (string, error) {
				return run(context.WithValue(ctx, callKBKey{}, kbName), args, kb)
			}
			out = append(out, tool)
		}
	}
	return out
}

// serverPlugin is a pinned plugin with a server script: what an export call
// runs, under the plugin's own pin.
type serverPlugin struct {
	p    *core.Plugin
	prog *pluginserver.ScriptProgram
	pin  config.PluginPin
}

// serverRegistry is the pinned plugins with a script, by name.
type serverRegistry map[string]*serverPlugin

// request is the request of one call of a registration of the plugin under its own
// pin: its permissions, settings, hosts and timeout, never a caller's.
func (sp *serverPlugin) request(tool string, kb mcpserver.PluginKB, args json.RawMessage) pluginserver.Request {
	return pluginserver.Request{
		Plugin: sp.p.Manifest.Name, Version: sp.p.Manifest.Version, Tool: tool, Params: args,
		Permissions: sp.p.Manifest.Components[core.SideServer].Permissions,
		Declared:    sp.p.Manifest.Settings, Values: sp.pin.Settings,
		AllowHosts: sp.pin.AllowHosts, AllowPrivateHosts: sp.pin.AllowPrivateHosts, AllowInsecureHTTP: sp.pin.AllowInsecureHTTP, CallTimeout: sp.pin.CallTimeout,
		KB: kb, Depends: sp.p.Manifest.Depends,
		Log: pluginLog{plugin: sp.p.Manifest.Name},
	}
}

// exportResolver is the starcore.PluginCaller of one server call: the same KB,
// the same caller (kb is the call's own adapter), so a callee's write is gated
// and audited as the caller's. The callee must be pinned on that KB.
type exportResolver struct {
	reg    serverRegistry
	kbName string
	kb     mcpserver.PluginKB
}

func (r exportResolver) Call(ctx context.Context, c starcore.PluginCall) (json.RawMessage, error) {
	sp := r.reg[c.Dep]
	switch {
	case sp == nil:
		return nil, fmt.Errorf("plugin %s is not a pinned and enabled server plugin with a script", c.Dep)
	case !slices.Contains(sp.pin.KBs, r.kbName):
		return nil, fmt.Errorf("plugin %s is not pinned on the KB of this call (%s): its pin lists %s", c.Dep, r.kbName, strings.Join(sp.pin.KBs, ", "))
	}
	if ok, err := core.RangeMet(c.Range, sp.p.Manifest.Version); err != nil || !ok {
		return nil, fmt.Errorf("plugin %s %s does not meet %s, the range the caller depends on", c.Dep, sp.p.Manifest.Version, c.Range)
	}
	i := slices.IndexFunc(sp.prog.Exports(), func(e starcore.Registration) bool { return e.Name == c.Export })
	if i < 0 {
		return nil, fmt.Errorf("plugin %s has no export %q", c.Dep, c.Export)
	}
	req := sp.request(c.Export, r.kb, c.Args)
	// The narrowing only grows; the slot the top-level call holds covers this
	// one (RunExport), and a nested call starts its own heap watch, taken at
	// each Invoke, sequentially under the caller's.
	req.ReadOnlyKB, req.KBReadOnly, req.Chain, req.Plugins, req.PluginCalls = c.ReadOnly, c.KBReadOnly, c.Chain, r, c.Calls
	req.Caller = callerOf(ctx) // an export acts for the same caller
	req.KBName = r.kbName      // the callee's own store on the same KB
	text, err := sp.prog.RunExport(ctx, req)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(text), nil
}

// pluginTools builds the tools of the plugins' server scripts, sorted by served
// name. Start refuses, never drops, what cannot be served: a name over 64
// characters, one equal to a core tool, one two plugins produce, and a params
// schema that declares `kb` (the routed mount adds that argument).
func pluginTools(cfg *config.Config, plugins []*core.Plugin) ([]servedPluginTool, error) {
	var out []servedPluginTool
	reg := serverRegistry{}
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
		reg[p.Manifest.Name] = &serverPlugin{p: p, prog: prog, pin: pin}
		// Served all the same: a tree vendored before the rule still loads.
		for _, problem := range prog.UncallableParams() {
			log.Printf("plugin %s: warning: %s", p.Manifest.Name, escapeControl(problem))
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
				tool: mcpserver.PluginTool{Plugin: p.Manifest.Name, Version: p.Manifest.Version, Name: r.Name, Description: r.Help, Params: r.Params, Writes: r.Writes, Atlas: r.Atlas, Run: pluginRun(reg[p.Manifest.Name], reg, r.Name)},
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
func pluginRun(sp *serverPlugin, reg serverRegistry, tool string) func(context.Context, json.RawMessage, mcpserver.PluginKB) (string, error) {
	return func(ctx context.Context, args json.RawMessage, kb mcpserver.PluginKB) (string, error) {
		kbName, _ := ctx.Value(callKBKey{}).(string)
		req := sp.request(tool, kb, args)
		req.Plugins = exportResolver{reg: reg, kbName: kbName, kb: kb}
		req.Caller = callerOf(ctx)
		req.KBName = kbName
		text, err := sp.prog.RunTool(ctx, req)
		var ce *starcore.CallError
		if errors.As(err, &ce) && ce.Kind == starcore.Internal {
			return "", &mcpserver.PluginInternalError{Msg: ce.Msg}
		}
		return text, err
	}
}

// callerOf describes the principal of a plugin call for kb.caller(): the id
// the audit records, its kind, and the MCP client the session declared (empty
// over the Atlas relay). The token behind a proxied person is not given.
func callerOf(ctx context.Context) map[string]string {
	p := auth.PrincipalFromContext(ctx)
	if p.ID == "" {
		return nil // no authorized caller: kb.caller() is None
	}
	kind := string(p.Kind)
	if kind == "" {
		kind = string(auth.KindHuman)
	}
	return map[string]string{"id": p.ID, "kind": kind, "client": mcpserver.CallerClient(ctx)}
}

// pluginLog sends what a script logs to the server log, one prefixed line each.
type pluginLog struct{ plugin string }

func (l pluginLog) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		log.Printf("plugin %s: %s", l.plugin, line)
	}
	return len(b), nil
}

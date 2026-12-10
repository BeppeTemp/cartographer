package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/star"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// A client plugin calls the exports of the plugins it depends on with
// plugins.call. The rules (depends, chain, count, JSON) are the runtime's
// (starcore); this file is the host: which installed plugin a name is, whether
// it may run, and with what.

// pluginResolver is the starcore.PluginCaller of a command, an event or a bridge
// session. kbOf gives a plugin its own KB access, as its own tools get it.
type pluginResolver struct {
	cfg  *clientconfig.Config
	kbOf func(scripted) star.KBCaller
}

// pluginCaller is the resolver of a call on this machine; kbOf is the KB access
// of the surface (cliKB for a command and an event, the session's adapter for
// the bridge).
func pluginCaller(cfg *clientconfig.Config, kbOf func(scripted) star.KBCaller) starcore.PluginCaller {
	return pluginResolver{cfg: cfg, kbOf: kbOf}
}

// scriptedByName is the active plugin of that name with its program, or why
// there is none: the same state a command, an event or a tool runs under
// (core.State: enabled, approved at the installed digest, the stored tree
// intact), so a pending update or a disabled plugin never runs on a caller's
// behalf.
func scriptedByName(cfg *clientconfig.Config, name string) (scripted, string) {
	e, ok := cfg.Plugin(name)
	if !ok {
		return scripted{}, "is not installed"
	}
	store, err := pluginStoreFn()
	if err != nil {
		return scripted{}, "cannot be read: " + escapeText(err.Error())
	}
	st, p := core.State(name, e, store, pluginOpts())
	if p == nil {
		why := "is not approved"
		if st != core.StatusPending {
			why = "is " + string(st)
		}
		return scripted{}, why
	}
	prog, err := pluginProgram(*p)
	if err != nil {
		return scripted{}, "has a script that does not load: " + escapeText(err.Error())
	}
	if prog == nil {
		return scripted{}, "has no client script"
	}
	return scripted{name: name, entry: e, p: *p, prog: prog}, ""
}

// Call runs the export at the callee's approved digest, with the callee's own
// permissions, settings and KB access: never the caller's, never their union.
func (r pluginResolver) Call(ctx context.Context, c starcore.PluginCall) (json.RawMessage, error) {
	s, why := scriptedByName(r.cfg, c.Dep)
	if why != "" {
		return nil, fmt.Errorf("plugin %s %s", c.Dep, why)
	}
	if ok, err := core.RangeMet(c.Range, s.p.Manifest.Version); err != nil || !ok {
		return nil, fmt.Errorf("plugin %s %s does not meet %s, the range the caller depends on", c.Dep, s.p.Manifest.Version, c.Range)
	}
	i := slices.IndexFunc(s.prog.Exports(), func(e star.Registration) bool { return e.Name == c.Export })
	if i < 0 {
		return nil, fmt.Errorf("plugin %s has no export %q", c.Dep, c.Export)
	}
	ex := s.prog.Exports()[i]
	var kb star.KBCaller
	if p := s.p.Manifest.Permissions; p != nil && p.KB != "" {
		kb = r.kbOf(s)
	}
	req := s.request(star.KindExport, ex.Name, kb)
	req.Params, req.Chain, req.PluginCalls = c.Args, c.Chain, c.Calls
	// The narrowing only grows: a read-only caller makes the callee read-only,
	// and an export registered writes=False is held to read-only KB tools as a
	// tool of that kind is.
	req.ReadOnly, req.KBReadOnly = c.ReadOnly, c.KBReadOnly || !ex.Writes
	req.Host.Plugins = r
	// A nested call starts its own heap watch on the same process: it runs
	// sequentially under the caller, so the baseline is taken at each Invoke
	// and the caller's watch resumes when this one returns.
	res, err := callProgram(s.prog, ctx, req)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(res.Text), nil
}

package starcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// The plugins module: plugins.call(dep, export, {args}, **kwargs), a plugin
// calling a function a plugin it depends on exports. The rules live here and
// are the same on every host; what the callee is, which permissions it runs
// with and where its program comes from is the host's (PluginCaller).

const (
	// MaxChainDepth is how many plugin calls one chain may hold: a top-level
	// call may make four hops, the fifth is refused.
	MaxChainDepth = 4
	// MaxPluginCalls caps the plugins.call calls of one top-level call, the
	// nested ones counted: one counter runs through the whole chain, so a fan-out
	// of 50 calls at each of four levels is 50 calls, not 50^4.
	MaxPluginCalls = 50
)

// ChainFrame is one running call of a chain: the plugin and the registration.
type ChainFrame struct{ Plugin, Name string }

// CheckChain says why a call of dep.export from the end of chain (the calls
// that led here, the running one last) is refused, "" when it is not. A chain
// never holds a plugin twice, so a cycle (A, B, A) and a call to oneself are
// refused whatever the export; its length bounds the depth.
func CheckChain(chain []ChainFrame, dep, export string) string {
	if n := len(chain); n > 0 && chain[n-1].Plugin == dep {
		return fmt.Sprintf("plugin %s cannot call itself", dep)
	}
	for _, f := range chain {
		if f.Plugin == dep {
			return fmt.Sprintf("%s.%s would call back into %s, which is already running in this chain", dep, export, dep)
		}
	}
	if len(chain) > MaxChainDepth {
		return fmt.Sprintf("a chain of plugin calls is at most %d calls deep", MaxChainDepth)
	}
	return ""
}

// PluginCall is one call the module hands the host.
type PluginCall struct {
	Caller, Dep, Export string
	// Range is the caller's depends range of Dep.
	Range string
	// Args is the JSON object of the arguments.
	Args json.RawMessage
	// ReadOnly and KBReadOnly are the caller's narrowing: the host passes
	// them on, and a callee never clears them.
	ReadOnly, KBReadOnly bool
	// Chain is the calls that led to this one, the caller's own last.
	Chain []ChainFrame
	// Calls is the counter of the whole chain: the host gives it to the
	// callee's PluginsState, so what the callee calls counts against the same
	// MaxPluginCalls. Calls of a chain are sequential, so it needs no lock.
	Calls *int
}

// PluginCaller runs an export of a dependency and returns its JSON result.
type PluginCaller interface {
	Call(ctx context.Context, c PluginCall) (json.RawMessage, error)
}

// PluginsState is the plugin-call access of one call. The host builds it in
// CallSpec.Plugins; the module counts the calls in it.
type PluginsState struct {
	Caller PluginCaller
	// Depends are the caller's manifest depends, name to range: the only
	// plugins it may call.
	Depends map[string]string
	// Chain are the calls that led to this one, not counting it.
	Chain []ChainFrame
	// ReadOnly and KBReadOnly are the narrowing of this call (see PluginCall).
	ReadOnly, KBReadOnly bool
	// Calls is the chain's counter (PluginCall.Calls); nil starts a new one,
	// which is what a top-level call does.
	Calls *int

	self ChainFrame
}

// PluginsModule is the plugins module; a host adds it to Options.Extra and
// gives each call a PluginsState.
func PluginsModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "plugins", Members: starlark.StringDict{
		"call": starlark.NewBuiltin("plugins.call", pluginsCall),
	}}
}

func pluginsCall(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	c, err := CallPhase(thread, b.Name())
	if err != nil {
		return nil, err
	}
	if len(args) < 2 || len(args) > 3 {
		return nil, errors.New("plugins.call: takes the plugin, the export and at most one dict of arguments")
	}
	dep, ok1 := starlark.AsString(args[0])
	export, ok2 := starlark.AsString(args[1])
	if !ok1 || !ok2 {
		return nil, errors.New("plugins.call: the plugin and the export must be strings")
	}
	var named *starlark.Dict
	if len(args) == 3 {
		d, ok := args[2].(*starlark.Dict)
		if !ok {
			return nil, fmt.Errorf("plugins.call: the third positional argument must be a dict, not %s", args[2].Type())
		}
		named = d
	}
	st := c.plugins
	if st == nil || st.Caller == nil {
		return nil, errors.New("plugins.call: no plugin is reachable from here")
	}
	rng, ok := st.Depends[dep]
	if !ok {
		return nil, DeniedErr("plugins.call: %q is not in this plugin's depends (%s)", dep, dependsList(st.Depends))
	}
	chain := append(slices.Clone(st.Chain), st.self)
	if why := CheckChain(chain, dep, export); why != "" {
		return nil, DeniedErr("plugins.call: %s", why)
	}
	if st.Calls == nil {
		st.Calls = new(int)
	}
	if *st.Calls >= MaxPluginCalls {
		return nil, LimitErr("plugins.call: more than %d plugin calls in one call, the plugins it calls included", MaxPluginCalls)
	}
	*st.Calls++
	argv, err := callArguments(c.Ctx, "plugins.call", named, kwargs)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(argv)
	out, err := st.Caller.Call(c.Ctx, PluginCall{Caller: c.Plugin, Dep: dep, Export: export, Range: rng, Args: raw,
		ReadOnly: st.ReadOnly, KBReadOnly: st.KBReadOnly, Chain: chain, Calls: st.Calls})
	if err != nil {
		var ce *CallError
		if errors.As(err, &ce) && (ce.Kind == Cancelled || ce.Kind == LimitExceeded) {
			return nil, err
		}
		// A nested plugins.call already says so: say it once.
		return nil, fmt.Errorf("plugins.call: %s", strings.TrimPrefix(EscapeLines(err.Error()), "plugins.call: "))
	}
	if len(out) > MaxResultBytes {
		return nil, LimitErr("plugins.call: the result of %s.%s is over the %d byte cap", dep, export, MaxResultBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return nil, fmt.Errorf("plugins.call: the result of %s.%s is not JSON", dep, export)
	}
	return ToStarlark(v)
}

func dependsList(d map[string]string) string {
	if len(d) == 0 {
		return "it declares none"
	}
	names := make([]string, 0, len(d))
	for n := range d {
		names = append(names, n)
	}
	slices.Sort(names)
	return "it declares " + strings.Join(names, ", ")
}

// ExportResult is CallSpec.Result of an export: the value as compact JSON,
// capped at MaxResultBytes; None is null.
func ExportResult(ctx context.Context, v starlark.Value) (any, error) {
	var buf bytes.Buffer
	if err := EncodeJSON(ctx, &buf, v, 0); err != nil {
		return nil, err
	}
	return buf.String(), nil
}

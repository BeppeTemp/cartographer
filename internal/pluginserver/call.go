package pluginserver

// This file is the runtime host of a server tool call: it runs one tool that a
// plugin's server.star registered, under the permissions the manifest declared
// as the operator's pin narrowed or widened them, one call at a time per
// process. It runs a tool Meridian serves, and an export a tool of another
// plugin calls through plugins.call.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// Request is one call of a tool of a server script.
type Request struct {
	Plugin, Version string // for the log prefix and the User-Agent
	Tool            string // the registered name
	Params          json.RawMessage

	// Permissions are the server side's, as the manifest declares them (nil is
	// none); the effective ones are made here from them and the pin.
	Permissions *core.Permissions
	Declared    map[string]core.Setting
	Values      map[string]any

	// The pin: AllowHosts counts only when the manifest says operator_hosts;
	// AllowPrivateHosts is the operator's half of the private grant (the
	// manifest's net_private is the other); CallTimeout covers the wait for
	// the slot and the call, zero is starcore.ToolTimeout.
	AllowHosts        []string
	AllowPrivateHosts []string
	AllowInsecureHTTP bool
	CallTimeout       time.Duration

	// KB reaches the KB of the call; nil means none is reachable. ReadOnlyKB
	// limits kb.call to read-only tools; a tool registered writes=False has
	// that limit whatever this says.
	KB         starcore.KBCaller
	ReadOnlyKB bool
	// Caller names who made the call, for kb.caller(): id, kind, client.
	Caller map[string]string
	// KBName names the KB of the call: the state module keeps one store per
	// plugin and KB. Empty means no store.
	KBName string
	// KBReadOnly limits kb.call to read-only tools without the session being
	// read-only: the narrowing an export inherits from a writes=False tool or
	// export that called it.
	KBReadOnly bool

	// Depends are the manifest's depends, the plugins plugins.call may reach;
	// Chain the plugin calls that led to this one; Plugins resolves them. Nil
	// Plugins means plugins.call reaches none.
	Depends map[string]string
	Chain   []starcore.ChainFrame
	// PluginCalls is the chain's plugins.call counter (starcore.PluginCall.Calls).
	PluginCalls *int
	Plugins     starcore.PluginCaller

	// Log receives log.* and print; nil discards.
	Log io.Writer
}

// Slots: one per plugin, at most maxConcurrentScripts across plugins. Two
// calls of one plugin never run together, so a script never meets another call
// of its own program; calls of different plugins do, so a long call of one (a
// model generation, an HTTP wait) does not hold every other plugin's script.
//
// The heap watchdog samples the whole process (starcore/limits.go): a script
// running beside another sees the other's allocations in its growth. That only
// tightens the cap (the process still grows at most MaxHeapGrowth above the
// baseline of any running call); its cost is a script cancelled for its
// neighbour's memory, which the watchdog's message says. The global cap keeps
// that rare.
const maxConcurrentScripts = 4

var slots = struct {
	mu        sync.Mutex
	perPlugin map[string]chan struct{}
	global    chan struct{}
}{perPlugin: map[string]chan struct{}{}, global: make(chan struct{}, maxConcurrentScripts)}

func pluginSlot(plugin string) chan struct{} {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	c := slots.perPlugin[plugin]
	if c == nil {
		c = make(chan struct{}, 1)
		slots.perPlugin[plugin] = c
	}
	return c
}

// acquireSlot takes the plugin's slot, then one of the global ones, always in
// that order; release gives them back. It fails cancelled when the caller gave
// up, busy when the deadline ended the wait.
func acquireSlot(ctx context.Context, plugin string) (release func(), err error) {
	own := pluginSlot(plugin)
	select {
	case own <- struct{}{}:
	case <-ctx.Done():
		if err := cancelledWait(ctx); err != nil {
			return nil, err
		}
		return nil, &starcore.CallError{Kind: starcore.LimitExceeded, Msg: "busy: another call of this plugin is running and its slot did not free in time"}
	}
	select {
	case slots.global <- struct{}{}:
	case <-ctx.Done():
		<-own
		if err := cancelledWait(ctx); err != nil {
			return nil, err
		}
		return nil, &starcore.CallError{Kind: starcore.LimitExceeded, Msg: fmt.Sprintf("busy: %d plugin calls are running and none ended in time", maxConcurrentScripts)}
	}
	return func() { <-slots.global; <-own }, nil
}

type slotHeld struct{}

// cancelledWait is the error of a wait for a slot that the caller gave up; nil
// when the deadline ended it, which is the busy case.
func cancelledWait(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &starcore.CallError{Kind: starcore.Cancelled, Msg: "cancelled"}
	}
	return nil
}

// specHook is a seam of the tests of this package: it edits the call's spec
// (the network seams). Production never sets it, and nothing outside the
// package can.
var specHook func(*starcore.CallSpec)

// EffectivePermissions is what a call may do: the manifest's, with the
// operator's hosts added to net only when the manifest asks for operator_hosts.
// The manifest is not changed. A server has no files and no env of its own
// beyond the manifest's list.
func EffectivePermissions(m *core.Permissions, allowHosts []string) *core.Permissions {
	var p core.Permissions
	if m != nil {
		p = *m
	}
	p.Files = nil
	p.Net = append([]string(nil), p.Net...)
	if m.OperatorHostsOn() {
		p.Net = append(p.Net, allowHosts...)
	}
	return &p
}

// lookupEnv reads the process environment, and never a Cartographer variable
// whatever the manifest lists: those hold the server's tokens.
func lookupEnv(name string) (string, bool) {
	if strings.HasPrefix(name, "CARTOGRAPHER_") {
		return "", false
	}
	return os.LookupEnv(name)
}

// kbExt is the state of the kb module in a call.
type kbExt struct {
	kb    *starcore.KBState
	state *stateStore
}

func (x *kbExt) KB() *starcore.KBState { return x.kb }

// State is the plugin's store on the KB of the call; none without a KB.
func (x *kbExt) State() starcore.StateStore {
	if x.state == nil {
		return nil
	}
	return x.state
}

// RunTool runs a tool of the script and returns the text of its result. The error,
// when there is one, is a *starcore.CallError. The wait for the slot counts in
// the call's timeout: past it the call fails busy and no script ran.
func (p *ScriptProgram) RunTool(ctx context.Context, req Request) (string, error) {
	return p.run(ctx, KindTool, req)
}

// RunExport runs an export of the script for a plugin that depends on it and
// returns its result as JSON. It is RunTool's call with the export's own
// registration: the callee's permissions, settings, pin and KB access, and a
// slot the caller already holds.
func (p *ScriptProgram) RunExport(ctx context.Context, req Request) (string, error) {
	return p.run(ctx, KindExport, req)
}

func (p *ScriptProgram) run(ctx context.Context, kind string, req Request) (string, error) {
	timeout := req.CallTimeout
	if timeout <= 0 {
		timeout = starcore.ToolTimeout
	}
	// The pin's timeout is a ceiling: a nested call's context already carries
	// the caller's deadline, and the earlier of the two wins.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A call that holds a slot and calls another script (an export, of its own
	// plugin or of a dependency) runs inside it: it waits on no slot again, so a
	// chain never deadlocks on slots its own frames hold.
	if ctx.Value(slotHeld{}) == nil {
		release, err := acquireSlot(ctx, req.Plugin)
		if err != nil {
			return "", err
		}
		defer release()
		ctx = context.WithValue(ctx, slotHeld{}, true)
	}
	var writes bool
	regs := p.Tools()
	if kind == KindExport {
		regs = p.Exports()
	}
	for _, r := range regs {
		if r.Name == req.Tool {
			writes = r.Writes
		}
	}
	// A registration that does not write reads only, whoever calls it; the
	// narrowing of the caller is never cleared.
	kbRO := req.KBReadOnly || !writes
	spec := starcore.CallSpec{
		Kind: kind, Name: req.Tool, Plugin: req.Plugin, Version: req.Version,
		Perms: EffectivePermissions(req.Permissions, req.AllowHosts), Declared: req.Declared, Values: req.Values,
		LookupEnv: lookupEnv, PrivateHosts: req.AllowPrivateHosts, InsecureHTTP: req.AllowInsecureHTTP, HostSide: core.SideServer,
		Log:    req.Log,
		Steps:  starcore.MaxCallStepsTool, // the deadline is the context's, set above
		Arg:    starcore.ToolArgFunc(req.Params),
		Result: starcore.ToolResultFunc,
		Plugins: &starcore.PluginsState{Caller: req.Plugins, Depends: req.Depends, Chain: req.Chain, Calls: req.PluginCalls,
			ReadOnly: req.ReadOnlyKB, KBReadOnly: kbRO},
		Ext: func(*starcore.CallCtx) any {
			// A server script reaches core tools only (the adapter refuses a plugin's), so
			// every name is a core tool for the server_depends check.
			st := &starcore.KBState{Caller: req.KB, Who: req.Caller, ReadOnly: req.ReadOnlyKB || kbRO, CoreTool: func(string) bool { return true }}
			if !req.ReadOnlyKB && kbRO {
				st.Why = "this " + kind + " is registered writes=False or was called by one"
			}
			return &kbExt{kb: st, state: storeFor(req.Plugin, req.KBName)}
		},
	}
	if kind == KindExport {
		spec.Result = starcore.ExportResult
	}
	if specHook != nil {
		specHook(&spec)
	}
	out, err := p.Invoke(ctx, spec)
	if err != nil {
		return "", err
	}
	text, ok := out.(string)
	if !ok {
		return "", &starcore.CallError{Kind: starcore.Internal, Msg: fmt.Sprintf("a result is %T, not text", out)}
	}
	return text, nil
}

package pluginserver

// This file is the runtime host of a server tool call: it runs one tool that a
// plugin's server.star registered, under the permissions the manifest declared
// as the operator's pin narrowed or widened them, one call at a time per
// process. Nothing calls it yet: serving the tools is a later change.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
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

	// Log receives log.* and print; nil discards.
	Log io.Writer
}

// slot is the process-wide slot: a plugin call runs alone, because the heap
// watchdog samples the whole process (a second script's allocations would
// count against the first) and so a script never meets another's state. It
// serialises scripts only: the core tools of other callers run beside a script,
// and their allocations count against its heap cap too (an approximation the
// cap documents, starcore/limits.go).
var slot = make(chan struct{}, 1)

type slotHeld struct{}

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
type kbExt struct{ kb *starcore.KBState }

func (x *kbExt) KB() *starcore.KBState { return x.kb }

// RunTool runs a tool of the script and returns the text of its result. The error,
// when there is one, is a *starcore.CallError. The wait for the slot counts in
// the call's timeout: past it the call fails busy and no script ran.
func (p *ScriptProgram) RunTool(ctx context.Context, req Request) (string, error) {
	timeout := req.CallTimeout
	if timeout <= 0 {
		timeout = starcore.ToolTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A call that holds the slot and calls another script (an export) does not
	// wait on it again.
	if ctx.Value(slotHeld{}) == nil {
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
			ctx = context.WithValue(ctx, slotHeld{}, true)
		case <-ctx.Done():
			return "", &starcore.CallError{Kind: starcore.LimitExceeded, Msg: "busy: another plugin call is running and the slot did not free in time"}
		}
	}
	var writes bool
	for _, r := range p.Tools() {
		if r.Name == req.Tool {
			writes = r.Writes
		}
	}
	spec := starcore.CallSpec{
		Kind: KindTool, Name: req.Tool, Plugin: req.Plugin, Version: req.Version,
		Perms: EffectivePermissions(req.Permissions, req.AllowHosts), Declared: req.Declared, Values: req.Values,
		LookupEnv: lookupEnv, PrivateHosts: req.AllowPrivateHosts, InsecureHTTP: req.AllowInsecureHTTP, HostSide: core.SideServer,
		Log:    req.Log,
		Steps:  starcore.MaxCallStepsTool, // the deadline is the context's, set above
		Arg:    starcore.ToolArgFunc(req.Params),
		Result: starcore.ToolResultFunc,
		Ext: func(*starcore.CallCtx) any {
			st := &starcore.KBState{Caller: req.KB, ReadOnly: req.ReadOnlyKB || !writes}
			if !req.ReadOnlyKB && !writes {
				st.Why = "this tool is registered writes=False"
			}
			return &kbExt{kb: st}
		},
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
		return "", &starcore.CallError{Kind: starcore.Internal, Msg: fmt.Sprintf("a tool result is %T, not text", out)}
	}
	return text, nil
}

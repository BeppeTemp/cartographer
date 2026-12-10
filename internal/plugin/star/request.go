package star

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
	"io"
	"time"

	"go.starlark.net/starlark"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// Host is what a call may reach outside the interpreter: the adapters of the
// capability modules.
type Host struct {
	// LookupEnv reads the environment for env.get; nil is os.LookupEnv. The
	// manifest's list is checked before it is asked.
	LookupEnv func(string) (string, bool)
	// Home, ConfigDir and CacheDir place files.*: the home directory every
	// path stays under and the user's config and cache directories, whose
	// "cartographer" directory is denied. Empty is the OS's.
	Home, ConfigDir, CacheDir string
	// KB reaches the KB's tools for kb.call; nil means no KB is reachable
	// (kb.call fails, saying so).
	KB KBCaller
	// Plugins reaches the exports of the plugin's dependencies for
	// plugins.call; nil means none is reachable.
	Plugins starcore.PluginCaller
	// CoreTool says whether a name is a core tool of the server; with a KB that
	// can list the server plugins it turns on the server_depends check.
	CoreTool func(string) bool
}

// Request is one call of a registered function.
type Request struct {
	Kind   string // KindCommand, KindTool, KindEvent or KindExport
	Name   string // the command or tool name, or the event
	Plugin string // the plugin's name, for the log prefix
	// Version is the plugin's version, sent in http.request's User-Agent.
	Version string

	// Args are a command's arguments; Params a tool's arguments, a JSON
	// object validated against the tool's schema; Event the fields of an
	// event's ctx.
	Args   []string
	Params json.RawMessage
	Event  map[string]any

	// ReadOnly is a read-only session: files.write and files.remove are
	// denied and kb.call is limited to read-only tools, whatever the manifest
	// grants.
	ReadOnly bool
	// KBReadOnly limits kb.call to read-only tools without touching files.*: a
	// tool registered writes=False is advertised read-only to the client, so it
	// must not write through the KB whatever the manifest grants.
	KBReadOnly bool

	// Depends are the manifest's depends, the plugins plugins.call may reach,
	// and Chain the plugin calls that led to this one (an export's callers).
	Depends map[string]string
	// ServerDepends are the manifest's server_depends: the server plugins
	// whose tools kb.call may reach, checked at the call.
	ServerDepends map[string]string
	Chain         []starcore.ChainFrame
	// PluginCalls is the call counter of the chain an export is called in
	// (starcore.PluginCall.Calls); nil for a top-level call.
	PluginCalls *int

	// Permissions are the manifest's, nil for none.
	Permissions *core.Permissions
	// Declared are the manifest's settings and Values the user's; Call types
	// them, applies the defaults and hands the script `settings`.
	Declared map[string]core.Setting
	Values   map[string]any

	Host Host
	// Stdout receives a command's print; Log receives log.* and, for a tool
	// or an event, print (a bridge's stdout is protocol). Nil discards.
	Stdout, Log io.Writer
}

// Result is what a call returned.
type Result struct {
	// Text is a tool's result text, or a command's printed string.
	Text string
	// ExitCode is a command's exit code.
	ExitCode int
}

// Call runs one registered function on a fresh thread and returns its result.
// The error, when there is one, is a *CallError. Calls are independent: they
// share only the program's sources.
func (p *Program) Call(ctx context.Context, req Request) (Result, error) {
	return p.exec(ctx, p.spec(req, defaultSteps(req.Kind)))
}

// defaultSteps is the step cap of a call by kind: a command is the user's own
// run, a tool or an event a bridge request or a hook.
func defaultSteps(kind string) uint64 {
	if kind == KindCommand {
		return MaxCallStepsCommand
	}
	return MaxCallStepsTool
}

// exec runs a spec and reads its value as a Result.
func (p *Program) exec(ctx context.Context, spec starcore.CallSpec) (Result, error) {
	v, err := p.Invoke(ctx, spec)
	if err != nil {
		return Result{}, err
	}
	return v.(Result), nil
}

// spec translates the request into the runtime's CallSpec: what a command, a
// tool or an event is given, how its result is read and which state the
// client-only modules (files, kb) hold are decided here; the runtime (call.go
// in starcore) knows none of them.
func (p *Program) spec(req Request, steps uint64) starcore.CallSpec {
	return starcore.CallSpec{
		Kind: req.Kind, Name: req.Name, Plugin: req.Plugin, Version: req.Version,
		Perms: req.Permissions, Declared: req.Declared, Values: req.Values,
		LookupEnv: req.Host.LookupEnv, Log: req.Log, Stdout: req.Stdout,
		PrintToStdout: req.Kind == KindCommand,
		Timeout:       timeout(req.Kind),
		Steps:         steps,
		Plugins: &starcore.PluginsState{Caller: req.Host.Plugins, Depends: req.Depends, Chain: req.Chain, Calls: req.PluginCalls,
			ReadOnly: req.ReadOnly, KBReadOnly: req.KBReadOnly},
		Arg: func(reg *Registration) (starlark.Tuple, error) { return argument(reg, req) },
		Result: func(ctx context.Context, v starlark.Value) (any, error) {
			return result(ctx, req.Kind, v)
		},
		Ext: func(cc *starcore.CallCtx) any {
			x := &clientExt{}
			x.files = &filesState{cc: cc, host: req.Host, readOnly: req.ReadOnly}
			x.kb = &starcore.KBState{Caller: req.Host.KB, ReadOnly: req.ReadOnly || req.KBReadOnly, ServerDepends: req.ServerDepends, CoreTool: req.Host.CoreTool}
			if !req.ReadOnly && req.KBReadOnly {
				x.kb.Why = "this tool is registered writes=False"
			}
			return x
		},
	}
}

// clientExt is the state of the client-only modules in a call's callCtx.
type clientExt struct {
	files *filesState
	kb    *starcore.KBState
}

func filesOf(c *starcore.CallCtx) *filesState { return c.Ext.(*clientExt).files }

// KB makes clientExt a starcore.KBHolder: kb.call finds its state here.
func (x *clientExt) KB() *starcore.KBState { return x.kb }

func timeout(kind string) time.Duration {
	switch kind {
	case KindTool, KindExport:
		return ToolTimeout
	case KindEvent:
		return EventTimeout
	}
	return 0
}

// argument is the single value the impl is called with: a list of strings for a
// command, the validated arguments as a dict for a tool, a ctx struct for an event.
func argument(reg *Registration, req Request) (starlark.Tuple, error) {
	switch req.Kind {
	case KindCommand:
		v, _ := starcore.ToStarlark(req.Args)
		return starlark.Tuple{v}, nil
	case KindTool, KindExport:
		args, err := starcore.ToolArguments(reg, req.Params)
		if err != nil {
			return nil, &CallError{Kind: Failed, Msg: err.Error()}
		}
		v, err := starcore.ToStarlark(args)
		if err != nil {
			return nil, &CallError{Kind: Failed, Msg: err.Error()}
		}
		return starlark.Tuple{v}, nil
	case KindEvent:
		v, err := starcore.CtxStruct(req.Event)
		if err != nil {
			return nil, &CallError{Kind: Internal, Msg: err.Error()}
		}
		return starlark.Tuple{v}, nil
	}
	return nil, &CallError{Kind: Internal, Msg: fmt.Sprintf("unknown call kind %q", req.Kind)}
}

func result(ctx context.Context, kind string, v starlark.Value) (Result, error) {
	switch kind {
	case KindEvent:
		return Result{}, nil
	case KindCommand:
		switch x := v.(type) {
		case starlark.NoneType:
			return Result{}, nil
		case starlark.Int:
			n, ok := x.Int64()
			if !ok || n < 0 || n > 255 {
				return Result{}, &CallError{Kind: Failed, Msg: fmt.Sprintf("a command returns an exit code from 0 to 255, got %s", x)}
			}
			return Result{ExitCode: int(n)}, nil
		case starlark.String:
			return textResult(string(x))
		}
		return Result{}, &CallError{Kind: Failed, Msg: fmt.Sprintf("a command returns None, an int or a string, not %s", v.Type())}
	}
	if kind == KindExport {
		j, err := starcore.ExportResult(ctx, v)
		if err != nil {
			return Result{}, err
		}
		return Result{Text: j.(string)}, nil
	}
	text, err := starcore.ToolResultText(ctx, v)
	if err != nil {
		return Result{}, err
	}
	return Result{Text: text}, nil
}

// textResult wraps a size-capped command text as a Result.
func textResult(s string) (Result, error) {
	s, err := starcore.CapText(s)
	if err != nil {
		return Result{}, err
	}
	return Result{Text: s}, nil
}

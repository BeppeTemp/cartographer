package starcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore/internal/seam"
	"go.starlark.net/lib/json"
	"go.starlark.net/lib/math"
	"go.starlark.net/lib/time"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

type phase int

const (
	phaseLoad phase = iota + 1
	phaseCall
)

// ctxKey is the thread-local that holds the *CallCtx of a run.
const ctxKey = "cartographer.plugin.ctx"

// CallCtx is what a run knows besides its Starlark values; one per thread, and
// threads are never shared. The modules read it when they are called, not when
// they are created, because a Starlark function keeps the predeclared names of
// the load that made it (the trap the package comment names).
type CallCtx struct {
	phase phase
	reg   *Registry // only while loading plugin.star

	// The rest is set for a CALL only.
	Plugin string
	Log    io.Writer // the call's log sink: log.* and, for a tool or event, print
	Ctx    context.Context
	// perms are the manifest's granted permissions; the capability modules of
	// the following changes read them here, never from the script.
	Perms *core.Permissions

	LookupEnv func(string) (string, bool)
	net       *netState
	// plugins is the state of plugins.call (CallSpec.Plugins), nil for none.
	plugins *PluginsState
	// ext is the state the host's own modules keep for the call (Ext of the
	// CallSpec): the runtime never reads it.
	Ext any
}

func CtxOf(thread *starlark.Thread) *CallCtx {
	c, _ := thread.Local(ctxKey).(*CallCtx)
	return c
}

// loading reports whether thread is running plugin.star's LOAD.
func loading(thread *starlark.Thread) *CallCtx {
	if c := CtxOf(thread); c != nil && c.phase == phaseLoad {
		return c
	}
	return nil
}

// pureModules are the modules without effects. time.now reads the clock, so it
// fails while loading: the registered set must not depend on it.
func pureModules() starlark.StringDict {
	tm := maps.Clone(time.Module.Members)
	tm["now"] = starlark.NewBuiltin("now", func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if loading(thread) != nil {
			return nil, errors.New("time.now is not available while plugin.star loads: what a plugin registers must not depend on the clock")
		}
		return starlark.Call(thread, time.Module.Members["now"], args, kwargs)
	})
	jm := maps.Clone(json.Module.Members)
	jm["decode"] = boundedDecode(json.Module.Members["decode"])
	// Every member that renders a value is bounded: json.indent takes a text,
	// not a value, and json.decode is bounded by its text above.
	jm["encode"] = boundedRender(json.Module.Members["encode"])
	jm["encode_indent"] = boundedRender(json.Module.Members["encode_indent"])
	return starlark.StringDict{
		"str":   boundedRender(starlark.Universe["str"]),
		"repr":  boundedRender(starlark.Universe["repr"]),
		"print": boundedRender(starlark.Universe["print"]),
		"fail":  boundedRender(starlark.Universe["fail"]),
		"range": boundedRange(starlark.Universe["range"]),
		"json":  &starlarkstruct.Module{Name: "json", Members: jm},
		"math":  &starlarkstruct.Module{Name: "math", Members: maps.Clone(math.Module.Members)},
		"time":  &starlarkstruct.Module{Name: "time", Members: tm},
	}
}

// boundedDecode is json.decode with a nesting cap. The library's parser is
// recursive, and a Go stack overflow is a fatal error no recover catches, so a
// text nested past MaxJSONDepth is refused before it is parsed.
func boundedDecode(orig starlark.Value) starlark.Value {
	return starlark.NewBuiltin("json.decode", func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var text starlark.Value
		if len(args) > 0 {
			text = args[0]
		} else {
			for _, kv := range kwargs {
				if k, ok := kv[0].(starlark.String); ok && k == "x" {
					text = kv[1]
				}
			}
		}
		if t, ok := text.(starlark.String); ok && jsonDepthOver(string(t), MaxJSONDepth) {
			return nil, fmt.Errorf("json.decode: the text is nested more than %d levels", MaxJSONDepth)
		}
		return starlark.Call(thread, orig, args, kwargs)
	})
}

// boundedRender wraps a builtin that renders a value by recursing in Go (str,
// repr, print, fail, json.encode, json.encode_indent): every positional and
// keyword argument is checked, so a keyword form cannot bypass it, and a value
// nested past MaxJSONDepth, or one that expands to more than MaxRenderNodes
// nodes (x = [x, x] again and again), is refused first.
// A script builds such a value in a loop within its steps, and the overflow of
// the Go stack is a fatal error no recover catches.
func boundedRender(orig starlark.Value) starlark.Value {
	name := orig.(*starlark.Builtin).Name()
	return starlark.NewBuiltin(name, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		for _, a := range args {
			if err := checkRenderable(a); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		for _, kv := range kwargs {
			if err := checkRenderable(kv[1]); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		return starlark.Call(thread, orig, args, kwargs)
	})
}

// checkRenderable walks v without recursion. A container met again on the path
// it is being walked on is a cycle, which str and repr print as [...] and
// json.encode refuses itself, so it is not followed.
func checkRenderable(root starlark.Value) error {
	type frame struct {
		v     starlark.Value
		depth int
		exit  bool
	}
	stack := []frame{{v: root}}
	onPath := map[starlark.Value]bool{}
	visited := 0
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if f.exit {
			delete(onPath, f.v)
			continue
		}
		if visited++; visited > MaxRenderNodes {
			return fmt.Errorf("the value expands to more than %d nodes", MaxRenderNodes)
		}
		if f.depth > MaxJSONDepth {
			return fmt.Errorf("the value is nested more than %d levels", MaxJSONDepth)
		}
		var kids []starlark.Value
		switch x := f.v.(type) {
		case *starlark.List:
			if onPath[x] {
				continue
			}
			for i := 0; i < x.Len(); i++ {
				kids = append(kids, x.Index(i))
			}
		case *starlark.Dict:
			if onPath[x] {
				continue
			}
			for _, kv := range x.Items() {
				kids = append(kids, kv[0], kv[1])
			}
		case *starlark.Set:
			if onPath[x] {
				continue
			}
			it := x.Iterate()
			var e starlark.Value
			for it.Next(&e) {
				kids = append(kids, e)
			}
			it.Done()
		case starlark.Tuple:
			kids = x
		case starlark.String:
			continue
		case starlark.HasAttrs:
			// A struct or a module: its fields are walked like a dict's values.
			if onPath[f.v] {
				continue
			}
			for _, n := range x.AttrNames() {
				if v, err := x.Attr(n); err == nil && v != nil {
					kids = append(kids, v)
				}
			}
		default:
			continue
		}
		if _, ptr := f.v.(starlark.Tuple); !ptr {
			onPath[f.v] = true
			stack = append(stack, frame{v: f.v, exit: true})
		}
		for _, k := range kids {
			stack = append(stack, frame{v: k, depth: f.depth + 1})
		}
	}
	return nil
}

// jsonDepthOver reports whether the brackets of s, outside its strings, nest
// deeper than max.
func jsonDepthOver(s string, max int) bool {
	depth, inString := 0, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inString:
			if c == '\\' {
				i++
			} else if c == '"' {
				inString = false
			}
		case c == '"':
			inString = true
		case c == '[' || c == '{':
			if depth++; depth > max {
				return true
			}
		case c == ']' || c == '}':
			depth = max0(depth - 1)
		}
	}
	return false
}

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

// boundedRange is range refusing a sequence longer than MaxRangeLen. A builtin
// that iterates one (max, sorted, list, any, ...) loops in Go, where neither the
// step cap nor a cancellation is looked at, so the length is the bound; a slice
// of a range is never longer than it.
func boundedRange(orig starlark.Value) starlark.Value {
	return starlark.NewBuiltin("range", func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		v, err := starlark.Call(thread, orig, args, kwargs)
		if err != nil {
			return nil, err
		}
		if seq, ok := v.(starlark.Sequence); ok && seq.Len() > MaxRangeLen {
			return nil, fmt.Errorf("range: the length is over %d", MaxRangeLen)
		}
		return v, nil
	})
}

func capabilityModules(settings *settingsValue) starlark.StringDict {
	return starlark.StringDict{"settings": settings, "log": logModule(), "http": httpModule(), "env": envModule()}
}

// logModule writes to the call's log sink, never to stdout (a bridge's stdout
// is protocol). While loading there is no sink: the registered set must not
// depend on a side effect.
func logModule() *starlarkstruct.Module {
	m := &starlarkstruct.Module{Name: "log", Members: starlark.StringDict{}}
	for _, level := range []string{"info", "warn", "error"} {
		full := "log." + level
		m.Members[level] = starlark.NewBuiltin(full, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var msg string
			if err := starlark.UnpackPositionalArgs(full, args, kwargs, 1, &msg); err != nil {
				return nil, err
			}
			c := CtxOf(thread)
			if c == nil || c.phase != phaseCall {
				return nil, fmt.Errorf("%s is not available while plugin.star loads: it only registers commands, tools and events", full)
			}
			prefix := "plugin " + c.Plugin + ": "
			if level != "info" {
				prefix += level + ": "
			}
			emit(c.Log, prefix, msg)
			return starlark.None, nil
		})
	}
	return m
}

// InCallPhase puts a bare thread in the CALL phase: the seam of tests that call
// a registered function outside Invoke, gated by the token only startest holds.
func InCallPhase(_ seam.Gate, t *starlark.Thread) { t.SetLocal(ctxKey, &CallCtx{phase: phaseCall}) }

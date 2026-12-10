package starcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// KBCaller is what kb.call reaches: the KB's tools through one adapter per
// surface (the command line and the bridge). Both must be built on the same
// read-only decision, the server's own annotation: see MCPKB.
type KBCaller interface {
	// Call runs a tool and returns the text of its result; a tool that
	// answers with an error returns it as the error.
	Call(ctx context.Context, tool string, args map[string]any) (string, error)
	// ReadOnly reports whether the server annotates the tool read-only. An
	// unknown tool is false, never an error: absent annotation means write.
	ReadOnly(ctx context.Context, tool string) (bool, error)
}

// KBState is the KB access of one call. The host builds it in its Ext, which
// implements KBHolder; the client's is in internal/plugin/star, the server's
// answers for the KB of the call.
type KBState struct {
	Caller   KBCaller
	ReadOnly bool
	// Why names what made the call read-only when it is not the session.
	Why string
}

// KBHolder is what a call's Ext implements for kb.call to find its state.
type KBHolder interface {
	KB() *KBState
}

// KBModule is the kb module: kb.call(tool, **args). A host adds it to
// Options.Extra, with an Ext that is a KBHolder.
func KBModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "kb", Members: starlark.StringDict{
		"call": starlark.NewBuiltin("kb.call", kbCall),
	}}
}

// kbCall is kb.call(tool, **args), or kb.call(tool, {args}). The gate is the
// plugin's declared limit, not the security boundary: the server still holds
// the token's scopes and the session's access.
func kbCall(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	c, err := CallPhase(thread, b.Name())
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, errors.New("kb.call: missing the tool name")
	}
	tool, ok := starlark.AsString(args[0])
	if !ok {
		return nil, fmt.Errorf("kb.call: the tool name must be a string, not %s", args[0].Type())
	}
	var named *starlark.Dict
	switch len(args) {
	case 1:
	case 2:
		d, ok := args[1].(*starlark.Dict)
		if !ok {
			return nil, fmt.Errorf("kb.call: the second positional argument must be a dict, not %s", args[1].Type())
		}
		named = d
	default:
		return nil, errors.New("kb.call: takes the tool name and at most one dict of arguments")
	}
	mode := ""
	if c.Perms != nil {
		mode = c.Perms.KB
	}
	if mode != "read" && mode != "write" {
		return nil, DeniedErr("kb.call needs permissions.kb in the manifest")
	}
	h, ok := c.Ext.(KBHolder)
	if !ok || h.KB() == nil {
		return nil, errors.New("kb.call: no KB is reachable from here")
	}
	k := h.KB()
	if k.ReadOnly {
		mode = "read" // a read-only session is read whatever the manifest says
	}
	if k.Caller == nil {
		return nil, errors.New("kb.call: no KB is reachable from here")
	}
	// The gate decides on the exact name the server will receive: no
	// normalisation, so a different case or a padded name is an unknown tool.
	if mode == "read" {
		ro, err := k.Caller.ReadOnly(c.Ctx, tool)
		if err != nil {
			return nil, fmt.Errorf("kb.call: %s", client.Escape(err.Error()))
		}
		if !ro {
			why := "this session is read-only"
			if k.Why != "" {
				why = k.Why
			}
			if !k.ReadOnly {
				why = "permissions.kb is read"
			}
			return nil, DeniedErr("kb.call: %q is not a read-only tool and %s", tool, why)
		}
	}

	argv, err := callArguments(c.Ctx, "kb.call", named, kwargs)
	if err != nil {
		return nil, err
	}

	text, err := k.Caller.Call(c.Ctx, tool, argv)
	if err != nil {
		return nil, fmt.Errorf("kb.call: %s", client.Escape(err.Error()))
	}
	if len(text) > MaxResultBytes {
		return nil, LimitErr("kb.call: the result of %q is over the %d byte cap", tool, MaxResultBytes)
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) == nil && !dec.More() {
		if sv, err := ToStarlark(v); err == nil {
			return sv, nil
		}
	}
	return starlark.String(text), nil
}

// callArguments is the JSON object of a call made as f(name, {args}, **kwargs):
// the dict and the keywords, each key a string and given once.
func callArguments(ctx context.Context, fn string, named *starlark.Dict, kwargs []starlark.Tuple) (map[string]any, error) {
	argv := map[string]any{}
	if named != nil {
		m, err := jsonArgs(ctx, fn, named)
		if err != nil {
			return nil, err
		}
		argv = m
	}
	if len(kwargs) > 0 {
		kd := starlark.NewDict(len(kwargs))
		for _, kv := range kwargs {
			_ = kd.SetKey(kv[0], kv[1])
		}
		m, err := jsonArgs(ctx, fn, kd)
		if err != nil {
			return nil, err
		}
		for key, v := range m {
			if _, dup := argv[key]; dup {
				return nil, fmt.Errorf("%s: argument %q is given twice", fn, key)
			}
			argv[key] = v
		}
	}
	return argv, nil
}

// jsonArgs turns a Starlark dict into a tool's arguments; keys must be strings.
func jsonArgs(ctx context.Context, fn string, d *starlark.Dict) (map[string]any, error) {
	for _, k := range d.Keys() {
		if _, ok := k.(starlark.String); !ok {
			return nil, fmt.Errorf("%s: argument names must be strings, not %s", fn, k.Type())
		}
	}
	var buf bytes.Buffer
	if err := EncodeJSON(ctx, &buf, d, 0); err != nil {
		var ce *CallError
		if errors.As(err, &ce) {
			return nil, fmt.Errorf("%s: arguments: %s", fn, ce.Msg)
		}
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		return nil, fmt.Errorf("%s: arguments: %v", fn, err)
	}
	return m, nil
}

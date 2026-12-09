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

// The kb module: kb.call, shared by the client's plugin.star and the server's
// server.star. Each host supplies its KBCaller; the read-only rule is here once.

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

// KBAccess is the KB access of one call (CallSpec.KB): what kb.call reaches
// and whether it is limited to read-only tools.
type KBAccess struct {
	Caller   KBCaller
	ReadOnly bool
	// Why names what made the call read-only when it is not the session.
	Why string
}

// KBModule is the predeclared names a host that offers kb.call adds
// (Options.Extra): the client's plugin.star and the server's server.star.
func KBModule() starlark.StringDict {
	return starlark.StringDict{"kb": &starlarkstruct.Module{Name: "kb", Members: starlark.StringDict{
		"call": starlark.NewBuiltin("kb.call", kbCall),
	}}}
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
	k := c.kb
	if k == nil {
		k = &KBAccess{}
	}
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

	argv := map[string]any{}
	if named != nil {
		m, err := jsonArgs(c.Ctx, named)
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
		m, err := jsonArgs(c.Ctx, kd)
		if err != nil {
			return nil, err
		}
		for key, v := range m {
			if _, dup := argv[key]; dup {
				return nil, fmt.Errorf("kb.call: argument %q is given twice", key)
			}
			argv[key] = v
		}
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

// jsonArgs turns a Starlark dict into a tool's arguments; keys must be strings.
func jsonArgs(ctx context.Context, d *starlark.Dict) (map[string]any, error) {
	for _, k := range d.Keys() {
		if _, ok := k.(starlark.String); !ok {
			return nil, fmt.Errorf("kb.call: argument names must be strings, not %s", k.Type())
		}
	}
	var buf bytes.Buffer
	if err := EncodeJSON(ctx, &buf, d, 0); err != nil {
		var ce *CallError
		if errors.As(err, &ce) {
			return nil, fmt.Errorf("kb.call: arguments: %s", ce.Msg)
		}
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		return nil, fmt.Errorf("kb.call: arguments: %v", err)
	}
	return m, nil
}

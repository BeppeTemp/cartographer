package starcore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	starjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
)

// Registry collects what plugin.star registers while it loads.
type Registry struct {
	regs []Registration
	seen map[string]bool
}

// Add records a registration under a key that must be unique.
func (r *Registry) Add(reg Registration, key string) error {
	if r.seen[key] {
		return fmt.Errorf("%s is registered twice", key)
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	r.seen[key] = true
	r.regs = append(r.regs, reg)
	return nil
}

// Registering is the first step of a registrar: the registry of the run that
// is loading plugin.star (an error anywhere else) and the position of the
// registering call, "file:line".
func Registering(thread *starlark.Thread, fn string) (*Registry, string, error) {
	c := loading(thread)
	if c == nil {
		return nil, "", fmt.Errorf("%s() can only run while plugin.star loads", fn)
	}
	f := thread.CallFrame(1)
	return c.reg, fmt.Sprintf("%s:%d", f.Pos.Filename(), f.Pos.Line), nil
}

// ImplFunc checks that v is a function defined in the plugin.
func ImplFunc(fn string, v starlark.Value) (*starlark.Function, error) {
	f, ok := v.(*starlark.Function)
	if !ok {
		return nil, fmt.Errorf("%s: impl must be a function defined in the plugin, not %s", fn, v.Type())
	}
	return f, nil
}

// CheckText checks a registration text (help, usage, description) against the cap.
func CheckText(fn, what, s string) error {
	switch {
	case s == "" && what != "usage":
		return fmt.Errorf("%s: %s is empty", fn, what)
	case len(s) > MaxRegistrationText || !utf8.ValidString(s):
		return fmt.Errorf("%s: %s is over %d bytes or not UTF-8", fn, what, MaxRegistrationText)
	}
	return nil
}

// ParamsSchema turns the params dict of a tool into the JSON of an object
// schema and checks it resolves, once, at load.
func ParamsSchema(thread *starlark.Thread, v starlark.Value) ([]byte, error) {
	if v == starlark.None {
		return []byte(`{"type":"object"}`), nil
	}
	if _, ok := v.(*starlark.Dict); !ok {
		return nil, fmt.Errorf("expected a dict (a JSON schema), got %s", v.Type())
	}
	enc, err := starlark.Call(thread, boundedRender(starjson.Module.Members["encode"]), starlark.Tuple{v}, nil)
	if err != nil {
		return nil, err
	}
	raw := []byte(string(enc.(starlark.String)))
	var head struct {
		Type any `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	if head.Type != "object" {
		return nil, errors.New(`the schema must have "type": "object"`)
	}
	var s jsonschema.Schema
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	if _, err := s.Resolve(&jsonschema.ResolveOptions{}); err != nil {
		return nil, err
	}
	return raw, nil
}

// ToolNameRe is the grammar of a tool's local name, on every side that
// registers tools; the served name adds the plugin's (plugin.ToolName).
var ToolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

// ToolRegistrar is the tool(name, impl, description, params={...},
// writes=False) builtin. A client's plugin.star and a server's server.star
// register tools by the same rule; kind is the Registration.Kind its host gives
// a tool.
func ToolRegistrar(kind string) *starlark.Builtin { return registrar("tool", kind, false) }

// AtlasToolRegistrar is ToolRegistrar plus the atlas=False keyword: a tool
// registered atlas=True (and writes=False) may be called by its plugin's Atlas page.
// Only a server side's tool has it: the shared registrar cannot tell a client's tool
// from a server's by kind (both are "tool"), so the host says it with this constructor.
func AtlasToolRegistrar(kind string) *starlark.Builtin { return registrar("tool", kind, true) }

// ExportRegistrar is export(name, impl, description, params={...},
// writes=False): a function the plugin offers to the plugins that depend on it
// (plugins.call), registered by the rule of a tool and called with JSON. It is
// never served as a tool.
func ExportRegistrar(kind string) *starlark.Builtin { return registrar("export", kind, false) }

func registrar(what, kind string, atlasKeyword bool) *starlark.Builtin {
	return starlark.NewBuiltin(what, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		reg, pos, err := Registering(thread, what)
		if err != nil {
			return nil, err
		}
		var name, desc string
		var impl, params starlark.Value = nil, starlark.None
		var writes, atlas bool
		unpack := []any{"name", &name, "impl", &impl, "description", &desc, "params?", &params, "writes?", &writes}
		if atlasKeyword {
			unpack = append(unpack, "atlas?", &atlas)
		}
		if err := starlark.UnpackArgs(what, args, kwargs, unpack...); err != nil {
			return nil, err
		}
		if !ToolNameRe.MatchString(name) {
			return nil, fmt.Errorf("%s: name %q must match %s", what, name, ToolNameRe)
		}
		fn, err := ImplFunc(what, impl)
		if err != nil {
			return nil, err
		}
		if err := CheckText(what, "description", desc); err != nil {
			return nil, err
		}
		if atlas && writes {
			return nil, fmt.Errorf("%s %s: atlas=True needs writes=False", what, name)
		}
		schema, err := ParamsSchema(thread, params)
		if err != nil {
			return nil, fmt.Errorf("%s %s: params: %w", what, name, err)
		}
		return starlark.None, reg.Add(Registration{Kind: kind, Name: name, Help: desc, Params: schema, Writes: writes, Atlas: atlas, Pos: pos, Impl: fn}, what+" "+name)
	})
}

// ToolOptions are the Options of an entry script whose registrations are
// tool(...) and export(...): a server side's server.star. The host names the
// entry and the two kinds, and links no Starlark itself (TestStarlarkIsConfined).
// Its tool alone takes atlas=True: a client's plugin.star registers its tools with
// ToolRegistrar, whose kind is the same string, and export never has it.
func ToolOptions(entry, kind, exportKind string) Options {
	// kb is a name the script may use: calling it works only in a call, never
	// while the script loads (CallPhase).
	return Options{Entry: entry, Registrars: starlark.StringDict{"tool": AtlasToolRegistrar(kind), "export": ExportRegistrar(exportKind)}, Extra: starlark.StringDict{"kb": KBModule(), "plugins": PluginsModule(), "state": StateModule(), "emit": PageEmitBuiltin()}}
}

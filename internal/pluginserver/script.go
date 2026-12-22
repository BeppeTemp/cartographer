package pluginserver

// This file is the server side of the Starlark runtime: the tool registrations
// of a plugin's server.star, the tools Meridian serves on the KBs the operator
// lists. The runtime is starcore, as for the Surveyor's recipes; this package
// only names the one registration a server script has.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// KindTool is the kind of a server tool registration. It is the client's word
// too: a tool is the same registration on both sides, served by a different
// host.
const KindTool = "tool"

// KindExport is a function the plugin offers to the server plugins that depend
// on it; it is never served as a tool.
const KindExport = "export"

// ScriptProgram is a loaded server.star.
type ScriptProgram struct{ *starcore.Script }

// LoadScript runs server.star once and reports what it registered; (nil, nil) when
// the tree has none. It reads server.star alone: a server script loads no file,
// so lib/, which belongs to the client side, is never handed to it.
func LoadScript(files []core.TreeFile) (*ScriptProgram, error) {
	var own []core.TreeFile
	for _, f := range files {
		if f.Path == core.ServerScript {
			own = append(own, f)
		}
	}
	s, err := starcore.LoadScript(own, starcore.ToolOptions(core.ServerScript, KindTool, KindExport))
	if s == nil || err != nil {
		return nil, err
	}
	return &ScriptProgram{s}, nil
}

// CheckScript is core.Options.CheckScripts for the server side: server.star
// must load.
func CheckScript(side core.Side, files []core.TreeFile) []string {
	if side != core.SideServer {
		return nil
	}
	if _, err := LoadScript(files); err != nil {
		return []string{err.Error()}
	}
	return nil
}

// UncallableParams says, for each params property of a tool that no call can
// pass, which tool and property it is and the rule. Only the authoring commands
// (`plugin vendor`, `validate`, `test`) refuse on it: it is not part of
// CheckScript, which the server runs on a pinned tree, so a plugin already
// vendored still loads.
func (p *ScriptProgram) UncallableParams() []string {
	var out []string
	for _, r := range p.Tools() {
		for _, prop := range uncallable(r.Params) {
			out = append(out, fmt.Sprintf("%s: tool %q: no call can pass its params property %s: %s", r.Pos, r.Name, prop, core.ArgumentNameRule))
		}
	}
	return out
}

// uncallable are the property names of a params schema, at the top level and in
// the objects of its top-level lists, that a call cannot write, quoted and sorted.
func uncallable(params []byte) []string {
	type object struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var top object
	if json.Unmarshal(params, &top) != nil {
		return nil
	}
	var out []string
	for name, schema := range top.Properties {
		if !core.IsArgumentName(name) {
			out = append(out, strconv.QuoteToASCII(name))
		}
		var list struct {
			Items       json.RawMessage   `json:"items"`
			PrefixItems []json.RawMessage `json:"prefixItems"`
		}
		if json.Unmarshal(schema, &list) != nil {
			continue // a boolean schema
		}
		// `items` is one schema or, in the older form, one per position.
		var positional []json.RawMessage
		if json.Unmarshal(list.Items, &positional) != nil {
			positional = []json.RawMessage{list.Items}
		}
		// One by one: a boolean schema among them must not hide the others.
		for _, element := range append(list.PrefixItems, positional...) {
			var o object
			if json.Unmarshal(element, &o) != nil {
				continue
			}
			for field := range o.Properties {
				if !core.IsArgumentName(field) {
					out = append(out, strconv.QuoteToASCII(field)+" of the items of "+strconv.QuoteToASCII(name))
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Tools are the tool registrations, in the order Sorted lists them.
func (p *ScriptProgram) Tools() []starcore.Registration {
	var out []starcore.Registration
	for _, r := range p.Sorted() {
		if r.Kind == KindTool {
			out = append(out, r)
		}
	}
	return out
}

// Exports are the export registrations, in the order Sorted lists them.
func (p *ScriptProgram) Exports() []starcore.Registration {
	var out []starcore.Registration
	for _, r := range p.Sorted() {
		if r.Kind == KindExport {
			out = append(out, r)
		}
	}
	return out
}

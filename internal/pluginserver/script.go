package pluginserver

// This file is the server side of the Starlark runtime: the tool registrations
// of a plugin's server.star, the tools Meridian serves on the KBs the operator
// lists. The runtime is starcore, as for the Surveyor's recipes; this package
// only names the one registration a server script has.

import (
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

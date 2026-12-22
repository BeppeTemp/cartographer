package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/plugin"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/star"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
	"github.com/BeppeTemp/cartographer/internal/pluginserver"
)

// pluginProgram loads the scripts of a validated tree: (nil, nil) for a plugin
// without any. ReadTree already refused a tree whose scripts do not load, so an
// error here is a tree that bypassed it.
//
// A schema 2 plugin whose client side is absent or has an unmet sdk is not
// loaded either, the same rule points and CheckScripts apply (tree.go): (nil,
// nil), as for a plugin without scripts.
func pluginProgram(p core.Plugin) (*star.Program, error) {
	if p.Unsupported != nil && (p.Unsupported[core.SideClient] != "" || !slices.Contains(p.Sides, core.SideClient)) {
		return nil, nil
	}
	return star.Load(p.Files)
}

// pluginToolNames are the names of the tools a plugin registers, sorted: the
// `tools` hint recorded at approval. A tree that does not load yields none.
func pluginToolNames(p core.Plugin) []string {
	prog, err := pluginProgram(p)
	if err != nil || prog == nil {
		return nil
	}
	var out []string
	for _, r := range prog.Sorted() {
		if r.Kind == star.KindTool {
			out = append(out, plugin.ToolName(p.Manifest.Name, r.Name))
		}
	}
	return out
}

// registrationLines are the "command/tool/event" lines of a program with their
// positions: what `plugin validate` and the approval preview print.
func registrationLines(name string, prog *star.Program) []string {
	var out []string
	for _, r := range prog.Sorted() {
		out = append(out, fmt.Sprintf("%s  (%s)", star.Line(r, name), r.Pos))
	}
	return out
}

// previewScripts prints the Scripts and Registers blocks of the approval
// preview: the files that will run, with their size and hash, and what they
// register. Everything a script supplies is escaped.
func previewScripts(w io.Writer, p core.Plugin) {
	prog, err := pluginProgram(p)
	if err != nil {
		fmt.Fprintf(w, "scripts: DO NOT LOAD: %s\n", escapeControl(err.Error()))
		return
	}
	if prog == nil {
		return
	}
	fmt.Fprintln(w, "scripts (they run on this machine, with the permissions above and nothing else):")
	for _, f := range prog.Files {
		fmt.Fprintf(w, "  %s  %d lines  sha256 %s\n", escapeControl(f.Path), f.Lines, f.SHA256)
	}
	fmt.Fprintln(w, "registers:")
	for _, l := range registrationLines(p.Manifest.Name, prog) {
		fmt.Fprintf(w, "  %s\n", escapeControl(l))
	}
}

// checkScripts is core.Options.CheckScripts for every side a command reads:
// the client's and the Surveyor's scripts through star, the server's
// server.star through pluginserver, which owns the server families.
func checkScripts(side core.Side, files []core.TreeFile) []string {
	if side == core.SideServer {
		return pluginserver.CheckScript(side, files)
	}
	return star.Check(side, files)
}

// serverProgram loads the server.star of a validated tree: (nil, nil) for a
// plugin without one, or whose server side is absent or has an unmet sdk (the
// rule pluginProgram applies to the client side).
func serverProgram(p core.Plugin) (*pluginserver.ScriptProgram, error) {
	if !slices.Contains(p.Sides, core.SideServer) || p.Unsupported[core.SideServer] != "" {
		return nil, nil
	}
	return pluginserver.LoadScript(p.Files)
}

// uncallableParams are the problems of a validated tree that loads but holds a
// server tool with a params property no call can pass: what `plugin vendor`,
// `validate` and `test` refuse and the server only warns of. A script that does
// not load is already a problem of the tree.
func uncallableParams(p core.Plugin) []string {
	prog, err := serverProgram(p)
	if err != nil || prog == nil {
		return nil
	}
	return prog.UncallableParams()
}

// serverRegistrationLines are the tool and export lines of a server script with their
// positions, under the names Meridian serves them by.
func serverRegistrationLines(name string, prog *pluginserver.ScriptProgram) []string {
	var out []string
	for _, r := range prog.Sorted() {
		out = append(out, fmt.Sprintf("%s  (%s)", star.Line(r, name), r.Pos))
	}
	return out
}

// previewServerScript prints the server script of a plugin and what it
// registers: the code Meridian runs, on the KBs the operator lists in the pin,
// with the server side's permissions. With content it also prints server.star in
// full (plugin vendor): the pinned digest is the operator's only consent, so the
// operator reads what it covers. serverProgram is its one gate, so a plugin
// without a loadable server side prints nothing. Everything a script supplies is
// escaped.
func previewServerScript(w io.Writer, p core.Plugin, content bool) {
	prog, err := serverProgram(p)
	if err != nil {
		fmt.Fprintf(w, "server script: DOES NOT LOAD: %s\n", escapeControl(err.Error()))
		return
	}
	if prog == nil {
		return
	}
	fmt.Fprintln(w, "server script (Meridian runs it, on the KBs the operator lists, with the server permissions):")
	for _, f := range prog.Files {
		fmt.Fprintf(w, "  %s  %d lines  sha256 %s\n", escapeControl(f.Path), f.Lines, f.SHA256)
	}
	fmt.Fprintln(w, "server registers:")
	for _, l := range serverRegistrationLines(p.Manifest.Name, prog) {
		fmt.Fprintf(w, "  %s\n", escapeControl(l))
	}
	for _, f := range p.Files {
		if content && f.Path == core.ServerScript {
			printScriptFile(w, f)
		}
	}
}

// previewServerDependencies prints, for each depends name that has a tree in
// the store being filled, the server exports of that tree and the permissions of
// its server side, with the digest: a server export a script calls runs under
// the dependency's own pin, on the same KB, never with this plugin's
// permissions, so the operator who pins this plugin reads what it can reach.
func previewServerDependencies(w io.Writer, p core.Plugin, store core.Store, opts core.Options) {
	for _, dep := range slices.Sorted(maps.Keys(p.Manifest.Depends)) {
		for _, digest := range store.Digests(dep) {
			dp, err := store.Open(dep, digest, opts)
			if err != nil || !slices.Contains(dp.Sides, core.SideServer) {
				continue
			}
			prog, err := serverProgram(dp)
			if err != nil || prog == nil {
				continue
			}
			fmt.Fprintf(w, "dependency %s %s (digest %s): server exports it offers (they run with %s's own pin and permissions, never this plugin's):\n",
				escapeControl(dep), escapeControl(dp.Manifest.Version), digest[:12], escapeControl(dep))
			for _, x := range prog.Exports() {
				l := x.Name
				if x.Writes {
					l += " (writes)"
				}
				fmt.Fprintf(w, "  export %s\n", escapeControl(l))
			}
			var buf strings.Builder
			plugin.PreviewPermissions(&buf, "server permissions of "+escapeControl(dep)+":", core.SideServer, dp.Manifest.Components[core.SideServer].Permissions)
			for _, l := range strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n") {
				fmt.Fprintf(w, "  %s\n", l)
			}
		}
	}
}

// printScriptContent prints every script file in full, never truncated: the
// approved digest covers the whole file, and core.MaxBytes bounds its size.
func printScriptContent(w io.Writer, p core.Plugin) {
	for _, f := range p.Files {
		if core.IsScriptPath(f.Path) {
			printScriptFile(w, f)
		}
	}
}

// printScriptFile prints one script file in full.
func printScriptFile(w io.Writer, f core.TreeFile) {
	lines := strings.Split(strings.TrimRight(string(f.Content), "\n"), "\n")
	fmt.Fprintf(w, "--- %s ---\n", escapeControl(f.Path))
	for _, l := range lines {
		fmt.Fprintln(w, escapeControl(l))
	}
}

// printScriptChanges prints, after the update diff, the script files that are
// added or changed in full, and the registrations the new version adds or drops.
func printScriptChanges(w io.Writer, old, next core.Plugin) {
	prev := map[string][]byte{}
	for _, f := range old.Files {
		prev[f.Path] = f.Content
	}
	for _, f := range next.Files {
		if was, ok := prev[f.Path]; core.IsScriptPath(f.Path) && (!ok || string(was) != string(f.Content)) {
			printScriptFile(w, f)
		}
	}
	oldProg, _ := pluginProgram(old)
	newProg, err := pluginProgram(next)
	if err == nil && (oldProg != nil || newProg != nil) {
		var o, n []starcore.Registration
		if oldProg != nil {
			o = oldProg.Sorted()
		}
		if newProg != nil {
			n = newProg.Sorted()
		}
		printRegistrationChanges(w, o, n, next.Manifest.Name, false)
	}
	// The server side's script is compared the same way, and a tool that gains
	// atlas=True is a permission: its plugin's page may then call it.
	oldSrv, _ := serverProgram(old)
	newSrv, err := serverProgram(next)
	if err != nil || (oldSrv == nil && newSrv == nil) {
		return
	}
	var o, n []starcore.Registration
	if oldSrv != nil {
		o = oldSrv.Sorted()
	}
	if newSrv != nil {
		n = newSrv.Sorted()
	}
	printRegistrationChanges(w, o, n, next.Manifest.Name, true)
}

// printRegistrationChanges prints the registrations a version adds, changes or
// drops. A registration is compared whole: its line (kind, name, atlas, writes)
// and everything else the user approved (help, usage, params schema).
func printRegistrationChanges(w io.Writer, before, after []starcore.Registration, plug string, server bool) {
	index := func(regs []starcore.Registration) (keys []string, detail map[string]string, line map[string]string) {
		detail, line = map[string]string{}, map[string]string{}
		for _, r := range regs {
			k := r.Kind + " " + r.Name
			keys = append(keys, k)
			line[k] = star.Line(r, plug)
			detail[k] = fmt.Sprintf("%s\x00%q\x00%q\x00%s", line[k], r.Help, r.Usage, r.Params)
		}
		return
	}
	atlas := map[string]bool{}
	for _, r := range before {
		atlas[r.Kind+" "+r.Name] = r.Atlas
	}
	nowAtlas := map[string]bool{}
	for _, r := range after {
		nowAtlas[r.Kind+" "+r.Name] = r.Atlas
	}
	beforeKeys, beforeD, beforeL := index(before)
	afterKeys, afterD, afterL := index(after)
	for _, k := range afterKeys {
		switch d, ok := beforeD[k]; {
		case !ok:
			fmt.Fprintf(w, "  registers, added: %s\n", escapeControl(afterL[k]))
		case d != afterD[k]:
			fmt.Fprintf(w, "  registers, changed: %s\n", escapeControl(afterL[k]))
		default:
			continue
		}
		if server && nowAtlas[k] && !atlas[k] {
			fmt.Fprintf(w, "  !! PERMISSION ADDED: atlas tool %s: callable from the plugin's Atlas page\n", escapeControl(plugin.ToolName(plug, strings.TrimPrefix(k, star.KindTool+" "))))
		}
	}
	for _, k := range beforeKeys {
		if _, ok := afterD[k]; !ok {
			fmt.Fprintf(w, "  registers, removed: %s\n", escapeControl(beforeL[k]))
		}
	}
}

package plugin

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// PreviewInfo is what a preview needs besides the tree: where it came from and
// what the machine already has. Source must already be redacted by the caller.
type PreviewInfo struct {
	Source, Ref, SHA string
	// Side is the component the preview is for: only its sdk levels,
	// permissions and contributions are shown, and the other sides are named
	// as not loaded. Empty shows every side (plugin validate).
	Side core.Side
	// Have reports the version of a configured plugin, for `depends`.
	Have func(name string) (string, bool)
	// Dep describes an installed dependency for the exports a call of it runs;
	// nil or false prints nothing under the dependency.
	Dep func(name string) (DepInfo, bool)
}

// DepInfo is what the preview of a plugin shows of one dependency: the exports
// the plugin may call and the permissions they run with.
type DepInfo struct {
	Plugin core.Plugin
	// Exports are the dependency's export lines, with their writes marks.
	Exports []string
	// Approved is false when the dependency is installed but not approved: the
	// calls to it are refused until it is.
	Approved bool
}

// esc makes a plugin-supplied string safe to print on a terminal: a rune that
// is not printable (a forged newline, an ESC, a bidi override) shows as its
// escape. cmd/cartographer's escapeControl does the same for approvals; this
// package cannot import cmd.
func esc(s string) string {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsPrint(r) && r != '\t' {
			q := strconv.QuoteToASCII(string(r))
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// spelled prepares grants for say: escaped here, after esc, so the backslash of
// an odd letter's escape is not escaped again (esc leaves printable runes).
func spelled(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = configurator.EscapeSpelling(esc(s))
	}
	return out
}

func escAll(ss []string) string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = esc(s)
	}
	return strings.Join(out, ", ")
}

// Preview prints what installing p would do, in plain words: every
// plugin-supplied string goes through esc, and each point prints its own
// contributions. The printed block is the record of what the user consented to.
func Preview(w io.Writer, p core.Plugin, in PreviewInfo, opts core.Options) {
	m := p.Manifest
	fmt.Fprintf(w, "plugin %s %s  (%s)\n", esc(m.Name), esc(m.Version), esc(m.DisplayName))
	fmt.Fprintf(w, "  %s\n", esc(m.Description))
	src := esc(in.Source)
	if in.Ref != "" {
		src += " @ " + esc(in.Ref)
	}
	if in.SHA != "" {
		src += " (" + esc(in.SHA)[:min(12, len(in.SHA))] + ")"
	}
	fmt.Fprintf(w, "  source: %s\n  digest: %s\n", src, p.Digest[:12])
	met := "unknown"
	if ok, err := core.RangeMet(m.Cartographer, opts.RunningVersion); err == nil {
		met = map[bool]string{true: "met", false: "NOT met"}[ok]
	}
	fmt.Fprintf(w, "  needs Cartographer %s: %s by this build\n", esc(m.Cartographer), met)
	for _, n := range slices.Sorted(maps.Keys(m.Depends)) {
		state := "not installed"
		if in.Have == nil {
			// `plugin vendor` fills a store and has no client config to ask.
			state = "not checked here"
		} else if v, ok := in.Have(n); ok {
			state = "installed " + esc(v) + map[bool]string{true: ", met", false: ", NOT met"}[RangeMetOK(m.Depends[n], v)]
		}
		fmt.Fprintf(w, "  depends on %s %s: %s\n", esc(n), esc(m.Depends[n]), state)
		if in.Dep != nil {
			if d, ok := in.Dep(n); ok {
				previewDependency(w, n, d)
			}
		}
	}

	for _, n := range slices.Sorted(maps.Keys(m.ServerDepends)) {
		fmt.Fprintf(w, "  needs server plugin %s %s (its tools are checked on each KB at call time)\n", esc(n), esc(m.ServerDepends[n]))
	}

	if isSchema2(p) {
		previewSides(w, p, in)
	} else {
		previewPermissions(w, "permissions:", core.SideClient, m.Permissions)
	}
	if len(m.Settings) > 0 {
		var keys []string
		for _, k := range slices.Sorted(maps.Keys(m.Settings)) {
			keys = append(keys, k+" ("+m.Settings[k].Type+")")
		}
		fmt.Fprintf(w, "settings: %s\n", escAll(keys))
	}

	var runs []string
	for _, pt := range core.RegisteredPoints() {
		cs := p.Contributions[pt.Dir]
		if len(cs) == 0 || (in.Side != "" && pt.Side != in.Side) {
			continue
		}
		fmt.Fprintf(w, "%s/:\n", pt.Dir)
		for _, c := range cs {
			pt.Preview(w, c)
			for _, f := range c.Executable {
				runs = append(runs, fmt.Sprintf("%s %q: %q", c.Kind, c.Name, f))
			}
		}
	}
	if len(runs) > 0 {
		fmt.Fprintln(w, "runs code on this machine (files with the execute bit):")
		for _, r := range runs {
			fmt.Fprintf(w, "  %s\n", r)
		}
	}
}

// previewDependency prints what a call of the dependency runs: its exports,
// with the permissions of the dependency itself, which are not the caller's.
func previewDependency(w io.Writer, name string, d DepInfo) {
	if !d.Approved {
		fmt.Fprintf(w, "    %s is not approved here: a call of its exports is refused until it is\n", esc(name))
	}
	if len(d.Exports) == 0 {
		fmt.Fprintf(w, "    %s exports nothing\n", esc(name))
		return
	}
	fmt.Fprintf(w, "    exports (they run with %s's own approved permissions, not this plugin's):\n", esc(name))
	for _, l := range d.Exports {
		fmt.Fprintf(w, "      %s\n", esc(l))
	}
	var buf strings.Builder
	previewPermissions(&buf, "permissions of "+esc(name)+":", core.SideClient, d.Plugin.Manifest.Permissions)
	indentLines(w, buf.String(), "    ")
}

// indentLines writes s with prefix before each line.
func indentLines(w io.Writer, s, prefix string) {
	for _, l := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		fmt.Fprintf(w, "%s%s\n", prefix, l)
	}
}

// isSchema2 reports a plugin read from a schema 2 manifest.
func isSchema2(p core.Plugin) bool {
	return p.Manifest.Schema != nil && *p.Manifest.Schema == core.SchemaVersion
}

// PreviewPermissions prints one permission block of a side under head, as the
// preview of a plugin does.
func PreviewPermissions(w io.Writer, head string, side core.Side, pm *core.Permissions) {
	previewPermissions(w, head, side, pm)
}

// previewPermissions prints one permission block under head.
func previewPermissions(w io.Writer, head string, side core.Side, pm *core.Permissions) {
	fmt.Fprintln(w, head)
	n := 0
	say := func(what string, vals ...string) {
		if len(vals) > 0 {
			fmt.Fprintf(w, "  %s%s\n", what, escAll(vals))
			n++
		}
	}
	if pm != nil {
		if kb := map[string]string{"read": "may read KB content", "write": "may read and write KB content"}[pm.KB]; kb != "" {
			fmt.Fprintln(w, "  "+kb)
			n++
		}
		say("may reach hosts: ", pm.Net...)
		if pm.OperatorHostsOn() {
			fmt.Fprintln(w, "  may reach the hosts the operator lists under plugins.<name>.allow_hosts in the server config")
			n++
		}
		grantor := "the Surveyor"
		if side == core.SideServer {
			grantor = "the server config"
		}
		say("may reach private-network hosts (once "+grantor+" grants each): ", pm.NetPrivate...)
		say("may read environment variables: ", pm.Env...)
		if pm.Files != nil {
			say("may read files: ", spelled(pm.Files.Read)...)
			say("may write files: ", spelled(pm.Files.Write)...)
		}
	}
	if n == 0 {
		fmt.Fprintln(w, "  none asked")
	}
}

// PreviewServerHookPoints prints the hook points of the server side for a
// preview restricted to another side (install, show, approve, update), which
// does not print that side. Nothing when the manifest has no hooks key. It is
// not part of Preview: `plugin vendor` previews side by side and would repeat it.
func PreviewServerHookPoints(w io.Writer, p core.Plugin) {
	if h := p.Manifest.Components[core.SideServer].Hooks; h != nil {
		fmt.Fprintf(w, "hook points its server side implements (the operator's hooks: entry activates each): %s\n", escAll(h))
	}
}

// previewSides prints, for the side asked for (every declared side when none),
// its sdk levels and permissions, then what the other sides and the tree hold
// that this build does not load.
func previewSides(w io.Writer, p core.Plugin, in PreviewInfo) {
	shown := p.Sides
	if in.Side != "" {
		shown = nil
		if slices.Contains(p.Sides, in.Side) {
			shown = []core.Side{in.Side}
		}
	}
	for _, side := range shown {
		c := p.Manifest.Components[side]
		var levels []string
		for _, fam := range slices.Sorted(maps.Keys(c.SDK)) {
			levels = append(levels, fmt.Sprintf("%s %d", fam, c.SDK[fam]))
		}
		head := "permissions:"
		if in.Side == "" {
			fmt.Fprintf(w, "%s side:\n", side)
			head = "  permissions:"
		}
		if len(levels) > 0 {
			fmt.Fprintf(w, "sdk: %s\n", escAll(levels))
		}
		if why := p.Unsupported[side]; why != "" {
			fmt.Fprintf(w, "not loadable by this build: %s\n", esc(why))
		}
		previewPermissions(w, head, side, c.Permissions)
		if side == core.SideServer && c.Hooks != nil {
			fmt.Fprintf(w, "  hook points this side implements (the operator's hooks: entry activates each): %s\n", escAll(c.Hooks))
		}
		if side == core.SideSurveyor {
			for _, f := range p.Files {
				if f.Path == core.SurveyorScript {
					// The script is code the Surveyor runs: say so, as the exec files are.
					fmt.Fprintf(w, "  %s (%d bytes) registers Starlark recipes (runs code on the Surveyor)\n", core.SurveyorScript, len(f.Content))
				}
			}
		}
		if side == core.SideServer {
			for _, f := range p.Files {
				if f.Path == core.ServerScript {
					// The script is code Meridian runs: say so, as the surveyor side does.
					fmt.Fprintf(w, "  %s (%d bytes) registers tools Meridian serves (runs code on the server, on the KBs the operator lists)\n", core.ServerScript, len(f.Content))
				}
			}
		}
		if side == core.SideSurveyor && c.Permissions != nil && len(c.Permissions.Env) > 0 {
			fmt.Fprintf(w, "your Surveyor config must map under plugins.%s.env: %s\n", esc(p.Manifest.Name), escAll(c.Permissions.Env))
		}
		if side == core.SideSurveyor && c.Permissions != nil && len(c.Permissions.NetPrivate) > 0 {
			// The grant is enforced by the Starlark http module only: an exec
			// recipe or a connector process is outside the host's network control.
			fmt.Fprintf(w, "your Surveyor config grants a private-network host only by listing it under plugins.%s.allow_private_hosts: %s\n", esc(p.Manifest.Name), escAll(c.Permissions.NetPrivate))
			fmt.Fprintln(w, "  the grant holds Starlark recipes only: exec recipes and connector processes are not network-checked by the Surveyor")
		}
	}
	if in.Side != "" {
		var others []string
		for _, side := range p.Sides {
			if side != in.Side {
				others = append(others, string(side))
				if why := p.Unsupported[side]; why != "" {
					others[len(others)-1] += " (" + why + ")"
				}
			}
		}
		if len(others) > 0 {
			fmt.Fprintf(w, "other sides, not loaded here: %s\n", escAll(others))
		}
	}
	if len(p.Unknown) > 0 {
		fmt.Fprintf(w, "not known to this build, stored but never loaded: %s\n", escAll(p.Unknown))
	}
}

// RangeMetOK is RangeMet with a malformed range counting as not met.
func RangeMetOK(rng, v string) bool {
	ok, err := core.RangeMet(rng, v)
	return err == nil && ok
}

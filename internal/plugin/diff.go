package plugin

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// FileChange is one file that differs between two trees.
type FileChange struct {
	Path             string
	OldSize, NewSize int
	// Mode is true when only the executable bit changed.
	Mode bool
}

// Delta is what an update changes against the approved tree: the text the user
// reads before consenting. Everything in it is plugin-supplied, so DiffPrint
// escapes it.
type Delta struct {
	Added, Removed []string
	Changed        []FileChange
	// OldVersion and NewVersion are the manifest versions.
	OldVersion, NewVersion string
	// OldDigest and NewDigest are the tree digests; DiffPrint shows 12 hex of each
	// when the versions are equal, so an edit without a bump is visible.
	OldDigest, NewDigest string
	// CartographerFrom and CartographerTo are the `cartographer` ranges, equal when unchanged.
	CartographerFrom, CartographerTo string
	// DependsAdded and DependsRemoved are "name range" lines; a changed range is one of each.
	DependsAdded, DependsRemoved []string
	// PermissionsAdded and PermissionsRemoved are one human line each.
	PermissionsAdded, PermissionsRemoved []string
	// PathsAdded and PathsRemoved are the provider destinations resolved on this machine.
	PathsAdded, PathsRemoved []string
}

// Empty reports whether nothing the user would read differs.
func (d Delta) Empty() bool {
	return len(d.Added) == 0 && len(d.Removed) == 0 && len(d.Changed) == 0 &&
		d.CartographerFrom == d.CartographerTo && len(d.DependsAdded) == 0 && len(d.DependsRemoved) == 0 &&
		len(d.PermissionsAdded) == 0 && len(d.PermissionsRemoved) == 0 && len(d.PathsAdded) == 0 && len(d.PathsRemoved) == 0
}

// Diff compares an approved tree with a newer one, resolving provider
// destinations against env (the machine's home).
func Diff(old, next core.Plugin, env core.ProviderEnv) Delta {
	d := Delta{OldVersion: old.Manifest.Version, NewVersion: next.Manifest.Version,
		OldDigest: old.Digest, NewDigest: next.Digest,
		CartographerFrom: old.Manifest.Cartographer, CartographerTo: next.Manifest.Cartographer}
	oldFiles := map[string]core.TreeFile{}
	for _, f := range old.Files {
		oldFiles[f.Path] = f
	}
	seen := map[string]bool{}
	for _, f := range next.Files {
		seen[f.Path] = true
		o, ok := oldFiles[f.Path]
		switch {
		case !ok:
			d.Added = append(d.Added, fmt.Sprintf("%s (%d bytes)", f.Path, len(f.Content)))
		case sha256.Sum256(o.Content) != sha256.Sum256(f.Content) || o.Executable != f.Executable:
			d.Changed = append(d.Changed, FileChange{Path: f.Path, OldSize: len(o.Content), NewSize: len(f.Content),
				Mode: o.Executable != f.Executable && sha256.Sum256(o.Content) == sha256.Sum256(f.Content)})
		}
	}
	for _, f := range old.Files {
		if !seen[f.Path] {
			d.Removed = append(d.Removed, fmt.Sprintf("%s (%d bytes)", f.Path, len(f.Content)))
		}
	}
	d.DependsAdded, d.DependsRemoved = setDelta(allDependLines(old.Manifest), allDependLines(next.Manifest))
	d.PermissionsAdded, d.PermissionsRemoved = setDelta(allPermissionLines(old.Manifest), allPermissionLines(next.Manifest))
	d.PathsAdded, d.PathsRemoved = setDelta(providerPaths(old, env), providerPaths(next, env))
	return d
}

// allDependLines are the depends lines and the server plugins a plugin's kb.call
// needs, which an update shows the same way.
func allDependLines(m core.Manifest) []string {
	out := dependLines(m.Depends)
	for _, l := range dependLines(m.ServerDepends) {
		out = append(out, "server plugin "+l)
	}
	return out
}

func dependLines(m map[string]string) []string {
	var out []string
	for _, n := range slices.Sorted(maps.Keys(m)) {
		out = append(out, n+" "+m[n])
	}
	return out
}

// allPermissionLines are the client side's permission lines and the server
// side's, which a plugin update flags the same way: a server side that gains
// the scripts family, or kb, net, env, net_private or operator_hosts, is a
// consent the operator of that server reads again. So is a hook point the
// server side newly lists.
func allPermissionLines(m core.Manifest) []string {
	out := permissionLines(m.Permissions)
	// A page is plugin code that runs in the Atlas (sandboxed, D2793).
	if atlas, ok := m.Components[core.SideAtlas]; ok && atlas.SDK["page"] > 0 {
		out = append(out, "atlas page: page/, code that runs in the Atlas, sandboxed")
	}
	srv, ok := m.Components[core.SideServer]
	if !ok {
		return out
	}
	if srv.SDK["scripts"] > 0 {
		out = append(out, "server scripts: server.star, run by Meridian")
	}
	for _, v := range srv.Hooks {
		out = append(out, "server hook point: "+v)
	}
	for _, l := range permissionLines(srv.Permissions) {
		out = append(out, "server "+l)
	}
	if p := srv.Permissions; p != nil {
		for _, v := range p.NetPrivate {
			out = append(out, "server net_private: "+v)
		}
		if p.OperatorHostsOn() {
			out = append(out, "server operator_hosts: the hosts the operator lists")
		}
	}
	return dedupe(out)
}

// dedupe drops a repeated line, keeping the first: a host listed twice in a
// manifest is one permission, and the diff must not count it twice.
func dedupe(lines []string) []string {
	seen := map[string]bool{}
	out := lines[:0:0]
	for _, l := range lines {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// permissionLines flattens a permissions block into comparable lines.
func permissionLines(p *core.Permissions) []string {
	if p == nil {
		return nil
	}
	var out []string
	if p.KB != "" {
		out = append(out, "kb: "+p.KB)
	}
	for _, v := range p.Net {
		out = append(out, "net: "+v)
	}
	for _, v := range p.Env {
		out = append(out, "env: "+v)
	}
	if p.Files != nil {
		for _, v := range p.Files.Read {
			out = append(out, "files read: "+v)
		}
		for _, v := range p.Files.Write {
			out = append(out, "files write: "+v)
		}
	}
	return out
}

// providerPaths is every destination line of every provider of p on env's machine.
func providerPaths(p core.Plugin, env core.ProviderEnv) []string {
	var out []string
	for _, r := range p.Providers(env) {
		for _, l := range r.Paths(env.Home) {
			out = append(out, r.Name+" "+l)
		}
	}
	return out
}

// setDelta returns what next has that old lacks and the reverse, sorted.
func setDelta(old, next []string) (added, removed []string) {
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, s := range list {
			m[s] = true
		}
		return m
	}
	o, n := in(old), in(next)
	for s := range n {
		if !o[s] {
			added = append(added, s)
		}
	}
	for s := range o {
		if !n[s] {
			removed = append(removed, s)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

// DiffPrint writes d in plain words. A permission added is flagged with "!!" and
// listed first: it is the line the consent turns on. Every plugin-supplied
// string goes through esc.
func DiffPrint(w io.Writer, name string, d Delta) {
	oldV, newV := esc(d.OldVersion), esc(d.NewVersion)
	if d.OldVersion == d.NewVersion {
		oldV += " (" + short(d.OldDigest) + ")"
		newV += " (" + short(d.NewDigest) + ")"
	}
	fmt.Fprintf(w, "changes in %s, approved %s -> new %s:\n", esc(name), oldV, newV)
	if d.Empty() {
		fmt.Fprintln(w, "  no file, permission, range or destination differs")
		return
	}
	for _, p := range d.PermissionsAdded {
		fmt.Fprintf(w, "  !! PERMISSION ADDED: %s\n", configurator.EscapeSpelling(esc(p)))
	}
	for _, p := range d.PermissionsRemoved {
		fmt.Fprintf(w, "  permission removed: %s\n", configurator.EscapeSpelling(esc(p)))
	}
	if d.CartographerFrom != d.CartographerTo {
		fmt.Fprintf(w, "  needs Cartographer: %s -> %s\n", esc(d.CartographerFrom), esc(d.CartographerTo))
	}
	for _, s := range d.DependsAdded {
		fmt.Fprintf(w, "  depends added: %s\n", esc(s))
	}
	for _, s := range d.DependsRemoved {
		fmt.Fprintf(w, "  depends removed: %s\n", esc(s))
	}
	for _, s := range d.PathsAdded {
		fmt.Fprintf(w, "  writes on this machine, added: %s\n", configurator.EscapeSpelling(esc(s)))
	}
	for _, s := range d.PathsRemoved {
		fmt.Fprintf(w, "  writes on this machine, removed: %s\n", configurator.EscapeSpelling(esc(s)))
	}
	for _, s := range d.Added {
		fmt.Fprintf(w, "  file added: %s\n", esc(s))
	}
	for _, s := range d.Removed {
		fmt.Fprintf(w, "  file removed: %s\n", esc(s))
	}
	for _, c := range d.Changed {
		if c.Mode {
			fmt.Fprintf(w, "  file executable bit changed: %s\n", esc(c.Path))
			continue
		}
		fmt.Fprintf(w, "  file changed: %s (%d -> %d bytes)\n", esc(c.Path), c.OldSize, c.NewSize)
	}
}

// short is the first 12 characters of a digest, as the preview shows it.
func short(d string) string { return d[:min(12, len(d))] }

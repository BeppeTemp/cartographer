package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
)

// A KB mounted after `connect` bound the agents by name reaches none of them,
// and every other line of the client says it arrived. This file names it.

// kbsNotReceived lists, sorted, the mounted KBs no connected provider
// receives by any way in: its binding with lineage, its workspace bindings with
// lineage and subtree, its transversal and trade KBs. Nil when no provider is
// connected or one follows the server. It only reports: which agent sees a KB
// is the operator's choice (D190), so nothing is bound here.
func kbsNotReceived(cfg *clientconfig.Config, mounted []string) []string {
	if len(cfg.Agents) == 0 {
		return nil
	}
	received := map[string]bool{}
	mark := func(names []string) {
		for _, n := range names {
			received[n] = true
		}
	}
	for _, p := range cfg.Agents {
		kbs, explicit := cfg.BoundKBs(p)
		if !explicit {
			return nil
		}
		mark(kbs)
		mark(cfg.DeclaredTransversalKBs(p))
		for _, w := range cfg.WorkspaceBindings(p) {
			mark(w.KBs)
			mark(w.SubtreeKBs)
		}
	}
	var out []string
	for _, kb := range mounted {
		if !received[kb] {
			out = append(out, kb)
		}
	}
	sort.Strings(out)
	return out
}

// bindKBCommand is the command that makes an agent receive kbs: a bind of the
// first connected agent, or of a folder for one in workspace scope, where a
// bind of the provider would give read access only. notes says what else the
// person has to know: what the command replaces, the agents whose command
// differs only by their name, and the whole command of each of the others,
// whose scope or lineage options differ. The command is empty when a name is
// not a plain word: it comes from a server and the line is pasted in a shell.
func bindKBCommand(cfg *clientconfig.Config, kbs []string) (cmd, notes string) {
	agents := slices.Sorted(slices.Values(cfg.Agents))
	if len(agents) == 0 || len(kbs) == 0 {
		return "", ""
	}
	for _, n := range append(slices.Clone(kbs), agents...) {
		if !mcpexec.SafeWord(n) {
			return "", ""
		}
	}
	scoped := func(p string) bool { return cfg.WorkspaceScope(p) == clientconfig.ScopeWorkspace }
	// parts are the command before and after the agent's name.
	parts := func(p string) (verb, args string) {
		if scoped(p) {
			// The folder is the person's to choose, so its current KBs are unknown here.
			return "cartographer workspace bind", "<folder> --kb " + strings.Join(kbs, ",")
		}
		return "cartographer client bind", strings.Join(kbs, ",") + keptLineageFlags(cfg, p, kbs)
	}
	command := func(p string) string {
		verb, args := parts(p)
		return verb + " " + p + " " + args
	}
	replaces := func(p string) string {
		return fmt.Sprintf("it replaces the folder's binding: repeat the KBs and options that `cartographer workspace list %s` shows", p)
	}
	first := agents[0]
	cmd = command(first)
	if scoped(first) {
		notes = " (" + replaces(first) + ")"
	}
	firstVerb, firstArgs := parts(first)
	var same []string
	var others string
	for _, p := range agents[1:] {
		if verb, args := parts(p); verb == firstVerb && args == firstArgs {
			same = append(same, p)
			continue
		}
		others += fmt.Sprintf(" (for %s use `%s`", p, command(p))
		if scoped(p) {
			others += "; " + replaces(p)
		}
		others += ")"
	}
	if len(same) > 0 {
		notes += fmt.Sprintf(" (the same for %s)", strings.Join(same, ", "))
	}
	return cmd, notes + others
}

// keptLineageFlags repeats the lineage opt-outs of a provider's binding:
// `client bind` replaces them on every run. An excluded KB that is being bound,
// or that the server no longer lists (the bind would refuse it), is left out.
func keptLineageFlags(cfg *clientconfig.Config, provider string, kbs []string) string {
	b := cfg.Clients[provider]
	if b.NoLineage {
		return " --no-lineage"
	}
	var exclude []string
	for _, n := range cfg.RunNames(b.Exclude) {
		if mcpexec.SafeWord(n) && !slices.Contains(kbs, n) && slices.Contains(cfg.KnownKBs, cfg.RunName(n)) {
			exclude = append(exclude, n)
		}
	}
	if len(exclude) == 0 {
		return ""
	}
	return " --exclude " + strings.Join(exclude, ",")
}

// maxNamedKBs caps the names of one line: a team server can list dozens.
const maxNamedKBs = 5

// notReceivedLine is the one line `sync` and `status` print for kbs, "" for none.
func notReceivedLine(cfg *clientconfig.Config, kbs []string) string {
	if len(kbs) == 0 {
		return ""
	}
	shown, more := kbs, ""
	if len(kbs) > maxNamedKBs {
		shown, more = kbs[:maxNamedKBs], fmt.Sprintf(" and %d more", len(kbs)-maxNamedKBs)
	}
	line := "mounted, and no agent on this machine receives it: " + escapeControl(strings.Join(shown, ", ")) + more
	// The command binds what the line names, never a KB the person cannot see.
	if cmd, others := bindKBCommand(cfg, shown); cmd != "" {
		line += " — bind with `" + cmd + "`" + others + ", then `cartographer sync`"
	}
	return line
}

// syncHintFor is what `kb create` and `kb clone` say about the client machines:
// when this one uses the local server and no agent here would receive kb, the
// bind it needs. An empty kb (a rename) gets the sync sentence alone.
func syncHintFor(kb string) string {
	const plain = "On connected client machines, run: cartographer sync"
	if kb == "" {
		return plain
	}
	if dir, err := clientconfig.TargetDir(); err == nil {
		if cfg, err := clientconfig.Load(dir); err == nil && isLoopbackURL(cfg.ServerURL) && len(kbsNotReceived(cfg, []string{kb})) > 0 {
			if cmd, others := bindKBCommand(cfg, []string{kb}); cmd != "" {
				return fmt.Sprintf("No agent on this machine receives %s yet. Once it is mounted, run: %s%s, then cartographer sync", escapeControl(kb), cmd, others)
			}
		}
	}
	name := "<kb>"
	if mcpexec.SafeWord(kb) {
		name = kb
	}
	return plain + " (an agent bound to named KBs needs `cartographer client bind <agent> " + name + "` first)"
}

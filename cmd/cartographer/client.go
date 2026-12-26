package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// cmdClient manages the per-provider KB binding (D169): which Knowledge Bases
// each connected agent client may receive. Every subcommand here works without
// a network — it reads and writes .cartographer.yaml, and only bind asks the
// server for its KB list when it is reachable — so configuring a machine does
// not require one.
func cmdClient(args []string) int {
	if len(args) == 0 {
		printClientUsage(os.Stderr)
		return 2
	}
	// Before the config load: help must work on a machine with no client config.
	if hasHelpFlag(args) || (len(args) == 1 && isHelpArg(args[0])) {
		printClientUsage(os.Stdout)
		return 0
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	// The subcommands that save hold the client lock from before the load to
	// the end (D172); list and show only read.
	if args[0] != "list" && args[0] != "show" {
		release, err := lockClient(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		defer release()
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", describeClientConfigError(dir, err))
		return 2
	}

	switch args[0] {
	case "list":
		return clientList(cfg, args[1:])
	case "show":
		return clientShow(cfg, args[1:])
	case "bind":
		return clientBind(dir, cfg, args[1:])
	case "unbind":
		return clientUnbind(dir, cfg, args[1:])
	case "reset":
		return clientReset(dir, cfg, args[1:])
	case "update":
		return clientUpdate(dir, cfg, args[1:])
	case "kb":
		return clientKB(dir, cfg, args[1:])
	case "realign":
		return clientRealign(dir, args[1:])
	case "symlinks":
		return clientSymlinks(dir, cfg, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "Error: unknown subcommand %q\n", args[0])
		printClientUsage(os.Stderr)
		return 2
	}
}

func printClientUsage(w *os.File) {
	fmt.Fprintln(w, "Usage: cartographer client list")
	fmt.Fprintln(w, "       cartographer client show <provider>")
	fmt.Fprintln(w, "       cartographer client bind <provider> <kb>[,<kb>...] [--no-lineage | --exclude <kb>[,<kb>...]]   adds KBs to the provider's binding; the flags opt it out of lineage")
	fmt.Fprintln(w, "       cartographer client bind <provider> --all   follows every KB the server mounts, now and later (kbs: all)")
	fmt.Fprintln(w, "       cartographer client unbind <provider> <kb>[,<kb>...]   removes KBs from it")
	fmt.Fprintln(w, "       cartographer client reset <provider>                   restores every known KB")
	fmt.Fprintln(w, "       cartographer client update [--check=true|false]")
	fmt.Fprintln(w, "       cartographer client realign [--reorder]   brings the file up to date; --reorder also writes its keys in the order of the settings table")
	fmt.Fprintln(w, "       cartographer client symlinks <provider> [--add <path>] [--remove <path>]   lists or edits the links writes may follow")
	fmt.Fprintln(w, "       cartographer client kb <kb> [--artifacts=true|false] [--access=read|write] [--transversal=true|false] [--trade=true|false]   shows or sets the KB's options on every provider")
}

// clientRealign is `sync`'s realignment of the client file on demand
// (D903), with --reorder also writing the keys in the order of the settings
// table. The client lock is held by cmdClient; the original is kept beside the
// file, and a file already in that form is left alone.
func clientRealign(dir string, args []string) int {
	fs := flag.NewFlagSet("client realign", flag.ContinueOnError)
	reorder := fs.Bool("reorder", false, "write the keys in the order of the settings table")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "Error: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	realign := clientconfig.RealignFile
	if *reorder {
		realign = clientconfig.ReorderFile
	}
	rep, backup, err := realign(dir, version)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %s is not realigned: %v\n", clientconfig.Path(dir), err)
		return 1
	}
	if rep.Empty() {
		fmt.Printf("%s is up to date\n", clientconfig.Path(dir))
		return 0
	}
	fmt.Printf("%s realigned (the original is kept as %s):\n", clientconfig.Path(dir), backup)
	for _, l := range rep.Lines() {
		fmt.Printf("  - %s\n", l)
	}
	return 0
}

// clientUpdate shows or sets `update_check` (D254, D906): whether the daily
// release lookup runs. The client never installs a release by itself. Offline like every other `client` subcommand.
func clientUpdate(dir string, cfg *clientconfig.Config, args []string) int {
	fs := flag.NewFlagSet("client update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	check := fs.String("check", "", "Run the update check: true or false")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		printClientUsage(os.Stderr)
		return 2
	}
	changed := false
	if *check != "" {
		v, err := strconv.ParseBool(*check)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid --check %q (want true or false)\n", *check)
			return 2
		}
		cfg.UpdateCheckOff = !v
		changed = true
	}
	if changed {
		if code := saveClientConfig(dir, cfg); code != 0 {
			return code
		}
	}
	fmt.Printf("update check   %t\n", cfg.UpdateCheckEnabled())
	return 0
}

// clientKB shows or sets the per-KB options (`kb_options`, #1408) of one KB.
// With no flag it prints them; --artifacts=false stops sync from provisioning
// the KB's skills, subagents, hooks and MCP descriptors (it stays connected).
// Flags may precede or follow the KB name. A new option is a new flag below and
// a new line in the printout. Offline like every `client` subcommand.
func clientKB(dir string, cfg *clientconfig.Config, args []string) int {
	var kb string
	flagArgs := make([]string, 0, len(args))
	for i, a := range args {
		if kb == "" && !strings.HasPrefix(a, "-") {
			kb = a
			flagArgs = append(flagArgs, args[i+1:]...)
			break
		}
		flagArgs = append(flagArgs, a)
	}
	fs := flag.NewFlagSet("client kb", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	artifacts := fs.String("artifacts", "", "Sync the KB's skills, subagents, hooks and MCP descriptors: true or false")
	access := fs.String("access", "", "Connect the KB read-only (read) or read-write (write, the default) on every provider")
	transversal := fs.String("transversal", "", "Give every session of a provider in workspace scope the KB's instructions and read access, wherever the folder is bound: true or false")
	trade := fs.String("trade", "", "Declare the KB your trade: its instructions and read access reach every session of a provider in workspace scope, and its artifacts every bound folder (an unbound folder gets instructions and read access), below the folder's own KBs: true or false (exclusive with --transversal)")
	if err := fs.Parse(flagArgs); err != nil || fs.NArg() != 0 || kb == "" {
		printClientUsage(os.Stderr)
		return 2
	}
	kb = cfg.RunName(kb) // one server: <server>/<kb> is <kb>
	changed := false
	if *artifacts != "" {
		v, err := strconv.ParseBool(*artifacts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid --artifacts %q (want true or false)\n", *artifacts)
			return 2
		}
		if !slices.Contains(knownSpellings(cfg), kb) {
			fmt.Fprintf(os.Stderr, "warning: %q is not among the KBs the server last advertised; the setting is saved and applies if it is mounted\n", kb)
		}
		cfg.SetKBArtifacts(kb, v)
		changed = true
	}
	if *access != "" {
		if err := cfg.SetKBAccess(kb, *access); err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid --access %q (want read or write)\n", *access)
			return 2
		}
		if !slices.Contains(knownSpellings(cfg), kb) {
			fmt.Fprintf(os.Stderr, "warning: %q is not among the KBs the server last advertised; the setting is saved and applies if it is mounted\n", kb)
		}
		changed = true
	}
	if *transversal != "" {
		v, err := strconv.ParseBool(*transversal)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid --transversal %q (want true or false)\n", *transversal)
			return 2
		}
		if !slices.Contains(knownSpellings(cfg), kb) {
			fmt.Fprintf(os.Stderr, "warning: %q is not among the KBs the server last advertised; the setting is saved and applies if it is mounted\n", kb)
		}
		if v && cfg.KBTrade(kb) {
			fmt.Fprintf(os.Stderr, "Error: %s is a trade KB: trade and transversal are exclusive (clear --trade first)\n", kb)
			return 2
		}
		cfg.SetKBTransversal(kb, v)
		changed = true
	}
	if *trade != "" {
		v, err := strconv.ParseBool(*trade)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid --trade %q (want true or false)\n", *trade)
			return 2
		}
		if err := cfg.SetKBTrade(kb, v); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		if v && !slices.Contains(knownSpellings(cfg), kb) {
			fmt.Fprintf(os.Stderr, "warning: %q is not among the KBs the server last advertised; the setting is saved and applies if it is mounted\n", kb)
		}
		changed = true
	}
	if changed {
		if code := saveClientConfig(dir, cfg); code != 0 {
			return code
		}
	}
	fmt.Printf("%-11s %t\n", "artifacts", cfg.KBArtifacts(kb))
	fmt.Printf("%-11s %s\n", "access", cfg.KBAccess(kb))
	fmt.Printf("%-11s %t\n", "transversal", cfg.KBTransversal(kb))
	fmt.Printf("%-11s %t\n", "trade", cfg.KBTrade(kb))
	if cfg.KBTransversal(kb) || cfg.KBTrade(kb) {
		printTransversalNotes(os.Stdout, cfg)
	}
	if changed {
		fmt.Println("run `cartographer sync` to apply")
	}
	return 0
}

// printTransversalNotes prints one line per connected provider the transversal
// flag does not apply to, so a no-op is visible and not silent: a provider in
// provider scope already receives every KB it is bound to everywhere, and one
// that cannot be scoped to a workspace can only be in provider scope.
func printTransversalNotes(w io.Writer, cfg *clientconfig.Config) {
	for _, p := range cfg.Agents {
		if reason := provisioning.ProjectScopeUnsupportedReason(configurator.Provider(p)); reason != "" {
			fmt.Fprintf(w, "%s: cannot be scoped to a workspace (%s)\n", p, reason)
			continue
		}
		if cfg.WorkspaceScope(p) != clientconfig.ScopeWorkspace {
			fmt.Fprintf(w, "%s: provider scope, the flag has no effect (the KB reaches it as its binding says)\n", p)
		}
	}
}

// bindingOrigin renders where a provider's KB list came from. It is the one
// piece of information that makes `client list` actionable: the same list of
// names means "declared" or "everything the server happens to mount today"
// depending on this column.
func bindingOrigin(cfg *clientconfig.Config, provider string) string {
	if cfg.FollowsServer(provider) {
		return "all (follows the server)"
	}
	if _, explicit := cfg.BoundOwnKBs(provider); explicit {
		return "explicit"
	}
	return "default (all known)"
}

// formatKBList renders a resolved binding, distinguishing an explicitly empty
// one from an unset default. "none" is a configured state, not an error.
func formatKBList(kbs []string) string {
	if len(kbs) == 0 {
		return "none"
	}
	return strings.Join(kbs, ", ")
}

// heardNow is what each server serves as a bind just heard it, the caches where
// it could not: a sync that held every provider saved none.
func heardNow(cfg *clientconfig.Config, facts serverFacts) map[string][]string {
	switch {
	case facts.byServer != nil:
		return facts.byServer
	case facts.Listed && len(cfg.ServerNames()) == 1:
		return map[string][]string{cfg.ServerName: facts.Names}
	}
	return cachedKBs(cfg)
}

// takenFrom says which server each KB whose move a bind accepted comes from.
func takenFrom(moved []*clientconfig.MovedError) string {
	var out []string
	for _, m := range moved {
		out = append(out, fmt.Sprintf("%s is now taken from %s", m.KB, m.Now))
	}
	return strings.Join(out, ", ")
}

// addedList names what a bind added to the binding: "none" when every KB named
// was already bound, so a repeated bind reads as a no-op and not as a change.
func addedList(added []string) string {
	if len(added) == 0 {
		return "none, already bound"
	}
	return strings.Join(added, ", ")
}

func clientList(cfg *clientconfig.Config, args []string) int {
	if len(args) != 0 {
		printClientUsage(os.Stderr)
		return 2
	}
	if len(cfg.Agents) == 0 {
		fmt.Println("no agent connected (run `cartographer connect`)")
		return 0
	}
	cfg = withMergedKnown(cfg)
	fmt.Printf("%-12s %-24s %s\n", "PROVIDER", "ORIGIN", "KBS")
	for _, p := range cfg.Agents {
		kbs, _ := cfg.BoundOwnKBs(p)
		fmt.Printf("%-12s %-24s %s%s\n", p, bindingOrigin(cfg, p), formatKBList(kbs), lineageNote(cfg, p)+lineageFlagsNote(cfg, p))
	}
	return 0
}

// lineageNote is the suffix naming the KBs a provider receives by lineage
// beside the written list ("" when it receives none).
func lineageNote(cfg *clientconfig.Config, provider string) string {
	l := cfg.ProviderLineage(provider)
	if len(l) == 0 {
		return ""
	}
	return " (+ by lineage: " + formatKBList(l) + ")"
}

func clientShow(cfg *clientconfig.Config, args []string) int {
	if len(args) != 1 {
		printClientUsage(os.Stderr)
		return 2
	}
	provider := args[0]
	if code := requireConnected(cfg, provider); code != 0 {
		return code
	}

	cfg = withMergedKnown(cfg)
	kbs, _ := cfg.BoundKBs(provider)
	own, _ := cfg.BoundOwnKBs(provider)
	fmt.Printf("provider   %s\n", provider)
	fmt.Printf("origin     %s\n", bindingOrigin(cfg, provider))
	fmt.Printf("bound      %s%s\n", formatKBList(own), lineageFlagsNote(cfg, provider))
	if l := cfg.ProviderLineage(provider); len(l) > 0 {
		fmt.Printf("lineage    %s (by lineage of %s)\n", formatKBList(l), strings.Join(own, ", "))
	}
	if b := cfg.Clients[provider]; b.Explicit() && (b.NoLineage || len(b.Exclude) > 0) {
		fmt.Printf("rebind     %s\n", providerBindCommand(cfg, provider))
	}

	// What a provider does NOT receive is the half a binding is declared for,
	// and it cannot be derived from the line above without the known set.
	bound := make(map[string]bool, len(kbs))
	for _, kb := range kbs {
		bound[kb] = true
	}
	var unbound []string
	for _, kb := range cfg.KnownKBs {
		if !bound[kb] {
			unbound = append(unbound, kb)
		}
	}
	sort.Strings(unbound)
	fmt.Printf("not bound  %s\n", formatKBList(unbound))
	if provider == string(configurator.ProviderClaudeCode) {
		printClaudeConfigDirs(cfg)
	}
	return 0
}

// printClaudeConfigDirs lists where sync writes the Claude MCP entry (D755):
// the home directory, each declared config dir, and an undeclared
// CLAUDE_CONFIG_DIR marked as not written.
func printClaudeConfigDirs(cfg *clientconfig.Config) {
	home, err := clientconfig.TargetDir()
	if err != nil {
		return
	}
	dirs, _ := claudeConfigDirs(home, cfg)
	fmt.Printf("config dirs  %s (default)\n", home)
	for _, d := range dirs {
		fmt.Printf("             %s (declared)\n", d)
	}
	env := os.Getenv("CLAUDE_CONFIG_DIR")
	if env != "" && filepath.Clean(env) != filepath.Clean(home) && !slices.Contains(dirs, filepath.Clean(env)) {
		fmt.Printf("             %s (CLAUDE_CONFIG_DIR, not declared)\n", env)
	}
}

// splitBindLineageFlags takes --no-lineage and --exclude (after the KB list)
// out of the arguments of `client bind`; given is true when either was there.
func splitBindLineageFlags(args []string) (rest, exclude []string, noLineage, given bool, code int) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--no-lineage":
			noLineage, given = true, true
		case args[i] == "--exclude" && i+1 < len(args):
			i++
			exclude, given = append(exclude, splitCommaList([]string{args[i]})...), true
		case strings.HasPrefix(args[i], "--exclude="):
			exclude, given = append(exclude, splitCommaList([]string{strings.TrimPrefix(args[i], "--exclude=")})...), true
		case args[i] == "--exclude":
			fmt.Fprintln(os.Stderr, "Error: --exclude needs a value: the KB names lineage must not bring")
			return nil, nil, false, false, 2
		default:
			rest = append(rest, args[i])
		}
	}
	return rest, dedupe(nonEmpty(exclude)), noLineage, given, 0
}

// providerBindCommand is the `client bind` command that rebinds provider as it
// is bound: the own KBs only and the lineage options the binding carries, since
// a rebind that does not repeat them leaves them as they are only by luck.
func providerBindCommand(cfg *clientconfig.Config, provider string) string {
	own, _ := cfg.BoundOwnKBs(provider)
	cmd := "cartographer client bind " + provider + " " + strings.Join(own, ",")
	b := cfg.Clients[provider]
	switch {
	case b.NoLineage:
		cmd += " --no-lineage"
	case len(b.Exclude) > 0:
		cmd += " --exclude " + strings.Join(b.Exclude, ",")
	}
	return cmd
}

// lineageFlagsNote is the `[no lineage]` / `[exclude core-kb]` marker of a
// provider binding that carries the opt-outs.
func lineageFlagsNote(cfg *clientconfig.Config, provider string) string {
	b := cfg.Clients[provider]
	switch {
	case !b.Explicit():
		return ""
	case b.NoLineage:
		return " [no lineage]"
	case len(b.Exclude) > 0:
		return " [exclude " + strings.Join(b.Exclude, ",") + "]"
	}
	return ""
}

// clientBindAll is `client bind <provider> --all`: it records the all marker,
// replacing the list and its lineage keys. It needs no network, like the rest of
// `client`: the marker names no KB to validate.
func clientBindAll(dir string, cfg *clientconfig.Config, args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") || strings.Contains(args[0], ",") {
		fmt.Fprintln(os.Stderr, "Error: --all takes only the provider: it cannot be combined with KB names or lineage flags")
		printClientUsage(os.Stderr)
		return 2
	}
	provider := args[0]
	if code := requireConnected(cfg, provider); code != 0 {
		return code
	}
	was := "the default"
	if cfg.FollowsServer(provider) {
		was = "all already"
	} else if own, explicit := cfg.BoundOwnKBs(provider); explicit {
		was = formatKBList(own)
	}
	if err := cfg.BindAll(provider); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if code := saveClientConfig(dir, cfg); code != 0 {
		return code
	}
	fmt.Printf("%s now follows every KB the server mounts (it was bound to %s)\n", provider, was)
	fmt.Println("run `cartographer sync` to apply")
	return 0
}

func clientBind(dir string, cfg *clientconfig.Config, args []string) int {
	if i := slices.Index(args, "--all"); i >= 0 {
		return clientBindAll(dir, cfg, append(append([]string(nil), args[:i]...), args[i+1:]...))
	}
	args, exclude, noLineage, lineageGiven, code := splitBindLineageFlags(args)
	if code != 0 {
		return code
	}
	provider, kbs, code := parseBindArgs(cfg, args)
	if code != 0 {
		return code
	}
	if lineageGiven {
		// Same rules as workspace bind; the KBs checked are the ones the
		// binding will hold, so a KB already bound and excluded is caught too.
		// A provider with no explicit binding is bound to `kbs` alone: its
		// default list (every known KB) is not what the bind will hold.
		held := kbs
		if own, explicit := cfg.BoundOwnKBs(provider); explicit {
			held = append(own, kbs...)
		}
		if code := checkLineageFlags(held, exclude, false, noLineage); code != 0 {
			return code
		}
	}

	facts, listErr, refused := checkMountedKBs(cfg, kbs, exclude)
	if refused {
		return 2
	}

	before, wasExplicit := cfg.BoundOwnKBs(provider)
	var added []string
	for _, kb := range kbs {
		if (wasExplicit && slices.Contains(before, kb)) || slices.Contains(added, kb) {
			continue
		}
		added = append(added, kb)
	}
	// The options replace the binding's whole on every bind, as workspace bind
	// does: clear the stored ones first, so a KB the old exclude named can be
	// bound, and set the new ones after the KB list is complete.
	if wasExplicit {
		if err := cfg.SetProviderLineage(provider, false, nil); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
	}
	for _, kb := range kbs {
		if err := cfg.Bind(provider, kb); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
	}
	if lineageGiven {
		if err := cfg.SetProviderLineage(provider, noLineage, exclude); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
	}
	moved := cfg.AcceptMoves(heardNow(cfg, facts), kbs)
	if code := saveClientConfig(dir, cfg); code != 0 {
		return code
	}

	// Creating the first binding flips the provider from "receives every known
	// KB" to "receives only these": that is a reduction in what it gets, and
	// stating it is the difference between a deliberate change and a surprise.
	if !wasExplicit {
		fmt.Printf("%s now receives only the KBs bound to it (it previously received every known KB)\n", provider)
	}
	// The server could not say what it mounts (down, or no KB list): the cached
	// list from the last connect or sync decides the warning, and a name
	// missing from it is not an error because it may be mounted later.
	if listErr != nil || !facts.Listed {
		spellings := knownSpellings(cfg)
		known := make(map[string]bool, len(spellings))
		for _, kb := range spellings {
			known[kb] = true
		}
		suffix := ""
		if listErr != nil {
			suffix = fmt.Sprintf(" (could not read the server's KB list: %v; using the cached list)", listErr)
		}
		for _, kb := range kbs {
			if !known[kb] {
				fmt.Fprintf(os.Stderr, "warning: KB %q is not among the KBs the server last advertised%s\n", kb, suffix)
			}
		}
		for _, kb := range exclude {
			if !known[kb] {
				fmt.Fprintf(os.Stderr, "warning: KB %q in --exclude is not among the KBs the server last advertised%s\n", kb, suffix)
			}
		}
	}

	own, _ := cfg.BoundOwnKBs(provider)
	bound, _ := cfg.BoundKBs(provider)
	did := "added: " + addedList(added)
	if len(moved) > 0 {
		if len(added) > 0 {
			did += "; " + takenFrom(moved)
		} else {
			did = takenFrom(moved)
		}
	}
	fmt.Printf("%s bound to %s%s%s (%s)\n", provider, formatKBList(own), lineageNote(cfg, provider), lineageFlagsNote(cfg, provider), did)
	warnProviderCollisions(cfg, provider, bound)
	fmt.Println("run `cartographer sync` to apply")
	return 0
}

// warnProviderCollisions reports, best-effort, a cross-KB collision the new
// binding just created (D171). Discovering it here is worth a round trip: the
// alternative is finding out at the next sync, which refuses to run.
//
// An unreachable server is not a failure. Configuring a machine must not
// require the network, so the command says the check was skipped and why, and
// the sync-time refusal remains the backstop.
func warnProviderCollisions(cfg *clientconfig.Config, provider string, bound []string) {
	if len(bound) < 2 {
		return // one KB cannot collide with itself
	}
	candidates, err := fetchCandidates(cfg, bound)
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: could not check for cross-KB collisions (%v); `cartographer sync` will check again\n", err)
		return
	}
	for _, c := range collisionsForProvider(dropUnmarkedInherited(dropKBArtifacts(cfg, candidates.forKBs(bound)), inheritedKBs(cfg, provider)), bound, candidates.precedence()) {
		fmt.Fprintf(os.Stderr, "warning: %s/%s is claimed by %s — `cartographer sync` will refuse until one of them renames it\n",
			escapeControl(c.Kind), escapeControl(c.Name), escapeControl(strings.Join(c.Sources, ", ")))
	}
}

func clientUnbind(dir string, cfg *clientconfig.Config, args []string) int {
	provider, kbs, code := parseBindArgs(cfg, args)
	if code != 0 {
		return code
	}

	// Unbinding what is not bound changes nothing: say so rather than answer as
	// if it had worked.
	before, explicit := cfg.BoundOwnKBs(provider)
	for _, kb := range kbs {
		switch {
		case !explicit:
			fmt.Fprintf(os.Stderr, "Note: %s has no explicit KB binding (it follows every known KB), so there is nothing to unbind for %s; `cartographer client bind %s <kb>` picks the KBs\n", provider, kb, provider)
		case !slices.Contains(before, kb):
			fmt.Fprintf(os.Stderr, "Note: %s was not bound to %s (bound: %s)\n", kb, provider, formatKBList(before))
		}
	}
	for _, kb := range kbs {
		if err := cfg.Unbind(provider, kb); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
	}
	if code := saveClientConfig(dir, cfg); code != 0 {
		return code
	}

	bound, explicit := cfg.BoundOwnKBs(provider)
	fmt.Printf("%s bound to %s%s\n", provider, formatKBList(bound), lineageNote(cfg, provider))
	if explicit && len(bound) == 0 {
		// Deleting the entry here would silently restore "every known KB",
		// which is the opposite of what removing the last KB asks for.
		fmt.Printf("%s is now bound to no KBs; run `cartographer client reset %s` to return it to the default\n", provider, provider)
	}
	fmt.Println("run `cartographer sync` to apply")
	return 0
}

func clientReset(dir string, cfg *clientconfig.Config, args []string) int {
	if len(args) != 1 {
		printClientUsage(os.Stderr)
		return 2
	}
	provider := args[0]
	if code := requireConnected(cfg, provider); code != 0 {
		return code
	}

	hadAll := cfg.FollowsServer(provider)
	cfg.ResetBinding(provider)
	if code := saveClientConfig(dir, cfg); code != 0 {
		return code
	}
	if hadAll {
		fmt.Printf("%s: the all binding is gone; it still follows the server through the default: every known KB\n", provider)
	} else {
		fmt.Printf("%s returned to the default: every known KB\n", provider)
	}
	fmt.Println("run `cartographer sync` to apply")
	return 0
}

// parseBindArgs validates the "<provider> <kb>[,<kb>...]" shape shared by bind
// and unbind.
func parseBindArgs(cfg *clientconfig.Config, args []string) (provider string, kbs []string, code int) {
	if len(args) != 2 {
		printClientUsage(os.Stderr)
		return "", nil, 2
	}
	provider = args[0]
	if code := requireConnected(cfg, provider); code != 0 {
		return "", nil, code
	}
	for _, kb := range strings.Split(args[1], ",") {
		kb = strings.TrimSpace(kb)
		if kb == "" {
			fmt.Fprintf(os.Stderr, "Error: empty KB name in %q\n", args[1])
			return "", nil, 2
		}
		if !slices.Contains(kbs, kb) {
			kbs = append(kbs, kb)
		}
	}
	return provider, kbs, 0
}

// checkMountedKBs asks the server which KBs it mounts and refuses a binding to
// one it does not (#1283): a binding to a name nobody serves silently delivers
// nothing. It refuses only when the server answered with its list; an
// unreachable one, or one that does not list its KBs, leaves the binding
// allowed, because configuring a machine must not need the network. The facts
// are returned for a caller that wants them (listErr is the reason none were
// read, nil when facts came back).
//
// exclude is the --exclude list of the same command: a name there that the
// server does not mount is a typo that would silently exclude nothing, so it is
// refused too, as "KB x in --exclude".
func checkMountedKBs(cfg *clientconfig.Config, kbs, exclude []string) (facts serverFacts, listErr error, refused bool) {
	if len(cfg.ServerNames()) > 1 {
		return checkListedKBs(cfg, kbs, exclude)
	}
	facts, listErr = enumerateKBs(cfg.ServerURL, cfg.Auth, cfg.Token, cfg.InsecureHTTPAllowed())
	if listErr != nil || !facts.Listed {
		return facts, listErr, false
	}
	var missing []string
	for _, kb := range kbs {
		if !slices.Contains(facts.Names, kb) {
			missing = append(missing, kb)
		}
	}
	for _, kb := range exclude {
		if !slices.Contains(facts.Names, kb) {
			missing = append(missing, fmt.Sprintf("KB %q in --exclude", kb))
		}
	}
	if len(missing) == 0 {
		return facts, nil, false
	}
	fmt.Fprintf(os.Stderr, "Error: the server does not mount %s (mounted: %s)\n", strings.Join(missing, ", "), formatKBList(facts.Names))
	return facts, nil, true
}

// checkListedKBs is checkMountedKBs on a list of several servers: a name is
// <server>/<kb>, or bare when one server serves it. A server that does not
// answer is judged on its cache, and makes the answer not listed.
func checkListedKBs(cfg *clientconfig.Config, kbs, exclude []string) (facts serverFacts, listErr error, refused bool) {
	perServer := cachedKBs(cfg)
	facts.Listed = true
	for _, name := range cfg.ServerNames() {
		view, err := cfg.ForServer(name)
		if err != nil {
			return facts, err, false
		}
		got, err := factsFrom(serverClient(view))
		switch {
		case err != nil:
			listErr, facts.Listed = fmt.Errorf("[%s] %w", name, err), false
		case !got.Listed:
			facts.Listed = false
		default:
			perServer[name] = got.Names
		}
	}
	names, _ := kbHome(perServer, cachedAncestors(cfg))
	facts.Names, facts.byServer = names, perServer
	var missing []string
	for i, kb := range append(slices.Clone(kbs), exclude...) {
		server, bare, err := cfg.Resolve(kb, perServer)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return facts, listErr, true
		}
		if server != "" && slices.Contains(perServer[server], bare) || !facts.Listed {
			continue
		}
		if i >= len(kbs) {
			kb = fmt.Sprintf("KB %q in --exclude", kb)
		}
		missing = append(missing, kb)
	}
	if len(missing) == 0 {
		return facts, listErr, false
	}
	fmt.Fprintf(os.Stderr, "Error: no server mounts %s (mounted: %s)\n", strings.Join(missing, ", "), formatKBList(names))
	return facts, listErr, true
}

// knownSpellings are the names of the cached KBs a command may be given: the
// cache itself with one server, else the merged names and every <server>/<kb>.
func knownSpellings(cfg *clientconfig.Config) []string {
	if len(cfg.ServerNames()) < 2 {
		return cfg.KnownKBs
	}
	out := mergedKnownKBs(cfg)
	for server, kbs := range cachedKBs(cfg) {
		for _, kb := range kbs {
			out = append(out, clientconfig.QualifiedName(server, kb))
		}
	}
	return out
}

// requireConnected rejects a provider that is unknown or not connected. A
// binding for a provider nobody connected would never be read, so recording it
// silently would be worse than refusing it.
func requireConnected(cfg *clientconfig.Config, provider string) int {
	if !isKnownProvider(provider) {
		fmt.Fprintf(os.Stderr, "Error: unknown provider %q (valid: %s)\n", provider, strings.Join(knownProviderNames(), ", "))
		return 2
	}
	if !cfg.HasAgent(provider) {
		fmt.Fprintf(os.Stderr, "Error: %s is not connected (connected: %s)\n", provider, formatKBList(cfg.Agents))
		return 2
	}
	return 0
}

func isKnownProvider(name string) bool {
	_, ok := configurator.Lookup(configurator.Provider(name))
	return ok
}

func knownProviderNames() []string {
	descriptors := configurator.Providers()
	names := make([]string, 0, len(descriptors))
	for _, d := range descriptors {
		names = append(names, string(d.Provider))
	}
	sort.Strings(names)
	return names
}

func saveClientConfig(dir string, cfg *clientconfig.Config) int {
	if err := clientconfig.Save(dir, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	return 0
}

// describeClientConfigError is the message for a failed clientconfig.Load. Only
// a missing file means "run connect first": a file that is there but cannot be
// read or parsed used to be reported the same way, sending the operator to
// connect, which refuses to replace it (D1514), instead of to the line to fix.
func describeClientConfigError(dir string, err error) string {
	var cae *client.CAFileError
	if errors.As(err, &cae) {
		// Not a missing or broken config: its CA file. connect would not help.
		return fmt.Sprintf("%s: %v", caFileProblem(cae), err)
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("no client config found in %s (run `cartographer connect` first): %v", dir, err)
	}
	return fmt.Sprintf("the client config cannot be read (fix it, or move %s aside and run `cartographer connect` again; it is never deleted for you): %v", clientconfig.Path(dir), err)
}

// loadClientConfigOrDefault is the client config for a command that works
// without one (reindex, kb repair): the defaults when the file does not exist,
// the real error when it exists and cannot be loaded, never a silent fallback
// to 127.0.0.1 for a machine configured for another server.
func loadClientConfigOrDefault() (*clientconfig.Config, error) {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return clientconfig.Default(), nil
	}
	cfg, err := clientconfig.LoadOrDefault(dir)
	if err != nil {
		return nil, fmt.Errorf("%s", describeClientConfigError(dir, err))
	}
	return cfg, nil
}

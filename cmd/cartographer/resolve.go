package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

const resolveUsage = `Usage: cartographer resolve repo:<key>|path:<name>

Print the local path a {{repo:<key>}} or {{path:<name>}} placeholder resolves to
on this machine, in the order sync uses: the paths: entry of .cartographer.yaml,
then, for repo:, the clones under placeholders.search_roots, then the default
the KB declares in paths.yaml. No network call.

Exit codes: 0 resolved (the path on stdout); 1 not resolved or ambiguous (stderr
says why; a key not found is fixed with cartographer paths set <kind>:<key> <path>);
2 bad usage.`

// cmdResolve resolves a single {{repo:<key>}}/{{path:<name>}} placeholder
// (D75 WP5) and prints the local path it resolves to. It is the runtime
// fallback for an agent that meets an unresolved placeholder in a concept
// (see the placeholder paragraph of the instructions block, D262) and a
// standalone debug tool — the binary is already present on every connected
// machine, so this never depends on the server being reachable.
//
// Exit codes: 0 resolved (path printed on stdout), 1 resolution error
// (ambiguous/not found), 2 usage error (bad argument, no client config).
func cmdResolve(args []string) int {
	// Help is answered before the flag set: its default usage named neither
	// the argument's syntax nor the exit codes (#2497), and -h after the
	// argument would otherwise count as a second argument.
	if hasHelpFlag(args) {
		fmt.Fprintln(os.Stdout, resolveUsage)
		return 0
	}
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, resolveUsage) }
	if err := fs.Parse(args); err != nil {
		return 2
	}

	rest := fs.Args()
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: cartographer resolve repo:<key>|path:<name>")
		return 2
	}

	kind, key, ok := okf.SplitPlaceholderID(rest[0])
	if !ok {
		fmt.Fprintf(os.Stderr, "Error: expected repo:<key> or path:<name>, got %q\n", rest[0])
		return 2
	}

	if !okf.ValidPlaceholderKey(key) {
		fmt.Fprintf(os.Stderr, "Error: %s is %s\n", strconv.Quote(rest[0]), okf.InvalidPlaceholderKeyReason())
		fmt.Fprintln(os.Stderr, "To fix it: rename the key in the KB that cites it; `cartographer paths set` and `cartographer paths suggest` cannot resolve it.")
		return 2
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		// No .cartographer.yaml written yet (`connect` never run): the defaults
		// (placeholders.search_roots: ~/Documents, placeholders.paths: empty) remain a reasonable base
		// for resolving — resolve must not depend on connect.
		cfg = clientconfig.Default()
	}

	// The declarations the last sync recorded (D263), read from the lockfile:
	// no network, the same data `paths suggest` uses. The first recorded one
	// is taken, which matches sync unless KBs declare the key differently.
	decl, declared := lockedPlaceholderDecl(dir, kind+":"+key)

	var resolved string
	notFound := false
	switch kind {
	case "repo":
		var warnings []string
		resolver := repoindex.NewResolver(cfg.Paths, cfg.ScanRoots(), repoindex.DefaultDepth)
		resolved, warnings, err = provisioning.ResolveDeclaredRepo(resolver, key, decl, declared)
		for _, w := range warnings {
			fmt.Fprintln(os.Stderr, w)
		}
		notFound = errors.Is(err, repoindex.ErrNotFound)
	case "path":
		resolved, err = provisioning.ResolveDeclaredPath(cfg.Paths, key, decl, declared)
		notFound = err != nil
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		if notFound {
			if arg, ok := keyArg(kind + ":" + key); ok {
				fmt.Fprintf(os.Stderr, "To fix it: `cartographer paths set %s <path>`, or `cartographer paths suggest` to propose the missing entries.\n", arg)
			} else {
				fmt.Fprintln(os.Stderr, "To fix it: `cartographer paths set` with this key and a path, or `cartographer paths suggest` to propose the missing entries.")
			}
		}
		return 1
	}

	fmt.Println(resolved)
	return 0
}

// lockedPlaceholderDecl returns the declaration the lockfile records for a
// "kind:key" (the first one recorded: providers in key order, then
// workspaces; it matches the one `sync` used unless two KBs declare the key
// with different defaults). A missing or unreadable lockfile
// means nothing is declared.
func lockedPlaceholderDecl(dir, id string) (contract.PathDecl, bool) {
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return contract.PathDecl{}, false
	}
	var locks []provisioning.Lock
	for _, name := range sortedMapKeys(lf.Providers) {
		locks = append(locks, lf.Providers[name])
	}
	for _, name := range sortedMapKeys(lf.Workspaces) {
		ws := lf.Workspaces[name]
		for _, pn := range sortedMapKeys(ws.Providers) {
			locks = append(locks, ws.Providers[pn])
		}
	}
	for _, l := range locks {
		if d, ok := l.PlaceholderDecls[id]; ok {
			return d, true
		}
	}
	return contract.PathDecl{}, false
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// There is no local tilde expansion here any more: this was the *third* copy of
// it — repoindex, internal/provisioning and this file — and each had to be found
// separately to learn that `~\` was never expanded (D216 WP5). They are one
// function now, repoindex.ExpandHome.

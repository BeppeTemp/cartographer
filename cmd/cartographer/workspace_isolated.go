package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// isolationBridgeGap is why the sessions of provider would not be isolated, ""
// when they would be. An isolated folder is enforced by the bridge alone (it
// sends isolated=1 and fails closed without the server's confirmation); a
// provider that keeps its HTTP entry gets its whole KB set in every folder, so
// the binding would silently do nothing. routedPath is the server's routed
// endpoint as recorded by sync. The two reasons are the ones UsesBridge is
// false for once the provider has a binding.
func isolationBridgeGap(cfg *clientconfig.Config, provider, routedPath string) string {
	switch {
	case cfg.Clients[provider].Access != "":
		return fmt.Sprintf("it has the read-only profile (providers.%s.access), which keeps its HTTP entry; remove the profile", provider)
	case routedPath == "":
		return "no routed endpoint is recorded for the server; run `cartographer sync` against a server that has one"
	}
	return ""
}

// isolationNotEnforced lines, one per isolated binding of provider the bridge
// does not serve (the explicit bindings; a derived one is never isolated).
func isolationNotEnforced(cfg *clientconfig.Config, provider, routedPath string) []string {
	gap := isolationBridgeGap(cfg, provider, routedPath)
	if gap == "" {
		return nil
	}
	var out []string
	for _, w := range cfg.WorkspaceBindings(provider) {
		if w.Isolated {
			out = append(out, fmt.Sprintf("isolation not enforced: %s does not use the bridge (%s); folder %s", provider, gap, w.Path))
		}
	}
	return out
}

// warnIsolationNotEnforced is the sync warning of isolationNotEnforced: only a
// warning, the exit code is untouched.
func warnIsolationNotEnforced(w io.Writer, cfg *clientconfig.Config, providers []string, routedPath string) {
	for _, p := range providers {
		for _, line := range isolationNotEnforced(cfg, p, routedPath) {
			fmt.Fprintln(w, "warning: "+line)
		}
	}
}

// isolatedOverrideLine is the line an isolated folder's managed block starts
// with: it names the binding's own KBs only (never an excluded, trade,
// transversal or lineage KB) and overrides the user-level block, which still
// holds the instructions of a trade or transversal KB.
func isolatedOverrideLine(own []string) string {
	if len(own) == 0 {
		return ""
	}
	return provisioning.IsolatedOverrideLine(own)
}

// isolatedBindLine is the bind line's account of an isolated binding.
func isolatedBindLine(own []string) string {
	return fmt.Sprintf("isolated: the folder serves %s only (no lineage, subtree, trade or transversal KB, no projected ancestor skill)", strings.Join(own, ", "))
}

// checkIsolatedFlags is the usage check of --isolated (exit 2): it already
// implies --no-lineage, --exclude and --subtree and needs the KBs it isolates.
func checkIsolatedFlags(noKB, noLineage, subtree bool, exclude []string) string {
	switch {
	case noKB:
		return "--isolated needs --kb: --no-kb has no KB to isolate the folder to"
	case noLineage || subtree || len(exclude) > 0:
		return "--isolated excludes --no-lineage, --exclude and --subtree: it already serves the binding's own KBs only"
	}
	return ""
}

// checkIsolationBridge is doctor's view of isolationNotEnforced: a warning per
// isolated binding whose provider keeps its HTTP entry. Only a hand edit or a
// later access profile gets here, since `workspace bind --isolated` refuses.
func checkIsolationBridge(dir string, cfg *clientconfig.Config, providers []string) []doctorFinding {
	var out []doctorFinding
	for _, p := range providers {
		for _, line := range isolationNotEnforced(cfg, p, cfg.ServerRoutedPath) {
			out = append(out, doctorFinding{
				Check: "isolation-bridge", Severity: doctorWarning, Path: filepath.Join(dir, clientconfig.FileName),
				Message: escapeControl(line),
				Fix:     "remove providers." + p + ".access and .tools, or run `cartographer sync` against a server with the routed endpoint; until then the folder gets the provider's whole KB set",
			})
		}
	}
	return out
}

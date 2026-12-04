package provisioning

import (
	"fmt"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// expandMCPDescriptor resolves the placeholders of a parsed stdio descriptor
// (contract.ExpandMCPSpec) through the scope of its own KB, the same resolution
// its approval binds (binding.go), and holds the result to the rules a literal
// descriptor passes. skip is empty when the descriptor can be written; else it
// is why not, as a warning, or "-" when the existing unresolved-placeholders
// warning already says it. A descriptor that cites no placeholder comes back
// unchanged.
func expandMCPDescriptor(a contract.Artifact, spec contract.MCPServerSpec, opts ApplyOptions, tracker *expansionTracker) (out contract.MCPServerSpec, skip string) {
	if !opts.ExpandPlaceholders {
		return spec, ""
	}
	o, _ := a.Origin()
	// A descriptor that cites none still has an escaped {{\repo:x}} unescaped,
	// like every other kind.
	if !strings.HasPrefix(o.Source, "kb:") {
		if len(contract.MCPPlaceholders(spec)) == 0 {
			out, _ = contract.ExpandMCPSpec(spec, func(string, string) (string, bool) { return "", false })
			return out, ""
		}
		return spec, fmt.Sprintf("mcp %q: its placeholders are resolved for a KB descriptor only, skipped", a.Name)
	}
	scope := strings.TrimPrefix(o.Source, "kb:")
	out, unresolved := contract.ExpandMCPSpec(spec, func(kind, key string) (string, bool) {
		return tracker.resolveFor(scope, kind, key, opts)
	})
	if len(unresolved) > 0 {
		// The sync's one unresolved-placeholders warning names the keys; a key
		// it does not know (declared by another KB only) was reported by
		// resolveFor itself.
		return spec, "-"
	}
	if err := contract.ValidateExpandedMCPSpec(a.Name, out); err != nil {
		return spec, fmt.Sprintf("mcp %q: a resolved placeholder breaks the descriptor's rules (%v), skipped", a.Name, err)
	}
	return out, ""
}

// mcpResolvedPreview is the one line a dry run prints for a descriptor whose
// placeholders resolved: what would be started, with the resolved paths.
func mcpResolvedPreview(name string, spec contract.MCPServerSpec) string {
	cmd := append([]string{spec.Command}, spec.Args...)
	return fmt.Sprintf("mcp %q: would start %s", name, strings.Join(cmd, " "))
}

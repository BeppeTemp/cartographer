package provisioning

import (
	"fmt"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// expandMCPDescriptor resolves the placeholders of a parsed stdio descriptor
// (contract.ExpandMCPSpec) through the scope of its own KB, the same resolution
// its approval binds (binding.go), and holds the result to the rules a literal
// descriptor passes. skip is empty when the descriptor can be written; else it
// is why not, as a warning, or "-" when the cause is an unresolved placeholder:
// keys then names them ("kind:key"), for the sync to report the descriptor as
// skipped until they resolve. A descriptor that cites no placeholder comes back
// unchanged.
func expandMCPDescriptor(a contract.Artifact, spec contract.MCPServerSpec, opts ApplyOptions, tracker *expansionTracker) (out contract.MCPServerSpec, skip string, keys []string) {
	if !opts.ExpandPlaceholders {
		return spec, "", nil
	}
	o, _ := a.Origin()
	// A descriptor that cites none still has an escaped {{\repo:x}} unescaped,
	// like every other kind.
	if !strings.HasPrefix(o.Source, "kb:") {
		if len(contract.MCPPlaceholders(spec)) == 0 {
			out, _ = contract.ExpandMCPSpec(spec, func(string, string) (string, bool) { return "", false })
			return out, "", nil
		}
		return spec, fmt.Sprintf("mcp %q: its placeholders are resolved for a KB descriptor only, skipped", a.Name), nil
	}
	scope := strings.TrimPrefix(o.Source, "kb:")
	out, unresolved := contract.ExpandMCPSpec(spec, func(kind, key string) (string, bool) {
		return tracker.resolveFor(scope, kind, key, opts)
	})
	if len(unresolved) > 0 {
		// A key the sync's unresolved-placeholders warning does not know
		// (declared by another KB only) was reported by resolveFor itself.
		return spec, "-", unresolved
	}
	if err := contract.ValidateExpandedMCPSpec(a.Name, out); err != nil {
		return spec, fmt.Sprintf("mcp %q: a resolved placeholder breaks the descriptor's rules (%v), skipped", a.Name, err), nil
	}
	return out, "", nil
}

// mcpResolvedPreview is the one line a dry run prints for a descriptor whose
// placeholders resolved: what would be started, with the resolved paths.
func mcpResolvedPreview(name string, spec contract.MCPServerSpec) string {
	cmd := append([]string{spec.Command}, spec.Args...)
	return fmt.Sprintf("mcp %q: would start %s", name, strings.Join(cmd, " "))
}

// MCPSkip is a stdio descriptor Apply did not write for placeholders that do
// not resolve on this machine: Keys are the "kind:key" ids.
type MCPSkip struct {
	Artifact contract.Artifact
	Keys     []string
}

// noteMCPSkip records why a descriptor was not written: an unresolved
// placeholder (skip "-") is reported by name with its keys, any other reason is
// its own warning and the descriptor counts as unsupported here.
func (r *AppliedResult) noteMCPSkip(a contract.Artifact, skip string, keys []string) {
	if skip == "-" {
		r.MCPSkipped = append(r.MCPSkipped, MCPSkip{Artifact: a, Keys: keys})
		return
	}
	r.Warnings = append(r.Warnings, skip)
	r.Unsupported = append(r.Unsupported, a)
}

// mcpOnlyUnresolved returns, sorted, the unresolved keys that only the skipped
// descriptors cite: no other authorized artifact of the manifest names them, so
// nothing installed is left verbatim for them. opts.Placeholders is no
// evidence: the server lists the keys the skipped descriptor itself cites.
func mcpOnlyUnresolved(m contract.Manifest, opts ApplyOptions, skipped []MCPSkip, unresolved map[string]string) []string {
	if len(skipped) == 0 {
		return nil
	}
	skippedArtifact := map[string]bool{}
	cand := map[string]bool{}
	for _, sk := range skipped {
		skippedArtifact[sk.Artifact.Kind+"\x00"+sk.Artifact.Name+"\x00"+sk.Artifact.Source] = true
		for _, id := range sk.Keys {
			if _, ok := unresolved[id]; ok {
				cand[id] = true
			}
		}
	}
	for _, a := range m.Artifacts {
		if len(cand) == 0 {
			break
		}
		if skippedArtifact[a.Kind+"\x00"+a.Name+"\x00"+a.Source] || !artifactAuthorized(a, opts) {
			continue
		}
		for _, f := range a.Files {
			for _, id := range okf.Placeholders(string(f.Content)) {
				delete(cand, id)
			}
		}
	}
	out := make([]string, 0, len(cand))
	for id := range cand {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

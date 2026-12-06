package mcpserver

import (
	"crypto/ed25519"
	"fmt"
	"os"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// inheritanceUnavailableIssue is the one fixed line of sync_pull's issues when
// the ancestor chain could not be read; the cause stays in the server log.
const inheritanceUnavailableIssue = "inheritance unavailable: the KB's ancestors could not be read (details in the server log)"

// projectedAncestor is what one `projected` entry of the chain hands to the
// caller: the ancestor's instructions and marked skills, signed by the
// ancestor's own key, built by the one function a pull and a check share.
type projectedAncestor struct {
	root     string
	manifest contract.Manifest
}

// pulledInheritance is the chain of k for the caller and, for each projected
// entry, what it projects. An error is never an empty chain.
func pulledInheritance(ctx requestContext, k *kb.KB, kbName string, routed bool, signerFor func(string) ed25519.PrivateKey) (kb.Chain, map[string]projectedAncestor, error) {
	chain, err := chainFor(ctx, k)
	if err != nil {
		return kb.Chain{}, nil, err
	}
	var out map[string]projectedAncestor
	for _, e := range chain.Ancestors {
		if e.Mode != kb.ModeProjected {
			continue
		}
		ak, ok := k.Mounts().Lookup(e.Name)
		if !ok {
			return kb.Chain{}, nil, fmt.Errorf("projected ancestor %q is not mounted", e.Name)
		}
		var signer ed25519.PrivateKey
		if signerFor != nil {
			signer = signerFor(e.Name)
		}
		opts := buildOptions(e.Name, routed, signer)
		opts.Projected, opts.Descendant = true, kbName
		m, err := contract.BuildManifest(nil, map[string]string{e.Name: ak.Root}, opts)
		if err != nil {
			return kb.Chain{}, nil, fmt.Errorf("project %s: %w", e.Name, err)
		}
		if out == nil {
			out = map[string]projectedAncestor{}
		}
		out[e.Name] = projectedAncestor{root: ak.Root, manifest: m}
	}
	return chain, out, nil
}

// projectedArtifacts lists the artifacts of every projection, for the revision.
func projectedArtifacts(chain kb.Chain, projs map[string]projectedAncestor) []contract.Artifact {
	var out []contract.Artifact
	for _, e := range chain.Ancestors {
		out = append(out, projs[e.Name].manifest.Artifacts...)
	}
	return out
}

// revisionFor is the revision of m together with what k's ancestors project to
// the caller; a chain that cannot be read leaves m's own, with a line in the log.
func revisionFor(ctx requestContext, k *kb.KB, m contract.Manifest, kbName string, routed bool, signerFor func(string) ed25519.PrivateKey) string {
	chain, projs, err := pulledInheritance(ctx, k, kbName, routed, signerFor)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: warn: sync_check %s: inheritance unavailable: %v\n", kbName, err)
		return m.Revision
	}
	return contract.RevisionWith(m, projectedArtifacts(chain, projs))
}

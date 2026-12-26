package mcpserver

import (
	"context"
	"slices"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// callerAccess is the `access` object of kb_status (D-new-kb-status-access):
// what the calling principal may do on the KB asked, and nothing about anyone
// else. Read is true or a list of areas; Write is false, true or a list.
type callerAccess struct {
	Read      any  `json:"read"`
	Write     any  `json:"write"`
	Secrets   bool `json:"secrets"`
	Artifacts bool `json:"artifacts"`
}

// accessArea is one rule of the caller on the KB: its selectors intersect, the
// areas of a list are alternatives. Drafts marks a `writes: drafts` rule.
type accessArea struct {
	Maps     []string `json:"maps,omitempty"`
	Journals []string `json:"journals,omitempty"`
	Types    []string `json:"types,omitempty"`
	Drafts   bool     `json:"drafts,omitempty"`
}

// accessFor says what the gate would let the caller of ctx do on k, asking the
// same auth.Policy helpers the gate asks. It is nil when no rule names the KB.
//
// A new auth.Permission flag, or a new helper the gate decides by, must be
// added here and to TestKBStatusAccessAgreesWithTheGate, or `access` promises
// what a call then refuses.
func accessFor(ctx context.Context, k *kb.KB) *callerAccess {
	policy := auth.PrincipalFromContext(ctx).Policy
	name := kbName(k)
	if !policy.HasKBAccess(name, false) {
		return nil
	}
	out := &callerAccess{
		Read:      true,
		Write:     true,
		Secrets:   policy.AllowsSecrets(name),
		Artifacts: policy.AllowsArtifactWrite(name),
	}
	if !policy.AllowsWholeKB(name, false) {
		out.Read = accessAreas(policy, name, false)
	}
	if !policy.AllowsWholeKB(name, true) {
		out.Write = false
		if areas := accessAreas(policy, name, true); len(areas) > 0 {
			out.Write = areas
		}
	}
	return out
}

// accessAreas lists the rules of the KB that grant the mode, as areas. It is
// only reached when no unrestricted whole-KB rule grants it. A read ignores
// Drafts, as auth.Policy.Allows does. For a write, a whole-KB drafts rule
// covers every other drafts area, which is then left out.
func accessAreas(policy auth.Policy, name string, write bool) []accessArea {
	whole := func(p auth.Permission) bool {
		return len(p.Maps) == 0 && len(p.Journals) == 0 && len(p.Types) == 0
	}
	wholeDrafts := false
	for _, p := range policy.Permissions {
		if write && p.KB == name && p.Write && p.DraftsOnly && whole(p) {
			wholeDrafts = true
		}
	}
	var out []accessArea
	for _, p := range policy.Permissions {
		if p.KB != name || (write && !p.Write) {
			continue
		}
		drafts := write && p.DraftsOnly
		if drafts && wholeDrafts && !whole(p) {
			continue
		}
		area := accessArea{Maps: p.Maps, Journals: p.Journals, Types: p.Types, Drafts: drafts}
		// Two roles may grant the same area: it is listed once.
		if !slices.ContainsFunc(out, area.equal) {
			out = append(out, area)
		}
	}
	return out
}

func (a accessArea) equal(b accessArea) bool {
	return a.Drafts == b.Drafts && slices.Equal(a.Maps, b.Maps) && slices.Equal(a.Journals, b.Journals) && slices.Equal(a.Types, b.Types)
}

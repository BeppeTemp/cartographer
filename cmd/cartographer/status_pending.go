package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// pendingApproval is one artifact that waits for `cartographer approve`, once
// across every provider and workspace projection that holds it: the same hook
// pending for three clients is one decision with one command, so status and
// sync print it once and name the providers.
type pendingApproval struct {
	// KB is the KB the approval is stored under; empty for a plugin's artifact.
	KB     string `json:"kb,omitempty"`
	Source string `json:"source,omitempty"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	// Reason says why it waits, in the words status prints.
	Reason string `json:"reason"`
	// Command approves it; empty when a part of it is not a plain word, so no
	// command is printed to paste (mcpexec.SafeWord).
	Command   string   `json:"command,omitempty"`
	Providers []string `json:"providers"`
	// State is the trust status reports for it: needs_approval or approval_stale.
	State string `json:"state"`

	// heldReason is the extra reason of a skill or agent held for what it declares.
	// changes lists the placeholders an approved artifact cites that now
	// resolve elsewhere. Only the human output reads them.
	heldReason string
	changes    []string
}

// resolutionReason is the reason of an approved artifact held for a placeholder.
const resolutionReason = "a placeholder it cites resolves differently from the approved one; what is installed stays as it is"

type pendingKey struct{ source, kind, name string }

// pendingSet collects pending approvals keyed by (source, kind, name).
type pendingSet struct {
	byKey map[pendingKey]*pendingApproval
}

func newPendingSet() *pendingSet { return &pendingSet{byKey: map[pendingKey]*pendingApproval{}} }

// add records that provider holds a pending (source, kind, name).
func (s *pendingSet) add(provider, source, kind, name, state, heldReason string, changes []string) {
	k := pendingKey{source, kind, name}
	p := s.byKey[k]
	if p == nil {
		p = &pendingApproval{Source: source, Kind: kind, Name: name, State: state, Providers: []string{}}
		p.KB, _ = approvalSource(contract.Artifact{Source: source})
		p.Command = approveCommand(statusArtifact{Kind: kind, Name: name, Source: source})
		s.byKey[k] = p
	}
	if provider != "" && !slices.Contains(p.Providers, provider) {
		p.Providers = append(p.Providers, provider)
	}
	// A stale approval is the stronger statement of the two.
	if state == "approval_stale" {
		p.State = state
	}
	if heldReason != "" {
		p.heldReason = heldReason
	}
	for _, c := range changes {
		p.changes = appendUnique(p.changes, c)
	}
}

// list is the set sorted by KB, kind and name, with its reasons settled.
func (s *pendingSet) list() []pendingApproval {
	out := make([]pendingApproval, 0, len(s.byKey))
	for _, p := range s.byKey {
		slices.Sort(p.Providers)
		switch {
		case p.heldReason != "":
			p.Reason = p.heldReason
		case len(p.changes) > 0:
			p.Reason = resolutionReason
		case p.State == "approval_stale":
			p.Reason = "its content changed since it was approved"
		default:
			p.Reason = "not approved yet"
		}
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b pendingApproval) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// waitsForApproval is the trust value of an artifact held for `cartographer approve`.
func waitsForApproval(trust string) bool {
	return trust == "needs_approval" || trust == "approval_stale"
}

// pendingApprovals groups the artifacts of providers that wait for an approval
// by (kb, kind, name) across every provider and workspace projection.
func pendingApprovals(providers []providerStatus) []pendingApproval {
	set := newPendingSet()
	for _, p := range providers {
		for _, list := range [][]statusArtifact{p.Added, p.Updated} {
			for _, a := range list {
				if t := statusArtifactTrust(a); waitsForApproval(t) {
					set.add(p.Name, a.Source, a.Kind, a.Name, t, a.HeldReason, a.ResolutionChanges)
				}
			}
		}
	}
	return set.list()
}

// pendingApprovalsApplied is pendingApprovals over what a sync reported: the
// NeedsApproval artifacts of every projection, and the changes of those held
// for a placeholder.
func pendingApprovalsApplied(results map[string]provisioning.AppliedResult) []pendingApproval {
	set := newPendingSet()
	// An artifact held for a placeholder is approved for what it declares, so
	// that reason is not repeated.
	resolved := map[pendingKey]bool{}
	for _, r := range results {
		for _, h := range r.ResolutionHeld {
			resolved[pendingKey{h.Artifact.Source, h.Artifact.Kind, h.Artifact.Name}] = true
		}
	}
	for _, key := range sortedKeys(results) {
		provider, _ := splitProjectionKey(key)
		r := results[key]
		for _, na := range r.NeedsApproval {
			reason := ""
			if !resolved[pendingKey{na.Source, na.Kind, na.Name}] {
				reason = provisioning.ApprovalReason(na, na.Files)
			}
			set.add(provider, na.Source, na.Kind, na.Name, "needs_approval", reason, nil)
		}
		for _, h := range r.ResolutionHeld {
			a := h.Artifact
			set.add(provider, a.Source, a.Kind, a.Name, "approval_stale", "", h.Changes)
		}
	}
	return set.list()
}

// label is `kind/name [source]`, escaped for a terminal.
func (p pendingApproval) label() string {
	return fmt.Sprintf("%s/%s [%s]", escapeControl(p.Kind), escapeControl(p.Name), escapeControl(p.Source))
}

// approveText is the command that approves p, or the description printed in its
// place when a part of the command is not a plain word.
func (p pendingApproval) approveText() string {
	if p.Command != "" {
		return escapeControl(p.Command)
	}
	return noApproveCommand
}

// printPendingApprovals prints the one block of `status`: a line per pending
// approval, the changes of a placeholder hold under it, and the command.
func printPendingApprovals(w io.Writer, pending []pendingApproval) {
	for _, p := range pending {
		fmt.Fprintf(w, "pending approval %s (providers: %s): %s\n", p.label(), escapeControl(strings.Join(p.Providers, ", ")), escapeControl(p.Reason))
		for _, c := range p.changes {
			fmt.Fprintf(w, "    %s\n", escapeControl(c))
		}
		fmt.Fprintf(w, "  approve: %s\n", p.approveText())
	}
}

// printPendingApprovalsApplied prints the `sync` lines: needs_approval once per
// artifact with the providers that hold it, the reason of a held skill or agent and the
// held-for-a-placeholder block once each.
func printPendingApprovalsApplied(w io.Writer, pending []pendingApproval) {
	for _, p := range pending {
		fmt.Fprintf(w, "needs_approval: %s (%s)\n", p.label(), escapeControl(strings.Join(p.Providers, ", ")))
		if p.heldReason != "" {
			fmt.Fprintf(w, "  held for approval: %s\n", escapeControl(p.heldReason))
			fmt.Fprintf(w, "  review and approve: %s\n", p.approveText())
		}
		if len(p.changes) > 0 {
			fmt.Fprintf(w, "held: %s (%s) — %s:\n", p.label(), escapeControl(strings.Join(p.Providers, ", ")), resolutionReason)
			for _, c := range p.changes {
				fmt.Fprintf(w, "  %s\n", escapeControl(c))
			}
			fmt.Fprintf(w, "  review and approve: %s\n", p.approveText())
		}
	}
}

// pendingCount is how many artifacts of p wait for an approval, the number the
// provider's own line keeps once the block above names them.
func pendingCount(p providerStatus) int {
	return len(pendingApprovals([]providerStatus{p}))
}

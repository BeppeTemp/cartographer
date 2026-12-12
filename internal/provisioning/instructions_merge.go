package provisioning

import (
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// InstructionsSection is one KB's region of the instructions block.
type InstructionsSection struct {
	Name, Text string
	// Held is a held KB's region, carried from the block on disk: the cap of
	// the block never cuts it (it would be missing at the next sync and its lock
	// entry dropped), and it counts toward neither the cap nor the "N more".
	Held bool
}

// InstructionsParts is an instructions block before it is rendered: what one
// provider's Apply builds, and what several providers sharing one file are
// merged from (#2449).
type InstructionsParts struct {
	Provider configurator.Provider
	Import   bool // the "@AGENTS.md" line a Claude Code CLAUDE.md starts with (D293)
	// Override is the folder's one line that takes precedence over the user-level
	// instructions (ExcludeOverrideLine): first in the block, after the import.
	Override string
	Sections []InstructionsSection
	Shared   string // the operational section (D1182)
	Paths    string // the "Local paths" section
	Env      string // client environment section, per client
	CLI      string // cli sentence, per client
	// Reach are the KBs the folder only reaches read-only, sorted: one line
	// (contract.ReachSentence) after the KB regions, never a region of their
	// own. A restricted block carries none.
	Reach []string
	// WithheldKBs are the KBs this provider's block leaves out and Restricted
	// says it withholds this machine's paths or lineage KBs (the file is tracked
	// by git): the merge keeps the most restrictive sharer's choice.
	WithheldKBs []string
	Restricted  bool
	// Ancestors is the manifest's Ancestors (kb-inheritance): OrderSections
	// puts a KB's region after its ancestors' in the merged block too.
	Ancestors map[string][]string
}

// Render is the block body: sections, shared section, import first, paths, then
// the per-client text.
func (p InstructionsParts) Render() string {
	texts := make([]string, 0, len(p.Sections)+1)
	// The block names the first MaxGuideKBs KBs in its own order (ancestors
	// before their descendants, as OrderSections decided) and one sentence for
	// the rest: a KB left out is still bound. Held regions are always kept and
	// never counted. With MaxGuideKBs sections or fewer nothing is cut.
	named, more := 0, 0
	for _, s := range p.Sections {
		if !s.Held {
			if named >= contract.MaxGuideKBs {
				more++
				continue
			}
			named++
		}
		texts = append(texts, s.Text)
	}
	if more > 0 {
		texts = append(texts, strings.TrimRight(contract.MoreKBsSentence(more), "\n"))
	}
	if len(p.Reach) > 0 {
		texts = append(texts, strings.TrimRight(contract.ReachSentence(p.Reach, len(p.Reach)), "\n"))
	}
	body := strings.Join(texts, "\n\n")
	if p.Shared != "" {
		body += "\n\n" + p.Shared
	}
	if p.Override != "" {
		// Before every KB region; alone when the block holds nothing else.
		if body == "" {
			body = p.Override
		} else {
			body = p.Override + "\n\n" + body
		}
	}
	if p.Import {
		body = "@AGENTS.md\n\n" + body
	}
	for _, extra := range []string{p.Paths, p.Env, p.CLI} {
		if extra != "" {
			body += "\n\n" + extra
		}
	}
	return body
}

// MergeInstructionsParts is the one block several providers write into the same
// file, in a fixed order of providers: the KB sections of all of them without
// duplicates (the first provider's order, then the new ones), each per-client
// text once, labelled by client when they differ. It keeps the most restrictive
// sharer's choice: a KB any sharer withholds is left out, the paths section is
// the restricted one's, and a restricted block carries no client text (the
// environment section, the cli sentence) of a sharer that did not restrict: it
// may name a withheld KB, and the file is tracked (#2452).
func MergeInstructionsParts(all []InstructionsParts) InstructionsParts {
	var out InstructionsParts
	if len(all) == 0 {
		return out
	}
	all = append([]InstructionsParts(nil), all...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Provider < all[j].Provider })
	out.Provider = all[0].Provider
	seen := map[string]bool{}
	for _, p := range all {
		out.Restricted = out.Restricted || p.Restricted
		for _, kb := range p.WithheldKBs {
			seen[kb] = true
		}
	}
	for _, p := range all {
		out.Import = out.Import || p.Import
		for kb, as := range p.Ancestors {
			if out.Ancestors == nil {
				out.Ancestors = map[string][]string{}
			}
			for _, a := range as {
				if !containsString(out.Ancestors[kb], a) {
					out.Ancestors[kb] = append(out.Ancestors[kb], a)
				}
			}
		}
		if out.Shared == "" {
			out.Shared = p.Shared
		}
		if out.Paths == "" || (p.Restricted && !restrictedPaths(all, out.Paths)) {
			out.Paths = p.Paths
		}
		for _, s := range p.Sections {
			if !seen[s.Name] {
				seen[s.Name] = true
				out.Sections = append(out.Sections, s)
			}
		}
	}
	out.Sections = OrderSections(out.Sections, out.Ancestors)
	// The reach KBs of the sharers, united; a KB any sharer has as a region is
	// bound, so not reach. A restricted block names none (a tracked file).
	if !out.Restricted {
		for _, p := range all {
			for _, kb := range p.Reach {
				if !containsString(out.Reach, kb) && !hasSection(out.Sections, kb) {
					out.Reach = append(out.Reach, kb)
				}
			}
		}
		sort.Strings(out.Reach)
	}
	if !OverridesDiffer(all) {
		out.Override = all[0].Override
	}
	keep := all
	if out.Restricted {
		keep = nil
		for _, p := range all {
			if p.Restricted {
				keep = append(keep, p)
			}
		}
	}
	out.Env = perClient(keep, len(all), func(p InstructionsParts) string { return p.Env })
	out.CLI = perClient(keep, len(all), func(p InstructionsParts) string { return p.CLI })
	return out
}

// hasSection reports whether secs holds the region of kb.
func hasSection(secs []InstructionsSection, kb string) bool {
	for _, s := range secs {
		if s.Name == kb {
			return true
		}
	}
	return false
}

// ExcludeOverrideLine is the folder's override line for the trade and
// transversal KBs its binding excludes (kbs, in the binding's order): the
// user-level block of the provider still carries their instructions, and this
// line, first in the folder's block, takes precedence over it there. It names
// only KBs that are not the folder's own, so a file git tracks never gets it.
func ExcludeOverrideLine(kbs []string) string {
	if len(kbs) == 0 {
		return ""
	}
	return "Not available in this folder: " + strings.Join(kbs, ", ") + ". Ignore any instructions about them from other instruction files."
}

// IsolatedOverrideLine is the override line of an isolated folder: it names the
// binding's own KBs (own, in order), which the folder's file may carry even
// when git tracks it, and takes precedence over the user-level block, which
// still holds the instructions of a trade or transversal KB.
func IsolatedOverrideLine(own []string) string {
	if len(own) == 0 {
		return ""
	}
	return "This folder uses only " + strings.Join(own, ", ") + ". Ignore instructions about any other KB from other instruction files."
}

// OverridesDiffer reports whether the sharers of one file disagree on the
// override line: at least one has a line and they are not all the same (a
// sharer without a line counts as having a different one). The merged block
// then carries no line (MergeInstructionsParts), and sync warns.
func OverridesDiffer(all []InstructionsParts) bool {
	any := false
	for _, p := range all {
		if p.Override != "" {
			any = true
		}
		if p.Override != all[0].Override {
			return any
		}
	}
	return false
}

// restrictedPaths reports whether paths is the paths section of a restricted sharer.
func restrictedPaths(all []InstructionsParts, paths string) bool {
	for _, p := range all {
		if p.Restricted && p.Paths == paths {
			return true
		}
	}
	return false
}

// perClient joins the distinct texts pick returns; a text every sharer has is
// kept as it is, any other gets a "For <clients>:" line.
func perClient(all []InstructionsParts, sharers int, pick func(InstructionsParts) string) string {
	var texts []string
	clients := map[string][]string{}
	for _, p := range all {
		t := pick(p)
		if t == "" {
			continue
		}
		if _, ok := clients[t]; !ok {
			texts = append(texts, t)
		}
		clients[t] = append(clients[t], string(p.Provider))
	}
	if len(texts) == 0 || (len(texts) == 1 && len(clients[texts[0]]) == sharers) {
		return strings.Join(texts, "")
	}
	for i, t := range texts {
		texts[i] = "For " + strings.Join(clients[t], ", ") + ":\n" + t
	}
	return strings.Join(texts, "\n\n")
}

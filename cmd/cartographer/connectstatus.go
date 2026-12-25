package main

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// exitPartiallyConnected is the exit code of connect (and of the connect step
// of setup) when at least one provider ended "partially connected" or "not
// connected" because the write guard refused a destination (D148, #1693). 0 and
// 1 keep their meaning and 2 stays configuration/operational: the other
// providers still proceed, the code is the signal for a script.
const exitPartiallyConnected = 3

// connectNotWired collects, across the connect runs of one process, a
// "<provider> (<parts> skipped)" entry for each provider that ended partially
// or not connected: `setup` runs connect in-process and names them in place of
// "Cartographer is set up." (#1693).
var connectNotWired []string

// connectLinkRefused is set when a connect run of this process had a part
// refused for a symlink destination (not for an artifact's own content), so
// setup's closing line gives the symlink hint only then.
var connectLinkRefused bool

// connectUnusableConfig is set when a provider's config file was refused as not
// valid JSON or TOML: setup's closing line gives that fix, not the symlink one.
var connectUnusableConfig bool

// connectChangedConfig is set when a config file was refused as changed by
// another process (partChangedConfig): setup's closing line says to run again.
var connectChangedConfig bool

// The parts of a provider's wiring that connect names when the guard refused
// them. partMCPEntry is the one without which the agent cannot reach
// Cartographer at all.
const (
	partMCPEntry      = "MCP entry"
	partBootstrapHook = "bootstrap hook"
	// partUnusableConfig stands in for partMCPEntry when the provider's config
	// file is not valid JSON or TOML: it is no symlink, so it gets no symlink hint.
	partUnusableConfig = "client config"
	partFindingsHook   = "write-findings hook"
	// partChangedConfig is partUnusableConfig for a valid file that a client kept
	// changing while it was updated (#2639).
	partChangedConfig = "client config (changed)"
	partChangedFile   = "client file (changed)"
)

func hookPart(err error, part string) string {
	if configurator.ConfigChanged(err) {
		return partChangedFile
	}
	return part
}

// A refused config file travels as a string (its path): one that is valid but
// kept changing under two merges (#2639) carries changedSuffix, so the lines
// that name it say "run again" and not "fix it, or move it aside".
const changedSuffix = "\x00changed"

func configRef(err error, path string) string {
	if configurator.ConfigChanged(err) {
		return path + changedSuffix
	}
	return path
}

func refPath(ref string) string { return strings.TrimSuffix(ref, changedSuffix) }

func refChanged(ref string) bool { return strings.HasSuffix(ref, changedSuffix) }

// markUnusable replaces, for the providers whose config file was refused as
// unusable (applyMCPEntriesRefusals), the MCP entry part by partUnusableConfig.
func markUnusable(skipped map[string][]string, unusable map[string]string) map[string][]string {
	for p, ref := range unusable {
		skipped[p] = slices.DeleteFunc(skipped[p], func(s string) bool { return s == partMCPEntry })
		if refChanged(ref) {
			skipped[p] = appendUnique(skipped[p], partChangedConfig)
			continue
		}
		skipped[p] = appendUnique(skipped[p], partUnusableConfig)
	}
	return skipped
}

// skippedParts returns, per provider, what this run refused to write (#1693):
// the MCP entry, the hooks, and the kinds of artifact that came back in
// AppliedResult.Refused (skills, agents, hooks, instructions…), each once.
func skippedParts(refusedMCP []string, hooks map[string][]string, applied map[string]provisioning.AppliedResult) map[string][]string {
	out := map[string][]string{}
	for _, p := range refusedMCP {
		out[p] = appendUnique(out[p], partMCPEntry)
	}
	for p, parts := range hooks {
		out[p] = appendUnique(out[p], parts...)
	}
	for p, r := range applied {
		var kinds []string
		for _, a := range r.Refused {
			if !containsArtifact(r.RefusedChanged, a) {
				kinds = appendUnique(kinds, pluralKind(escapeControl(a.Kind)))
			}
		}
		sort.Strings(kinds)
		if len(kinds) > 0 {
			out[p] = appendUnique(out[p], kinds...)
		}
		if r.ChangedFile != "" {
			out[p] = appendUnique(out[p], partChangedFile)
		}
		if r.InvalidFile != "" {
			out[p] = appendUnique(out[p], partUnusableConfig)
		}
	}
	return out
}

func containsArtifact(list []contract.Artifact, a contract.Artifact) bool {
	return slices.ContainsFunc(list, func(b contract.Artifact) bool { return b.Kind == a.Kind && b.Name == a.Name && b.Source == a.Source })
}

// pluralKind names a kind of artifact in the plural: "skill" is "skills", and
// "instructions", which is one kind already in the plural, stays as it is.
func pluralKind(kind string) string {
	if strings.HasSuffix(kind, "s") {
		return kind
	}
	return kind + "s"
}

// symlinkHint names the opt-in beside the refusal in a status line.
func symlinkHint(p string) string {
	return fmt.Sprintf(" (replace the link or list it under providers.%s.allow_symlinks with cartographer client symlinks %s --add <link>)", p, p)
}

// invalidKinds returns, per provider, the parts of skipped that are kinds of
// artifact refused only for their own content (AppliedResult.RefusedInvalid):
// no symlink is involved, so they get no symlink hint (#2531). A kind that also
// has an artifact refused for its destination is not in the set.
func invalidKinds(applied map[string]provisioning.AppliedResult) map[string][]string {
	out := map[string][]string{}
	for p, r := range applied {
		invalid := map[string]bool{}
		for _, a := range r.RefusedInvalid {
			invalid[a.Kind+"\x00"+a.Name+"\x00"+a.Source] = true
		}
		link := map[string]bool{}
		var kinds []string
		for _, a := range r.Refused {
			part := pluralKind(escapeControl(a.Kind))
			if invalid[a.Kind+"\x00"+a.Name+"\x00"+a.Source] {
				kinds = appendUnique(kinds, part)
			} else {
				link[part] = true
			}
		}
		kinds = slices.DeleteFunc(kinds, func(k string) bool { return link[k] })
		sort.Strings(kinds)
		if len(kinds) > 0 {
			out[p] = kinds
		}
	}
	return out
}

// providerStatusLine is the line `connect` prints for one provider after a real
// run: connected (nothing refused), partially connected (some parts refused) or
// not connected (the MCP entry was refused, whatever else was written). The
// second result is false when the provider is not fully wired. invalid names the
// parts refused for their own content, which are not a symlink's.
func providerStatusLine(p string, skipped, invalid []string) (string, bool) {
	if len(skipped) == 0 {
		return "connected: " + p, true
	}
	var link []string
	for _, part := range skipped {
		if part != partChangedFile && !slices.Contains(invalid, part) {
			link = append(link, part)
		}
	}
	var refusedClause string
	if len(invalid) > 0 {
		refusedClause = fmt.Sprintf("%s: refused artifact, the KB holds one this client refuses: the warning above names it and the fix", strings.Join(invalid, ", "))
	}
	switch {
	case slices.Contains(skipped, partChangedConfig):
		return fmt.Sprintf("not connected: %s (its config file was changed by another process while it was being updated: run sync again)", p), false
	case slices.Contains(skipped, partUnusableConfig):
		line := fmt.Sprintf("not connected: %s (its config file is not valid JSON or TOML: the warning above names it; fix it, or move it aside, then run sync)", p)
		// Parts refused for a symlink in the same run are named too.
		if other := slices.DeleteFunc(slices.Clone(link), func(s string) bool { return s == partUnusableConfig }); len(other) > 0 {
			line += fmt.Sprintf("; %s skipped: destination is a symlink%s", strings.Join(other, ", "), symlinkHint(p))
		}
		return line, false
	case slices.Contains(skipped, partMCPEntry):
		line := fmt.Sprintf("not connected: %s (%s skipped: destination is a symlink)%s", p, strings.Join(link, ", "), symlinkHint(p))
		if refusedClause != "" {
			line = fmt.Sprintf("not connected: %s (%s skipped: destination is a symlink; %s)%s", p, strings.Join(link, ", "), refusedClause, symlinkHint(p))
		}
		return line, false
	case slices.Contains(skipped, partChangedFile):
		return fmt.Sprintf("partially connected: %s (a client file was changed by another process while it was being updated: run sync again; the warnings above name what was skipped)", p), false
	case len(link) == 0:
		return fmt.Sprintf("partially connected: %s (skipped: %s)", p, refusedClause), false
	case refusedClause != "":
		return fmt.Sprintf("partially connected: %s (skipped: %s: destination is a symlink; %s)%s", p, strings.Join(link, ", "), refusedClause, symlinkHint(p)), false
	default:
		return fmt.Sprintf("partially connected: %s (skipped: %s: destination is a symlink)%s", p, strings.Join(link, ", "), symlinkHint(p)), false
	}
}

// printProviderStatuses prints providerStatusLine for each provider and returns
// the exit code the run earns: exitPartiallyConnected when any is not fully
// wired, 0 otherwise.
func printProviderStatuses(w io.Writer, providers []string, skipped map[string][]string, applied map[string]provisioning.AppliedResult) int {
	code := 0
	invalid := invalidKinds(applied)
	for _, p := range providers {
		line, ok := providerStatusLine(p, skipped[p], invalid[p])
		for _, part := range skipped[p] {
			if part == partChangedConfig || part == partChangedFile {
				connectChangedConfig = true
			} else if part == partUnusableConfig {
				connectUnusableConfig = true
			} else if !slices.Contains(invalid[p], part) {
				connectLinkRefused = true
			}
		}
		fmt.Fprintln(w, line)
		if !ok {
			code = exitPartiallyConnected
			connectNotWired = append(connectNotWired, notWired([]string{p}, skipped))
		}
	}
	return code
}

// notWired names the providers of skipped that are not fully connected, with
// the parts refused, for the summary of setup. "" when there are none.
func notWired(providers []string, skipped map[string][]string) string {
	var parts []string
	for _, p := range providers {
		if s := skipped[p]; len(s) > 0 {
			parts = append(parts, fmt.Sprintf("%s (%s skipped)", p, strings.Join(s, ", ")))
		}
	}
	return strings.Join(parts, "; ")
}

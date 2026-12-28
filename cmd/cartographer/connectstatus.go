package main

import (
	"errors"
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
// refused for a symlink destination, so setup's closing line gives the symlink
// hint only then; connectCopyFailed and connectInvalidRefused do the same for a
// copy that could not be made and for an artifact's own content.
var connectLinkRefused, connectCopyFailed, connectInvalidRefused, connectMarkersCorrupt bool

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

// hookPart is the part recorded for a refused hook: part, unless the refusal is
// about the config file the registration reads, which is no symlink.
func hookPart(err error, part string) string {
	switch {
	case configurator.ConfigChanged(err):
		return partChangedFile
	case errors.Is(err, configurator.ErrUnusableConfig):
		return partUnusableConfig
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
		// A removal or a repair alone stays a warning for connect: the provider
		// is still wired. sync counts it too (syncSkippedParts).
		if r.ChangedFile != "" && slices.ContainsFunc(r.Refused, func(a contract.Artifact) bool { return containsArtifact(r.RefusedChanged, a) }) {
			out[p] = appendUnique(out[p], partChangedFile)
		}
		if r.InvalidFile != "" {
			out[p] = appendUnique(out[p], partUnusableConfig)
		}
	}
	return out
}

// syncSkippedParts is skippedParts for a sync, where anything left undone over
// a changed file counts, a refused removal included.
func syncSkippedParts(refusedMCP []string, applied map[string]provisioning.AppliedResult) map[string][]string {
	out := skippedParts(refusedMCP, nil, applied)
	for p, r := range applied {
		if r.ChangedFile != "" {
			out[p] = appendUnique(out[p], partChangedFile)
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

// partsByCause sorts the skipped parts of a provider by the cause of the
// refusal, as the last line of sync does (#3048). A kind of artifact refused for
// several causes is in each; a config or client file is in none.
type partsByCause struct{ link, copy, markers, invalid, unknown []string }

// corruptMCP says the MCP entry was refused for a corrupted marker block
// (applyMCPEntriesRefusals), which is no link.
func byCause(skipped []string, r provisioning.AppliedResult, corruptMCP bool) partsByCause {
	var out partsByCause
	for _, part := range skipped {
		switch part {
		case partChangedFile, partChangedConfig, partUnusableConfig:
		case partMCPEntry, partBootstrapHook, partFindingsHook:
			if part == partMCPEntry && corruptMCP {
				out.markers = append(out.markers, part)
				continue
			}
			// Refused by the guard on the client's own files: a link.
			out.link = append(out.link, part)
		default:
			c := refusalCauses(r, part)
			if c.link {
				out.link = append(out.link, part)
			}
			if c.copy {
				out.copy = append(out.copy, part)
			}
			if c.invalid {
				out.invalid = append(out.invalid, part)
			}
			if c.unknown || c == (causes{}) {
				out.unknown = append(out.unknown, part)
			}
		}
	}
	return out
}

// providerStatusLine is the line `connect` prints for one provider after a real
// run: connected (nothing refused), partially connected (some parts refused) or
// not connected (the MCP entry was refused, whatever else was written). The
// second result is false when the provider is not fully wired. applied tells the
// cause of each refused kind of artifact, corruptMCP that of the MCP entry, and
// copies is the folder of the copies of edited files.
func providerStatusLine(p string, skipped []string, applied provisioning.AppliedResult, corruptMCP bool, copies string) (string, bool) {
	if len(skipped) == 0 {
		return "connected: " + p, true
	}
	parts := byCause(skipped, applied, corruptMCP)
	link := parts.link
	var refusedClause string
	if len(parts.invalid) > 0 {
		refusedClause = fmt.Sprintf("%s: refused artifact, the KB holds one this client refuses: the warning above names it and the fix", strings.Join(parts.invalid, ", "))
	}
	var copyClause string
	if len(parts.copy) > 0 {
		copyClause = fmt.Sprintf("%s: the edited files could not be copied: close the program that holds them, or check space and write access in %s, then run sync again", strings.Join(parts.copy, ", "), escapeControl(copies))
	}
	var markerClause string
	if len(parts.markers) > 0 {
		markerClause = strings.Join(parts.markers, ", ") + " skipped: its marker block is corrupted: fix the markers by hand (`cartographer doctor` lists the file)"
	}
	// No advice for a cause nobody recognised.
	var unknownClause string
	if len(parts.unknown) > 0 {
		unknownClause = strings.Join(parts.unknown, ", ") + " skipped"
	}
	const changedClause = "a client file was changed by another process while it was being updated: run sync again; the warnings above name what was skipped"
	changed := slices.Contains(skipped, partChangedFile)
	var linkClause, hint string
	if len(link) > 0 {
		linkClause = strings.Join(link, ", ") + " skipped: destination is a symlink"
		hint = symlinkHint(p)
	}
	// with appends the non-empty clauses to a line that already names a cause.
	with := func(line string, clauses ...string) string {
		for _, c := range clauses {
			if c != "" {
				line += "; " + c
			}
		}
		return line
	}
	var changedToo string
	if changed {
		changedToo = changedClause
	}
	switch {
	case slices.Contains(skipped, partChangedConfig):
		return with(fmt.Sprintf("not connected: %s (its config file was changed by another process while it was being updated: run sync again)", p), linkClause+hint, markerClause, copyClause, refusedClause, unknownClause), false
	case slices.Contains(skipped, partUnusableConfig):
		line := fmt.Sprintf("not connected: %s (its config file is not valid JSON or TOML: the warning above names it; fix it, or move it aside, then run sync)", p)
		// Parts refused for another cause in the same run are named too.
		return with(line, linkClause+hint, markerClause, copyClause, refusedClause, unknownClause, changedToo), false
	case slices.Contains(skipped, partMCPEntry):
		var clauses []string
		for _, c := range []string{linkClause, markerClause, copyClause, refusedClause, unknownClause, changedToo} {
			if c != "" {
				clauses = append(clauses, c)
			}
		}
		return fmt.Sprintf("not connected: %s (%s)%s", p, strings.Join(clauses, "; "), hint), false
	case changed && len(link) == 0 && copyClause == "" && refusedClause == "" && unknownClause == "":
		return fmt.Sprintf("partially connected: %s (%s)", p, changedClause), false
	default:
		// The unknown cause goes first: the hint at the end is not its advice.
		var clauses []string
		if len(parts.unknown) > 0 {
			clauses = append(clauses, strings.Join(parts.unknown, ", "))
		}
		if copyClause != "" {
			clauses = append(clauses, copyClause)
		}
		if len(link) > 0 {
			clauses = append(clauses, strings.Join(link, ", ")+": destination is a symlink")
		}
		for _, c := range []string{refusedClause, changedToo} {
			if c != "" {
				clauses = append(clauses, c)
			}
		}
		return fmt.Sprintf("partially connected: %s (skipped: %s)%s", p, strings.Join(clauses, "; "), hint), false
	}
}

// printProviderStatuses prints providerStatusLine for each provider and returns
// the exit code the run earns: exitPartiallyConnected when any is not fully
// wired, 0 otherwise.
func printProviderStatuses(w io.Writer, providers []string, skipped map[string][]string, applied map[string]provisioning.AppliedResult, corruptMCP []string, copies string) int {
	code := 0
	for _, p := range providers {
		corrupt := slices.Contains(corruptMCP, p)
		line, ok := providerStatusLine(p, skipped[p], applied[p], corrupt, copies)
		parts := byCause(skipped[p], applied[p], corrupt)
		connectMarkersCorrupt = connectMarkersCorrupt || len(parts.markers) > 0
		connectLinkRefused = connectLinkRefused || len(parts.link) > 0
		connectCopyFailed = connectCopyFailed || len(parts.copy) > 0
		connectInvalidRefused = connectInvalidRefused || len(parts.invalid) > 0
		for _, part := range skipped[p] {
			if part == partChangedConfig || part == partChangedFile {
				connectChangedConfig = true
			} else if part == partUnusableConfig {
				connectUnusableConfig = true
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

// setupRefusalFix is the advice of setup's closing line for the refusals of its
// connect runs, "" when the cause is not known.
func setupRefusalFix() string {
	const linkFix = "Replace the symlink named in the warnings above with a regular file or directory, or list it under providers.<provider>.allow_symlinks with `cartographer client symlinks <provider> --add <link>`"
	const unusableFix = "A client config file is not valid JSON or TOML: the warning above names it; fix it, or move it aside (it is never deleted for you)"
	switch {
	case connectChangedConfig && !connectUnusableConfig && !connectLinkRefused:
		return "A client config file was changed by another process while it was being updated: the warning above names it, nothing was written"
	case connectUnusableConfig && !connectLinkRefused:
		return unusableFix
	case connectUnusableConfig:
		return unusableFix + ". Also: " + strings.ToLower(linkFix[:1]) + linkFix[1:]
	case connectLinkRefused || len(connectNotWired) == 0:
		return linkFix
	case connectMarkersCorrupt:
		return "A marker block is corrupted: fix the markers by hand (`cartographer doctor` lists the file)"
	case connectCopyFailed:
		return "The edited files could not be copied: close the program that holds them, or check space and write access in the folder named above"
	case connectInvalidRefused:
		return "The KB holds an artifact this client refuses: the warning above names it and the fix (in the KB, not on this machine)"
	}
	return ""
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

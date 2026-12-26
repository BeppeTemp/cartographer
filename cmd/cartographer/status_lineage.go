package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// lineageUnresolvedStatus is one relation `status` reports as not followed:
// the seed KB that declares it, the name as written and the server's reason.
type lineageUnresolvedStatus struct {
	KB     string `json:"kb"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
	// Projected is set when the KB not followed is a projected ancestor of the
	// seed: this token cannot read it, yet its rules and the skills it marked
	// `inherit: true` are installed here. Read from the lock, never stored.
	Projected bool `json:"projected,omitempty"`
}

// lineageReasonText is the sentence for a reason of the server's closed set. One
// sentence covers an absent and an unreadable target, so output never tells
// which; an unknown reason is printed escaped, as sent.
func lineageReasonText(reason string) string {
	switch reason {
	case "not_mounted":
		return "no mounted KB readable with this token matches"
	case "remote_mismatch":
		return "the mounted KB's origin differs from the declared remote"
	case "no_remote":
		return "the mounted KB has no usable origin to match"
	case "self":
		return "the KB declares itself"
	case "cycle":
		return "the relation closes a cycle"
	case "too_deep":
		return "the chain of relations is too deep"
	case clientconfig.LineageReasonPartial:
		return "this token reads the KB only in part (scoped to maps, journals or types), so it is left out of the binding; its rules and skills still arrive as inheritance through the KBs that depend on it, when its descent allows"
	}
	return escapeControl(reason)
}

// projectedReasonText is the sentence for an unresolved relation whose target is
// a projected ancestor (kb-inheritance): it is not bound as a KB here, and that
// is the intended state, so nothing is to be fixed.
const projectedReasonText = "it is a projected ancestor this token cannot read; its rules and the skills it marked `inherit: true` are installed here through the KBs that depend on it, nothing to fix"

// markProjected sets Projected on each relation whose target has artifacts in
// installed and whose reason is not_mounted (a lock's counts by source, `kb:<name>`).
func markProjected(unresolved []lineageUnresolvedStatus, installed map[string]int) []lineageUnresolvedStatus {
	if len(unresolved) == 0 || len(installed) == 0 {
		return unresolved
	}
	out := slices.Clone(unresolved)
	for i := range out {
		out[i].Projected = out[i].Reason == "not_mounted" && installed["kb:"+out[i].Name] > 0
	}
	return out
}

// lineageReasonFix is the fix a reason implies; none says the KB exists.
func lineageReasonFix(reason string) string {
	if reason == "not_mounted" {
		return "mount it on the server or fix the relation in the KB's settings.yaml"
	}
	if reason == clientconfig.LineageReasonPartial {
		return "give the token a whole-KB grant on it (the rest of the binding works without it)"
	}
	return "fix the relation in the KB's settings.yaml"
}

// storedUnresolved lists the stored unresolved relations of seeds, in order.
func storedUnresolved(cfg *clientconfig.Config, seeds []string) []lineageUnresolvedStatus {
	var out []lineageUnresolvedStatus
	for _, seed := range seeds {
		for _, u := range cfg.Lineage(seed).Unresolved {
			out = append(out, lineageUnresolvedStatus{KB: seed, Name: u.Name, Reason: u.Reason})
		}
	}
	return out
}

// printLineageLines prints the lineage and the relations not followed.
func printLineageLines(lineage map[string][]string, unresolved []lineageUnresolvedStatus) {
	for _, k := range slices.Sorted(maps.Keys(lineage)) {
		fmt.Printf("    lineage: %s (from %s)\n", escapeControl(k), escapeControl(strings.Join(lineage[k], ", ")))
	}
	for _, u := range unresolved {
		if u.Projected {
			fmt.Printf("    relation %s -> %s not followed: %s\n", escapeControl(u.KB), escapeControl(u.Name), projectedReasonText)
			continue
		}
		fmt.Printf("    relation %s -> %s not followed: %s\n", escapeControl(u.KB), escapeControl(u.Name), lineageReasonText(u.Reason))
	}
}

// subtreeStatus names each KB a workspace binding serves read-only by subtree
// with the own KBs it was stored under (`subtree` in the JSON).
func subtreeStatus(cfg *clientconfig.Config, w clientconfig.WorkspaceBinding) map[string][]string {
	if len(w.SubtreeKBs) == 0 {
		return nil
	}
	out := map[string][]string{}
	for _, k := range w.SubtreeKBs {
		out[k] = cfg.SubtreeSeeds(w, k)
	}
	return out
}

// printSubtreeLines prints the subtree KBs of a workspace.
func printSubtreeLines(subtree map[string][]string) {
	for _, k := range slices.Sorted(maps.Keys(subtree)) {
		fmt.Printf("    subtree: %s (of %s)\n", escapeControl(k), escapeControl(strings.Join(subtree[k], ", ")))
	}
}

// providerLineage is the lineage of a provider-scope binding by KB, as the
// workspace one: each KB with the own KBs whose closure holds it.
func providerLineage(cfg *clientconfig.Config, provider string) map[string][]string {
	own, _ := cfg.BoundOwnKBs(provider)
	var out map[string][]string
	for _, k := range cfg.ProviderLineage(provider) {
		for _, seed := range own {
			if slices.Contains(cfg.Lineage(seed).Closure, k) {
				if out == nil {
					out = map[string][]string{}
				}
				out[k] = append(out[k], seed)
			}
		}
	}
	return out
}

// lineageSeedPlaces maps each seed KB a provider binds by hand to where it is
// bound (a path, or the provider's own list) and what that binding already
// holds or excludes.
type lineageSeedPlace struct {
	where              string
	own, have, exclude []string
	stored             []string
}

func lineageSeedPlaces(cfg *clientconfig.Config, provider string) map[string][]lineageSeedPlace {
	out := map[string][]lineageSeedPlace{}
	add := func(where string, own, have, exclude []string) {
		for _, seed := range own {
			out[seed] = append(out[seed], lineageSeedPlace{where: where, own: own, have: have, exclude: exclude, stored: cfg.Lineage(seed).Closure})
		}
	}
	for _, w := range cfg.WorkspaceBindings(provider) {
		if w.FollowsLineage() {
			add(w.Path, w.OwnKBs(), w.KBs, w.Exclude)
		}
	}
	if own, explicit := cfg.BoundOwnKBs(provider); explicit && !cfg.Clients[provider].NoLineage {
		eff, _ := cfg.BoundKBs(provider)
		add("the client's own list", own, eff, cfg.RunNames(cfg.Clients[provider].Exclude))
	}
	return out
}

// lineageDrift compares the closures the status pull saw (rels) with the stored
// ones, only for a seed whose pull carried `relations`; a seed not pulled is
// not compared. Each difference is a reason sync would act on. A seed whose
// stored closure has a KB of held is left as it was by sync, so not compared.
func lineageDrift(cfg *clientconfig.Config, provider string, rels map[string]contract.Relations, held []string) []string {
	var out []string
	places := lineageSeedPlaces(cfg, provider)
	for _, seed := range slices.Sorted(maps.Keys(places)) {
		rel, ok := rels[seed]
		if !ok || slices.ContainsFunc(cfg.Lineage(seed).Closure, func(kb string) bool { return slices.Contains(held, kb) }) {
			continue
		}
		fresh := lineageFromRelations(cfg, seed, rel).Closure
		for _, pl := range places[seed] {
			for _, k := range fresh {
				if !slices.Contains(pl.have, k) && !slices.Contains(pl.exclude, k) {
					out = append(out, fmt.Sprintf("lineage changed (%s would be bound in %s)", escapeControl(k), escapeControl(pl.where)))
				}
			}
			for _, k := range pl.stored {
				if !slices.Contains(fresh, k) && slices.Contains(pl.have, k) && !slices.Contains(pl.own, k) {
					out = append(out, fmt.Sprintf("lineage changed (%s would be unbound in %s)", escapeControl(k), escapeControl(pl.where)))
				}
			}
		}
	}
	return out
}

// lastChangeStillBound is the last change as `status` shows it: the KBs it
// added that the current bindings no longer hold are dropped, so a KB that
// `--no-lineage` or an edited `--exclude` took away is not still reported as
// pulled in. The stored change is left as it was (nothing derived is written by
// a bind) and what it removed stays: that is history, not a claim about now.
func lastChangeStillBound(cfg *clientconfig.Config, c *clientconfig.DerivedChange) *clientconfig.DerivedChange {
	if c == nil || len(c.Added) == 0 {
		return c
	}
	held := map[[4]string]bool{}
	for it := range bindingSnapshot(cfg, cfg.Agents) {
		held[[4]string{it.KB, it.Path, it.Via, it.Provider}] = true
	}
	out := *c
	out.Added = nil
	for _, it := range c.Added {
		if held[[4]string{it.KB, it.Path, it.Via, it.Provider}] {
			out.Added = append(out.Added, it)
		}
	}
	if len(out.Added)+len(out.Removed) == 0 {
		return nil
	}
	return &out
}

// lastChangeLine is the `last change` line of `status`: the date, the vias and
// every KB added or removed with where it went and why.
func lastChangeLine(c *clientconfig.DerivedChange) string {
	if c == nil || len(c.Added)+len(c.Removed) == 0 {
		return ""
	}
	vias := map[string]bool{}
	var parts []string
	item := func(sign string, it clientconfig.DerivedChangeItem) {
		vias[it.Via] = true
		where := it.Path
		if it.Provider != "" {
			where = "provider " + it.Provider
		}
		why := "paths.yaml of " + it.KB
		switch it.Via {
		case clientconfig.LastChangeViaLineage:
			why = "lineage of " + it.From
		case clientconfig.LastChangeViaSubtree:
			why = "subtree of " + it.From
		}
		parts = append(parts, fmt.Sprintf("%s %s in %s (%s)", sign, escapeControl(it.KB), escapeControl(where), escapeControl(why)))
	}
	for _, it := range c.Added {
		item("+", it)
	}
	for _, it := range c.Removed {
		item("-", it)
	}
	via := slices.Sorted(maps.Keys(vias))
	sort.Strings(via)
	date, _, _ := strings.Cut(c.At, "T")
	return fmt.Sprintf("last change %s (%s): %s", escapeControl(date), escapeControl(strings.Join(via, ", ")), strings.Join(parts, ", "))
}

// isolatedOnlySeed says kb is an own KB of an isolated workspace binding and of
// no binding that follows lineage (workspace or provider scope).
func isolatedOnlySeed(cfg *clientconfig.Config, kb string) bool {
	found := false
	for _, list := range cfg.Workspaces {
		for _, w := range list {
			if !slices.Contains(cfg.RunNames(w.OwnKBs()), kb) {
				continue
			}
			if w.FollowsLineage() {
				return false
			}
			found = found || w.Isolated
		}
	}
	for p := range cfg.Clients {
		if own, explicit := cfg.BoundOwnKBs(p); explicit && slices.Contains(own, kb) && !cfg.Clients[p].NoLineage {
			return false
		}
	}
	for _, list := range cfg.Derived().Bindings {
		for _, b := range list {
			if slices.Contains(b.KBs, kb) {
				return false
			}
		}
	}
	return found
}

// checkLineage is `doctor`'s view of the relations the server could not
// resolve: one warning per stored relation, for workspace and provider seeds
// alike. No finding says the target exists: the server answers alike for an
// absent and an unreadable KB.
func checkLineage(dir string, cfg *clientconfig.Config) []doctorFinding {
	var out []doctorFinding
	seeds := slices.Sorted(maps.Keys(lineageSeedsOf(cfg, cfg.Derived().Bindings)))
	// A KB bound only by isolated folders follows no relation: nothing to warn of.
	seeds = slices.DeleteFunc(seeds, func(kb string) bool { return isolatedOnlySeed(cfg, kb) })
	for _, u := range storedUnresolved(cfg, seeds) {
		out = append(out, doctorFinding{
			Check: "lineage", Severity: doctorWarning, Path: filepath.Join(dir, clientconfig.FileName),
			Message: fmt.Sprintf("relation %s -> %s not followed: %s", escapeControl(u.KB), escapeControl(u.Name), lineageReasonText(u.Reason)),
			Fix:     lineageReasonFix(u.Reason),
		})
	}
	return out
}

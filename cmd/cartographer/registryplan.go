package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

// The reasons of an unmount, shown in skipped_kbs.
const (
	registryArchivedReason = "archived by its registry entry"
	registryRevokedReason  = "revoked by its registry entry"
)

// registryFolder is a KB the server has on disk, mounted or not.
type registryFolder struct {
	Origin string // the URL of origin, "" when there is none
	Mark   string // registryMarkKey of the local git config
}

// registryState is what a pass of the registry is decided on. Whoever builds it
// reads the disk: planRegistry does no I/O.
type registryState struct {
	// Entries and Findings are those of kbregistry.Read.
	Entries  []kbregistry.Entry
	Findings []kbregistry.Finding
	Remotes  kbregistry.Remotes
	Registry string // the registry KB's own name
	// Configured holds the names of kbs[] and --kb and the aliases.
	Configured map[string]bool
	Mounted    map[string]registryFolder
	// Folders are those under data. An empty directory is not one: the clone
	// takes it over.
	Folders map[string]registryFolder
	// Existing are the names under data, as the filesystem spells them.
	Existing []string
	// Previous is the Names of the previous plan.
	Previous []string
}

type registryVerb int

const (
	registryKeep registryVerb = iota
	registryMount
	registryUnmount
)

// registryAction is what the server has to do for one entry.
type registryAction struct {
	Entry  kbregistry.Entry
	Adopt  bool // write the registry's mark on the folder, before Verb
	Verb   registryVerb
	Reason string // of an unmount
}

type registryPlan struct {
	// Actions are in the order of the entries. An entry that is ignored has none.
	Actions  []registryAction
	Findings []kbregistry.Finding
	// Removed are the names of the previous plan with no entry any more.
	Removed []string
	// Names are the names that have an entry and are not shadowed.
	Names []string
}

// planRegistry decides, for every entry of the registry, what the server has to
// do. It holds all the rules: what runs the plan never decides again.
func planRegistry(in registryState) registryPlan {
	plan := registryPlan{Findings: slices.Clone(in.Findings)}
	present := map[string]bool{} // names with an entry, valid or not
	failed := map[string]bool{}
	for _, f := range in.Findings {
		present[f.Entry] = true
		if f.Severity == kbregistry.SeverityError {
			failed[f.Entry] = true
		}
	}
	for _, e := range in.Entries {
		present[e.Name] = true
	}
	// Without case: a case-insensitive filesystem makes "A" and "a" one folder.
	shadowed := func(name string) bool {
		if strings.EqualFold(name, in.Registry) {
			return true
		}
		for configured, ok := range in.Configured {
			if ok && strings.EqualFold(name, configured) {
				return true
			}
		}
		return false
	}
	// spelled is, for a lower-cased name, who holds it: a folder under data,
	// else the first entry.
	spelled := map[string]string{}
	for _, name := range in.Existing {
		spelled[strings.ToLower(name)] = name
	}
	report := func(name, code, detail string) {
		plan.Findings = append(plan.Findings, kbregistry.Finding{Code: code, Entry: name, Detail: detail, Severity: kbregistry.SeverityError})
	}

	// Shadowed names go first, whatever their entry says: an invalid one too.
	for _, name := range slices.Sorted(maps.Keys(present)) {
		if shadowed(name) {
			report(name, "shadowed_by_config", fmt.Sprintf("kbs[] already serves %q; the entry is ignored", name))
			continue
		}
		plan.Names = append(plan.Names, name)
	}
	for _, name := range in.Previous {
		if !present[name] {
			plan.Removed = append(plan.Removed, name)
		}
	}

	for _, e := range in.Entries {
		if shadowed(e.Name) || failed[e.Name] {
			continue
		}
		lower := strings.ToLower(e.Name)
		if other, ok := spelled[lower]; ok && other != e.Name && !slices.Contains(in.Existing, e.Name) {
			report(e.Name, "not_registry_kb", fmt.Sprintf("the name %q differs only by case from %q; the entry is ignored", e.Name, other))
			plan.Findings[len(plan.Findings)-1].Other = other
			continue
		}
		spelled[lower] = e.Name
		active := e.Lifecycle == "active"
		if active && !in.Remotes.Allows(e.Remote) {
			report(e.Name, "remote_not_allowed", errRemoteNotAllowed.Error())
			continue
		}
		folder, mounted := in.Mounted[e.Name]
		onDisk := mounted
		if !mounted {
			folder, onDisk = in.Folders[e.Name]
		}
		a := registryAction{Entry: e}
		owned := onDisk && folder.Mark == in.Registry
		// An archived or revoked entry is not asked for its origin.
		if onDisk && active && !sameRemoteKey(folder.Origin, e.Remote) {
			report(e.Name, "remote_mismatch", "the folder under data has another origin than the entry's remote")
			continue
		}
		if onDisk && !owned {
			if !active {
				report(e.Name, "not_registry_kb", fmt.Sprintf("the KB %q was not created or adopted by the registry; the entry is ignored", e.Name))
				continue
			}
			a.Adopt = true
		}
		switch {
		case active && !mounted:
			a.Verb = registryMount
		case !active && mounted:
			a.Verb, a.Reason = registryUnmount, registryArchivedReason
			if e.Lifecycle == "revoked" {
				a.Reason = registryRevokedReason
			}
		}
		plan.Actions = append(plan.Actions, a)
	}
	return plan
}

// sameRemoteKey compares two origins with kbregistry.RemoteKey; one that has no
// key equals nothing.
func sameRemoteKey(a, b string) bool {
	ka, errA := kbregistry.RemoteKey(a)
	kb, errB := kbregistry.RemoteKey(b)
	return errA == nil && errB == nil && ka == kb
}

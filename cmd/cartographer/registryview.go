package main

import (
	"slices"
	"time"

	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// registryView is what the last complete pass read, for kb_status. It is never
// changed once published: requests read it beside the follower.
type registryView struct {
	head     string
	names    []string // the entries that are not shadowed
	total    int      // every name with an entry
	entries  map[string]kbregistry.Entry
	findings []mcpserver.RegistryFinding // ordered by entry
	foreign  map[string]bool             // mounted, neither created nor adopted by the registry
}

// publishView makes the judgement of a pass readable by kb_status.
func (f *registryFollower) publishView(head string, entries []kbregistry.Entry, plan registryPlan) {
	v := &registryView{head: head, names: plan.Names, entries: map[string]kbregistry.Entry{}, foreign: map[string]bool{}}
	for _, n := range plan.Names {
		if k, ok := f.lm.kbByName(n); ok && registryMark(k.Root) != f.cfg.Registry.KB {
			v.foreign[n] = true
		}
	}
	present, failed := map[string]bool{}, map[string]bool{}
	for _, fd := range plan.Findings {
		present[fd.Entry] = true
		if fd.Severity == kbregistry.SeverityError {
			failed[fd.Entry] = true
		}
		v.findings = append(v.findings, mcpserver.RegistryFinding{Entry: fd.Entry, Code: fd.Code, Detail: fd.Detail, Other: fd.Other})
	}
	slices.SortStableFunc(v.findings, func(a, b mcpserver.RegistryFinding) int {
		switch {
		case a.Entry < b.Entry:
			return -1
		case a.Entry > b.Entry:
			return 1
		}
		return 0
	})
	for _, e := range entries {
		present[e.Name] = true
		if !failed[e.Name] {
			v.entries[e.Name] = e
		}
	}
	v.total = len(present)
	f.view.Store(v)
}

// passed records that the registry KB was read and is followed up to now.
func (f *registryFollower) passed() {
	now := f.now()
	f.lastPass.Store(&now)
}

// info is the kb_status source of the KB name (mcpserver.SetRegistryInfo).
func (f *registryFollower) info(name string) (mcpserver.RegistryInfo, bool) {
	v := f.view.Load()
	if v == nil {
		return mcpserver.RegistryInfo{}, false
	}
	if name == f.cfg.Registry.KB {
		info := mcpserver.RegistryInfo{Registry: true, Entries: v.total, Head: v.head, Findings: v.findings}
		if at := f.lastPass.Load(); at != nil {
			info.LastPass = at.UTC().Format(time.RFC3339)
		}
		for _, n := range v.names {
			if _, ok := f.lm.kbByName(n); ok && !v.foreign[n] {
				info.Mounted++
			}
		}
		return info, true
	}
	var info mcpserver.RegistryInfo
	e, valid := v.entries[name]
	if valid {
		info = mcpserver.RegistryInfo{Project: e.Project, Owner: e.Owner, Parent: e.Parent, Visibility: e.Visibility, Lifecycle: e.Lifecycle, Grants: e.DeclaredGrants}
	}
	for _, fd := range v.findings {
		if fd.Entry == name {
			info.Findings = append(info.Findings, fd)
		}
	}
	return info, valid || len(info.Findings) > 0
}

// registryInfo asks the follower, once there is one.
func (lm *liveMounter) registryInfo(name string) (mcpserver.RegistryInfo, bool) {
	f := lm.registry.Load()
	if f == nil {
		return mcpserver.RegistryInfo{}, false
	}
	return f.info(name)
}

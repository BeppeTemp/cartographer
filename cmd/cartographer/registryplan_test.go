package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

const (
	planRemote = "https://git.example.com/kbs/kb-p1.git"
	planOther  = "https://git.example.com/kbs/other.git"
)

// AC-kb-registry-45
// AC-kb-registry-46
func TestPlanRegistry(t *testing.T) {
	t.Parallel()
	remotes, err := kbregistry.ParseRemotes([]string{"https://git.example.com/kbs"})
	if err != nil {
		t.Fatal(err)
	}
	entry := func(lifecycle string) kbregistry.Entry {
		return kbregistry.Entry{Name: "kb-p1", Remote: planRemote, Lifecycle: lifecycle}
	}
	state := func(e kbregistry.Entry) registryState {
		return registryState{Entries: []kbregistry.Entry{e}, Remotes: remotes, Registry: "kb-a"}
	}
	type row struct {
		name    string
		in      registryState
		actions []string
		codes   []string
		removed []string
	}
	var rows []row

	// Every lifecycle on every kind of name.
	for _, lifecycle := range []string{"active", "archived", "revoked"} {
		active := lifecycle == "active"
		unmount := "unmount " + lifecycle + " by its registry entry"
		for _, where := range []string{"mounted", "folder", "free"} {
			for _, marked := range []bool{true, false} {
				for _, same := range []bool{true, false} {
					if where == "free" && (!marked || !same) {
						continue
					}
					in := state(entry(lifecycle))
					folder := registryFolder{Origin: planRemote}
					if !same {
						folder.Origin = planOther
					}
					if marked {
						folder.Mark = "kb-a"
					}
					switch where {
					case "mounted":
						in.Mounted = map[string]registryFolder{"kb-p1": folder}
					case "folder":
						in.Folders = map[string]registryFolder{"kb-p1": folder}
					}
					r := row{name: fmt.Sprintf("%s %s marked=%v same=%v", lifecycle, where, marked, same), in: in}
					switch {
					case where == "free" && active:
						r.actions = []string{"mount"}
					case where == "free":
						r.actions = []string{"keep"}
					case active && !same:
						r.codes = []string{"remote_mismatch"}
					case active:
						verb := "keep"
						if where == "folder" {
							verb = "mount"
						}
						if !marked {
							verb = "adopt " + verb
						}
						r.actions = []string{verb}
					case !marked:
						r.codes = []string{"not_registry_kb"}
					case where == "mounted":
						r.actions = []string{unmount}
					default:
						r.actions = []string{"keep"}
					}
					rows = append(rows, r)
				}
			}
		}
	}

	mounted := map[string]registryFolder{"kb-p1": {Origin: planRemote, Mark: "kb-a"}}
	finding := func(code string, severity kbregistry.Severity) kbregistry.Finding {
		return kbregistry.Finding{Code: code, Entry: "kb-p1", Severity: severity}
	}
	for _, lifecycle := range []string{"active", "revoked"} {
		in := state(entry(lifecycle))
		in.Configured, in.Mounted = map[string]bool{"kb-p1": true}, mounted
		rows = append(rows, row{name: "shadowed by kbs[] or an alias, " + lifecycle, in: in, codes: []string{"shadowed_by_config"}})
	}
	invalidShadowed := registryState{
		Findings:   []kbregistry.Finding{finding("remote_not_allowed", kbregistry.SeverityError)},
		Configured: map[string]bool{"kb-p1": true}, Remotes: remotes, Registry: "kb-a",
	}
	own := registryState{
		Findings: []kbregistry.Finding{{Code: "reserved_name", Entry: "kb-a", Severity: kbregistry.SeverityError}},
		Mounted:  map[string]registryFolder{"kb-a": {Origin: planRemote}}, Remotes: remotes, Registry: "kb-a",
	}
	broken := registryState{
		Findings: []kbregistry.Finding{finding("bad_lifecycle", kbregistry.SeverityError)},
		Mounted:  mounted, Remotes: remotes, Registry: "kb-a", Previous: []string{"kb-p1"},
	}
	errored := state(entry("revoked"))
	errored.Findings, errored.Mounted = []kbregistry.Finding{finding("bad_grant", kbregistry.SeverityError)}, mounted
	warned := state(entry("revoked"))
	warned.Findings, warned.Mounted = []kbregistry.Finding{finding("unknown_role", kbregistry.SeverityWarning)}, mounted
	gone := registryState{Mounted: mounted, Remotes: remotes, Registry: "kb-a", Previous: []string{"kb-p1"}}
	outside := entry("active")
	outside.Remote = "https://git.example.com/elsewhere/kb-p1.git"
	outsideFolder := state(outside)
	outsideFolder.Folders = map[string]registryFolder{"kb-p1": {Origin: outside.Remote}}
	otherMark := state(entry("archived"))
	otherMark.Mounted = map[string]registryFolder{"kb-p1": {Origin: planRemote, Mark: "kb-b"}}
	noOrigin := state(entry("active"))
	noOrigin.Folders = map[string]registryFolder{"kb-p1": {Mark: "kb-a"}}
	mountedWins := state(entry("active"))
	mountedWins.Mounted, mountedWins.Folders = mounted, map[string]registryFolder{"kb-p1": {Origin: planOther}}
	two := state(entry("active"))
	two.Entries = append(two.Entries, kbregistry.Entry{Name: "kb-p2", Remote: planOther, Lifecycle: "active"})

	// A case-insensitive filesystem makes the two names one folder.
	variant := func(name string, existing ...string) registryState {
		e := entry("active")
		e.Name = name
		in := state(e)
		in.Existing = existing
		return in
	}
	configuredCase := variant("KB-P1")
	configuredCase.Configured = map[string]bool{"kb-p1": true}
	twins := state(entry("active"))
	twins.Entries = append(twins.Entries, kbregistry.Entry{Name: "KB-P1", Remote: planOther, Lifecycle: "active"})

	rows = append(rows,
		row{name: "kbs[] name in another case", in: configuredCase, codes: []string{"shadowed_by_config"}},
		row{name: "the registry KB's name in another case", in: variant("KB-A"), codes: []string{"shadowed_by_config"}},
		row{name: "a folder's name in another case", in: variant("KB-P1", "kb-p1"), codes: []string{"not_registry_kb"}},
		row{name: "both spellings on disk", in: variant("KB-P1", "kb-p1", "KB-P1"), actions: []string{"mount"}},
		row{name: "two entries, one name but for case", in: twins, actions: []string{"mount"}, codes: []string{"not_registry_kb"}},
		row{name: "shadowed and invalid", in: invalidShadowed, codes: []string{"remote_not_allowed", "shadowed_by_config"}},
		row{name: "the registry KB's own name", in: own, codes: []string{"reserved_name", "shadowed_by_config"}},
		row{name: "invalid entry on a mounted KB", in: broken, codes: []string{"bad_lifecycle"}},
		row{name: "error finding beside an entry", in: errored, codes: []string{"bad_grant"}},
		row{name: "warning finding", in: warned, actions: []string{"unmount revoked by its registry entry"}, codes: []string{"unknown_role"}},
		row{name: "entry went away", in: gone, removed: []string{"kb-p1"}},
		row{name: "remote outside registry.remotes", in: state(outside), codes: []string{"remote_not_allowed"}},
		row{name: "outside remote is not adopted", in: outsideFolder, codes: []string{"remote_not_allowed"}},
		row{name: "another registry's mark", in: otherMark, codes: []string{"not_registry_kb"}},
		row{name: "folder with no origin", in: noOrigin, codes: []string{"remote_mismatch"}},
		row{name: "the mounted KB wins over a folder", in: mountedWins, actions: []string{"keep"}},
		row{name: "in the order of the entries", in: two, actions: []string{"mount", "mount"}},
	)

	if got := planRegistry(variant("KB-P1", "kb-p1")).Findings; len(got) != 1 || got[0].Other != "kb-p1" {
		t.Errorf("the case variant does not name the other spelling: %+v", got)
	}

	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			plan := planRegistry(r.in)
			var actions, codes []string
			for _, a := range plan.Actions {
				s := []string{"keep", "mount", "unmount"}[a.Verb]
				if a.Adopt {
					s = "adopt " + s
				}
				actions = append(actions, strings.TrimSpace(s+" "+a.Reason))
			}
			for _, f := range plan.Findings {
				codes = append(codes, f.Code)
			}
			if !slices.Equal(actions, r.actions) || !slices.Equal(codes, r.codes) || !slices.Equal(plan.Removed, r.removed) {
				t.Errorf("actions %q findings %q removed %q; want %q %q %q", actions, codes, plan.Removed, r.actions, r.codes, r.removed)
			}
			if again := planRegistry(r.in); !reflect.DeepEqual(plan, again) {
				t.Errorf("same input, other plan: %+v then %+v", plan, again)
			}
			for _, a := range plan.Actions {
				name := a.Entry.Name
				folder, isMounted := r.in.Mounted[name]
				if r.in.Configured[name] || (isMounted && folder.Mark != r.in.Registry && !a.Adopt) {
					t.Errorf("an action on a KB the registry does not own: %+v", a)
				}
			}
		})
	}
}

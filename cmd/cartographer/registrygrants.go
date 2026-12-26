package main

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

// The grants of the registry's entries are rules added to roles of auth.roles
// each time the configuration is loaded, so every later reload keeps them.
// Tokens are never touched: one holds a grant only through its roles.

// grantOverlay is shared by the follower, which sets the grants, and by the
// auth load, which applies them.
type grantOverlay struct {
	mu   sync.Mutex
	byKB map[string][]kbregistry.Grant
	// roles are the names in auth.roles as last loaded.
	roles []string
}

func newGrantOverlay(start config.AuthConfig) *grantOverlay {
	return &grantOverlay{roles: roleNames(start)}
}

func roleNames(a config.AuthConfig) []string {
	names := make([]string, len(a.Roles))
	for i, r := range a.Roles {
		names[i] = r.Name
	}
	slices.Sort(names)
	return names
}

// apply returns a with the rules of the grants added to the roles it declares;
// a role it does not declare is never created. It runs after ExpandPluginRoles,
// so a role taken from a plugin has its rules already.
func (o *grantOverlay) apply(a config.AuthConfig) config.AuthConfig {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.roles = roleNames(a)
	a.Roles = slices.Clone(a.Roles)
	// Sorted: the token fingerprints of a reload depend on the order of rules.
	for _, name := range slices.Sorted(maps.Keys(o.byKB)) {
		for _, g := range o.byKB[name] {
			for i := range a.Roles {
				if a.Roles[i].Name == g.Role {
					a.Roles[i].Rules = append(slices.Clip(a.Roles[i].Rules),
						config.RuleSpec{KB: name, Access: g.Access, Secrets: "none"})
				}
			}
		}
	}
	return a
}

// set replaces the grants and reports whether they differ.
func (o *grantOverlay) set(byKB map[string][]kbregistry.Grant) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if maps.EqualFunc(o.byKB, byKB, slices.Equal[[]kbregistry.Grant]) {
		return false
	}
	o.byKB = maps.Clone(byKB)
	return true
}

func (o *grantOverlay) roleSet() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.roles
}

// setGrants keeps, for each entry of plan, what it grants now. An entry with no
// action (invalid or ignored) keeps what it had; a new one has nothing.
func (f *registryFollower) setGrants(plan registryPlan) {
	for _, name := range plan.Removed {
		delete(f.granted, name)
	}
	for _, a := range plan.Actions {
		name := a.Entry.Name
		if a.Entry.Lifecycle != "active" {
			delete(f.granted, name)
			continue
		}
		// Only a mounted KB the registry created or adopted: a failed mount or
		// adoption keeps what there was.
		k, ok := f.lm.kbByName(name)
		if !ok || registryMark(k.Root) != f.cfg.Registry.KB {
			continue
		}
		if len(a.Entry.Grants) == 0 {
			delete(f.granted, name)
		} else {
			f.granted[name] = a.Entry.Grants
		}
	}
}

// applyGrants hands the grants to the auth reload. A reload that did not load
// the configuration afresh is tried again at the next pass.
func (f *registryFollower) applyGrants() {
	if f.overlay == nil || f.reloader == nil {
		if len(f.granted) > 0 && !f.grantsMoot {
			log.Print("registry: grants are not applied: authentication is off")
			f.grantsMoot = true
		}
		return
	}
	changed := f.overlay.set(f.granted)
	if changed {
		f.unapplied = true
	}
	// A retry of the same change is not forced: its refusal is logged once.
	if !f.unapplied || !f.reloader.reload("registry", changed) {
		return
	}
	f.unapplied = false
	var lines []string
	for name, grants := range f.granted {
		for _, g := range grants {
			// %q on both: the names are content of the registry and the config.
			lines = append(lines, fmt.Sprintf("role %q %s on KB %q", g.Role, g.Access, name))
		}
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	for _, l := range f.logged {
		if !slices.Contains(lines, l) {
			log.Printf("registry: withdrew %s", l)
		}
	}
	for _, l := range lines {
		if !slices.Contains(f.logged, l) {
			log.Printf("registry: granted %s", l)
		}
	}
	f.logged = lines
}

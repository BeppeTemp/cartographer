package lint

import (
	"fmt"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// ContainsFindings reports the `contains` items of k that lead back to k:
// kb_contains_cycle. Like RelationFindings it resolves with the admin's eye and
// is not part of Run (it depends on other KBs), and the finding's OtherKBs are
// the KBs on the path, so a caller who does not read all of them is not shown
// it. A contained KB that is not mounted, or has another remote, is no finding:
// a parent may name KBs this server does not mount.
func ContainsFindings(k *kb.KB) ([]Finding, error) {
	cycles, err := kb.ContainsCycles(kb.RelationEnv{Mounts: k.Mounts()}, k)
	if err != nil {
		return nil, err
	}
	current := func(name string) string {
		if m := k.Mounts(); m != nil {
			return m.Canonical(name)
		}
		return name
	}
	self := k.MountName()
	if self == "" {
		self = "this KB"
	}
	var out []Finding
	for _, u := range cycles {
		f := Finding{Path: kb.SettingsFile}
		if u.Reason == kb.RelationSelf {
			f.Message = fmt.Sprintf("contains %q names this KB itself: remove the entry %q from `contains` in the settings.yaml of %s", u.Name, u.Name, self)
		} else {
			f.Message = fmt.Sprintf("contains %q contains back this KB: a containment cycle; remove the entry %q from `contains` in the settings.yaml of %s (or the entry that names %s in a KB on the path)", u.Name, u.Name, self, self)
			f.OtherKBs = viaOr(u, current(u.Name))
		}
		out = append(out, newFinding("kb_contains_cycle", f))
	}
	return out, nil
}

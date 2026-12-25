package lint

import (
	"fmt"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// ContainsFindings reports the `contains` items of k that lead back to k:
// kb_contains_cycle, and the ones that do not resolve (not mounted, another
// remote, no remote; a KB not mounted is no finding: a parent may group KBs
// this server does not mount) or whose walk meets the node cap: kb_contains_unresolved,
// with the texts of depends_on's. Like RelationFindings it resolves with the admin's eye and
// is not part of Run (it depends on other KBs), and the finding's OtherKBs are
// the KBs on the path, so a caller who does not read all of them is not shown
// it.
func ContainsFindings(k *kb.KB, mounts kb.Mounts) ([]Finding, error) {
	cycles, err := kb.ContainsCycles(kb.RelationEnv{Mounts: mounts}, k)
	if err != nil {
		return nil, err
	}
	current := func(name string) string {
		if mounts != nil {
			return mounts.Canonical(name)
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
		switch u.Reason {
		case kb.RelationTooDeep:
			out = append(out, newFinding("kb_contains_unresolved", Finding{Path: kb.SettingsFile,
				Message:  fmt.Sprintf("contains %q leads to a chain of contained KBs too long to follow: shorten the chain or split the tree", u.Name),
				OtherKBs: viaOr(u, current(u.Name))}))
			continue
		case kb.RelationReadFailed:
			out = append(out, newFinding("kb_contains_unresolved", Finding{Path: kb.SettingsFile,
				Message:  fmt.Sprintf("contains %q could not be read (its clone is damaged or unreadable): the rest of `contains` still resolves", u.Name),
				OtherKBs: []string{current(u.Name)}}))
			continue
		case kb.RelationRemoteMismatch, kb.RelationNoRemote:
			// Read the same as depends_on's: a caller learns only that no mounted KB matches.
			out = append(out, newFinding("kb_contains_unresolved", Finding{Path: kb.SettingsFile,
				Message:  fmt.Sprintf("contains %q (remote %s) matches no KB mounted on this server", u.Name, u.Remote),
				OtherKBs: []string{current(u.Name)}}))
			continue
		}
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

package clientconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/repoindex"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// derived_consent.go — the operator's consent for a derived binding (D1019).
//
// A repository a KB declares in its paths.yaml is KB content, written by whoever
// can write the KB, so what it names is only a candidate: its artifacts (and
// those of the KBs that ride on it by lineage) are applied to the clone only
// after the operator accepts that clone for that KB. The consent is client
// state next to the derived state, never in a KB, and it is exact: it names the
// KB, the canonical path and the remote the clone had when it was accepted. A
// change of any of the three makes the binding pending again.

// ConsentFileName is the consent file, in the directory of the derived state.
const ConsentFileName = "workspace-consent.json"

const consentVersion = 1

// DerivedConsent is one accepted (KB, path, remote).
type DerivedConsent struct {
	KB     string `json:"kb"`
	Path   string `json:"path"`
	Remote string `json:"remote"`
	// Lineage is the sorted, comma-joined set of dependency KBs the operator
	// saw (and so accepted) with KB when accepting. Empty in an announced entry.
	Lineage string `json:"lineage,omitempty"`
}

func (c DerivedConsent) lineage() []string {
	if c.Lineage == "" {
		return nil
	}
	return strings.Split(c.Lineage, ",")
}

// same reports whether a and b consent to the same KB, path and remote.
func (a DerivedConsent) same(b DerivedConsent) bool {
	return a.KB == b.KB && a.Path == b.Path && a.Remote == b.Remote
}

type consentFile struct {
	Version   int              `json:"version"`
	ConfigDir string           `json:"config_dir"`
	Accepted  []DerivedConsent `json:"accepted,omitempty"`
}

// ConsentPath is where the consent is stored.
func ConsentPath() (string, error) {
	cache, err := repoindex.CachePath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cache), ConsentFileName), nil
}

// LoadConsent reads the consent recorded for the config directory dir. A
// missing, unreadable, foreign or malformed file accepts nothing: it fails
// closed.
func LoadConsent(dir string) []DerivedConsent {
	path, err := ConsentPath()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var f consentFile
	if json.Unmarshal(data, &f) != nil || f.Version != consentVersion || f.ConfigDir != dir {
		return nil
	}
	var out []DerivedConsent
	for _, c := range f.Accepted {
		if validKBName(c.KB) && filepath.IsAbs(c.Path) && c.Remote != "" && !slices.ContainsFunc(out, c.same) {
			out = append(out, c)
		}
	}
	return out
}

// SaveConsent records list as the consent of the config directory dir.
func SaveConsent(dir string, list []DerivedConsent) error {
	path, err := ConsentPath()
	if err != nil {
		return err
	}
	list = slices.Clone(list)
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.KB != b.KB {
			return a.KB < b.KB
		}
		return a.Remote < b.Remote
	})
	data, err := json.MarshalIndent(consentFile{Version: consentVersion, ConfigDir: dir, Accepted: list}, "", "  ")
	if err != nil {
		return fmt.Errorf("clientconfig: marshal workspace consent: %w", err)
	}
	cartDir := filepath.Dir(path)
	root := filepath.Dir(cartDir)
	if err := safewrite.MkdirAllNoFollow(root, cartDir, 0o755); err != nil {
		return fmt.Errorf("clientconfig: mkdir %s: %w", cartDir, err)
	}
	if err := safewrite.WriteFileAtomicNoFollow(root, path, data, 0o600); err != nil {
		return fmt.Errorf("clientconfig: write %s: %w", path, err)
	}
	return nil
}

// Consent returns the accepted derived bindings this configuration reads.
func (c *Config) Consent() []DerivedConsent { return slices.Clone(c.consent) }

// SetConsent installs list in memory; SaveConsent persists.
func (c *Config) SetConsent(list []DerivedConsent) { c.consent = slices.Clone(list) }

func (c *Config) consentFor(kb, path, remote string) DerivedConsent {
	want := DerivedConsent{KB: kb, Path: path, Remote: remote}
	for _, e := range c.consent {
		if c.sameConsent(e, want) {
			return e
		}
	}
	return DerivedConsent{}
}

func (c *Config) consented(kb, path, remote string) bool {
	return c.consentFor(kb, path, remote).KB != ""
}

// sameConsent is same with both KBs spelled as in this run: an ancestor another
// server hands down qualifies the declaring KB itself, too (RunName).
func (c *Config) sameConsent(a, b DerivedConsent) bool {
	a.KB, b.KB = c.RunName(a.KB), c.RunName(b.KB)
	return a.same(b)
}

// consentLineage is the dependency KBs recorded with the consent of kb, spelled
// as the stored closures are in this run (renameSeedsToRun).
func (c *Config) consentLineage(kb, path, remote string) []string {
	return c.RunNames(c.consentFor(kb, path, remote).lineage())
}

// closureOf is the dependency closure stored for kb.
func (c *Config) closureOf(kb string) []string {
	var out []string
	kb = c.RunName(kb)
	for _, k := range c.derived.Lineage[kb].Closure {
		if k != kb && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// PendingDerived is a derived repository, across providers, with KBs the
// operator has not accepted for it.
type PendingDerived struct {
	Path   string
	Remote string
	// KBs are the declaring KBs awaiting consent; Accepted the ones already
	// applied there; Lineage the KBs that would come along with KBs.
	KBs      []string
	Accepted []string
	Lineage  []string
	// Entries is what a sync announces for the path: each KB awaiting consent,
	// and each accepted KB that gained dependencies, with the dependency KBs it
	// has now (DerivedConsent.Lineage). Accept records no more than was announced.
	Entries []DerivedConsent
}

// Held reports whether nothing is applied to the path: no KB is accepted.
func (p PendingDerived) Held() bool { return len(p.Accepted) == 0 }

// PendingDerived lists the derived bindings that wait for consent, sorted by
// path. A path an explicit binding of every provider that derives it covers is
// not pending: the explicit binding wins there (effectiveWorkspaces).
func (c *Config) PendingDerived() []PendingDerived {
	byKey := map[string]*PendingDerived{}
	var order []string
	providers := make([]string, 0, len(c.derived.Bindings))
	for p := range c.derived.Bindings {
		providers = append(providers, p)
	}
	sort.Strings(providers)
	for _, p := range providers {
		if !c.DerivesBindings(p) {
			continue
		}
		explicit := map[string]bool{}
		for _, w := range c.Workspaces[p] {
			path := w.Path
			if len(c.Servers) > 1 { // as effectiveWorkspaces matches it
				path = filepath.Clean(path)
			}
			explicit[path] = true
		}
		for _, d := range c.derived.Bindings[p] {
			if explicit[d.Path] {
				continue
			}
			key := d.Path + "\x00" + d.Remote
			e := byKey[key]
			if e == nil {
				e = &PendingDerived{Path: d.Path, Remote: d.Remote}
				byKey[key] = e
				order = append(order, key)
			}
			for _, kb := range d.KBs {
				if c.consented(kb, d.Path, d.Remote) {
					if !slices.Contains(e.Accepted, kb) {
						e.Accepted = append(e.Accepted, kb)
					}
				} else if !slices.Contains(e.KBs, kb) {
					e.KBs = append(e.KBs, kb)
				}
			}
		}
	}
	var out []PendingDerived
	for _, key := range order {
		e := byKey[key]
		// A KB accepted through one provider is accepted for the path.
		e.KBs = slices.DeleteFunc(e.KBs, func(kb string) bool { return slices.Contains(e.Accepted, kb) })
		// The dependency KBs that would come along: all of a pending KB's, and
		// of an accepted KB the ones it did not have when it was accepted.
		for _, kb := range e.KBs {
			for _, k := range c.closureOf(kb) {
				if !slices.Contains(e.KBs, k) && !slices.Contains(e.Accepted, k) && !slices.Contains(e.Lineage, k) {
					e.Lineage = append(e.Lineage, k)
				}
			}
		}
		for _, kb := range e.Accepted {
			have := c.consentLineage(kb, e.Path, e.Remote)
			for _, k := range c.closureOf(kb) {
				if !slices.Contains(have, k) && !slices.Contains(e.KBs, k) && !slices.Contains(e.Accepted, k) && !slices.Contains(e.Lineage, k) {
					e.Lineage = append(e.Lineage, k)
				}
			}
		}
		sort.Strings(e.Lineage)
		if len(e.KBs) == 0 && len(e.Lineage) == 0 {
			continue
		}
		sort.Strings(e.KBs)
		sort.Strings(e.Accepted)
		for _, kb := range e.KBs {
			e.Entries = append(e.Entries, DerivedConsent{KB: kb, Path: e.Path, Remote: e.Remote, Lineage: strings.Join(c.closureOf(kb), ",")})
		}
		for _, kb := range e.Accepted {
			have := c.consentLineage(kb, e.Path, e.Remote)
			if slices.ContainsFunc(c.closureOf(kb), func(k string) bool { return !slices.Contains(have, k) }) {
				e.Entries = append(e.Entries, DerivedConsent{KB: kb, Path: e.Path, Remote: e.Remote, Lineage: strings.Join(c.closureOf(kb), ",")})
			}
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// HeldDerivedPaths is the set of derived paths with no accepted KB: sync leaves
// whatever it projected there earlier in place and writes nothing new.
func (c *Config) HeldDerivedPaths() map[string]bool {
	out := map[string]bool{}
	for _, p := range c.PendingDerived() {
		if p.Held() {
			out[p.Path] = true
		}
	}
	return out
}

// AnnouncedSet is what a sync that lists the pending bindings records as
// shown to the operator, with the dependency KBs of each entry.
func (c *Config) AnnouncedSet() []DerivedConsent {
	var out []DerivedConsent
	for _, p := range c.PendingDerived() {
		out = append(out, p.Entries...)
	}
	return out
}

// ConsentedLineage is the dependency KBs recorded with the consent of kb.
func (c *Config) ConsentedLineage(kb, path, remote string) []string {
	return c.consentFor(kb, path, remote).lineage()
}

// record stores the consent of kb at p with the dependency KBs of its closure
// that are in allowed, replacing an earlier entry of the same KB, path, remote.
func (c *Config) record(p PendingDerived, kb string, allowed []string) {
	var keep []string
	allowed = c.RunNames(allowed)
	for _, k := range c.closureOf(kb) {
		if slices.Contains(allowed, k) {
			keep = append(keep, k)
		}
	}
	e := DerivedConsent{KB: kb, Path: p.Path, Remote: p.Remote, Lineage: strings.Join(keep, ",")}
	c.consent = slices.DeleteFunc(c.consent, func(old DerivedConsent) bool { return c.sameConsent(old, e) })
	c.consent = append(c.consent, e)
}

// AcceptResult is what Accept did at one path.
type AcceptResult struct {
	Accepted []string // KBs newly accepted
	DepsOnly []string // accepted KBs whose announced new dependencies were accepted
	NotShown []string // KBs left pending: no sync listed them
	HeldDeps []string // dependency KBs left pending: not in what a sync listed
}

// Accept records the consent for what p lists, limited to the KBs named in only
// when it is not empty. It records exactly what a sync announced to the
// operator (DerivedState.Announced): a KB no sync listed stays pending, and of
// a listed KB only the dependency KBs listed with it are accepted; the ones it
// gained since stay pending and are returned in HeldDeps. In memory:
// SaveConsent persists.
func (c *Config) Accept(p PendingDerived, only []string) (r AcceptResult) {
	shownFor := func(kb string) (DerivedConsent, bool) {
		for _, e := range c.derived.Announced {
			if e.same(DerivedConsent{KB: kb, Path: p.Path, Remote: p.Remote}) {
				return e, true
			}
		}
		return DerivedConsent{}, false
	}
	var handled []string
	for _, kb := range p.KBs {
		if len(only) > 0 && !containsString(only, kb) {
			continue
		}
		e, ok := shownFor(kb)
		if !ok {
			r.NotShown = append(r.NotShown, kb)
			continue
		}
		c.record(p, kb, e.lineage())
		r.Accepted = append(r.Accepted, kb)
		handled = append(handled, kb)
	}
	for _, kb := range p.Accepted {
		if len(only) > 0 && !containsString(only, kb) {
			continue
		}
		have := c.consentLineage(kb, p.Path, p.Remote)
		if !slices.ContainsFunc(p.Entries, DerivedConsent{KB: kb, Path: p.Path, Remote: p.Remote}.same) {
			continue
		}
		e, ok := shownFor(kb)
		if !ok {
			continue
		}
		c.record(p, kb, append(slices.Clone(have), e.lineage()...))
		r.DepsOnly = append(r.DepsOnly, kb)
		handled = append(handled, kb)
	}
	for _, kb := range handled {
		got := c.consentLineage(kb, p.Path, p.Remote)
		for _, k := range c.closureOf(kb) {
			if !slices.Contains(got, k) && !slices.Contains(handled, k) && !slices.Contains(r.HeldDeps, k) {
				r.HeldDeps = append(r.HeldDeps, k)
			}
		}
	}
	return r
}

// AcceptAllPending accepts everything PendingDerived lists, shown or not.
func (c *Config) AcceptAllPending() {
	for _, p := range c.PendingDerived() {
		for _, kb := range append(slices.Clone(p.KBs), p.Accepted...) {
			c.record(p, kb, c.closureOf(kb))
		}
	}
}

// RenameConsentKB moves the consent of KB old to newName, only for an entry
// whose path and remote the derived binding of old still has (the consent is
// to that clone, not to a name); an entry that no longer matches goes. With
// newName empty (an unmounted KB) every entry of old goes. The renamed KB also
// leaves the recorded dependency sets. Call it before RenameDerivedKB. It
// reports whether anything changed; SaveConsent persists.
func (c *Config) RenameConsentKB(old, newName string) bool {
	matches := func(e DerivedConsent) bool {
		for _, list := range c.derived.Bindings {
			for _, b := range list {
				if b.Path == e.Path && b.Remote == e.Remote && containsString(b.KBs, old) {
					return true
				}
			}
		}
		return false
	}
	changed := false
	var out []DerivedConsent
	for _, e := range c.consent {
		if e.KB == old {
			changed = true
			if newName == "" || !matches(e) {
				continue
			}
			e.KB = newName
		}
		if l := e.lineage(); slices.Contains(l, old) {
			changed = true
			var nl []string
			for _, k := range l {
				switch {
				case k != old:
					nl = append(nl, k)
				case newName != "" && !slices.Contains(l, newName):
					nl = append(nl, newName)
				}
			}
			sort.Strings(nl)
			e.Lineage = strings.Join(nl, ",")
		}
		if !slices.ContainsFunc(out, e.same) {
			out = append(out, e)
		}
	}
	c.consent = out
	return changed
}

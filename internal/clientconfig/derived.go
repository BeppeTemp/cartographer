package clientconfig

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// derived.go (D1019) — the workspace bindings a KB implies.
//
// A repository a KB declares in its paths.yaml `repos:` is bound to that KB for
// every provider in workspace scope. That binding is *derived state*, not a
// preference: it is recomputed by every `sync` from what the KBs declare and
// from where the clones are on this machine, so it lives apart from
// `.cartographer.yaml` (which is the user's file, D169), next to the repo index
// cache it depends on. The explicit `workspaces:` table stays the only thing
// the user writes.

// DerivedFileName is the derived bindings' file, in the directory of the repo
// index cache.
const DerivedFileName = "workspace-derived.json"

const derivedVersion = 1

// DerivedSource says why a derived binding exists: the KB that declares the
// repository and the key it declares it under.
type DerivedSource struct {
	KB  string `json:"kb"`
	Key string `json:"key"`
}

// DerivedBinding is one repository bound to the KBs that declare it.
type DerivedBinding struct {
	// Path is canonical (CanonicalWorkspacePath); Remote is the guard, as for
	// an explicit binding.
	Path    string          `json:"path"`
	Remote  string          `json:"remote,omitempty"`
	KBs     []string        `json:"kbs"`
	Sources []DerivedSource `json:"sources,omitempty"`
}

// DerivedUnresolved is a declared repository that resolved to no usable local
// clone, kept so `status` can say so.
type DerivedUnresolved struct {
	KB     string `json:"kb"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// MaxLineageClosure caps the closure stored per seed KB, and MaxLastChangeItems
// the items of the last change: the server's data is untrusted.
const (
	MaxLineageClosure    = 64
	MaxLastChangeItems   = 100
	LastChangeViaPaths   = "paths.yaml"
	LastChangeViaLineage = "lineage"
	LastChangeViaSubtree = "subtree"
)

// lineageReasons is the closed set of reasons the server gives for a relation
// it could not resolve (kb-relations); anything else is not kept.
var lineageReasons = []string{"not_mounted", "remote_mismatch", "no_remote", "self", "cycle", "too_deep"}

// LineageReasonPartial is the client's own reason for a closure member the token
// reads only in part (`relations.partial`): left out of the binding, not failed.
const LineageReasonPartial = "partial_grant"

// ValidLineageReason reports whether reason is one the server may give. The
// client-owned LineageReasonPartial is not: a server that sends it in
// `unresolved` is treated like any unknown reason.
func ValidLineageReason(reason string) bool { return containsString(lineageReasons, reason) }

// validStoredLineageReason is ValidLineageReason plus the client-owned reason, for
// stored data (what this client wrote itself).
func validStoredLineageReason(reason string) bool {
	return reason == LineageReasonPartial || ValidLineageReason(reason)
}

// LineageUnresolved is a relation of a seed KB the server could not resolve.
// Reason is the server's closed set (not_mounted, remote_mismatch, no_remote,
// self, cycle, too_deep), kept verbatim.
type LineageUnresolved struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// DerivedLineage is what the server last reported for one seed KB: the
// transitive closure of the KBs it depends on, in the server's order, and the
// relations it could not resolve. It is stored per seed KB, not per binding:
// the overlay (own set, no_lineage, exclude) is applied at read time, so an
// edited exclude takes effect with no sync.
type DerivedLineage struct {
	Closure    []string            `json:"closure,omitempty"`
	Unresolved []LineageUnresolved `json:"unresolved,omitempty"`
}

// DerivedChangeItem is one KB added to or removed from a path (Via
// "paths.yaml" or "lineage") or, with Provider set, from a provider's own set
// (Via "lineage"); From is the seed KB of a lineage change.
type DerivedChangeItem struct {
	KB       string `json:"kb"`
	Path     string `json:"path,omitempty"`
	Via      string `json:"via"`
	From     string `json:"from,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// DerivedChange is what the last sync that changed derived state added and
// removed, kept so `status` can show it after an unattended sync.
type DerivedChange struct {
	At      string              `json:"at"`
	Added   []DerivedChangeItem `json:"added,omitempty"`
	Removed []DerivedChangeItem `json:"removed,omitempty"`
}

// DerivedState is the content of the derived bindings file. ConfigDir names the
// client config directory it was derived for: a file written for another
// directory (another profile, a test) is not this configuration's.
type DerivedState struct {
	Version    int                            `json:"version"`
	ConfigDir  string                         `json:"config_dir"`
	Bindings   map[string][]DerivedBinding    `json:"bindings,omitempty"`
	Unresolved map[string][]DerivedUnresolved `json:"unresolved,omitempty"`

	// Announced is the pending bindings a sync already told the operator about,
	// so an unchanged one is not repeated (derived_consent.go).
	Announced []DerivedConsent `json:"announced,omitempty"`

	// Lineage is keyed by seed KB; LastChange is the most recent change of
	// bindings and lineage. An older client ignores both keys.
	Lineage    map[string]DerivedLineage `json:"lineage,omitempty"`
	LastChange *DerivedChange            `json:"last_change,omitempty"`

	// Subtree is keyed by seed KB: the names of the KBs it contains, as the
	// server last reported them to sync. Names only; applied at read time.
	Subtree map[string][]string `json:"subtree,omitempty"`

	// SubtreePredatesNoted is set once sync has said the server predates
	// --subtree, so the note is not repeated on every sync; cleared when the
	// server answers the argument again.
	SubtreePredatesNoted bool `json:"subtree_predates_noted,omitempty"`
}

// DerivedPath is where the derived bindings are stored.
func DerivedPath() (string, error) {
	cache, err := repoindex.CachePath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cache), DerivedFileName), nil
}

// LoadDerived reads the derived bindings recorded for the config directory dir.
// A missing, unreadable, foreign or newer-format file is an empty state, never
// an error: derived state is rebuilt by the next sync, and a reader must not
// fail because of it.
func LoadDerived(dir string) DerivedState {
	path, err := DerivedPath()
	if err != nil {
		return DerivedState{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return DerivedState{}
	}
	var s DerivedState
	if json.Unmarshal(data, &s) != nil || s.Version != derivedVersion || s.ConfigDir != dir {
		return DerivedState{}
	}
	s.Lineage = cleanLineage(s.Lineage)
	s.Subtree = cleanSubtree(s.Subtree)
	s.LastChange = cleanLastChange(s.LastChange)
	return s
}

// cleanLineage applies to stored data the name rules and the cap that applied
// when it was written (never the mounted test, which is for what the server
// newly sends): a name that is invalid, the seed itself or a repeat is dropped,
// the closure and the unresolved list are cut at MaxLineageClosure, and an
// entry whose seed name is invalid goes whole. The file is rebuilt by the next
// sync, so a hostile edit costs nothing but its own entry.
func cleanLineage(in map[string]DerivedLineage) map[string]DerivedLineage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]DerivedLineage, len(in))
	for seed, l := range in {
		if !validKBName(seed) {
			continue
		}
		var c DerivedLineage
		for _, n := range l.Closure {
			if len(c.Closure) == MaxLineageClosure {
				break
			}
			if validKBName(n) && n != seed && !containsString(c.Closure, n) {
				c.Closure = append(c.Closure, n)
			}
		}
		for _, u := range l.Unresolved {
			if len(c.Unresolved) == MaxLineageClosure {
				break
			}
			if validKBName(u.Name) && validStoredLineageReason(u.Reason) && !hasUnresolved(c.Unresolved, u.Name) {
				c.Unresolved = append(c.Unresolved, u)
			}
		}
		out[seed] = c
	}
	return out
}

// cleanSubtree applies to the stored descendants the rules of cleanLineage: an
// invalid seed goes whole, an invalid name, the seed itself or a repeat is
// dropped, and the list is cut at MaxLineageClosure.
func cleanSubtree(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for seed, names := range in {
		if !validKBName(seed) {
			continue
		}
		var kept []string
		for _, n := range names {
			if len(kept) == MaxLineageClosure {
				break
			}
			if validKBName(n) && n != seed && !containsString(kept, n) {
				kept = append(kept, n)
			}
		}
		if len(kept) > 0 {
			out[seed] = kept
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// hasUnresolved reports whether list already names name.
func hasUnresolved(list []LineageUnresolved, name string) bool {
	for _, u := range list {
		if u.Name == name {
			return true
		}
	}
	return false
}

// HasUnresolved is hasUnresolved for the sync that stores the server's list.
func HasUnresolved(list []LineageUnresolved, name string) bool { return hasUnresolved(list, name) }

// cleanLastChange drops a last change that is not well formed: a time that is
// not RFC 3339, an item with an invalid KB name or an unknown Via, or more
// than MaxLastChangeItems items.
func cleanLastChange(c *DerivedChange) *DerivedChange {
	if c == nil {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, c.At); err != nil || len(c.Added)+len(c.Removed) > MaxLastChangeItems {
		return nil
	}
	for _, it := range append(append([]DerivedChangeItem(nil), c.Added...), c.Removed...) {
		if !validKBName(it.KB) || (it.Via != LastChangeViaPaths && it.Via != LastChangeViaLineage && it.Via != LastChangeViaSubtree) {
			return nil
		}
	}
	return c
}

// derivedBytes is the file SaveDerived writes for s.
func derivedBytes(dir string, s DerivedState) (string, []byte, error) {
	path, err := DerivedPath()
	if err != nil {
		return "", nil, err
	}
	s.Version, s.ConfigDir = derivedVersion, dir
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return "", nil, fmt.Errorf("clientconfig: marshal derived bindings: %w", err)
	}
	return path, data, nil
}

// DerivedWouldChange reports whether SaveDerived would create or change the
// file, and its path, without writing anything (#1268).
func DerivedWouldChange(dir string, s DerivedState) (path string, changed bool, err error) {
	path, data, err := derivedBytes(dir, s)
	if err != nil {
		return "", false, err
	}
	old, rerr := os.ReadFile(path)
	return path, rerr != nil || string(old) != string(data), nil
}

// SaveDerived records s as the derived bindings of the config directory dir.
func SaveDerived(dir string, s DerivedState) error {
	path, data, err := derivedBytes(dir, s)
	if err != nil {
		return err
	}
	// The root is the user config directory (the parent of the cartographer
	// directory): a symlinked ~/.config keeps working, nothing below it is
	// followed (#2365).
	cartDir := filepath.Dir(path)
	root := filepath.Dir(cartDir)
	if err := safewrite.MkdirAllNoFollow(root, cartDir, 0o755); err != nil {
		return fmt.Errorf("clientconfig: mkdir %s: %w", cartDir, err)
	}
	if err := safewrite.WriteFileAtomicNoFollow(root, path, data, 0o644); err != nil {
		return fmt.Errorf("clientconfig: write %s: %w", path, err)
	}
	return nil
}

// SetDerived installs s as the derived bindings this configuration reads. It is
// in memory only: SaveDerived persists.
func (c *Config) SetDerived(s DerivedState) { c.derived = s }

// Derived returns the derived bindings this configuration reads.
func (c *Config) Derived() DerivedState { return c.derived }

// RenameDerivedKB renames a KB in the derived bindings. With newName empty the
// KB is removed instead: it leaves every binding's KBs and sources, a binding
// left with no KB is dropped (an empty derived binding would read as an opt-out),
// and its unresolved entries go. It reports whether anything changed; the caller
// persists with SaveDerived.
func (c *Config) RenameDerivedKB(old, newName string) bool {
	changed := false
	rename := func(kbs []string) []string {
		out := make([]string, 0, len(kbs))
		for _, k := range kbs {
			if k == old {
				changed = true
				if newName == "" || containsString(kbs, newName) || containsString(out, newName) {
					continue
				}
				k = newName
			}
			out = append(out, k)
		}
		return out
	}
	for p, list := range c.derived.Bindings {
		kept := list[:0:0]
		for _, b := range list {
			b.KBs = rename(b.KBs)
			var src []DerivedSource
			for _, s := range b.Sources {
				if s.KB == old {
					changed = true
					if newName == "" {
						continue
					}
					s.KB = newName
				}
				src = append(src, s)
			}
			b.Sources = src
			if len(b.KBs) > 0 {
				kept = append(kept, b)
			}
		}
		if len(kept) == 0 {
			delete(c.derived.Bindings, p)
		} else {
			c.derived.Bindings[p] = kept
		}
	}
	for p, list := range c.derived.Unresolved {
		var kept []DerivedUnresolved
		for _, u := range list {
			if u.KB == old {
				changed = true
				if newName == "" {
					continue
				}
				u.KB = newName
			}
			kept = append(kept, u)
		}
		if len(kept) == 0 {
			delete(c.derived.Unresolved, p)
		} else {
			c.derived.Unresolved[p] = kept
		}
	}
	var announced []DerivedConsent
	for _, e := range c.derived.Announced {
		if e.KB == old {
			changed = true
			if newName == "" {
				continue
			}
			e.KB = newName
		}
		announced = append(announced, e)
	}
	c.derived.Announced = announced
	renameList := func(list []string) []string {
		var kept []string
		for _, n := range list {
			if n == old {
				changed = true
				if newName == "" || containsString(list, newName) || containsString(kept, newName) {
					continue
				}
				n = newName
			}
			kept = append(kept, n)
		}
		return kept
	}
	for seed, names := range c.derived.Subtree {
		if seed == old {
			changed = true
			delete(c.derived.Subtree, seed)
			if _, taken := c.derived.Subtree[newName]; newName == "" || taken {
				continue
			}
			seed = newName
		}
		c.derived.Subtree[seed] = renameList(names)
	}
	for seed, l := range c.derived.Lineage {
		if seed == old {
			changed = true
			delete(c.derived.Lineage, seed)
			if _, taken := c.derived.Lineage[newName]; newName == "" || taken {
				continue
			}
			seed = newName
		}
		l.Closure = renameList(l.Closure)
		var un []LineageUnresolved
		for _, u := range l.Unresolved {
			if u.Name == old {
				changed = true
				if newName == "" {
					continue
				}
				u.Name = newName
			}
			un = append(un, u)
		}
		l.Unresolved = un
		c.derived.Lineage[seed] = l
	}
	return changed
}

// renameSeedsToRun spells the stored lineage and subtrees with the names of
// this run (RunName): an ancestor another server hands down can qualify a KB,
// and what was stored under its old name has to be found while it is down.
// The maps are replaced, never written: a withMergedKnown copy shares them.
// An entry already under the run's name wins over another spelling of it.
func (c *Config) renameSeedsToRun() {
	c.derived.Lineage = rekeySeeds(c, c.derived.Lineage, func(l DerivedLineage) DerivedLineage {
		l.Closure = c.RunNames(l.Closure)
		return l
	})
	c.derived.Subtree = rekeySeeds(c, c.derived.Subtree, c.RunNames)
}

func rekeySeeds[V any](c *Config, in map[string]V, rename func(V) V) map[string]V {
	if len(in) == 0 {
		return in
	}
	out := make(map[string]V, len(in))
	for _, seed := range slices.Sorted(maps.Keys(in)) {
		name := c.RunName(seed)
		if _, taken := out[name]; !taken || name == seed {
			out[name] = rename(in[seed])
		}
	}
	return out
}

// Lineage returns what the server last reported for the seed KB kb (the zero
// value when nothing is stored). It reads stored state and never pulls: the
// bridge and approve read it too, and a relation change reaches them with the
// next sync.
func (c *Config) Lineage(kb string) DerivedLineage { return c.derived.Lineage[kb] }

// DerivesBindings reports whether provider has derived workspace bindings: it
// is in workspace scope, or its MCP mode is cli. A cli provider reaches the KBs
// only through `cartographer call`, which always runs the bridge, so the folder's
// bindings narrow it whatever its projection scope; that scope still decides what
// sync writes (#1804).
func (c *Config) DerivesBindings(provider string) bool {
	return c.WorkspaceScope(provider) == ScopeWorkspace || configurator.UsesCLI(configurator.Provider(provider))
}

// DerivedUnresolved returns, for provider, the declared repositories that
// resolved to no usable clone. Empty unless provider DerivesBindings.
func (c *Config) DerivedUnresolved(provider string) []DerivedUnresolved {
	if !c.DerivesBindings(provider) {
		return nil
	}
	return append([]DerivedUnresolved(nil), c.derived.Unresolved[provider]...)
}

// effectiveWorkspaces is provider's explicit bindings plus the derived ones.
// An explicit binding replaces the derived one on the same canonical path
// entirely, `kbs: []` included: that is the local opt-out. Derived bindings
// exist only for a provider that DerivesBindings, so an MCP provider in provider
// scope reads exactly what it always read.
//
// Lineage is applied last, to the binding that won each path: its KBs become
// own KBs ∪ the stored closure of each − Exclude (see applyLineage). It is read
// from stored state and never pulled here: the bridge and approve call this and
// never pull, so a relation change reaches them with the next sync.
func (c *Config) effectiveWorkspaces(provider string) []WorkspaceBinding {
	out := append([]WorkspaceBinding(nil), c.Workspaces[provider]...)
	// With several servers the folder's lock is keyed by the clean path: an
	// unclean key is dropped on read, and pending would wait again. Cleaned
	// before withDerived, which matches an explicit binding by path.
	if len(c.Servers) > 1 {
		for i := range out {
			out[i].Path = filepath.Clean(out[i].Path)
		}
		// Two explicit bindings can clean to one path (/x/ typed by hand, then
		// `workspace bind` on /x): one binding with the KBs of both. With
		// different options neither set may win: it is a Conflict, refused by
		// whoever would act on it. The file keeps what was typed.
		for i := len(out) - 2; i >= 0; i-- {
			j := slices.IndexFunc(out[i+1:], func(w WorkspaceBinding) bool { return w.Path == out[i].Path })
			if j < 0 {
				continue
			}
			kbs := slices.Clone(out[i].KBs)
			for _, kb := range out[i+1+j].KBs {
				if !containsString(kbs, kb) {
					kbs = append(kbs, kb)
				}
			}
			out[i+1+j].Conflict = out[i+1+j].Conflict || out[i].Conflict || !c.sameOptions(out[i], out[i+1+j])
			out[i+1+j].KBs, out[i+1+j].Exclude = kbs, c.identities(out[i+1+j].Exclude)
			out = slices.Delete(out, i, i+1)
		}
	}
	if c.DerivesBindings(provider) {
		out = c.withDerived(provider, out)
	}
	for i := range out {
		out[i].KBs, out[i].Exclude = c.RunNames(out[i].KBs), c.RunNames(out[i].Exclude)
		out[i] = c.applyLineage(out[i])
		out[i] = c.applySubtree(out[i])
	}
	return out
}

// identities is the KBIdentity of each name, sorted and without repeats, so
// that two spellings compare equal whether or not the servers are merged.
func (c *Config) identities(names []string) []string {
	var out []string
	for _, n := range names {
		out = append(out, c.KBIdentity(n))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sameOptions says whether two bindings differ in their KB lists alone.
func (c *Config) sameOptions(a, b WorkspaceBinding) bool {
	return a.Remote == b.Remote && a.Worktrees == b.Worktrees && a.NoLineage == b.NoLineage &&
		a.Subtree == b.Subtree && a.Isolated == b.Isolated && a.InstructionsMode() == b.InstructionsMode() &&
		slices.Equal(c.identities(a.Exclude), c.identities(b.Exclude))
}

// applySubtree sets w.SubtreeKBs for an explicit binding that opted in: the
// stored descendants of each own KB, minus a name the binding already carries
// (hand-bound or by lineage keeps the stronger status) and minus Exclude. It
// never touches KBs. A derived binding has no Subtree.
func (c *Config) applySubtree(w WorkspaceBinding) WorkspaceBinding {
	if !w.Subtree || w.Isolated || w.Derived || len(c.derived.Subtree) == 0 {
		return w
	}
	for _, seed := range w.OwnKBs() {
		for _, k := range c.derived.Subtree[seed] {
			if containsString(w.KBs, k) || containsString(w.Exclude, k) || containsString(w.SubtreeKBs, k) {
				continue
			}
			w.SubtreeKBs = append(w.SubtreeKBs, k)
		}
	}
	return w
}

// SubtreeSeeds is, for each name of w.SubtreeKBs, the own KBs of w it was
// stored under (for display).
func (c *Config) SubtreeSeeds(w WorkspaceBinding, kb string) []string {
	var out []string
	for _, seed := range w.OwnKBs() {
		if containsString(c.derived.Subtree[seed], kb) {
			out = append(out, seed)
		}
	}
	return out
}

// applyLineage widens w by the lineage of its own KBs. The closures of the
// winning binding's own KBs only are used: ancestor bindings are never merged
// in, and a lineage KB is not a seed of anything else. An empty own set has no
// seed.
func (c *Config) applyLineage(w WorkspaceBinding) WorkspaceBinding {
	if !w.FollowsLineage() || len(w.KBs) == 0 || len(c.derived.Lineage) == 0 {
		return w
	}
	kbs := append([]string(nil), w.KBs...)
	for _, seed := range w.KBs {
		for _, k := range c.derived.Lineage[seed].Closure {
			if containsString(kbs, k) || containsString(w.Exclude, k) || (w.Derived && !containsString(w.LineageAllow, k)) {
				continue
			}
			kbs = append(kbs, k)
			if w.Lineage == nil {
				w.Lineage = map[string][]string{}
			}
			w.Lineage[k] = append(w.Lineage[k], seed)
		}
	}
	w.KBs = kbs
	return w
}

// withDerived adds the derived bindings to out, an explicit binding replacing
// the derived one on the same path.
func (c *Config) withDerived(provider string, out []WorkspaceBinding) []WorkspaceBinding {
	explicit := make(map[string]bool, len(out))
	for _, w := range out {
		explicit[w.Path] = true
	}
	for _, d := range c.derived.Bindings[provider] {
		if explicit[d.Path] {
			continue
		}
		// Only what the operator accepted for this path and remote applies
		// (derived_consent.go); a binding with none is pending and absent.
		var kbs []string
		for _, kb := range d.KBs {
			if c.consented(kb, d.Path, d.Remote) {
				kbs = append(kbs, kb)
			}
		}
		if len(kbs) == 0 {
			continue
		}
		w := WorkspaceBinding{Path: d.Path, Remote: d.Remote, KBs: kbs, Derived: true}
		for _, kb := range kbs {
			w.LineageAllow = append(w.LineageAllow, c.consentLineage(kb, d.Path, d.Remote)...)
		}
		for _, s := range d.Sources {
			if containsString(kbs, s.KB) {
				w.Sources = append(w.Sources, s.KB)
			}
		}
		out = append(out, w)
	}
	return out
}

// DeclaredRepo is one `repos:` entry of a KB that binds (bind is not false).
type DeclaredRepo struct {
	KB, Key, Remote string
}

// DeriveBindings turns the declared repositories into bindings. resolve maps a
// declaration to the local clone the placeholders resolve to; an error leaves
// it unbound and listed. Declarations that resolve to the same canonical path
// merge into one binding with the union of their KBs, in decls order.
//
// The binding is by path and the remote is the guard (D193): an entry without
// a remote, and a clone whose origin is empty or not the declared remote, are
// not bound. The recorded Remote is the
// one found at the path, in the form ResolveWorkspace compares.
func DeriveBindings(decls []DeclaredRepo, resolve func(DeclaredRepo) (string, error)) ([]DerivedBinding, []DerivedUnresolved) {
	var out []DerivedBinding
	var bad []DerivedUnresolved
	byPath := map[string]int{}
	for _, d := range decls {
		unresolved := func(reason string) {
			bad = append(bad, DerivedUnresolved{KB: d.KB, Key: d.Key, Reason: reason})
		}
		// paths.yaml is unsigned KB content: the remote is the only thing that
		// makes binding a clone safe, so an entry without one binds nothing.
		if d.Remote == "" {
			unresolved("declared without a remote: not bound (the remote is the guard)")
			continue
		}
		raw, err := resolve(d)
		if err != nil {
			unresolved("declared, no local clone")
			continue
		}
		path, err := CanonicalWorkspacePath(raw)
		if err != nil {
			unresolved("declared, no local clone")
			continue
		}
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			unresolved("declared, no local clone")
			continue
		}
		if err := dirReadErrFn(path); err != nil {
			unresolved(fmt.Sprintf("declared, but the clone at %s cannot be read: %v", path, err))
			continue
		}
		actual := gitRemoteFn(path)
		if actual == "" || remoteHostPath(actual) != remoteHostPath(d.Remote) {
			unresolved(fmt.Sprintf("declared, but the clone at %s has no origin or another remote", path))
			continue
		}
		src := DerivedSource{KB: d.KB, Key: d.Key}
		if i, ok := byPath[path]; ok {
			b := &out[i]
			if !containsString(b.KBs, d.KB) {
				b.KBs = append(b.KBs, d.KB)
			}
			b.Sources = append(b.Sources, src)
			continue
		}
		byPath[path] = len(out)
		out = append(out, DerivedBinding{Path: path, Remote: actual, KBs: []string{d.KB}, Sources: []DerivedSource{src}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, bad
}

// remoteHostPath reduces a normalized remote to host/owner/name without a port
// or case, the form a KB declares: repoindex drops the port, NormalizeRemote
// keeps it.
func remoteHostPath(r string) string {
	r = strings.ToLower(strings.TrimSpace(r))
	host, rest, ok := strings.Cut(r, "/")
	if !ok {
		return r
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	return host + "/" + rest
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

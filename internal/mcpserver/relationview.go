package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// wholeIn is the Expand of every resolution that reads a KB's settings.yaml
// (depends_on, lineage, inheritance): the relations of a KB are read only when
// the caller reads it whole (WholeVisible), because settings.yaml is a
// whole-KB file. A KB the caller reads in part stays in the view as a name it
// already knows (the declaration that reaches it is the caller's own) and is a
// leaf: what it depends on is never read. n is a current mount name.
func wholeIn(ctx context.Context, k *kb.KB) func(string) bool {
	return func(n string) bool {
		m := mountsSeenBy(ctx, k)
		if m == nil {
			return false
		}
		t, ok := m.Lookup(n)
		return ok && WholeVisible(ctx, t, false)
	}
}

// relationViewFor is the one function every surface calls to show a KB's
// dependencies to a caller. A target the caller may not read at all
// (kbRosterVisible, D1096: any read grant) answers exactly like one that is not
// mounted, so the view cannot be used to probe for a KB; one it reads only in
// part is a leaf (wholeIn), so the view cannot be used to read its
// settings.yaml. It is not
// uiKBVisible, which decides whether a KB row is listed, not whether a name may
// be spoken. An error is returned, never an empty view.
func relationViewFor(ctx context.Context, k *kb.KB) (kb.RelationView, error) {
	if !WholeVisible(ctx, k, false) {
		// k's own settings.yaml is a whole-KB file too: a partial reader of k
		// gets the view of a KB that declares nothing.
		return kb.RelationView{Declared: []kb.Relation{}, Resolved: []string{}, Closure: []string{}, Unresolved: []kb.RelationUnresolved{}}, nil
	}
	v, err := kb.ResolveRelations(kb.RelationEnv{
		Mounts:   mountsSeenBy(ctx, k),
		Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
		Expand:   wholeIn(ctx, k),
	}, k)
	if err != nil || !isIsolated(ctx) {
		return v, err
	}
	// An isolated session names no KB outside its set: not as declared, and not
	// as unresolved (an unmounted name is not told apart from an out-of-set one).
	v.Declared = keepInSet(ctx, v.Declared, func(r kb.Relation) string { return r.Name })
	v.Unresolved = keepInSet(ctx, v.Unresolved, func(u kb.RelationUnresolved) string { return u.Name })
	return v, nil
}

// keepInSet is the items of list whose name is inside the isolated set of ctx,
// never nil. Only an isolated view goes through it.
func keepInSet[T any](ctx context.Context, list []T, name func(T) string) []T {
	out := []T{}
	for _, it := range list {
		if !isolatedOutside(ctx, name(it)) {
			out = append(out, it)
		}
	}
	return out
}

// containsViewFor is relationViewFor for `contains`: the KBs k groups, with the
// same Readable predicate, so a contained KB the caller may not read answers
// exactly like one that is not mounted. An error is returned, never an empty
// view.
func containsViewFor(ctx context.Context, k *kb.KB) (kb.ContainsView, error) {
	v, err := kb.ResolveContains(kb.RelationEnv{
		Mounts:   mountsSeenBy(ctx, k),
		Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
		// A target the caller reads only in part is a leaf: its origin is not
		// read, so it never yields read_failed, remote_mismatch or no_remote.
		Expand: wholeIn(ctx, k),
	}, k)
	if err != nil || !isIsolated(ctx) {
		return v, err
	}
	v.Declared = keepInSet(ctx, v.Declared, func(r kb.Relation) string { return r.Name })
	v.Unresolved = keepInSet(ctx, v.Unresolved, func(u kb.RelationUnresolved) string { return u.Name })
	return v, nil
}

// relationViewsFor is both views of k for a display surface (the /kbs rows, the
// KB map): a failure of either is one error, so a failed read is never shown
// as "no relations" nor as "contains nothing".
func relationViewsFor(ctx context.Context, k *kb.KB) (kb.RelationView, kb.ContainsView, error) {
	rv, err := relationViewFor(ctx, k)
	if err != nil {
		return kb.RelationView{}, kb.ContainsView{}, err
	}
	cv, err := containsViewFor(ctx, k)
	if err != nil {
		return kb.RelationView{}, kb.ContainsView{}, err
	}
	return rv, cv, nil
}

// dependentsFor lists, sorted and never nil, the mounted KBs that depend on k as
// the caller sees it: only a KB the caller reads whole is inspected (its
// settings.yaml is a whole-KB file, so a partial reader learns nothing from it),
// and one that is unreadable or unmounted leaves no trace. A KB that cannot be
// inspected is skipped and named in the second result (server side), never fatal: another
// KB's failure must not make this KB's relations unavailable, and the count
// says the list may be short without naming a KB.
func dependentsFor(ctx context.Context, k *kb.KB) ([]string, []string, error) {
	return reverseEdgesFor(ctx, k, func(other *kb.KB) ([]string, error) {
		v, err := relationViewFor(ctx, other)
		return v.Resolved, err
	})
}

// containedByFor is dependentsFor for `contains`: the mounted KBs the caller
// reads whole whose resolved `contains` holds k, same scan and same rules.
func containedByFor(ctx context.Context, k *kb.KB) ([]string, []string, error) {
	return reverseEdgesFor(ctx, k, func(other *kb.KB) ([]string, error) {
		v, err := containsViewFor(ctx, other)
		return v.Resolved, err
	})
}

// containedByIndex is the reverse `contains` map of the mounted KBs for one
// caller: child name -> sorted parents, the rule of containedByFor (a parent
// counts only when the caller reads it whole). Built once per guide request,
// so N guided KBs do one scan, not N.
type containedByIndex map[string][]string

// buildContainedByIndex scans every mounted KB once. As reverseEdgesFor does, a
// KB whose `contains` cannot be read is skipped and logged server side, never
// named to the caller: the guide's hierarchy may be short without a marker.
// from is any mounted KB, it only gives the mounts. A request that is done
// mid-scan returns its error and no index: a partial map would drop parents.
func buildContainedByIndex(ctx context.Context, from *kb.KB) (containedByIndex, error) {
	idx := containedByIndex{}
	m := mountsSeenBy(ctx, from)
	if m == nil {
		return idx, nil
	}
	for _, n := range m.Names() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		other, ok := m.Lookup(n)
		if !ok || isolatedOutside(ctx, n) || !WholeVisible(ctx, other, false) {
			continue
		}
		v, err := containsViewFor(ctx, other)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: warn: guide: contains of %s not inspected: %v\n", n, err)
			continue
		}
		for _, r := range v.Resolved {
			if r != n {
				idx[r] = append(idx[r], n)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for r := range idx {
		sort.Strings(idx[r])
	}
	return idx, nil
}

// containedByIndexKey carries the lazy index of one guide request.
type containedByIndexKey struct{}

type lazyContainedBy struct {
	once sync.Once
	idx  containedByIndex
	err  error
}

// withContainedByIndex makes hierarchyOf share one reverse map across the
// calls made with the returned context (a context that has one keeps it).
func withContainedByIndex(ctx context.Context) context.Context {
	if _, ok := ctx.Value(containedByIndexKey{}).(*lazyContainedBy); ok {
		return ctx
	}
	return context.WithValue(ctx, containedByIndexKey{}, &lazyContainedBy{})
}

// reverseEdgesFor is the scan behind dependentsFor and containedByFor: edges
// reads the resolved targets of one inspected KB. A sibling whose read fails is
// skipped, as AncestorChain does, and recorded by name in skipped (server side only): the cause goes to the
// server log, never its name to the caller. The error result is kept for a
// future failure of the scan itself.
func reverseEdgesFor(ctx context.Context, k *kb.KB, edges func(*kb.KB) ([]string, error)) (out []string, skipped []string, err error) {
	out = []string{}
	m := mountsSeenBy(ctx, k)
	if m == nil {
		return out, nil, nil
	}
	self := k.MountName()
	for _, n := range m.Names() {
		if n == self {
			continue
		}
		other, ok := m.Lookup(n)
		if !ok || isolatedOutside(ctx, n) || !WholeVisible(ctx, other, false) {
			continue
		}
		resolved, eerr := edges(other)
		if eerr != nil {
			fmt.Fprintf(os.Stderr, "cartographer: warn: relations of %s: %s not inspected: %v\n", kbName(k), n, eerr)
			skipped = append(skipped, n)
			continue
		}
		for _, r := range resolved {
			if r == self {
				out = append(out, n)
				break
			}
		}
	}
	sort.Strings(out)
	return out, skipped, nil
}

// statusDependsOn is the `depends_on` member of kb_status's `relations`.
type statusDependsOn struct {
	Resolved   []string                `json:"resolved"`
	Unresolved []kb.RelationUnresolved `json:"unresolved"`
}

// statusContains is the `contains` member of kb_status's `relations`: the shape
// of statusDependsOn (D2735).
type statusContains struct {
	Resolved   []string                `json:"resolved"`
	Unresolved []kb.RelationUnresolved `json:"unresolved"`
}

// statusRelations is the `relations` field of kb_status. It is computed per
// request for the caller and must never enter a cached body (the lint stamp,
// the conformance cache): what it names depends on the caller's rights on
// other KBs (AC-kb-relations-agents-3).
type statusRelations struct {
	DependsOn  statusDependsOn `json:"depends_on"`
	Dependents []string        `json:"dependents"`
	// Contains and ContainedBy are the grouping edges; they change no sync,
	// binding, closure or inheritance, and the field does not judge a cycle.
	Contains    statusContains `json:"contains"`
	ContainedBy []string       `json:"contained_by"`
	// Skipped counts the mounted KBs the reverse scan could not inspect: not a
	// wire field, kb_status says it as relations_partial (D2743).
	Skipped int `json:"-"`
}

// relationsStatusFor builds kb_status's `relations` for a caller who reads k
// whole. The value is always emitted, empty arrays for a KB with nothing to
// show, so a skipped sibling never makes the key absent (#2754). An error is
// returned, never an empty value.
func relationsStatusFor(ctx context.Context, k *kb.KB) (statusRelations, error) {
	v, err := relationViewFor(ctx, k)
	if err != nil {
		return statusRelations{}, err
	}
	deps, skippedDeps, err := dependentsFor(ctx, k)
	if err != nil {
		return statusRelations{}, err
	}
	cv, err := containsViewFor(ctx, k)
	if err != nil {
		return statusRelations{}, err
	}
	parents, skippedParents, err := containedByFor(ctx, k)
	if err != nil {
		return statusRelations{}, err
	}
	skipped := distinctCount(skippedDeps, skippedParents)
	out := statusRelations{
		Contains: statusContains{
			Resolved:   append([]string{}, cv.Resolved...),
			Unresolved: append([]kb.RelationUnresolved{}, cv.Unresolved...),
		},
		ContainedBy: parents,
		DependsOn: statusDependsOn{
			Resolved:   append([]string{}, v.Resolved...),
			Unresolved: append([]kb.RelationUnresolved{}, v.Unresolved...),
		},
		Dependents: deps,
		Skipped:    skipped,
	}
	return out, nil
}

// distinctCount is the number of distinct names across the lists: a sibling
// that fails both scans counts once, two siblings failing one scan each twice.
func distinctCount(lists ...[]string) int {
	seen := map[string]struct{}{}
	for _, l := range lists {
		for _, n := range l {
			seen[n] = struct{}{}
		}
	}
	return len(seen)
}

// hierarchyOf is the KBs that contain k and the KBs k contains, as the caller
// reads them (the rule of kb_status's `contained_by` and `contains`: a parent
// only when the caller reads it whole, a child on any read grant; one the
// caller cannot read is never named). `contains` is k's own settings.yaml, a
// whole-KB file, so a partial reader of k learns no children. A failed read
// logs and yields nothing: a handshake never fails for it. A sibling that
// cannot be inspected is skipped and not counted here: the guide's hierarchy
// lines may be short without a marker, kb_status reports the partiality.
func hierarchyOf(ctx context.Context, k *kb.KB) (under, holds []string) {
	var err error
	if l, ok := ctx.Value(containedByIndexKey{}).(*lazyContainedBy); ok {
		l.once.Do(func() { l.idx, l.err = buildContainedByIndex(ctx, k) })
		if l.err == nil {
			under = append([]string{}, l.idx[k.MountName()]...)
		} else {
			// The shared scan was cut: this KB falls back to its own scan.
			under, _, err = containedByFor(ctx, k)
		}
	} else {
		under, _, err = containedByFor(ctx, k)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: warn: guide: contained_by of %s not read: %v\n", kbName(k), err)
		under = nil
	}
	if WholeVisible(ctx, k, false) {
		cv, err := containsViewFor(ctx, k)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: warn: guide: contains of %s not read: %v\n", kbName(k), err)
		} else {
			holds = append(holds, cv.Resolved...)
		}
	}
	return under, holds
}

// anyDeclaresRelations says whether one of ks declares a `depends_on` or a `contains`: the flag
// of GuideOptions.Relations, shared by initialize and kb_guide so they agree. An
// error counts as false (a handshake never fails for this); the cause is logged.
//
// Only a KB the caller reads whole counts: its settings.yaml is a whole-KB file,
// so a partial reader's flag must not depend on it.
//
// under holds the parents already gathered by GuideKB for some of ks (hierarchyOf
// is not run twice for a KB); a KB not in it is asked here.
func anyDeclaresRelations(ctx context.Context, ks []*kb.KB, under map[*kb.KB][]string) bool {
	for _, k := range ks {
		parents, known := under[k]
		if !known {
			parents, _ = hierarchyOf(ctx, k)
		}
		if len(parents) > 0 {
			return true
		}
		if !WholeVisible(ctx, k, false) {
			continue
		}
		if isIsolated(ctx) {
			// Decided from the restricted views: a relation to a KB outside the
			// set is not declared here.
			rv, rerr := relationViewFor(ctx, k)
			cv, cerr := containsViewFor(ctx, k)
			if rerr != nil || cerr != nil {
				fmt.Fprintf(os.Stderr, "cartographer: warn: guide: relations of %s not read\n", kbName(k))
				continue
			}
			if len(rv.Declared) > 0 || len(cv.Declared) > 0 {
				return true
			}
			continue
		}
		rels, err := k.Relations()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: warn: guide: relations of %s not read: %v\n", kbName(k), err)
			continue
		}
		if len(rels) > 0 {
			return true
		}
		cs, err := k.Contains()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: warn: guide: contains of %s not read: %v\n", kbName(k), err)
			continue
		}
		if len(cs) > 0 {
			return true
		}
	}
	return false
}

// Reasons a relations read failed, as the Atlas routes say them next to
// relations_unavailable. Fixed words: the cause itself stays in the server log.
const (
	// relationsReasonNoOriginHead: a remote's default branch is not known yet
	// (a KB created with a remote learns it at its first sync, or one of the
	// KBs it depends on does not know it yet): sync first.
	relationsReasonNoOriginHead = "no_origin_head"
	// relationsReasonReadFailed: git could not answer, any other cause.
	relationsReasonReadFailed = "read_failed"
)

// relationsReasonFor names why a relations read failed (err is never nil).
func relationsReasonFor(err error) string {
	if errors.Is(err, kb.ErrRelationsRefUnknown) {
		return relationsReasonNoOriginHead
	}
	return relationsReasonReadFailed
}

// relationsUnavailableIssue is the one fixed line of sync_pull's issues when
// the relations could not be read; the cause stays in the server log.
const relationsUnavailableIssue = "relations unavailable: the KB's dependencies could not be read (details in the server log)"

// pulledRelations is sync_pull's `relations` field: the view in its wire shape.
// It is depends_on only: the client binds from it, and `contains` is a grouping
// that must never enter the binding path (TestSyncPullRelationsIgnoreContains).
func pulledRelations(ctx context.Context, k *kb.KB) (contract.Relations, error) {
	v, err := relationViewFor(ctx, k)
	if err != nil {
		return contract.Relations{}, err
	}
	out := contract.Relations{
		Declared:   make([]contract.Relation, 0, len(v.Declared)),
		Resolved:   append([]string{}, v.Resolved...),
		Closure:    append([]string{}, v.Closure...),
		Unresolved: make([]contract.RelationUnresolved, 0, len(v.Unresolved)),
	}
	for _, d := range v.Declared {
		out.Declared = append(out.Declared, contract.Relation{Name: d.Name, Remote: d.Remote})
	}
	for _, u := range v.Unresolved {
		out.Unresolved = append(out.Unresolved, contract.RelationUnresolved{Name: u.Name, Remote: u.Remote, Reason: u.Reason})
	}
	// A closure member the caller reads only in part is a leaf the caller already
	// knows it holds a grant on (the same test that stopped the walk at it): the
	// client leaves it out of its binding instead of failing its pull (#2760).
	whole := wholeIn(ctx, k)
	for _, n := range out.Closure {
		if !whole(n) {
			out.Partial = append(out.Partial, n)
		}
	}
	return out, nil
}

// relationStampUnavailable is the stamp of a KB whose relations could not be
// read. It is never "", which means "declares none", so the cached body of a
// failed read is recomputed when the read works again and is never taken for a
// "no relations" body.
const relationStampUnavailable = "rel-unavailable"

// relationNames are the KBs the relations of k make a cached whole-KB body
// depend on: every KB the admin-eye resolution looked at, plus the current
// name of each declared target (mounted or not). Sorted, without duplicates.
//
// The cycle finding of `contains` (kb_contains_cycle, OtherKBs the path) is in
// the same cached body, so the KBs its walk looked at are in the set too
// (kb.ContainsReach): a caller who cannot read one of them must not be served
// the body of one who can.
func relationNames(k *kb.KB) ([]string, error) {
	v, err := kb.ResolveRelations(kb.RelationEnv{Mounts: k.Mounts()}, k)
	if err != nil {
		return nil, err
	}
	_, reach, err := kb.ContainsReach(kb.RelationEnv{Mounts: k.Mounts()}, k)
	if err != nil {
		return nil, err
	}
	if len(v.Declared) == 0 && len(reach) == 0 {
		return nil, nil
	}
	set := map[string]bool{}
	for _, n := range reach {
		set[n] = true
	}
	for _, n := range v.Visited() {
		set[n] = true
	}
	for _, d := range v.Declared {
		n := d.Name
		if m := k.Mounts(); m != nil {
			n = m.Canonical(n)
		}
		set[n] = true
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

// relationStamp is the part of the whole-KB stamp that the relations of k
// move: a digest of the admin-eye view and the names it looked at. It is empty
// for a KB that declares none, so such a KB keeps its stamp, and
// relationStampUnavailable when the resolution fails. It reads memory only
// within the relations age (kb.Relations, kb.NormalizedOrigin): no git call
// per request.
func relationStamp(k *kb.KB) string {
	v, err := kb.ResolveRelations(kb.RelationEnv{Mounts: k.Mounts()}, k)
	if err != nil {
		return relationStampUnavailable
	}
	cycles, reach, err := kb.ContainsReach(kb.RelationEnv{Mounts: k.Mounts()}, k)
	if err != nil {
		return relationStampUnavailable
	}
	if len(v.Declared) == 0 && len(reach) == 0 {
		return ""
	}
	type cycle struct {
		Name, Reason string
		Via          []string
	}
	var cyc []cycle
	for _, c := range cycles {
		cyc = append(cyc, cycle{c.Name, c.Reason, c.Via})
	}
	// A KB that declares no `contains` has none of the second part, so its stamp
	// is the one it had before `contains` existed.
	var contains any
	if len(reach) > 0 {
		contains = struct {
			Cycles  []cycle
			Reached []string
		}{cyc, reach}
	}
	b, err := json.Marshal(struct {
		View     kb.RelationView
		Visited  []string
		Contains any `json:",omitempty"`
	}{v, v.Visited(), contains})
	if err != nil {
		return relationStampUnavailable
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// appendRelationFindings adds the relation findings (kb_relation_unresolved,
// kb_relation_cycle) to a whole-KB lint result, after the cached lint.Run and
// before the caller filter: they depend on the server's mounts and on other
// KBs, so they are never part of what lint.Run caches. It is called by the
// whole-KB read surfaces only (lint, kb_status, the Atlas overview and lint
// route), never by gate_check, commit_gate, the doctor nudge, the lint history
// or the repair, so a relation finding gates nothing and enters no history.
// Who may be told of one is Finding.OtherKBs and crossFindingVisible. The
// settings.yaml finding is a whole-KB one: a caller who does not read the KB
// whole gets none. A read failure leaves them out and is logged, never read
// as "all resolved". The input slice is never modified (it may be the cache's).
func appendRelationFindings(ctx context.Context, k *kb.KB, findings []lint.Finding) []lint.Finding {
	if !WholeVisible(ctx, k, false) {
		return findings
	}
	mounts := mountsSeenBy(ctx, k)
	rel, err := lint.RelationFindings(k, mounts)
	if err == nil {
		var cyc []lint.Finding
		if cyc, err = lint.ContainsFindings(k, mounts); err == nil {
			rel = append(rel, cyc...)
		}
	}
	if err != nil {
		if errors.Is(err, kb.ErrRelationsRefUnknown) {
			// A KB just created with a remote, before its first sync: nothing is
			// wrong, so no warning; the findings appear once the ref is known.
			return findings
		}
		fmt.Fprintf(os.Stderr, "cartographer: warn: lint: relation findings left out: %v\n", err)
		return findings
	}
	if len(rel) == 0 {
		return findings
	}
	return append(append(make([]lint.Finding, 0, len(findings)+len(rel)), findings...), rel...)
}

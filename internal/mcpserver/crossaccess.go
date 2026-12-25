package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
)

// crossState is what a caller may be told about a cross-KB link (D2398).
// `unresolved` is the one neutral value for a KB that is absent, not mounted,
// a server-qualified link, a KB the caller cannot read, a page the caller
// cannot read and a page missing in a KB the caller does not read whole: the
// answer is byte-identical, so existence is never revealed.
type crossState string

const (
	crossResolved   crossState = "resolved"
	crossMissing    crossState = "missing"
	crossUnresolved crossState = "unresolved"
	crossOutOfScope crossState = "out_of_scope"
)

// crossMounted finds the mounted KB a name points at (an alias is followed) and
// its current name. ok is false when k has no mounts or nothing is mounted
// under name for the request of ctx.
func crossMounted(ctx context.Context, k *kb.KB, name string) (target *kb.KB, canonical string, ok bool) {
	m := mountsSeenBy(ctx, k)
	if m == nil {
		return nil, name, false
	}
	target, ok = m.Lookup(name)
	if !ok {
		// Unmounted after the request's snapshot: what it read of that KB is
		// still judged by the caller's rights on its pages.
		if target, ok = k.Mounts().Retired(name); !ok || unmountedSeenBy(ctx, target) {
			return nil, name, false
		}
	}
	return target, m.Canonical(name), true
}

// crossReadable is the one "readable" predicate for a finding that names
// another KB: a read grant on it (kbRosterVisible, by the current name, D772)
// and, when it is mounted, a whole-KB read of it. A KB unmounted before the
// request is readable by nobody: the shared lint still reads it through
// kb.Mounts, and what it says of its pages is told to no one. A relation view
// uses kbRosterVisible alone, on purpose; this one is never wider than that.
func crossReadable(ctx context.Context, k *kb.KB, name string) bool {
	target, canonical, mounted := crossMounted(ctx, k, name)
	if !kbRosterVisible(ctx, canonical) || crossGone(ctx, k, name) {
		return false
	}
	return !mounted || WholeVisible(ctx, target, false)
}

// crossGone says name points at a KB unmounted before the request of ctx.
func crossGone(ctx context.Context, k *kb.KB, name string) bool {
	m := k.Mounts()
	if m == nil {
		return false
	}
	t, ok := m.Lookup(name)
	if !ok {
		t, ok = m.Retired(name)
	}
	return ok && unmountedSeenBy(ctx, t)
}

// crossFindingVisible is the threshold for a finding about other KBs: visible
// only when the caller reads every KB it names. A finding that names none
// follows the page, decided by the caller of this function.
//
// An orphan carries ClearedBy instead: the shared lint always reports it, and
// a caller who reads whole one of the KBs whose resolved edges would clear it
// is not shown it. A caller who reads none sees it whether or not the page it
// links, or that links it, exists there: the verdict is no existence oracle.
func crossFindingVisible(ctx context.Context, k *kb.KB, f lint.Finding) bool {
	// A relation finding is resolved without the unmounted KBs
	// (appendRelationFindings): it says of one what it says of a KB never mounted.
	relation := strings.HasPrefix(f.Check, "kb_relation_") || strings.HasPrefix(f.Check, "kb_contains_")
	for _, n := range f.OtherKBs {
		if relation && crossGone(ctx, k, n) && kbRosterVisible(ctx, k.Mounts().Canonical(n)) {
			continue
		}
		if !crossReadable(ctx, k, n) {
			return false
		}
	}
	for _, n := range f.ClearedBy {
		if crossReadable(ctx, k, n) {
			return false
		}
	}
	return true
}

// crossNamed says whether a finding's visibility depends on other KBs.
func crossNamed(f lint.Finding) bool { return len(f.OtherKBs) > 0 || len(f.ClearedBy) > 0 }

// lintFilteredFor drops the findings the caller may not be told of because they
// name another KB, before anything is counted. The unfiltered call sites of a
// whole-KB tool (lint, gate_check, the doctor nudge) go through it.
func lintFilteredFor(ctx context.Context, k *kb.KB, findings []lint.Finding) []lint.Finding {
	for i, f := range findings {
		if !crossNamed(f) || crossFindingVisible(ctx, k, f) {
			continue
		}
		out := append([]lint.Finding(nil), findings[:i]...)
		for _, g := range findings[i+1:] {
			if !crossNamed(g) || crossFindingVisible(ctx, k, g) {
				out = append(out, g)
			}
		}
		return out
	}
	return findings
}

// crossStateFor is the state of l for the caller of ctx. It looks at the
// target page only after the caller's right on the target KB is settled, and
// answers out_of_scope before it looks at the page at all.
func crossStateFor(ctx context.Context, k *kb.KB, l kb.CrossLink) crossState {
	if l.Server != "" || l.Malformed {
		return crossUnresolved
	}
	target, canonical, mounted := crossMounted(ctx, k, l.KB)
	if !mounted || !kbRosterVisible(ctx, canonical) {
		return crossUnresolved
	}
	if set := routedSetFrom(ctx); set != nil && !containsString(set, canonical) {
		return crossOutOfScope
	}
	t := k.CrossTarget(l)
	if !t.Mounted || t.Err != nil {
		return crossUnresolved // unknown reads as unresolved, never as missing
	}
	if t.Exists {
		if Visible(ctx, target, string(l.ID)) {
			return crossResolved
		}
		return crossUnresolved
	}
	if WholeVisible(ctx, target, false) {
		return crossMissing
	}
	return crossUnresolved
}

// bindHint says how to bind a KB the caller reads but the connection does not
// reach, worded by connection kind (D1101): the commands for a connection
// addressed to the operator, the generic wording otherwise.
func bindHint(ctx context.Context, canonical string) string {
	if !addressesOperator(ctx) {
		return fmt.Sprintf("kb %q is mounted on this server but is not part of this connection. %s", canonical, bindTextGeneric)
	}
	return fmt.Sprintf("kb %q is mounted on this server but not bound to this connection: bind it to this client "+
		"(`cartographer client bind <provider> %s`, or `cartographer workspace bind <provider> <path> --kb %s` "+
		"for a session in a bound folder), %s", canonical, canonical, canonical, bindSyncTail)
}

// crossNamedKBs are the KBs a cached whole-KB body of k depends on for the
// caller's rights: the ones k links out to and the ones with a page linking in
// (an orphan's ClearedBy names both). Sorted, without duplicates. An error of
// either part leaves the names the other gave (A's own graph failing fails the
// request that follows); it never has a fingerprint value of its own. The KBs
// the relations of k name or reach (relationNames) are in it too; a failing
// relation read leaves the link names only, and the stamp carries the failure
// (relationStampUnavailable).
func crossNamedKBs(k *kb.KB) []string {
	out, _ := k.CrossLinkedKBs()
	in, _ := k.CrossInboundKBs()
	// Trap (D214): the error of relationNames is swallowed on purpose. It is safe
	// because a failed relation read also makes relationStamp the fixed
	// relationStampUnavailable (the cached body is never reused as "no
	// relations") and appendRelationFindings adds nothing then. A path that
	// tolerates the failure must not reuse this key for a body that carries
	// relation data.
	rel, _ := relationNames(k)
	set := map[string]bool{}
	for _, n := range append(append(out, in...), rel...) {
		set[n] = true
	}
	if len(set) == 0 {
		return nil
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// crossFingerprint extends the whole-KB cache key with the linked KBs (out and
// in) the caller reads, so two callers with different rights never share a body whose
// counts depend on them. A KB with no cross link, in or out, keeps the plain key.
func crossFingerprint(ctx context.Context, k *kb.KB) string {
	named := crossNamedKBs(k)
	if len(named) == 0 {
		return ""
	}
	var read []string
	for _, n := range named {
		switch {
		case crossReadable(ctx, k, n):
			read = append(read, n)
		case crossGone(ctx, k, n) && kbRosterVisible(ctx, k.Mounts().Canonical(n)):
			read = append(read, "gone:"+n) // still told its relation finding
		}
	}
	sort.Strings(read)
	return "+x:" + strings.Join(read, ",")
}

// crossStamp is the part of the lint-cache key that other KBs move: whether
// each page this KB links across exists there (broken_cross_kb_link), and the
// links other KBs hold toward this one (orphan), and the same for each text
// reference ("<name>:<id>", kb_text_cross_ref): it is a cross state of the
// cached lint (D2604; AC-3). Without cross links both are
// empty and so is the stamp: a KB that uses none keeps its key. An unreadable
// KB is left out (its link is no finding), except in the inbound digest, whose
// "unknown:" value changes again when the KB recovers.
func crossStamp(k *kb.KB) string {
	inbound := k.CrossInboundDigest()
	links, err := k.CrossLinks()
	var out []string
	if err == nil {
		var uniq []kb.CrossLink
		for _, ls := range links {
			uniq = append(uniq, ls...)
		}
		for i, t := range k.CrossTargets(uniq) {
			if t.Mounted && t.Err == nil {
				out = append(out, fmt.Sprintf("%s\x00%s\x00%t", k.Mounts().Canonical(uniq[i].KB), uniq[i].ID, t.Exists))
			}
		}
	}
	if refs, err := k.TextRefs(); err == nil {
		var as []kb.CrossLink
		for _, rs := range refs {
			for _, r := range rs {
				as = append(as, kb.CrossLink{KB: r.KB, ID: r.ID})
			}
		}
		for i, t := range k.CrossTargets(as) {
			if t.Mounted && t.Err == nil {
				out = append(out, fmt.Sprintf("%s\x00%s\x00%t", k.Mounts().Canonical(as[i].KB), as[i].ID, t.Exists))
			}
		}
	}
	if len(out) == 0 && inbound == "" {
		return ""
	}
	sort.Strings(out)
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s", inbound, strings.Join(out, "\n"))
	return hex.EncodeToString(h.Sum(nil))
}

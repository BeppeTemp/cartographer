package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// #2725: the guide says where a KB sits in the hierarchy, to the caller's own
// reading rights, in the front part of the guide a host may cut at 4096 bytes.
func TestGuideHierarchy(t *testing.T) {
	t.Parallel()
	names := []string{"a-kb", "b-kb", "root-kb"}
	f := newRelFixture(t, names, nil)
	f.declareContains(t, "root-kb", "a-kb", "b-kb")
	reader := func(kbs ...string) context.Context {
		var perms []auth.Permission
		for _, n := range kbs {
			perms = append(perms, auth.Permission{KB: n})
		}
		return withRoutedSet(principal(perms...), kbs)
	}
	initRouted := func(ctx context.Context, served ...string) string {
		s := f.srv["a-kb"]
		s.connKBs = served
		s.connKB = func(n string) *kb.KB { return f.byName[n] }
		return s.connectionGuide(ctx)
	}
	const relations = "`kb_status` `relations` lists `depends_on`, `dependents`, `contains` and `contained_by`"
	const rootLine = "\"root-kb\" contains \"a-kb\", \"b-kb\".\n"
	const childLine = "\"a-kb\" sits under \"root-kb\".\n"

	// A read-only routed connection over the three KBs.
	g := initRouted(reader(names...), names...)
	for _, want := range []string{rootLine, childLine, "\"b-kb\" sits under \"root-kb\".\n", relations} {
		if !strings.Contains(g, want) {
			t.Errorf("routed read-only guide lacks %q:\n%s", want, g)
		}
	}
	// The hierarchy lines are in the front part a 4096-byte host keeps.
	front := g
	if len(front) > 4096 {
		front = front[:4096]
	}
	for _, want := range []string{rootLine, childLine} {
		if !strings.Contains(front, want) {
			t.Errorf("%q is past the first 4096 bytes", want)
		}
	}
	// A per-KB endpoint (no routed set), read-only: the child sees its parent.
	s := f.srv["a-kb"]
	s.connKBs, s.connKB = nil, nil
	one := principal(auth.Permission{KB: "a-kb"}, auth.Permission{KB: "root-kb"})
	if g := s.connectionGuide(one); !strings.Contains(g, childLine) || !strings.Contains(g, relations) {
		t.Errorf("per-KB guide lacks the hierarchy or the relations line:\n%s", g)
	}
	// kb_guide carries the same line for that KB.
	if g := renderKBGuide(withRoutedSet(one, []string{"a-kb", "root-kb"}), f.byName["a-kb"], nil, feedback.Mode("")); !strings.Contains(g, childLine) || !strings.Contains(g, relations) {
		t.Errorf("kb_guide lacks the hierarchy or the relations line:\n%s", g)
	}
	// A reader of one child alone: no parent name, no sibling, no relations line.
	only := principal(auth.Permission{KB: "a-kb"})
	for name, g := range map[string]string{
		"per-KB":   s.connectionGuide(only),
		"kb_guide": renderKBGuide(withRoutedSet(only, []string{"a-kb"}), f.byName["a-kb"], nil, feedback.Mode("")),
	} {
		for _, secret := range []string{"root-kb", "b-kb", "sits under"} {
			if strings.Contains(g, secret) {
				t.Errorf("%s: a reader of a-kb alone sees %q:\n%s", name, secret, g)
			}
		}
	}
	// A reader of the parent and one child: the other child is never named.
	g = initRouted(reader("root-kb", "a-kb"), "a-kb", "root-kb")
	if !strings.Contains(g, "\"root-kb\" contains \"a-kb\".\n") || strings.Contains(g, "b-kb") {
		t.Errorf("the parent line names an unreadable child:\n%s", g)
	}
}

// #2739: the reverse `contains` map built once per request answers like the
// per-KB scan, for every KB.
func TestHierarchyOf_SharedIndexMatchesThePerKBScan(t *testing.T) {
	t.Parallel()
	names := []string{"a-kb", "b-kb", "c-kb", "root-kb"}
	f := newRelFixture(t, names, nil)
	f.declareContains(t, "root-kb", "a-kb", "b-kb")
	f.declareContains(t, "b-kb", "c-kb")
	ctx := principal(auth.Permission{KB: "a-kb"}, auth.Permission{KB: "b-kb"}, auth.Permission{KB: "c-kb"}, auth.Permission{KB: "root-kb"})
	shared := withContainedByIndex(ctx)
	for _, n := range names {
		k := f.byName[n]
		want, _, err := containedByFor(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := hierarchyOf(shared, k)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: shared index says %v, per-KB scan %v", n, got, want)
		}
	}
	if got, _ := hierarchyOf(shared, f.byName["c-kb"]); len(got) != 1 || got[0] != "b-kb" {
		t.Errorf("c-kb sits under %v, want [b-kb]", got)
	}
}

// #2739: past MaxGuideKBs the relations line is one rule for initialize and
// kb_guide: decided from the first 50 readable KBs in name order, so a
// relation among KBs past the cap shows on neither surface.
func TestGuideRelationsFlagIsOneRuleOnBothSurfaces(t *testing.T) {
	t.Parallel()
	names := capNames(contract.MaxGuideKBs + 2)
	f := newRelFixture(t, names, nil)
	last := names[len(names)-1]
	f.declareContains(t, last, names[len(names)-2])
	var perms []auth.Permission
	for _, n := range names {
		perms = append(perms, auth.Permission{KB: n})
	}
	ctx := withRoutedSet(principal(perms...), names)
	s := f.srv[names[0]]
	s.connKBs = names
	s.connKB = func(n string) *kb.KB { return f.byName[n] }
	const relations = "`kb_status` `relations` lists"
	if g := s.connectionGuide(ctx); strings.Contains(g, relations) {
		t.Errorf("initialize shows the relations line for a relation past the cap")
	}
	if g := renderKBGuide(ctx, f.byName[names[0]], nil, feedback.Mode("")); strings.Contains(g, relations) {
		t.Errorf("kb_guide shows the relations line for a relation past the cap")
	}
}

// #2739: the shared index isolates a KB it cannot inspect like the per-KB scan
// does (#2738): the parent the others declare stays, nothing is named.
func TestHierarchyOf_SharedIndexSkipsASiblingThatCannotBeInspected(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"group-kb", "child-kb", "broken-kb"}, nil)
	f.declareContains(t, "group-kb", "child-kb")
	f.byName["broken-kb"].NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(f.byName["broken-kb"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	under, _ := hierarchyOf(withContainedByIndex(adminCtx), f.byName["child-kb"])
	if len(under) != 1 || under[0] != "group-kb" {
		t.Errorf("under = %v, want [group-kb]", under)
	}
}

// #2739: a parent the caller reads only in part is not a parent: the shared
// index answers like containedByFor for a partial-grant caller.
func TestHierarchyOf_SharedIndexHidesAPartiallyReadParent(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"a-kb", "b-kb", "root-kb"}, nil)
	f.declareContains(t, "root-kb", "a-kb", "b-kb")
	ctx := principal(auth.Permission{KB: "a-kb"}, auth.Permission{KB: "b-kb"}, auth.Permission{KB: "root-kb", Maps: []string{"ops"}})
	shared := withContainedByIndex(ctx)
	for _, n := range []string{"a-kb", "b-kb", "root-kb"} {
		want, _, err := containedByFor(ctx, f.byName[n])
		if err != nil {
			t.Fatal(err)
		}
		got, _ := hierarchyOf(shared, f.byName[n])
		if strings.Join(got, ",") != strings.Join(want, ",") || len(got) != 0 {
			t.Errorf("%s: shared %v, per-KB %v, want none", n, got, want)
		}
	}
}

// #2739: a request that is done mid-scan keeps no partial index: the KB falls
// back to its own scan.
func TestBuildContainedByIndex_DoneContextKeepsNoPartialIndex(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"a-kb", "root-kb"}, nil)
	f.declareContains(t, "root-kb", "a-kb")
	ctx, cancel := context.WithCancel(adminCtx)
	cancel()
	if idx, err := buildContainedByIndex(ctx, f.byName["a-kb"]); err == nil || idx != nil {
		t.Errorf("a done context gave idx=%v err=%v", idx, err)
	}
}

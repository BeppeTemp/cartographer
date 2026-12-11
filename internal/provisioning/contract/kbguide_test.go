package contract

import (
	"fmt"
	"strings"
	"testing"
)

// AC-kb-relations-agents-7: the relations sentence is short, fixed and names no KB.
func TestRelationsBulletBudget(t *testing.T) {
	if n := len(relationsBullet); n > 200 {
		t.Errorf("relationsBullet is %d bytes, want at most 200", n)
	}
	if strings.Contains(relationsBullet, "kb-") {
		t.Errorf("relationsBullet names a KB: %q", relationsBullet)
	}
	kbs := []GuideKB{{Name: "kb-a"}, {Name: "kb-b"}}
	on := RenderGuide(kbs, GuideOptions{CrossLinks: true, Relations: true})
	off := RenderGuide(kbs, GuideOptions{CrossLinks: true})
	if !strings.Contains(on, relationsBullet) || strings.Contains(off, relationsBullet) {
		t.Error("the bullet follows GuideOptions.Relations")
	}
	// #2725: every connection kind carries it, and it names the four lists.
	for _, o := range []GuideOptions{{Relations: true, ReadOnly: true}, {Relations: true}, {CrossLinks: true, Relations: true, ReadOnly: true}} {
		if got := RenderGuide(kbs, o); !strings.Contains(got, relationsBullet) {
			t.Errorf("%+v: the guide lacks the bullet", o)
		}
	}
	for _, w := range []string{"depends_on", "dependents", "contains", "contained_by"} {
		if !strings.Contains(relationsBullet, w) {
			t.Errorf("relationsBullet does not name %s", w)
		}
	}
}

// #2725: 50 KBs in a tree add a bounded hierarchy block, after the inherited
// rules and before the operational section, so they cost the front of the guide
// a fixed amount whatever the tree.
func TestGuideHierarchyIsBoundedAndAfterInheritedRules(t *testing.T) {
	var kbs []GuideKB
	for i := 0; i < MaxGuideKBs; i++ {
		kbs = append(kbs, GuideKB{
			Name:      fmt.Sprintf("kb-%02d", i),
			Under:     []string{"root-kb"},
			Holds:     []string{"child-a", "child-b", "child-c"},
			Inherited: []InheritedGuide{{Name: "core-kb", Projected: true, Curated: "INHERITED-RULE\n"}},
		})
	}
	got := RenderGuide(kbs, GuideOptions{Routed: true, Relations: true})
	rule := strings.Index(got, "INHERITED-RULE")
	first := strings.Index(got, "\"kb-00\" sits under")
	op := strings.Index(got, "Operational instructions:")
	if rule < 0 || first < 0 || op < 0 || !(rule < first && first < op) {
		t.Fatalf("order: rule %d, hierarchy %d, operational %d", rule, first, op)
	}
	if n := op - first; n > 1200 {
		t.Errorf("the hierarchy block is %d bytes for %d KBs, want a fixed bound", n, len(kbs))
	}
	if want := fmt.Sprintf("%d more KBs sit in a hierarchy", MaxGuideKBs-maxHierarchyLines); !strings.Contains(got, want) {
		t.Errorf("no %q line", want)
	}
	if n := strings.Count(got, " sits under "); n != maxHierarchyLines {
		t.Errorf("%d hierarchy lines, want %d", n, maxHierarchyLines)
	}
}

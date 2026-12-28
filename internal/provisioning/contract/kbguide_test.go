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

// #2739: a KB name has no length limit, so the hierarchy block is bounded in
// bytes as well as in lines and names, the closing line included. The sweep of
// name lengths crosses the edge where the lines alone fit but the closing line
// would push the block past the cap.
func TestGuideHierarchyIsBoundedInBytes(t *testing.T) {
	sawClosing := false
	for n := 1; n <= 150; n++ {
		long := strings.Repeat("x", n)
		var kbs []GuideKB
		for i := 0; i < 8; i++ {
			kbs = append(kbs, GuideKB{
				Name:  fmt.Sprintf("kb-%02d-%s", i, long),
				Under: []string{"root-" + long},
				Holds: []string{"a-" + long},
			})
		}
		var sb strings.Builder
		writeHierarchy(&sb, kbs)
		got := strings.TrimSuffix(sb.String(), "\n")
		if len(got) > maxHierarchyBytes {
			t.Fatalf("name length %d: block is %d bytes, cap %d:\n%s", n, len(got), maxHierarchyBytes, got)
		}
		if strings.Contains(got, "more KBs sit in a hierarchy") {
			sawClosing = true
		}
		if got == "" {
			continue
		}
		if shown := strings.Count(got, " sits under "); shown+strings.Count(got, "more KBs sit") == 0 {
			t.Fatalf("name length %d: no line and no count:\n%s", n, got)
		}
	}
	if !sawClosing {
		t.Error("the sweep never reached the closing line")
	}
}

// #2823: the wide-search line follows CrossLinks, on a read-only connection
// too, and names the two things agents missed.
func TestWideSearchBullet(t *testing.T) {
	kbs := []GuideKB{{Name: "kb-a"}, {Name: "kb-b"}}
	for _, o := range []GuideOptions{{CrossLinks: true}, {CrossLinks: true, ReadOnly: true}} {
		if got := RenderGuide(kbs, o); !strings.Contains(got, wideSearchBullet) {
			t.Errorf("%+v: the guide lacks the wide-search line", o)
		}
	}
	if got := RenderGuide(kbs, GuideOptions{}); strings.Contains(got, wideSearchBullet) {
		t.Error("a connection that does not serve several KBs carries the wide-search line")
	}
	for _, w := range []string{"`wide: true`", "lineage.left_out"} {
		if !strings.Contains(wideSearchBullet, w) {
			t.Errorf("wideSearchBullet lacks %s", w)
		}
	}
	if n := len(wideSearchBullet); n > 160 {
		t.Errorf("wideSearchBullet is %d bytes, want at most 160", n)
	}
}

// A read-only connection is not told that kb_guide says how a gap is settled.
func TestWholeGuideBullet_ReadOnlyPromisesNoGap(t *testing.T) {
	for _, readOnly := range []bool{true, false} {
		got := GuideOperational(readOnly, nil, FeedbackOff)
		if strings.Contains(got, "how a gap is settled") == readOnly || !strings.Contains(got, "what each Map is for") {
			t.Errorf("readOnly=%v:\n%s", readOnly, got)
		}
	}
}

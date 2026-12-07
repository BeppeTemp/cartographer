package contract

import (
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
	if got := RenderGuide(kbs, GuideOptions{CrossLinks: true, Relations: true, ReadOnly: true}); strings.Contains(got, relationsBullet) {
		t.Error("a read-only guide carries the bullet")
	}
}

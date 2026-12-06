package mcpserver

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func guideOf(t *testing.T, f *inhFixture, name string, readable ...string) string {
	t.Helper()
	g, ok := GuideKB(readsOnly(readable...), f.byName[name], name)
	if !ok {
		t.Fatalf("no guide for %s", name)
	}
	return contract.RenderGuide([]contract.GuideKB{g}, contract.GuideOptions{Routed: true})
}

func guideServing(t *testing.T, f *inhFixture, name string, served []string, readable ...string) string {
	t.Helper()
	g, ok := GuideKB(withRoutedSet(readsOnly(readable...), served), f.byName[name], name)
	if !ok {
		t.Fatalf("no guide for %s", name)
	}
	return contract.RenderGuide([]contract.GuideKB{g}, contract.GuideOptions{Routed: true})
}

// AC-kb-inheritance-16
func TestGuideInheritedRules(t *testing.T) {
	t.Parallel()
	f := projectedFixture(t)
	commitFile(t, f.byName["kb-a"], "instructions.md", "<!-- cartographer: rules: locked -->\nAlways answer in the language of the question.\n")
	commitFile(t, f.byName["kb-b"], "instructions.md", "Cite the page you read.\n")

	// The pointer to a readable ancestor only where the connection serves it.
	if g := guideServing(t, f, "kb-self", []string{"kb-self"}, "kb-self", "kb-b"); strings.Contains(g, "`kb_guide` `kb: kb-b`") || !strings.Contains(g, `The "kb-b" KB, which "kb-self" depends on`) {
		t.Fatalf("an ancestor the connection does not serve is named, not pointed to:\n%s", g)
	}
	if g := guideServing(t, f, "kb-self", []string{"kb-self", "kb-b"}, "kb-self", "kb-b"); !strings.Contains(g, "`kb_guide` `kb: kb-b`") {
		t.Fatalf("a served ancestor is pointed to:\n%s", g)
	}

	got := guideServing(t, f, "kb-self", []string{"kb-self", "kb-b"}, "kb-self", "kb-b")
	if !strings.Contains(got, `The following directives are the "kb-a" KB's, which "kb-self" depends on and you cannot read`) || !strings.Contains(got, "Always answer in the language of the question.") {
		t.Fatalf("the projected ancestor's rules must appear, attributed:\n%s", got)
	}
	if !strings.Contains(got, "locked") {
		t.Fatalf("a locked ancestor says so:\n%s", got)
	}
	if !strings.Contains(got, "`kb_guide` `kb: kb-b`") || strings.Contains(got, "Cite the page you read.") {
		t.Fatalf("a readable ancestor is a pointer to its own guide, not its text:\n%s", got)
	}

	// An unreadable ancestor that does not project leaves the guide as if absent.
	setDescent(t, f.byName["kb-a"], "", "full")
	absent := newInhFixture(t, []string{"kb-self", "kb-b"}, map[string][][2]string{"kb-self": {{"kb-b", "kb-b"}}})
	commitFile(t, absent.byName["kb-b"], "instructions.md", "Cite the page you read.\n")
	if a, b := guideOf(t, f, "kb-self", "kb-self", "kb-b"), guideOf(t, absent, "kb-self", "kb-self", "kb-b"); a != b {
		t.Fatalf("an unreadable full ancestor must leave the guide byte-identical:\n%s\n---\n%s", a, b)
	}
}

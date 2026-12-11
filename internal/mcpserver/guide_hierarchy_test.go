package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/kb"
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

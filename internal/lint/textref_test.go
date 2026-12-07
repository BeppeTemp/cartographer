package lint

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

func textRefFindingsOf(fs []Finding, path string) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.Path == path && f.Check == "kb_text_cross_ref" {
			out = append(out, f)
		}
	}
	return out
}

// AC-text-refs-to-links-4
func TestTextCrossRef(t *testing.T) {
	t.Parallel()
	a, b := crossPair(t)
	putPage(t, b, "ops/x", "x\n")
	putPage(t, a, "p", "See kb-b:ops/x, and again kb-b:ops/x. Missing kb-b:ops/gone, unmounted kb-z:ops/x, own kb-a:p.\n")
	putPage(t, a, "q", "In code `kb-b:ops/x`, a link [[kb:kb-b/ops/x]] and [t](kb-b:ops/x).\n")
	got, err := Run(a, "", false)
	if err != nil {
		t.Fatal(err)
	}
	fs := textRefFindingsOf(got, "p.md")
	if len(fs) != 1 {
		t.Fatalf("p: %+v", fs)
	}
	f := fs[0]
	if f.Message != "text reference to kb-b:ops/x can be a link" || !reflect.DeepEqual(f.OtherKBs, []string{"kb-b"}) {
		t.Errorf("finding: %+v", f)
	}
	if f.Fix == nil || f.Fix.Kind != FixLinkTextRef || f.Fix.Field != "kb-b:ops/x" || f.Fix.To != "[[kb:kb-b/ops/x]]" {
		t.Errorf("fix: %+v", f.Fix)
	}
	if fs := textRefFindingsOf(got, "q.md"); len(fs) != 0 {
		t.Errorf("code and links are no text reference: %+v", fs)
	}
	// A KB with no mounts judges nothing.
	solo := tempKB(t)
	putPage(t, solo, "p", "kb-b:ops/x\n")
	if f, _ := Run(solo, "", false); hasCheck(f, "p.md", "kb_text_cross_ref") {
		t.Error("no mounts: no finding")
	}
}

// An alias is followed only to the remote the KB's own relation declares, and
// the finding names the current mount name.
func TestTextCrossRefAlias(t *testing.T) {
	t.Parallel()
	client := relNode(t, "client-kb", "client-kb", [2]string{"old-core", "core-kb"}, [2]string{"old-other", "someone-else"})
	core := relNode(t, "core-kb", "core-kb")
	other := relNode(t, "other-kb", "other-kb")
	mountAll(map[string]*kb.KB{"client-kb": client, "core-kb": core, "other-kb": other},
		[]string{"client-kb", "core-kb", "other-kb"}, map[string]string{"old-core": "core-kb", "old-other": "other-kb"})
	putPage(t, core, "ops/x", "x\n")
	putPage(t, other, "ops/x", "x\n")
	putPage(t, client, "p", "See old-core:ops/x and old-other:ops/x.\n")
	got, err := Run(client, "", false)
	if err != nil {
		t.Fatal(err)
	}
	fs := textRefFindingsOf(got, "p.md")
	if len(fs) != 1 || fs[0].Fix == nil || fs[0].Fix.To != "[[kb:core-kb/ops/x]]" || fs[0].Fix.Field != "old-core:ops/x" || !reflect.DeepEqual(fs[0].OtherKBs, []string{"core-kb"}) {
		t.Errorf("an alias the relation declares resolves to the current name, one whose relation names another remote does not: %+v", fs)
	}
}

// AC-text-refs-to-links-5
func TestTextCrossRefIsNeverOnWrite(t *testing.T) {
	t.Parallel()
	spec, ok := Spec("kb_text_cross_ref")
	if !ok {
		t.Fatal("not registered")
	}
	if spec.OnWrite || spec.AvoidableAtWrite || spec.AutoRepairSafe || spec.Judgement {
		t.Errorf("never evaluated by a write nor by an unattended repair: %+v", spec)
	}
	a, b := crossPair(t)
	putPage(t, b, "ops/x", "x\n")
	putPage(t, a, "p", "See kb-b:ops/x.\n")
	if got, _ := Run(a, "", false); !hasCheck(got, "p.md", "kb_text_cross_ref") {
		t.Fatal("the whole-KB lint reports it")
	}
	if hasCheck(ScopedCheck(a, ids("p")), "p.md", "kb_text_cross_ref") {
		t.Error("ScopedCheck must not return it")
	}
	content := "---\ntype: Note\ntitle: T\n---\nSee kb-b:ops/x.\n"
	for _, f := range CheckConcept(a, okf.ConceptID("p"), content) {
		if f.Check == "kb_text_cross_ref" {
			t.Errorf("CheckConcept returned it: %+v", f)
		}
	}
}

// A target KB whose graph cannot be validated is unknown, never missing: no finding.
func TestTextCrossRefUnreadableTarget(t *testing.T) {
	t.Parallel()
	a, b := crossPair(t)
	b.Root = filepath.Join(t.TempDir(), "gone")
	if _, err := b.GraphGeneration(); err == nil {
		t.Skip("this filesystem lets the graph of a missing root validate")
	}
	putPage(t, a, "p", "See kb-b:ops/x.\n")
	got, err := Run(a, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if hasCheck(got, "p.md", "kb_text_cross_ref") {
		t.Error("an unreadable target is no finding")
	}
}

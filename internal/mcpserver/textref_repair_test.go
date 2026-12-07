package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// textRefRepairKB is kb-a (a git KB with a page ops/p holding a text reference
// to kb-b/ops/x and the same token in code) mounted with kb-b, which has the page.
func textRefRepairKB(t *testing.T) (a, b *kb.KB, s *Server) {
	t.Helper()
	a, s = repairKB(t, 0)
	b = kbtest.New(t)
	a.AuthName, b.AuthName = "kb-a", "kb-b"
	m := kb.NewMounts(map[string]*kb.KB{"kb-a": a, "kb-b": b}, []string{"kb-a", "kb-b"}, nil)
	a.SetMounts(m)
	b.SetMounts(m)
	putThroughServer(t, b, "ops/x", "x\n")
	fm := newFM()
	fm.Set("type", "Note")
	fm.Set("title", "P")
	if _, err := a.WriteConcept("ops/p", fm, "# P\n\nSee kb-b:ops/x, and `kb-b:ops/x` in code.\n", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	return a, b, s
}

// AC-text-refs-to-links-7
func TestKBRepairTextCrossRef(t *testing.T) {
	t.Parallel()
	a, _, s := textRefRepairKB(t)
	before := commitCount(t, a)
	out := repairCall(t, s, `{"check":"kb_text_cross_ref"}`)
	if out["dry_run"] != true || out["planned_total"].(float64) != 1 || out["applied"].(float64) != 0 {
		t.Fatalf("dry run = %v", out)
	}
	if commitCount(t, a) != before {
		t.Fatal("dry run committed")
	}
	out = repairCall(t, s, `{"check":"kb_text_cross_ref","dry_run":false}`)
	if out["applied"].(float64) != 1 || commitCount(t, a) != before+1 {
		t.Fatalf("apply = %v", out)
	}
	cd, err := a.ReadConcept("ops/p")
	if err != nil {
		t.Fatal(err)
	}
	if want := "# P\n\nSee [[kb:kb-b/ops/x]], and `kb-b:ops/x` in code.\n"; cd.Body != want {
		t.Fatalf("body = %q, want %q", cd.Body, want)
	}
	n := commitCount(t, a)
	out = repairCall(t, s, `{"check":"kb_text_cross_ref","dry_run":false}`)
	if out["applied"].(float64) != 0 || commitCount(t, a) != n {
		t.Fatalf("second run = %v", out)
	}
}

// AC-text-refs-to-links-8
func TestKBRepairTextCrossRefNeedsTheTargetKB(t *testing.T) {
	t.Parallel()
	a, _, _ := textRefRepairKB(t)
	for who, want := range map[string]int{"a-only": 0, "reads-a-b": 1} {
		res, err := toolKBRepair(a).Handler(crossCallers()[who], json.RawMessage(`{"check":"kb_text_cross_ref"}`))
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", who, err, res)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
			t.Fatal(err)
		}
		if got := int(out["planned_total"].(float64)); got != want {
			t.Errorf("%s: planned_total = %d, want %d (%v)", who, got, want, out)
		}
	}
	// The same bytes as for a target that does not exist, for the caller who cannot read it.
	plan := func(a *kb.KB) string {
		res, err := toolKBRepair(a).Handler(crossCallers()["a-only"], json.RawMessage(`{"check":"kb_text_cross_ref"}`))
		if err != nil || res.IsError {
			t.Fatalf("%v %+v", err, res)
		}
		return res.Content[0].Text
	}
	if got, want := plan(a), plan(textRefWorld(t, "missing", true)); got != want {
		t.Errorf("a hidden target is told apart from a missing one:\n%s\n%s", got, want)
	}
	// The background path (check "auto") never plans it: the page keeps its text.
	a2, _, s2 := textRefRepairKB(t)
	repairCall(t, s2, `{"check":"auto","dry_run":false}`)
	if cd, err := a2.ReadConcept("ops/p"); err != nil || strings.Contains(cd.Body, "[[kb:") {
		t.Errorf("the auto repair rewrote a text reference: %v %v", err, cd.Body)
	}
	// Never in the unattended repairs.
	for _, c := range lint.AutoRepairChecks() {
		if c == "kb_text_cross_ref" {
			t.Error("kb_text_cross_ref is auto-repair-safe")
		}
	}
}

// AC-text-refs-to-links-9
func TestKBRepairTextCrossRefSkipsAStalePage(t *testing.T) {
	t.Parallel()
	a, b, _ := textRefRepairKB(t)
	targets, _, err := planRepair(a, "kb_text_cross_ref", "", nil)
	if err != nil || len(targets) != 1 {
		t.Fatalf("plan = %v, %v", targets, err)
	}
	cd, _ := a.ReadConcept("ops/p")
	fm, _ := okf.ParseFrontmatter(cd.FrontmatterRaw)
	fm.Set("title", "Edited")
	if _, err := a.WriteConcept("ops/p", fm, cd.Body, ""); err != nil {
		t.Fatal(err)
	}
	applied, skipped := applyRepair(a, targets, false)
	if len(applied) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0].Reason, "stale_write") {
		t.Fatalf("applied %v skipped %v", applied, skipped)
	}
	if cd, _ = a.ReadConcept("ops/p"); strings.Contains(cd.Body, "[[kb:") {
		t.Fatal("a stale page was overwritten")
	}
	// A target that vanished between listing and apply is no failure: the new
	// link is a broken_cross_kb_link afterwards.
	targets, _, _ = planRepair(a, "kb_text_cross_ref", "", nil)
	putThroughServer(t, b, "ops/x", "")
	applied, skipped = applyRepair(a, targets, false)
	if len(applied) != 1 || len(skipped) != 0 {
		t.Fatalf("applied %v skipped %v", applied, skipped)
	}
	fs, err := lint.Run(a, "", false)
	if err != nil || !stampHas(fs, "ops/p.md", "broken_cross_kb_link") {
		t.Fatalf("the vanished target is not reported: %v %v", fs, err)
	}
}

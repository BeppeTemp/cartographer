package kb

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// writeTestFile creates a file at root/rel with given content, creating dirs as needed.
func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(abs), err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", abs, err)
	}
}

// --- CommitGate ---

func TestCommitGate_NoContradictions(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	result, err := k.CommitGate([]okf.ConceptID{"arch/concept-a"})
	if err != nil {
		t.Fatalf("CommitGate: %v", err)
	}
	if !result.Pass {
		t.Errorf("expected Pass=true with no contradictions, got blockers: %v", result.Blockers)
	}
}

func TestCommitGate_OpenContradiction_NotInvolving(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeTestFile(t, k.DataRoot(), "conflicts/c1.md", `---
type: Contradiction
resolution_status: open
involves: [arch/concept-x, arch/concept-y]
contradiction_kind: conflict
reason: They disagree
---
Body.
`)

	result, err := k.CommitGate([]okf.ConceptID{"arch/unrelated"})
	if err != nil {
		t.Fatalf("CommitGate: %v", err)
	}
	if !result.Pass {
		t.Errorf("expected Pass=true when contradiction does not involve changed ID, blockers: %v", result.Blockers)
	}
}

func TestCommitGate_OpenContradiction_Involving(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeTestFile(t, k.DataRoot(), "conflicts/c1.md", `---
type: Contradiction
resolution_status: open
involves: [arch/concept-a, arch/concept-b]
contradiction_kind: conflict
reason: Conflicting requirements
---
Body.
`)

	result, err := k.CommitGate([]okf.ConceptID{"arch/concept-a"})
	if err != nil {
		t.Fatalf("CommitGate: %v", err)
	}
	if result.Pass {
		t.Error("expected Pass=false when contradiction involves changed ID")
	}
	if len(result.Blockers) != 1 {
		t.Fatalf("expected 1 blocker, got %d: %v", len(result.Blockers), result.Blockers)
	}
	b := result.Blockers[0]
	if b.ConceptPath != "conflicts/c1.md" {
		t.Errorf("expected blocker path 'conflicts/c1.md', got %q", b.ConceptPath)
	}
	if b.Kind != "conflict" {
		t.Errorf("expected kind 'conflict', got %q", b.Kind)
	}
	if b.Reason != "Conflicting requirements" {
		t.Errorf("expected reason 'Conflicting requirements', got %q", b.Reason)
	}
	if len(b.Involves) != 2 {
		t.Errorf("expected 2 involves entries, got %d", len(b.Involves))
	}
}

func TestCommitGate_ResolvedContradiction_NoBlocker(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeTestFile(t, k.DataRoot(), "conflicts/c1.md", `---
type: Contradiction
resolution_status: resolved
involves: [arch/concept-a, arch/concept-b]
contradiction_kind: conflict
reason: Was a problem
---
Body.
`)

	result, err := k.CommitGate([]okf.ConceptID{"arch/concept-a"})
	if err != nil {
		t.Fatalf("CommitGate: %v", err)
	}
	if !result.Pass {
		t.Errorf("expected Pass=true for resolved contradiction, blockers: %v", result.Blockers)
	}
}

// D273: a knowledge gap never blocks, whatever it involves; any other kind
// (or none) still does.
func TestCommitGate_GapKindsDoNotBlock(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	for _, kind := range []string{"open_question", "missing_context"} {
		writeTestFile(t, k.DataRoot(), "conflicts/"+kind+".md", "---\ntype: Contradiction\nresolution_status: open\ninvolves: [arch/concept-a]\ncontradiction_kind: "+kind+"\n---\nBody.\n")
	}
	result, err := k.CommitGate([]okf.ConceptID{"arch/concept-a"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pass {
		t.Fatalf("gap kinds must not block: %v", result.Blockers)
	}

	writeTestFile(t, k.DataRoot(), "conflicts/other.md", "---\ntype: Contradiction\nresolution_status: open\ninvolves: [arch/concept-a]\ncontradiction_kind: conflict\n---\nBody.\n")
	writeTestFile(t, k.DataRoot(), "conflicts/nokind.md", "---\ntype: Contradiction\nresolution_status: open\ninvolves: [arch/concept-a]\n---\nBody.\n")
	result, err = k.CommitGate([]okf.ConceptID{"arch/concept-a"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Pass || len(result.Blockers) != 2 {
		t.Fatalf("want 2 blockers, got pass=%v %v", result.Pass, result.Blockers)
	}
}

// #2185: the whole-KB gate blocks on every open non-gap contradiction, whatever
// it involves; a scope keeps those under its prefix.
func TestCommitGateKB_BlocksOnEveryOpenContradiction(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeTestFile(t, k.DataRoot(), "conflicts/c1.md", "---\ntype: Contradiction\nresolution_status: open\ninvolves: [arch/concept-a]\ncontradiction_kind: conflict\n---\nBody.\n")
	writeTestFile(t, k.DataRoot(), "conflicts/c2.md", "---\ntype: Contradiction\nresolution_status: open\ncontradiction_kind: open_question\n---\nA gap.\n")
	writeTestFile(t, k.DataRoot(), "other/c3.md", "---\ntype: Contradiction\nresolution_status: resolved\ninvolves: [arch/concept-a]\n---\nDone.\n")

	r, err := k.CommitGateKB("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Pass || len(r.Blockers) != 1 || r.Blockers[0].ConceptPath != "conflicts/c1.md" {
		t.Fatalf("whole KB: %+v", r)
	}
	if r, _ = k.CommitGateKB("other"); !r.Pass {
		t.Fatalf("scope other has no open contradiction: %+v", r)
	}
}

func TestIsOpenResolution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		v       any
		present bool
		want    bool
	}{
		{nil, false, true}, {nil, true, true}, {"", true, true}, {"open", true, true},
		{"resolved", true, false}, {"wontfix", true, false}, {"Open", true, false}, {3, true, false},
	} {
		if got := IsOpenResolution(tc.v, tc.present); got != tc.want {
			t.Errorf("IsOpenResolution(%v, %v) = %v, want %v", tc.v, tc.present, got, tc.want)
		}
	}
}

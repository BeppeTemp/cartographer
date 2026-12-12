package provisioning

import (
	"strings"
	"testing"
)

func TestMergeInstructionsParts(t *testing.T) {
	a := InstructionsParts{Provider: "claude", Shared: "S", Env: "env-c", CLI: "cli",
		Sections: []InstructionsSection{{Name: "kb-b", Text: "B"}, {Name: "kb-a", Text: "A"}}}
	b := InstructionsParts{Provider: "codex", Shared: "S", Env: "env-x", CLI: "cli",
		Sections: []InstructionsSection{{Name: "kb-a", Text: "A"}, {Name: "kb-c", Text: "C"}}}
	got := MergeInstructionsParts([]InstructionsParts{a, b})
	if names := got.Sections; len(names) != 3 || names[0].Name != "kb-b" || names[1].Name != "kb-a" || names[2].Name != "kb-c" {
		t.Errorf("sections = %v", names)
	}
	if got.CLI != "cli" {
		t.Errorf("equal per-client text kept once, got %q", got.CLI)
	}
	if !strings.Contains(got.Env, "For claude:\nenv-c") || !strings.Contains(got.Env, "For codex:\nenv-x") {
		t.Errorf("env not labelled by client: %q", got.Env)
	}
	if r := MergeInstructionsParts([]InstructionsParts{a}); r.Render() != a.Render() {
		t.Error("merging one block changes it")
	}
}

// The merge keeps the most restrictive sharer's choice (#2449).
func TestMergeInstructionsParts_MostRestrictive(t *testing.T) {
	open := InstructionsParts{Provider: "claude", Paths: "TABLE", Env: "names kb-x", CLI: "cli names kb-x",
		Sections: []InstructionsSection{{Name: "kb-a", Text: "A"}, {Name: "kb-x", Text: "X"}}}
	tight := InstructionsParts{Provider: "codex", Paths: "NO TABLE", Env: "env", Restricted: true, WithheldKBs: []string{"kb-x"},
		Sections: []InstructionsSection{{Name: "kb-a", Text: "A"}}}
	for _, order := range [][]InstructionsParts{{open, tight}, {tight, open}} {
		got := MergeInstructionsParts(order)
		if got.Paths != "NO TABLE" {
			t.Errorf("paths = %q, want the restricted sharer's", got.Paths)
		}
		for _, s := range got.Sections {
			if s.Name == "kb-x" {
				t.Error("a KB withheld by one sharer is in the merge")
			}
		}
		if strings.Contains(got.Env, "kb-x") {
			t.Errorf("env of an unrestricted sharer leaked: %q", got.Env)
		}
		if strings.Contains(got.CLI, "kb-x") {
			t.Errorf("cli sentence of an unrestricted sharer leaked: %q", got.CLI)
		}
	}
}

// AC-compact-reach-11 (merge half): two providers sharing one file write one
// text with the union of their reach names, a KB one of them binds is not in
// it, and a restricted sharer makes the block carry none.
func TestMergeInstructionsParts_Reach(t *testing.T) {
	a := InstructionsParts{Provider: "claude", Sections: []InstructionsSection{{Name: "kb-a", Text: "A"}}, Reach: []string{"kb-r1", "kb-r3"}}
	b := InstructionsParts{Provider: "codex", Sections: []InstructionsSection{{Name: "kb-a", Text: "A"}, {Name: "kb-r3", Text: "R3"}}, Reach: []string{"kb-r1", "kb-r2"}}
	got := MergeInstructionsParts([]InstructionsParts{b, a})
	if want := []string{"kb-r1", "kb-r2"}; strings.Join(got.Reach, ",") != strings.Join(want, ",") {
		t.Errorf("Reach = %v, want %v (union, a KB bound by a sharer is not reach)", got.Reach, want)
	}
	if again := MergeInstructionsParts([]InstructionsParts{a, b}); again.Render() != got.Render() {
		t.Error("the merged text depends on the order of the sharers")
	}
	if !strings.Contains(got.Render(), "2 KBs are readable here") {
		t.Errorf("the block lacks the line: %s", got.Render())
	}
	b.Restricted = true
	if r := MergeInstructionsParts([]InstructionsParts{a, b}); len(r.Reach) != 0 || strings.Contains(r.Render(), "KBs are readable here") {
		t.Errorf("a restricted block carries no reach line: %v", r.Reach)
	}
}

// The line follows the regions and the sentence of the cap, before the shared section.
func TestInstructionsPartsRender_ReachLinePlace(t *testing.T) {
	p := InstructionsParts{Provider: "claude", Shared: "SHARED", Sections: []InstructionsSection{{Name: "kb-a", Text: "A"}}, Reach: []string{"kb-r1"}}
	got := p.Render()
	i, j, k := strings.Index(got, "A"), strings.Index(got, "1 KB is readable here"), strings.Index(got, "SHARED")
	if !(i < j && j < k) {
		t.Errorf("order must be regions, reach line, shared (%d %d %d): %q", i, j, k, got)
	}
}

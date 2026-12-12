package provisioning_test

// The folder's override line (kb-reach): first in the managed block, client-owned
// text with a rewrite trigger of its own, alone when the block holds nothing else.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func applyWithOverride(t *testing.T, m contract.Manifest, base, line string, lock provisioning.Lock, roots ...map[string]string) (provisioning.AppliedResult, string) {
	t.Helper()
	o := provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lock, ExpandPlaceholders: true, FolderOverride: line,
	}
	if len(roots) > 0 {
		o.KBRoots = roots[0]
	}
	res, err := provisioning.Apply(m, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
	return res, string(data)
}

func overrideDrifts(m contract.Manifest, base, line string, lock provisioning.Lock, roots ...map[string]string) bool {
	o := provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, ExpandPlaceholders: true, FolderOverride: line,
	}
	if len(roots) > 0 {
		o.KBRoots = roots[0]
	}
	d := provisioning.ComputeDiffResolved(m, lock, o)
	return !d.InSync
}

// AC-kb-reach-31: the line is the first thing in the block, names what it is
// given, and counts in the block's measured size.
func TestFolderOverride_FirstInBlockAndMeasured(t *testing.T) {
	m := sharedKBs(t, 2, nil)
	line := provisioning.ExcludeOverrideLine([]string{"trade-kb", "shared-kb"})
	if !strings.Contains(line, "trade-kb, shared-kb") || !strings.HasPrefix(line, "Not available in this folder: ") {
		t.Fatalf("line wording: %q", line)
	}
	base := t.TempDir()
	_, plain := applyWithOverride(t, m, base, "", provisioning.Lock{})
	plainSize := provisioning.MeasureInstructionsBlock(filepath.Join(base, ".claude", "CLAUDE.md")).Bytes
	base2 := t.TempDir()
	_, with := applyWithOverride(t, m, base2, line, provisioning.Lock{})
	withSize := provisioning.MeasureInstructionsBlock(filepath.Join(base2, ".claude", "CLAUDE.md")).Bytes
	if strings.Contains(plain, "Not available in this folder") {
		t.Fatalf("no override, no line:\n%s", plain)
	}
	i, j := strings.Index(with, line), strings.Index(with, "cartographer:kb:kb-1")
	if i < 0 || j < 0 || i > j || strings.Count(with, line) != 1 {
		t.Fatalf("the line must come once, before the first KB region (%d, %d):\n%s", i, j, with)
	}
	if withSize < plainSize+len(line) {
		t.Errorf("the line is not in the measured size: %d vs %d", withSize, plainSize)
	}
	if provisioning.ExcludeOverrideLine(nil) != "" {
		t.Error("no KB, no line")
	}
}

// AC-kb-reach-32: the line goes when the option is removed, and a second apply
// writes nothing; status agrees at each step.
func TestFolderOverride_Convergence(t *testing.T) {
	m := sharedKBs(t, 2, nil)
	line := provisioning.ExcludeOverrideLine([]string{"trade-kb"})
	base := t.TempDir()
	r1, c1 := applyWithOverride(t, m, base, line, provisioning.Lock{})
	if !strings.Contains(c1, line) {
		t.Fatalf("setup:\n%s", c1)
	}
	if overrideDrifts(m, base, line, r1.NewLock) {
		t.Error("status reports drift right after the sync")
	}
	r2, c2 := applyWithOverride(t, m, base, line, r1.NewLock)
	if len(r2.Written) != 0 || c2 != c1 {
		t.Errorf("a second apply rewrote the block: %+v", r2.Written)
	}
	// Added to a block that had none: the hash moves, status says so, the block is rewritten.
	r0, _ := applyWithOverride(t, m, t.TempDir(), "", provisioning.Lock{})
	if !overrideDrifts(m, base, line, r0.NewLock) {
		t.Error("status must see an override added to a block without one")
	}
	r3, c3 := applyWithOverride(t, m, base, "", r1.NewLock)
	if strings.Contains(c3, "Not available in this folder") || len(r3.Written) == 0 {
		t.Errorf("the line must go with the option:\n%s", c3)
	}
	if overrideDrifts(m, base, "", r3.NewLock) {
		t.Error("status reports drift after the line went")
	}
}

// A block that holds nothing else is the line alone, goes when the line goes,
// and status sees both transitions.
func TestFolderOverride_AloneAndGone(t *testing.T) {
	var empty contract.Manifest
	line := provisioning.ExcludeOverrideLine([]string{"trade-kb"})
	base := t.TempDir()
	r1, c1 := applyWithOverride(t, empty, base, line, provisioning.Lock{})
	if !strings.Contains(c1, line) || strings.Contains(c1, "Operational instructions") || strings.Contains(c1, "Local paths") {
		t.Fatalf("the block is the line alone:\n%s", c1)
	}
	if overrideDrifts(empty, base, line, r1.NewLock) {
		t.Error("status reports drift on a converged override-only block")
	}
	r2, c2 := applyWithOverride(t, empty, base, line, r1.NewLock)
	if len(r2.Written) != 0 || c2 != c1 {
		t.Errorf("a second apply rewrote it: %+v", r2.Written)
	}
	if !overrideDrifts(empty, base, "", r1.NewLock) {
		t.Error("status must see a block that should go")
	}
	r3, c3 := applyWithOverride(t, empty, base, "", r1.NewLock)
	if strings.Contains(c3, "Not available") || r3.NewLock.PathsSectionHash != "" {
		t.Errorf("the block must go with the line:\n%s", c3)
	}
	if overrideDrifts(empty, base, "", r3.NewLock) {
		t.Error("status reports drift after the block went")
	}
}

// AC-kb-reach-41 (the merge half): the merged block carries the line only when
// every sharer has the same one.
func TestMergeInstructionsParts_OverrideAgreement(t *testing.T) {
	a := provisioning.InstructionsParts{Provider: "claude", Override: "line"}
	b := provisioning.InstructionsParts{Provider: "codex", Override: "line"}
	c := provisioning.InstructionsParts{Provider: "opencode"}
	d := provisioning.InstructionsParts{Provider: "kiro", Override: "other"}
	if provisioning.OverridesDiffer([]provisioning.InstructionsParts{a, b}) || provisioning.MergeInstructionsParts([]provisioning.InstructionsParts{a, b}).Override != "line" {
		t.Error("equal lines are carried")
	}
	for _, set := range [][]provisioning.InstructionsParts{{a, c}, {c, a}, {a, d}} {
		if !provisioning.OverridesDiffer(set) || provisioning.MergeInstructionsParts(set).Override != "" {
			t.Errorf("different lines are left out: %+v", set)
		}
	}
	if provisioning.OverridesDiffer([]provisioning.InstructionsParts{c, c}) {
		t.Error("no line anywhere is no disagreement")
	}
}

func skillsOnly(t *testing.T) (contract.Manifest, map[string]string) {
	t.Helper()
	root := makeKBWithArchives(t, map[string][]string{"entities": {"a.md"}})
	writeBriefSkill(t, root, "only-skill")
	m := buildSignedManifest(t, map[string]string{"kb-a": root})
	var keep []contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind != "instructions" {
			keep = append(keep, a)
		}
	}
	if len(keep) == 0 {
		t.Fatal("setup: no skill artifact")
	}
	return contract.MergeArtifacts(keep), map[string]string{"kb-a": root}
}

// AC-kb-reach-32 (status half): a folder with no instructions artifact, no held KB and no
// override line is in sync after a sync, and a second sync touches nothing, the user's
// own file included.
func TestFolderOverride_SkillsOnlyFolderStaysInSync(t *testing.T) {
	m, roots := skillsOnly(t)
	base := t.TempDir()
	user := filepath.Join(base, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r1, c1 := applyWithOverride(t, m, base, "", provisioning.Lock{}, roots)
	if r1.NewLock.PathsSectionHash != "" || c1 != "# mine\n" {
		t.Fatalf("no block, no hash: %q %q", r1.NewLock.PathsSectionHash, c1)
	}
	if overrideDrifts(m, base, "", r1.NewLock, roots) {
		t.Error("status reports drift on a skills-only folder")
	}
	st1, _ := os.Stat(user)
	r2, c2 := applyWithOverride(t, m, base, "", r1.NewLock, roots)
	st2, _ := os.Stat(user)
	if c2 != c1 || !st1.ModTime().Equal(st2.ModTime()) || len(r2.Pruned) != 0 {
		t.Errorf("a second sync touched the file: %q", c2)
	}
}

// A held KB's region survives a sync that carries no override line and none of its
// instructions artifact: the removal path never takes a block that still holds a region.
func TestFolderOverride_HeldRegionNeverRemoved(t *testing.T) {
	m := sharedKBs(t, 1, nil)
	base := t.TempDir()
	r1, c1 := applyWithOverride(t, m, base, "", provisioning.Lock{})
	if !strings.Contains(c1, "cartographer:kb:kb-1") {
		t.Fatalf("setup:\n%s", c1)
	}
	var held contract.Manifest
	res, err := provisioning.Apply(held, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: r1.NewLock, ExpandPlaceholders: true, HeldKBs: []string{"kb-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
	if !strings.Contains(string(data), "cartographer:kb:kb-1") {
		t.Errorf("a held KB lost its region:\n%s", data)
	}
	if overrideDrifts(held, base, "", res.NewLock) {
		t.Log("held projection reports drift; judged with the held set by the caller")
	}
}

package provisioning_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// test bundleFS with a single bundled skill.
func makeBundleFS(skillContent string) fstest.MapFS {
	return fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide KB creation\nversion: \"1.0\"\n---\n" + skillContent),
		},
	}
}

// --- ContentHashDir ---

func TestContentHashDir_Determinismo(t *testing.T) {
	fsys := fstest.MapFS{
		"skill/SKILL.md": &fstest.MapFile{Data: []byte("content")},
		"skill/extra.md": &fstest.MapFile{Data: []byte("extra")},
	}

	h1, err := contract.ContentHashDir(fsys, "skill")
	if err != nil {
		t.Fatalf("first hash: %v", err)
	}
	h2, err := contract.ContentHashDir(fsys, "skill")
	if err != nil {
		t.Fatalf("second hash: %v", err)
	}
	if h1 != h2 {
		t.Errorf("ContentHashDir not deterministic: %q != %q", h1, h2)
	}
}

func TestContentHashDir_CambioContenuto(t *testing.T) {
	fsys1 := fstest.MapFS{
		"skill/SKILL.md": &fstest.MapFile{Data: []byte("version-one")},
	}
	fsys2 := fstest.MapFS{
		"skill/SKILL.md": &fstest.MapFile{Data: []byte("version-two")},
	}

	h1, _ := contract.ContentHashDir(fsys1, "skill")
	h2, _ := contract.ContentHashDir(fsys2, "skill")
	if h1 == h2 {
		t.Error("ContentHashDir: different content must produce a different hash")
	}
}

func TestContentHashDir_OrdineFile(t *testing.T) {
	// File order must not affect the hash: same content → same hash.
	fsys1 := fstest.MapFS{
		"skill/a.md": &fstest.MapFile{Data: []byte("aaa")},
		"skill/b.md": &fstest.MapFile{Data: []byte("bbb")},
	}
	fsys2 := fstest.MapFS{
		"skill/b.md": &fstest.MapFile{Data: []byte("bbb")},
		"skill/a.md": &fstest.MapFile{Data: []byte("aaa")},
	}

	h1, _ := contract.ContentHashDir(fsys1, "skill")
	h2, _ := contract.ContentHashDir(fsys2, "skill")
	if h1 != h2 {
		t.Errorf("ContentHashDir: iteration order must not change the hash: %q != %q", h1, h2)
	}
}

// --- BuildManifest ---

func TestBuildManifest_BundledSkillInventory(t *testing.T) {
	m, err := contract.BuildManifest(skillbundle.FS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest bundled skills: %v", err)
	}

	found := make(map[string]bool)
	for _, artifact := range m.Artifacts {
		if artifact.Kind == "skill" && artifact.Source == "bundle" {
			found[artifact.Name] = true
		}
	}
	for _, name := range []string{"cartographer-ops", "cartographer-docs", "cartographer-kb-answer", "cartographer-kb-conflict-resolve", "cartographer-kb-correct", "cartographer-kb-create", "cartographer-kb-import", "cartographer-kb-ingest", "cartographer-kb-source-author", "cartographer-kb-ingest-plan", "cartographer-feedback", "cartographer-plugins"} {
		if !found[name] {
			t.Errorf("bundled skill %q missing from manifest", name)
		}
	}
}

func TestBuildManifest_RevisioneDeterministica(t *testing.T) {
	bundleFS := makeBundleFS("Body.")

	m1, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest 1: %v", err)
	}
	m2, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest 2: %v", err)
	}
	if m1.Revision == "" {
		t.Fatal("BuildManifest: empty revision")
	}
	if m1.Revision != m2.Revision {
		t.Errorf("BuildManifest: non-deterministic revision: %q != %q", m1.Revision, m2.Revision)
	}
}

func TestBuildManifest_TemplatesAreIgnored(t *testing.T) {
	root := t.TempDir()
	baseline, err := contract.BuildManifest(nil, map[string]string{"kb": root}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "templates", "note.md"), []byte("---\ntype: Note\ntitle: Note\n---\n# Note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	withTemplate, err := contract.BuildManifest(nil, map[string]string{"kb": root}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Revision != withTemplate.Revision {
		t.Fatalf("template changed manifest revision: %q != %q", baseline.Revision, withTemplate.Revision)
	}
	for _, artifact := range withTemplate.Artifacts {
		if artifact.Kind == "template" {
			t.Fatalf("template leaked into manifest: %+v", artifact)
		}
	}
}

func TestBuildManifest_CambioContenuto(t *testing.T) {
	bundleFS1 := makeBundleFS("Original body.")
	bundleFS2 := makeBundleFS("Modified body.")

	m1, _ := contract.BuildManifest(bundleFS1, nil, contract.BuildOptions{})
	m2, _ := contract.BuildManifest(bundleFS2, nil, contract.BuildOptions{})

	if m1.Revision == m2.Revision {
		t.Error("BuildManifest: different content must produce a different revision")
	}
}

func TestBuildManifest_SkillBundleBuiltIn(t *testing.T) {
	bundleFS := makeBundleFS("Body.")
	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if len(m.Artifacts) == 0 {
		t.Fatal("BuildManifest: no artifacts")
	}
	for _, a := range m.Artifacts {
		if a.Source == "bundle" && (!a.BuiltIn || a.Signed || a.Signature != nil) {
			t.Errorf("bundle skill %q must use built-in trust, got %+v", a.Name, a)
		}
	}
}

func TestBuildManifest_KBSkillUnsignedWithoutSigner(t *testing.T) {
	// Create a test KB with a skill.
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "my-skill")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: my-skill\ndescription: Test\n---\nBody.\n"), 0o644)

	m1, err := contract.BuildManifest(nil, map[string]string{"test-kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	for _, a := range m1.Artifacts {
		if a.Source == "kb:test-kb" && a.Signed {
			t.Errorf("KB skill %q without signer must have Signed:false", a.Name)
		}
	}
}

func TestBuildManifest_ExecutableSkillChangesHashAndApplyMode(t *testing.T) {
	if !execbit.Supported {
		t.Skip("the whole test is the effect of a chmod on the artifact hash; this filesystem carries no execute bit, so a chmod changes nothing to hash")
	}
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "run")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: run\ndescription: test\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(skillDir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m1, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var skillArtifact contract.Artifact
	for _, a := range m1.Artifacts {
		if a.Kind == "skill" {
			skillArtifact = a
		}
	}
	files, err := contract.ReadArtifactFiles(skillArtifact, nil, map[string]string{"kb": kbRoot})
	if err != nil {
		t.Fatal(err)
	}
	if !files[1].Executable {
		t.Fatal("script executable bit was not read")
	}
	base := t.TempDir()
	if _, err := provisioning.Apply(m1, provisioning.ApplyOptions{ApprovedMCP: approveAll(m1), KBRoots: map[string]string{"kb": kbRoot}, Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: provisioning.Lock{}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(base, ".claude", "skills", "run", "run.sh"))
	if err != nil || (execbit.Supported && info.Mode()&0o111 == 0) {
		t.Fatalf("materialized script mode = %v, %v", info.Mode(), err)
	}
	if err := os.Chmod(script, 0o644); err != nil {
		t.Fatal(err)
	}
	m2, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var skillArtifact2 contract.Artifact
	for _, a := range m2.Artifacts {
		if a.Kind == "skill" {
			skillArtifact2 = a
		}
	}
	if m1.Revision == m2.Revision || skillArtifact.ContentHash == skillArtifact2.ContentHash {
		t.Fatal("chmod must change manifest and artifact hash")
	}
}

func TestApply_CorrectsExecutableModeDriftWithoutDryRunMutation(t *testing.T) {
	m := contract.Manifest{
		Revision: "mode-drift",
		Artifacts: []contract.Artifact{{
			Kind:        "skill",
			Name:        "mode",
			Source:      "kb:test",
			ContentHash: "mode-hash",
			Signed:      true,
			Files: []contract.ArtifactFile{
				{Path: "SKILL.md", Content: []byte("---\nname: mode\ndescription: test\n---\n")},
				{Path: "run.sh", Content: []byte("#!/bin/sh\n"), Executable: true},
			},
		}},
	}
	base := t.TempDir()
	opts := provisioning.ApplyOptions{
		Provider:    configurator.ProviderClaudeCode,
		BaseDir:     base,
		Lock:        provisioning.Lock{},
		ApprovedMCP: approveAll(m),
	}
	first, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("initial Apply: %v", err)
	}
	script := filepath.Join(base, ".claude", "skills", "mode", "run.sh")
	if err := os.Chmod(script, 0o644); err != nil {
		t.Fatal(err)
	}

	opts.Lock = first.NewLock
	if _, err := provisioning.Apply(m, opts); err != nil {
		t.Fatalf("Apply correcting mode drift: %v", err)
	}
	info, err := os.Stat(script)
	if err != nil || (execbit.Supported && info.Mode()&0o111 == 0) {
		t.Fatalf("Apply did not restore executable mode: %v, %v", info.Mode(), err)
	}

	if err := os.Chmod(script, 0o644); err != nil {
		t.Fatal(err)
	}
	opts.DryRun = true
	if _, err := provisioning.Apply(m, opts); err != nil {
		t.Fatalf("dry-run Apply: %v", err)
	}
	info, err = os.Stat(script)
	if err != nil || info.Mode()&0o111 != 0 {
		t.Fatalf("dry-run changed executable mode: %v, %v", info.Mode(), err)
	}
}

func TestBuildManifest_DedupBundleVsKB(t *testing.T) {
	// skill_install case: the same "kb-create" skill exists both in the bundle and the KB.
	// The manifest must contain it ONLY once, with the KB taking precedence.
	bundleFS := makeBundleFS("Bundle body.")

	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "kb-create")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: kb-create\ndescription: KB version\n---\nKB body.\n"), 0o644)

	m, err := contract.BuildManifest(bundleFS, map[string]string{"mia-kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	var count int
	var chosen contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == "skill" && a.Name == "kb-create" {
			count++
			chosen = a
		}
	}
	if count != 1 {
		t.Fatalf("dedup: expected 1 kb-create artifact, got %d", count)
	}
	if chosen.Source != "kb:mia-kb" {
		t.Errorf("dedup: expected precedence for the KB, got source %q", chosen.Source)
	}

	// The revision must remain deterministic even with the collision.
	m2, _ := contract.BuildManifest(bundleFS, map[string]string{"mia-kb": kbRoot}, contract.BuildOptions{})
	if m.Revision != m2.Revision {
		t.Errorf("dedup: non-deterministic revision: %q != %q", m.Revision, m2.Revision)
	}
}

// --- ReadLock / WriteLock ---

func TestReadWriteLock_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "test.lock.json")

	lock := provisioning.Lock{
		AppliedRevision: "abc123",
		Provider:        "claude",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "deadbeef"},
		},
	}

	if err := provisioning.WriteLock(lockPath, lock); err != nil {
		t.Fatalf("WriteLock: %v", err)
	}

	got, err := provisioning.ReadLock(lockPath)
	if err != nil {
		t.Fatalf("ReadLock: %v", err)
	}
	if got.AppliedRevision != lock.AppliedRevision {
		t.Errorf("AppliedRevision: expected %q, got %q", lock.AppliedRevision, got.AppliedRevision)
	}
	if len(got.Managed) != 1 || got.Managed[0].Name != "kb-create" {
		t.Errorf("Managed: expected [kb-create], got %v", got.Managed)
	}
}

func TestReadLock_FileNonEsistente(t *testing.T) {
	lock, err := provisioning.ReadLock("/tmp/nonexistent-cartographer-test.lock.json")
	if err != nil {
		t.Fatalf("ReadLock on a non-existent file must return Lock{} without error: %v", err)
	}
	if lock.AppliedRevision != "" || len(lock.Managed) != 0 {
		t.Errorf("ReadLock on a non-existent file must return Lock{}: %+v", lock)
	}
}

// --- ComputeDiff ---

func TestComputeDiff_InSync(t *testing.T) {
	m := contract.Manifest{
		Revision: "rev1",
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "kb-create", Source: "bundle", ContentHash: "hash1", Signed: true},
		},
	}
	lock := provisioning.Lock{
		AppliedRevision: "rev1",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "hash1"},
		},
	}
	d := provisioning.ComputeDiff(m, lock)
	if !d.InSync {
		t.Error("ComputeDiff: expected InSync=true with identical revisions")
	}
	if len(d.Added) != 0 || len(d.Updated) != 0 || len(d.Removed) != 0 {
		t.Errorf("ComputeDiff InSync: expected no diff, got: %+v", d)
	}
}

func TestComputeDiff_Added(t *testing.T) {
	m := contract.Manifest{
		Revision: "rev2",
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "nuova-skill", Source: "bundle", ContentHash: "hashN", Signed: true},
		},
	}
	lock := provisioning.Lock{
		AppliedRevision: "rev1",
		Managed:         []provisioning.ManagedFile{},
	}
	d := provisioning.ComputeDiff(m, lock)
	if len(d.Added) != 1 || d.Added[0].Name != "nuova-skill" {
		t.Errorf("ComputeDiff Added: expected [nuova-skill], got: %v", d.Added)
	}
}

func TestComputeDiff_Updated(t *testing.T) {
	m := contract.Manifest{
		Revision: "rev2",
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "kb-create", Source: "bundle", ContentHash: "hash-nuovo", Signed: true},
		},
	}
	lock := provisioning.Lock{
		AppliedRevision: "rev1",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "hash-vecchio"},
		},
	}
	d := provisioning.ComputeDiff(m, lock)
	if len(d.Updated) != 1 || d.Updated[0].Name != "kb-create" {
		t.Errorf("ComputeDiff Updated: expected [kb-create], got: %v", d.Updated)
	}
}

// A renamed KB leaves the content hash alone, but the footer names the old
// source: the artifact must be Updated so sync rewrites the footer (#2479).
func TestComputeDiff_RenamedSourceIsUpdated(t *testing.T) {
	m := contract.Manifest{
		Revision: "rev1",
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "kb-create", Source: "kb:new-name", ContentHash: "hash1", Signed: true},
		},
	}
	lock := provisioning.Lock{
		AppliedRevision: "rev1",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "hash1", Source: "kb:old-name"},
		},
	}
	d := provisioning.ComputeDiff(m, lock)
	if len(d.Updated) != 1 || d.Updated[0].Name != "kb-create" {
		t.Errorf("ComputeDiff renamed source: expected Updated [kb-create], got: Updated=%v InSync=%v", d.Updated, d.InSync)
	}
	if d.InSync {
		t.Error("ComputeDiff renamed source: expected InSync=false")
	}
}

// A lock entry written before D170 records no source: it must stay InSync.
func TestComputeDiff_EmptyRecordedSourceIsInSync(t *testing.T) {
	m := contract.Manifest{
		Revision: "rev1",
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "kb-create", Source: "kb:new-name", ContentHash: "hash1", Signed: true},
		},
	}
	lock := provisioning.Lock{
		AppliedRevision: "rev1",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "hash1"},
		},
	}
	d := provisioning.ComputeDiff(m, lock)
	if len(d.Updated) != 0 || !d.InSync {
		t.Errorf("ComputeDiff empty recorded source: expected InSync with no Updated, got: Updated=%v InSync=%v", d.Updated, d.InSync)
	}
}

func TestComputeDiff_Removed(t *testing.T) {
	m := contract.Manifest{
		Revision:  "rev2",
		Artifacts: []contract.Artifact{},
	}
	lock := provisioning.Lock{
		AppliedRevision: "rev1",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "skill-vecchia", Path: ".claude/skills/skill-vecchia/SKILL.md", ContentHash: "hashV"},
		},
	}
	d := provisioning.ComputeDiff(m, lock)
	if len(d.Removed) != 1 || d.Removed[0].Name != "skill-vecchia" {
		t.Errorf("ComputeDiff Removed: expected [skill-vecchia], got: %v", d.Removed)
	}
}

// --- Apply ---

func TestApply_ScriveTrusted(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Body skill bundled.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		KBRoots:  nil,
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		DryRun:   false,
		Lock:     provisioning.Lock{},
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Verify SKILL.md was written.
	skillPath := filepath.Join(baseDir, ".claude", "skills", "kb-create", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("Apply: SKILL.md not found at %s: %v", skillPath, err)
	}

	// Verify the lock was written.
	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("Apply: lockfile not found at %s: %v", lockPath, err)
	}

	// Verify Written.
	if len(res.Written) == 0 {
		t.Error("Apply: Written empty, expected at least one file")
	}
	// Verify applied revision.
	if res.NewLock.AppliedRevision != m.Revision {
		t.Errorf("Apply: AppliedRevision %q != manifest %q", res.NewLock.AppliedRevision, m.Revision)
	}
}

// An unsigned KB skill is installed (D906): there is no trust switch to leave
// it waiting. An MCP descriptor is the one kind that still waits, signed or not
// (TestApply_MCP_UnsignedNeedsApproval, TestApply_MCP_SignedStillNeedsApproval).
func TestApply_InstallsNonSignedKBArtifact(t *testing.T) {
	baseDir := t.TempDir()

	// KB skill built without a signer → Signed:false.
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "kb-skill")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: kb-skill\ndescription: Test\n---\nBody.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"mia-kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		KBRoots:  map[string]string{"mia-kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		DryRun:   false,
		Lock:     provisioning.Lock{},
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if len(res.NeedsApproval) != 0 {
		t.Errorf("Apply: an unsigned KB skill needs no approval: %v", res.NeedsApproval)
	}
	if _, err := os.Stat(filepath.Join(baseDir, ".claude", "skills", "kb-skill", "SKILL.md")); err != nil {
		t.Errorf("Apply: the unsigned KB skill must be installed: %v", err)
	}
}

func TestApply_PruneObsoleto(t *testing.T) {
	baseDir := t.TempDir()

	// Create the "obsolete" file that was managed by the previous lock.
	obsoleteDir := filepath.Join(baseDir, ".claude", "skills", "skill-obsoleta")
	os.MkdirAll(obsoleteDir, 0o755)
	obsoleteFile := filepath.Join(obsoleteDir, "SKILL.md")
	os.WriteFile(obsoleteFile, []byte("obsolete"), 0o644)

	// Empty manifest (no skills) but a lock with the obsolete skill.
	m := contract.Manifest{
		Revision:  "rev-nuovo",
		Artifacts: []contract.Artifact{},
	}

	lock := provisioning.Lock{
		AppliedRevision: "rev-vecchio",
		Provider:        "claude",
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "skill-obsoleta", Path: ".claude/skills/skill-obsoleta/SKILL.md", ContentHash: "old"},
		},
	}

	opts := provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		DryRun:   false,
		Lock:     lock,
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply prune: %v", err)
	}

	// The obsolete file must have been removed.
	if _, err := os.Stat(obsoleteFile); !os.IsNotExist(err) {
		t.Errorf("Apply prune: obsolete file not removed: %v", err)
	}
	if len(res.Pruned) == 0 {
		t.Error("Apply prune: Pruned empty, expected the obsolete file")
	}
}

func TestApply_DryRun(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Body dry run.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		DryRun:   true,
		Lock:     provisioning.Lock{},
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply DryRun: %v", err)
	}

	// DryRun: no file written to disk.
	skillPath := filepath.Join(baseDir, ".claude", "skills", "kb-create", "SKILL.md")
	if _, err := os.Stat(skillPath); err == nil {
		t.Error("Apply DryRun: SKILL.md must not be written in DryRun")
	}
	// DryRun: lockfile not written.
	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	if _, err := os.Stat(lockPath); err == nil {
		t.Error("Apply DryRun: lockfile must not be written in DryRun")
	}
	// But Written must contain the paths that would have been written.
	if len(res.Written) == 0 {
		t.Error("Apply DryRun: Written must contain the expected paths")
	}
}

func TestApply_Idempotente(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Idempotent body.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		Lock:     provisioning.Lock{},
	}

	res1, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("first Apply: %v", err)
	}

	// Second Apply with the lock resulting from the first.
	opts.Lock = res1.NewLock
	res2, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("second Apply: %v", err)
	}

	// The second Apply must write nothing (already in sync).
	if len(res2.Written) != 0 {
		t.Errorf("second idempotent Apply: Written not empty: %v", res2.Written)
	}
	if len(res2.Pruned) != 0 {
		t.Errorf("second idempotent Apply: Pruned not empty: %v", res2.Pruned)
	}
}

func TestApply_OpenCode_Materializza(t *testing.T) {
	// Bundled skill (Signed:true) with Provider=opencode:
	// must be materialized in .config/opencode/skills/<name>/ and NOT in NeedsApproval.
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("OpenCode test body.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		KBRoots:  nil,
		Provider: configurator.ProviderOpenCode,
		BaseDir:  baseDir,
		DryRun:   false,
		Lock:     provisioning.Lock{},
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// No artifact must end up in NeedsApproval (the skill is signed=true).
	if len(res.NeedsApproval) != 0 {
		t.Errorf("Apply opencode: expected empty NeedsApproval, got: %v", res.NeedsApproval)
	}

	// SKILL.md must be written under .config/opencode/skills/<name>/.
	skillPath := filepath.Join(baseDir, ".config", "opencode", "skills", "kb-create", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("Apply opencode: SKILL.md not found at %s: %v", skillPath, err)
	}

	// Verify Written not empty and lockfile written.
	if len(res.Written) == 0 {
		t.Error("Apply opencode: Written empty, expected at least one file")
	}
	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("Apply opencode: lockfile not found: %v", err)
	}
}

func TestApply_Codex_Materializza(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Codex test body.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		KBRoots:  nil,
		Provider: configurator.ProviderCodex,
		BaseDir:  baseDir,
		DryRun:   false,
		Lock:     provisioning.Lock{},
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if len(res.NeedsApproval) != 0 {
		t.Errorf("Apply codex: expected empty NeedsApproval, got: %v", res.NeedsApproval)
	}

	skillPath := filepath.Join(baseDir, ".codex", "skills", "kb-create", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("Apply codex: SKILL.md not found at %s: %v", skillPath, err)
	}

	if len(res.Written) == 0 {
		t.Error("Apply codex: Written empty, expected at least one file")
	}
	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("Apply codex: lockfile not found: %v", err)
	}
}

func TestApply_Kiro_Materializza(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Kiro test body.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		KBRoots:  nil,
		Provider: configurator.ProviderKiro,
		BaseDir:  baseDir,
		DryRun:   false,
		Lock:     provisioning.Lock{},
	}

	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if len(res.NeedsApproval) != 0 {
		t.Errorf("Apply kiro: expected empty NeedsApproval, got: %v", res.NeedsApproval)
	}

	skillPath := filepath.Join(baseDir, ".kiro", "skills", "kb-create", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("Apply kiro: SKILL.md not found at %s: %v", skillPath, err)
	}

	if len(res.Written) == 0 {
		t.Error("Apply kiro: Written empty, expected at least one file")
	}
	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("Apply kiro: lockfile not found: %v", err)
	}
}

func TestApply_ScriveLockfile(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Lock test body.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS: bundleFS,
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		Lock:     provisioning.Lock{},
	}

	if _, err := provisioning.Apply(m, opts); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	data, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read lockfile: %v", err)
	}
	var lock provisioning.Lock
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatalf("parse lockfile: %v", err)
	}
	if lock.AppliedRevision != m.Revision {
		t.Errorf("lockfile: AppliedRevision %q != manifest %q", lock.AppliedRevision, m.Revision)
	}
	if lock.Provider != "claude" {
		t.Errorf("lockfile: Provider %q != claude", lock.Provider)
	}
}

// --- MergeArtifacts ---

func TestMergeArtifacts_DedupPrecedenzaKB(t *testing.T) {
	artifacts := []contract.Artifact{
		{Kind: "skill", Name: "kb-create", Source: "bundle", ContentHash: "hash-bundle", Signed: true},
		{Kind: "skill", Name: "kb-create", Source: "kb:homelab", ContentHash: "hash-kb", Signed: false},
	}
	m := contract.MergeArtifacts(artifacts)
	if len(m.Artifacts) != 1 {
		t.Fatalf("MergeArtifacts: expected 1 artifact after dedup, got %d", len(m.Artifacts))
	}
	if m.Artifacts[0].Source != "kb:homelab" {
		t.Errorf("MergeArtifacts: expected the KB to take precedence over the bundle, got source=%q", m.Artifacts[0].Source)
	}
}

func TestMergeArtifacts_RevisioneDeterministica(t *testing.T) {
	a := []contract.Artifact{
		{Kind: "skill", Name: "b", Source: "bundle", ContentHash: "hb"},
		{Kind: "skill", Name: "a", Source: "bundle", ContentHash: "ha"},
	}
	m1 := contract.MergeArtifacts(a)
	// Reversed input order → same revision (deterministic internal sorting).
	m2 := contract.MergeArtifacts([]contract.Artifact{a[1], a[0]})
	if m1.Revision != m2.Revision {
		t.Errorf("MergeArtifacts: revision not deterministic with respect to input order: %q != %q", m1.Revision, m2.Revision)
	}
}

// --- ReadArtifactFiles ---

func TestReadArtifactFiles_Bundle(t *testing.T) {
	bundleFS := makeBundleFS("Body for ReadArtifactFiles.")
	a := contract.Artifact{Kind: "skill", Name: "kb-create", Source: "bundle"}

	files, err := contract.ReadArtifactFiles(a, bundleFS, nil)
	if err != nil {
		t.Fatalf("ReadArtifactFiles: %v", err)
	}
	if len(files) != 1 || files[0].Path != "SKILL.md" {
		t.Fatalf("ReadArtifactFiles: expected 1 SKILL.md file, got %+v", files)
	}
	if !strings.Contains(string(files[0].Content), "Body for ReadArtifactFiles.") {
		t.Errorf("ReadArtifactFiles: unexpected content: %s", files[0].Content)
	}
}

func TestReadArtifactFiles_KB(t *testing.T) {
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "my-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: my-skill\ndescription: d\n---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := contract.Artifact{Kind: "skill", Name: "my-skill", Source: "kb:homelab"}
	files, err := contract.ReadArtifactFiles(a, nil, map[string]string{"homelab": kbRoot})
	if err != nil {
		t.Fatalf("ReadArtifactFiles: %v", err)
	}
	if len(files) != 1 || files[0].Path != "SKILL.md" {
		t.Fatalf("ReadArtifactFiles: expected 1 SKILL.md file, got %+v", files)
	}
}

// --- Apply with Artifact.Files (in-memory materialization, remote client) ---

func TestApply_ArtifactFiles_InMemory(t *testing.T) {
	baseDir := t.TempDir()
	a := contract.Artifact{
		Kind: "skill", Name: "remote-skill", Source: "kb:kb-a",
		ContentHash: "hash1", Signed: true,
		Files: []contract.ArtifactFile{
			{Path: "SKILL.md", Content: []byte("---\nname: remote-skill\n---\nBody.\n")},
		},
	}
	m := contract.MergeArtifacts([]contract.Artifact{a})

	opts := provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		Lock:     provisioning.Lock{},
	}
	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Written) != 2 {
		t.Fatalf("Apply: expected SKILL.md and SOURCE.env written, got %d", len(res.Written))
	}
	skillPath := filepath.Join(baseDir, ".claude", "skills", "remote-skill", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("Apply: SKILL.md not found at %s: %v", skillPath, err)
	}
	// A remote client has no local copy of the KB: SOURCE.env names it but
	// carries no root (D316).
	env, err := os.ReadFile(filepath.Join(baseDir, ".claude", "skills", "remote-skill", "SOURCE.env"))
	if err != nil {
		t.Fatalf("SOURCE.env: %v", err)
	}
	if !strings.Contains(string(env), "CARTOGRAPHER_KB_NAME=kb-a\n") || strings.Contains(string(env), "CARTOGRAPHER_KB_ROOT=") {
		t.Errorf("SOURCE.env = %q", env)
	}
}

// --- SOURCE.env (D316) ---

// sourceEnvApply materializes a local KB with one skill, applied through KBRoots the way a
// local deployment does.
func sourceEnvApply(t *testing.T, lock provisioning.Lock) (kbRoot, baseDir string, res provisioning.AppliedResult) {
	t.Helper()
	kbRoot = t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "my-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: my-skill\ndescription: d\n---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kbRoots := map[string]string{"kb-a": kbRoot}
	m, err := contract.BuildManifest(nil, kbRoots, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	baseDir = t.TempDir()
	res, err = provisioning.Apply(provisioning.FilterForProvider(m, configurator.ProviderClaudeCode), provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		KBRoots:  kbRoots,
		Lock:     lock,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return kbRoot, baseDir, res
}

func TestApply_SkillWritesSourceEnv(t *testing.T) {
	kbRoot, baseDir, _ := sourceEnvApply(t, provisioning.Lock{})
	env, err := os.ReadFile(filepath.Join(baseDir, ".claude", "skills", "my-skill", "SOURCE.env"))
	if err != nil {
		t.Fatalf("SOURCE.env not materialized: %v", err)
	}
	for _, want := range []string{"CARTOGRAPHER_KB_ROOT=" + kbRoot + "\n", "CARTOGRAPHER_KB_NAME=kb-a\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("SOURCE.env lacks %q:\n%s", want, env)
		}
	}
	// Never in the KB itself.
	if _, err := os.Stat(filepath.Join(kbRoot, "skills", "my-skill", "SOURCE.env")); !os.IsNotExist(err) {
		t.Errorf("SOURCE.env must not be written into the KB (err=%v)", err)
	}
}

func TestApply_SourceEnvTrackedInLock(t *testing.T) {
	_, _, res := sourceEnvApply(t, provisioning.Lock{})
	found := false
	for _, mf := range res.NewLock.Managed {
		if strings.HasSuffix(mf.Path, "my-skill/SOURCE.env") {
			found = true
		}
	}
	if !found {
		t.Errorf("SOURCE.env not in the lock's managed files: %+v", res.NewLock.Managed)
	}
}

// A dry run plans the generated SOURCE.env too: the real sync rewrites it, so
// reporting it as pruned would be a removal the real run never performs.
func TestApply_DryRunUpdatedSkillDoesNotPruneSourceEnv(t *testing.T) {
	kbRoot, baseDir, res := sourceEnvApply(t, provisioning.Lock{})
	if err := os.WriteFile(filepath.Join(kbRoot, "skills", "my-skill", "SKILL.md"), []byte("---\nname: my-skill\ndescription: d\n---\nChanged.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kbRoots := map[string]string{"kb-a": kbRoot}
	m, err := contract.BuildManifest(nil, kbRoots, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := provisioning.Apply(provisioning.FilterForProvider(m, configurator.ProviderClaudeCode), provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		KBRoots:  kbRoots,
		Lock:     res.NewLock,
		DryRun:   true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	for _, mf := range plan.Pruned {
		t.Errorf("dry run reports a prune the real run does not perform: %s", mf.Path)
	}
}

// dryRunPlan updates the skill of a sourceEnvApply KB and returns the manifest
// for it, so a test can plan the update and then run it for real.
func dryRunPlan(t *testing.T, kbRoot string, kbRoots map[string]string) contract.Manifest {
	t.Helper()
	if err := os.WriteFile(filepath.Join(kbRoot, "skills", "my-skill", "SKILL.md"), []byte("---\nname: my-skill\ndescription: d\n---\nChanged.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := contract.BuildManifest(nil, kbRoots, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return provisioning.FilterForProvider(m, configurator.ProviderClaudeCode)
}

func prunedPaths(res provisioning.AppliedResult) []string {
	var out []string
	for _, mf := range res.Pruned {
		out = append(out, mf.Path)
	}
	sort.Strings(out)
	return out
}

// A KB skill that ships its own SOURCE.env is refused by the real run, which
// then prunes what the lock owned; the plan must report the same prunes.
func TestApply_DryRunSourceEnvCollisionPlansTheRealPrunes(t *testing.T) {
	kbRoot, baseDir, res := sourceEnvApply(t, provisioning.Lock{})
	if err := os.WriteFile(filepath.Join(kbRoot, "skills", "my-skill", "SOURCE.env"), []byte("X=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kbRoots := map[string]string{"kb-a": kbRoot}
	m := dryRunPlan(t, kbRoot, kbRoots)
	opts := provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: baseDir, KBRoots: kbRoots, Lock: res.NewLock, SkipLockWrite: true}
	opts.DryRun = true
	plan, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	opts.DryRun = false
	applied, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, want := prunedPaths(plan), prunedPaths(applied); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("dry run prunes %v, the real run %v", got, want)
	}
}

// A skill whose files cannot be read is never pruned by the real run; the
// plan must not report its files as removed.
func TestApply_DryRunUnreadableSkillPrunesNothing(t *testing.T) {
	kbRoot, baseDir, res := sourceEnvApply(t, provisioning.Lock{})
	m := dryRunPlan(t, kbRoot, map[string]string{"kb-a": kbRoot})
	plan, err := provisioning.Apply(m, provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: baseDir, Lock: res.NewLock, DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if got := prunedPaths(plan); len(got) != 0 {
		t.Errorf("dry run prunes %v for a skill it cannot read", got)
	}
}

func TestDisconnect_SourceEnvRemoved(t *testing.T) {
	_, baseDir, res := sourceEnvApply(t, provisioning.Lock{})
	envPath := filepath.Join(baseDir, ".claude", "skills", "my-skill", "SOURCE.env")
	if _, err := os.Stat(envPath); err != nil {
		t.Fatal(err)
	}
	if _, err := provisioning.PruneManaged(res.NewLock.Managed, baseDir, false); err != nil {
		t.Fatalf("PruneManaged: %v", err)
	}
	if _, err := os.Stat(envPath); !os.IsNotExist(err) {
		t.Errorf("SOURCE.env survived the disconnect prune (err=%v)", err)
	}
}

func TestApply_SkillShippingSourceEnvIsRefused(t *testing.T) {
	baseDir := t.TempDir()
	a := contract.Artifact{
		Kind: "skill", Name: "clash", Source: "kb:kb-a", ContentHash: "h", Signed: true,
		Files: []contract.ArtifactFile{
			{Path: "SKILL.md", Content: []byte("---\nname: clash\n---\nBody.\n")},
			{Path: "SOURCE.env", Content: []byte("MINE=1\n")},
		},
	}
	res, err := provisioning.Apply(contract.MergeArtifacts([]contract.Artifact{a}), provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: baseDir, Lock: provisioning.Lock{},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Written) != 0 {
		t.Errorf("a skill shipping its own SOURCE.env must not be materialized: %+v", res.Written)
	}
	warned := false
	for _, w := range res.Warnings {
		warned = warned || strings.Contains(w, "SOURCE.env")
	}
	if !warned {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestApply_RifiutaPathTraversal(t *testing.T) {
	baseDir := t.TempDir()

	cases := []contract.Artifact{
		{Kind: "skill", Name: "evil", Source: "kb:x", ContentHash: "h1", Signed: true,
			Files: []contract.ArtifactFile{{Path: "../../escape.md", Content: []byte("x")}}},
		{Kind: "skill", Name: "evil", Source: "kb:x", ContentHash: "h2", Signed: true,
			Files: []contract.ArtifactFile{{Path: "/etc/escape.md", Content: []byte("x")}}},
		{Kind: "skill", Name: "../evil", Source: "kb:x", ContentHash: "h3", Signed: true,
			Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("x")}}},
	}
	for i, a := range cases {
		m := contract.MergeArtifacts([]contract.Artifact{a})
		opts := provisioning.ApplyOptions{
			Provider: configurator.ProviderClaudeCode,
			BaseDir:  baseDir,
			Lock:     provisioning.Lock{},
		}
		// The two path cases are fatal; a bad artifact name is a per-artifact
		// refusal (#1502). Either way nothing is written.
		res, err := provisioning.Apply(m, opts)
		if err == nil && (len(res.Refused) != 1 || len(res.Written) != 0) {
			t.Errorf("case %d: Apply should have rejected the artifact with the malicious path or name: refused=%v written=%v", i, res.Refused, res.Written)
		}
	}
	if _, err := os.Stat(filepath.Join(baseDir, "..", "escape.md")); err == nil {
		t.Fatal("file written outside baseDir")
	}
}

// --- SkipLockWrite ---

func TestApply_SkipLockWrite(t *testing.T) {
	baseDir := t.TempDir()
	bundleFS := makeBundleFS("Skip lock body.")

	m, err := contract.BuildManifest(bundleFS, nil, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	opts := provisioning.ApplyOptions{
		BundleFS:      bundleFS,
		Provider:      configurator.ProviderClaudeCode,
		BaseDir:       baseDir,
		Lock:          provisioning.Lock{},
		SkipLockWrite: true,
	}
	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.NewLock.AppliedRevision != m.Revision {
		t.Errorf("Apply: NewLock must still be computed even with SkipLockWrite")
	}

	lockPath := filepath.Join(baseDir, provisioning.LockFileName)
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("Apply: with SkipLockWrite the lockfile must not be written to disk, stat err=%v", err)
	}
}

// --- LockFile v2 (multi-provider) ---

func TestLockFile_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, provisioning.LockFileName)

	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{}}
	lf.SetProvider("claude", provisioning.Lock{
		AppliedRevision: "rev1",
		Managed:         []provisioning.ManagedFile{{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "h1"}},
	})
	lf.SetProvider("opencode", provisioning.Lock{AppliedRevision: "rev1"})

	if err := provisioning.WriteLockFile(path, lf); err != nil {
		t.Fatalf("WriteLockFile: %v", err)
	}

	loaded, err := provisioning.ReadLockFile(path)
	if err != nil {
		t.Fatalf("ReadLockFile: %v", err)
	}
	if len(loaded.Providers) != 2 {
		t.Fatalf("ReadLockFile: expected 2 providers, got %d", len(loaded.Providers))
	}
	claude := loaded.ForProvider("claude")
	if claude.AppliedRevision != "rev1" || len(claude.Managed) != 1 {
		t.Errorf("ReadLockFile: unexpected claude lock: %+v", claude)
	}
}

func TestReadLockFile_NotExist(t *testing.T) {
	path := filepath.Join(t.TempDir(), provisioning.LockFileName)
	lf, err := provisioning.ReadLockFile(path)
	if err != nil {
		t.Fatalf("ReadLockFile on a non-existent file must not error: %v", err)
	}
	if len(lf.Providers) != 0 {
		t.Errorf("ReadLockFile on a non-existent file: expected 0 providers, got %d", len(lf.Providers))
	}
}

func TestReadLockFile_MigrazioneV1(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, provisioning.LockFileName)

	// Write a v1 lockfile (legacy format, top-level "provider" field).
	v1 := provisioning.Lock{
		AppliedRevision: "rev-legacy",
		Provider:        "claude",
		Managed:         []provisioning.ManagedFile{{Kind: "skill", Name: "kb-create", Path: ".claude/skills/kb-create/SKILL.md", ContentHash: "h1"}},
	}
	if err := provisioning.WriteLock(path, v1); err != nil {
		t.Fatalf("WriteLock (v1): %v", err)
	}

	lf, err := provisioning.ReadLockFile(path)
	if err != nil {
		t.Fatalf("ReadLockFile: v1 migration failed: %v", err)
	}
	claude := lf.ForProvider("claude")
	if claude.AppliedRevision != "rev-legacy" {
		t.Errorf("ReadLockFile: v1 migration missing, AppliedRevision=%q", claude.AppliedRevision)
	}
	if len(claude.Managed) != 1 {
		t.Errorf("ReadLockFile: v1 migration did not preserve Managed: %+v", claude.Managed)
	}
}

// The reported incident: a client's skills directory was a symlink into an
// unrelated git checkout, and one sync modified 23 files there, each stamped
// with a provenance footer declaring a false origin (D148). The refusal must
// leave the target untouched, report the artifact, and not stop the rest of the
// pass.
func TestApply_RefusesSymlinkedSkillDirAndKeepsGoing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	m := contract.Manifest{
		Revision: "symlink",
		Artifacts: []contract.Artifact{
			{
				Kind: "skill", Name: "linked", Source: "kb:test", ContentHash: "h1", Signed: true,
				Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: linked\ndescription: test\n---\n")}},
			},
			{
				Kind: "skill", Name: "real", Source: "kb:test", ContentHash: "h2", Signed: true,
				Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: real\ndescription: test\n---\n")}},
			},
		},
	}
	base := t.TempDir()
	foreign := t.TempDir()
	// Stand in for the unrelated repository: the skill's own destination
	// directory is a link into it.
	skillsDir := filepath.Join(base, ".claude", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, filepath.Join(skillsDir, "linked")); err != nil {
		t.Fatal(err)
	}

	res, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveAll(m),
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  base,
		Lock:     provisioning.Lock{},
	})
	if err != nil {
		t.Fatalf("Apply must not fail the whole pass: %v", err)
	}

	// Nothing landed in the foreign directory.
	entries, err := os.ReadDir(foreign)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the write followed the symlink: %d entries in the target", len(entries))
	}

	if len(res.Refused) != 1 || res.Refused[0].Name != "linked" {
		t.Errorf("Refused = %+v, want exactly the linked skill", res.Refused)
	}
	var warned bool
	for _, w := range res.Warnings {
		if strings.Contains(w, "linked") && strings.Contains(w, "symlink") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("Warnings = %v, want one naming the refused skill and the symlink", res.Warnings)
	}

	// The sibling on a real path is installed, and the refused one is not
	// recorded as managed — so the next sync retries and reports again.
	if _, err := os.Stat(filepath.Join(skillsDir, "real", "SKILL.md")); err != nil {
		t.Errorf("the sibling skill was not installed: %v", err)
	}
	for _, w := range res.Written {
		if w.Name == "linked" {
			t.Errorf("a refused artifact must not be recorded as written: %+v", w)
		}
	}
	for _, e := range res.NewLock.Managed {
		if e.Name == "linked" {
			t.Errorf("a refused artifact must not enter the lockfile: %+v", e)
		}
	}
}

// --- D171: cross-KB collisions ---

func TestDetectCollisions(t *testing.T) {
	cases := []struct {
		name      string
		artifacts []contract.Artifact
		want      []provisioning.Collision
	}{
		{
			name: "no collision",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "alpha", Source: "kb:one"},
				{Kind: "skill", Name: "beta", Source: "kb:two"},
			},
		},
		{
			name: "kb versus bundle is a deliberate override, not a collision",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "alpha", Source: "bundle"},
				{Kind: "skill", Name: "alpha", Source: "kb:one"},
			},
		},
		{
			name: "the same bundled artifact repeated across per-KB pulls",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "alpha", Source: "bundle"},
				{Kind: "skill", Name: "alpha", Source: "bundle"},
			},
		},
		{
			name: "the same artifact twice from one KB",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "alpha", Source: "kb:one"},
				{Kind: "skill", Name: "alpha", Source: "kb:one"},
			},
		},
		{
			name: "two KBs claim one skill",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "alpha", Source: "kb:two"},
				{Kind: "skill", Name: "alpha", Source: "kb:one"},
			},
			want: []provisioning.Collision{{Kind: "skill", Name: "alpha", Sources: []string{"kb:one", "kb:two"}}},
		},
		{
			name: "collisions on several kinds are all reported, in order",
			artifacts: []contract.Artifact{
				{Kind: "hook", Name: "h", Source: "kb:one"},
				{Kind: "hook", Name: "h", Source: "kb:two"},
				{Kind: "agent", Name: "a", Source: "kb:one"},
				{Kind: "agent", Name: "a", Source: "kb:two"},
			},
			want: []provisioning.Collision{
				{Kind: "agent", Name: "a", Sources: []string{"kb:one", "kb:two"}},
				{Kind: "hook", Name: "h", Sources: []string{"kb:one", "kb:two"}},
			},
		},
		{
			name: "three KBs claim one name",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "alpha", Source: "kb:c"},
				{Kind: "skill", Name: "alpha", Source: "kb:a"},
				{Kind: "skill", Name: "alpha", Source: "kb:b"},
				{Kind: "skill", Name: "alpha", Source: "bundle"},
			},
			want: []provisioning.Collision{{Kind: "skill", Name: "alpha", Sources: []string{"kb:a", "kb:b", "kb:c"}}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := provisioning.DetectCollisions(tc.artifacts)
			if len(got) != len(tc.want) {
				t.Fatalf("DetectCollisions = %+v, want %+v", got, tc.want)
			}
			for i := range got {
				if got[i].Kind != tc.want[i].Kind || got[i].Name != tc.want[i].Name ||
					strings.Join(got[i].Sources, ",") != strings.Join(tc.want[i].Sources, ",") {
					t.Errorf("collision %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestMergeArtifactsStrict(t *testing.T) {
	clean := []contract.Artifact{
		{Kind: "skill", Name: "alpha", Source: "bundle", ContentHash: "h1"},
		{Kind: "skill", Name: "alpha", Source: "kb:one", ContentHash: "h2"},
	}
	m, err := provisioning.MergeArtifactsStrict(clean)
	if err != nil {
		t.Fatalf("MergeArtifactsStrict on a KB/bundle override: %v", err)
	}
	// The KB must still win: strictness targets KB↔KB only.
	if len(m.Artifacts) != 1 || m.Artifacts[0].Source != "kb:one" {
		t.Errorf("merged = %+v, want the single kb:one artifact", m.Artifacts)
	}
	if m.Revision != contract.MergeArtifacts(clean).Revision {
		t.Error("strict merge produced a different revision than the tolerant one")
	}

	colliding := []contract.Artifact{
		{Kind: "skill", Name: "alpha", Source: "kb:one", ContentHash: "h1"},
		{Kind: "skill", Name: "alpha", Source: "kb:two", ContentHash: "h2"},
	}
	if _, err := provisioning.MergeArtifactsStrict(colliding); err == nil {
		t.Fatal("MergeArtifactsStrict accepted a KB↔KB collision")
	} else {
		var ce *provisioning.CollisionError
		if !errors.As(err, &ce) {
			t.Fatalf("error = %T, want *CollisionError", err)
		}
		msg := ce.Error()
		for _, want := range []string{"skill/alpha", "kb:one", "kb:two", "rename"} {
			if !strings.Contains(msg, want) {
				t.Errorf("collision report missing %q:\n%s", want, msg)
			}
		}
	}
}

// --- D183: keyed session-global directives ---

func TestDetectDirectiveCollisions(t *testing.T) {
	cases := []struct {
		name      string
		artifacts []contract.Artifact
		wantKeys  []string // Key of each expected collision, in order
	}{
		{
			name: "no directives declared",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "Plain prose, no directive.\n"),
				instructionsArtifact("two", "More prose.\n"),
			},
		},
		{
			name: "same key, same value: no collision",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
			},
		},
		{
			name: "same key, different value: collision",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
			},
			wantKeys: []string{"timezone"},
		},
		{
			name: "different keys: no collision",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:language:it -->\n"),
			},
		},
		{
			name: "one KB silent on the key: no collision",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
				instructionsArtifact("two", "No directive here.\n"),
			},
		},
		{
			name: "several keys per KB, only the disagreement is reported",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n<!-- cartographer:directive:language:it -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC+2 -->\n<!-- cartographer:directive:language:en -->\n"),
			},
			wantKeys: []string{"language"},
		},
		{
			name: "three KBs, three values, one collision naming all three",
			artifacts: []contract.Artifact{
				instructionsArtifact("a", "<!-- cartographer:directive:env:staging -->\n"),
				instructionsArtifact("b", "<!-- cartographer:directive:env:prod -->\n"),
				instructionsArtifact("c", "<!-- cartographer:directive:env:dev -->\n"),
			},
			wantKeys: []string{"env"},
		},
		{
			name: "documenting the syntax mid-paragraph does not trigger it",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "See the marker syntax, `<!-- cartographer:directive:timezone:UTC+2 -->`, for details.\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
			},
		},
		{
			name: "documenting the syntax inside a fenced code block does not trigger it",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "Example:\n```\n<!-- cartographer:directive:timezone:UTC+2 -->\n```\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
			},
		},
		{
			name: "malformed marker: empty value is not recognised",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:timezone: -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
			},
		},
		{
			name: "malformed marker: extra colon in the value is not recognised",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer:directive:time:10:30 -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:time:UTC-5 -->\n"),
			},
		},
		{
			name: "a KB that opted out of the preamble may still declare a directive",
			artifacts: []contract.Artifact{
				instructionsArtifact("one", "<!-- cartographer: preamble: none -->\n<!-- cartographer:directive:timezone:UTC+2 -->\n"),
				instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
			},
			wantKeys: []string{"timezone"},
		},
		{
			name: "non-instructions artifacts are ignored even if their content matches",
			artifacts: []contract.Artifact{
				{Kind: "skill", Name: "one", Source: "kb:one", Files: []contract.ArtifactFile{
					{Path: "SKILL.md", Content: []byte("<!-- cartographer:directive:timezone:UTC+2 -->\n")},
				}},
				{Kind: "skill", Name: "two", Source: "kb:two", Files: []contract.ArtifactFile{
					{Path: "SKILL.md", Content: []byte("<!-- cartographer:directive:timezone:UTC-5 -->\n")},
				}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := provisioning.DetectDirectiveCollisions(tc.artifacts)
			if len(got) != len(tc.wantKeys) {
				t.Fatalf("DetectDirectiveCollisions = %+v, want keys %v", got, tc.wantKeys)
			}
			for i, wantKey := range tc.wantKeys {
				if got[i].Key != wantKey {
					t.Errorf("collision %d key = %q, want %q", i, got[i].Key, wantKey)
				}
				if len(got[i].Values) < 2 {
					t.Errorf("collision %d has %d values, want at least 2: %+v", i, len(got[i].Values), got[i])
				}
			}
		})
	}
}

// TestMergeArtifactsStrict_DirectiveCollision covers the acceptance path: a
// directive collision alone fails the merge with a *CollisionError naming the
// key, both values and both KBs, without a kind+name collision in the mix.
func TestMergeArtifactsStrict_DirectiveCollision(t *testing.T) {
	colliding := []contract.Artifact{
		instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
		instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
	}
	_, err := provisioning.MergeArtifactsStrict(colliding)
	if err == nil {
		t.Fatal("MergeArtifactsStrict accepted a directive collision")
	}
	var ce *provisioning.CollisionError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %T, want *CollisionError", err)
	}
	if len(ce.Collisions) != 0 {
		t.Errorf("unexpected structural collisions: %+v", ce.Collisions)
	}
	msg := ce.Error()
	for _, want := range []string{"timezone", "UTC+2", "UTC-5", "kb:one", "kb:two"} {
		if !strings.Contains(msg, want) {
			t.Errorf("collision report missing %q:\n%s", want, msg)
		}
	}

	// Agreeing on the value must still merge cleanly.
	agreeing := []contract.Artifact{
		instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
		instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
	}
	if _, err := provisioning.MergeArtifactsStrict(agreeing); err != nil {
		t.Fatalf("MergeArtifactsStrict on agreeing directives: %v", err)
	}
}

// TestMergeArtifactsStrict_BothCollisionKinds: a structural collision and a
// directive collision in the same merge are both reported in one error.
func TestMergeArtifactsStrict_BothCollisionKinds(t *testing.T) {
	artifacts := []contract.Artifact{
		{Kind: "skill", Name: "alpha", Source: "kb:one", ContentHash: "h1"},
		{Kind: "skill", Name: "alpha", Source: "kb:two", ContentHash: "h2"},
		instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n"),
		instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n"),
	}
	_, err := provisioning.MergeArtifactsStrict(artifacts)
	if err == nil {
		t.Fatal("MergeArtifactsStrict accepted a mixed collision")
	}
	var ce *provisioning.CollisionError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %T, want *CollisionError", err)
	}
	if len(ce.Collisions) != 1 || len(ce.Directives) != 1 {
		t.Fatalf("ce = %+v, want one of each kind", ce)
	}
	msg := ce.Error()
	for _, want := range []string{"skill/alpha", "timezone"} {
		if !strings.Contains(msg, want) {
			t.Errorf("mixed collision report missing %q:\n%s", want, msg)
		}
	}
}

// TestDetectDirectiveCollisions_ScopedToWhatItIsGiven demonstrates D183's
// provider scoping: DetectDirectiveCollisions (like DetectCollisions before
// it) only ever compares the artifacts it is handed. Two KBs bound to two
// different providers never appear in the same MergeArtifactsStrict call —
// cmd/cartographer/clientsync.go already narrows the candidate slice to one
// provider's bound KBs before calling it (D170/D171) — so they cannot
// collide on a directive either, without any extra plumbing here.
func TestDetectDirectiveCollisions_ScopedToWhatItIsGiven(t *testing.T) {
	one := instructionsArtifact("one", "<!-- cartographer:directive:timezone:UTC+2 -->\n")
	two := instructionsArtifact("two", "<!-- cartographer:directive:timezone:UTC-5 -->\n")

	// Provider A is bound only to "one": no other KB's directive is ever in
	// the slice it merges, so there is nothing to collide with.
	if got := provisioning.DetectDirectiveCollisions([]contract.Artifact{one}); len(got) != 0 {
		t.Errorf("provider bound only to kb:one reported a collision: %+v", got)
	}

	// Provider B is bound to both: the same two artifacts now collide.
	if got := provisioning.DetectDirectiveCollisions([]contract.Artifact{one, two}); len(got) != 1 {
		t.Errorf("provider bound to both KBs did not report the collision: %+v", got)
	}
}

// TestMergeArtifactsStaysTolerant: BuildManifest merges one KB plus the bundle,
// where a KB↔KB collision cannot arise, and must keep its existing behaviour.
func TestMergeArtifactsStaysTolerant(t *testing.T) {
	m := contract.MergeArtifacts([]contract.Artifact{
		{Kind: "skill", Name: "alpha", Source: "kb:two", ContentHash: "h2"},
		{Kind: "skill", Name: "alpha", Source: "kb:one", ContentHash: "h1"},
	})
	if len(m.Artifacts) != 1 {
		t.Fatalf("MergeArtifacts = %+v, want one artifact", m.Artifacts)
	}
	if m.Artifacts[0].Source != "kb:one" {
		t.Errorf("source = %q, want the alphabetically first kb:one", m.Artifacts[0].Source)
	}
}

// --- D170: per-provider projection ---

// TestSelectForSourcesKeepsBundleOverriddenElsewhere is the reason selection
// happens BEFORE the merge. kb-one overrides a bundled skill; a provider bound
// only to kb-two must receive the BUNDLED copy — filtering the merged manifest
// would leave it with nothing, because the merge already discarded the bundle.
func TestSelectForSourcesKeepsBundleOverriddenElsewhere(t *testing.T) {
	// What kb-two's own sync_pull returns: the server merged bundle+KB for
	// kb-two only, so the bundled copy is still there.
	kbTwoResponse := []contract.Artifact{
		{Kind: "skill", Name: "shared", Source: "bundle", ContentHash: "bundled"},
		{Kind: "skill", Name: "other", Source: "kb:two", ContentHash: "two"},
	}
	selected := provisioning.SelectForSources(kbTwoResponse, []string{"two"})
	m, err := provisioning.MergeArtifactsStrict(selected)
	if err != nil {
		t.Fatalf("MergeArtifactsStrict: %v", err)
	}
	var got string
	for _, a := range m.Artifacts {
		if a.Name == "shared" {
			got = a.Source
		}
	}
	if got != "bundle" {
		t.Errorf("shared came from %q, want the bundled copy", got)
	}
}

func TestSelectForSources(t *testing.T) {
	candidates := []contract.Artifact{
		{Kind: "skill", Name: "a", Source: "kb:one"},
		{Kind: "skill", Name: "b", Source: "kb:two"},
		{Kind: "skill", Name: "c", Source: "bundle"},
	}
	cases := []struct {
		name    string
		allowed []string
		want    int
	}{
		{"one KB plus the bundle", []string{"one"}, 2},
		{"both KBs plus the bundle", []string{"one", "two"}, 3},
		{"nil is no KBs, not a wildcard", nil, 1},
		{"an unknown KB selects only the bundle", []string{"three"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := provisioning.SelectForSources(candidates, tc.allowed); len(got) != tc.want {
				t.Errorf("SelectForSources(%v) = %+v, want %d artifacts", tc.allowed, got, tc.want)
			}
		})
	}
}

// TestFilterForProviderRecomputesRevision: without this, two providers holding
// different KB sets would sit at the same revision string, ComputeDiff.InSync
// would lie, and changing a binding would produce no drift at all.
func TestFilterForProviderRecomputesRevision(t *testing.T) {
	full := contract.MergeArtifacts([]contract.Artifact{
		{Kind: "skill", Name: "a", Source: "kb:one", ContentHash: "h1"},
		{Kind: "agent", Name: "b", Source: "kb:one", ContentHash: "h2"},
	})
	// crush supports skills but not agents (destinationMatrix), so its view is
	// a strict subset and must carry a different revision.
	crush := provisioning.FilterForProvider(full, configurator.ProviderCrush)
	claude := provisioning.FilterForProvider(full, configurator.ProviderClaudeCode)

	if crush.Revision == full.Revision {
		t.Error("a filtered manifest kept the unfiltered revision")
	}
	if claude.Revision != full.Revision {
		t.Errorf("claude receives every artifact, so its revision must equal the full one: %q vs %q", claude.Revision, full.Revision)
	}
	if crush.Revision == claude.Revision {
		t.Error("two providers with different views share a revision")
	}
}

// TestManagedFileRecordsSource: provenance in the lockfile is what lets status
// attribute a file to a KB and doctor spot one from a KB no longer bound.
func TestManagedFileRecordsSource(t *testing.T) {
	m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{{
		Kind: "skill", Name: "example", Source: "kb:homelab", ContentHash: "h",
		Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# example")}},
	}}}
	applied, err := provisioning.Apply(m, provisioning.ApplyOptions{ApprovedMCP: approveAll(m),
		Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), SkipLockWrite: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(applied.NewLock.Managed) == 0 {
		t.Fatal("nothing was managed")
	}
	for _, mf := range applied.NewLock.Managed {
		if mf.Source != "kb:homelab" {
			t.Errorf("ManagedFile %s Source = %q, want kb:homelab", mf.Path, mf.Source)
		}
	}
}

// --- one validator for both channels (D191) ---

// writeSkill materializes skills/<dir>/SKILL.md under kbRoot with the given
// frontmatter name.
func writeSkill(t *testing.T, kbRoot, dir, name string) {
	t.Helper()
	path := filepath.Join(kbRoot, "skills", dir)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: A skill.\n---\nBody.\n"
	if err := os.WriteFile(filepath.Join(path, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The concrete failure D191 fixes: skills/foo with `name: bar` used to reach
// the manifest registered as "bar" but hashed from "foo", so ReadArtifactFiles
// looked for skills/bar and could take sync_pull down for the entire KB. Now it
// is excluded, named, and the KB's other skills still ship.
func TestBuildManifest_InvalidSkillExcludedAndAttributed(t *testing.T) {
	kbRoot := t.TempDir()
	writeSkill(t, kbRoot, "foo", "bar")
	writeSkill(t, kbRoot, "good-one", "good-one")
	writeSkill(t, kbRoot, "good-two", "good-two")

	var diagnostics []string
	m, err := contract.BuildManifest(nil, map[string]string{"wiki": kbRoot}, contract.BuildOptions{
		SkillDiagnostic: func(msg string) { diagnostics = append(diagnostics, msg) },
	})
	if err != nil {
		t.Fatalf("one invalid skill must not fail the whole KB: %v", err)
	}

	var names []string
	for _, a := range m.Artifacts {
		if a.Kind == "skill" {
			names = append(names, a.Name)
		}
	}
	if strings.Join(names, ",") != "good-one,good-two" {
		t.Errorf("skills = %v; want the two valid ones only", names)
	}

	if len(m.Issues) != 1 {
		t.Fatalf("expected exactly one issue, got %v", m.Issues)
	}
	for _, want := range []string{"wiki", "foo", "name_directory_mismatch"} {
		if !strings.Contains(m.Issues[0], want) {
			t.Errorf("issue must name %q: %s", want, m.Issues[0])
		}
	}
	if len(diagnostics) != 1 || diagnostics[0] != m.Issues[0] {
		t.Errorf("the diagnostic and the recorded issue must be the same message: %v vs %v", diagnostics, m.Issues)
	}
}

// The two channels share one authority, so they must agree over the same cases.
func TestBuildManifest_AgreesWithTheMCPChannel(t *testing.T) {
	for _, tc := range []struct {
		dir, name string
		valid     bool
	}{
		{"query-rete", "query-rete", true},
		{"foo", "bar", false},
		{"Bad-Name", "Bad-Name", false},
		{"kbinfra--query-rete", "kbinfra--query-rete", false},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			kbRoot := t.TempDir()
			writeSkill(t, kbRoot, tc.dir, tc.name)
			m, err := contract.BuildManifest(nil, map[string]string{"wiki": kbRoot}, contract.BuildOptions{})
			if err != nil {
				t.Fatalf("BuildManifest: %v", err)
			}
			shipped := 0
			for _, a := range m.Artifacts {
				if a.Kind == "skill" {
					shipped++
				}
			}
			if tc.valid && shipped != 1 {
				t.Errorf("%s should ship, issues: %v", tc.dir, m.Issues)
			}
			if !tc.valid && shipped != 0 {
				t.Errorf("%s should be excluded, but reached the manifest", tc.dir)
			}
		})
	}
}

// The defect D212 fixes, on the git channel: a SKILL.md whose frontmatter is not
// valid YAML used to reach the manifest, be synced to every client, and be
// dropped there in silence. Now it is excluded and named, and the KB's other
// skills still ship — the same treatment D191 gave the name mismatch.
func TestBuildManifest_SkillWithUnparseableFrontmatterExcludedAndAttributed(t *testing.T) {
	kbRoot := t.TempDir()
	writeSkill(t, kbRoot, "good-one", "good-one")

	// A colon followed by a space in an unquoted plain scalar: what a human
	// writes, and a YAML syntax error.
	bad := filepath.Join(kbRoot, "skills", "broken")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: broken\ndescription: Sibling of the other skill: it does the rest\n---\nBody.\n"
	if err := os.WriteFile(filepath.Join(bad, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	var diagnostics []string
	m, err := contract.BuildManifest(nil, map[string]string{"wiki": kbRoot}, contract.BuildOptions{
		SkillDiagnostic: func(msg string) { diagnostics = append(diagnostics, msg) },
	})
	if err != nil {
		t.Fatalf("one unloadable skill must not fail the whole KB: %v", err)
	}

	var names []string
	for _, a := range m.Artifacts {
		if a.Kind == "skill" {
			names = append(names, a.Name)
		}
	}
	if strings.Join(names, ",") != "good-one" {
		t.Errorf("skills = %v; want the valid one only", names)
	}
	if len(m.Issues) != 1 {
		t.Fatalf("expected exactly one issue, got %v", m.Issues)
	}
	for _, want := range []string{"wiki", "broken", "frontmatter_invalid_yaml"} {
		if !strings.Contains(m.Issues[0], want) {
			t.Errorf("issue must name %q: %s", want, m.Issues[0])
		}
	}
	if len(diagnostics) != 1 || diagnostics[0] != m.Issues[0] {
		t.Errorf("the diagnostic and the recorded issue must be the same message: %v vs %v",
			diagnostics, m.Issues)
	}
}

func TestBuildManifest_CLISkillOnlyOnRequest(t *testing.T) {
	t.Parallel()
	has := func(m contract.Manifest) bool {
		for _, a := range m.Artifacts {
			if a.Name == contract.CLISkillName {
				return true
			}
		}
		return false
	}
	m, err := contract.BuildManifest(skillbundle.FS, nil, contract.BuildOptions{})
	if err != nil || has(m) {
		t.Fatalf("default manifest must omit the CLI skill (err=%v)", err)
	}
	m, err = contract.BuildManifest(skillbundle.FS, nil, contract.BuildOptions{IncludeCLISkill: true})
	if err != nil || !has(m) {
		t.Fatalf("IncludeCLISkill must list it (err=%v)", err)
	}
}

// A variants/ folder in a KB is just a folder: it builds no artifact and does
// not move the manifest revision.
func TestBuildManifest_VariantsFolderIsIgnored(t *testing.T) {
	root := t.TempDir()
	baseline, err := contract.BuildManifest(nil, map[string]string{"kb": root}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "variants"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "variants", "x.yaml"), []byte("name: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := contract.BuildManifest(nil, map[string]string{"kb": root}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Revision != baseline.Revision {
		t.Fatalf("variants/x.yaml moved the revision: %q != %q", m.Revision, baseline.Revision)
	}
	for _, a := range m.Artifacts {
		if a.Kind == "variant" {
			t.Fatalf("variant artifact built: %+v", a)
		}
	}
}

// A skill or hook whose file path is refused is refused by the real run, which
// keeps the lock entries of an installed copy; the dry run must plan the same:
// no write, no removal, the same refusal, warnings and carried lock (#2531).
func TestApply_DryRunRefusedFilePathPlansTheRealRefusal(t *testing.T) {
	for _, kind := range []string{"skill", "hook"} {
		main, mainContent := "SKILL.md", "# s"
		if kind == "hook" {
			main, mainContent = "hook.json", `{"event":"Stop","command":"x"}`
		}
		for _, installed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/installed=%v", kind, installed), func(t *testing.T) {
				baseDir := t.TempDir()
				manifest := func(extra string) contract.Manifest {
					files := []contract.ArtifactFile{{Path: main, Content: []byte(mainContent)}, {Path: extra, Content: []byte("x")}}
					return contract.Manifest{Artifacts: []contract.Artifact{{
						Kind: kind, Name: "s", Source: "kb:kb-a", ContentHash: provisioning.ContentHashFiles(files), Files: files,
					}}}
				}
				opts := provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: baseDir, SkipLockWrite: true, ApprovedMCP: approveAll(manifest("references/ok.md"))}
				if installed {
					first, err := provisioning.Apply(manifest("references/ok.md"), opts)
					if err != nil || len(first.NewLock.Managed) == 0 {
						t.Fatalf("first apply: %v %+v", err, first.NewLock)
					}
					opts.Lock = first.NewLock
				}
				refused := manifest("references/aux.md")
				opts.ApprovedMCP = approveAll(refused)
				opts.DryRun = true
				plan, err := provisioning.Apply(refused, opts)
				if err != nil {
					t.Fatalf("dry run: %v", err)
				}
				opts.DryRun = false
				applied, err := provisioning.Apply(refused, opts)
				if err != nil {
					t.Fatalf("Apply: %v", err)
				}
				if len(plan.Written) != 0 || len(prunedPaths(plan)) != 0 {
					t.Errorf("dry run writes %v prunes %v", plan.Written, prunedPaths(plan))
				}
				if len(applied.Written) != 0 || len(prunedPaths(applied)) != 0 || len(applied.Refused) != 1 {
					t.Errorf("real run: written %v pruned %v refused %v", applied.Written, prunedPaths(applied), applied.Refused)
				}
				if !reflect.DeepEqual(plan.Refused, applied.Refused) || !reflect.DeepEqual(plan.Warnings, applied.Warnings) || !reflect.DeepEqual(plan.NewLock.Managed, applied.NewLock.Managed) {
					t.Errorf("dry run and real run differ:\nrefused %v / %v\nwarnings %v / %v\nlock %v / %v",
						plan.Refused, applied.Refused, plan.Warnings, applied.Warnings, plan.NewLock.Managed, applied.NewLock.Managed)
				}
			})
		}
	}
}

// An invalid name is refused with Refused and RefusedInvalid both filled; in a
// dry run a refused file path does the same, so RefusedInvalid stays a subset
// of Refused (#2531).
func TestApply_RefusedInvalidIsASubsetOfRefused(t *testing.T) {
	mk := func(name string, files ...contract.ArtifactFile) contract.Artifact {
		return contract.Artifact{Kind: "skill", Name: name, Source: "kb:kb-a", ContentHash: provisioning.ContentHashFiles(files), Files: files}
	}
	skillMD := contract.ArtifactFile{Path: "SKILL.md", Content: []byte("# s")}
	m := contract.Manifest{Artifacts: []contract.Artifact{
		mk("a/b", skillMD),
		mk("badpath", skillMD, contract.ArtifactFile{Path: "references/aux.md", Content: []byte("x")}),
		mk("good", skillMD),
	}}
	for _, dry := range []bool{true, false} {
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), SkipLockWrite: true, DryRun: dry})
		if err != nil {
			t.Fatalf("dry=%v: %v", dry, err)
		}
		names := func(as []contract.Artifact) []string {
			var out []string
			for _, a := range as {
				out = append(out, a.Name)
			}
			sort.Strings(out)
			return out
		}
		want := []string{"a/b", "badpath"}
		if !slices.Equal(names(res.Refused), want) || !slices.Equal(names(res.RefusedInvalid), want) {
			t.Errorf("dry=%v: refused %v invalid %v, want both %v", dry, names(res.Refused), names(res.RefusedInvalid), want)
		}
	}
}

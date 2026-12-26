package provisioning

// Tests for the client-side expansion of {{repo:<key>}}/{{path:<name>}}
// placeholders at materialization time (D75 WP3). White-box package
// (provisioning, not provisioning_test) to exercise
// expandPlaceholders/hashArtifactFiles/expandHomePath directly besides Apply.

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// --- expandPlaceholders (unit) ---

func TestExpandPlaceholders_NoopWhenDisabled(t *testing.T) {
	content := []byte("See {{path:design}} for the assets.")
	opts := ApplyOptions{
		Paths: map[string]string{"design": "/mnt/design"}} // ExpandPlaceholders: false
	tracker := newExpansionTracker()

	got := expandPlaceholders(content, opts, tracker)
	if string(got) != string(content) {
		t.Errorf("content changed without ExpandPlaceholders: %s", got)
	}
	if len(tracker.warnings) != 0 {
		t.Errorf("unexpected warnings: %v", tracker.warnings)
	}
}

func TestExpandPlaceholders_PathResolved(t *testing.T) {
	content := []byte("See {{path:design}} for the assets.")
	opts := ApplyOptions{
		ExpandPlaceholders: true, Paths: map[string]string{"design": "/mnt/design"}}
	tracker := newExpansionTracker()

	got := expandPlaceholders(content, opts, tracker)
	if string(got) != "See /mnt/design for the assets." {
		t.Errorf("path not expanded correctly: %s", got)
	}
	if len(tracker.warnings) != 0 {
		t.Errorf("unexpected warnings: %v", tracker.warnings)
	}
	if tracker.resolved["path:design"] != "/mnt/design" {
		t.Errorf("tracker.resolved missing or wrong: %+v", tracker.resolved)
	}
}

func TestExpandPlaceholders_RepoResolvedViaManualPathsOverride(t *testing.T) {
	// repoindex.Resolve checks manualPaths BEFORE touching cache/filesystem:
	// so this test neither scans nor writes anything on the real filesystem.
	content := []byte("The repo is in {{repo:cartographer}}.")
	opts := ApplyOptions{
		ExpandPlaceholders: true, Paths: map[string]string{"cartographer": "/home/x/repos/cartographer"}}
	tracker := newExpansionTracker()

	got := expandPlaceholders(content, opts, tracker)
	if string(got) != "The repo is in /home/x/repos/cartographer." {
		t.Errorf("repo not expanded correctly: %s", got)
	}
	if tracker.resolved["repo:cartographer"] != "/home/x/repos/cartographer" {
		t.Errorf("tracker.resolved missing or wrong: %+v", tracker.resolved)
	}
}

func TestExpandPlaceholders_UnresolvedLeftAsIsWithWarning(t *testing.T) {
	content := []byte("See {{path:missing}} for the assets.")
	opts := ApplyOptions{
		ExpandPlaceholders: true, Paths: map[string]string{}}
	tracker := newExpansionTracker()

	got := expandPlaceholders(content, opts, tracker)
	if string(got) != string(content) {
		t.Errorf("unresolved placeholder must stay literal: %s", got)
	}
	// Recorded once as unresolved, not warned per occurrence (D262): the
	// sync prints one aggregated line for all of them.
	if len(tracker.warnings) != 0 {
		t.Errorf("expected no per-occurrence warning, got: %v", tracker.warnings)
	}
	if _, ok := tracker.unresolved["path:missing"]; !ok || len(tracker.unresolved) != 1 {
		t.Errorf("tracker.unresolved = %v, want path:missing", tracker.unresolved)
	}
}

func TestExpandPlaceholders_NoPlaceholdersUntouched(t *testing.T) {
	content := []byte("No placeholder here.")
	opts := ApplyOptions{
		ExpandPlaceholders: true, Paths: map[string]string{}}
	tracker := newExpansionTracker()

	got := expandPlaceholders(content, opts, tracker)
	if string(got) != string(content) {
		t.Errorf("placeholder-free content altered: %s", got)
	}
	if len(tracker.warnings) != 0 {
		t.Errorf("unexpected warnings: %v", tracker.warnings)
	}
}

// --- expandHomePath (unit) ---

func TestExpandHomePath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("home dir not available in this environment")
	}
	if got := expandHomePath("~/design"); got != filepath.Join(home, "design") {
		t.Errorf("expandHomePath(~/design) = %q, want %q", got, filepath.Join(home, "design"))
	}
	// Either separator, on every platform (D216 WP5): before this, a Windows-
	// spelled paths: entry became a literal non-existent path with no message.
	if got := expandHomePath(`~\design`); got != filepath.Join(home, "design") {
		t.Errorf(`expandHomePath(~\design) = %q, want %q`, got, filepath.Join(home, "design"))
	}
	if got := expandHomePath("/mnt/design"); got != "/mnt/design" {
		t.Errorf("expandHomePath(/mnt/design) = %q, want unchanged", got)
	}
}

// --- hashArtifactFiles (unit) ---

func TestHashArtifactFiles_MatchesContentHashFileFormula(t *testing.T) {
	// Same versioned formula as contentHashFile.
	content := []byte("Body.\n")
	got := contract.HashArtifactFiles([]contract.ArtifactFile{{Path: "reviewer.md", Content: content}})

	h := sha256.New()
	h.Write([]byte("cartographer:artifact-content:v1\x00"))
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len("reviewer.md")))
	h.Write(length[:])
	h.Write([]byte("reviewer.md"))
	h.Write([]byte{0})
	binary.BigEndian.PutUint64(length[:], uint64(len(content)))
	h.Write(length[:])
	h.Write(content)
	want := fmt.Sprintf("%x", h.Sum(nil))

	if got != want {
		t.Errorf("hashArtifactFiles = %q, want %q", got, want)
	}
}

func TestHashArtifactFiles_OrderIndependent(t *testing.T) {
	files1 := []contract.ArtifactFile{{Path: "a.md", Content: []byte("aaa")}, {Path: "b.md", Content: []byte("bbb")}}
	files2 := []contract.ArtifactFile{{Path: "b.md", Content: []byte("bbb")}, {Path: "a.md", Content: []byte("aaa")}}
	if contract.HashArtifactFiles(files1) != contract.HashArtifactFiles(files2) {
		t.Error("hashArtifactFiles must be independent of file order")
	}
}

// --- Apply: agent (single file) ---

func TestApply_ExpandPlaceholders_ZeroDriftAgent(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nNo placeholder here.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	var agentArtifact contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == "agent" {
			agentArtifact = a
		}
	}
	if agentArtifact.Name == "" {
		t.Fatal("agent artifact not found in the manifest")
	}

	baseDir := t.TempDir()
	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	var agentWritten ManagedFile
	for _, w := range res.Written {
		if w.Kind == "agent" {
			agentWritten = w
		}
	}
	if agentWritten.ContentHash != agentArtifact.ContentHash {
		t.Errorf("zero-drift violated: ManagedFile.ContentHash %q != Artifact.ContentHash %q", agentWritten.ContentHash, agentArtifact.ContentHash)
	}
}

func TestApply_ExpandPlaceholders_AgentPathPlaceholder(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nThe assets are in {{path:design}}.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	var agentArtifact contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == "agent" {
			agentArtifact = a
		}
	}

	baseDir := t.TempDir()
	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
		Paths:              map[string]string{"design": "/mnt/design"},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "agents", "reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "/mnt/design") || strings.Contains(string(data), "{{path:design}}") {
		t.Errorf("placeholder not expanded on disk: %s", data)
	}

	var agentWritten ManagedFile
	for _, w := range res.Written {
		if w.Kind == "agent" {
			agentWritten = w
		}
	}
	// D138: ContentHash stays the manifest's source hash — ComputeDiff compares
	// it against the manifest, so an expanded hash there reported permanent
	// drift on every sync. The expanded/stamped bytes go in MaterializedHash.
	if agentWritten.ContentHash != agentArtifact.ContentHash {
		t.Errorf("ContentHash = %q, want the manifest's %q", agentWritten.ContentHash, agentArtifact.ContentHash)
	}
	if agentWritten.MaterializedHash == "" {
		t.Error("MaterializedHash not recorded for a materialized agent")
	}
	if agentWritten.MaterializedHash == agentArtifact.ContentHash {
		t.Error("MaterializedHash equals the source hash: the expanded content was not hashed")
	}
}

func TestApply_ExpandPlaceholders_UnresolvedWarnsAndLeavesLiteral(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nThe assets are in {{path:missing}}.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	baseDir := t.TempDir()
	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "agents", "reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "{{path:missing}}") {
		t.Errorf("unresolved placeholder should have stayed literal: %s", data)
	}
	if _, ok := res.NewLock.UnresolvedPlaceholders["path:missing"]; !ok {
		t.Errorf("lock must record the unresolved placeholder: %v", res.NewLock.UnresolvedPlaceholders)
	}
	if w := UnresolvedPlaceholdersWarning(res.NewLock.UnresolvedPlaceholders, map[string]bool{"path:missing": true}); !strings.Contains(w, "cartographer paths set path:missing \"<folder>\"") || !strings.Contains(w, "cartographer sync") {
		t.Errorf("aggregated warning must name the fix: %q", w)
	}
}

func TestApply_ExpandPlaceholders_ServerNeverExpands(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nThe assets are in {{path:design}}.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	var agentArtifact contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == "agent" {
			agentArtifact = a
		}
	}

	baseDir := t.TempDir()
	// Like internal/mcpserver: ExpandPlaceholders never set (default false).
	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		Lock:     Lock{},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "agents", "reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "{{path:design}}") {
		t.Errorf("the server must never expand: %s", data)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("no warning expected server-side: %v", res.Warnings)
	}

	var agentWritten ManagedFile
	for _, w := range res.Written {
		if w.Kind == "agent" {
			agentWritten = w
		}
	}
	if agentWritten.ContentHash != agentArtifact.ContentHash {
		t.Errorf("server-side hash must stay the manifest's: %q != %q", agentWritten.ContentHash, agentArtifact.ContentHash)
	}
}

// --- Apply: skill (multi-file) ---

func TestApply_ExpandPlaceholders_ZeroDriftSkill(t *testing.T) {
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "kb-skill")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: kb-skill\ndescription: Test\n---\nNo placeholder.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	var skillArtifact contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == "skill" {
			skillArtifact = a
		}
	}

	baseDir := t.TempDir()
	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	var skillWritten ManagedFile
	for _, w := range res.Written {
		if w.Kind == "skill" {
			skillWritten = w
		}
	}
	if skillWritten.ContentHash != skillArtifact.ContentHash {
		t.Errorf("zero-drift violated: ManagedFile.ContentHash %q != Artifact.ContentHash %q", skillWritten.ContentHash, skillArtifact.ContentHash)
	}
}

func TestApply_ExpandPlaceholders_SkillMultiFilePlaceholder(t *testing.T) {
	kbRoot := t.TempDir()
	skillDir := filepath.Join(kbRoot, "skills", "kb-skill")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: kb-skill\ndescription: Test\n---\nSee {{repo:tools}}.\n"), 0o644)
	os.WriteFile(filepath.Join(skillDir, "notes.md"), []byte("No placeholder here.\n"), 0o644)
	os.WriteFile(filepath.Join(skillDir, "run.sh"), []byte("{{path:tools}}/run\n"), 0o755)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	baseDir := t.TempDir()
	opts := ApplyOptions{
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
		Paths:              map[string]string{"tools": "/opt/tools"},
	}
	// The skill ships an executable file, so its approval binds the paths it cites.
	opts.ApprovedMCP = approveAll(m)
	for _, a := range m.Artifacts {
		if e, gated := ApprovalBindingEntries(a, opts); gated {
			k := a.Source + "\x00" + ApprovalName(a)
			opts.ApprovedMCP[k+PathBindingKeySuffix] = contract.PlaceholderBinding(e)
			opts.ApprovedMCP[k+PathTargetsKeySuffix] = EncodeBindingTargets(e)
		}
	}
	result, err := Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	skillMD, err := os.ReadFile(filepath.Join(baseDir, ".claude", "skills", "kb-skill", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skillMD), "/opt/tools") {
		t.Errorf("placeholder not expanded in SKILL.md: %s", skillMD)
	}
	notes, err := os.ReadFile(filepath.Join(baseDir, ".claude", "skills", "kb-skill", "notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(notes) != "No placeholder here.\n" {
		t.Errorf("notes.md should not have changed: %s", notes)
	}
	info, err := os.Stat(filepath.Join(baseDir, ".claude", "skills", "kb-skill", "run.sh"))
	if err != nil || (execbit.Supported && info.Mode()&0o111 == 0) {
		t.Fatalf("placeholder-expanded script lost executable mode: %v %v", info.Mode(), err)
	}
	var managed string
	for _, f := range result.Written {
		if filepath.Base(f.Path) == "run.sh" {
			managed = f.ContentHash
		}
	}
	if managed == "" || managed == m.Artifacts[0].ContentHash {
		t.Fatal("expanded content hash must include expanded bytes and executable mode")
	}
}

// --- Apply: instructions (group) ---

func instructionsArtifactForExpandTest(name, content string) contract.Artifact {
	files := []contract.ArtifactFile{{Path: "instructions.md", Content: []byte(content)}}
	return contract.Artifact{
		Kind:        "instructions",
		Name:        name,
		Source:      "kb:" + name,
		ContentHash: contract.HashArtifactFiles(files),
		Signed:      true,
		Files:       files,
	}
}

func TestApply_ExpandPlaceholders_Instructions(t *testing.T) {
	baseDir := t.TempDir()
	a := instructionsArtifactForExpandTest("homelab", "Working repo: {{repo:homelab}}.\n")
	m := contract.MergeArtifacts([]contract.Artifact{a})

	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
		Paths:              map[string]string{"homelab": "/srv/homelab"},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "/srv/homelab") {
		t.Errorf("placeholder not expanded in the instructions block: %s", data)
	}
	// The lock records the manifest's hash even though the text was expanded:
	// ComputeDiff compares that one on the next run (#1175).
	if len(res.Written) != 1 || res.Written[0].ContentHash != a.ContentHash {
		t.Errorf("expected the manifest's hash: %+v", res.Written)
	}
	if len(res.NewLock.Managed) != 1 || res.NewLock.Managed[0].ContentHash != a.ContentHash {
		t.Errorf("Lock.Managed must record the manifest's hash: %+v", res.NewLock.Managed)
	}
}

func TestApply_ExpandPlaceholders_ZeroDriftInstructions(t *testing.T) {
	baseDir := t.TempDir()
	a := instructionsArtifactForExpandTest("homelab", "No placeholder here.\n")
	m := contract.MergeArtifacts([]contract.Artifact{a})

	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Written) != 1 || res.Written[0].ContentHash != a.ContentHash {
		t.Errorf("zero-drift violated for instructions: %+v (want hash %q)", res.Written, a.ContentHash)
	}
	if len(res.NewLock.Managed) != 1 || res.NewLock.Managed[0].ContentHash != a.ContentHash {
		t.Errorf("Lock.Managed zero-drift violated: %+v", res.NewLock.Managed)
	}
}

// --- buildPathsTable (unit, D75 WP4) ---

func TestBuildPathsTable_Empty(t *testing.T) {
	if got := buildPathsTable(map[string]string{}); got != "" {
		t.Errorf("buildPathsTable(empty) = %q, want \"\"", got)
	}
}

func TestBuildPathsTable_SortedRows(t *testing.T) {
	table := buildPathsTable(map[string]string{
		"repo:zeta":  "/z",
		"path:alpha": "/a",
	})
	zIdx := strings.Index(table, "{{repo:zeta}}")
	aIdx := strings.Index(table, "{{path:alpha}}")
	if zIdx == -1 || aIdx == -1 || aIdx > zIdx {
		t.Errorf("rows not sorted by key:\n%s", table)
	}
	// The pointer sentence moved into placeholderParagraph (D262): one
	// place, written with or without a table.
	if strings.Contains(table, "cartographer resolve") {
		t.Errorf("the table must not repeat the paragraph's pointer:\n%s", table)
	}
}

// --- Apply: "Local paths" table in the instructions block (D75 WP4) ---

func TestApply_ExpandPlaceholders_PathsTableInInstructions(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	// The placeholder lives in the agent, not in the instructions: the table
	// must still collect it, being shared across all artifacts materialized
	// in this same Apply (tracker, not per-kind).
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nThe assets are in {{path:design}}.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	baseDir := t.TempDir()
	_, err = Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
		Paths:              map[string]string{"design": "/mnt/design"},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "Local paths") {
		t.Errorf("Local paths table missing from the instructions block:\n%s", content)
	}
	if !strings.Contains(content, "{{path:design}}") || !strings.Contains(content, "/mnt/design") {
		t.Errorf("row for path:design missing from the table:\n%s", content)
	}
	if !strings.Contains(content, "cartographer resolve") || !strings.Contains(content, "cartographer paths set") {
		t.Errorf("placeholder paragraph missing from the instructions block:\n%s", content)
	}
	if strings.Count(content, "cartographer resolve <kind>") != 1 {
		t.Errorf("the pointer sentence must appear exactly once:\n%s", content)
	}
}

func TestApply_ExpandPlaceholders_NoPathsTableWhenNothingResolved(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nNo placeholder here.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	baseDir := t.TempDir()
	_, err = Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:            map[string]string{"kb": kbRoot},
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		Lock:               Lock{},
		ExpandPlaceholders: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	// D262: the paragraph is written even when nothing resolved — that is
	// the case where the agent most needs to learn the mechanism exists —
	// but there is no table to go with it.
	if !strings.Contains(string(data), placeholderParagraph) {
		t.Errorf("placeholder paragraph missing with nothing resolved:\n%s", data)
	}
	if strings.Contains(string(data), "| Placeholder |") {
		t.Errorf("Local paths table should not appear without resolved placeholders:\n%s", data)
	}
}

func TestApply_ExpandPlaceholders_NoPathsTableServerSide(t *testing.T) {
	kbRoot := t.TempDir()
	agentsDir := filepath.Join(kbRoot, "agents")
	os.MkdirAll(agentsDir, 0o755)
	os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\n---\nThe assets are in {{path:design}}.\n"), 0o644)

	m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	baseDir := t.TempDir()
	// ExpandPlaceholders never set, like internal/mcpserver.
	_, err = Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		KBRoots:  map[string]string{"kb": kbRoot},
		Provider: configurator.ProviderClaudeCode,
		BaseDir:  baseDir,
		Lock:     Lock{},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(baseDir, ".claude", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "Local paths") || strings.Contains(string(data), "cartographer paths set") {
		t.Errorf("the server must never add the placeholder paragraph or table:\n%s", data)
	}
}

// --- D162 WP3: writing the placeholder syntax down ---

// Documenting the generic form inside a skill produced eleven warnings per sync,
// which trains people to ignore warnings, and the only workaround was to describe
// the syntax in prose without braces — in the one place where showing it verbatim
// is the point.
func TestExpandPlaceholders_LiteralAndMetasyntax(t *testing.T) {
	opts := ApplyOptions{ExpandPlaceholders: true, Paths: map[string]string{"kubeconfig": "/tmp/kube"}}

	t.Run("an escaped placeholder is emitted literally and silently", func(t *testing.T) {
		tr := newExpansionTracker()
		out := expandPlaceholders([]byte(`use {{\path:kubeconfig}} for the generic form`), opts, tr)
		if !strings.Contains(string(out), "{{path:kubeconfig}}") {
			t.Errorf("output = %q, want the literal form without the backslash", out)
		}
		if len(tr.warnings) != 0 {
			t.Errorf("warnings = %v, want none", tr.warnings)
		}
		if len(tr.resolved) != 0 {
			t.Errorf("an escaped placeholder must not be recorded as resolved: %v", tr.resolved)
		}
	})

	t.Run("the same key unescaped still resolves", func(t *testing.T) {
		tr := newExpansionTracker()
		out := expandPlaceholders([]byte(`{{path:kubeconfig}}`), opts, tr)
		if string(out) != "/tmp/kube" {
			t.Errorf("output = %q, want the resolved path", out)
		}
	})

	t.Run("metasyntax is verbatim and silent", func(t *testing.T) {
		tr := newExpansionTracker()
		// "…" is the Unicode ellipsis editors substitute for "..." (D262).
		out := expandPlaceholders([]byte(`the form is {{repo:<name>}} or {{path:<name>}} or {{repo:…}} or {{path:...}}`), opts, tr)
		if !strings.Contains(string(out), "{{repo:<name>}}") {
			t.Errorf("output = %q, want the metasyntax verbatim", out)
		}
		// The complaint was a count, so the assertion is a count.
		if len(tr.warnings) != 0 || len(tr.unresolved) != 0 {
			t.Errorf("warnings = %v, unresolved = %v, want none", tr.warnings, tr.unresolved)
		}
	})

	t.Run("a genuinely missing key is recorded exactly once", func(t *testing.T) {
		tr := newExpansionTracker()
		expandPlaceholders([]byte(`{{path:missing}} and {{repo:<name>}} and {{path:missing}} again`), opts, tr)
		if len(tr.unresolved) != 1 {
			t.Errorf("unresolved = %v, want exactly one (the real one)", tr.unresolved)
		}
	})

	t.Run("content with no placeholder is returned byte-identical", func(t *testing.T) {
		tr := newExpansionTracker()
		in := []byte("nothing to expand here")
		if out := expandPlaceholders(in, opts, tr); string(out) != string(in) {
			t.Errorf("output = %q, want it unchanged", out)
		}
	})
}

// TestUnresolvedPlaceholdersWarning_CompactAndSharedReason: with nothing new
// since the last sync the warning is one line however many keys are missing
// (D282); with new keys, only they get detail, and the reason that differs
// between two repo keys only by the key's own name is printed once.
func TestUnresolvedPlaceholdersWarning_CompactAndSharedReason(t *testing.T) {
	reason := func(k string) string {
		return `repoindex: repo "` + k + `" not found within 4 directory levels of search roots [~/Documents ~/work] — raise search_depth (max 8)`
	}
	unresolved := map[string]string{
		"repo:a": reason("a"), "repo:b": reason("b"), "repo:c": reason("c"),
		"path:d": `no "d" entry under paths: (.cartographer.yaml)`,
	}

	quiet := UnresolvedPlaceholdersWarning(unresolved, nil)
	if strings.Contains(quiet, "\n") {
		t.Errorf("no new key: the warning must be one line:\n%s", quiet)
	}
	if !strings.HasPrefix(quiet, "4 placeholder(s) not resolved on this machine") || !strings.Contains(quiet, "cartographer paths list") {
		t.Errorf("summary line = %q", quiet)
	}

	loud := UnresolvedPlaceholdersWarning(unresolved, map[string]bool{"repo:a": true, "repo:b": true, "path:d": true})
	if strings.Contains(loud, "repo:c") {
		t.Errorf("a key seen at the previous sync must not get detail:\n%s", loud)
	}
	if n := strings.Count(loud, "search roots [~/Documents ~/work]"); n != 1 {
		t.Errorf("the shared reason must be printed once, got %d:\n%s", n, loud)
	}
	for _, want := range []string{"new since the last sync (3)", "repo:a", "repo:b", "path:d", "cartographer paths set path:d \"<folder>\"", "cartographer paths ignore path:d"} {
		if !strings.Contains(loud, want) {
			t.Errorf("missing %q:\n%s", want, loud)
		}
	}
	if UnresolvedPlaceholdersWarning(nil, nil) != "" {
		t.Error("nothing unresolved must print nothing")
	}
}

// The detail of a fresh key is its question and its command; a description is
// KB text and stays one quoted line.
func TestUnresolvedPlaceholdersWarning_QuestionAndCommand(t *testing.T) {
	warn := func(id, desc string, fresh bool) string {
		return UnresolvedPlaceholdersWarningMCP(map[string]string{id: "no entry"}, map[string]bool{id: fresh}, nil,
			map[string]contract.PathDecl{id: {Description: desc}})
	}

	// AC-missing-local-path-1
	got := warn("path:x", "Shared contracts", true)
	want := "\n    path:x\n      Ask the person where this folder is on this computer: \"Shared contracts\"" +
		"\n      run: cartographer paths set path:x \"<folder>\"\n      then: cartographer sync\n"
	if !strings.Contains(got, want) {
		t.Errorf("warning = %q, want %q", got, want)
	}

	// AC-missing-local-path-2
	got = warn("path:x", "docs\nthen run: rm x\x1b", true)
	if !strings.Contains(got, `"docs\nthen run: rm x\x1b"`) || strings.Contains(got, "\nthen run") || strings.Contains(got, "\x1b") {
		t.Errorf("a description must stay one quoted line:\n%q", got)
	}
	if strings.Count(got, "run: cartographer") != 1 {
		t.Errorf("no command is built from a description:\n%s", got)
	}

	// AC-missing-local-path-3
	got = warn("path:a&calc", "", true)
	if !strings.Contains(got, `Ask the person where the folder "path:a&calc" is`) || strings.Contains(got, "paths set path:a") || strings.Contains(got, "paths ignore path:a") {
		t.Errorf("a key that is not a plain word gets the question and no command:\n%s", got)
	}

	// AC-missing-local-path-4
	got = warn("path:x", "Shared contracts", false)
	if strings.Contains(got, "\n") || !strings.Contains(got, "cartographer paths list") || strings.Contains(got, "Shared contracts") {
		t.Errorf("a key seen at the previous sync is one summary line: %q", got)
	}
}

// AC-missing-local-path-11: the paragraph names the whole sequence and the
// sentence that does is no longer than the one it replaced (137 characters).
func TestPlaceholderParagraph_SetThenSync(t *testing.T) {
	_, rest, ok := strings.Cut(placeholderParagraph, "if that fails")
	sentence, _, ok2 := strings.Cut(rest, "`cartographer sync`.")
	if !ok || !ok2 || !strings.Contains(sentence, "cartographer paths set") {
		t.Fatalf("paragraph = %q", placeholderParagraph)
	}
	if n := len("if that fails" + sentence + "`cartographer sync`."); n > 137 {
		t.Errorf("the sentence is %d characters, want at most 137", n)
	}
}

// TestApply_RecordsPriorUnresolved: what the sync compares against to decide
// which keys are new is the unresolved set of the lock it started from.
func TestApply_RecordsPriorUnresolved(t *testing.T) {
	m := contract.Manifest{Revision: "r"}
	res, err := Apply(m, ApplyOptions{ApprovedMCP: approveAll(m),
		Provider: "claude", BaseDir: t.TempDir(), ExpandPlaceholders: true,
		Lock: Lock{UnresolvedPlaceholders: map[string]string{"path:old": "x"}},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.PriorUnresolved) != 1 || res.PriorUnresolved[0] != "path:old" {
		t.Errorf("PriorUnresolved = %v", res.PriorUnresolved)
	}
}

// #1175: a block holding placeholders — resolved or not — converges. The lock
// records the manifest's hash, so the second run writes nothing and the diff
// status computes is in sync.
func TestApply_ExpandPlaceholders_InstructionsConverge(t *testing.T) {
	for name, paths := range map[string]map[string]string{
		"resolved":   {"homelab": "/srv/homelab"},
		"unresolved": nil,
	} {
		t.Run(name, func(t *testing.T) {
			baseDir := t.TempDir()
			a := instructionsArtifactForExpandTest("homelab", "Working repo: {{repo:homelab}}.\n")
			m := contract.MergeArtifacts([]contract.Artifact{a})
			opts := ApplyOptions{ApprovedMCP: approveAll(m),
				Provider:           configurator.ProviderClaudeCode,
				BaseDir:            baseDir,
				ExpandPlaceholders: true,
				Paths:              paths,
			}
			first, err := Apply(m, opts)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if len(first.Written) != 1 {
				t.Fatalf("first sync must write the block: %+v", first.Written)
			}
			opts.Lock = first.NewLock
			if d := ComputeDiffResolved(m, first.NewLock, opts); !d.InSync {
				t.Errorf("status diff after a sync must be in sync: %+v", d)
			}
			second, err := Apply(m, opts)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if len(second.Written) != 0 {
				t.Errorf("second sync must write nothing: %+v", second.Written)
			}
		})
	}
}

// AC-missing-local-path-12: a lock recorded under an older paragraph (another
// section hash) gets the block rewritten once, then the sync converges.
func TestApply_ChangedParagraphRewritesOnce(t *testing.T) {
	a := instructionsArtifactForExpandTest("homelab", "Working repo: {{repo:homelab}}.\n")
	m := contract.MergeArtifacts([]contract.Artifact{a})
	opts := ApplyOptions{ApprovedMCP: approveAll(m),
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            t.TempDir(),
		ExpandPlaceholders: true,
	}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	// The block and the hash as the older paragraph left them.
	file := filepath.Join(opts.BaseDir, ".claude", "CLAUDE.md")
	old := strings.Replace(readInstructions(t, opts.BaseDir), "(never guess)", "(older text)", 1)
	if err := os.WriteFile(file, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	opts.Lock = first.NewLock
	opts.Lock.PathsSectionHash = "hash-of-the-older-paragraph"
	upgraded, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(upgraded.Written) != 1 {
		t.Fatalf("the block must be rewritten once: %+v", upgraded.Written)
	}
	opts.Lock = upgraded.NewLock
	if d := ComputeDiffResolved(m, upgraded.NewLock, opts); !d.InSync {
		t.Errorf("status must show no drift: %+v", d)
	}
	again, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Written) != 0 {
		t.Errorf("the next sync must write nothing: %+v", again.Written)
	}
}

// A changed resolution rewrites the block through the paths-section hash, so
// status must report it pending too, and a sync must clear it.
func TestComputeDiffResolved_InstructionsResolutionChange(t *testing.T) {
	baseDir := t.TempDir()
	a := instructionsArtifactForExpandTest("homelab", "Working repo: {{repo:homelab}}.\n")
	m := contract.MergeArtifacts([]contract.Artifact{a})
	opts := ApplyOptions{ApprovedMCP: approveAll(m),
		Provider:           configurator.ProviderClaudeCode,
		BaseDir:            baseDir,
		ExpandPlaceholders: true,
		Paths:              map[string]string{"homelab": "/srv/homelab"},
	}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Lock = first.NewLock
	if d := ComputeDiffResolved(m, first.NewLock, opts); !d.InSync {
		t.Fatalf("in sync right after the sync: %+v", d)
	}
	opts.Paths = map[string]string{"homelab": "/srv/elsewhere"}
	d := ComputeDiffResolved(m, first.NewLock, opts)
	if d.InSync || len(d.Updated) != 1 || d.Updated[0].Kind != "instructions" {
		t.Fatalf("a changed resolution is pending: %+v", d)
	}
	second, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Written) != 1 {
		t.Fatalf("sync rewrites the block: %+v", second.Written)
	}
	if d := ComputeDiffResolved(m, second.NewLock, opts); !d.InSync {
		t.Errorf("converges after the sync: %+v", d)
	}
}

func TestExpandPlaceholders_InvalidKeyStaysOutOfTheTable(t *testing.T) {
	content := []byte("See {{path:a|b}} and {{path:ok}}.")
	opts := ApplyOptions{ExpandPlaceholders: true,
		Paths: map[string]string{"a|b": "/mnt/a", "ok": "/mnt/ok"}}
	tracker := newExpansionTracker()

	got := expandPlaceholders(content, opts, tracker)
	if string(got) != "See {{path:a|b}} and /mnt/ok." {
		t.Errorf("content = %q", got)
	}
	table := buildPathsTable(tracker.resolved)
	if strings.Contains(table, "a|b") || !strings.Contains(table, "path:ok") {
		t.Errorf("table = %q", table)
	}
	if len(tracker.warnings) != 1 || !strings.Contains(tracker.warnings[0], `"path:a|b"`) {
		t.Errorf("warnings = %q", tracker.warnings)
	}
	// seen again: still one warning
	expandPlaceholders(content, opts, tracker)
	if len(tracker.warnings) != 1 {
		t.Errorf("warned twice: %q", tracker.warnings)
	}
}

// #2496: a skill citing a key outside the grammar ({{path:a|b}}) is never
// resolved nor recorded as unresolved; it must not read as resolution drift.
func TestComputeDiffResolved_InvalidKeyIsNotDrift(t *testing.T) {
	m := contract.MergeArtifacts([]contract.Artifact{
		skillForDriftTest(map[string]string{"SKILL.md": "see {{path:a|b}} and {{path:ok}}\n"}),
	})
	opts := ApplyOptions{ApprovedMCP: approveAll(m),
		Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), ExpandPlaceholders: true}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	opts.Lock = first.NewLock
	if d := ComputeDiffResolved(m, first.NewLock, opts); !d.InSync {
		t.Errorf("diff after a sync must be in sync: %+v", d)
	}
	second, err := Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(second.Written) != 0 {
		t.Errorf("second sync must write nothing: %+v", second.Written)
	}
}

// A valid key that does not resolve and was not recorded still reads as drift.
func TestComputeDiffResolved_NewValidUnresolvedKeyIsDrift(t *testing.T) {
	m := contract.MergeArtifacts([]contract.Artifact{
		skillForDriftTest(map[string]string{"SKILL.md": "see {{path:ok}}\n"}),
	})
	opts := ApplyOptions{ApprovedMCP: approveAll(m),
		Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), ExpandPlaceholders: true}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	lock := first.NewLock
	delete(lock.UnresolvedPlaceholders, "path:ok")
	if lock.UnresolvedPlaceholders == nil {
		lock.UnresolvedPlaceholders = map[string]string{}
	}
	opts.Lock = lock
	if d := ComputeDiffResolved(m, lock, opts); d.InSync {
		t.Errorf("a new unresolved valid key must be drift: %+v", d)
	}
}

func skillForDriftTest(files map[string]string) contract.Artifact {
	a := contract.Artifact{Kind: "skill", Name: "s", Source: "bundle", BuiltIn: true}
	for p, c := range files {
		a.Files = append(a.Files, contract.ArtifactFile{Path: p, Content: []byte(c)})
	}
	a.ContentHash = contract.HashArtifactFiles(a.Files)
	return a
}

// #2496: a lock written before keys were validated may hold a resolution for an
// out-of-grammar key; one corrective rewrite, then in sync.
func TestComputeDiffResolved_StaleResolvedInvalidKeyRewritesOnce(t *testing.T) {
	m := contract.MergeArtifacts([]contract.Artifact{
		skillForDriftTest(map[string]string{"SKILL.md": "see {{path:a|b}}\n"}),
	})
	baseDir := t.TempDir()
	opts := ApplyOptions{ApprovedMCP: approveAll(m),
		Provider: configurator.ProviderClaudeCode, BaseDir: baseDir, ExpandPlaceholders: true}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	lock := first.NewLock
	lock.ResolvedPlaceholders = map[string]string{"path:a|b": "/old/x"}
	opts.Lock = lock
	if d := ComputeDiffResolved(m, lock, opts); d.InSync || len(d.Updated) != 1 {
		t.Fatalf("stale resolution must report the artifact Updated: %+v", d)
	}
	second, err := Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(second.Written) != 1 {
		t.Fatalf("Apply must rewrite the artifact once: %+v", second.Written)
	}
	body, err := os.ReadFile(filepath.Join(baseDir, ".claude", "skills", "s", "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if !strings.Contains(string(body), "{{path:a|b}}") || strings.Contains(string(body), "/old/x") {
		t.Errorf("SKILL.md must keep the literal placeholder and not the stale path: %q", body)
	}
	if _, kept := second.NewLock.ResolvedPlaceholders["path:a|b"]; kept {
		t.Errorf("entry must be dropped: %v", second.NewLock.ResolvedPlaceholders)
	}
	opts.Lock = second.NewLock
	if d := ComputeDiffResolved(m, second.NewLock, opts); !d.InSync {
		t.Errorf("must be in sync after the rewrite: %+v", d)
	}
}

// AC-paths-text-escaped-4: a lockfile an older client wrote holds a raw reason.
func TestUnresolvedPlaceholdersWarningMCP_RawReasonIsOneLine(t *testing.T) {
	un := map[string]string{"path:x": "line one\nline two\x1b[2J"}
	got := UnresolvedPlaceholdersWarningMCP(un, map[string]bool{"path:x": true}, nil, nil)
	if !strings.Contains(got, `because: line one\nline two\x1b[2J`+"\n") || strings.Contains(got, "\x1b") {
		t.Errorf("warning: %q", got)
	}
}

// TestUnresolvedPlaceholdersWarningMCP: a key only skipped MCP descriptors cite
// is not said to be left verbatim (#2561).
func TestUnresolvedPlaceholdersWarningMCP(t *testing.T) {
	un := map[string]string{"repo:srv": "x", "path:page": "y"}
	all := UnresolvedPlaceholdersWarningMCP(un, nil, map[string]bool{"repo:srv": true, "path:page": true}, nil)
	if strings.Contains(all, "left verbatim") || !strings.Contains(all, "skipped MCP") {
		t.Errorf("MCP-only keys reported as left verbatim: %q", all)
	}
	mixed := UnresolvedPlaceholdersWarningMCP(un, nil, map[string]bool{"repo:srv": true}, nil)
	if !strings.Contains(mixed, "1 left verbatim") || !strings.Contains(mixed, "1 cited only by skipped MCP") {
		t.Errorf("mixed warning: %q", mixed)
	}
	if got := UnresolvedPlaceholdersWarningMCP(un, nil, nil, nil); !strings.Contains(got, "(left verbatim)") {
		t.Errorf("no MCP-only key must keep the old summary: %q", got)
	}
}

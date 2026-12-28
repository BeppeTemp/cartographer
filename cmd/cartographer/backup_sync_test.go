package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// syncExample applies kbSkillManifest's skill, with body, to claude's global
// projection and returns the summary sync prints.
func syncExample(t *testing.T, dir, body string, dryRun bool) string {
	t.Helper()
	m := kbSkillManifest()
	m.Artifacts[0].ContentHash = "hash-" + body
	m.Artifacts[0].Files[0].Content = []byte(body)
	results, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", dryRun, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	var out bytes.Buffer
	printApplySummary(&out, dir, results, dryRun, nil)
	return out.String()
}

// editedExample installs the skill and edits it by hand.
func editedExample(t *testing.T) (dir, file, copyDir string) {
	t.Helper()
	dir = t.TempDir()
	syncExample(t, dir, "# one", false)
	file = filepath.Join(dir, ".claude", "skills", "example", "SKILL.md")
	if err := os.WriteFile(file, []byte("# mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, file, filepath.Join(dir, provisioning.BackupDirName, "claude", "global", "skill", "example")
}

// AC-backup-before-restore-9
func TestSync_RestoreLinePrintsTheCopy(t *testing.T) {
	dir, _, copyDir := editedExample(t)
	out := syncExample(t, dir, "# one", false)
	want := "restored skill/example from the server (local changes discarded); a copy of them is in " + copyDir + "\n"
	if !strings.Contains(out, want) || strings.Contains(out, "kept a copy") {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if _, err := os.Stat(filepath.Join(copyDir, "ORIGIN.txt")); err != nil {
		t.Error(err)
	}
}

// AC-backup-before-restore-9
func TestSync_UpdateOverEditPrintsKept(t *testing.T) {
	dir, _, copyDir := editedExample(t)
	out := syncExample(t, dir, "# two", false)
	want := "kept a copy of your edits to skill/example in " + copyDir + " before replacing them\n"
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

// AC-backup-before-restore-9
func TestSync_DryRunSaysWouldKeep(t *testing.T) {
	dir, file, _ := editedExample(t)
	out := syncExample(t, dir, "# one", true)
	if !strings.Contains(out, "would keep a copy of your edits to skill/example\n") {
		t.Errorf("output lacks the would keep line:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, provisioning.BackupDirName)); !os.IsNotExist(err) {
		t.Errorf("a dry run made the backup folder: %v", err)
	}
	if data, _ := os.ReadFile(file); string(data) != "# mine" {
		t.Errorf("a dry run rewrote the skill: %q", data)
	}
}

// AC-client-rc-fixes-3: an agent file replaced by a symlink prints the refusal
// only.
func TestSync_RefusedAgentPrintsTheRefusalOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	dir := t.TempDir()
	run := func(body string) string {
		t.Helper()
		m := contract.Manifest{Revision: body, Artifacts: []contract.Artifact{{Kind: "agent", Name: "helper", Source: "kb:homelab", ContentHash: body,
			Files: []contract.ArtifactFile{{Path: "helper.md", Content: []byte("---\nname: helper\ndescription: d\n---\n" + body)}}}}}
		results, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", false, false, portabilityOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		printApplySummary(&out, dir, results, false, nil)
		return out.String()
	}
	run("one")
	file := filepath.Join(dir, ".claude", "agents", "helper.md")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere.md"), file); err != nil {
		t.Fatal(err)
	}
	out := run("two")
	if !strings.Contains(out, "refused") || strings.Contains(out, "replaced") || strings.Contains(out, "replacing") {
		t.Errorf("want the refusal only:\n%s", out)
	}
}

// AC-backup-before-restore-10: a caller cannot forget the folder for a
// projection, and a workspace's copy stays outside the repository.
func TestMaterialize_SetsBackupDirForEveryProjection(t *testing.T) {
	dir, ws := t.TempDir(), t.TempDir()
	projections := append(globalProjections([]string{"claude"}, dir),
		syncProjection{Provider: "claude", BaseDir: ws, Workspace: ws, Scope: contract.ScopeProject})
	manifests := map[string]contract.Manifest{}
	for _, p := range projections {
		manifests[projectionKey(p)] = kbSkillManifest()
	}
	run := func() {
		t.Helper()
		if _, err := materializeForProviders(manifests, projections, dir, "", false, false, portabilityOptions{}, nil); err != nil {
			t.Fatalf("materializeForProviders: %v", err)
		}
	}
	run()
	for _, base := range []string{dir, ws} {
		if err := os.WriteFile(filepath.Join(base, ".claude", "skills", "example", "SKILL.md"), []byte("# mine"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run()
	for _, scope := range []string{"global", "ws-*"} {
		found, err := filepath.Glob(filepath.Join(dir, provisioning.BackupDirName, "claude", scope, "skill", "example", "files", "SKILL.md"))
		if err != nil || len(found) != 1 {
			t.Errorf("copy of the %s projection: %v %v", scope, found, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, provisioning.BackupDirName)); !os.IsNotExist(err) {
		t.Errorf("a backup folder in the workspace: %v", err)
	}
}

// A link in the backup folder is not reported as a link at the destination.
func TestSync_BackupRefusalIsNotASymlinkDestination(t *testing.T) {
	a := contract.Artifact{Kind: "skill", Name: "example"}
	w := "skill/example not installed: " + provisioning.ErrBackupFailed.Error() + ": symlink"
	if refusedForSymlink(a, []string{w}) {
		t.Errorf("%q read as a symlinked destination", w)
	}
}

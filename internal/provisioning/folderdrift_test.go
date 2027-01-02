package provisioning

// FolderDrift judges the folders besides today's that the lockfile's rows name:
// the rows of a moved artifact name two of them, and an edit left in the older
// one comes back as a finding instead of going with the prune
// (AC-no-lost-data-9). A folder that cannot be read at all is an error the next
// run retries (#2218), not an edit.

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// movedSkillRows is the shape a lock carries after a sync moved a skill out of
// the folder an older release used (keepBeforeRemoval appends the rows of the
// folder the artifact left after the rows of the folder it moved to): the row
// in today's destination first, the row in the older folder after it. Both
// files hold the installed content and each row records the hash of it.
func movedSkillRows(t *testing.T, base string) (lock Lock, rows []ManagedFile, todayRel, oldRel string) {
	t.Helper()
	provider := configurator.ProviderOpenCode
	todayRel = contract.DestDirScoped("skill", "runbooks", provider, contract.ScopeGlobal)
	oldRel = contract.DestDirScoped("skill", "runbooks", provider, contract.ScopeProject)
	if todayRel == "" || oldRel == "" || todayRel == oldRel {
		t.Fatalf("the test needs two distinct folders for skill/runbooks, got today %q and old %q", todayRel, oldRel)
	}
	const original = "the installed skill\n"
	for _, rel := range []string{todayRel, oldRel} {
		dir := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rowOf := func(rel string) ManagedFile {
		mf := ManagedFile{Kind: "skill", Name: "runbooks", Path: rel + "/SKILL.md"}
		hash, err := contentHashDirManaged(mf, filepath.Join(base, filepath.FromSlash(rel)), map[string]bool{"SKILL.md": true})
		if err != nil {
			t.Fatal(err)
		}
		mf.MaterializedHash = hash
		return mf
	}
	rowToday, rowOld := rowOf(todayRel), rowOf(oldRel)
	lock = Lock{Provider: string(provider), Managed: []ManagedFile{rowToday, rowOld}}
	rows = []ManagedFile{rowToday, rowOld}
	return lock, rows, todayRel, oldRel
}

// movedAgentRows is movedSkillRows for an agent: the recorded path is the file
// of a cell, and the two scopes of OpenCode name two distinct ones, the finding's
// example of .config/opencode/agents against .opencode/agent.
func movedAgentRows(t *testing.T, base string) (lock Lock, rows []ManagedFile, todayRel, oldRel string) {
	t.Helper()
	provider := configurator.ProviderOpenCode
	todayRel = contract.DestDirScoped("agent", "researcher", provider, contract.ScopeGlobal)
	oldRel = contract.DestDirScoped("agent", "researcher", provider, contract.ScopeProject)
	if todayRel == "" || oldRel == "" || todayRel == oldRel {
		t.Fatalf("the test needs two distinct files for agent/researcher, got today %q and old %q", todayRel, oldRel)
	}
	const original = "the installed agent\n"
	for _, rel := range []string{todayRel, oldRel} {
		full := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rowOf := func(rel string) ManagedFile {
		mf := ManagedFile{Kind: "agent", Name: "researcher", Path: rel}
		mf.MaterializedHash = contract.HashArtifactFiles([]contract.ArtifactFile{{Path: contract.AgentHashPath("researcher"), Content: []byte(original)}})
		return mf
	}
	rowToday, rowOld := rowOf(todayRel), rowOf(oldRel)
	lock = Lock{Provider: string(provider), Managed: []ManagedFile{rowToday, rowOld}}
	rows = []ManagedFile{rowToday, rowOld}
	return lock, rows, todayRel, oldRel
}

// F2: an agent row of an older folder is judged like a skill's. managedDest
// answers the recorded path back for an agent, so without the scope's cell as
// the destination folder == today always holds and every agent row is skipped:
// the edited agent gets no finding and verifiedPrunable prunes it.
func TestFolderDrift_OlderFolderOfAMovedAgentIsJudged(t *testing.T) {
	base := t.TempDir()
	lock, rows, _, oldRel := movedAgentRows(t, base)
	edited := filepath.Join(base, filepath.FromSlash(oldRel))
	if err := os.WriteFile(edited, []byte("edited by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	findings := FolderDrift(lock, rows, configurator.ProviderOpenCode, base)
	if len(findings) != 1 {
		t.Fatalf("FolderDrift returned %d findings, want the edit in the older folder %q: %+v", len(findings), path.Dir(oldRel), findings)
	}
	f := findings[0]
	if f.Kind != "agent" || f.Name != "researcher" || f.Reason != DriftModified {
		t.Errorf("finding = %+v, want agent/researcher %s", f, DriftModified)
	}
	if want := path.Dir(oldRel); f.Path != want {
		t.Errorf("finding path = %q, want the older folder %q", f.Path, want)
	}
}

// F2/AC-no-lost-data-9: the first row of a moved artifact is the one in today's
// folder, where the comparison finds nothing to report. Marking the artifact
// judged on that row skips the older folder's rows before their files are read,
// and the edit left there goes unreported while verifiedPrunable prunes every
// row — the edited file is deleted with no copy. The older folder is judged on
// its own: the edit comes back as DriftModified and the rows stay.
func TestFolderDrift_OlderFolderOfAMovedSkillIsJudged(t *testing.T) {
	base := t.TempDir()
	lock, rows, _, oldRel := movedSkillRows(t, base)
	edited := filepath.Join(base, filepath.FromSlash(oldRel), "SKILL.md")
	if err := os.WriteFile(edited, []byte("edited by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	findings := FolderDrift(lock, rows, configurator.ProviderOpenCode, base)
	if len(findings) != 1 {
		t.Fatalf("FolderDrift returned %d findings, want the edit in the older folder %q: %+v", len(findings), oldRel, findings)
	}
	f := findings[0]
	if f.Kind != "skill" || f.Name != "runbooks" || f.Reason != DriftModified {
		t.Errorf("finding = %+v, want skill/runbooks %s", f, DriftModified)
	}
	if f.Path != oldRel {
		t.Errorf("finding path = %q, want the older folder %q", f.Path, oldRel)
	}
}

// F5 (#2218): a folder that could not be read at all is DriftError, not
// DriftModified. Reading a stat failure as an edit tells verifiedPrunable the
// content is known-changed: the projection leaves the lock instead of the next
// run trying again. The skip follows the suite's convention for a mode 0 folder
// (Windows and root read it anyway).
func TestFolderDrift_UnreadableOldFolderIsAnErrorNotAnEdit(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a mode 0 directory is readable here")
	}
	base := t.TempDir()
	lock, rows, _, oldRel := movedSkillRows(t, base)
	oldDir := filepath.Join(base, filepath.FromSlash(oldRel))
	if err := os.Chmod(oldDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(oldDir, 0o755) })

	findings := FolderDrift(lock, rows, configurator.ProviderOpenCode, base)
	if len(findings) != 1 {
		t.Fatalf("FolderDrift returned %d findings, want the unreadable older folder %q: %+v", len(findings), oldRel, findings)
	}
	f := findings[0]
	if f.Kind != "skill" || f.Name != "runbooks" || f.Reason != DriftError {
		t.Errorf("finding = %+v, want skill/runbooks %s", f, DriftError)
	}
	if f.Path != oldRel {
		t.Errorf("finding path = %q, want the older folder %q", f.Path, oldRel)
	}
}

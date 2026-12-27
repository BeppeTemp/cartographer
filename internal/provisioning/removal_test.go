package provisioning

// sync removes only what it installed, where it installs it, and copies a
// changed artifact before removing it (D-new-sync-removes-its-own).

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-three-small-guards-9
func TestReadLock_DropsMisplacedEntries(t *testing.T) {
	base := t.TempDir()
	var managed []ManagedFile
	for _, e := range [][3]string{
		{"skill", "x", "notes/todo.txt"},
		{"skill", "x", ".claude/settings.json"},
		{"skill", "x", ".claude/skills/other/SKILL.md"},
		{"skill", "..", ".claude/settings.json"},
		{"agent", "x", ".claude/agents/other.md"},
		{"widget", "x", "notes/todo.txt"},
	} {
		managed = append(managed, ManagedFile{Kind: e[0], Name: e[1], Path: e[2]})
		full := filepath.Join(base, filepath.FromSlash(e[2]))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		editFile(t, full, "keep")
	}
	path := filepath.Join(base, LockFileName)
	if err := WriteLockFile(path, LockFile{Providers: map[string]Lock{"claude": {Provider: "claude", Managed: managed}}}); err != nil {
		t.Fatal(err)
	}
	lf, err := ReadLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(lf.Dropped) != len(managed) || len(lf.Providers["claude"].Managed) != 0 {
		t.Fatalf("Dropped = %+v, kept %+v", lf.Dropped, lf.Providers["claude"].Managed)
	}
	for _, d := range lf.Dropped {
		if !d.Misplaced {
			t.Errorf("not marked misplaced: %+v", d)
		}
	}
	if _, err := Apply(contract.Manifest{}, ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lf.ForProvider("claude")}); err != nil {
		t.Fatal(err)
	}
	for _, mf := range managed {
		if got := readFileString(t, filepath.Join(base, filepath.FromSlash(mf.Path))); got != "keep" {
			t.Errorf("%s = %q", mf.Path, got)
		}
	}
}

// AC-three-small-guards-10
func TestSanitizeLock_KeepsEveryDestination(t *testing.T) {
	var entries []struct {
		provider string
		mf       ManagedFile
	}
	add := func(provider configurator.Provider, kind, p string) {
		entries = append(entries, struct {
			provider string
			mf       ManagedFile
		}{string(provider), ManagedFile{Kind: kind, Name: "x", Path: p}})
	}
	for _, d := range configurator.Providers() {
		for _, scope := range []contract.Scope{contract.ScopeGlobal, contract.ScopeProject} {
			for _, kind := range []string{"skill", "agent", "hook"} {
				if dest := contract.DestDirScoped(kind, "x", d.Provider, scope); dest != "" {
					if kind != "agent" {
						dest += "/SKILL.md"
					}
					add(d.Provider, kind, dest)
				}
			}
			if p := HookPluginRelPath(d.Provider, "x", scope); p != "" {
				add(d.Provider, "hook", p)
			}
		}
	}
	add(configurator.ProviderOpenCode, "skill", ".opencode/skills/x/SKILL.md")
	add(configurator.ProviderOpenCode, "agent", ".opencode/agent/x.md")
	add(configurator.ProviderOpenCode, "hook", ".config/opencode/plugins/cartographer-x.js")
	ws := t.TempDir()
	for _, e := range entries {
		for _, workspace := range []string{"", ws} {
			lock := Lock{Managed: []ManagedFile{e.mf}, BaseDir: workspace}
			if _, dropped := sanitizeLock(e.provider, workspace, "", lock); len(dropped) != 0 {
				t.Errorf("%s %s %s dropped", e.provider, e.mf.Kind, e.mf.Path)
			}
		}
	}
}

// AC-three-small-guards-11
func TestSanitizeLock_AClientThatIsNotBuiltInIsJudgedByShape(t *testing.T) {
	lock := Lock{Managed: []ManagedFile{
		{Kind: "skill", Name: "x", Path: ".custom/skills/x/SKILL.md"},
		{Kind: "skill", Name: "x", Path: "notes/todo.txt"},
		{Kind: "agent", Name: "x", Path: ".custom/agents/x.agent.md"},
		{Kind: "agent", Name: "x", Path: "x.md"},
	}}
	kept, dropped := sanitizeLock("fork-cli", "", "", lock)
	if len(kept.Managed) != 2 || len(dropped) != 2 || kept.Managed[0].Path != ".custom/skills/x/SKILL.md" {
		t.Errorf("kept %+v, dropped %+v", kept.Managed, dropped)
	}
}

// removeSkill takes the skill out of the KB.
func (f *backupApply) removeSkill(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(f.opts.KBRoots["wiki"], "skills", "runbooks")); err != nil {
		t.Fatal(err)
	}
	m, err := contract.BuildManifest(nil, f.opts.KBRoots, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.m, f.opts.ApprovedMCP = m, approveAll(m)
}

func hasSkill(managed []ManagedFile) bool {
	return slices.ContainsFunc(managed, func(mf ManagedFile) bool { return mf.Kind == "skill" && mf.Name == "runbooks" })
}

// AC-three-small-guards-12
// AC-three-small-guards-15
func TestApply_CopiesAChangedSkillBeforeRemovingIt(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		edit, unrecorded, copied bool
	}{
		{"unchanged", false, false, false},
		{"edited", true, false, true},
		{"no recorded hash", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackupApply(t)
			want := readFileString(t, f.skill)
			if tc.edit {
				want = "mine\n"
				editFile(t, f.skill, want)
			}
			if tc.unrecorded {
				for i := range f.opts.Lock.Managed {
					f.opts.Lock.Managed[i].MaterializedHash = ""
				}
			}
			f.removeSkill(t)

			f.opts.DryRun = true
			res := f.apply(t)
			if got := len(res.EditedCopies) == 1; got != tc.copied {
				t.Fatalf("dry run EditedCopies = %+v", res.EditedCopies)
			}
			if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
				t.Fatalf("a dry run wrote a copy: %v", err)
			}

			f.opts.DryRun = false
			res = f.apply(t)
			if _, err := os.Lstat(f.skill); !os.IsNotExist(err) {
				t.Fatalf("skill not removed: %v", err)
			}
			copied := filepath.Join(f.copyDir("skill", "runbooks"), "files", "SKILL.md")
			if !tc.copied {
				noCopies(t, f, res)
				return
			}
			if c := res.EditedCopies; len(c) != 1 || c[0].Reason != "remove" || c[0].Unrecorded != tc.unrecorded {
				t.Fatalf("EditedCopies = %+v", c)
			}
			f.opts.Lock = res.NewLock
			f.apply(t)
			if got := readFileString(t, copied); got != want {
				t.Errorf("copy = %q, want %q", got, want)
			}
		})
	}
}

// AC-three-small-guards-13
func TestApply_AnIncompleteCopyKeepsTheArtifact(t *testing.T) {
	for name, cause := range map[string]func(t *testing.T, f *backupApply) (undo func()){
		"backup folder": func(t *testing.T, f *backupApply) func() {
			editFile(t, f.skill, "mine\n")
			editFile(t, f.root, "a file where the folder goes")
			return func() {
				if err := os.Remove(f.root); err != nil {
					t.Fatal(err)
				}
			}
		},
		"too large": func(t *testing.T, f *backupApply) func() {
			editFile(t, f.skill, strings.Repeat("a", backupMaxFile+1))
			return func() { editFile(t, f.skill, "mine\n") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBackupApply(t)
			undo := cause(t, f)
			f.removeSkill(t)
			if err := os.Remove(filepath.Join(f.opts.KBRoots["wiki"], "agents", "reviewer.md")); err != nil {
				t.Fatal(err)
			}
			m, err := contract.BuildManifest(nil, f.opts.KBRoots, contract.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			f.m, f.opts.ApprovedMCP = m, approveAll(m)

			res := f.apply(t)
			if _, err := os.Lstat(f.skill); err != nil || !hasSkill(res.NewLock.Managed) {
				t.Fatalf("skill or its entry is gone: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(f.base, ".claude", "agents", "reviewer.md")); !os.IsNotExist(err) {
				t.Errorf("the other artifact was not pruned: %v", err)
			}
			if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.HasPrefix(w, "skill/runbooks not removed: ") }) {
				t.Errorf("Warnings = %q", res.Warnings)
			}

			undo()
			f.opts.Lock = res.NewLock
			res = f.apply(t)
			if _, err := os.Lstat(f.skill); !os.IsNotExist(err) || hasSkill(res.NewLock.Managed) {
				t.Errorf("skill not removed once the cause is gone: %v", err)
			}
		})
	}
}

// AC-three-small-guards-14
func TestApply_CopiesAnEditedSkillFromTheFolderAnOlderReleaseUsed(t *testing.T) {
	base, m, _, kbRoot := driftKB(t)
	opts := ApplyOptions{ApprovedMCP: approveAll(m), KBRoots: map[string]string{"wiki": kbRoot},
		Provider: configurator.ProviderOpenCode, BaseDir: base, BackupDir: filepath.Join(base, BackupDirName), BackupScope: "global"}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(base, filepath.FromSlash(contract.DestDir("skill", "runbooks", opts.Provider)))
	old := filepath.Join(base, ".opencode", "skills", "runbooks")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(now, old); err != nil {
		t.Fatal(err)
	}
	editFile(t, filepath.Join(old, "SKILL.md"), "mine\n")
	opts.Lock = first.NewLock
	for i, mf := range opts.Lock.Managed {
		if mf.Kind == "skill" {
			opts.Lock.Managed[i].Path = ".opencode/skills/runbooks/" + filepath.Base(mf.Path)
		}
	}
	if _, err := Apply(m, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(old, "SKILL.md")); !os.IsNotExist(err) {
		t.Errorf("old folder kept: %v", err)
	}
	dir := backupDirFor(opts.BackupDir, opts.Provider, "global", "skill", "runbooks")
	if got := readFileString(t, filepath.Join(dir, "files", "SKILL.md")); got != "mine\n" {
		t.Errorf("copy = %q", got)
	}
}

// A moved skill whose old folder cannot be copied keeps both sets of rows: an
// edit in the new folder is still copied before it is rewritten, and the removal
// does not replace that copy in the same run.
func TestApply_BlockedRelocationStillCopiesTheNewFolder(t *testing.T) {
	base, m, _, kbRoot := driftKB(t)
	opts := ApplyOptions{ApprovedMCP: approveAll(m), KBRoots: map[string]string{"wiki": kbRoot},
		Provider: configurator.ProviderOpenCode, BaseDir: base, BackupDir: filepath.Join(base, BackupDirName), BackupScope: "global"}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(base, filepath.FromSlash(contract.DestDir("skill", "runbooks", opts.Provider)))
	old := filepath.Join(base, ".opencode", "skills", "runbooks")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(now, old); err != nil {
		t.Fatal(err)
	}
	editFile(t, filepath.Join(old, "SKILL.md"), strings.Repeat("x", backupMaxFile+1))
	opts.Lock = first.NewLock
	for i, mf := range opts.Lock.Managed {
		if mf.Kind == "skill" {
			opts.Lock.Managed[i].Path = ".opencode/skills/runbooks/" + filepath.Base(mf.Path)
		}
	}
	apply := func() AppliedResult {
		t.Helper()
		res, err := Apply(m, opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Lock = res.NewLock
		return res
	}
	apply()
	dir := backupDirFor(opts.BackupDir, opts.Provider, "global", "skill", "runbooks")
	copied := func(want string) {
		t.Helper()
		if got := readFileString(t, filepath.Join(dir, "files", "SKILL.md")); got != want {
			t.Errorf("copy = %q, want %q", got, want)
		}
	}

	editFile(t, filepath.Join(now, "SKILL.md"), "new folder\n")
	apply()
	copied("new folder\n")

	// The cause goes away in the run that copies a second edit.
	editFile(t, filepath.Join(old, "SKILL.md"), "old folder\n")
	editFile(t, filepath.Join(now, "SKILL.md"), "second edit\n")
	apply()
	copied("second edit\n")
	if _, err := os.Lstat(filepath.Join(old, "SKILL.md")); err != nil {
		t.Errorf("old folder removed in the run that copied the new one: %v", err)
	}
	apply()
	copied("old folder\n")
	if _, err := os.Lstat(filepath.Join(old, "SKILL.md")); !os.IsNotExist(err) {
		t.Errorf("old folder kept: %v", err)
	}
}

// movedSkill installs driftKB's skill for OpenCode, then moves it to the folder
// an older release used, in the files and in the lock.
func movedSkill(t *testing.T) (opts ApplyOptions, m contract.Manifest, kbRoot, now, old string) {
	t.Helper()
	base, m, _, kbRoot := driftKB(t)
	opts = ApplyOptions{ApprovedMCP: approveAll(m), KBRoots: map[string]string{"wiki": kbRoot},
		Provider: configurator.ProviderOpenCode, BaseDir: base, BackupDir: filepath.Join(base, BackupDirName), BackupScope: "global"}
	first, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	now = filepath.Join(base, filepath.FromSlash(contract.DestDir("skill", "runbooks", opts.Provider)))
	old = filepath.Join(base, ".opencode", "skills", "runbooks")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(now, old); err != nil {
		t.Fatal(err)
	}
	opts.Lock = first.NewLock
	for i, mf := range opts.Lock.Managed {
		if mf.Kind == "skill" {
			rel, err := filepath.Rel(now, filepath.Join(base, mf.Path))
			if err != nil {
				t.Fatal(err)
			}
			opts.Lock.Managed[i].Path = ".opencode/skills/runbooks/" + filepath.ToSlash(rel)
		}
	}
	return opts, m, kbRoot, now, old
}

// reconnect removes every row of the lock: the folder a held move left behind is
// copied too, and one that cannot be copied whole stops it.
func TestKeepEditedCopies_CopiesTheFolderAHeldMoveLeft(t *testing.T) {
	opts, m, _, _, old := movedSkill(t)
	editFile(t, filepath.Join(old, "SKILL.md"), strings.Repeat("x", backupMaxFile+1))
	res, err := Apply(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	keep := func() error {
		_, err := KeepEditedCopies(res.NewLock, res.NewLock.Managed, opts.Provider, opts.BaseDir, opts.BackupDir, "global", false)
		return err
	}
	if err := keep(); err == nil || !strings.Contains(err.Error(), "skill/runbooks: SKILL.md (too large)") {
		t.Fatalf("err = %v, want the file that cannot be copied", err)
	}
	editFile(t, filepath.Join(old, "SKILL.md"), "old folder\n")
	if err := keep(); err != nil {
		t.Fatal(err)
	}
	dir := backupDirFor(opts.BackupDir, opts.Provider, "global", "skill", "runbooks")
	if got := readFileString(t, filepath.Join(dir, "files", "SKILL.md")); got != "old folder\n" {
		t.Errorf("copy = %q", got)
	}
}

// A file an update held is in today's folder: reconnect copies it before the
// removal, and stops when it cannot.
func TestKeepEditedCopies_CopiesAFileAnUpdateHeld(t *testing.T) {
	f := newBackupApply(t)
	script := filepath.Join(filepath.Dir(f.skill), "scripts", "run.sh")
	editFile(t, script, strings.Repeat("a", backupMaxFile+1))
	f.dropScript(t)
	res := f.apply(t)
	keep := func() error {
		_, err := KeepEditedCopies(res.NewLock, res.NewLock.Managed, f.opts.Provider, f.base, f.root, "global", false)
		return err
	}
	if err := keep(); err == nil || !strings.Contains(err.Error(), "scripts/run.sh (too large)") {
		t.Fatalf("err = %v, want the file that cannot be copied", err)
	}
	editFile(t, script, "mine\n")
	if err := keep(); err != nil {
		t.Fatal(err)
	}
	if got := readFileString(t, filepath.Join(f.copyDir("skill", "runbooks"), "files", "scripts", "run.sh")); got != "mine\n" {
		t.Errorf("copy = %q", got)
	}
}

// Another projection's file is not this one's to remove: it is neither copied
// nor held.
func TestApply_ACoOwnedDroppedFileIsNotHeld(t *testing.T) {
	f := newBackupApply(t)
	script := filepath.Join(filepath.Dir(f.skill), "scripts", "run.sh")
	editFile(t, script, strings.Repeat("a", backupMaxFile+1))
	rel, err := filepath.Rel(f.base, script)
	if err != nil {
		t.Fatal(err)
	}
	f.opts.CoOwnedPaths = map[string]bool{filepath.ToSlash(rel): true}
	f.dropScript(t)
	res := f.apply(t)
	if slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.HasPrefix(w, "skill/runbooks not removed: ") }) {
		t.Errorf("Warnings = %q", res.Warnings)
	}
	if slices.ContainsFunc(res.NewLock.Managed, func(mf ManagedFile) bool { return filepath.Clean(mf.Path) == rel }) {
		t.Errorf("another projection's file is still in the lock: %+v", res.NewLock.Managed)
	}
}

// A removal of a moved artifact that is partly refused is not done: the write at
// the new path does not settle its copy, so a later copy keeps what only it holds.
func TestApply_PartlyRefusedRelocationKeepsItsCopyPending(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that refuses a removal")
	}
	opts, m, _, now, old := movedSkill(t)
	editFile(t, filepath.Join(old, "SKILL.md"), "old folder\n")
	scripts := filepath.Join(old, "scripts")
	if err := os.Chmod(scripts, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(scripts, 0o755) })
	apply := func() {
		t.Helper()
		res, err := Apply(m, opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Lock = res.NewLock
	}
	dir := backupDirFor(opts.BackupDir, opts.Provider, "global", "skill", "runbooks")

	apply()
	if _, err := os.Lstat(filepath.Join(dir, backupPending)); err != nil {
		t.Errorf("copy settled with the removal not done: %v", err)
	}
	editFile(t, filepath.Join(now, "scripts", "run.sh"), "new folder\n")
	apply()
	if got := readFileString(t, filepath.Join(dir, "files", "SKILL.md")); got != "old folder\n" {
		t.Errorf("copy = %q", got)
	}
}

// The rows a blocked relocation kept survive an update of the artifact, so the
// old folder still goes once it can be copied.
func TestApply_BlockedRelocationSurvivesAKBUpdate(t *testing.T) {
	opts, m, kbRoot, now, old := movedSkill(t)
	editFile(t, filepath.Join(old, "SKILL.md"), strings.Repeat("x", backupMaxFile+1))
	apply := func() {
		t.Helper()
		res, err := Apply(m, opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Lock = res.NewLock
	}
	apply()

	editFile(t, filepath.Join(kbRoot, "skills", "runbooks", "SKILL.md"), "---\nname: runbooks\ndescription: d\n---\nNew body.\n")
	var err error
	if m, err = contract.BuildManifest(nil, map[string]string{"wiki": kbRoot}, contract.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	m.Revision += "-next"
	opts.ApprovedMCP = approveAll(m)
	apply()
	if got := readFileString(t, filepath.Join(now, "SKILL.md")); !strings.Contains(got, "New body.") {
		t.Fatalf("update not written: %q", got)
	}
	if !slices.ContainsFunc(opts.Lock.Managed, func(mf ManagedFile) bool { return strings.HasPrefix(mf.Path, ".opencode/skills/") }) {
		t.Fatalf("old rows left the lock: %+v", opts.Lock.Managed)
	}

	editFile(t, filepath.Join(old, "SKILL.md"), "old folder\n")
	apply()
	if _, err := os.Lstat(filepath.Join(old, "SKILL.md")); !os.IsNotExist(err) {
		t.Errorf("old folder kept: %v", err)
	}
}

// A file the KB drops while the old folder's removal is blocked leaves the new
// folder all the same.
func TestApply_BlockedRelocationPrunesADroppedFile(t *testing.T) {
	opts, m, kbRoot, now, old := movedSkill(t)
	editFile(t, filepath.Join(old, "SKILL.md"), strings.Repeat("x", backupMaxFile+1))
	apply := func() {
		t.Helper()
		res, err := Apply(m, opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Lock = res.NewLock
	}
	apply()
	dropped := filepath.Join(now, "scripts", "run.sh")
	if _, err := os.Lstat(dropped); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(kbRoot, "skills", "runbooks", "scripts", "run.sh")); err != nil {
		t.Fatal(err)
	}
	var err error
	if m, err = contract.BuildManifest(nil, map[string]string{"wiki": kbRoot}, contract.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	opts.ApprovedMCP = approveAll(m)
	apply()

	if _, err := os.Lstat(dropped); !os.IsNotExist(err) {
		t.Errorf("dropped file kept in the new folder: %v", err)
	}
	gone, err := filepath.Rel(opts.BaseDir, dropped)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(opts.Lock.Managed, func(mf ManagedFile) bool { return filepath.Clean(mf.Path) == gone }) {
		t.Errorf("dropped file still in the lock: %+v", opts.Lock.Managed)
	}
	if _, err := os.Lstat(filepath.Join(old, "scripts", "run.sh")); err != nil {
		t.Errorf("old folder touched: %v", err)
	}
}

// A file an update drops is a removal too: without a recorded hash no copy is
// taken before the rewrite, so the dropped file is copied on its own.
func TestApply_CopiesAFileAnUpdateDropsWhenUnrecorded(t *testing.T) {
	f := newBackupApply(t)
	script := filepath.Join(filepath.Dir(f.skill), "scripts", "run.sh")
	editFile(t, script, "mine\n")
	for i := range f.opts.Lock.Managed {
		f.opts.Lock.Managed[i].MaterializedHash = ""
	}
	f.dropScript(t)

	f.opts.DryRun = true
	res := f.apply(t)
	if c := res.EditedCopies; len(c) != 1 || c[0].Reason != "remove" || !c[0].Planned {
		t.Fatalf("dry run EditedCopies = %+v", c)
	}
	if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
		t.Fatalf("a dry run wrote a copy: %v", err)
	}

	f.opts.DryRun = false
	res = f.apply(t)
	if _, err := os.Lstat(script); !os.IsNotExist(err) {
		t.Fatalf("dropped file not removed: %v", err)
	}
	if c := res.EditedCopies; len(c) != 1 || c[0].Reason != "remove" || !c[0].Unrecorded {
		t.Fatalf("EditedCopies = %+v", c)
	}
	f.opts.Lock = res.NewLock
	f.apply(t)
	copied := filepath.Join(f.copyDir("skill", "runbooks"), "files", "scripts", "run.sh")
	if got := readFileString(t, copied); got != "mine\n" {
		t.Errorf("copy = %q", got)
	}
}

// Each dropped file is read once: files that fill the copy's size limit are all
// copied, not counted again for every one of them.
func TestApply_DroppedFilesAreReadOnce(t *testing.T) {
	f := newBackupApply(t)
	kbDir := filepath.Join(f.opts.KBRoots["wiki"], "skills", "runbooks", "assets")
	if err := os.MkdirAll(kbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const size = 256 << 10 // the cap of an artifact file
	const n = backupMaxTotal / size
	// Just under the limit, leaving room for the artifact's other files.
	sizeOf := func(i int) int {
		if i == n-1 {
			return size - 4096
		}
		return size
	}
	for i := range n {
		editFile(t, filepath.Join(kbDir, fmt.Sprintf("%d.txt", i)), strings.Repeat("a", sizeOf(i)))
	}
	f.update(t)
	f.opts.Lock = f.apply(t).NewLock
	for i := range f.opts.Lock.Managed {
		f.opts.Lock.Managed[i].MaterializedHash = ""
	}
	if err := os.RemoveAll(kbDir); err != nil {
		t.Fatal(err)
	}
	f.update2(t, "Newest.")

	res := f.apply(t)
	if len(res.Warnings) != 0 {
		t.Errorf("Warnings = %q", res.Warnings)
	}
	if c := res.EditedCopies; len(c) != 1 || c[0].Files != n {
		t.Fatalf("EditedCopies = %+v", c)
	}
	installed := filepath.Join(filepath.Dir(f.skill), "assets")
	for i := range n {
		name := fmt.Sprintf("%d.txt", i)
		if _, err := os.Lstat(filepath.Join(installed, name)); !os.IsNotExist(err) {
			t.Errorf("%s not removed: %v", name, err)
		}
		if got := readFileString(t, filepath.Join(f.copyDir("skill", "runbooks"), "files", "assets", name)); len(got) != sizeOf(i) {
			t.Errorf("copy of %s holds %d bytes", name, len(got))
		}
	}
}

// A dropped file the copy would leave out stays, on disk and in the lock, and
// the rewrite goes on.
func TestApply_AnIncompleteCopyKeepsAFileAnUpdateDrops(t *testing.T) {
	for name, unrecorded := range map[string]bool{"recorded": false, "unrecorded": true} {
		t.Run(name, func(t *testing.T) {
			f := newBackupApply(t)
			script := filepath.Join(filepath.Dir(f.skill), "scripts", "run.sh")
			big := strings.Repeat("a", backupMaxFile+1)
			editFile(t, script, big)
			if unrecorded {
				for i := range f.opts.Lock.Managed {
					f.opts.Lock.Managed[i].MaterializedHash = ""
				}
			} else {
				editFile(t, f.skill, "mine\n")
			}
			f.dropScript(t)

			// Twice: the retry holds it too and keeps the earlier copy.
			for range 2 {
				res := f.apply(t)
				if got := readFileString(t, script); got != big {
					t.Fatal("the dropped file was changed")
				}
				if !slices.ContainsFunc(res.NewLock.Managed, func(mf ManagedFile) bool { return strings.HasSuffix(filepath.ToSlash(mf.Path), "scripts/run.sh") }) {
					t.Fatalf("its entry is gone: %+v", res.NewLock.Managed)
				}
				if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.HasPrefix(w, "skill/runbooks not removed: ") }) {
					t.Fatalf("Warnings = %q", res.Warnings)
				}
				f.opts.Lock = res.NewLock
			}
			if !unrecorded {
				if got := readFileString(t, filepath.Join(f.copyDir("skill", "runbooks"), "files", "SKILL.md")); got != "mine\n" {
					t.Errorf("earlier copy = %q", got)
				}
			}

			editFile(t, script, "mine\n")
			f.apply(t)
			if _, err := os.Lstat(script); !os.IsNotExist(err) {
				t.Errorf("not removed once the cause is gone: %v", err)
			}
			if got := readFileString(t, filepath.Join(f.copyDir("skill", "runbooks"), "files", "scripts", "run.sh")); got != "mine\n" {
				t.Errorf("copy = %q", got)
			}
		})
	}
}

// dropScript removes the skill's script on the KB's side.
func (f *backupApply) dropScript(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.opts.KBRoots["wiki"], "skills", "runbooks", "scripts", "run.sh")); err != nil {
		t.Fatal(err)
	}
	f.update(t)
}

// A dropped hook.json the copy cannot take stays, and nothing registers it
// again: the KB no longer declares the hook.
func TestApply_AHeldHookJSONIsNotRegistered(t *testing.T) {
	f := newBackupApply(t)
	spec := filepath.Join(f.base, ".claude", "hooks", "greet", "hook.json")
	settings := filepath.Join(f.base, ".claude", "settings.json")
	// Stripping the last entry may remove the file.
	registered := func() bool {
		data, err := os.ReadFile(settings)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Contains(string(data), "greet")
	}
	if !registered() {
		t.Fatal("the fixture's hook is not registered")
	}
	// Too large to copy, and still a spec that loads.
	editFile(t, spec, readFileString(t, spec)+strings.Repeat(" ", backupMaxFile))
	if err := os.Remove(filepath.Join(f.opts.KBRoots["wiki"], "hooks", "greet", "hook.json")); err != nil {
		t.Fatal(err)
	}
	f.update(t)

	// The update, then syncs with nothing new.
	for i := range 3 {
		f.opts.Lock = f.apply(t).NewLock
		if _, err := os.Lstat(spec); err != nil {
			t.Fatalf("sync %d: hook.json is gone: %v", i, err)
		}
		if registered() {
			t.Fatalf("sync %d: the hook is registered", i)
		}
		// No registration is not a reason to prune a file nothing copied.
		findings := VerifyManaged(f.opts.Lock, f.opts.Provider, f.base)
		if !slices.ContainsFunc(findings, func(d DriftFinding) bool { return d.Name == "greet" && d.Reason == DriftModified }) {
			t.Fatalf("sync %d: findings = %+v, want greet modified", i, findings)
		}
	}
}

// A prune that is refused on some files leaves the others to the next run,
// which must not read the artifact as edited.
func TestApply_PartlyRefusedRemovalOfAnUnchangedSkillMakesNoCopy(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a directory the user cannot remove from")
	}
	f := newBackupApply(t)
	scripts := filepath.Join(filepath.Dir(f.skill), "scripts")
	if err := os.Chmod(scripts, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(scripts, 0o755) })
	f.removeSkill(t)
	res := f.apply(t)
	if _, err := os.Lstat(f.skill); !os.IsNotExist(err) || !hasSkill(res.NewLock.Managed) {
		t.Fatalf("want a partly refused removal: %v", err)
	}
	if err := os.Chmod(scripts, 0o755); err != nil {
		t.Fatal(err)
	}
	f.opts.Lock = res.NewLock
	res = f.apply(t)
	if len(res.EditedCopies) != 0 || hasSkill(res.NewLock.Managed) {
		t.Errorf("copies %+v, entries %+v", res.EditedCopies, res.NewLock.Managed)
	}
}

// The KB's skill starts shipping its own SOURCE.env: nothing is written, the
// folder leaves, and an unrecorded one is copied once.
func TestApply_AnUnrecordedSkillWithASourceEnvCollisionIsRemoved(t *testing.T) {
	f := newBackupApply(t)
	for i := range f.opts.Lock.Managed {
		f.opts.Lock.Managed[i].MaterializedHash = ""
	}
	editFile(t, filepath.Join(f.opts.KBRoots["wiki"], "skills", "runbooks", skillSourceEnvFile), "X=1\n")
	f.update(t)
	res := f.apply(t)
	if _, err := os.Lstat(f.skill); !os.IsNotExist(err) || hasSkill(res.NewLock.Managed) {
		t.Errorf("skill not removed: %v, warnings %q", err, res.Warnings)
	}
	if _, err := os.Lstat(filepath.Join(f.copyDir("skill", "runbooks"), "files", "SKILL.md")); err != nil {
		t.Errorf("no copy: %v", err)
	}
}

package provisioning

// Apply keeps a copy of a diverged artifact before it rewrites it
// (D-new-backup-before-restore).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

type backupApply struct {
	base, root, skill string
	m                 contract.Manifest
	opts              ApplyOptions
}

// newBackupApply applies driftKB with copies turned on and returns the options
// of the next run.
func newBackupApply(t *testing.T) *backupApply {
	t.Helper()
	base, m, applied, kbRoot := driftKB(t)
	f := &backupApply{base: base, root: filepath.Join(base, BackupDirName), m: m,
		skill: filepath.Join(base, ".claude", "skills", "runbooks", "SKILL.md")}
	f.opts = ApplyOptions{ApprovedMCP: approveAll(m), KBRoots: map[string]string{"wiki": kbRoot},
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: applied.NewLock,
		BackupDir: f.root, BackupScope: "global"}
	return f
}

func (f *backupApply) apply(t *testing.T) AppliedResult {
	t.Helper()
	res, err := Apply(f.m, f.opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return res
}

func (f *backupApply) copyDir(kind, name string) string {
	return backupDirFor(f.root, configurator.ProviderClaudeCode, "global", kind, name)
}

// update changes the skill on the KB's side.
func (f *backupApply) update(t *testing.T) {
	t.Helper()
	f.update2(t, "Newer.")
}

func (f *backupApply) update2(t *testing.T, body string) {
	t.Helper()
	editFile(t, filepath.Join(f.opts.KBRoots["wiki"], "skills", "runbooks", "SKILL.md"), "---\nname: runbooks\ndescription: d\n---\n"+body+"\n")
	m, err := contract.BuildManifest(nil, f.opts.KBRoots, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.m, f.opts.ApprovedMCP = m, approveAll(m)
}

func editFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func noCopies(t *testing.T, f *backupApply, res AppliedResult) {
	t.Helper()
	if len(res.EditedCopies) != 0 {
		t.Errorf("EditedCopies = %+v, want none", res.EditedCopies)
	}
	if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
		t.Errorf("a backup folder was made: %v", err)
	}
}

// AC-backup-before-restore-5
func TestApply_HealCopiesTheEditedSkillFirst(t *testing.T) {
	f := newBackupApply(t)
	agent := filepath.Join(f.base, ".claude", "agents", "reviewer.md")
	hook := filepath.Join(f.base, ".claude", "hooks", "greet", "run.sh")
	want := map[string]string{}
	for _, p := range []string{f.skill, agent, hook} {
		want[p] = readFileString(t, p)
		editFile(t, p, "mine\n")
	}

	res := f.apply(t)

	for p, server := range want {
		if got := readFileString(t, p); got != server {
			t.Errorf("%s not restored: %q", p, got)
		}
	}
	if len(res.EditedCopies) != 3 {
		t.Fatalf("EditedCopies = %+v, want 3", res.EditedCopies)
	}
	for _, cp := range res.EditedCopies {
		if cp.Reason != "heal" || cp.Planned || cp.Dir != f.copyDir(cp.Kind, cp.Name) {
			t.Errorf("copy = %+v", cp)
		}
	}
	for path, copied := range map[string]string{
		"skill/runbooks": "SKILL.md", "agent/reviewer": "reviewer.md", "hook/greet": "run.sh",
	} {
		kind, name, _ := strings.Cut(path, "/")
		if got := readFileString(t, filepath.Join(f.copyDir(kind, name), "files", copied)); got != "mine\n" {
			t.Errorf("%s copy = %q", path, got)
		}
	}
}

// AC-backup-before-restore-6
func TestApply_UpdateOverAnEditCopiesToo(t *testing.T) {
	f := newBackupApply(t)
	editFile(t, f.skill, "mine\n")
	f.update(t)

	res := f.apply(t)

	if len(res.Healed) != 0 || len(res.EditedCopies) != 1 || res.EditedCopies[0].Reason != "update" {
		t.Fatalf("healed %+v, copies %+v", res.Healed, res.EditedCopies)
	}
	if got := readFileString(t, filepath.Join(f.copyDir("skill", "runbooks"), "files", "SKILL.md")); got != "mine\n" {
		t.Errorf("copy = %q", got)
	}
	if got := readFileString(t, f.skill); !strings.Contains(got, "Newer.") {
		t.Errorf("skill not updated: %q", got)
	}
}

// Codex, Antigravity and Copilot share .agents/skills: the second one to apply
// a KB update finds the first one's bytes under its own old hash.
func TestApply_UpdateAlreadyWrittenByAnotherProviderMakesNoCopy(t *testing.T) {
	f := newBackupApply(t)
	stale := f.opts.Lock
	f.update(t)
	f.apply(t)
	f.opts.Lock = stale

	noCopies(t, f, f.apply(t))
}

// AC-backup-before-restore-7
func TestApply_MatchingArtifactMakesNoCopy(t *testing.T) {
	f := newBackupApply(t)
	f.update(t)
	noCopies(t, f, f.apply(t))
}

// AC-backup-before-restore-7
func TestApply_DeletedArtifactMakesNoCopy(t *testing.T) {
	f := newBackupApply(t)
	if err := os.RemoveAll(filepath.Dir(f.skill)); err != nil {
		t.Fatal(err)
	}
	res := f.apply(t)
	noCopies(t, f, res)
	if len(res.Healed) == 0 {
		t.Error("the skill must be restored")
	}
}

// AC-backup-before-restore-7
func TestApply_UnknownHashMakesNoCopy(t *testing.T) {
	f := newBackupApply(t)
	for i := range f.opts.Lock.Managed {
		f.opts.Lock.Managed[i].MaterializedHash = ""
	}
	editFile(t, f.skill, "mine\n")
	f.update(t)
	noCopies(t, f, f.apply(t))
}

func TestApply_HookEditedAndUnregisteredIsCopied(t *testing.T) {
	f := newBackupApply(t)
	editFile(t, filepath.Join(f.base, ".claude", "hooks", "greet", "run.sh"), "mine\n")
	editFile(t, filepath.Join(f.base, ".claude", "settings.json"), "{}\n")

	res := f.apply(t)

	if len(res.EditedCopies) != 1 || res.EditedCopies[0].Kind != "hook" || len(res.Reregistered) == 0 {
		t.Fatalf("copies %+v, reregistered %+v", res.EditedCopies, res.Reregistered)
	}
}

// AC-backup-before-restore-7
func TestApply_NoHealCopiesNothing(t *testing.T) {
	f := newBackupApply(t)
	editFile(t, f.skill, "mine\n")
	f.opts.NoHeal = true
	noCopies(t, f, f.apply(t))
}

// AC-backup-before-restore-7
func TestApply_DryRunCopiesNothing(t *testing.T) {
	f := newBackupApply(t)
	editFile(t, f.skill, "mine\n")
	editFile(t, filepath.Join(f.base, ".claude", "agents", "reviewer.md"), "mine\n")
	f.opts.DryRun = true

	res := f.apply(t)

	if len(res.EditedCopies) != 2 {
		t.Fatalf("EditedCopies = %+v, want 2 planned", res.EditedCopies)
	}
	for _, cp := range res.EditedCopies {
		if !cp.Planned || cp.Dir != "" {
			t.Errorf("copy = %+v, want planned", cp)
		}
	}
	if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
		t.Errorf("a dry run made the backup folder: %v", err)
	}
}

// blockSkillCopies puts a file where the folder of the skill copies goes, so
// that only a skill's copy cannot be written (a mode would not stop root).
func blockSkillCopies(t *testing.T, f *backupApply) string {
	t.Helper()
	blocker := filepath.Dir(f.copyDir("skill", "runbooks"))
	if err := os.MkdirAll(filepath.Dir(blocker), 0o700); err != nil {
		t.Fatal(err)
	}
	editFile(t, blocker, "x")
	return blocker
}

// AC-backup-before-restore-8
func TestApply_BackupFailureRefusesOnlyThatArtifact(t *testing.T) {
	f := newBackupApply(t)
	agent := filepath.Join(f.base, ".claude", "agents", "reviewer.md")
	server := readFileString(t, agent)
	editFile(t, f.skill, "mine\n")
	editFile(t, agent, "mine\n")
	blockSkillCopies(t, f)

	res := f.apply(t)

	if len(res.Refused) != 1 || res.Refused[0].Kind != "skill" {
		t.Fatalf("Refused = %+v", res.Refused)
	}
	if !IsRefusal(ErrBackupFailed) || !strings.Contains(strings.Join(res.Warnings, "\n"), ErrBackupFailed.Error()) {
		t.Errorf("warnings = %v", res.Warnings)
	}
	if len(res.RefusedCopy) != 1 || res.RefusedCopy[0].Kind != "skill" || len(res.RefusedLink) != 0 {
		t.Errorf("RefusedCopy = %+v, RefusedLink = %+v, want the skill as a failed copy", res.RefusedCopy, res.RefusedLink)
	}
	if got := readFileString(t, f.skill); got != "mine\n" {
		t.Errorf("refused skill was rewritten: %q", got)
	}
	if got := readFileString(t, agent); got != server {
		t.Errorf("agent not restored: %q", got)
	}
	if _, ok := findingFor(VerifyManaged(res.NewLock, configurator.ProviderClaudeCode, f.base), "skill", "runbooks"); !ok {
		t.Error("the lock must keep the refused skill's entry")
	}
}

// AC-backup-before-restore-8
func TestApply_BackupFailureConverges(t *testing.T) {
	f := newBackupApply(t)
	server := readFileString(t, f.skill)
	editFile(t, f.skill, "mine\n")
	blocker := blockSkillCopies(t, f)
	f.opts.Lock = f.apply(t).NewLock

	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	res := f.apply(t)

	if len(res.Refused) != 0 || len(res.EditedCopies) != 1 {
		t.Fatalf("refused %+v, copies %+v", res.Refused, res.EditedCopies)
	}
	if got := readFileString(t, f.skill); got != server {
		t.Errorf("skill not restored: %q", got)
	}
}

// AC-backup-before-restore-13
func TestSweep_DropsCopiesOfArtifactsThatLeft(t *testing.T) {
	f := newBackupApply(t)
	plant := func(provider configurator.Provider, scope, kind, name string) string {
		dir := backupDirFor(f.root, provider, scope, kind, name)
		if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
		editFile(t, filepath.Join(dir, "files", "a"), "x")
		return dir
	}
	const p = configurator.ProviderClaudeCode
	gone := []string{plant(p, "global", "skill", "gone"), plant(p, "global", "agent", "gone") + backupOldSuffix}
	if err := os.MkdirAll(gone[1], 0o700); err != nil {
		t.Fatal(err)
	}
	kept := []string{
		plant(p, "global", "skill", "runbooks"),
		plant(p, filepath.Join(f.base, "ws"), "skill", "gone"),
		plant(configurator.ProviderCodex, "global", "skill", "gone"),
	}

	// Both are in the lock Apply receives and in neither manifest nor result.
	f.opts.Lock.Managed = append(f.opts.Lock.Managed,
		ManagedFile{Kind: "skill", Name: "gone", Path: ".claude/skills/gone/SKILL.md"},
		ManagedFile{Kind: "agent", Name: "gone", Path: ".claude/agents/gone.md"})

	f.opts.DryRun = true
	f.apply(t)
	if _, err := os.Stat(gone[0]); err != nil {
		t.Fatalf("a dry run swept: %v", err)
	}
	f.opts.DryRun = false
	f.apply(t)

	for _, dir := range gone {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("%s survived: %v", dir, err)
		}
	}
	for _, dir := range kept {
		if _, err := os.Stat(filepath.Join(dir, "files", "a")); err != nil {
			t.Errorf("%s was removed: %v", dir, err)
		}
	}

	if err := RemoveBackups(f.root, string(p)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(f.root, string(p))); !os.IsNotExist(err) {
		t.Errorf("provider folder survived: %v", err)
	}
	if _, err := os.Stat(kept[2]); err != nil {
		t.Errorf("another provider's copy was removed: %v", err)
	}
}

// An artifact the lock Apply receives does not name is not one that left it: a
// sync holds the entries of an unreadable plugin or an unmounted KB out of that
// lock, and reconnect empties it before an artifact that may not come back
// (awaiting approval, dropped by the KB).
func TestSweep_KeepsCopiesOfArtifactsOutsideTheLock(t *testing.T) {
	f := newBackupApply(t)
	dir := backupDirFor(f.root, configurator.ProviderClaudeCode, "global", "hook", "held")
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	editFile(t, filepath.Join(dir, "files", "a"), "x")

	f.apply(t)

	if _, err := os.Stat(filepath.Join(dir, "files", "a")); err != nil {
		t.Errorf("copy was removed: %v", err)
	}
}

// A rewrite that changed files and then failed leaves the old lock entry: the
// retry must not put Cartographer's own bytes over the only copy of the edit.
func TestApply_RetryAfterFailedUpdateKeepsTheEdit(t *testing.T) {
	f := newBackupApply(t)
	editFile(t, f.skill, "mine\n")
	f.update(t)
	old := f.opts.Lock
	f.apply(t) // the new lock is dropped, as after a fatal error
	copied := filepath.Join(f.copyDir("skill", "runbooks"), "files", "SKILL.md")

	f.apply(t)
	if got := readFileString(t, copied); got != "mine\n" {
		t.Errorf("after the retry the copy = %q, want the edit", got)
	}

	// The KB changes again before a run succeeds.
	f.update2(t, "Newest.")
	f.opts.Lock = old
	res := f.apply(t)
	if got := readFileString(t, copied); got != "mine\n" {
		t.Errorf("after a second update the copy = %q, want the edit", got)
	}

	// Once recorded, the next edit replaces the copy.
	f.opts.Lock = res.NewLock
	editFile(t, f.skill, "mine again\n")
	f.apply(t)
	if got := readFileString(t, copied); got != "mine again\n" {
		t.Errorf("copy = %q, want the latest edit", got)
	}
}

// A write that stops part-way: the file already rewritten keeps its copied
// version, the one edited since is taken from disk.
func TestKeepEditedCopy_PendingRewriteCarriesTheOverwrittenFiles(t *testing.T) {
	f := newBackupApply(t)
	hookDir := filepath.Join(f.base, ".claude", "hooks", "greet")
	run, spec := filepath.Join(hookDir, "run.sh"), filepath.Join(hookDir, "hook.json")
	server := readFileString(t, run)
	editFile(t, run, "mine\n")
	var mf ManagedFile
	for _, row := range f.opts.Lock.Managed {
		if row.Kind == "hook" && row.Name == "greet" {
			mf = row
		}
	}
	incoming := []contract.ArtifactFile{{Path: "run.sh", Content: []byte(server)}}
	keep := func() {
		t.Helper()
		if _, _, err := keepEditedCopy(f.opts, mf, f.root, "global", "heal", incoming); err != nil {
			t.Fatal(err)
		}
	}
	keep()
	editFile(t, run, server) // written before the failure
	editFile(t, spec, "{}\n")
	keep()

	files := filepath.Join(f.copyDir("hook", "greet"), "files")
	if got := readFileString(t, filepath.Join(files, "run.sh")); got != "mine\n" {
		t.Errorf("run.sh copy = %q, want the edit", got)
	}
	if got := readFileString(t, filepath.Join(files, "hook.json")); got != "{}\n" {
		t.Errorf("hook.json copy = %q, want the later edit", got)
	}
}

// An artifact held for approval is not written: its copy stays pending.
func TestApply_HeldArtifactKeepsThePendingCopy(t *testing.T) {
	f := newBackupApply(t)
	run := filepath.Join(f.base, ".claude", "hooks", "greet", "run.sh")
	editFile(t, run, "mine\n")
	old := f.opts.Lock
	f.apply(t) // the new lock is dropped, as after a fatal error
	pending := filepath.Join(f.copyDir("hook", "greet"), backupPending)
	if err := os.WriteFile(pending, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	editFile(t, run, "partial\n")
	// The KB publishes a version of the hook nobody approved yet.
	editFile(t, filepath.Join(f.opts.KBRoots["wiki"], "hooks", "greet", "run.sh"), "#!/bin/sh\nexit 1\n")
	m, err := contract.BuildManifest(nil, f.opts.KBRoots, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.m, f.opts.Lock, f.opts.ApprovedMCP = m, old, nil

	res := f.apply(t)

	if len(res.NeedsApproval) == 0 {
		t.Fatalf("hook not held: %+v", res)
	}
	if _, err := os.Stat(pending); err != nil {
		t.Errorf("the copy was settled: %v", err)
	}
}

// A removal that stops part-way must not cost the copy of a file it deleted.
func TestKeepEditedCopies_PartialRemovalKeepsTheDeletedEdit(t *testing.T) {
	f := newBackupApply(t)
	hookDir := filepath.Join(f.base, ".claude", "hooks", "greet")
	run, spec := filepath.Join(hookDir, "run.sh"), filepath.Join(hookDir, "hook.json")
	editFile(t, run, "mine\n")
	editFile(t, spec, "{}\n")
	keep := func() {
		t.Helper()
		if _, err := KeepEditedCopies(f.opts.Lock, f.opts.Lock.Managed, f.opts.Provider, f.base, f.root, "global", false); err != nil {
			t.Fatal(err)
		}
	}
	keep()
	if err := os.Remove(run); err != nil {
		t.Fatal(err)
	}
	keep()

	if got := readFileString(t, filepath.Join(f.copyDir("hook", "greet"), "files", "run.sh")); got != "mine\n" {
		t.Errorf("run.sh copy = %q, want the edit", got)
	}
}

// The copy of an earlier, settled edit survives a removal of the unedited
// artifact that stops part-way and is retried.
func TestKeepEditedCopies_PartialRemovalOfAnUneditedArtifactKeepsTheOldCopy(t *testing.T) {
	f := newBackupApply(t)
	run := filepath.Join(f.base, ".claude", "hooks", "greet", "run.sh")
	server := readFileString(t, run)
	keep := func() {
		t.Helper()
		if _, err := KeepEditedCopies(f.opts.Lock, f.opts.Lock.Managed, f.opts.Provider, f.base, f.root, "global", false); err != nil {
			t.Fatal(err)
		}
	}
	// An earlier reconnect: copy the edit, write the server's bytes, settle.
	editFile(t, run, "mine\n")
	keep()
	editFile(t, run, server)
	if err := settleBackup(f.root, f.copyDir("hook", "greet")); err != nil {
		t.Fatal(err)
	}
	keep() // unedited: the removal that follows deletes one file and stops
	if err := os.Remove(run); err != nil {
		t.Fatal(err)
	}
	keep()

	if got := readFileString(t, filepath.Join(f.copyDir("hook", "greet"), "files", "run.sh")); got != "mine\n" {
		t.Errorf("run.sh copy = %q, want the edit", got)
	}
}

// An update of an unedited artifact that changed files and then failed must not
// let the retry put Cartographer's bytes over an earlier edit's copy.
func TestApply_FailedUpdateOfAnUneditedArtifactKeepsTheOldCopy(t *testing.T) {
	f := newBackupApply(t)
	editFile(t, f.skill, "mine\n")
	f.opts.Lock = f.apply(t).NewLock
	copied := filepath.Join(f.copyDir("skill", "runbooks"), "files", "SKILL.md")

	f.update(t)
	f.apply(t) // the new lock is dropped, as after a fatal error
	// The KB changes again before the retry, so the files are neither what the
	// lock records nor what is about to be written.
	f.update2(t, "Newest.")
	res := f.apply(t)

	if got := readFileString(t, copied); got != "mine\n" {
		t.Errorf("copy = %q, want the edit", got)
	}
	if len(res.EditedCopies) != 0 {
		t.Errorf("EditedCopies = %+v, want none", res.EditedCopies)
	}
}

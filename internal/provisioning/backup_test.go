package provisioning

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

type backupFixture struct {
	opts       ApplyOptions
	mf         ManagedFile
	root, dest string
}

// newBackupFixture materializes skill "s" with the given files in a temporary
// client directory and records their hash.
func newBackupFixture(t *testing.T, files map[string]string) *backupFixture {
	t.Helper()
	base := t.TempDir()
	rel := contract.DestDirScoped("skill", "s", configurator.ProviderClaudeCode, contract.ScopeGlobal)
	f := &backupFixture{root: filepath.Join(base, BackupDirName), dest: filepath.Join(base, rel)}
	var managed []ManagedFile
	for name, content := range files {
		f.write(t, name, content)
		managed = append(managed, ManagedFile{Kind: "skill", Name: "s", Path: filepath.ToSlash(filepath.Join(rel, name))})
	}
	hash, err := contentHashDirManaged(managed[0], f.dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range managed {
		managed[i].MaterializedHash = hash
	}
	f.mf = managed[0]
	f.opts = ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: Lock{Managed: managed}}
	return f
}

func (f *backupFixture) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(f.dest, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *backupFixture) keep(t *testing.T) EditedCopy {
	t.Helper()
	cp, ok, err := keepEditedCopy(f.opts, f.mf, f.root, "global", "heal", nil)
	if err != nil || !ok {
		t.Fatalf("keepEditedCopy: ok=%v err=%v", ok, err)
	}
	return cp
}

// backupTree maps every file under dir to its content.
func backupTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		data, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// AC-backup-before-restore-1
func TestKeepEditedCopy_CopiesOwnedFilesOnly(t *testing.T) {
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a", "scripts/run.sh": "b"})
	if _, ok, err := keepEditedCopy(f.opts, f.mf, f.root, "global", "heal", nil); ok || err != nil {
		t.Fatalf("a matching artifact: ok=%v err=%v", ok, err)
	}
	f.write(t, "SKILL.md", "edited\r\n")
	f.write(t, "foreign.txt", "not ours")
	before := backupTree(t, f.opts.BaseDir)
	cp := f.keep(t)

	got := backupTree(t, filepath.Join(cp.Dir, "files"))
	if len(got) != 2 || got["SKILL.md"] != "edited\r\n" || got["scripts/run.sh"] != "b" || cp.Files != 2 {
		t.Errorf("copy = %v (%+v)", got, cp)
	}
	origin, err := os.ReadFile(filepath.Join(cp.Dir, "ORIGIN.txt"))
	if err != nil || !strings.Contains(string(origin), "reason: heal") {
		t.Errorf("ORIGIN.txt = %q, %v", origin, err)
	}
	for path, content := range backupTree(t, f.opts.BaseDir) {
		if !strings.HasPrefix(path, BackupDirName+"/") && before[path] != content {
			t.Errorf("changed outside the folder: %s", path)
		}
	}
}

// AC-backup-before-restore-1
func TestKeepEditedCopy_ModesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits")
	}
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a", "scripts/run.sh": "b"})
	if err := os.Mkdir(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, "SKILL.md", "edited")
	f.keep(t)
	err := filepath.WalkDir(f.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %o, want %o", p, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// AC-backup-before-restore-2
func TestKeepEditedCopy_ReplacesThePreviousCopyWhole(t *testing.T) {
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a", "extra.md": "b"})
	f.write(t, "SKILL.md", "first")
	cp := f.keep(t)
	// The rewrite went through: a settled copy is replaced whole.
	if err := settleBackup(f.root, cp.Dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.dest, "extra.md")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "SKILL.md", "second")

	first := backupTree(t, cp.Dir)
	saved := writeBackupFile
	t.Cleanup(func() { writeBackupFile = saved })
	writeBackupFile = func(string, string, []byte, os.FileMode) error { return errors.New("disk full") }
	if _, ok, err := keepEditedCopy(f.opts, f.mf, f.root, "global", "heal", nil); ok || err == nil {
		t.Fatalf("a failing write: ok=%v err=%v", ok, err)
	}
	if got := backupTree(t, cp.Dir); got["files/SKILL.md"] != "first" || len(got) != len(first) {
		t.Errorf("the previous copy changed: %v", got)
	}

	writeBackupFile = saved
	f.keep(t)
	got := backupTree(t, filepath.Dir(cp.Dir))
	delete(got, "s/"+backupPending)
	if len(got) != 2 || got["s/files/SKILL.md"] != "second" || got["s/ORIGIN.txt"] == "" {
		t.Errorf("after the second copy: %v", got)
	}
}

// AC-backup-before-restore-3
func TestKeepEditedCopy_SkipsALinkAndNamesIt(t *testing.T) {
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a", "data.md": "b", "gone.md": "c"})
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"data.md": secret, "gone.md": secret + "-missing"} {
		path := filepath.Join(f.dest, name)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	cp := f.keep(t)
	if got := backupTree(t, filepath.Join(cp.Dir, "files")); len(got) != 1 || got["SKILL.md"] != "a" {
		t.Errorf("copy = %v", got)
	}
	if want := []string{"data.md (not a plain file)", "gone.md (not a plain file)"}; !slices.Equal(cp.Skipped, want) {
		t.Errorf("skipped = %v", cp.Skipped)
	}
}

// AC-backup-before-restore-3
func TestKeepEditedCopy_OverCapFileIsNamedNotFatal(t *testing.T) {
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a", "big.bin": "b"})
	f.write(t, "big.bin", strings.Repeat("x", backupMaxFile+1))
	cp := f.keep(t)
	if got := backupTree(t, filepath.Join(cp.Dir, "files")); len(got) != 1 || got["SKILL.md"] != "a" {
		t.Errorf("copied %d files", len(got))
	}
	if !slices.Equal(cp.Skipped, []string{"big.bin (too large)"}) {
		t.Errorf("skipped = %v", cp.Skipped)
	}
}

// AC-backup-before-restore-4
func TestKeepEditedCopy_SourceEnvIsLeftOut(t *testing.T) {
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a", skillSourceEnvFile: "b"})
	f.write(t, "SKILL.md", "edited")
	cp := f.keep(t)
	if got := backupTree(t, filepath.Join(cp.Dir, "files")); len(got) != 1 || got["SKILL.md"] != "edited" {
		t.Errorf("copy = %v", got)
	}
}

// AC-backup-before-restore-4
func TestKeepEditedCopy_NeverWritesInsideTheDestination(t *testing.T) {
	f := newBackupFixture(t, map[string]string{"SKILL.md": "a"})
	f.write(t, "SKILL.md", "edited")
	before := backupTree(t, f.opts.BaseDir)
	for _, root := range []string{f.dest, filepath.Join(filepath.Dir(f.dest), BackupDirName)} {
		if _, ok, err := keepEditedCopy(f.opts, f.mf, root, "global", "heal", nil); ok || err == nil {
			t.Errorf("root %s: ok=%v err=%v", root, ok, err)
		}
	}
	if got := backupTree(t, f.opts.BaseDir); len(got) != len(before) {
		t.Errorf("written: %v", got)
	}
}

func TestBackupDirFor_NamesAreSafeSegments(t *testing.T) {
	root := t.TempDir()
	got := backupDirFor(root, "a/b", "global", "skill", "..")
	if want := filepath.Join(root, "a%2Fb", "global", "skill", "%2E%2E"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	ws := filepath.Base(filepath.Dir(filepath.Dir(backupDirFor(root, "p", t.TempDir(), "skill", "s"))))
	if !strings.HasPrefix(ws, "ws-") || len(ws) != 15 {
		t.Errorf("workspace segment %q", ws)
	}
}

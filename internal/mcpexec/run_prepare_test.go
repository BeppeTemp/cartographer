package mcpexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const runScriptBody = "#!/bin/sh\necho {{repo:kb-a}}\n"

func runSkill(source string) contract.Artifact {
	return contract.Artifact{
		Kind: "skill", Name: "deploy", Source: source,
		Files: []contract.ArtifactFile{
			{Path: "SKILL.md", Content: []byte("---\nname: deploy\n---\nbody\n")},
			{Path: "scripts/go.sh", Content: []byte(runScriptBody), Executable: true},
			{Path: "scripts/plain.sh", Content: []byte("echo x\n")},
		},
	}
}

type runFixture struct {
	deps    RunDeps
	arts    []contract.Artifact
	judged  []contract.Artifact
	stands  bool
	client  string
	tmpdir  string
	manifst int
}

func newRunFixture(t *testing.T) *runFixture {
	f := &runFixture{stands: true, client: t.TempDir(), tmpdir: t.TempDir()}
	t.Setenv("TMPDIR", f.tmpdir)
	f.arts = []contract.Artifact{runSkill("kb:kb-a")}
	f.deps = RunDeps{
		GOOS:      "linux",
		ClientDir: f.client,
		Manifest: func(_ context.Context, kb string) ([]contract.Artifact, error) {
			f.manifst++
			return f.arts, nil
		},
		ApprovalStands: func(a contract.Artifact) bool {
			f.judged = append(f.judged, a)
			return f.stands
		},
	}
	return f
}

func assertRefusal(t *testing.T, f *runFixture, ref string) {
	t.Helper()
	p, err := PrepareRun(context.Background(), f.deps, ref)
	var r *RunRefusal
	if !errors.As(err, &r) || r.Status() != 125 || !strings.HasPrefix(err.Error(), "cartographer run: ") || p != nil {
		t.Fatalf("%s: want a 125 refusal, got %v", ref, err)
	}
	assertNoRunDir(t, f)
}

// assertNoRunDir: nothing is left under the client directory after a refusal.
func assertNoRunDir(t *testing.T, f *runFixture) {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(f.client, ".cartographer", "run"))
	if len(ents) != 0 {
		t.Fatalf("a run directory was left behind: %v", ents)
	}
}

// AC-secrets-run-34
func TestPrepareRunRefusals(t *testing.T) {
	for name, ref := range map[string]string{
		"absolute":      "kb-a/deploy//scripts/go.sh",
		"dotdot":        "kb-a/deploy/scripts/../scripts/go.sh",
		"hidden":        "kb-a/deploy/.hidden/go.sh",
		"case":          "kb-a/deploy/scripts/GO.sh",
		"no exec bit":   "kb-a/deploy/scripts/plain.sh",
		"unknown file":  "kb-a/deploy/scripts/none.sh",
		"unknown skill": "kb-a/other/scripts/go.sh",
		"other kb":      "kb-b/deploy/scripts/go.sh",
		"short":         "kb-a/deploy",
	} {
		t.Run(name, func(t *testing.T) {
			f := newRunFixture(t)
			assertRefusal(t, f, ref)
			if len(f.judged) != 0 {
				t.Fatal("approval asked for a refused reference")
			}
		})
	}
	ref := "kb-a/deploy/scripts/go.sh"
	t.Run("ancestor kb skill", func(t *testing.T) {
		f := newRunFixture(t)
		f.arts = []contract.Artifact{runSkill("kb:parent")}
		assertRefusal(t, f, ref)
	})
	t.Run("bundle skill", func(t *testing.T) {
		f := newRunFixture(t)
		f.arts = []contract.Artifact{runSkill("bundle")}
		assertRefusal(t, f, ref)
	})
	t.Run("built in", func(t *testing.T) {
		f := newRunFixture(t)
		f.arts[0].BuiltIn = true
		assertRefusal(t, f, ref)
	})
	t.Run("derived", func(t *testing.T) {
		f := newRunFixture(t)
		d := runSkill("kb:kb-a")
		d.DerivedFrom = &contract.DerivedFrom{Kind: "agent", Name: "deploy"}
		f.arts = []contract.Artifact{d}
		assertRefusal(t, f, ref)
	})
	t.Run("windows", func(t *testing.T) {
		f := newRunFixture(t)
		f.deps.GOOS = "windows"
		assertRefusal(t, f, ref)
		if f.manifst != 0 {
			t.Fatal("the manifest was fetched on windows")
		}
	})
	t.Run("manifest error", func(t *testing.T) {
		f := newRunFixture(t)
		f.deps.Manifest = func(context.Context, string) ([]contract.Artifact, error) { return nil, errors.New("down") }
		assertRefusal(t, f, ref)
	})
	t.Run("not approved", func(t *testing.T) {
		f := newRunFixture(t)
		f.stands = false
		_, err := PrepareRun(context.Background(), f.deps, ref)
		if err == nil || !strings.Contains(err.Error(), "cartographer approve skill deploy --kb kb-a") {
			t.Fatalf("got %v", err)
		}
		assertNoRunDir(t, f)
	})
}

// AC-secrets-run-35
func TestPrepareRunHashesTheBytesItWrites(t *testing.T) {
	f := newRunFixture(t)
	// The manifest claims the approved hash while its files differ.
	f.arts[0].ContentHash = "approved-hash"
	f.deps.ApprovalStands = func(a contract.Artifact) bool {
		f.judged = append(f.judged, a)
		return a.ContentHash == "approved-hash"
	}
	assertRefusal(t, f, "kb-a/deploy/scripts/go.sh")
	if got, want := f.judged[0].ContentHash, contract.HashArtifactFiles(f.arts[0].Files); got != want {
		t.Fatalf("judged hash %s, files hash %s", got, want)
	}
	if f.judged[0].ApprovalHash != contract.ApprovalHashFiles("skill", f.arts[0].Files) {
		t.Fatal("approval hash was not recomputed from the files")
	}
}

// AC-secrets-run-36
func TestPrepareRunAuthorizesOnlyThroughApprovalStands(t *testing.T) {
	f := newRunFixture(t)
	// A body-only edit: the content hash moved, the helper says it stands.
	f.stands = true
	f.arts[0].ContentHash = "stale"
	p, err := PrepareRun(context.Background(), f.deps, "kb-a/deploy/scripts/go.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Cleanup()
	if len(f.judged) != 1 || f.judged[0].Name != "deploy" || f.judged[0].Source != "kb:kb-a" {
		t.Fatalf("judged %+v", f.judged)
	}
	src, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(src), "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "//") {
			continue
		}
		if strings.Contains(l, ".ContentHash") && !strings.Contains(l, "judged.ContentHash =") {
			// reading a stored hash anywhere else would be a second judge
			t.Fatalf("run.go compares ContentHash: %s", l)
		}
	}
}

// AC-secrets-run-37
func TestPrepareRunMaterializesPrivately(t *testing.T) {
	f := newRunFixture(t)
	p, err := PrepareRun(context.Background(), f.deps, "kb-a/deploy/scripts/go.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Dir, filepath.Join(f.client, ".cartographer", "run")+string(filepath.Separator)) {
		t.Fatalf("dir %s not under the client directory", p.Dir)
	}
	if strings.HasPrefix(p.Dir, f.tmpdir) {
		t.Fatal("dir is under TMPDIR")
	}
	got, err := os.ReadFile(p.ScriptPath)
	if err != nil || string(got) != runScriptBody {
		t.Fatalf("script %q %v: placeholders must reach the directory unexpanded", got, err)
	}
	if _, err := os.Stat(filepath.Join(p.Dir, "SKILL.md")); err != nil {
		t.Fatal("the whole skill is written:", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(p.Dir); fi.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode %v", fi.Mode().Perm())
		}
		if fi, _ := os.Stat(p.ScriptPath); fi.Mode().Perm()&0o100 == 0 {
			t.Fatalf("script mode %v", fi.Mode().Perm())
		}
		if fi, _ := os.Stat(filepath.Join(p.Dir, "scripts", "plain.sh")); fi.Mode().Perm()&0o100 != 0 {
			t.Fatal("a non-executable file became executable")
		}
	}
	p.Cleanup()
	p.Cleanup()
	if _, err := os.Stat(p.Dir); !os.IsNotExist(err) {
		t.Fatalf("dir survived Cleanup: %v", err)
	}
}

func TestPrepareRunRefusesALinkedClientDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	f := newRunFixture(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(f.client, ".cartographer")); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareRun(context.Background(), f.deps, "kb-a/deploy/scripts/go.sh"); err == nil {
		t.Fatal("a linked .cartographer directory was followed")
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Fatal("something was written through the link")
	}
}

// A first segment is a server only when the client says so: a script may have
// folders, and a KB may carry the name of a server.
func TestSplitRunRefServer(t *testing.T) {
	isServer := func(name string) bool { return name == "work" }
	for ref, want := range map[string][3]string{
		"work/kb-a/deploy/scripts/go.sh": {"work/kb-a", "deploy", "scripts/go.sh"},
		"work/kb-a/deploy/go.sh":         {"work/kb-a", "deploy", "go.sh"},
		"kb-a/deploy/scripts/go.sh":      {"kb-a", "deploy", "scripts/go.sh"},
		// Too short to carry a server.
		"work/deploy/go.sh": {"work", "deploy", "go.sh"},
	} {
		kb, skill, script, err := splitRunRef(ref, isServer)
		if got := [3]string{kb, skill, script}; err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", ref, got, err, want)
		}
	}
}

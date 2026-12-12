package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// foreignRepo makes a KB-shaped folder under dir that is a code repository: the
// KB files only a KB owns are removed and a manifest is added. withPage adds a
// concept page.
func foreignRepo(t *testing.T, dir, name, manifest string, withPage bool) string {
	t.Helper()
	root := filepath.Join(dir, name)
	if _, err := kb.Init(root); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"instructions.md", "settings.yaml"} {
		if err := os.Remove(filepath.Join(root, f)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, manifest), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if withPage {
		if err := os.MkdirAll(filepath.Join(root, "data", "notes"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "data", "notes", "page.md"), []byte("# page\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func foreignCfg(data string, specs ...config.KBSpec) *config.Config {
	cfg := config.Default()
	cfg.Data = data
	cfg.HTTP = "127.0.0.1:0"
	cfg.KBs = specs
	return cfg
}

func bootForeign(t *testing.T, cfg *config.Config) kbBootstrap {
	t.Helper()
	captureLog(t)
	t.Setenv("K_SERVICE", "")
	bs := bootstrapKBs(cfg, func(string) {})
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	return bs
}

// AC-foreign-tree-4: a discovered code repository with a skeleton-only data/ is
// not mounted and is reported with a reason that names no path.
func TestForeignSkeletonIsNotMounted(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	foreignRepo(t, data, "code-repo", "go.mod", false)
	if _, err := kb.Init(filepath.Join(data, "kb-ok")); err != nil {
		t.Fatal(err)
	}
	exclude := filepath.Join(data, "code-repo", ".git", "info", "exclude")
	before, _ := os.ReadFile(exclude)
	bs := bootForeign(t, foreignCfg(data))
	if len(bs.names) != 1 || bs.names[0] != "kb-ok" {
		t.Fatalf("mounted %v, want only kb-ok", bs.names)
	}
	sk, ok := bs.skipped.Lookup("code-repo")
	if !ok || !strings.HasPrefix(sk.Reason, "foreign_tree") || strings.Contains(sk.Reason, data) {
		t.Errorf("skipped = %+v", sk)
	}
	after, _ := os.ReadFile(exclude)
	if string(after) != string(before) {
		t.Errorf("the skipped repository was opened: .git/info/exclude changed:\n%s", after)
	}
}

// AC-foreign-tree-5: kbs[].allow_foreign with the folder's name and no remote
// mounts it, and the entry produces no "no remote" warning.
func TestAllowForeignMountsTheDiscoveredFolder(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	foreignRepo(t, data, "code-repo", "go.mod", false)
	bs := bootForeign(t, foreignCfg(data, config.KBSpec{Name: "code-repo", AllowForeign: true}))
	if len(bs.names) != 1 || bs.names[0] != "code-repo" {
		t.Fatalf("mounted %v, want code-repo", bs.names)
	}
}

// A foreign tree with real pages is mounted.
func TestForeignTreeWithPagesIsMounted(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	foreignRepo(t, data, "code-repo", "package.json", true)
	bs := bootForeign(t, foreignCfg(data))
	if len(bs.names) != 1 || bs.names[0] != "code-repo" {
		t.Fatalf("mounted %v, want code-repo", bs.names)
	}
}

// AC-foreign-tree-6: a --kb folder holding go.mod is mounted without judgement.
func TestExplicitKBPathIsNeverJudged(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	root := foreignRepo(t, t.TempDir(), "dev-checkout", "go.mod", false)
	cfg := foreignCfg("", config.KBSpec{Path: root})
	bs := bootForeign(t, cfg)
	if len(bs.names) != 1 {
		t.Fatalf("mounted %v, want the --kb folder", bs.names)
	}
	if r := foreignReasonFor(cfg, kbMount{Path: root, Name: "dev-checkout"}, judgeMount(kbMount{Path: root, Name: "dev-checkout"})); r != "" {
		t.Errorf("an unjudged mount was refused: %q", r)
	}
}

// AC-foreign-tree-7: a KB root with instructions.md, a Makefile and a CI config mounts.
func TestKBWithMakefileAndCIMounts(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	root := filepath.Join(data, "kb-a")
	if _, err := kb.Init(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"Makefile", filepath.Join(".github", "workflows", "ci.yml")} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bs := bootForeign(t, foreignCfg(data))
	if len(bs.names) != 1 || bs.names[0] != "kb-a" {
		t.Fatalf("mounted %v, want kb-a", bs.names)
	}
}

// AC-foreign-tree-12: over stdio the refusal is fatal (bootstrapKBs calls
// log.Fatalf when cfg.HTTP is empty, on exactly this reason), and allow_foreign
// lets the tree mount. The decision is tested through the extracted check.
func TestForeignSkeletonReasonDecidesTheStdioRefusal(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	root := foreignRepo(t, data, "code-repo", "go.mod", false)
	cfg := foreignCfg(data)
	cfg.HTTP = ""
	m := kbMount{Path: root, Name: "code-repo", Discovered: true, Judged: true}
	if r := foreignReasonFor(cfg, m, judgeMount(m)); !strings.Contains(r, "foreign_tree") || strings.Contains(r, data) {
		t.Errorf("reason = %q", r)
	}
	cfg.KBs = []config.KBSpec{{Name: "code-repo", AllowForeign: true}}
	if r := foreignReasonFor(cfg, m, judgeMount(m)); r != "" {
		t.Errorf("allowed tree refused: %q", r)
	}
}

// A mounted code repository carries its verdict on the KB (kb_status reads it);
// an ordinary KB carries none.
func TestMountedForeignTreeKeepsItsVerdict(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	foreignRepo(t, data, "paged", "package.json", true)
	foreignRepo(t, data, "allowed", "go.mod", false)
	if _, err := kb.Init(filepath.Join(data, "kb-ok")); err != nil {
		t.Fatal(err)
	}
	bs := bootForeign(t, foreignCfg(data, config.KBSpec{Name: "allowed", AllowForeign: true}))
	byName := map[string]*kb.KB{}
	for i, n := range bs.names {
		byName[n] = bs.kbs[i]
	}
	if ft, ok := byName["paged"].ForeignTree(); !ok || ft.ScaffoldOnly || ft.Allowed {
		t.Errorf("paged = %+v, %v", ft, ok)
	}
	if ft, ok := byName["allowed"].ForeignTree(); !ok || !ft.ScaffoldOnly || !ft.Allowed {
		t.Errorf("allowed = %+v, %v", ft, ok)
	}
	if _, ok := byName["kb-ok"].ForeignTree(); ok {
		t.Error("an ordinary KB carries a foreign verdict")
	}
}

package kb

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// ignoreGlobally points git at a global configuration whose core.excludesFile
// holds build/ and *.log, and returns that file.
func ignoreGlobally(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	excludes := filepath.Join(dir, "global-ignore")
	config := filepath.Join(dir, "gitconfig")
	for path, content := range map[string]string{
		excludes: "build/\n*.log\n",
		config: "[user]\n\tname = user\n\temail = user@example.com\n[core]\n\texcludesFile = " +
			filepath.ToSlash(excludes) + "\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	return excludes
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// AC-ignored-path-writes-1
// AC-ignored-path-writes-3
func TestWritesToAnIgnoredPathAreRefused(t *testing.T) {
	excludes := ignoreGlobally(t)
	k, _ := initGitKB(t)
	// An expanded page for the asset, and a flat one to expand.
	for _, id := range []okf.ConceptID{"notes/owner", "notes/flat"} {
		if _, err := k.WriteConcept(id, noteFM("Uno"), "# Uno\n", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.ExpandConcept("notes/owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	// Rules no global pattern of this test covers: the expansion and dashboard.
	if err := os.WriteFile(filepath.Join(k.Root, ".gitignore"), []byte("/data/notes/flat/\n/dashboards/\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		write func() error
		rule  string
	}{
		"page": {func() error {
			_, err := k.WriteConcept("build/uno", noteFM("Uno"), "# Uno\n", "")
			return err
		}, `"build/"`},
		"batch": {func() error {
			_, err := k.WriteConceptBatch([]BatchWriteOp{
				{ID: "notes/good", FM: noteFM("Uno"), Body: "# Good\n"},
				{ID: "build/uno", FM: noteFM("Uno"), Body: "# Uno\n"},
			}, "batch", nil)
			return err
		}, `"build/"`},
		"map":       {func() error { return k.CreateMap("build", "Build", "map", nil) }, `"build/"`},
		"expansion": {func() error { return k.ExpandConcept("notes/flat") }, `"/data/notes/flat/"`},
		"asset": {func() error {
			_, err := k.WriteAsset("notes/owner", "server.log", []byte("x\n"), "", nil)
			return err
		}, `"*.log"`},
		"dashboard": {func() error { return k.WriteDashboard("main", []byte("x: 1\n")) }, `"/dashboards/"`},
	} {
		t.Run(name, func(t *testing.T) {
			status := func() string { return gitOutput(t, k.Root, "status", "--porcelain", "--ignored") }
			before := status()
			err := tc.write()
			if !errors.Is(err, ErrIgnoredPath) {
				t.Fatalf("error = %v, want ErrIgnoredPath", err)
			}
			if !strings.Contains(err.Error(), tc.rule) {
				t.Errorf("error %q does not name the rule %s", err, tc.rule)
			}
			if strings.Contains(err.Error(), filepath.ToSlash(excludes)) || strings.Contains(err.Error(), k.Root) {
				t.Errorf("error %q carries a path of the server", err)
			}
			if after := status(); after != before {
				t.Errorf("tree changed:\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

// AC-ignored-path-writes-2
func TestATrackedPageUnderAnIgnoredFolderIsWritten(t *testing.T) {
	ignoreGlobally(t)
	k, _ := initGitKB(t)
	page := filepath.Join(k.DataRoot(), "build", "uno.md")
	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte("---\ntype: Note\ntitle: Uno\n---\nold\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, k.Root, "add", "-f", "data/build/uno.md")
	gitOutput(t, k.Root, "commit", "-m", "test: track")

	if _, err := k.WriteConcept("build/uno", noteFM("Uno"), "new\n", ""); err != nil {
		t.Fatalf("WriteConcept: %v", err)
	}
	if _, err := k.CommitOpAs("test: update", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := gitOutput(t, k.Root, "show", "HEAD:data/build/uno.md"); !strings.Contains(got, "new") {
		t.Errorf("the commit does not hold the write: %q", got)
	}
}

// AC-ignored-path-writes-3
func TestCheckCommittable_NamesTheRule(t *testing.T) {
	excludes := ignoreGlobally(t)
	k, _ := initGitKB(t)
	if err := os.WriteFile(filepath.Join(k.Root, ".gitignore"), []byte("draft-*\n!draft-kept.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	abs := func(name string) string { return filepath.Join(k.DataRoot(), name) }
	for name, want := range map[string]string{
		"draft-one.md": `data/draft-one.md would not be saved, because the rule "draft-*" in .gitignore, line 1 `,
		"perché.log":   `data/perché.log would not be saved, because the rule "*.log" in the git ignore file of the server's user (core.excludesFile)`,
	} {
		err := k.CheckCommittable(abs(name))
		if !errors.Is(err, ErrIgnoredPath) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", name, err, want)
		}
		if err != nil && strings.Contains(err.Error(), filepath.ToSlash(excludes)) {
			t.Errorf("%s: error %q names the global file", name, err)
		}
	}
	if err := k.CheckCommittable(abs("draft-kept.md")); err != nil {
		t.Errorf("a path taken back by ! is refused: %v", err)
	}

	plain := &KB{Root: t.TempDir()}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(plain.Root))
	if gitx.IsRepo(plain.Root) {
		t.Fatal("the folder is a repository")
	}
	if err := plain.CheckCommittable(filepath.Join(plain.Root, "a.log")); err != nil {
		t.Errorf("a folder that is not a repository has no rules: %v", err)
	}
}

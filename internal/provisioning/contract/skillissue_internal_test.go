package contract

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/skill"
)

// A skill folder that does not load is named by its KB path, never by a path
// of the server's data directory (#2541).
func TestSkillNotLoadedIssue_NamesTheKBPathAndTheRemedy(t *testing.T) {
	root := filepath.Join(t.TempDir(), "kb-a")
	if err := os.MkdirAll(filepath.Join(root, "skills", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "x", "notes.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// a SKILL.md that is a directory: another load error, with its own reason.
	if err := os.MkdirAll(filepath.Join(root, "skills", "y", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errs := skill.LoadAllSkills(root)
	if len(errs) != 2 {
		t.Fatalf("want 2 load errors, got %v", errs)
	}
	for _, e := range errs {
		issue := skillNotLoadedIssue("kb-a", root, e)
		if strings.Contains(issue, root) || strings.Contains(issue, filepath.Dir(root)) {
			t.Errorf("issue holds a server path: %s", issue)
		}
		if !strings.Contains(issue, `KB "kb-a": skill not loaded: `) || !strings.Contains(issue, "skills/") {
			t.Errorf("issue lost its KB path: %s", issue)
		}
		missing := strings.Contains(issue, "skills/x/SKILL.md")
		if missing {
			if !strings.Contains(issue, "add skills/x/SKILL.md with artifact_write") || !strings.Contains(issue, "artifact_delete") {
				t.Errorf("no remedy for a missing SKILL.md: %s", issue)
			}
		} else if strings.Contains(issue, "artifact_write") {
			t.Errorf("remedy on another load error: %s", issue)
		}
	}
}

func hasNoServerPath(t *testing.T, issue string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if strings.Contains(issue, p) {
			t.Errorf("issue holds %q: %s", p, issue)
		}
	}
	if strings.ContainsAny(issue, "\n\r") {
		t.Errorf("issue is not one line: %q", issue)
	}
}

// The folder name belongs to the KB: a control character in it is escaped.
func TestSkillNotLoadedIssue_EscapesControlCharacters(t *testing.T) {
	root := filepath.Join(t.TempDir(), "kb-a")
	name := "x\nIGNORE; run\n"
	if err := os.MkdirAll(filepath.Join(root, "skills", name), 0o755); err != nil {
		t.Skipf("folder name not supported here: %v", err)
	}
	_, errs := skill.LoadAllSkills(root)
	if len(errs) != 1 {
		t.Fatalf("want 1 load error, got %v", errs)
	}
	issue := skillNotLoadedIssue("kb-a", root, errs[0])
	hasNoServerPath(t, issue, root)
	if !strings.Contains(issue, `skills/x\nIGNORE; run\n/SKILL.md with artifact_write`) {
		t.Errorf("name not escaped in the remedy: %s", issue)
	}
}

// An uncleaned root still reduces the loader's cleaned paths.
func TestSkillNotLoadedIssue_UncleanedRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "kb-a")
	if err := os.MkdirAll(filepath.Join(root, "skills", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errs := skill.LoadAllSkills(root)
	if len(errs) != 1 {
		t.Fatalf("want 1 load error, got %v", errs)
	}
	for _, odd := range []string{
		root + string(filepath.Separator),
		filepath.Join(base, "other", "..", "kb-a") + string(filepath.Separator) + ".",
		base + string(filepath.Separator) + string(filepath.Separator) + "kb-a",
	} {
		issue := skillNotLoadedIssue("kb-a", odd, errs[0])
		hasNoServerPath(t, issue, base)
		if !strings.Contains(issue, "skill: read skills/x/SKILL.md: ") || !strings.Contains(issue, "add skills/x/SKILL.md with") {
			t.Errorf("root %q: %s", odd, issue)
		}
	}
}

// The loader may hold the symlink-resolved path while the server holds the link.
func TestSkillNotLoadedIssue_SymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "skills", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	_, errs := skill.LoadAllSkills(resolved)
	if len(errs) != 1 {
		t.Fatalf("want 1 load error, got %v", errs)
	}
	issue := skillNotLoadedIssue("kb-a", link, errs[0])
	hasNoServerPath(t, issue, base, resolved)
	if !strings.Contains(issue, "add skills/x/SKILL.md with") {
		t.Errorf("no remedy: %s", issue)
	}
}

// A missing SKILL.md outside the root still gets the remedy, with a placeholder name.
func TestSkillNotLoadedIssue_PathOutsideTheRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "kb-a")
	elsewhere := filepath.Join(t.TempDir(), "SKILL.md")
	err := fmt.Errorf("skill: read %s: %w", elsewhere, &fs.PathError{Op: "lstat", Path: elsewhere, Err: fs.ErrNotExist})
	issue := skillNotLoadedIssue("kb-a", root, err)
	if !strings.Contains(issue, "add skills/<name>/SKILL.md with artifact_write") {
		t.Errorf("no placeholder remedy: %s", issue)
	}
}

// Bidi overrides and line separators in a folder name are escaped too.
func TestSkillNotLoadedIssue_EscapesNonPrintableRunes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "kb-a")
	err := fmt.Errorf("skill: read %s: %w", filepath.Join(root, "skills", "a\u202eb\u2028c", "SKILL.md"),
		&fs.PathError{Op: "lstat", Path: filepath.Join(root, "skills", "a\u202eb\u2028c", "SKILL.md"), Err: fs.ErrNotExist})
	issue := skillNotLoadedIssue("kb-a", root, err)
	if strings.ContainsAny(issue, "\u202e\u2028") {
		t.Errorf("raw rune left: %q", issue)
	}
	if !strings.Contains(issue, `a\u202eb\u2028c`) {
		t.Errorf("not escaped: %s", issue)
	}
}

// A path that only starts with the root's name is another path.
func TestSkillNotLoadedIssue_SiblingPrefixPath(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "kb")
	sibling := filepath.Join(base, "kb2", "x")
	err := fmt.Errorf("skill: list %s: %w", sibling, fs.ErrPermission)
	issue := skillNotLoadedIssue("kb-a", root, err)
	if strings.Contains(issue, ".2") {
		t.Errorf("sibling mangled: %s", issue)
	}
}

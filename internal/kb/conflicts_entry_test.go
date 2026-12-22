package kb

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

const editedPage = "---\ntype: Note\n---\nedited\n"

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func listIDs(t *testing.T, k *KB) string {
	t.Helper()
	cs, err := k.ListConflicts()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range cs {
		ids = append(ids, c.ConceptID)
	}
	return strings.Join(ids, ",")
}

func TestConflictRegistryUsesOnlyEntriesThatNameAFileOfTheKB(t *testing.T) {
	t.Parallel()
	k, _, _, _, _ := setupDivergedKB(t)
	entry := func(id, path, kind string) string {
		return `{"concept_id":"` + id + `","path":"` + path + `","kind":"` + kind + `"}`
	}
	artifact := func(path string) string { return entry(path, path, ConflictKindArtifact) }
	used := []string{
		entry("foo", "data/foo.md", ""),
		entry("m/c", "data/m/c/index.md", ""),
		entry("data/log.md", "data/log.md", ConflictKindReserved),
		artifact("skills/s/SKILL.md"),
		artifact(".gitattributes"),
	}
	skipped := []string{
		artifact("../x"), artifact("skills/../../x"), artifact("/etc/x"), artifact("./x"), artifact("."),
		artifact(".git/config"), artifact(".GIT/hooks/x"), artifact("skills/.git/x"), artifact(".git./config"), artifact("GIT~1/config"),
		artifact(".cartographer/usage.json"), artifact(".Cartographer/x"),
		entry("bar", "data/foo.md", ""),
		entry("foo", "", ""),
		entry("data/foo.md", "data/foo.md", ConflictKindArtifact),
		entry("x", "skills/x", ConflictKindReserved),
		entry("skills/x", "skills/x", "other"),
		`{"concept_id":"foo","path":"data/foo.md","remote_sha":"--all"}`,
	}
	want := "foo,m/c,data/log.md,skills/s/SKILL.md,.gitattributes"
	// A `\` separates paths on Windows and is part of a name elsewhere.
	if runtime.GOOS == "windows" {
		skipped = append(skipped, artifact(`skills\\..\\x`))
	} else {
		used = append(used, entry(`a\\b`, `data/a\\b.md`, ""))
		want += `,a\b`
		if err := k.stageResolved(`data/a\b.md`, editedPage, true); err != nil {
			t.Fatalf("stageResolved of a name with a backslash: %v", err)
		}
	}
	writeFile(t, k.Root, ".cartographer/conflicts.json", "["+strings.Join(append(used, skipped...), ",")+"]")
	if got := listIDs(t, k); got != want {
		t.Fatalf("used entries = %q, want %q", got, want)
	}
}

func TestFinalizeConflictsStagesTheFilesOfTheKB(t *testing.T) {
	t.Parallel()
	k, localSHA, remoteSHA, branch, _ := setupDivergedKB(t)
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(k.Root, "linked")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	for _, p := range []string{"linked/x", "linked/deep/x", "../x", ".git/x"} {
		if err := k.stageResolved(p, "content", true); err == nil {
			t.Errorf("stageResolved(%q) = nil, want an error", p)
		}
	}
	mustRegisterFoo(t, k, localSHA, remoteSHA, branch)
	if err := k.RegisterConflict(Conflict{ConceptID: "linked/x", Path: "linked/x", Kind: ConflictKindArtifact, LocalSHA: localSHA, RemoteSHA: remoteSHA}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"linked/x", "foo"} {
		if err := k.RecordResolution(id, "edit", editedPage); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.FinalizeConflicts(); err == nil {
		t.Fatal("FinalizeConflicts = nil, want an error: linked/x is no file of the KB")
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Fatalf("other folder = %v, %v, want it empty", entries, err)
	}
}

// The server's own reconciliation of reserved files stages files of the KB, as
// the resolution of an entry does.
func TestAutoResolveReservedStagesTheFilesOfTheKB(t *testing.T) {
	t.Parallel()
	k, localSHA, remoteSHA, _, _ := setupDivergedKB(t)
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(k.Root, "linked")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	writeFile(t, k.Root, ".git/info/exclude", "linked\n.cartographer/\n.cartographer.lock\n")
	rce := &gitx.RebaseConflictError{LocalSHA: localSHA, RemoteSHA: remoteSHA, Files: []string{"linked/log.md"}}
	if err := k.autoResolveReserved(rce); err == nil {
		t.Fatal("autoResolveReserved = nil, want an error: linked/log.md is no file of the KB")
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Fatalf("other folder = %v, %v, want it empty", entries, err)
	}
}

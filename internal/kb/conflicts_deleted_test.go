package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deletedSideKB is a KB whose files conflict because one side changed them and
// the other (deletedIn: "local" or "remote") deleted them, all registered (#2900).
func deletedSideKB(t *testing.T, deletedIn string, files ...string) *KB {
	t.Helper()
	root := t.TempDir()
	k, err := Init(root)
	if err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		for _, f := range files {
			abs := filepath.Join(root, filepath.FromSlash(f))
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte("---\ntype: Note\n---\n"+text+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		tgit(t, root, "add", "-A")
		tgit(t, root, "commit", "-m", text)
	}
	side := func(name string) string {
		if name == deletedIn {
			for _, f := range files {
				tgit(t, root, "rm", "-q", f)
			}
			tgit(t, root, "commit", "-m", name+" deletes")
		} else {
			write(name)
		}
		return tgit(t, root, "rev-parse", "HEAD")
	}
	write("base")
	branch := tgit(t, root, "rev-parse", "--abbrev-ref", "HEAD")
	tgit(t, root, "checkout", "-q", "-b", "remoteline")
	remoteSHA := side("remote")
	tgit(t, root, "checkout", "-q", branch)
	localSHA := side("local")
	for _, f := range files {
		if IsReservedPath(f) {
			continue // resolved with the concepts, never registered beside them
		}
		c := Conflict{ConceptID: f, Path: f, Kind: ConflictKindArtifact, LocalSHA: localSHA, RemoteSHA: remoteSHA, Branch: branch, Files: files}
		if id, ok := GitPathToConceptID(f); ok {
			c.ConceptID, c.Kind = id, ""
		} else if id, ok := GitPathToExpandedConceptID(f); ok {
			c.ConceptID, c.Kind = id, ""
		}
		if err := k.RegisterConflict(c); err != nil {
			t.Fatal(err)
		}
	}
	return k
}

// #2900: the side that deleted the file is a side like the other one: choosing
// it deletes the file.
// AC-conflict-deleted-side-1
func TestFinalizeConflicts_TheChosenSideHasNoFile(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"data/notes/foo.md", "data/notes/foo/index.md", "skills/x/SKILL.md"} {
		for _, deletedIn := range []string{"local", "remote"} {
			for _, strategy := range []string{"ours", "theirs"} {
				t.Run(file+"/"+deletedIn+"/"+strategy, func(t *testing.T) {
					t.Parallel()
					k := deletedSideKB(t, deletedIn, file)
					cs, err := k.ListConflicts()
					if err != nil || len(cs) != 1 {
						t.Fatalf("registry = %+v, %v", cs, err)
					}
					if got := k.ConflictDeletedIn(cs[0]); got != deletedIn {
						t.Errorf("ConflictDeletedIn = %q, want %q", got, deletedIn)
					}
					if err := k.RecordResolution(cs[0].ConceptID, strategy, ""); err != nil {
						t.Fatal(err)
					}
					if _, err := k.FinalizeConflicts(); err != nil {
						t.Fatalf("FinalizeConflicts: %v", err)
					}
					wantFile := (strategy == "ours") == (deletedIn == "remote")
					_, serr := os.Stat(filepath.Join(k.Root, filepath.FromSlash(file)))
					if (serr == nil) != wantFile {
						t.Errorf("file present = %v, want %v", serr == nil, wantFile)
					}
					if tracked := tgit(t, k.Root, "ls-files", file) != ""; tracked != wantFile {
						t.Errorf("tracked = %v, want %v", tracked, wantFile)
					}
					if st := tgit(t, k.Root, "status", "--porcelain"); st != "" {
						t.Errorf("tree not clean: %q", st)
					}
					if cs, _ := k.ListConflicts(); len(cs) != 0 {
						t.Errorf("registry = %+v", cs)
					}
				})
			}
		}
	}
}

// Both sides have deleted the file by the time the last conflict is resolved:
// every strategy means the same, and no side is reported as the one that deleted.
// AC-conflict-deleted-side-2
func TestFinalizeConflicts_TheRemoteDeletesItToo(t *testing.T) {
	t.Parallel()
	for _, strategy := range []string{"ours", "theirs"} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			const skill, page = "skills/x/SKILL.md", "data/notes/foo.md"
			k := deletedSideKB(t, "local", skill, page)
			cs, _ := k.ListConflicts()
			branch, local := cs[0].Branch, cs[0].LocalSHA
			tgit(t, k.Root, "checkout", "-q", "remoteline")
			tgit(t, k.Root, "rm", "-q", skill)
			tgit(t, k.Root, "commit", "-m", "remote deletes it too")
			newer := tgit(t, k.Root, "rev-parse", "HEAD")
			tgit(t, k.Root, "checkout", "-q", branch)
			if err := k.RecordResolution(skill, strategy, ""); err != nil {
				t.Fatal(err)
			}
			// Only the page is detected again.
			if err := k.RegisterConflict(Conflict{ConceptID: "notes/foo", Path: page, LocalSHA: local, RemoteSHA: newer, Branch: branch}); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"notes/foo", skill} {
				if err := k.RecordResolution(id, strategy, ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := k.FinalizeConflicts(); err != nil {
				// The skill's remote version changed (it is gone): asked again.
				cs, _ := k.ListConflicts()
				for _, c := range cs {
					if got := k.ConflictDeletedIn(c); c.Path == skill && got != "" {
						t.Errorf("ConflictDeletedIn with both sides deleted = %q", got)
					}
				}
				if err := k.RecordResolution(skill, strategy, ""); err != nil {
					t.Fatal(err)
				}
				if _, err := k.FinalizeConflicts(); err != nil {
					t.Fatalf("FinalizeConflicts: %v", err)
				}
			}
			if got := tgit(t, k.Root, "ls-files", skill); got != "" {
				t.Errorf("%s is still tracked", skill)
			}
			if cs, _ := k.ListConflicts(); len(cs) != 0 {
				t.Errorf("registry = %+v", cs)
			}
		})
	}
}

func TestSameRemoteVersion_AbsentInBothIsTheSame(t *testing.T) {
	t.Parallel()
	k := deletedSideKB(t, "remote", "data/notes/foo.md")
	cs, _ := k.ListConflicts()
	tgit(t, k.Root, "checkout", "-q", "remoteline")
	if err := os.WriteFile(filepath.Join(k.Root, "data", "other.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tgit(t, k.Root, "add", "-A")
	tgit(t, k.Root, "commit", "-m", "another file")
	if newer := tgit(t, k.Root, "rev-parse", "HEAD"); !k.sameRemoteVersion("data/notes/foo.md", cs[0].RemoteSHA, newer) {
		t.Error("a file absent from both commits counts as changed")
	}
	if k.sameRemoteVersion("data/notes/foo.md", cs[0].RemoteSHA, "0000000000000000000000000000000000000000") {
		t.Error("a commit that cannot be read counts as the same")
	}
	bad := cs[0]
	bad.RemoteSHA, bad.ResolutionStrategy = "0000000000000000000000000000000000000000", "theirs"
	if got := k.ConflictDeletedIn(bad); got != "" {
		t.Errorf("ConflictDeletedIn on an unreadable commit = %q", got)
	}
	if _, _, err := k.resolvedContent(bad); err == nil {
		t.Error("an unreadable commit resolves instead of failing")
	}
}

// The registry side: a recorded resolution of a deleted file is still recorded
// when the conflict is detected again after a remote commit on other files.
// AC-conflict-deleted-side-3
func TestRegisterConflict_KeepsTheResolutionOfADeletedFile(t *testing.T) {
	t.Parallel()
	k := deletedSideKB(t, "remote", "data/notes/foo.md")
	if err := k.RecordResolution("notes/foo", "theirs", ""); err != nil {
		t.Fatal(err)
	}
	cs, _ := k.ListConflicts()
	c := cs[0]
	tgit(t, k.Root, "checkout", "-q", "remoteline")
	if err := os.WriteFile(filepath.Join(k.Root, "data", "other.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tgit(t, k.Root, "add", "-A")
	tgit(t, k.Root, "commit", "-m", "another file")
	c.RemoteSHA, c.ResolutionStrategy = tgit(t, k.Root, "rev-parse", "HEAD"), ""
	if err := k.RegisterConflict(c); err != nil {
		t.Fatal(err)
	}
	cs, _ = k.ListConflicts()
	if cs[0].ResolutionStrategy != "theirs" || cs[0].ResolutionDropped {
		t.Errorf("registry = %+v", cs[0])
	}
}

// A reserved file git cannot merge, present on both sides, still aborts the
// merge: keeping the local version would overwrite the remote change.
func TestFinalizeConflicts_AnUnmergeableReservedFileStillFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	k, err := Init(root)
	if err != nil {
		t.Fatal(err)
	}
	const index, page = "data/index.md", "data/notes/foo.md"
	commit := func(name, indexText string) string {
		for f, text := range map[string]string{index: indexText, page: "---\ntype: Note\n---\n" + name + "\n"} {
			abs := filepath.Join(root, filepath.FromSlash(f))
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		tgit(t, root, "add", "-A")
		tgit(t, root, "commit", "-m", name)
		return tgit(t, root, "rev-parse", "HEAD")
	}
	commit("base", "base\n")
	branch := tgit(t, root, "rev-parse", "--abbrev-ref", "HEAD")
	tgit(t, root, "checkout", "-q", "-b", "remoteline")
	remoteSHA := commit("remote", "remote\x00\n")
	tgit(t, root, "checkout", "-q", branch)
	localSHA := commit("local", "local\n")
	if err := k.RegisterConflict(Conflict{ConceptID: "notes/foo", Path: page, LocalSHA: localSHA, RemoteSHA: remoteSHA, Branch: branch}); err != nil {
		t.Fatal(err)
	}
	if err := k.RecordResolution("notes/foo", "ours", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.FinalizeConflicts(); err == nil || !strings.Contains(err.Error(), index) {
		t.Fatalf("FinalizeConflicts = %v, want a refusal naming %s", err, index)
	}
	if head := tgit(t, root, "rev-parse", "HEAD"); head != localSHA {
		t.Errorf("HEAD = %s, want nothing merged", head)
	}
	if cs, _ := k.ListConflicts(); len(cs) != 1 {
		t.Errorf("registry = %+v", cs)
	}
}

// A map descriptor the remote deleted, in conflict beside a page, is not in the
// registry: it must not block the resolution of the page.
// AC-conflict-deleted-side-4
func TestFinalizeConflicts_KeepsAReservedFileTheRemoteDeleted(t *testing.T) {
	t.Parallel()
	k := deletedSideKB(t, "remote", "data/notes/_map.md", "data/notes/foo.md")
	if err := k.RecordResolution("notes/foo", "ours", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.FinalizeConflicts(); err != nil {
		t.Fatalf("FinalizeConflicts: %v", err)
	}
	if got := tgit(t, k.Root, "ls-files", "data/notes"); got != "data/notes/_map.md\ndata/notes/foo.md" {
		t.Errorf("tracked = %q", got)
	}
}

package kb

import (
	"errors"
	"os"
	"testing"
)

const mergedBody = "---\ntype: Note\n---\nmerged\n"

func TestRegisterConflictDroppedFlagLastsUntilTheNextResolution(t *testing.T) {
	t.Parallel()
	k, localSHA, remoteSHA, branch, _ := setupDivergedKB(t)
	mustRegisterFoo(t, k, localSHA, remoteSHA, branch)
	if err := k.RecordResolution("foo", "ours", ""); err != nil {
		t.Fatal(err)
	}
	dropped := func() bool {
		t.Helper()
		cs, err := k.ListConflicts()
		if err != nil || len(cs) != 1 {
			t.Fatalf("ListConflicts = %+v, %v", cs, err)
		}
		return cs[0].ResolutionDropped
	}
	// localSHA holds another version of foo: it stands for a newer remote.
	for i := range 2 {
		mustRegisterFoo(t, k, localSHA, localSHA, branch)
		if !dropped() {
			t.Fatalf("flag not set after re-detection %d", i+1)
		}
	}
	if err := k.RecordResolution("foo", "ours", ""); err != nil {
		t.Fatal(err)
	}
	if dropped() {
		t.Fatal("flag not cleared by RecordResolution")
	}
}

// The entry left on an older commit may be the registry's first one: the merge
// is still of the newest, and only that entry's resolution is dropped.
func TestFinalizeConflictsDropsTheResolutionOfAStaleFirstEntry(t *testing.T) {
	t.Parallel()
	k, localSHA, remoteSHA, branch, fooPath := setupDivergedKB(t)
	tgit(t, k.Root, "checkout", "-f", "remoteline")
	if err := os.WriteFile(fooPath, []byte("newer remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tgit(t, k.Root, "commit", "-am", "second remote change")
	newSHA := tgit(t, k.Root, "rev-parse", "HEAD")
	tgit(t, k.Root, "checkout", branch)
	mustRegisterFoo(t, k, localSHA, remoteSHA, branch)
	if err := k.RegisterConflict(Conflict{ConceptID: "other", Path: "data/other.md", LocalSHA: localSHA, RemoteSHA: newSHA, Branch: branch}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"foo", "other"} {
		if err := k.RecordResolution(id, "ours", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.FinalizeConflicts(); !errors.Is(err, ErrResolutionDropped) {
		t.Fatalf("FinalizeConflicts = %v", err)
	}
	cs, err := k.ListConflicts()
	if err != nil || len(cs) != 2 || !cs[0].ResolutionDropped || cs[0].ResolutionStrategy != "" || cs[1].ResolutionStrategy != "ours" || cs[0].RemoteSHA != newSHA {
		t.Fatalf("registry = %+v, %v", cs, err)
	}
	if head := tgit(t, k.Root, "rev-parse", "HEAD"); head != localSHA {
		t.Fatalf("HEAD = %s, want %s: nothing merged", head, localSHA)
	}
}

// recordedThenRedetected records a resolution for foo, commits change on top of
// the remote line, detects the conflict again at that commit and returns the
// entry (#2907).
func recordedThenRedetected(t *testing.T, change func(root, fooPath string)) Conflict {
	t.Helper()
	k, localSHA, remoteSHA, branch, fooPath := setupDivergedKB(t)
	mustRegisterFoo(t, k, localSHA, remoteSHA, branch)
	if err := k.RecordResolution("foo", "edit", mergedBody); err != nil {
		t.Fatalf("RecordResolution: %v", err)
	}
	tgit(t, k.Root, "checkout", "-f", "remoteline")
	change(k.Root, fooPath)
	tgit(t, k.Root, "add", "-A")
	tgit(t, k.Root, "commit", "-m", "second remote change")
	newSHA := tgit(t, k.Root, "rev-parse", "HEAD")
	tgit(t, k.Root, "checkout", branch)
	mustRegisterFoo(t, k, localSHA, newSHA, branch)
	cs, err := k.ListConflicts()
	if err != nil || len(cs) != 1 || cs[0].RemoteSHA != newSHA {
		t.Fatalf("ListConflicts = %+v, %v", cs, err)
	}
	return cs[0]
}

func TestRegisterConflictKeepsResolutionWhenThePageIsUnchanged(t *testing.T) {
	t.Parallel()
	c := recordedThenRedetected(t, func(root, _ string) {
		if err := os.WriteFile(root+"/data/other.md", []byte("other\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if c.ResolutionStrategy != "edit" || c.ResolutionBody != mergedBody || c.ResolutionDropped {
		t.Fatalf("conflict = %+v, want the resolution kept", c)
	}
}

func TestRegisterConflictDropsResolutionWhenThePageIsUnreadable(t *testing.T) {
	t.Parallel()
	c := recordedThenRedetected(t, func(_, fooPath string) {
		if err := os.Remove(fooPath); err != nil {
			t.Fatal(err)
		}
	})
	if c.ResolutionStrategy != "" || c.ResolutionBody != "" || !c.ResolutionDropped {
		t.Fatalf("conflict = %+v, want the resolution dropped", c)
	}
}

func TestLoadConflictsWithoutDroppedFlag(t *testing.T) {
	t.Parallel()
	k, _, _, _, _ := setupDivergedKB(t)
	if err := k.ensureCartographerDir(); err != nil {
		t.Fatal(err)
	}
	old := `[{"concept_id":"foo","path":"data/foo.md","resolution_strategy":"ours"}]`
	if err := os.WriteFile(k.conflictsFilePath(), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	cs, err := k.ListConflicts()
	if err != nil || len(cs) != 1 || cs[0].ResolutionStrategy != "ours" || cs[0].ResolutionDropped {
		t.Fatalf("ListConflicts = %+v, %v", cs, err)
	}
}

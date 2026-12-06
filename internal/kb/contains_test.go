package kb

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const containsSettings = "contains:\n  - {name: kb-b, remote: git.example.com/org/b}\n"

// AC-kb-contains-1
func TestContainsParsesLikeDependsOn(t *testing.T) {
	t.Parallel()
	s, bad := keysOf(t, `
depends_on:
  - {name: core-kb, remote: git.example.com/org/core}
  - not-a-mapping
contains:
  - {name: kb-a, remote: "git@git.example.com:org/a.git"}
  - not-a-mapping
  - {name: kb-b}
  - {name: "bad name", remote: git.example.com/org/b}
  - {name: kb-d, remote: git.example.com/org/d, extra: 1}
  - {name: kb-a, remote: git.example.com/org/a2}
  - {name: kb-e, remote: git.example.com/org/e}
`)
	if !s.Has("contains") || !s.Has("depends_on") {
		t.Fatal("a key was dropped with its bad items")
	}
	got := s.Contained()
	want := []Relation{{Name: "kb-a", Remote: "git.example.com/org/a"}, {Name: "kb-e", Remote: "git.example.com/org/e"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("contained = %v, want %v", got, want)
	}
	if rels := s.Relations(); len(rels) != 1 || rels[0].Name != "core-kb" {
		t.Fatalf("depends_on items changed: %v", rels)
	}
	var keys []string
	for _, m := range bad {
		keys = append(keys, m.Key)
		if strings.HasPrefix(m.Key, "contains[") && !strings.HasSuffix(m.Reason, "; the item is ignored") {
			t.Errorf("%s: reason %q", m.Key, m.Reason)
		}
	}
	wantKeys := "depends_on[1],contains[1],contains[2],contains[3],contains[4],contains[5]"
	if strings.Join(keys, ",") != wantKeys {
		t.Errorf("findings = %v, want %s", keys, wantKeys)
	}
}

func TestContainsNotAListNullAndTwice(t *testing.T) {
	t.Parallel()
	for _, yml := range []string{"contains: kb-b\n", "contains: {name: kb-a}\n"} {
		s, bad := keysOf(t, yml)
		if s.Has("contains") || len(s.Contained()) != 0 || len(bad) != 1 || bad[0].Key != "contains" {
			t.Errorf("%q: has=%v bad=%v", yml, s.Has("contains"), bad)
		}
	}
	if s, bad := keysOf(t, "contains:\n"); len(s.Contained()) != 0 || len(bad) != 0 {
		t.Errorf("null: %v %v", s.Contained(), bad)
	}
	if s, bad := keysOf(t, "contains: []\ncontains: []\n"); !s.Has("contains") || len(bad) != 1 || !strings.Contains(bad[0].Reason, "declared twice") {
		t.Errorf("twice: bad=%v", bad)
	}
	// The same name in both keys is two independent declarations.
	s, bad := keysOf(t, "depends_on:\n  - {name: kb-a, remote: git.example.com/org/a}\ncontains:\n  - {name: kb-a, remote: git.example.com/org/a}\n")
	if len(bad) != 0 || len(s.Relations()) != 1 || len(s.Contained()) != 1 {
		t.Errorf("same name in both: bad=%v", bad)
	}
}

// AC-kb-contains-2
func TestContainsAtDefaultBranchOnly(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", containsSettings)
	commitRawSettings(t, bare, "work", "contains:\n  - {name: kb-x, remote: git.example.com/org/x}\n")
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	if err := os.WriteFile(filepath.Join(k.Root, SettingsFile), []byte("contains:\n  - {name: local-kb, remote: git.example.com/org/local}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []Relation{{Name: "kb-b", Remote: "git.example.com/org/b"}}
	if got, err := k.ContainsAt("refs/remotes/origin/main"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ContainsAt = %v, %v", got, err)
	}
	// A configured working branch does not widen what is read.
	k.setCanonical("work", BranchSourceSettings)
	if got, err := k.Contains(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Contains = %v, %v", got, err)
	}
}

// AC-kb-contains-2
func TestContainsSharesTheRelationsRead(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	old := relationsMaxAge
	relationsMaxAge = time.Hour
	t.Cleanup(func() { relationsMaxAge = old })
	k := newTestKB(t)
	commitSettingsHere(t, k, relSettings+containsSettings)
	k.forgetRelationsValidation()
	rels, err := k.Relations()
	if err != nil || len(rels) != 1 {
		t.Fatalf("Relations = %v, %v", rels, err)
	}
	base := relationsGitReads.Load()
	got, err := k.Contains()
	if err != nil || len(got) != 1 || got[0].Name != "kb-b" {
		t.Fatalf("Contains = %v, %v", got, err)
	}
	if n := relationsGitReads.Load() - base; n != 0 {
		t.Fatalf("Contains made %d git reads after Relations, want 0", n)
	}
	// The memo is not writable through a returned slice.
	got[0].Name = "changed"
	if again, _ := k.Contains(); again[0].Name != "kb-b" {
		t.Fatalf("the memo was written through the result: %v", again)
	}
}

// AC-kb-contains-2
func TestContainsErrors(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := newTestKB(t)
	if got, err := k.ContainsAt("no-such-ref"); err == nil {
		t.Fatalf("an unknown ref was read as none: %v", got)
	}
	if err := os.Rename(filepath.Join(k.Root, ".git"), filepath.Join(k.Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Contains(); err == nil {
		t.Fatalf("a broken repository was read as none: %v", got)
	}
	k2, _ := setupKBWithRemote(t) // a remote with no known default branch yet
	commitSettingsHere(t, k2, containsSettings)
	if got, err := k2.Contains(); !errors.Is(err, ErrRelationsRefUnknown) {
		t.Fatalf("Contains = %v, %v, want ErrRelationsRefUnknown", got, err)
	}
}

// AC-kb-contains-1: a contains item committed on the default branch is reported.
func TestSettingsFindingsReportContains(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	old := relationsMaxAge
	relationsMaxAge = 0
	t.Cleanup(func() { relationsMaxAge = old })
	k := newTestKB(t)
	commitSettingsHere(t, k, "contains:\n  - {name: kb-b}\n")
	var found bool
	for _, f := range k.SettingsFindings() {
		found = found || strings.HasPrefix(f, "contains[0]: ")
	}
	if !found {
		t.Fatalf("findings = %v, want a contains[0] one", k.SettingsFindings())
	}
}

package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/execbit"
)

func testStore(t *testing.T) Store { return Store{Root: filepath.Join(t.TempDir(), "plugins")} }

func goodDigest(t *testing.T) string {
	t.Helper()
	p, probs := ReadTree(goodTree(), testOpts)
	if len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	return p.Digest
}

func putGood(t *testing.T, s Store) string {
	t.Helper()
	if !execbit.Supported {
		t.Skip("the good tree has an executable hook; a host without the bit refuses it")
	}
	d := goodDigest(t)
	if err := s.Put("team-forks", goodTree(), d, testOpts); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestStoreRoundTrip(t *testing.T) {
	s := testStore(t)
	d := putGood(t, s)
	p, err := s.Open("team-forks", d, testOpts)
	if err != nil {
		t.Fatal(err)
	}
	if p.Digest != d || len(p.Files) != 6 {
		t.Errorf("read back %s with %d files", p.Digest, len(p.Files))
	}
	// Ignored entries are not stored.
	if _, err := os.Stat(filepath.Join(s.Root, "team-forks", d, "README.md")); err == nil {
		t.Error("README.md was stored")
	}
	// Putting it again keeps the directory.
	fi, _ := os.Stat(filepath.Join(s.Root, "team-forks", d))
	if err := s.Put("team-forks", goodTree(), d, testOpts); err != nil {
		t.Fatal(err)
	}
	fi2, _ := os.Stat(filepath.Join(s.Root, "team-forks", d))
	if !os.SameFile(fi, fi2) {
		t.Error("an existing digest directory was replaced")
	}
}

func TestStorePutRefusals(t *testing.T) {
	s := testStore(t)
	d := goodDigest(t)
	if err := s.Put("team-forks", goodTree(), strings.Repeat("0", 64), testOpts); err == nil {
		t.Error("a wrong digest was stored")
	}
	if err := s.Put("other-name", goodTree(), d, testOpts); err == nil {
		t.Error("a tree whose manifest names another plugin was stored")
	}
	if err := s.Put("team-forks", []TreeFile{tf("x", "y")}, d, testOpts); !errors.Is(err, ErrInvalid) {
		t.Errorf("an invalid tree: %v", err)
	}
	if entries, _ := os.ReadDir(s.Root); len(entries) != 0 {
		for _, e := range entries {
			if e.Name() != "" {
				t.Errorf("left behind: %s", e.Name())
			}
		}
	}
}

func TestStoreOpenErrors(t *testing.T) {
	s := testStore(t)
	d := goodDigest(t)
	if _, err := s.Open("team-forks", d, testOpts); !errors.Is(err, ErrNotFetched) {
		t.Errorf("empty store: %v", err)
	}
	putGood(t, s)
	skill := filepath.Join(s.Root, "team-forks", d, "skills", "helper", "notes.md")
	if err := os.WriteFile(skill, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("team-forks", d, testOpts); !errors.Is(err, ErrModified) {
		t.Errorf("edited byte: %v", err)
	}
	// A repair: Put replaces a corrupt directory of the same digest.
	if err := s.Put("team-forks", goodTree(), d, testOpts); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("team-forks", d, testOpts); err != nil {
		t.Errorf("after repair: %v", err)
	}
	// Same bytes, a running version the manifest no longer accepts: invalid.
	old := testOpts
	old.RunningVersion = "0.0.1"
	if _, err := s.Open("team-forks", d, old); !errors.Is(err, ErrInvalid) {
		t.Errorf("unsatisfied range: %v", err)
	}
}

func TestStoreRefusesBadNames(t *testing.T) {
	s := testStore(t)
	d := goodDigest(t)
	for _, n := range []string{"../x", "/abs", "a/b", "", "X", ".tmp-x", "..", "a\\b"} {
		if _, err := s.Open(n, d, testOpts); err == nil || errors.Is(err, ErrNotFetched) {
			t.Errorf("Open(%q): %v", n, err)
		}
		if err := s.Put(n, goodTree(), d, testOpts); err == nil {
			t.Errorf("Put(%q) succeeded", n)
		}
	}
	for _, dg := range []string{"", "../..", strings.Repeat("A", 64), strings.Repeat("a", 63)} {
		if _, err := s.Open("team-forks", dg, testOpts); err == nil || errors.Is(err, ErrNotFetched) {
			t.Errorf("Open digest %q: %v", dg, err)
		}
	}
	if _, err := os.Stat(filepath.Dir(s.Root) + "/x"); err == nil {
		t.Error("a path escaped the root")
	}
}

func TestStoreSweepsInterruptedWrites(t *testing.T) {
	s := testStore(t)
	putGood(t, s)
	old := filepath.Join(s.Root, ".tmp-team-forks-old")
	fresh := filepath.Join(s.Root, ".tmp-team-forks-fresh")
	for _, p := range []string{old, fresh} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := s.GC(map[string]Keep{"team-forks": {}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("an old temp directory was kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a recent temp directory was swept: it may be a write in progress")
	}
}

func TestStoreGC(t *testing.T) {
	s := testStore(t)
	d := putGood(t, s)
	other := strings.Repeat("b", 64)
	third := strings.Repeat("c", 64)
	for _, p := range []string{
		filepath.Join(s.Root, "team-forks", other),
		filepath.Join(s.Root, "team-forks", third),
		filepath.Join(s.Root, "gone-plugin", other),
	} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GC(map[string]Keep{"team-forks": {Installed: other, Approved: d}}); err != nil {
		t.Fatal(err)
	}
	exists := func(p ...string) bool {
		_, err := os.Stat(filepath.Join(append([]string{s.Root}, p...)...))
		return err == nil
	}
	if !exists("team-forks", d) || !exists("team-forks", other) {
		t.Error("GC removed the installed or the approved digest")
	}
	if exists("team-forks", third) {
		t.Error("GC kept a digest nobody references")
	}
	if exists("gone-plugin") {
		t.Error("GC kept a plugin that is not configured")
	}
	if err := (Store{Root: filepath.Join(t.TempDir(), "none")}).GC(nil); err != nil {
		t.Errorf("GC on a missing store: %v", err)
	}
}

func TestStoreRefusesLinkedDirectory(t *testing.T) {
	if _, err := os.Lstat(os.TempDir()); err != nil {
		t.Skip()
	}
	s := testStore(t)
	d := goodDigest(t)
	target := t.TempDir()
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(s.Root, "team-forks")); err != nil {
		t.Skip("no symlinks here")
	}
	if err := s.Put("team-forks", goodTree(), d, testOpts); err == nil && execbit.Supported {
		t.Error("Put followed a linked plugin directory")
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Errorf("something was written through the link: %v", entries)
	}
}

// stubEntry is a configuration entry that is not the client's.
type stubEntry struct {
	enabled  bool
	approved string
}

func (e stubEntry) PluginEnabled() bool    { return e.enabled }
func (e stubEntry) PluginApproved() string { return e.approved }

func TestStateTable(t *testing.T) {
	s := testStore(t)
	d := putGood(t, s)
	e := stubEntry{enabled: true, approved: d}
	cases := []struct {
		name string
		mut  func(*stubEntry)
		opts Options
		want Status
	}{
		{"active", func(*stubEntry) {}, testOpts, StatusActive},
		{"disabled", func(e *stubEntry) { e.enabled = false }, testOpts, StatusDisabled},
		{"disabled wins over pending", func(e *stubEntry) { e.enabled = false; e.approved = "" }, testOpts, StatusDisabled},
		{"pending", func(e *stubEntry) { e.approved = "" }, testOpts, StatusPending},
		{"not fetched", func(e *stubEntry) { e.approved = strings.Repeat("d", 64) }, testOpts, StatusNotFetched},
		{"invalid", func(*stubEntry) {}, Options{RunningVersion: "0.0.1"}, StatusInvalid},
	}
	for _, c := range cases {
		entry := e
		c.mut(&entry)
		got, p := State("team-forks", entry, s, c.opts)
		if got != c.want || (got == StatusActive) != (p != nil) {
			t.Errorf("%s: %q, plugin %v; want %q", c.name, got, p != nil, c.want)
		}
	}
	notes := filepath.Join(s.Root, "team-forks", d, "skills", "helper", "notes.md")
	if err := os.WriteFile(notes, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, p := State("team-forks", e, s, testOpts); got != StatusModified || p != nil {
		t.Errorf("edited: %q", got)
	}
}

func TestReadOnlyStoreRefusesWriters(t *testing.T) {
	s := testStore(t)
	d := putGood(t, s)
	before := snapshotDir(t, s.Root)
	ro := Store{Root: s.Root, ReadOnly: true}
	if err := ro.Put("team-forks", goodTree(), d, testOpts); !errors.Is(err, ErrReadOnly) {
		t.Errorf("Put: %v", err)
	}
	if err := ro.Put("other-one", goodTree(), d, testOpts); !errors.Is(err, ErrReadOnly) {
		t.Errorf("Put new name: %v", err)
	}
	if err := ro.GC(map[string]Keep{}); !errors.Is(err, ErrReadOnly) {
		t.Errorf("GC: %v", err)
	}
	if after := snapshotDir(t, s.Root); after != before {
		t.Errorf("a read-only store changed the directory:\nbefore %s\nafter  %s", before, after)
	}
	if _, err := ro.Open("team-forks", d, testOpts); err != nil {
		t.Errorf("Open on a read-only store: %v", err)
	}
}

// snapshotDir lists every path, mode and content of a tree, to compare two states.
func snapshotDir(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		b.WriteString(p + " " + fi.Mode().String() + "\n")
		if !d.IsDir() {
			c, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			b.Write(c)
			b.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A symlink planted in an approved stored tree is a modified tree (ErrModified,
// the doctor's "modified or unreadable"), not an invalid one, though the digest
// of what is left still matches.
func TestOpenSymlinkInStoredTreeIsModified(t *testing.T) {
	s := testStore(t)
	d := putGood(t, s)
	link := filepath.Join(s.Root, "team-forks", d, "skills", "helper", "link.md")
	if err := os.Symlink("SKILL.md", link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := s.Open("team-forks", d, testOpts); !errors.Is(err, ErrModified) {
		t.Errorf("Open = %v, want ErrModified", err)
	}
	if err := checkDir(filepath.Join(s.Root, "team-forks", d), d, testOpts); err == nil {
		t.Error("checkDir accepted a tree holding a symlink")
	}
}

// Digests lists the stored trees of a name, and nothing for a name that is not
// valid, absent, or a directory that is no digest.
func TestStoreDigests(t *testing.T) {
	s := testStore(t)
	d := putGood(t, s)
	if err := os.MkdirAll(filepath.Join(s.Root, "team-forks", "not-a-digest"), 0o755); err != nil {
		t.Fatal(err)
	}
	name := "team-forks"
	if got := s.Digests(name); len(got) != 1 || got[0] != d {
		t.Errorf("Digests(%s) = %v, want [%s]", name, got, d)
	}
	for _, n := range []string{"absent", "../x", ""} {
		if got := s.Digests(n); got != nil {
			t.Errorf("Digests(%q) = %v", n, got)
		}
	}
}

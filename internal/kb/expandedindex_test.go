package kb

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeUnder(t *testing.T, k *KB, rel, content string) {
	t.Helper()
	abs := filepath.Join(k.DataRoot(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readUnder(t *testing.T, k *KB, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(k.DataRoot(), filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestScaffoldExpandedIndex(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeUnder(t, k, "area/_map.md", "---\ntype: Map\ntitle: Area\nkind: map\n---\n")
	// Uppercase legacy name, two pages, a reserved file and an asset.
	writeUnder(t, k, "area/Foo-Bar/b.md", "---\ntype: Note\n---\n")
	writeUnder(t, k, "area/Foo-Bar/a.md", "---\ntype: Note\n---\n")
	writeUnder(t, k, "area/Foo-Bar/log.md", "# Log\n")
	writeUnder(t, k, "area/Foo-Bar/pic.png", "x")
	if err := k.ScaffoldExpandedIndex("area/Foo-Bar"); err != nil {
		t.Fatal(err)
	}
	want := "---\ntype: Index\ntitle: Foo Bar\n---\n# Foo Bar\n\n- [a](a.md)\n- [b](b.md)\n"
	if got := readUnder(t, k, "area/Foo-Bar/index.md"); got != want {
		t.Fatalf("index:\n%s\nwant:\n%s", got, want)
	}
	// Refuses to overwrite.
	if err := k.ScaffoldExpandedIndex("area/Foo-Bar"); err == nil {
		t.Fatal("overwrote an existing index.md")
	}

	// Assets only: the bare stub.
	writeUnder(t, k, "area/assets-only/pic.png", "x")
	if err := k.ScaffoldExpandedIndex("area/assets-only"); err != nil {
		t.Fatal(err)
	}
	if got := readUnder(t, k, "area/assets-only/index.md"); got != "---\ntype: Index\ntitle: Assets Only\n---\n# Assets Only\n" {
		t.Fatalf("bare stub:\n%s", got)
	}
}

func TestScaffoldExpandedIndex_YAMLUnsafeName(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a colon is not a legal file name character on Windows")
	}
	k := newTestKB(t)
	writeUnder(t, k, "area/_map.md", "---\ntype: Map\ntitle: Area\nkind: map\n---\n")
	writeUnder(t, k, "area/Q3: plan #2/a.md", "---\ntype: Note\n---\n")
	if err := k.ScaffoldExpandedIndex("area/Q3: plan #2"); err != nil {
		t.Fatal(err)
	}
	got := readUnder(t, k, "area/Q3: plan #2/index.md")
	if !strings.Contains(got, "title: \"Q3: plan #2\"") && !strings.Contains(got, "title: 'Q3: plan #2'") {
		t.Fatalf("title not quoted:\n%s", got)
	}
}

func TestScaffoldExpandedIndex_Refusals(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeUnder(t, k, "area/_map.md", "---\ntype: Map\ntitle: Area\nkind: map\n---\n")
	writeUnder(t, k, "area/dup/a.md", "---\ntype: Note\n---\n")
	writeUnder(t, k, "area/dup.md", "---\ntype: Note\n---\n")
	for _, f := range []string{"area/dup", "area/missing", "area", "area/../x", "area/a/b", "area/.hidden", "area/log"} {
		if err := k.ScaffoldExpandedIndex(f); err == nil {
			t.Errorf("%q: no refusal", f)
		}
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "area", "dup", "index.md")); err == nil {
		t.Fatal("created an ambiguous pair")
	}
	// A case-only mismatch of the directory name is refused.
	writeUnder(t, k, "area/Case/a.md", "---\ntype: Note\n---\n")
	if err := k.ScaffoldExpandedIndex("area/case"); err == nil {
		t.Error("case-mismatched name accepted")
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "area", "Case", "index.md")); err == nil {
		t.Error("index written through a case-mismatched name")
	}
}

func TestScaffoldExpandedIndex_RefusesSymlink(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeUnder(t, k, "area/_map.md", "---\ntype: Map\ntitle: Area\nkind: map\n---\n")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(k.DataRoot(), "area", "link")); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	if err := k.ScaffoldExpandedIndex("area/link"); err == nil {
		t.Fatal("followed a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "index.md")); err == nil {
		t.Fatal("wrote through the symlink")
	}
}

func TestScaffoldExpandedIndex_NonASCIIAndScalarLookingNames(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	writeUnder(t, k, "area/_map.md", "---\ntype: Map\ntitle: Area\nkind: map\n---\n")
	for folder, title := range map[string]string{
		"élan":       "Élan",
		"éclair-été": "Éclair Été",
		"2024":       `"2024"`,
		"true":       `"True"`,
	} {
		writeUnder(t, k, "area/"+folder+"/a.md", "---\ntype: Note\n---\n")
		if err := k.ScaffoldExpandedIndex("area/" + folder); err != nil {
			t.Fatalf("%s: %v", folder, err)
		}
		got := readUnder(t, k, "area/"+folder+"/index.md")
		if !utf8.ValidString(got) {
			t.Errorf("%s: invalid UTF-8:\n%q", folder, got)
		}
		if !strings.Contains(got, "title: "+title+"\n") {
			t.Errorf("%s: title line want %s:\n%s", folder, title, got)
		}
	}
	// A bare number stays a quoted string; the H1 is the plain text.
	if got := readUnder(t, k, "area/2024/index.md"); !strings.Contains(got, "\n# 2024\n") {
		t.Errorf("H1:\n%s", got)
	}
}

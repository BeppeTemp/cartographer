package kb

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func mkTree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func listTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b := ""
		if !info.IsDir() {
			c, _ := os.ReadFile(p)
			b = string(c) + info.ModTime().String()
		}
		out[rel] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// AC-foreign-tree-1, AC-foreign-tree-2
func TestCheckForeignTree(t *testing.T) {
	cases := []struct {
		name         string
		files        []string
		foreign      bool
		scaffoldOnly bool
	}{
		{"manifest + index only", []string{"go.mod", "data/index.md"}, true, true},
		{"manifest + concept page", []string{"go.mod", "data/index.md", "data/m/c.md"}, true, false},
		{"manifest + expanded concept", []string{"go.mod", "data/m/c/index.md"}, true, false},
		{"manifest + instructions", []string{"go.mod", "instructions.md", "data/index.md"}, false, false},
		{"manifest + settings only", []string{"go.mod", "settings.yaml", "data/index.md"}, false, false},
		{"makefile + ci + instructions", []string{"Makefile", ".github/workflows/ci.yml", "instructions.md", "data/index.md"}, false, false},
		{"makefile + ci, no manifest", []string{"Makefile", ".github/workflows/ci.yml", "data/index.md"}, false, false},
		{"package.json + reserved only", []string{"package.json", "data/index.md", "data/log.md", "data/_map.md", "data/map/index.md", "data/map/pic.png"}, true, true},
		{"hidden dir ignored", []string{"go.mod", "data/index.md", "data/.hidden/page.md"}, true, true},
		{"no data dir", []string{"go.mod"}, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := CheckForeignTree(mkTree(t, c.files...))
			if v.Foreign != c.foreign {
				t.Fatalf("Foreign = %v, want %v", v.Foreign, c.foreign)
			}
			if c.foreign && v.ScaffoldOnly != c.scaffoldOnly {
				t.Fatalf("ScaffoldOnly = %v, want %v", v.ScaffoldOnly, c.scaffoldOnly)
			}
			if !c.foreign && (v.ScaffoldOnly || len(v.Manifests) > 0 && v.Foreign) {
				t.Fatalf("a non-foreign verdict carries detail: %+v", v)
			}
		})
	}
}

func TestCheckForeignTreeManifestsAndSymlink(t *testing.T) {
	root := mkTree(t, "go.mod", "package.json", "data/index.md")
	v := CheckForeignTree(root)
	got := append([]string(nil), v.Manifests...)
	sort.Strings(got)
	if want := []string{"go.mod", "package.json"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Manifests = %v, want %v", got, want)
	}
	// A symlinked .md under data/ counts as a page (accident guard, D-new).
	if err := os.Symlink("index.md", filepath.Join(root, "data", "link.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if CheckForeignTree(root).ScaffoldOnly {
		t.Fatal("a symlinked .md must count as a page")
	}
}

// AC-foreign-tree-3
func TestCheckForeignTreeWritesNothing(t *testing.T) {
	root := mkTree(t, "go.mod", "data/index.md", "data/m/c.md")
	before := listTree(t, root)
	CheckForeignTree(root)
	if after := listTree(t, root); !reflect.DeepEqual(before, after) {
		t.Fatalf("tree changed: %v -> %v", before, after)
	}
}

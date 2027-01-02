package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// AC-kb-tree-clone-18
func TestKBTreeOutsideAcceptedOneByOne(t *testing.T) {
	const far, further = "https://git.example.com/other/far", "https://git.example.com/third/further"
	forge := func(t *testing.T) *treeForge {
		f := newTreeForge(t)
		f.kbRepo("team/root-kb", "far", far, "clear", "http://other.example.com/team/clear")
		f.kbRepo("other/far", "further", further, "near", teamURL+"near")
		f.kbRepo("third/further")
		f.kbRepo("team/near")
		return f
	}
	check := func(t *testing.T, f *treeForge, code int, out string, wantCode int, mounted ...string) {
		t.Helper()
		if code != wantCode || !slices.Equal(f.mounted(), mounted) {
			t.Fatalf("code %d, mounted %v:\n%s", code, f.mounted(), out)
		}
	}

	f := forge(t)
	code, out := f.tree(teamURL+"root-kb", "", "--yes")
	check(t, f, code, out, 0, "root-kb")
	if lineOf(out, "further") != "" {
		t.Errorf("an outside KB was read without its yes:\n%s", out)
	}
	code, out = f.tree(teamURL+"root-kb", "", "--yes", "--include", "https://git.example.com/other/absent")
	check(t, f, code, out, 2, "root-kb")
	code, out = f.tree(teamURL+"root-kb", "", "--include", far)
	check(t, f, code, out, 2, "root-kb") // --include does not replace --yes
	code, out = f.tree(teamURL+"root-kb", "", "--yes", "--include", "http://other.example.com/team/clear")
	check(t, f, code, out, 2, "root-kb")
	code, out = f.tree(teamURL+"root-kb", "", "--yes", "--include", far)
	check(t, f, code, out, 0, "far", "near", "root-kb")
	wantOutput(t, lineOf(out, "further"), "outside the group")

	// On a terminal each one is asked, and so are those it brings.
	f = forge(t)
	code, out = f.tree(teamURL+"root-kb", "y\ny", "--yes")
	check(t, f, code, out, 0, "far", "further", "near", "root-kb")
}

// A refused --include names no KB, even written exactly as `contains` has it.
func TestKBTreeIncludeRefusedAddress(t *testing.T) {
	const refused = "https://user:hunter2@git.example.com/other/far"
	f := newTreeForge(t)
	f.kbRepo("team/root-kb", "far", refused)
	code, out := f.tree(teamURL+"root-kb", "", "--yes", "--include", refused)
	if code != 2 || len(f.mounted()) != 0 || strings.Contains(out, "hunter2") {
		t.Fatalf("code %d, mounted %v:\n%s", code, f.mounted(), out)
	}
}

// The token already in the credentials directory is named in the question.
func TestKBTreeTokenNotice(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "far.token"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &treePlan{credDir: dir, rootAddress: teamURL + "root-kb"}
	wantOutput(t, p.tokenNotice(&treeNode{name: "far", address: "https://other.example.com/x/far"}), "will send far.token")
	if got := p.tokenNotice(&treeNode{name: "far", address: teamURL + "far"}); got != "" {
		t.Errorf("the root's host: %q", got)
	}
}

// treeFiles is the content of every file under dir.
func treeFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestKBTreeBindFolder(t *testing.T) {
	home, ws := subtreeHome(t)
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = []string{"codex"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	syncs := 0
	old := kbTreeSync
	kbTreeSync = func() int { syncs++; return 0 }
	defer func() { kbTreeSync = old }()

	// AC-kb-tree-clone-19
	var ok bool
	out := withStdout(t, func() { ok = bindTreeFolder(ws, "client-kb") })
	cfg, w := loadBinding(t, home, ws)
	if !ok || syncs != 1 || !w.Subtree || slices.Contains(w.KBs, "sub-kb") || !slices.Equal(w.SubtreeKBs, []string{"sub-kb"}) {
		t.Fatalf("ok %v, syncs %d, binding %+v:\n%s", ok, syncs, w, out)
	}
	ps, err := projectionsFor(cfg, "codex", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if slices.Contains(p.KBs, "sub-kb") {
			t.Errorf("projection %+v installs from the descendant", p)
		}
	}

	// AC-kb-tree-clone-20
	before := treeFiles(t, home)
	out = withStdout(t, func() { ok = bindTreeFolder(ws, "core-kb") })
	if !ok || syncs != 1 || !maps.Equal(before, treeFiles(t, home)) {
		t.Errorf("a bound folder was changed (ok %v, syncs %d)", ok, syncs)
	}
	wantOutput(t, out, "left as it is", "--kb core-kb --subtree")
}

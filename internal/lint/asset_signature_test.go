package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-asset-check-11, AC-asset-check-13: a file that reached the KB through git
// (written straight to disk) is judged by its leading bytes, in lint.
func TestLint_AssetSignature(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	root := k.DataRoot()
	writeFile(t, root, "m/_map.md", "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n")
	writeFile(t, root, "m/index.md", "---\ntype: Index\ntitle: M\n---\n- [c](c.md)\n")
	writeFile(t, root, "m/c/index.md", "---\ntype: Note\ntitle: C\n---\n[a](bad.png) [b](good.png) [c](big.pdf) [d](notes.xyz) [e](page.svg)\n")
	writeFile(t, root, "m/c/bad.png", "SECRETTEXT is not a png")
	writeFile(t, root, "m/c/good.png", "\x89PNG\r\n\x1a\nrest")
	writeFile(t, root, "m/c/big.pdf", strings.Repeat("x", kb.AssetMaxFileSize+1))
	writeFile(t, root, "m/c/notes.xyz", "any bytes")
	writeFile(t, root, "m/c/page.svg", "<html><body/></html>")
	writeFile(t, root, "m/c/uncited.zip", "plain text")
	if err := os.Symlink(filepath.Join(root, "m", "c", "bad.png"), filepath.Join(root, "m", "c", "link.png")); err != nil {
		t.Log("no symlinks here:", err)
	}

	findings, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"m/c/bad.png", "m/c/page.svg", "m/c/uncited.zip"} {
		if !hasCheck(findings, p, "asset_signature") {
			t.Errorf("want asset_signature on %s, got %+v", p, findings)
		}
	}
	for _, p := range []string{"m/c/good.png", "m/c/big.pdf", "m/c/notes.xyz", "m/c/link.png"} {
		if hasCheck(findings, p, "asset_signature") {
			t.Errorf("unexpected asset_signature on %s", p)
		}
	}
	if !hasCheck(findings, "m/c/big.pdf", "oversized_asset") {
		t.Error("the oversized one keeps its own finding")
	}
	// A mismatching uncited file reports both.
	if !hasCheck(findings, "m/c/uncited.zip", "orphan_asset") {
		t.Error("an uncited mismatching file also reports orphan_asset")
	}
	for _, f := range findings {
		if f.Check == "asset_signature" && strings.Contains(f.Message, "SECRET") {
			t.Errorf("message holds content: %q", f.Message)
		}
	}
}

// AC-asset-check-12: the row is a map check no write evaluates; the tests that
// pin docs/lint.md's check table and its classification group against the
// registry (D947, D907) pass only with the row and the docs edited together.
func TestLint_AssetSignatureSpec(t *testing.T) {
	t.Parallel()
	s, ok := Spec("asset_signature")
	if !ok || s.Level != LevelMap || s.OnWrite || s.AvoidableAtWrite {
		t.Fatalf("asset_signature spec: %+v ok=%v", s, ok)
	}
}

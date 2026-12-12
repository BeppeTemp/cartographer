package kb

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

func expandedAssetKB(t *testing.T) *KB {
	t.Helper()
	k := newTestKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Asset owner")
	if _, err := k.WriteConcept("map/owner", fm, "# Owner\n", ""); err != nil {
		t.Fatalf("WriteConcept: %v", err)
	}
	if err := k.ExpandConcept("map/owner"); err != nil {
		t.Fatalf("ExpandConcept: %v", err)
	}
	return k
}

func TestAssetCRUDTextAndBinary(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	entry, err := k.WriteAsset("map/owner", "reports/inventory.csv", []byte("host,cve\na,CVE-1\n"), "", nil)
	if err != nil {
		t.Fatalf("WriteAsset text: %v", err)
	}
	if entry.Executable || entry.Size == 0 {
		t.Fatalf("unexpected entry: %+v", entry)
	}
	binary := []byte("\x89PNG\r\n\x1a\n\xff\x00\x80") // a checked extension needs its real header (D-new-asset-signatures)
	if _, err := k.WriteAsset("map/owner", "evidence/screen.png", binary, "", nil); err != nil {
		t.Fatalf("WriteAsset binary: %v", err)
	}
	got, binaryEntry, err := k.ReadAsset("map/owner", "evidence/screen.png")
	if err != nil || !bytes.Equal(got, binary) || binaryEntry.SHA256 == "" {
		t.Fatalf("ReadAsset binary: data=%v entry=%+v err=%v", got, binaryEntry, err)
	}
	entries, err := k.ListAssets("map/owner")
	if err != nil || len(entries) != 2 {
		t.Fatalf("ListAssets: entries=%+v err=%v", entries, err)
	}
}

func TestAssetRejectsBadOwnerPathAndSize(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	if _, err := k.WriteAsset("map/missing", "report.csv", []byte("x"), "", nil); !errors.Is(err, okf.ErrNotFound) {
		t.Fatalf("missing owner: expected ErrNotFound, got %v", err)
	}
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Direct")
	if _, err := k.WriteConcept("map/direct", fm, "# Direct\n", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteAsset("map/direct", "report.csv", []byte("x"), "", nil); !errors.Is(err, okf.ErrInvalidPath) {
		t.Fatalf("direct owner: expected ErrInvalidPath, got %v", err)
	}
	for _, path := range []string{"../escape.csv", "report.md", "nested/.hidden.csv"} {
		if _, err := k.WriteAsset("map/owner", path, []byte("x"), "", nil); !errors.Is(err, okf.ErrInvalidPath) {
			t.Fatalf("%s: expected ErrInvalidPath, got %v", path, err)
		}
	}
	if _, err := k.WriteAsset("map/owner", "large.csv", make([]byte, AssetMaxFileSize+1), "", nil); !errors.Is(err, okf.ErrInvalidPath) {
		t.Fatalf("oversize: expected ErrInvalidPath, got %v", err)
	}
}

func TestAssetOverwriteModesDeleteAndWalk(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	trueValue, falseValue := true, false
	first, err := k.WriteAsset("map/owner", "nested/tool.sh", []byte("#!/bin/sh\n"), "", &trueValue)
	if err != nil || (execbit.Supported && !first.Executable) {
		t.Fatalf("create executable: %+v %v", first, err)
	}
	if _, err := k.WriteAsset("map/owner", "nested/tool.sh", []byte("new"), "wrong", nil); !errors.Is(err, okf.ErrStaleWrite) || !strings.Contains(err.Error(), "current sha256 "+first.SHA256) {
		t.Fatalf("mismatch: expected ErrStaleWrite naming the current sha256, got %v", err)
	}
	second, err := k.WriteAsset("map/owner", "nested/tool.sh", []byte("new"), first.SHA256, nil)
	if err != nil || (execbit.Supported && !second.Executable) {
		t.Fatalf("preserve mode: %+v %v", second, err)
	}
	third, err := k.WriteAsset("map/owner", "nested/tool.sh", []byte("newer"), second.SHA256, &falseValue)
	if err != nil || third.Executable {
		t.Fatalf("change mode: %+v %v", third, err)
	}
	if err := k.DeleteAsset("map/owner", "nested/tool.sh", third.SHA256); err != nil {
		t.Fatalf("DeleteAsset: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "map", "owner", "nested")); !os.IsNotExist(err) {
		t.Fatalf("nested directory not pruned: %v", err)
	}
	var concepts []okf.ConceptID
	if err := k.WalkConcepts(func(id okf.ConceptID, _ string) error { concepts = append(concepts, id); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(concepts) != 1 || concepts[0] != "map/owner" {
		t.Fatalf("WalkConcepts included an asset: %v", concepts)
	}
	validation, err := k.Validate("")
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	for _, finding := range validation {
		if strings.Contains(finding.Path, "tool.sh") {
			t.Fatalf("Validate included asset: %+v", finding)
		}
	}
}

func TestAssetFilesystemGuardsAndOutOfBandFiles(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	owner := filepath.Join(k.DataRoot(), "map", "owner")
	if err := os.WriteFile(filepath.Join(owner, ".outside.csv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A hidden file is not an asset: skipped, never a failed listing (D270).
	if entries, err := k.ListAssets("map/owner"); err != nil || len(entries) != 0 {
		t.Fatalf("hidden list entry: want it skipped, got %+v, %v", entries, err)
	}
	if err := os.Remove(filepath.Join(owner, ".outside.csv")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("target.csv", filepath.Join(owner, "final.csv")); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { _, _, err := k.ReadAsset("map/owner", "final.csv"); return err },
		func() error { _, err := k.WriteAsset("map/owner", "final.csv", []byte("x"), "", nil); return err },
		func() error { return k.DeleteAsset("map/owner", "final.csv", "hash") },
	} {
		if err := op(); !errors.Is(err, okf.ErrInvalidPath) {
			t.Fatalf("final symlink: expected ErrInvalidPath, got %v", err)
		}
	}
	if err := os.Remove(filepath.Join(owner, "final.csv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(owner, "linked")); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { _, _, err := k.ReadAsset("map/owner", "linked/target.csv"); return err },
		func() error {
			_, err := k.WriteAsset("map/owner", "linked/target.csv", []byte("x"), "", nil)
			return err
		},
		func() error { return k.DeleteAsset("map/owner", "linked/target.csv", "hash") },
	} {
		if err := op(); !errors.Is(err, okf.ErrInvalidPath) {
			t.Fatalf("intermediate symlink: expected ErrInvalidPath, got %v", err)
		}
	}
	if err := os.Remove(filepath.Join(owner, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(owner, "not-a-file"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { _, _, err := k.ReadAsset("map/owner", "not-a-file"); return err },
		func() error { _, err := k.WriteAsset("map/owner", "not-a-file", []byte("x"), "", nil); return err },
		func() error { return k.DeleteAsset("map/owner", "not-a-file", "hash") },
	} {
		if err := op(); !errors.Is(err, okf.ErrInvalidPath) {
			t.Fatalf("non-regular final: expected ErrInvalidPath, got %v", err)
		}
	}
	if err := os.Remove(filepath.Join(owner, "not-a-file")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(owner, "oversize.bin"), make([]byte, AssetMaxFileSize+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.ReadAsset("map/owner", "oversize.bin"); !errors.Is(err, okf.ErrInvalidPath) {
		t.Fatalf("oversize read: expected ErrInvalidPath, got %v", err)
	}
	// Listed, flagged and still deletable: a file that reached the KB through
	// git must never block its owner (D270).
	entries, err := k.ListAssets("map/owner")
	if err != nil {
		t.Fatalf("oversize list: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "oversize.bin" || !entries[0].Oversized {
		t.Fatalf("oversize list: want one oversized entry, got %+v", entries)
	}
	if err := k.DeleteAsset("map/owner", "oversize.bin", entries[0].SHA256); err != nil {
		t.Fatalf("oversize delete: %v", err)
	}
}

func TestListAssetsSkipsHiddenFiles(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	owner := filepath.Join(k.DataRoot(), "map", "owner")
	for _, rel := range []string{".DS_Store", ".cache/blob", "sub/.gitkeep", "sub/data.csv"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(owner, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(owner, rel), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := k.ListAssets("map/owner")
	if err != nil {
		t.Fatalf("ListAssets: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "sub/data.csv" {
		t.Fatalf("want only sub/data.csv, got %+v", entries)
	}
	// The API still refuses a hidden path outright.
	if _, _, err := k.ReadAsset("map/owner", ".DS_Store"); !errors.Is(err, okf.ErrInvalidPath) {
		t.Fatalf("hidden read: expected ErrInvalidPath, got %v", err)
	}
}

func TestAssetCreateIfMatchAndNonEmptyPrune(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	if _, err := k.WriteAsset("map/owner", "new.csv", []byte("x"), "unexpected", nil); !errors.Is(err, okf.ErrStaleWrite) {
		t.Fatalf("create if_match: expected ErrStaleWrite, got %v", err)
	}
	first, err := k.WriteAsset("map/owner", "nested/first.csv", []byte("first"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteAsset("map/owner", "nested/second.csv", []byte("second"), "", nil); err != nil {
		t.Fatal(err)
	}
	if err := k.DeleteAsset("map/owner", "nested/first.csv", first.SHA256); err != nil {
		t.Fatalf("DeleteAsset: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "map", "owner", "nested", "second.csv")); err != nil {
		t.Fatalf("non-empty parent was pruned: %v", err)
	}
}

// TestDeleteAssetMissingIfMatchIsNotAStaleWrite (D318): an empty if_match is a
// missing parameter, and must not read (or unwrap) as a stale write.
func TestDeleteAssetMissingIfMatchIsNotAStaleWrite(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	if _, err := k.WriteAsset("map/owner", "keep.txt", []byte("x"), "", nil); err != nil {
		t.Fatal(err)
	}
	err := k.DeleteAsset("map/owner", "keep.txt", "")
	if err == nil || !strings.Contains(err.Error(), "if_match is required") {
		t.Fatalf("want an if_match-required error, got %v", err)
	}
	if errors.Is(err, okf.ErrStaleWrite) {
		t.Fatalf("a missing if_match must not unwrap as ErrStaleWrite: %v", err)
	}
}

// #2191: a symlink (to a file or a directory, inside or outside the KB) is
// skipped by the listing, the healthy assets are listed, and no error carries
// the server's absolute path.
func TestListAssetsSkipsSymlinksAndErrorsCarryNoServerPath(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	owner := filepath.Join(k.DataRoot(), "map", "owner")
	if _, err := k.WriteAsset("map/owner", "good.csv", []byte("ok"), "", nil); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(owner, "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(owner, "linkdir")); err != nil {
		t.Fatal(err)
	}
	entries, err := k.ListAssets("map/owner")
	if err != nil {
		t.Fatalf("ListAssets: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "good.csv" {
		t.Fatalf("want only good.csv, got %+v", entries)
	}

	root := filepath.ToSlash(k.DataRoot())
	check := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: want an error", what)
		}
		if strings.Contains(filepath.ToSlash(err.Error()), root) || strings.Contains(err.Error(), outside) {
			t.Fatalf("%s: error carries a server path: %v", what, err)
		}
	}
	_, _, err = k.ReadAsset("map/owner", "link.txt")
	check("read symlink", err)
	_, err = k.WriteAsset("map/owner", "link.txt", []byte("x"), "", nil)
	check("write symlink", err)
	check("delete symlink", k.DeleteAsset("map/owner", "link.txt", "h"))
	_, _, err = k.ReadAsset("map/owner", "linkdir/secret.txt")
	check("read through linked dir", err)

	// An unreadable file: the OS error names the absolute path, the tool error must not.
	bad := filepath.Join(owner, "bad.csv")
	if err := os.WriteFile(bad, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if f, openErr := os.Open(bad); openErr == nil {
		_ = f.Close() // running as root: permissions do not apply
	} else {
		_, _, err = k.ReadAsset("map/owner", "bad.csv")
		check("read unreadable", err)
		_, err = k.ListAssets("map/owner")
		check("list unreadable", err)
	}
}

// #2191: a missing asset is reported as an asset, not as a missing concept.
func TestReadMissingAssetSaysAssetMissing(t *testing.T) {
	t.Parallel()
	k := expandedAssetKB(t)
	for name, op := range map[string]func() error{
		"read":   func() error { _, _, err := k.ReadAsset("map/owner", "nope.csv"); return err },
		"delete": func() error { return k.DeleteAsset("map/owner", "nope.csv", "h") },
	} {
		err := op()
		if !errors.Is(err, okf.ErrNotFound) {
			t.Fatalf("%s: want ErrNotFound, got %v", name, err)
		}
		if !strings.Contains(err.Error(), "asset not found") || strings.Contains(err.Error(), "concept not found") {
			t.Fatalf("%s: message must say the asset is missing: %v", name, err)
		}
	}
}

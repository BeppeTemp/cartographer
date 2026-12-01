//go:build !windows

package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A derived candidate whose link directory anyone can write is not recorded:
// the service would execute whatever any local user put there.
func TestResolveStableBinPath_DerivedCandidateNeedsTrustedDir(t *testing.T) {
	withTestHome(t, "linux")
	prefix := t.TempDir()
	realBin := filepath.Join(prefix, "Cellar", "cartographer", "1.0", "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(realBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(prefix, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(binDir, "cartographer")
	if err := os.Symlink(realBin, stable); err != nil {
		t.Fatal(err)
	}
	if got := resolveStableBinPath(realBin); got != stable {
		t.Fatalf("trusted dir: got %q, want %q", got, stable)
	}
	// Homebrew's own layout: user-owned, group-writable.
	if err := os.Chmod(binDir, 0o775); err != nil {
		t.Fatal(err)
	}
	if got := resolveStableBinPath(realBin); got != stable {
		t.Errorf("group-writable dir: got %q, want %q", got, stable)
	}
	if err := os.Chmod(binDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := resolveStableBinPath(realBin); got != realBin {
		t.Errorf("world-writable dir: got %q, want the keg path %q", got, realBin)
	}
}

func TestCheckStableBinary_AcceptsCellarPathMappedToStableLink(t *testing.T) {
	withTestHome(t, "linux")
	prefix := t.TempDir()
	realBin := filepath.Join(prefix, "Cellar", "cartographer", "1.0", "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(realBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(prefix, "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, stable); err != nil {
		t.Fatal(err)
	}
	// The layout lives under the temp dir, which the check refuses on its own:
	// point the temp dir elsewhere so only the mapping is under test.
	t.Setenv("TMPDIR", t.TempDir())
	old := osExecutable
	osExecutable = func() (string, error) { return realBin, nil }
	t.Cleanup(func() { osExecutable = old })
	if err := CheckStableBinary(); err != nil {
		t.Errorf("a Cellar path mapped to %s was refused: %v", stable, err)
	}
	if err := os.Remove(stable); err != nil {
		t.Fatal(err)
	}
	if err := CheckStableBinary(); err == nil {
		t.Error("an unmapped Cellar path must be refused")
	}
}

// The prefix's bin joins the unit PATH of an opt-form path only when the prefix
// and its bin are trusted.
func TestBuildPATH_HomebrewOptLinkAddsTrustedPrefixBin(t *testing.T) {
	prefix := t.TempDir()
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := prefix + "/opt/cartographer/bin/cartographer"
	optDir := prefix + "/opt/cartographer/bin"
	if got := buildPATH(bin, nil); !strings.HasPrefix(got, optDir+":"+prefix+"/bin:") {
		t.Errorf("PATH = %q, want the opt dir then the prefix bin", got)
	}
	if err := os.Chmod(filepath.Join(prefix, "bin"), 0o777); err != nil {
		t.Fatal(err)
	}
	if got := buildPATH(bin, nil); strings.Contains(got, prefix+"/bin:") {
		t.Errorf("PATH = %q, must not hold a world-writable bin", got)
	}
	if err := os.Chmod(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(prefix, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := buildPATH(bin, nil); strings.Contains(got, prefix+"/bin:") {
		t.Errorf("PATH = %q, must not hold the bin of a world-writable prefix", got)
	}
	if got := buildPATH("/home/user/.linuxbrew/bin/cartographer", nil); !strings.HasPrefix(got, "/home/user/.linuxbrew/bin:") {
		t.Errorf("PATH = %q", got)
	}
}

// A world-writable prefix could swap bin/: the stable link is not recorded.
func TestResolveStableBinPath_WritablePrefixKeepsKegPath(t *testing.T) {
	withTestHome(t, "linux")
	prefix := t.TempDir()
	realBin := filepath.Join(prefix, "Cellar", "cartographer", "1.0", "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(realBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(prefix, "bin", "cartographer")
	if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, stable); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(prefix, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := resolveStableBinPath(realBin); got != realBin {
		t.Errorf("world-writable prefix: got %q, want the keg path", got)
	}
}

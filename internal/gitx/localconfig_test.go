package gitx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-kb-registry-41
func TestSetLocalConfig(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if err := SetLocalConfig(dir, "cartographer.registry", "kb-a"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil || !strings.Contains(string(b), "registry = kb-a") {
		t.Fatalf("local config = %q, %v", b, err)
	}
	if err := SetLocalConfig(t.TempDir(), "cartographer.registry", "kb-a"); err == nil {
		t.Error("want an error outside a repository")
	}
}

func TestLocalConfig(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := LocalConfig(dir, "cartographer.registry"); got != "" || err != nil {
		t.Errorf("missing key = %q, %v; want empty and no error", got, err)
	}
	if err := SetLocalConfig(dir, "cartographer.registry", "kb-a"); err != nil {
		t.Fatal(err)
	}
	if got, err := LocalConfig(dir, "cartographer.registry"); got != "kb-a" || err != nil {
		t.Errorf("written key = %q, %v; want kb-a", got, err)
	}
	if _, err := LocalConfig(t.TempDir(), "cartographer.registry"); err == nil {
		t.Error("want an error outside a repository")
	}
}

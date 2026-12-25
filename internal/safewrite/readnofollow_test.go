package safewrite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadRegularNoFollow_RefusesLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, _, err := ReadRegularNoFollow(dir, target, 6); err != nil || string(data) != "secret" {
		t.Fatalf("plain file: %q, %v", data, err)
	}
	if _, _, err := ReadRegularNoFollow(dir, target, 5); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the cap: %v", err)
	}
	if _, _, err := ReadRegularNoFollow(dir, dir, 10); !errors.Is(err, ErrSymlinkDestination) {
		t.Errorf("directory: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Listed or not, a leaf link is not read.
	for _, listed := range [][]string{nil, {link}} {
		SetAllowedLinks(listed)
		t.Cleanup(ResetAllowedLinks)
		if data, _, err := ReadRegularNoFollow(dir, link, 100); !errors.Is(err, ErrSymlinkDestination) || data != nil {
			t.Errorf("link (listed %v): %q, %v", listed, data, err)
		}
	}
}

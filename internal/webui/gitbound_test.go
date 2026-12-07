package webui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A git that never answers fails the source hash within the deadline, never falls back to
// walking the tree (which hashes another set of files), and is asked without the index lock
// and the filesystem monitor.
func TestSourceHashFailsWhenGitHangs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake git is a shell script")
	}
	bin, root := t.TempDir(), t.TempDir()
	seen := filepath.Join(t.TempDir(), "seen")
	script := "#!/bin/sh\n{ echo \"$@\"; echo \"optional=$GIT_OPTIONAL_LOCKS\"; } > '" + seen + "'\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := lsFilesTimeout
	lsFilesTimeout = 300 * time.Millisecond
	t.Cleanup(func() { lsFilesTimeout = old })

	start := time.Now()
	_, _, err := SourceHash(root)
	if err == nil {
		t.Fatal("a git that hangs must be an error, not the walkFiles fallback")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("returned after %s, want within the deadline", d)
	}
	got, _ := os.ReadFile(seen)
	for _, want := range []string{"core.fsmonitor=false", "ls-files", "optional=0"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("git was run as %q, want %q in it", got, want)
		}
	}
}

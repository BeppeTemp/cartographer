package testtree

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/execbit"
)

func TestCaptureRestoreRoundTrip(t *testing.T) {
	src := t.TempDir()
	for rel, content := range map[string]string{
		"a.txt":         "alpha",
		"sub/b.txt":     "bravo\x00bin",
		"sub/deep/c.sh": "#!/bin/sh\n",
	} {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(src, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "sub", "deep", "c.sh"), 0o755); err != nil {
		t.Fatal(err)
	}

	tree, err := Capture(src)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "restored")
	if err := tree.Restore(dst); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	for rel, want := range map[string]string{
		"a.txt":         "alpha",
		"sub/b.txt":     "bravo\x00bin",
		"sub/deep/c.sh": "#!/bin/sh\n",
	} {
		got, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !bytes.Equal(got, []byte(want)) {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if fi, err := os.Stat(filepath.Join(dst, "empty")); err != nil || !fi.IsDir() {
		t.Errorf("empty directory not restored: %v", err)
	}
	if execbit.Supported {
		fi, err := os.Stat(filepath.Join(dst, "sub", "deep", "c.sh"))
		if err != nil {
			t.Fatal(err)
		}
		if !execbit.IsExecutable(fi.Mode()) {
			t.Errorf("execute bit lost: mode %v", fi.Mode())
		}
	}
}

func TestCaptureRejectsSymlink(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "target"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(src, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := Capture(src)
	if err == nil {
		t.Fatal("Capture accepted a symlink")
	}
	if want := "link"; !bytes.Contains([]byte(err.Error()), []byte(want)) {
		t.Errorf("error %q does not name the path %q", err, want)
	}
}

// AC-template-built-again-1
func TestBuildTriesAgain(t *testing.T) {
	calls := 0
	var log []string
	tree, err := Build(
		func(format string, args ...any) { log = append(log, fmt.Sprintf(format, args...)) },
		func() (Tree, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("git interrupted")
			}
			return Tree{{Path: "a.txt"}}, nil
		})
	if err != nil || len(tree) != 1 || tree[0].Path != "a.txt" {
		t.Fatalf("Build = %v, %v; want the tree of the second try", tree, err)
	}
	if calls != 2 {
		t.Errorf("builder called %d times, want 2", calls)
	}
	if len(log) != 1 || !strings.Contains(log[0], "git interrupted") {
		t.Errorf("log = %q, want the one failure", log)
	}
}

// AC-template-built-again-2
func TestBuildGivesTheLastError(t *testing.T) {
	calls := 0
	var last error
	tree, err := Build(t.Logf, func() (Tree, error) {
		calls++
		last = fmt.Errorf("failure %d", calls)
		return nil, last
	})
	if calls != 3 {
		t.Errorf("builder called %d times, want 3", calls)
	}
	if tree != nil || err != last {
		t.Errorf("Build = %v, %v; want no tree and %v", tree, err, last)
	}
}

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("GEN_AS_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runGen runs main in a child process and returns its exit code.
func runGen(t *testing.T, args ...string) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "GEN_AS_MAIN=1")
	err = cmd.Run()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	t.Fatal(err)
	return -1
}

func TestSectionExitCodes(t *testing.T) {
	f := filepath.Join(t.TempDir(), "CHANGELOG.md")
	text := "# Changelog\n\n## [0.2.0]\n\n## [0.1.0]\n\n### Features\n\n* a thing\n"
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		version string
		want    int
	}{{"0.1.0", 0}, {"0.2.0", exitEmptySection}, {"9.9.9", 1}} {
		if got := runGen(t, "-file", f, "-section", c.version, "-compact"); got != c.want {
			t.Errorf("section %s: exit %d, want %d", c.version, got, c.want)
		}
	}
}

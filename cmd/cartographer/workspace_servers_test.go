package main

import (
	"os"
	"path/filepath"
	"testing"
)

// AC-client-multi-server-24
func TestWorkspaceBind_QualifiedName(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "shared")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	repo := filepath.Join(t.TempDir(), "repo")
	mustMkdir(t, repo)
	if code := cmdWorkspace([]string{"bind", "claude", repo, "--kb", "shared"}); code == 0 {
		t.Error("a bare name two servers serve was accepted")
	}
	if code := cmdWorkspace([]string{"bind", "claude", repo, "--kb", "s2/shared"}); code != 0 {
		t.Fatalf("bind exit %d", code)
	}
	w, ok := loadFor(t, dir).StoredWorkspace("claude", repo)
	if !ok || len(w.KBs) != 1 || w.KBs[0] != "s2/shared" {
		t.Fatalf("stored = %+v", w)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, readAll(t, repo), "other-shared", b.url)
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

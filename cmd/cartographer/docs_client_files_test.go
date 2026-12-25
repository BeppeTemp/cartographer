package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-second-kb-and-join-6: every `.cartographer*` entry a connect with a token
// leaves in the HOME is named in getting-started. A new state file needs its
// line there.
func TestGettingStartedNamesTheClientFiles(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "getting-started.md"))
	if err != nil {
		t.Fatal(err)
	}
	srv := newFollowServer(t, "one")
	dir := t.TempDir()
	setHome(t, dir)
	t.Chdir(dir)
	t.Setenv("FOLLOW_TOKENS", "tok")
	var code int
	out := withStdout(t, func() {
		code = cmdConnect([]string{"claude", "--server-url", srv.URL + "/mcp", "--auth", "--token-env", "FOLLOW_TOKENS", "--kb", "one", "--no-input", "--no-tray"})
	})
	if code != 0 {
		t.Fatalf("connect = %d:\n%s", code, out)
	}
	if out := withStdout(t, func() { code = cmdSync(nil) }); code != 0 {
		t.Fatalf("sync = %d:\n%s", code, out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".cartographer") {
			continue
		}
		seen++
		if !strings.Contains(string(doc), "`"+e.Name()+"`") {
			t.Errorf("docs/getting-started.md does not name `%s`", e.Name())
		}
	}
	if seen == 0 {
		t.Fatal("connect left no .cartographer file: the test checks nothing")
	}
}

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// foreignListDir holds an ordinary KB, a code repository with only the
// skeleton of a KB and one with a real page.
func foreignListDir(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	if _, err := kb.Init(filepath.Join(data, "wiki")); err != nil {
		t.Fatal(err)
	}
	foreignRepo(t, data, "skel", "go.mod", false)
	foreignRepo(t, data, "paged", "package.json", true)
	return data
}

// AC-foreign-tree-9: kb list --json reports foreign_tree and scaffold_only per
// row, and a skeleton code repository is mounted:false against a running server.
func TestKBListJSONReportsForeignTrees(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","kbs":[{"name":"wiki"},{"name":"paged"}]}`))
	}))
	defer srv.Close()
	cfgPath := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(cfgPath, []byte("http: "+strings.TrimPrefix(srv.URL, "http://")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := foreignListDir(t)
	var code int
	out := withStdout(t, func() {
		code = cmdKBList([]string{"--data", dataDir, "--config", cfgPath, "--json"})
	})
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, out)
	}
	var doc struct {
		MountedError string `json:"mounted_error"`
		KBs          []struct {
			Name         string `json:"name"`
			Mounted      *bool  `json:"mounted"`
			ForeignTree  bool   `json:"foreign_tree"`
			ScaffoldOnly bool   `json:"scaffold_only"`
		} `json:"kbs"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out)
	}
	if doc.MountedError != "" {
		t.Fatalf("the server was not asked: %s", doc.MountedError)
	}
	type want struct{ mounted, foreign, scaffold bool }
	wants := map[string]want{
		"wiki":  {true, false, false},
		"paged": {true, true, false},
		"skel":  {false, true, true},
	}
	if len(doc.KBs) != len(wants) {
		t.Fatalf("kbs = %+v", doc.KBs)
	}
	for _, r := range doc.KBs {
		w := wants[r.Name]
		if r.Mounted == nil || *r.Mounted != w.mounted || r.ForeignTree != w.foreign || r.ScaffoldOnly != w.scaffold {
			t.Errorf("%s = %+v, want %+v", r.Name, r, w)
		}
	}
}

// The FOREIGN column appears only when a row is a code repository.
func TestKBListForeignColumn(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	rows, err := scanDataDir(foreignListDir(t))
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	printKBRows(&sb, "d", rows, errNoHealthListenerKB)
	out := sb.String()
	for _, want := range []string{"FOREIGN", "skeleton", "pages"} {
		if !strings.Contains(out, want) {
			t.Errorf("listing lacks %q:\n%s", want, out)
		}
	}
	var plain strings.Builder
	only := []kbRow{{Name: "wiki", IsKB: true}}
	plain.Reset()
	printKBRows(&plain, "d", only, errNoHealthListenerKB)
	if strings.Contains(plain.String(), "FOREIGN") {
		t.Errorf("an ordinary listing shows the column:\n%s", plain.String())
	}
}

// AC-foreign-tree-10: kb list on a data dir with code repositories leaves
// every file byte-identical.
func TestKBListLeavesForeignTreesUntouched(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	dataDir := foreignListDir(t)
	before := treeFingerprint(t, dataDir)
	for _, args := range [][]string{{"--data", dataDir}, {"--data", dataDir, "--json"}} {
		withStdout(t, func() { cmdKBList(args) })
	}
	if after := treeFingerprint(t, dataDir); after != before {
		t.Errorf("kb list modified the scanned tree:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

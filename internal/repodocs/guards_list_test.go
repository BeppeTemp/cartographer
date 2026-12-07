package repodocs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestGuardsListNamesExistingTests: every row of scripts/guards.tsv (what `make guards` runs) names a
// package directory and top-level tests that exist there, so a renamed guard is not silently dropped
// from the list (`go test -run` of a name nothing matches passes).
func TestGuardsListNamesExistingTests(t *testing.T) {
	root := repoRoot(t)
	rows := 0
	for _, line := range strings.Split(readFile(t, root, "scripts/guards.tsv"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pkg, names, ok := strings.Cut(line, "\t")
		if !ok || names == "" || !strings.HasPrefix(pkg, "./") {
			t.Errorf("guards.tsv: %q is not a <./package><TAB><Test,Test> row", line)
			continue
		}
		rows++
		files, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*_test.go"))
		if len(files) == 0 {
			t.Errorf("guards.tsv: %s has no test file", pkg)
		}
		var src strings.Builder
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			src.Write(b)
		}
		for _, name := range strings.Split(names, ",") {
			if !regexp.MustCompile(`(?m)^func ` + regexp.QuoteMeta(name) + `\(t \*testing\.T\)`).MatchString(src.String()) {
				t.Errorf("guards.tsv: %s has no test %s", pkg, name)
			}
		}
	}
	if rows == 0 {
		t.Error("guards.tsv lists no guard")
	}
}

package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The table of docs/plugins.md §SDK levels: what each one added holds one row
// per family and level, so a level raised in builtinFamilies cannot ship
// without saying what it added. Every level from 1 to the registered one has its row, and no row names a level the
// build does not have.
func TestSDKLevelsHaveAChangelogRow(t *testing.T) {
	const heading = "### SDK levels: what each one added"
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "plugins.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "\n"+heading+"\n")
	if !ok {
		t.Fatalf("docs/plugins.md has no %q heading: this test reads the table under it; if you renamed it, rename it here", heading)
	}
	if i := strings.Index(after, "\n#"); i >= 0 {
		after = after[:i]
	}
	rows := map[string]bool{}
	for _, line := range strings.Split(after, "\n") {
		cells := strings.Split(strings.Trim(line, "| "), "|")
		if len(cells) != 5 || !strings.HasPrefix(strings.TrimSpace(cells[1]), "`") {
			continue
		}
		side := strings.TrimSpace(cells[0])
		fam := strings.Trim(strings.TrimSpace(cells[1]), "`")
		level, err := strconv.Atoi(strings.TrimSpace(cells[2]))
		if err != nil {
			t.Errorf("docs/plugins.md row %q: the level is not an integer", line)
			continue
		}
		if strings.TrimSpace(cells[3]) == "" || strings.TrimSpace(cells[4]) == "" {
			t.Errorf("docs/plugins.md row %q: the release or what it added is empty", line)
		}
		k := fmt.Sprintf("%s/%s/%d", side, fam, level)
		if rows[k] {
			t.Errorf("docs/plugins.md: %s has two rows", k)
		}
		rows[k] = true
	}
	want := map[string]bool{}
	// builtinFamilies, not Families: a test of this package registers a
	// family of its own (sides_test.go), which no build ships.
	for _, f := range builtinFamilies() {
		for l := 1; l <= f.Level; l++ {
			k := fmt.Sprintf("%s/%s/%d", f.Side, f.Name, l)
			want[k] = true
			if !rows[k] {
				t.Errorf("docs/plugins.md §SDK levels: what each one added: no row for %s: add what the level added and the release that brings it", k)
			}
		}
	}
	for k := range rows {
		if !want[k] {
			t.Errorf("docs/plugins.md §SDK levels: what each one added: a row for %s, which this build does not register", k)
		}
	}
}

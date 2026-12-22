package kb

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

func noteFM(title string) *okf.Frontmatter {
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: " + title)
	return fm
}

// AC-child-under-flat-page-1: a page below a flat concept is refused (#2897).
func TestWriteBelowAFlatConceptIsRefused(t *testing.T) {
	t.Parallel()
	child := BatchWriteOp{ID: "entities/foo/child", FM: noteFM("Child"), Body: "x\n"}
	parent := BatchWriteOp{ID: "entities/foo", FM: noteFM("Foo"), Body: "x\n"}
	for name, c := range map[string]struct {
		seed bool
		do   func(k *KB) error
		ok   bool
	}{
		"single write":          {true, func(k *KB) error { _, err := k.WriteConcept(child.ID, child.FM, child.Body, ""); return err }, false},
		"keep name":             {true, func(k *KB) error { _, err := k.WriteConceptKeepingName(child.ID, child.FM, child.Body, ""); return err }, false},
		"batch, parent first":   {false, func(k *KB) error { _, err := k.WriteConceptBatch([]BatchWriteOp{parent, child}, "b", nil); return err }, false},
		"batch, child first":    {false, func(k *KB) error { _, err := k.WriteConceptBatch([]BatchWriteOp{child, parent}, "b", nil); return err }, false},
		"batch, parent on disk": {true, func(k *KB) error { _, err := k.WriteConceptBatch([]BatchWriteOp{child}, "b", nil); return err }, false},
		"batch, parent expanded": {true, func(k *KB) error {
			_, err := k.WriteConceptBatch([]BatchWriteOp{child, {ID: "entities/foo", Expand: true}}, "b", nil)
			return err
		}, true},
		"batch, parent deleted": {true, func(k *KB) error {
			_, err := k.WriteConceptBatch([]BatchWriteOp{child, {ID: "entities/foo", Delete: true}}, "b", nil)
			return err
		}, true},
		"no parent": {false, func(k *KB) error { _, err := k.WriteConcept(child.ID, child.FM, child.Body, ""); return err }, true},
	} {
		k := expandFixtureKB(t)
		if c.seed {
			if _, err := k.WriteConcept(parent.ID, parent.FM, parent.Body, ""); err != nil {
				t.Fatal(err)
			}
		}
		err := c.do(k)
		flat, _ := os.Stat(filepath.Join(k.DataRoot(), "entities", "foo.md"))
		idx, _ := os.Stat(filepath.Join(k.DataRoot(), "entities", "foo", "index.md"))
		if flat != nil && idx != nil {
			t.Errorf("%s: both forms exist", name)
		}
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
		// A parent the batch creates is expanded by the batch itself.
		way := "expand entities/foo first"
		if !c.seed {
			way = "after the write of entities/foo"
		}
		if err != nil && (!strings.Contains(err.Error(), way) || idx != nil) {
			t.Errorf("%s: err = %v, index %v", name, err, idx)
		}
	}
}

// AC-child-under-flat-page-5: a step of the repair that fails leaves the flat
// page and the stub as they were. Not parallel: it swaps the two disk steps.
func TestFinishExpansion_FailureLeavesBothFiles(t *testing.T) {
	fail := errors.New("disk")
	for name, swap := range map[string]func(){
		"write":  func() { expandWriteFile = func(string, []byte) error { return fail } },
		"remove": func() { expandRemoveFile = func(string) error { return fail } },
	} {
		k := expandFixtureKB(t)
		if _, err := k.WriteConcept("entities/foo", noteFM("Foo"), "See [x](other.md).\n", ""); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(k.DataRoot(), "entities", "foo")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := stubExpandedIndex(dir); err != nil {
			t.Fatal(err)
		}
		flat, _ := os.ReadFile(dir + ".md")
		stub, _ := os.ReadFile(filepath.Join(dir, "index.md"))

		write, remove := expandWriteFile, expandRemoveFile
		swap()
		err := k.FinishExpansion("entities/foo")
		expandWriteFile, expandRemoveFile = write, remove

		if !errors.Is(err, fail) {
			t.Errorf("%s: err = %v", name, err)
		}
		if got, _ := os.ReadFile(dir + ".md"); string(got) != string(flat) {
			t.Errorf("%s: flat page = %q", name, got)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "index.md")); string(got) != string(stub) {
			t.Errorf("%s: index.md = %q", name, got)
		}
	}
}

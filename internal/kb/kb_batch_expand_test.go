package kb

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// expandFixtureKB is a KB with the map "entities" and a target concept the
// bodies below link to.
func expandFixtureKB(t *testing.T) *KB {
	t.Helper()
	k := newTestKB(t)
	if err := k.CreateMap("entities", "Entities", "map", nil); err != nil {
		t.Fatalf("CreateMap: %v", err)
	}
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Other")
	if _, err := k.WriteConcept("entities/other", fm, "target\n", ""); err != nil {
		t.Fatal(err)
	}
	return k
}

const expandFixtureBody = "See [x](other.md) and [[entities/other]] and [a](#s1).\n"

func TestWriteConceptBatch_CreateAndExpandWritesOnlyIndex(t *testing.T) {
	t.Parallel()
	// AC-import-session-3
	batchKB := expandFixtureKB(t)
	refKB := expandFixtureKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Foo")
	if _, err := refKB.WriteConcept("entities/foo", fm, expandFixtureBody, ""); err != nil {
		t.Fatal(err)
	}
	if err := refKB.ExpandConcept("entities/foo"); err != nil {
		t.Fatal(err)
	}

	fm2, _ := okf.ParseFrontmatter("type: Note\ntitle: Foo")
	results, err := batchKB.WriteConceptBatch([]BatchWriteOp{{ID: "entities/foo", FM: fm2, Body: expandFixtureBody, Expand: true}}, "concept_batch: 1 op(s)", nil)
	if err != nil {
		t.Fatalf("WriteConceptBatch: %v", err)
	}
	got, err := batchKB.ReadRaw("entities/foo/index.md")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := refKB.ReadRaw("entities/foo/index.md")
	if got != want || !strings.Contains(got, "(../other.md)") {
		t.Errorf("index.md differs from ExpandConcept's:\n got %q\nwant %q", got, want)
	}
	if results[0].ContentHash != okf.ContentHash(got) {
		t.Errorf("result hash %q is not the hash of index.md", results[0].ContentHash)
	}
	if _, err := os.Stat(filepath.Join(batchKB.DataRoot(), "entities", "foo.md")); !os.IsNotExist(err) {
		t.Errorf("a flat entities/foo.md was written: %v", err)
	}
}

func TestWriteConceptBatch_ExpandExistingEqualsExpandConcept(t *testing.T) {
	t.Parallel()
	// AC-import-session-4
	var abs [2]string
	for i := range abs {
		k := expandFixtureKB(t)
		fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Foo")
		if _, err := k.WriteConcept("entities/foo", fm, expandFixtureBody, ""); err != nil {
			t.Fatal(err)
		}
		flat := filepath.Join(k.DataRoot(), "entities", "foo.md")
		if err := os.Chmod(flat, 0o640); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := k.ExpandConcept("entities/foo"); err != nil {
				t.Fatal(err)
			}
		} else {
			cur, _ := k.ReadConcept("entities/foo")
			ops := []BatchWriteOp{{ID: "entities/foo", Expand: true, IfMatch: cur.ContentHash}}
			if _, err := k.WriteConceptBatch(ops, "concept_batch: 1 op(s)", nil); err != nil {
				t.Fatalf("WriteConceptBatch: %v", err)
			}
		}
		if _, err := os.Stat(flat); !os.IsNotExist(err) {
			t.Errorf("flat file still there: %v", err)
		}
		abs[i] = filepath.Join(k.DataRoot(), "entities", "foo", "index.md")
	}
	var data [2][]byte
	var mode [2]os.FileMode
	for i, p := range abs {
		data[i], _ = os.ReadFile(p)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		mode[i] = info.Mode().Perm()
	}
	if string(data[0]) != string(data[1]) || mode[0] != mode[1] {
		t.Errorf("batch expand differs from ExpandConcept: %q %v vs %q %v", data[1], mode[1], data[0], mode[0])
	}
}

func TestWriteConceptBatch_FailureAfterExpandRestoresFlatFile(t *testing.T) {
	t.Parallel()
	// AC-import-session-5
	k := expandFixtureKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Foo")
	if _, err := k.WriteConcept("entities/foo", fm, expandFixtureBody, ""); err != nil {
		t.Fatal(err)
	}
	flat := filepath.Join(k.DataRoot(), "entities", "foo.md")
	if err := os.Chmod(flat, 0o640); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(flat)
	beforeInfo, _ := os.Stat(flat)

	boom := errors.New("index sync failed")
	_, err := k.WriteConceptBatch([]BatchWriteOp{{ID: "entities/foo", Expand: true}}, "concept_batch: 1 op(s)", func([]BatchWriteResult) error { return boom })
	if !errors.Is(err, boom) || strings.Contains(err.Error(), RollbackFailedMarker) {
		t.Fatalf("want the afterFiles error and a clean rollback, got %v", err)
	}
	after, _ := os.ReadFile(flat)
	afterInfo, statErr := os.Stat(flat)
	if statErr != nil || string(after) != string(before) || afterInfo.Mode().Perm() != beforeInfo.Mode().Perm() {
		t.Errorf("flat file not restored byte for byte and mode: %v", statErr)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "entities", "foo")); !os.IsNotExist(err) {
		t.Errorf("the new directory was not removed: %v", err)
	}
}

func TestWriteConceptBatch_ExpandedParentAndChildWriteOneIndex(t *testing.T) {
	t.Parallel()
	// AC-import-session-6
	for _, childFirst := range []bool{false, true} {
		k := expandFixtureKB(t)
		pfm, _ := okf.ParseFrontmatter("type: Note\ntitle: Parent")
		cfm, _ := okf.ParseFrontmatter("type: Note\ntitle: Child")
		parent := BatchWriteOp{ID: "entities/parent", FM: pfm, Body: "# Parent\n", Expand: true}
		child := BatchWriteOp{ID: "entities/parent/child", FM: cfm, Body: "# Child\n"}
		ops := []BatchWriteOp{parent, child}
		if childFirst {
			ops = []BatchWriteOp{child, parent}
		}
		if _, err := k.WriteConceptBatch(ops, "concept_batch: 2 op(s)", nil); err != nil {
			t.Fatalf("childFirst=%v: %v", childFirst, err)
		}
		idx, err := k.ReadRaw("entities/parent/index.md")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(idx, "title: Parent") || strings.Contains(idx, "title: Child") {
			t.Errorf("childFirst=%v: index.md is not the parent's content:\n%s", childFirst, idx)
		}
		if _, err := k.ReadConcept("entities/parent/child"); err != nil {
			t.Errorf("childFirst=%v: child: %v", childFirst, err)
		}
	}
}

func TestWriteConceptBatch_ExpandRefusals(t *testing.T) {
	t.Parallel()
	k := expandFixtureKB(t)
	fm, _ := okf.ParseFrontmatter("type: Note\ntitle: Foo")
	if _, err := k.WriteConcept("entities/foo", fm, "b\n", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.ExpandConcept("entities/foo"); err != nil {
		t.Fatal(err)
	}
	fm2, _ := okf.ParseFrontmatter("type: Note\ntitle: Foo")
	cases := map[string]struct {
		op   BatchWriteOp
		want string
	}{
		"already expanded":        {BatchWriteOp{ID: "entities/foo", Expand: true}, "already_expanded"},
		"create over expanded":    {BatchWriteOp{ID: "entities/foo", FM: fm2, Body: "x\n", Expand: true}, "already_expanded"},
		"not found":               {BatchWriteOp{ID: "entities/nope", Expand: true}, "not found"},
		"three segments":          {BatchWriteOp{ID: "entities/foo/c", Expand: true}, "exactly 2 segments"},
		"delete and expand":       {BatchWriteOp{ID: "entities/other", Expand: true, Delete: true}, "cannot also delete"},
		"stale if_match":          {BatchWriteOp{ID: "entities/other", Expand: true, IfMatch: "sha256:nope"}, "stale"},
		"create over flat target": {BatchWriteOp{ID: "entities/other", FM: fm2, Body: "x\n", Expand: true}, "expanded_ambiguous"},
	}
	for name, c := range cases {
		_, err := k.WriteConceptBatch([]BatchWriteOp{c.op}, "concept_batch: 1 op(s)", nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want error containing %q, got %v", name, c.want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "entities", "other.md")); err != nil {
		t.Errorf("a refused batch touched entities/other.md: %v", err)
	}
	if _, err := k.WriteConceptBatch([]BatchWriteOp{{ID: "entities/nope", Expand: true}}, "x", nil); !errors.Is(err, okf.ErrNotFound) {
		t.Errorf("not found: want okf.ErrNotFound, got %v", err)
	}
}

func TestWriteConceptBatch_ExpandKeepsCRLF(t *testing.T) {
	t.Parallel()
	k := expandFixtureKB(t)
	writeRaw(t, k, "entities/a.md", "---\r\ntype: Note\r\ntitle: A\r\n---\r\nSee [b](other.md).\r\n")
	if _, err := k.WriteConceptBatch([]BatchWriteOp{{ID: "entities/a", Expand: true}}, "concept_batch: 1 op(s)", nil); err != nil {
		t.Fatal(err)
	}
	got, _ := k.ReadRaw("entities/a/index.md")
	if !strings.Contains(got, "(../other.md)") || !strings.Contains(got, "\r\n") {
		t.Errorf("link not rebased or CRLF lost: %q", got)
	}
}
